package backend

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/skunkwerks/icy/pkg/store"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// TestSecretsKeyLifecycle covers making the key on first start, rotating it,
// and not replacing a lost key that tokens depend on.
func TestSecretsKeyLifecycle(t *testing.T) {
	is := is.New(t)
	be, cfg := newTestBackend(t)
	ctx := context.Background()
	ctx = config.WithContext(ctx, cfg)
	ctx = db.WithContext(ctx, be.db)
	ctx = store.WithContext(ctx, be.store)
	path := secrets.KeyPath(cfg.DataPath)

	// Without a key, a token cannot be stored.
	repo, err := be.CreateRepository(ctx, "repo", nil, proto.RepositoryOptions{})
	is.NoErr(err)
	token := "tok"
	opts := WebhookOptions{BearerToken: &token}
	err = be.CreateWebhook(ctx, repo, "https://1.1.1.1/hook", webhook.ContentTypeJSON, "", []webhook.Event{webhook.EventPush}, true, opts)
	is.True(err != nil)

	// First start makes the key.
	is.NoErr(be.EnsureSecretsKey(ctx))
	key, err := secrets.LoadKey(path)
	is.NoErr(err)
	is.NoErr(be.CreateWebhook(ctx, repo, "https://1.1.1.1/hook", webhook.ContentTypeJSON, "", []webhook.Event{webhook.EventPush}, true, opts))
	is.NoErr(be.EnsureSecretsKey(ctx))

	// Rotation seals the token with a new key.
	n, err := be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 1)
	newKey, err := secrets.LoadKey(path)
	is.NoErr(err)
	is.True(string(newKey) != string(key))
	hooks, err := be.store.ListWebhooksWithBearerToken(ctx, be.db)
	is.NoErr(err)
	is.Equal(len(hooks), 1)
	_, err = secrets.Decrypt(key, hooks[0].BearerToken)
	is.True(errors.Is(err, secrets.ErrDecrypt))
	plain, err := secrets.Decrypt(newKey, hooks[0].BearerToken)
	is.NoErr(err)
	is.Equal(string(plain), token)
	_, err = os.Stat(path + ".new")
	is.True(errors.Is(err, os.ErrNotExist))

	// A lost key is not silently replaced while tokens need it. The server
	// still starts, since only those webhooks are affected.
	is.NoErr(os.Remove(path))
	is.NoErr(be.EnsureSecretsKey(ctx))
	_, err = os.Stat(path)
	is.True(errors.Is(err, os.ErrNotExist))

	// Once the tokens are cleared, the next start makes a new key.
	none := ""
	is.NoErr(be.UpdateWebhook(ctx, repo, hooks[0].ID, "https://1.1.1.1/hook", webhook.ContentTypeJSON, "",
		[]webhook.Event{webhook.EventPush}, true, WebhookOptions{BearerToken: &none}))
	is.NoErr(be.EnsureSecretsKey(ctx))
	_, err = secrets.LoadKey(path)
	is.NoErr(err)
}

// TestSecretsKeyDamaged checks that a key file of the wrong size does not
// stop the server. The file is left alone, and no token can be stored until
// it is put right.
func TestSecretsKeyDamaged(t *testing.T) {
	is := is.New(t)
	be, cfg := newTestBackend(t)
	ctx := context.Background()
	ctx = config.WithContext(ctx, cfg)
	ctx = db.WithContext(ctx, be.db)
	ctx = store.WithContext(ctx, be.store)
	path := secrets.KeyPath(cfg.DataPath)
	is.NoErr(os.WriteFile(path, []byte("short"), 0o600))

	is.NoErr(be.EnsureSecretsKey(ctx))
	got, err := os.ReadFile(path)
	is.NoErr(err)
	is.Equal(string(got), "short")

	repo, err := be.CreateRepository(ctx, "repo", nil, proto.RepositoryOptions{})
	is.NoErr(err)
	token := "tok"
	err = be.CreateWebhook(ctx, repo, "https://1.1.1.1/hook", webhook.ContentTypeJSON, "",
		[]webhook.Event{webhook.EventPush}, true, WebhookOptions{BearerToken: &token})
	is.True(err != nil)
}
