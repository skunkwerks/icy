package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/skunkwerks/icy/pkg/store"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// newSecretsTest returns a backend with one repository, and a context whose
// caller is the server admin, who may set bearer tokens.
func newSecretsTest(t *testing.T) (context.Context, *Backend, *config.Config, proto.Repository) {
	t.Helper()
	be, cfg := newTestBackend(t)
	ctx := context.Background()
	ctx = config.WithContext(ctx, cfg)
	ctx = db.WithContext(ctx, be.db)
	ctx = store.WithContext(ctx, be.store)
	admin, err := be.User(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx = proto.WithUserContext(ctx, admin)
	repo, err := be.CreateRepository(ctx, "repo", nil, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, be, cfg, repo
}

func newTestKey(t *testing.T) []byte {
	t.Helper()
	key, err := secrets.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// setKeys gives the server its keys the way the environment does. A nil key
// is one that is not set.
func setKeys(cfg *config.Config, current, old []byte) {
	cfg.SecretsKey, cfg.SecretsKeyOld = "", ""
	if current != nil {
		cfg.SecretsKey = secrets.EncodeKey(current)
	}
	if old != nil {
		cfg.SecretsKeyOld = secrets.EncodeKey(old)
	}
}

func createTokenHook(ctx context.Context, be *Backend, repo proto.Repository, url, token string) error {
	return be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, "", []webhook.Event{webhook.EventPush}, true, WebhookOptions{BearerToken: &token})
}

// sealedTokens returns the stored bearer tokens by webhook URL.
func sealedTokens(t *testing.T, ctx context.Context, be *Backend) map[string]string {
	t.Helper()
	hooks, err := be.store.ListWebhooksWithBearerToken(ctx, be.db)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, h := range hooks {
		out[h.URL] = h.BearerToken
	}
	return out
}

// TestSecretsKeyFromEnvironment checks that the key comes from the server
// config, which reads it from the environment, and that Icy never makes a
// key file or reads one.
func TestSecretsKeyFromEnvironment(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)

	// A key file from an older version is ignored, whatever is in it.
	stale := filepath.Join(cfg.DataPath, "secrets.key")
	is.NoErr(os.WriteFile(stale, []byte("not a key"), 0o600))

	// With no key, the server starts and a token cannot be stored.
	is.NoErr(be.CheckSecretsKey(ctx))
	err := createTokenHook(ctx, be, repo, "https://1.1.1.1/a", "tok-a")
	is.True(err != nil)
	is.True(strings.Contains(err.Error(), secrets.EnvKey))
	is.Equal(len(sealedTokens(t, ctx, be)), 0)

	// With a key, it is stored sealed with that key.
	key := newTestKey(t)
	setKeys(cfg, key, nil)
	is.NoErr(createTokenHook(ctx, be, repo, "https://1.1.1.1/a", "tok-a"))
	plain, err := secrets.Decrypt(key, sealedTokens(t, ctx, be)["https://1.1.1.1/a"])
	is.NoErr(err)
	is.Equal(string(plain), "tok-a")
	is.NoErr(be.CheckSecretsKey(ctx))

	// The key is lost while a token needs it. The server still starts.
	setKeys(cfg, nil, nil)
	is.NoErr(be.CheckSecretsKey(ctx))

	// Nothing was written to the data directory, and the old file is as
	// it was.
	left, err := os.ReadFile(stale)
	is.NoErr(err)
	is.Equal(string(left), "not a key")
	matches, err := filepath.Glob(filepath.Join(cfg.DataPath, "secrets.key?*"))
	is.NoErr(err)
	is.Equal(len(matches), 0)
}

// TestSecretsKeyRotation checks a change of key: the server runs with the
// new key and the old one, and rotation seals the old tokens again.
func TestSecretsKeyRotation(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	oldKey, newKey := newTestKey(t), newTestKey(t)

	setKeys(cfg, oldKey, nil)
	is.NoErr(createTokenHook(ctx, be, repo, "https://1.1.1.1/a", "tok-a"))

	// Nothing to do while there is one key.
	n, err := be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 0)

	// The server is restarted with the new key, and the old one beside it.
	// A token set now is sealed with the new key.
	setKeys(cfg, newKey, oldKey)
	is.NoErr(be.CheckSecretsKey(ctx))
	is.NoErr(createTokenHook(ctx, be, repo, "https://1.1.1.1/b", "tok-b"))
	_, err = secrets.Decrypt(newKey, sealedTokens(t, ctx, be)["https://1.1.1.1/b"])
	is.NoErr(err)
	_, err = secrets.Decrypt(newKey, sealedTokens(t, ctx, be)["https://1.1.1.1/a"])
	is.True(errors.Is(err, secrets.ErrDecrypt))

	// Rotation seals the one old token again, and only that one.
	n, err = be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 1)
	for url, want := range map[string]string{"https://1.1.1.1/a": "tok-a", "https://1.1.1.1/b": "tok-b"} {
		plain, err := secrets.Decrypt(newKey, sealedTokens(t, ctx, be)[url])
		is.NoErr(err)
		is.Equal(string(plain), want)
	}
	n, err = be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 0)

	// The old key can now be dropped.
	setKeys(cfg, newKey, nil)
	n, err = be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 0)
}

// TestSecretsKeyRotationRefusals checks that rotation needs a current key,
// and changes nothing when a token opens with neither key.
func TestSecretsKeyRotationRefusals(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	oldKey, newKey, lostKey := newTestKey(t), newTestKey(t), newTestKey(t)

	_, err := be.RotateSecretsKey(ctx)
	is.True(errors.Is(err, secrets.ErrNoKey))

	setKeys(cfg, oldKey, nil)
	is.NoErr(createTokenHook(ctx, be, repo, "https://1.1.1.1/a", "tok-a"))
	setKeys(cfg, lostKey, nil)
	is.NoErr(createTokenHook(ctx, be, repo, "https://1.1.1.1/lost", "tok-lost"))
	before := sealedTokens(t, ctx, be)

	// The token of "lost" opens with neither the new key nor the old one.
	setKeys(cfg, newKey, oldKey)
	_, err = be.RotateSecretsKey(ctx)
	is.True(errors.Is(err, secrets.ErrDecrypt))
	is.Equal(sealedTokens(t, ctx, be), before)
}
