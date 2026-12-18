package backend

import (
	"context"
	"errors"
	"fmt"

	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/secrets"
)

// ErrNoSecretsKey is returned when the server was given no secrets key. The
// server does not start without one.
var ErrNoSecretsKey = fmt.Errorf("%w. Icy encrypts webhook URLs, tokens and signing secrets with it. "+
	"Make a key with `icy admin generate-secrets-key` and start the server with it in %s",
	secrets.ErrNoKey, secrets.EnvKey)

// storedValue is one value in the database that is encrypted with the
// secrets key, or should be.
type storedValue struct {
	// what says which value it is, for an error.
	what  string
	value string
	save  func(value string) error
}

// storedValues lists every such value: the URL, the signing secret and the
// bearer token of each webhook, and the URL of each entry of the delivery
// log.
func (b *Backend) storedValues(ctx context.Context, tx *db.Tx) ([]storedValue, error) {
	hooks, err := b.store.ListAllWebhooks(ctx, tx)
	if err != nil {
		return nil, db.WrapError(err)
	}
	var values []storedValue
	for _, h := range hooks {
		values = append(values, storedValue{
			what:  fmt.Sprintf("URL of webhook %d", h.ID),
			value: h.URL,
			save:  func(v string) error { return b.store.UpdateWebhookURL(ctx, tx, h.RepoID, h.ID, v) },
		})
		if h.Secret != "" {
			values = append(values, storedValue{
				what:  fmt.Sprintf("signing secret of webhook %d", h.ID),
				value: h.Secret,
				save:  func(v string) error { return b.store.UpdateWebhookSecret(ctx, tx, h.RepoID, h.ID, v) },
			})
		}
		if h.BearerToken != "" {
			values = append(values, storedValue{
				what:  fmt.Sprintf("bearer token of webhook %d", h.ID),
				value: h.BearerToken,
				save:  func(v string) error { return b.store.UpdateWebhookBearerToken(ctx, tx, h.RepoID, h.ID, v) },
			})
		}
	}

	deliveries, err := b.store.ListWebhookDeliveryURLs(ctx, tx)
	if err != nil {
		return nil, db.WrapError(err)
	}
	for _, d := range deliveries {
		values = append(values, storedValue{
			what:  "URL of delivery " + d.ID.String(),
			value: d.RequestURL,
			save:  func(v string) error { return b.store.UpdateWebhookDeliveryURL(ctx, tx, d.ID, v) },
		})
	}
	return values, nil
}

// CheckSecretsKey is run when the server starts. It returns ErrNoSecretsKey
// when the server was given no key, and the server then does not start. The
// key comes from the environment. Icy never makes one and never writes one
// to disk.
//
// A value that was stored in clear, before values were encrypted, is sealed
// here. A value that the keys cannot open is logged, and so is one that is
// still sealed with the old key.
func (b *Backend) CheckSecretsKey(ctx context.Context) error {
	keys, err := b.cfg.Secrets()
	if err != nil {
		return err //nolint:wrapcheck
	}
	if !keys.HasCurrent() {
		return ErrNoSecretsKey
	}

	var sealedNow, old, lost int
	if err := b.db.TransactionContext(ctx, func(tx *db.Tx) error {
		sealedNow, old, lost = 0, 0, 0
		values, err := b.storedValues(ctx, tx)
		if err != nil {
			return err
		}
		for _, v := range values {
			if !secrets.IsSealed(v.value) {
				sealed, err := keys.Seal([]byte(v.value))
				if err != nil {
					return err //nolint:wrapcheck
				}
				if err := v.save(sealed); err != nil {
					return db.WrapError(err)
				}
				sealedNow++
				continue
			}
			_, usedOld, err := keys.OpenWith(v.value)
			switch {
			case err != nil:
				lost++
			case usedOld:
				old++
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if sealedNow > 0 {
		b.logger.Info("encrypted webhook values that were stored in clear", "values", sealedNow)
	}
	if lost > 0 {
		b.logger.Warn("webhook values cannot be opened with the secrets key. Their webhooks are not sent", "values", lost)
	}
	if old > 0 {
		b.logger.Info("webhook values are sealed with the old secrets key, run `icy admin rotate-secrets-key`", "values", old)
	}
	return nil
}

// RotateSecretsKey seals with the current key every stored value that only
// the old key opens, in one transaction. It returns how many values it
// sealed. A value that is still stored in clear is sealed too.
//
// To change the key, start the server with the new key as the current one
// and the key it replaces as the old one. The server then seals new values
// with the new key and opens both, so nothing can be stored with the old
// key while this runs. A value that neither key opens stops it, and nothing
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
		values, err := b.storedValues(ctx, tx)
		if err != nil {
			return err
		}
		for _, v := range values {
			plaintext := []byte(v.value)
			if secrets.IsSealed(v.value) {
				var usedOld bool
				if plaintext, usedOld, err = keys.OpenWith(v.value); err != nil {
					return fmt.Errorf("%s: %w", v.what, err)
				}
				if !usedOld {
					continue
				}
			}
			sealed, err := keys.Seal(plaintext)
			if err != nil {
				return err //nolint:wrapcheck
			}
			if err := v.save(sealed); err != nil {
				return db.WrapError(err)
			}
			n++
		}
		return nil
	})
	return n, err
}

// sealValue encrypts a value with the current secrets key. what says which
// value it is, for the error when the server has no key.
func (b *Backend) sealValue(what, value string) (string, error) {
	keys, err := b.cfg.Secrets()
	if err != nil {
		return "", err //nolint:wrapcheck
	}
	sealed, err := keys.Seal([]byte(value))
	if errors.Is(err, secrets.ErrNoKey) {
		return "", fmt.Errorf("cannot store the %s: the server has no secrets key, start it with %s set", what, secrets.EnvKey)
	}
	return sealed, err //nolint:wrapcheck
}

// openValue returns a stored value in clear. A value that is not sealed is
// from before values were encrypted, and is returned as it is.
func (b *Backend) openValue(stored string) (string, error) {
	if !secrets.IsSealed(stored) {
		return stored, nil
	}
	keys, err := b.cfg.Secrets()
	if err != nil {
		return "", err //nolint:wrapcheck
	}
	plaintext, err := keys.Open(stored)
	if err != nil {
		return "", err //nolint:wrapcheck
	}
	return string(plaintext), nil
}
