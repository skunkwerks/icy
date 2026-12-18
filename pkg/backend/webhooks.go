package backend

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/models"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/ssrf"
	"github.com/skunkwerks/icy/pkg/store"
	"github.com/skunkwerks/icy/pkg/utils"
	"github.com/skunkwerks/icy/pkg/webhook"
)

// webhookAllowlist returns the private networks the operator lets webhooks
// reach.
func (b *Backend) webhookAllowlist() ssrf.AllowedNetworks {
	if b.cfg == nil {
		return nil
	}
	return b.cfg.Webhook.Allowlist()
}

// WebhookOptions are the webhook settings that go beyond the URL, content
// type, events and active flag.
type WebhookOptions struct {
	// Secret is the secret that signs the payload, in clear text. nil
	// keeps the current secret, and a pointer to "" clears it. It is
	// stored encrypted with the secrets key of the server.
	Secret *string
	// Format is the payload format. When empty, CreateWebhook uses the icy
	// format and UpdateWebhook keeps the current one.
	Format webhook.Format
	// BearerToken is the token to send in the Authorization header, in
	// clear text. nil keeps the current token, and a pointer to "" clears
	// it. Only a server admin may set or clear it, or move a webhook that
	// has one to another URL. The backend refuses anyone else.
	BearerToken *string
}

// CreateWebhook creates a webhook for a repository.
func (b *Backend) CreateWebhook(ctx context.Context, repo proto.Repository, url string, contentType webhook.ContentType, events []webhook.Event, active bool, opts WebhookOptions) error {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)
	url = utils.Sanitize(url)

	// Validate webhook URL to prevent SSRF attacks
	if err := webhook.ValidateWebhookURLWithAllowlist(url, b.webhookAllowlist()); err != nil {
		return err //nolint:wrapcheck
	}

	format := opts.Format
	if format == "" {
		format = webhook.FormatIcy
	}
	if err := webhook.ValidateFormat(format, events, contentType); err != nil {
		return err //nolint:wrapcheck
	}

	if opts.BearerToken != nil && !IsServerAdmin(ctx, b.cfg) {
		return proto.ErrUnauthorized
	}

	var sealed string
	if opts.BearerToken != nil && *opts.BearerToken != "" {
		var err error
		if sealed, err = b.sealBearerToken(url, *opts.BearerToken); err != nil {
			return err
		}
	}
	var secret string
	if opts.Secret != nil && *opts.Secret != "" {
		var err error
		if secret, err = b.sealSecret(*opts.Secret); err != nil {
			return err
		}
	}

	// The URL can hold a password or a token, so it is stored encrypted.
	sealedURL, err := b.sealValue("webhook URL", url)
	if err != nil {
		return err
	}

	var lastID int64
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		taken, err := b.urlTaken(ctx, tx, repo.ID(), url, 0)
		if err != nil {
			return err
		}
		if taken {
			return db.ErrDuplicateKey
		}
		lastID, err = datastore.CreateWebhook(ctx, tx, repo.ID(), sealedURL, secret, int(contentType), active)
		if err != nil {
			return db.WrapError(err)
		}

		evs := make([]int, len(events))
		for i, e := range events {
			evs[i] = int(e)
		}
		if err := datastore.CreateWebhookEvents(ctx, tx, lastID, evs); err != nil {
			return db.WrapError(err)
		}

		if err := datastore.UpdateWebhookFormat(ctx, tx, repo.ID(), lastID, format.String()); err != nil {
			return db.WrapError(err)
		}
		if sealed != "" {
			if err := datastore.UpdateWebhookBearerToken(ctx, tx, repo.ID(), lastID, sealed); err != nil {
				return db.WrapError(err)
			}
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

// sealSecret checks a signing secret and encrypts it with the secrets key.
func (b *Backend) sealSecret(secret string) (string, error) {
	if err := webhook.ValidateSecret(secret); err != nil {
		return "", err //nolint:wrapcheck
	}
	return b.sealValue("signing secret", secret)
}

// errURLSealed is returned when a webhook has a URL that the server cannot
// decrypt. Nothing about it can be changed until it can.
var errURLSealed = errors.New("the URL of this webhook cannot be decrypted: start the server with the key that sealed it, or delete the webhook")

// urlUnavailable stands in for a webhook URL that the server cannot
// decrypt, where a URL is shown.
const urlUnavailable = "(encrypted, cannot be opened with the secrets key)"

// urlTaken reports whether another webhook of the repository has this URL.
// The database cannot check that, since the same URL is stored as different
// text each time it is sealed.
func (b *Backend) urlTaken(ctx context.Context, tx *db.Tx, repoID int64, url string, except int64) (bool, error) {
	hooks, err := store.FromContext(ctx).GetWebhooksByRepoID(ctx, tx, repoID)
	if err != nil {
		return false, db.WrapError(err)
	}
	for _, h := range hooks {
		if h.ID == except {
			continue
		}
		if other, err := b.openValue(h.URL); err == nil && other == url {
			return true, nil
		}
	}
	return false, nil
}

// sealBearerToken checks that token may be sent to url and encrypts it
// with the secrets key.
func (b *Backend) sealBearerToken(url, token string) (string, error) {
	if err := webhook.ValidateBearerToken(token); err != nil {
		return "", err //nolint:wrapcheck
	}
	if err := webhook.ValidateBearerURL(url, b.webhookAllowlist()); err != nil {
		return "", err //nolint:wrapcheck
	}
	return b.sealValue("bearer token", token)
}

// clearURL returns a stored URL in clear, for a caller that shows it. A
// URL that cannot be decrypted gives a short text that says so.
func (b *Backend) clearURL(stored string) string {
	url, err := b.openValue(stored)
	if err != nil {
		return urlUnavailable
	}
	return url
}

// Webhook returns a webhook for a repository. Its URL is in clear.
func (b *Backend) Webhook(ctx context.Context, repo proto.Repository, id int64) (webhook.Hook, error) {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	var wh webhook.Hook
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		h, err := datastore.GetWebhookByID(ctx, tx, repo.ID(), id)
		if err != nil {
			return db.WrapError(err)
		}
		events, err := datastore.GetWebhookEventsByWebhookID(ctx, tx, id)
		if err != nil {
			return db.WrapError(err)
		}

		h.URL = b.clearURL(h.URL)
		wh = webhook.Hook{
			Webhook:     h,
			ContentType: webhook.ContentType(h.ContentType), //nolint:gosec
			Events:      make([]webhook.Event, len(events)),
		}
		for i, e := range events {
			wh.Events[i] = webhook.Event(e.Event)
		}

		return nil
	}); err != nil {
		return webhook.Hook{}, db.WrapError(err)
	}

	return wh, nil
}

