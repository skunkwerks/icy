package backend

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/models"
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
	admin, err := be.User(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx = proto.WithUserContext(ctx, admin)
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
	admin, err := be.User(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx = proto.WithUserContext(ctx, admin)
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

// hideOnce is a store that leaves one webhook out of the first listing of
// webhooks with tokens. It stands in for a token that a running server
// stores during a rotation: sealed with the old key, and not there yet when
// the rotation lists the tokens.
type hideOnce struct {
	store.Store
	hide  int64
	calls int
}

func (h *hideOnce) ListWebhooksWithBearerToken(ctx context.Context, d db.Handler) ([]models.Webhook, error) {
	hooks, err := h.Store.ListWebhooksWithBearerToken(ctx, d)
	h.calls++
	if h.calls > 1 {
		return hooks, err
	}
	var rest []models.Webhook
	for _, hook := range hooks {
		if hook.ID != h.hide {
			rest = append(rest, hook)
		}
	}
	return rest, err
}

// swapKeyOnStore is a store that replaces the secrets key file the first
// time a bearer token is written. It stands in for a rotation that ends
// after the server sealed a token and before it stored it.
type swapKeyOnStore struct {
	store.Store
	t    *testing.T
	path string
	done bool
}

func (s *swapKeyOnStore) UpdateWebhookBearerToken(ctx context.Context, d db.Handler, repoID, id int64, sealed string) error {
	if !s.done {
		s.done = true
		key, err := secrets.NewKey()
		if err != nil {
			s.t.Fatal(err)
		}
		if err := os.Remove(s.path); err != nil {
			s.t.Fatal(err)
		}
		if err := secrets.WriteKey(s.path, key); err != nil {
			s.t.Fatal(err)
		}
	}
	return s.Store.UpdateWebhookBearerToken(ctx, d, repoID, id, sealed)
}

// openTokens opens the stored token of each webhook URL with the key on
// disk. A token that the key cannot open is left out.
func openTokens(t *testing.T, ctx context.Context, be *Backend, path string, urls ...string) map[string]string {
	t.Helper()
	key, err := secrets.LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := be.store.ListWebhooksWithBearerToken(ctx, be.db)
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for _, h := range hooks {
		if !slices.Contains(urls, h.URL) {
			continue
		}
		if plain, err := secrets.Decrypt(key, h.BearerToken); err == nil {
			tokens[h.URL] = string(plain)
		}
	}
	return tokens
}

// TestSecretsKeyRotationWhileServing checks that no token is left sealed
// with the old key when a server stores one while the key is rotated.
func TestSecretsKeyRotationWhileServing(t *testing.T) {
	is := is.New(t)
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
	path := secrets.KeyPath(cfg.DataPath)
	is.NoErr(be.EnsureSecretsKey(ctx))
	repo, err := be.CreateRepository(ctx, "repo", nil, proto.RepositoryOptions{})
	is.NoErr(err)
	create := func(ctx context.Context, url, token string) {
		t.Helper()
		is.NoErr(be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, "",
			[]webhook.Event{webhook.EventPush}, true, WebhookOptions{BearerToken: &token}))
	}
	create(ctx, "https://1.1.1.1/a", "tok-a")
	create(ctx, "https://1.1.1.1/b", "tok-b")

	// The token of b is stored after the rotation has listed the tokens.
	hooks, err := be.store.ListWebhooksWithBearerToken(ctx, be.db)
	is.NoErr(err)
	is.Equal(len(hooks), 2)
	plain := be.store
	be.store = &hideOnce{Store: plain, hide: hooks[1].ID}
	n, err := be.RotateSecretsKey(ctx)
	be.store = plain
	is.NoErr(err)
	is.Equal(n, 2)
	is.Equal(openTokens(t, ctx, be, path, "https://1.1.1.1/a", "https://1.1.1.1/b"), map[string]string{
		"https://1.1.1.1/a": "tok-a",
		"https://1.1.1.1/b": "tok-b",
	})

	// The key is replaced after the server sealed the token of c and
	// before it stored it.
	swap := &swapKeyOnStore{Store: plain, t: t, path: path}
	create(store.WithContext(ctx, swap), "https://1.1.1.1/c", "tok-c")
	is.True(swap.done)
	is.Equal(openTokens(t, ctx, be, path, "https://1.1.1.1/c"), map[string]string{"https://1.1.1.1/c": "tok-c"})

	// The same when a token is set on a webhook that exists.
	hooks, err = be.store.ListWebhooksWithBearerToken(ctx, be.db)
	is.NoErr(err)
	var c models.Webhook
	for _, h := range hooks {
		if h.URL == "https://1.1.1.1/c" {
			c = h
		}
	}
	swap = &swapKeyOnStore{Store: plain, t: t, path: path}
	token := "tok-c2"
	is.NoErr(be.UpdateWebhook(store.WithContext(ctx, swap), repo, c.ID, c.URL, webhook.ContentTypeJSON, "",
		[]webhook.Event{webhook.EventPush}, true, WebhookOptions{BearerToken: &token}))
	is.True(swap.done)
	is.Equal(openTokens(t, ctx, be, path, "https://1.1.1.1/c"), map[string]string{"https://1.1.1.1/c": "tok-c2"})
}
