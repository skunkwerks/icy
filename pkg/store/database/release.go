package database

import (
	"context"
	"database/sql"

	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/models"
	"github.com/skunkwerks/icy/pkg/store"
)

type releaseStore struct{}

var _ store.ReleaseStore = (*releaseStore)(nil)

// CreateReleaseAsset implements store.ReleaseStore.
func (*releaseStore) CreateReleaseAsset(ctx context.Context, h db.Handler, repoID, userID int64, tag, name string, size int64, sha256, commitID string) (models.ReleaseAsset, error) {
	uid := sql.NullInt64{Int64: userID, Valid: userID > 0}
	query := h.Rebind(`INSERT INTO release_assets (repo_id, user_id, tag, name, size, sha256, commit_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP) RETURNING id;`)
	var id int64
	if err := h.GetContext(ctx, &id, query, repoID, uid, tag, name, size, sha256, commitID); err != nil {
		return models.ReleaseAsset{}, db.WrapError(err)
	}

	var m models.ReleaseAsset
	err := h.GetContext(ctx, &m, h.Rebind(`SELECT * FROM release_assets WHERE id = ?;`), id)
	return m, db.WrapError(err)
}

// GetReleaseAsset implements store.ReleaseStore.
func (*releaseStore) GetReleaseAsset(ctx context.Context, h db.Handler, repoID int64, tag, name string) (models.ReleaseAsset, error) {
	var m models.ReleaseAsset
	query := h.Rebind(`SELECT * FROM release_assets WHERE repo_id = ? AND tag = ? AND name = ?;`)
	err := h.GetContext(ctx, &m, query, repoID, tag, name)
	return m, db.WrapError(err)
}

// GetReleaseAssets implements store.ReleaseStore.
func (*releaseStore) GetReleaseAssets(ctx context.Context, h db.Handler, repoID int64) ([]models.ReleaseAsset, error) {
	var m []models.ReleaseAsset
	query := h.Rebind(`SELECT * FROM release_assets WHERE repo_id = ? ORDER BY tag, name;`)
	err := h.SelectContext(ctx, &m, query, repoID)
	return m, db.WrapError(err)
}

// GetReleaseAssetsByTag implements store.ReleaseStore.
func (*releaseStore) GetReleaseAssetsByTag(ctx context.Context, h db.Handler, repoID int64, tag string) ([]models.ReleaseAsset, error) {
	var m []models.ReleaseAsset
	query := h.Rebind(`SELECT * FROM release_assets WHERE repo_id = ? AND tag = ? ORDER BY name;`)
	err := h.SelectContext(ctx, &m, query, repoID, tag)
	return m, db.WrapError(err)
}

// DeleteReleaseAsset implements store.ReleaseStore.
func (*releaseStore) DeleteReleaseAsset(ctx context.Context, h db.Handler, repoID, id int64) error {
	query := h.Rebind(`DELETE FROM release_assets WHERE repo_id = ? AND id = ?;`)
	_, err := h.ExecContext(ctx, query, repoID, id)
	return db.WrapError(err)
}
