package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/skunkwerks/icy/pkg/store"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// TestWebhookTokenNeedsServerAdmin checks that the backend itself refuses a
// caller who is not a server admin when a bearer token is set, cleared or
// moved to another URL. The ssh commands check this too, but the rule must
// not depend on every caller remembering it.
func TestWebhookTokenNeedsServerAdmin(t *testing.T) {
	is := is.New(t)
	be, cfg := newTestBackend(t)
	base := context.Background()
	base = config.WithContext(base, cfg)
	base = db.WithContext(base, be.db)
	base = store.WithContext(base, be.store)
	cfg.SecretsKey = secrets.EncodeKey(make([]byte, secrets.KeySize))

	admin, err := be.User(base, "admin")
	is.NoErr(err)
	adminCtx := proto.WithUserContext(base, admin)
	bob, err := be.CreateUser(base, "bob", proto.UserOptions{})
	is.NoErr(err)
	bobCtx := proto.WithUserContext(base, bob)

	repo, err := be.CreateRepository(base, "repo", bob, proto.RepositoryOptions{})
	is.NoErr(err)
	events := []webhook.Event{webhook.EventPush}
	token := "tok"
	clear := ""
	const url = "https://1.1.1.1/hook"

	// Setting a token on a new webhook.
	for name, ctx := range map[string]context.Context{"repo owner": bobCtx, "nobody": base} {
		err := be.CreateWebhook(ctx, repo, url, webhook.ContentTypeJSON, "", events, true, WebhookOptions{BearerToken: &token})
		if !errors.Is(err, proto.ErrUnauthorized) {
			t.Errorf("%s: create with a token = %v, want ErrUnauthorized", name, err)
		}
	}
	hooks, err := be.ListWebhooks(base, repo)
	is.NoErr(err)
	is.Equal(len(hooks), 0)

	is.NoErr(be.CreateWebhook(adminCtx, repo, url, webhook.ContentTypeJSON, "", events, true, WebhookOptions{BearerToken: &token}))
	hooks, err = be.ListWebhooks(base, repo)
	is.NoErr(err)
	is.Equal(len(hooks), 1)
	id := hooks[0].ID
	sealed := hooks[0].BearerToken
	is.True(sealed != "")

	// Changing the token, clearing it, or moving the webhook that has it.
	for name, try := range map[string]func(ctx context.Context) error{
		"new token": func(ctx context.Context) error {
			return be.UpdateWebhook(ctx, repo, id, url, webhook.ContentTypeJSON, "", events, true, WebhookOptions{BearerToken: &token})
		},
		"clear token": func(ctx context.Context) error {
			return be.UpdateWebhook(ctx, repo, id, url, webhook.ContentTypeJSON, "", events, true, WebhookOptions{BearerToken: &clear})
		},
		"move": func(ctx context.Context) error {
			return be.UpdateWebhook(ctx, repo, id, "https://1.0.0.1/elsewhere", webhook.ContentTypeJSON, "", events, true, WebhookOptions{})
		},
	} {
		for who, ctx := range map[string]context.Context{"repo owner": bobCtx, "nobody": base} {
			if err := try(ctx); !errors.Is(err, proto.ErrUnauthorized) {
				t.Errorf("%s, %s = %v, want ErrUnauthorized", who, name, err)
			}
		}
	}
	got, err := be.Webhook(base, repo, id)
	is.NoErr(err)
	is.Equal(got.URL, url)
	is.Equal(got.BearerToken, sealed)

	// The repo owner may still change everything else.
	is.NoErr(be.UpdateWebhook(bobCtx, repo, id, url, webhook.ContentTypeJSON, "s3cret", events, false, WebhookOptions{}))
	got, err = be.Webhook(base, repo, id)
	is.NoErr(err)
	is.Equal(got.Active, false)
	is.Equal(got.BearerToken, sealed)

	// And a server admin may do all three.
	is.NoErr(be.UpdateWebhook(adminCtx, repo, id, "https://1.0.0.1/elsewhere", webhook.ContentTypeJSON, "", events, true, WebhookOptions{}))
	is.NoErr(be.UpdateWebhook(adminCtx, repo, id, "https://1.0.0.1/elsewhere", webhook.ContentTypeJSON, "", events, true, WebhookOptions{BearerToken: &clear}))
}
