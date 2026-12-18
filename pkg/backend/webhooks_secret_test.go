package backend

import (
	"errors"
	"strings"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// storedSecrets returns the stored signing secrets by webhook URL.
func storedSecrets(t *testing.T, be *Backend, repoID int64) map[string]string {
	t.Helper()
	var rows []struct {
		URL    string `db:"url"`
		Secret string `db:"secret"`
	}
	if err := be.db.Select(&rows, "SELECT url, secret FROM webhooks WHERE repo_id = ?", repoID); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		url, err := be.openValue(r.URL)
		if err != nil {
			t.Fatalf("cannot open a webhook URL: %v", err)
		}
		out[url] = r.Secret
	}
	return out
}

// TestSigningSecretIsSealed checks that the secret that signs a webhook is
// encrypted with the secrets key before it is stored, as a bearer token is.
func TestSigningSecretIsSealed(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	events := []webhook.Event{webhook.EventPush}
	const url = "https://1.1.1.1/hook"
	secret := "s3cret"

	// With no key, nothing can be stored.
	setKeys(cfg, nil, nil)
	err := be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, events, true, WebhookOptions{Secret: &secret})
	is.True(err != nil)
	is.True(strings.Contains(err.Error(), secrets.EnvKey))
	is.Equal(len(storedSecrets(t, be, repo.ID())), 0)

	key := newTestKey(t)
	setKeys(cfg, key, nil)
	is.NoErr(be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, events, true, WebhookOptions{Secret: &secret}))
	sealed := storedSecrets(t, be, repo.ID())[url]
	is.True(secrets.IsSealed(sealed))
	is.True(!strings.Contains(sealed, secret))
	plain, err := secrets.Decrypt(key, sealed)
	is.NoErr(err)
	is.Equal(string(plain), secret)

	hooks, err := be.ListWebhooks(ctx, repo)
	is.NoErr(err)
	id := hooks[0].ID

	// An update that does not name the secret leaves it as it is.
	is.NoErr(be.UpdateWebhook(ctx, repo, id, url, webhook.ContentTypeJSON, events, false, WebhookOptions{}))
	is.Equal(storedSecrets(t, be, repo.ID())[url], sealed)

	// A new one replaces it, and an empty one removes it.
	next := "another"
	is.NoErr(be.UpdateWebhook(ctx, repo, id, url, webhook.ContentTypeJSON, events, true, WebhookOptions{Secret: &next}))
	plain, err = secrets.Decrypt(key, storedSecrets(t, be, repo.ID())[url])
	is.NoErr(err)
	is.Equal(string(plain), next)
	none := ""
	is.NoErr(be.UpdateWebhook(ctx, repo, id, url, webhook.ContentTypeJSON, events, true, WebhookOptions{Secret: &none}))
	is.Equal(storedSecrets(t, be, repo.ID())[url], "")
}

// TestSigningSecretStoredInClearIsSealedAtStart checks that a secret from
// before they were encrypted is sealed when the server starts with a key,
// and is left alone when it starts without one.
func TestSigningSecretStoredInClearIsSealedAtStart(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	const url = "https://1.1.1.1/old"
	_, err := be.store.CreateWebhook(ctx, be.db, repo.ID(), url, "in the clear", int(webhook.ContentTypeJSON), true)
	is.NoErr(err)

	// With no key, the server does not start and nothing is changed.
	setKeys(cfg, nil, nil)
	is.True(errors.Is(be.CheckSecretsKey(ctx), secrets.ErrNoKey))
	is.Equal(storedSecrets(t, be, repo.ID())[url], "in the clear")

	key := newTestKey(t)
	setKeys(cfg, key, nil)
	is.NoErr(be.CheckSecretsKey(ctx))
	sealed := storedSecrets(t, be, repo.ID())[url]
	is.True(secrets.IsSealed(sealed))
	plain, err := secrets.Decrypt(key, sealed)
	is.NoErr(err)
	is.Equal(string(plain), "in the clear")

	// A second start changes nothing.
	is.NoErr(be.CheckSecretsKey(ctx))
	is.Equal(storedSecrets(t, be, repo.ID())[url], sealed)
}

// TestSigningSecretRotation checks that a change of key seals signing
// secrets again as well as bearer tokens.
func TestSigningSecretRotation(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	events := []webhook.Event{webhook.EventPush}
	oldKey, newKey := newTestKey(t), newTestKey(t)
	secret, token := "s3cret", "tok"

	setKeys(cfg, oldKey, nil)
	is.NoErr(be.CreateWebhook(ctx, repo, "https://1.1.1.1/a", webhook.ContentTypeJSON, events, true, WebhookOptions{Secret: &secret}))
	is.NoErr(be.CreateWebhook(ctx, repo, "https://1.1.1.1/b", webhook.ContentTypeJSON, events, true, WebhookOptions{Secret: &secret, BearerToken: &token}))

	setKeys(cfg, newKey, oldKey)
	n, err := be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 5) // two URLs, two signing secrets and one bearer token

	for url, sealed := range storedSecrets(t, be, repo.ID()) {
		plain, err := secrets.Decrypt(newKey, sealed)
		if err != nil || string(plain) != secret {
			t.Errorf("%s: signing secret does not open with the new key: %v", url, err)
		}
	}
	plain, err := secrets.Decrypt(newKey, sealedTokens(t, ctx, be)["https://1.1.1.1/b"])
	is.NoErr(err)
	is.Equal(string(plain), token)

	n, err = be.RotateSecretsKey(ctx)
	is.NoErr(err)
	is.Equal(n, 0)
}