// ListWebhooks lists webhooks for a repository.
func (b *Backend) ListWebhooks(ctx context.Context, repo proto.Repository) ([]webhook.Hook, error) {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	var webhooks []models.Webhook
	webhookEvents := map[int64][]models.WebhookEvent{}
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		webhooks, err = datastore.GetWebhooksByRepoID(ctx, tx, repo.ID())
		if err != nil {
			return err
		}

		for _, h := range webhooks {
			events, err := datastore.GetWebhookEventsByWebhookID(ctx, tx, h.ID)
			if err != nil {
				return err
			}
			webhookEvents[h.ID] = events
		}

		return nil
	}); err != nil {
		return nil, db.WrapError(err)
	}

	hooks := make([]webhook.Hook, len(webhooks))
	for i, h := range webhooks {
		events := make([]webhook.Event, len(webhookEvents[h.ID]))
		for i, e := range webhookEvents[h.ID] {
			events[i] = webhook.Event(e.Event)
		}

		h.URL = b.clearURL(h.URL)
		hooks[i] = webhook.Hook{
			Webhook:     h,
			ContentType: webhook.ContentType(h.ContentType), //nolint:gosec
			Events:      events,
		}
	}

	return hooks, nil
}

// UpdateWebhook updates a webhook.
func (b *Backend) UpdateWebhook(ctx context.Context, repo proto.Repository, id int64, url string, contentType webhook.ContentType, updatedEvents []webhook.Event, active bool, opts WebhookOptions) error {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	current, err := datastore.GetWebhookByID(ctx, dbx, repo.ID(), id)
	if err != nil {
		return db.WrapError(err)
	}
	// The stored URL is encrypted. Compare with it in clear.
	currentURL, err := b.openValue(current.URL)
	if err != nil {
		b.logger.Error("cannot open webhook URL", "webhook", id, "err", err)
		return errURLSealed
	}
	moved := url != currentURL

	// A token goes to whatever URL the webhook has. So only those who may
	// set a token may change it, clear it, or move its webhook.
	if (opts.BearerToken != nil || (current.BearerToken != "" && moved)) && !IsServerAdmin(ctx, b.cfg) {
		return proto.ErrUnauthorized
	}

	// Check a new URL to prevent SSRF attacks. A URL that stays the same
	// is not checked again, so a webhook whose host has gone can still be
	// switched off. Every delivery checks the address it dials anyway.
	storedURL := current.URL
	if moved {
		if err := webhook.ValidateWebhookURLWithAllowlist(url, b.webhookAllowlist()); err != nil {
			return err
		}
		if storedURL, err = b.sealValue("webhook URL", url); err != nil {
			return err
		}
	}

	format := opts.Format
	if format == "" {
		format = webhook.FormatOf(current.Format)
	}
	if err := webhook.ValidateFormat(format, updatedEvents, contentType); err != nil {
		return err //nolint:wrapcheck
	}

	// The token is checked against the URL when it is set, and when the
	// URL of a webhook that keeps its token changes.
	sealed := current.BearerToken
	switch {
	case opts.BearerToken != nil && *opts.BearerToken == "":
		sealed = ""
	case opts.BearerToken != nil:
		if sealed, err = b.sealBearerToken(url, *opts.BearerToken); err != nil {
			return err
		}
	case sealed != "" && moved:
		if err := webhook.ValidateBearerURL(url, b.webhookAllowlist()); err != nil {
			return err //nolint:wrapcheck
		}
	}

	// The stored secret is kept as it is unless a new one is given.
	secret := current.Secret
	if opts.Secret != nil {
		secret = ""
		if *opts.Secret != "" {
			if secret, err = b.sealSecret(*opts.Secret); err != nil {
				return err
			}
		}
	}

	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		if moved {
			taken, err := b.urlTaken(ctx, tx, repo.ID(), url, id)
			if err != nil {
				return err
			}
			if taken {
				return db.ErrDuplicateKey
			}
		}
		if err := datastore.UpdateWebhookByID(ctx, tx, repo.ID(), id, storedURL, secret, int(contentType), active); err != nil {
			return db.WrapError(err)
		}
		if err := datastore.UpdateWebhookFormat(ctx, tx, repo.ID(), id, format.String()); err != nil {
			return db.WrapError(err)
		}
		if opts.BearerToken != nil {
			if err := datastore.UpdateWebhookBearerToken(ctx, tx, repo.ID(), id, sealed); err != nil {
				return db.WrapError(err)
			}
		}

		currentEvents, err := datastore.GetWebhookEventsByWebhookID(ctx, tx, id)
		if err != nil {
			return db.WrapError(err)
		}

		// Delete events that are no longer in the list.
		toBeDeleted := make([]int64, 0)
		for _, e := range currentEvents {
			found := false
			for _, ne := range updatedEvents {
				if int(ne) == e.Event {
					found = true
					break
				}
			}
			if !found {
				toBeDeleted = append(toBeDeleted, e.ID)
			}
		}

		if err := datastore.DeleteWebhookEventsByID(ctx, tx, toBeDeleted); err != nil {
			return db.WrapError(err)
		}

		// Prune events that are already in the list.
		newEvents := make([]int, 0)
		for _, e := range updatedEvents {
			found := false
			for _, ne := range currentEvents {
				if int(e) == ne.Event {
					found = true
					break
				}
			}
			if !found {
				newEvents = append(newEvents, int(e))
			}
		}

		if err := datastore.CreateWebhookEvents(ctx, tx, id, newEvents); err != nil {
			return db.WrapError(err)
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

// DeleteWebhook deletes a webhook for a repository.
func (b *Backend) DeleteWebhook(ctx context.Context, repo proto.Repository, id int64) error {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	return dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		_, err := datastore.GetWebhookByID(ctx, tx, repo.ID(), id)
		if err != nil {
			return db.WrapError(err)
		}
		if err := datastore.DeleteWebhookForRepoByID(ctx, tx, repo.ID(), id); err != nil {
			return db.WrapError(err)
		}

		return nil
	})
}

