package backend

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// storedURLs returns the url column of every webhook of a repository.
func storedURLs(t *testing.T, be *Backend, repoID int64) []string {
	t.Helper()
	var urls []string
	if err := be.db.Select(&urls, "SELECT url FROM webhooks WHERE repo_id = ? ORDER BY id", repoID); err != nil {
		t.Fatal(err)
	}
	return urls
}

// storedDeliveryURL returns the request_url column of a delivery.
func storedDeliveryURL(t *testing.T, be *Backend, id uuid.UUID) string {
	t.Helper()
	var url string
	if err := be.db.Get(&url, "SELECT request_url FROM webhook_deliveries WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	return url
}

// TestWebhookURLIsSealed checks that a webhook URL, which can hold a
// password or a token, is encrypted with the secrets key before it is
// stored, and that callers still get it in clear.
func TestWebhookURLIsSealed(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	events := []webhook.Event{webhook.EventPush}
	key := newTestKey(t)
	setKeys(cfg, key, nil)
	const url = "https://ci:hunter2@1.1.1.1/hook?token=abc"

	is.NoErr(be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, events, true, WebhookOptions{}))
	stored := storedURLs(t, be, repo.ID())
	is.Equal(len(stored), 1)
	is.True(secrets.IsSealed(stored[0]))
	is.True(!strings.Contains(stored[0], "hunter2"))
	plain, err := secrets.Decrypt(key, stored[0])
	is.NoErr(err)
	is.Equal(string(plain), url)

	// Callers get the URL in clear.
	hooks, err := be.ListWebhooks(ctx, repo)
	is.NoErr(err)
	is.Equal(hooks[0].URL, url)
	id := hooks[0].ID
	one, err := be.Webhook(ctx, repo, id)
	is.NoErr(err)
	is.Equal(one.URL, url)

	// One webhook for each URL in a repository, as before. The database
	// cannot check that on encrypted text.
	err = be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, events, true, WebhookOptions{})
	is.True(errors.Is(err, db.ErrDuplicateKey))
	other, err := be.CreateRepository(ctx, "other", nil, proto.RepositoryOptions{})
	is.NoErr(err)
	is.NoErr(be.CreateWebhook(ctx, other, url, webhook.ContentTypeJSON, events, true, WebhookOptions{}))

	// An update with the same URL keeps the stored text. A new URL is
	// sealed, and cannot be the URL of another webhook of the repository.
	is.NoErr(be.UpdateWebhook(ctx, repo, id, url, webhook.ContentTypeJSON, events, false, WebhookOptions{}))
	is.Equal(storedURLs(t, be, repo.ID())[0], stored[0])
	const second = "https://1.1.1.1/second"
	is.NoErr(be.CreateWebhook(ctx, repo, second, webhook.ContentTypeJSON, events, true, WebhookOptions{}))
	err = be.UpdateWebhook(ctx, repo, id, second, webhook.ContentTypeJSON, events, true, WebhookOptions{})
	is.True(errors.Is(err, db.ErrDuplicateKey))
	const moved = "https://1.1.1.1/moved"
	is.NoErr(be.UpdateWebhook(ctx, repo, id, moved, webhook.ContentTypeJSON, events, true, WebhookOptions{}))
	plain, err = secrets.Decrypt(key, storedURLs(t, be, repo.ID())[0])
	is.NoErr(err)
	is.Equal(string(plain), moved)
}

// TestWebhookURLStoredInClearIsSealedAtStart checks that a URL from before
// they were encrypted is sealed when the server starts, in the webhook and
// in the delivery log, and that nothing is stored without a key.
func TestWebhookURLStoredInClearIsSealedAtStart(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	events := []webhook.Event{webhook.EventPush}
	const url = "https://1.1.1.1/hook?token=abc"

	// A webhook and a delivery from an older version, both in clear.
	id, err := be.store.CreateWebhook(ctx, be.db, repo.ID(), url, "", int(webhook.ContentTypeJSON), true)
	is.NoErr(err)
	deliveryID := uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	is.NoErr(be.store.CreateWebhookDelivery(ctx, be.db, deliveryID, id, int(webhook.EventPush),
		url, "POST", nil, "", "{}", 200, "", ""))

	// With no key the server does not start, and a webhook cannot be made.
	setKeys(cfg, nil, nil)
	is.True(errors.Is(be.CheckSecretsKey(ctx), secrets.ErrNoKey))
	is.Equal(storedURLs(t, be, repo.ID()), []string{url})
	err = be.CreateWebhook(ctx, repo, "https://1.1.1.1/new", webhook.ContentTypeJSON, events, true, WebhookOptions{})
	is.True(err != nil)
	is.True(strings.Contains(err.Error(), secrets.EnvKey))

	key := newTestKey(t)
	setKeys(cfg, key, nil)
	is.NoErr(be.CheckSecretsKey(ctx))
	for _, stored := range []string{storedURLs(t, be, repo.ID())[0], storedDeliveryURL(t, be, deliveryID)} {
		is.True(secrets.IsSealed(stored))
		plain, err := secrets.Decrypt(key, stored)
		is.NoErr(err)
		is.Equal(string(plain), url)
	}

	// The delivery log gives the URL in clear.
	d, err := be.WebhookDelivery(ctx, repo, id, deliveryID)
	is.NoErr(err)
	is.Equal(d.RequestURL, url)
}

// TestWebhookURLRotation checks that a change of key seals URLs again, in
// the webhooks and in the delivery log.
func TestWebhookURLRotation(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	events := []webhook.Event{webhook.EventPush}
	oldKey, newKey := newTestKey(t), newTestKey(t)
	const url = "https://1.1.1.1/hook"

	setKeys(cfg, oldKey, nil)
	is.NoErr(be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, events, true, WebhookOptions{}))
	hooks, err := be.ListWebhooks(ctx, repo)
	is.NoErr(err)
	deliveryID := uuid.MustParse("00000000-0000-0000-0000-00000000000b")
	is.NoErr(be.store.CreateWebhookDelivery(ctx, be.db, deliveryID, hooks[0].ID, int(webhook.EventPush),
		storedURLs(t, be, repo.ID())[0], "POST", nil, "", "{}", 200, "", ""))

	setKeys(cfg, newKey, oldKey)
	n, err := be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 2) // the URL of the webhook and of its one delivery

	setKeys(cfg, newKey, nil)
	hooks, err = be.ListWebhooks(ctx, repo)
	is.NoErr(err)
	is.Equal(hooks[0].URL, url)
	d, err := be.WebhookDelivery(ctx, repo, hooks[0].ID, deliveryID)
	is.NoErr(err)
	is.Equal(d.RequestURL, url)
}

// TestWebhookURLCannotBeOpened checks a webhook whose URL the server cannot
// decrypt: it is listed without its URL, cannot be changed, and can be
// deleted.
func TestWebhookURLCannotBeOpened(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	events := []webhook.Event{webhook.EventPush}
	setKeys(cfg, newTestKey(t), nil)
	const url = "https://1.1.1.1/hook"
	is.NoErr(be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, events, true, WebhookOptions{}))

	setKeys(cfg, nil, nil)
	hooks, err := be.ListWebhooks(ctx, repo)
	is.NoErr(err)
	is.Equal(len(hooks), 1)
	is.True(hooks[0].URL != url)
	is.True(!secrets.IsSealed(hooks[0].URL))

	err = be.UpdateWebhook(ctx, repo, hooks[0].ID, url, webhook.ContentTypeJSON, events, false, WebhookOptions{})
	is.True(err != nil)
	is.NoErr(be.DeleteWebhook(ctx, repo, hooks[0].ID))
}
