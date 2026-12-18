package backend

import (
	"encoding/json"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/access"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// TestCollaboratorEventHasRepositoryURLs checks that a collaborator event
// has the clone URLs of its repository, as every other event does.
func TestCollaboratorEventHasRepositoryURLs(t *testing.T) {
	is := is.New(t)
	ctx, be, cfg, repo := newSecretsTest(t)
	cfg.HTTP.PublicURL = "https://git.example.org"
	cfg.SSH.PublicURL = "ssh://git.example.org:23231"
	cfg.Git.PublicURL = "git://git.example.org"

	_, err := be.CreateUser(ctx, "bob", proto.UserOptions{})
	is.NoErr(err)
	is.NoErr(be.CreateWebhook(ctx, repo, "https://1.1.1.1/hook", webhook.ContentTypeJSON, "", []webhook.Event{webhook.EventCollaborator}, true, WebhookOptions{}))
	is.NoErr(be.AddCollaborator(ctx, "repo", "bob", access.ReadWriteAccess))

	hooks, err := be.ListWebhooks(ctx, repo)
	is.NoErr(err)
	items, err := be.store.ListWebhookQueueItemsByWebhookID(ctx, be.db, hooks[0].ID)
	is.NoErr(err)
	is.Equal(len(items), 1)

	var payload struct {
		Action     string `json:"action"`
		Repository struct {
			HTTPURL string `json:"http_url"`
			SSHURL  string `json:"ssh_url"`
			GitURL  string `json:"git_url"`
		} `json:"repository"`
	}
	is.NoErr(json.Unmarshal([]byte(items[0].RequestBody), &payload))
	is.Equal(payload.Action, "added")
	is.Equal(payload.Repository.HTTPURL, "https://git.example.org/repo.git")
	is.Equal(payload.Repository.SSHURL, "ssh://git.example.org:23231/repo.git")
	is.Equal(payload.Repository.GitURL, "git://git.example.org/repo.git")
}
