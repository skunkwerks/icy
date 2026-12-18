package backend

import (
	"context"
	"fmt"

	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/secrets"
)

// CheckSecretsKey looks at the bearer tokens of webhooks when the server
// starts, and logs what the server cannot do with the keys it was given.
// The keys come from the environment. Icy never makes one and never writes
// one to disk.
//
// A missing key never stops the server. It only affects webhooks with
// bearer tokens: their deliveries fail, and nothing is sent without its
// token.
func (b *Backend) CheckSecretsKey(ctx context.Context) error {
	hooks, err := b.store.ListWebhooksWithBearerToken(ctx, b.db)
	if err != nil {
		return db.WrapError(err)
	}
	if len(hooks) == 0 {
		return nil
	}

	keys, err := b.cfg.Secrets()
	if err != nil {
		return err //nolint:wrapcheck
	}
	if !keys.HasCurrent() && len(keys.Old) == 0 {
		b.logger.Error(secrets.EnvKey+" is not set and webhooks have bearer tokens. "+
			"Their deliveries fail until the server is started with the key that sealed them",
			"webhooks", len(hooks))
		return nil
	}

	old := 0
	for _, h := range hooks {
		_, usedOld, err := keys.OpenWith(h.BearerToken)
		switch {
		case err != nil:
			b.logger.Warn("webhook bearer token cannot be opened with the secrets key", "webhook", h.ID)
		case usedOld:
			old++
		}
	}
	if old > 0 {
		b.logger.Info("bearer tokens are sealed with the old secrets key, run `icy admin rotate-secrets-key`", "tokens", old)
	}
	return nil
}

// RotateSecretsKey seals with the current key every bearer token that only
// the old key opens, in one transaction. It returns how many it sealed.
//
// To change the key, start the server with the new key as the current one
// and the key it replaces as the old one. The server then seals new tokens
// with the new key and opens both, so nothing can be stored with the old
// key while this runs. A token that neither key opens stops it, and nothing
// is changed.
func (b *Backend) RotateSecretsKey(ctx context.Context) (int, error) {
	keys, err := b.cfg.Secrets()
	if err != nil {
		return 0, err //nolint:wrapcheck
	}
	if !keys.HasCurrent() {
		return 0, secrets.ErrNoKey
	}

	n := 0
	err = b.db.TransactionContext(ctx, func(tx *db.Tx) error {
		n = 0
		hooks, err := b.store.ListWebhooksWithBearerToken(ctx, tx)
		if err != nil {
			return db.WrapError(err)
		}
		for _, h := range hooks {
			token, usedOld, err := keys.OpenWith(h.BearerToken)
			if err != nil {
				return fmt.Errorf("webhook %d: %w", h.ID, err)
			}
			if !usedOld {
				continue
			}
			sealed, err := keys.Seal(token)
			if err != nil {
				return err //nolint:wrapcheck
			}
			if err := b.store.UpdateWebhookBearerToken(ctx, tx, h.RepoID, h.ID, sealed); err != nil {
				return db.WrapError(err)
			}
			n++
		}
		return nil
	})
	return n, err
}
