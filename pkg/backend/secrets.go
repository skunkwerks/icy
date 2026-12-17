package backend

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/secrets"
)

// secretsKeyPath returns the path of the key that seals webhook bearer
// tokens.
func (b *Backend) secretsKeyPath() string {
	return secrets.KeyPath(b.cfg.DataPath)
}

// EnsureSecretsKey creates the secrets key file in the data directory if it
// does not exist. It does not create one while webhooks have tokens sealed
// with a key that has gone missing, since a new key could never open them.
//
// A missing or damaged key never stops the server. It only affects webhooks
// with bearer tokens: their deliveries fail, and nothing is sent without
// its token. The problem is logged with what to do about it, and the
// commands that clear a token need the server to be running.
func (b *Backend) EnsureSecretsKey(ctx context.Context) error {
	path := b.secretsKeyPath()
	hooks, err := b.store.ListWebhooksWithBearerToken(ctx, b.db)
	if err != nil {
		return db.WrapError(err)
	}

	key, err := secrets.LoadKey(path)
	switch {
	case errors.Is(err, secrets.ErrNoKey) && len(hooks) > 0:
		b.logger.Error("the secrets key file is missing and webhooks have bearer tokens sealed with it. "+
			"Their deliveries fail until the key file is restored from a backup. "+
			"Or clear each token with `repo webhook update --no-bearer`, restart, and set the tokens again",
			"path", path, "webhooks", len(hooks))
		return nil
	case errors.Is(err, secrets.ErrNoKey):
		if _, created, err := secrets.LoadOrCreateKey(path); err != nil {
			return err //nolint:wrapcheck
		} else if created {
			b.logger.Info("created secrets key", "path", path)
		}
		return nil
	case err != nil:
		b.logger.Error("the secrets key file cannot be used. No bearer token can be stored or sent until it is put right",
			"path", path, "webhooks", len(hooks), "err", err)
		return nil
	}

	for _, h := range hooks {
		if _, err := secrets.Decrypt(key, h.BearerToken); err != nil {
			b.logger.Warn("webhook bearer token cannot be opened with the secrets key", "webhook", h.ID, "path", path)
		}
	}
	return nil
}

// RotateSecretsKey seals every webhook bearer token with a new key, in one
// transaction, and then replaces the key file. It returns how many tokens it
// sealed again.
//
// The server should be stopped first. If it is not, it can store a token
// while this runs, sealed with the old key. A second pass after the key
// file is replaced seals those again. The server does the same for a token
// that it stores after that, see resealIfKeyChanged.
func (b *Backend) RotateSecretsKey(ctx context.Context) (int, error) {
	path := b.secretsKeyPath()
	oldKey, err := secrets.LoadKey(path)
	if err != nil {
		return 0, err //nolint:wrapcheck
	}
	newKey, err := secrets.NewKey()
	if err != nil {
		return 0, err //nolint:wrapcheck
	}

	// Write the new key next to the old one first, so it is safe on disk
	// before any token depends on it.
	next := path + ".new"
	if err := secrets.WriteKey(next, newKey); err != nil {
		return 0, err //nolint:wrapcheck
	}

	n, err := b.resealTokens(ctx, oldKey, newKey)
	if err != nil {
		os.Remove(next) //nolint:errcheck
		return 0, err
	}

	if err := os.Rename(next, path); err != nil {
		return n, fmt.Errorf("tokens are sealed with the new key in %s, move it to %s: %w", next, path, err)
	}

	late, err := b.resealTokens(ctx, oldKey, newKey)
	if err != nil {
		return n, fmt.Errorf("the key is replaced, but a token stored during the rotation is still sealed with the old one: %w", err)
	}
	return n + late, nil
}

// resealTokens seals with newKey every bearer token that newKey cannot
// open yet, in one transaction. It returns how many it sealed. A token that
// oldKey cannot open either stops it, and nothing is changed.
func (b *Backend) resealTokens(ctx context.Context, oldKey, newKey []byte) (int, error) {
	n := 0
	err := b.db.TransactionContext(ctx, func(tx *db.Tx) error {
		n = 0
		hooks, err := b.store.ListWebhooksWithBearerToken(ctx, tx)
		if err != nil {
			return db.WrapError(err)
		}
		for _, h := range hooks {
			if _, err := secrets.Decrypt(newKey, h.BearerToken); err == nil {
				continue
			}
			token, err := secrets.Decrypt(oldKey, h.BearerToken)
			if err != nil {
				return fmt.Errorf("webhook %d: %w", h.ID, err)
			}
			sealed, err := secrets.Encrypt(newKey, token)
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
