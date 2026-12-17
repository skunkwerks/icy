package migrate

import (
	"context"

	"github.com/skunkwerks/icy/pkg/db"
)

const (
	releaseAssetsName    = "release_assets"
	releaseAssetsVersion = 6
)

// releaseAssets adds the table of release files. A file belongs to one tag
// of one repository and goes when the repository goes. The bytes live on
// disk under the row id, never under the tag or file name.
var releaseAssets = Migration{
	Name:    releaseAssetsName,
	Version: releaseAssetsVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		return migrateUp(ctx, tx, releaseAssetsVersion, releaseAssetsName)
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		return migrateDown(ctx, tx, releaseAssetsVersion, releaseAssetsName)
	},
}
