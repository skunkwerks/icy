package backend

import (
	"context"
	"fmt"

	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/secrets"
)

// CheckSecretsKey looks at the secrets of webhooks when the server starts:
// their bearer tokens and the secrets that sign their payloads. It logs
// what the server cannot do with the keys it was given. The keys come from
// the environment. Icy never makes one and never writes one to disk.
//
// A signing secret that was stored in clear, before they were encrypted,
// is sealed here once there is a key. Until then it keeps working.
//
// A missing key never stops the server. It only affects webhooks with a
// sealed secret or token: their deliveries fail, and nothing is sent
// without its token or its signature.
func (b *Backend) CheckSecretsKey(ctx context.Context) error {
	keys, err := b.cfg.Secrets()
	if err != nil {
		return err //nolint:wrapcheck
	}

	var sealed []string
	inClear := 0
	if err := b.db.TransactionContext(ctx, func(tx *db.Tx) error {
		sealed, inClear = nil, 0
		withToken, err := b.store.ListWebhooksWithBearerToken(ctx, tx)
		if err != nil {
			return db.WrapError(err)
		}
		for _, h := range withToken {
			sealed = append(sealed, h.BearerToken)
		}
		withSecret, err := b.store.ListWebhooksWithSecret(ctx, tx)
		if err != nil {
			return db.WrapError(err)
		}
		for _, h := range withSecret {
			switch {
			case secrets.IsSealed(h.Secret):
				sealed = append(sealed, h.Secret)
			case !keys.HasCurrent():
				inClear++
			default:
				value, err := keys.Seal([]byte(h.Secret))
				if err != nil {
					return err //nolint:wrapcheck
				}
				if err := b.store.UpdateWebhookSecret(ctx, tx, h.RepoID, h.ID, value); err != nil {
					return db.WrapError(err)
				}
				inClear++
			}
		}
		return nil
	}); err != nil {
		return err
	}

	switch {
	case inClear > 0 && keys.HasCurrent():
		b.logger.Info("encrypted webhook signing secrets that were stored in clear", "secrets", inClear)
	case inClear > 0:
		b.logger.Warn("webhook signing secrets are stored in clear. Start the server with "+secrets.EnvKey+" to encrypt them",
			"secrets", inClear)
	}

	if len(sealed) == 0 {
		return nil
	}
	if !keys.HasCurrent() && len(keys.Old) == 0 {
		b.logger.Error(secrets.EnvKey+" is not set and webhooks have encrypted tokens or signing secrets. "+
			"Their deliveries fail until the server is started with the key that sealed them",
			"values", len(sealed))
		return nil
	}

	old, lost := 0, 0
	for _, value := range sealed {
		_, usedOld, err := keys.OpenWith(value)
		switch {
		case err != nil:
			lost++
		case usedOld:
			old++
		}
	}
	if lost > 0 {
		b.logger.Warn("webhook tokens or signing secrets cannot be opened with the secrets key", "values", lost)
	}
	if old > 0 {
		b.logger.Info("webhook tokens or signing secrets are sealed with the old secrets key, run `icy admin rotate-secrets-key`", "values", old)
	}
	return nil
}

// RotateSecretsKey seals with the current key every bearer token and every
// signing secret that only the old key opens, in one transaction. It
// returns how many values it sealed.
//
// To change the key, start the server with the new key as the current one
// and the key it replaces as the old one. The server then seals new values
// with the new key and opens both, so nothing can be stored with the old
// key while this runs. A value that neither key opens stops it, and nothing
// is changed. A signing secret that is still stored in clear is sealed too.
func (b *Backend) RotateSecretsKey(ctx context.Context) (int, error) {
	keys, err := b.cfg.Secrets()
	if err != nil {
		return 0, err //nolint:wrapcheck
	}
	if !keys.HasCurrent() {
		return 0, secrets.ErrNoKey
	}

	// reseal returns the value sealed with the current key, or "" when
	// it already is.
	reseal := func(value string) (string, error) {
		plaintext, usedOld, err := keys.OpenWith(value)
		if err != nil {
			return "", err //nolint:wrapcheck
		}
		if !usedOld {
			return "", nil
		}
		return keys.Seal(plaintext) //nolint:wrapcheck
	}

	n := 0
	err = b.db.TransactionContext(ctx, func(tx *db.Tx) error {
		n = 0
		withToken, err := b.store.ListWebhooksWithBearerToken(ctx, tx)
		if err != nil {
			return db.WrapError(err)
		}
		for _, h := range withToken {
			sealed, err := reseal(h.BearerToken)
			if err != nil {
				return fmt.Errorf("bearer token of webhook %d: %w", h.ID, err)
			}
			if sealed == "" {
				continue
			}
			if err := b.store.UpdateWebhookBearerToken(ctx, tx, h.RepoID, h.ID, sealed); err != nil {
				return db.WrapError(err)
			}
			n++
		}

		withSecret, err := b.store.ListWebhooksWithSecret(ctx, tx)
		if err != nil {
			return db.WrapError(err)
		}
		for _, h := range withSecret {
			var sealed string
			if secrets.IsSealed(h.Secret) {
				sealed, err = reseal(h.Secret)
			} else {
				sealed, err = keys.Seal([]byte(h.Secret))
			}
			if err != nil {
				return fmt.Errorf("signing secret of webhook %d: %w", h.ID, err)
			}
			if sealed == "" {
				continue
			}
			if err := b.store.UpdateWebhookSecret(ctx, tx, h.RepoID, h.ID, sealed); err != nil {
				return db.WrapError(err)
			}
			n++
		}
		return nil
	})
	return n, err
}