// ListWebhookDeliveries lists webhook deliveries for a webhook belonging to
// the given repository.
//
// The webhook is resolved scoped to the repository, so a caller authorized
// only for repo A cannot read deliveries of a webhook owned by repo B.
func (b *Backend) ListWebhookDeliveries(ctx context.Context, repo proto.Repository, id int64) ([]webhook.Delivery, error) {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	var deliveries []models.WebhookDelivery
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		if _, err := datastore.GetWebhookByID(ctx, tx, repo.ID(), id); err != nil {
			return db.WrapError(err)
		}

		var err error
		deliveries, err = datastore.ListWebhookDeliveriesByWebhookID(ctx, tx, id)
		if err != nil {
			return db.WrapError(err)
		}

		return nil
	}); err != nil {
		return nil, db.WrapError(err)
	}

	ds := make([]webhook.Delivery, len(deliveries))
	for i, d := range deliveries {
		d.RequestURL = b.clearURL(d.RequestURL)
		ds[i] = webhook.Delivery{
			WebhookDelivery: d,
			Event:           webhook.Event(d.Event),
		}
	}

	return ds, nil
}

// RedeliverWebhookDelivery queues a recorded delivery to be sent again. The
// webhook worker in the server sends it.
func (b *Backend) RedeliverWebhookDelivery(ctx context.Context, repo proto.Repository, id int64, delID uuid.UUID) error {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	var delivery models.WebhookDelivery
	var wh models.Webhook
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		wh, err = datastore.GetWebhookByID(ctx, tx, repo.ID(), id)
		if err != nil {
			return db.WrapError(err)
		}

		delivery, err = datastore.GetWebhookDeliveryByID(ctx, tx, id, delID)
		if err != nil {
			return db.WrapError(err)
		}

		return nil
	}); err != nil {
		return db.WrapError(err)
	}

	b.logger.Info("redelivering webhook delivery", "webhook", id, "delivery", delID)

	return webhook.Redeliver(ctx, wh, delivery)
}

