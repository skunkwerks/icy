package store

import (
	"context"

	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/models"
)

// ReleaseStore is the interface for release files.
type ReleaseStore interface {
	// CreateReleaseAsset adds a file to a release. A userID of 0 or less
	// records no uploader. A file that already exists under the same
	// repository, tag and name gives db.ErrDuplicateKey. commitID is the
	// commit the tag points at now.
	CreateReleaseAsset(ctx context.Context, h db.Handler, repoID, userID int64, tag, name string, size int64, sha256, commitID string) (models.ReleaseAsset, error)
	GetReleaseAsset(ctx context.Context, h db.Handler, repoID int64, tag, name string) (models.ReleaseAsset, error)
	// GetReleaseAssets returns every file of a repository, ordered by tag
	// and then name.
	GetReleaseAssets(ctx context.Context, h db.Handler, repoID int64) ([]models.ReleaseAsset, error)
	// GetReleaseAssetsByTag returns the files of one release, ordered by
	// name.
	GetReleaseAssetsByTag(ctx context.Context, h db.Handler, repoID int64, tag string) ([]models.ReleaseAsset, error)
	DeleteReleaseAsset(ctx context.Context, h db.Handler, repoID, id int64) error
}