// ListPendingWebhookDeliveries lists the queued deliveries of a webhook
// belonging to the given repository: those not yet sent, and those waiting
// for a retry.
func (b *Backend) ListPendingWebhookDeliveries(ctx context.Context, repo proto.Repository, id int64) ([]webhook.Pending, error) {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	var items []models.WebhookQueueItem
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		if _, err := datastore.GetWebhookByID(ctx, tx, repo.ID(), id); err != nil {
			return db.WrapError(err)
		}

		var err error
		items, err = datastore.ListWebhookQueueItemsByWebhookID(ctx, tx, id)
		return db.WrapError(err)
	}); err != nil {
		return nil, db.WrapError(err)
	}

	ps := make([]webhook.Pending, len(items))
	for i, it := range items {
		ps[i] = webhook.Pending{WebhookQueueItem: it, Event: webhook.Event(it.Event)}
	}
	return ps, nil
}

// WebhookDelivery returns a webhook delivery for a webhook belonging to the
// given repository.
//
// The webhook is resolved scoped to the repository, so a caller authorized
// only for repo A cannot read a delivery of a webhook owned by repo B.
// Deliveries expose the full request URL, headers, and body, so this scoping
// is what keeps them from leaking across repositories.
func (b *Backend) WebhookDelivery(ctx context.Context, repo proto.Repository, webhookID int64, id uuid.UUID) (webhook.Delivery, error) {
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)

	var delivery webhook.Delivery
	if err := dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		if _, err := datastore.GetWebhookByID(ctx, tx, repo.ID(), webhookID); err != nil {
			return db.WrapError(err)
		}

		d, err := datastore.GetWebhookDeliveryByID(ctx, tx, webhookID, id)
		if err != nil {
			return db.WrapError(err)
		}

		d.RequestURL = b.clearURL(d.RequestURL)
		delivery = webhook.Delivery{
			WebhookDelivery: d,
			Event:           webhook.Event(d.Event),
		}

		return nil
	}); err != nil {
		return webhook.Delivery{}, db.WrapError(err)
	}

	return delivery, nil
}
