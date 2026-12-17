package migrate

import (
	"context"

	"github.com/skunkwerks/icy/pkg/db"
)

const (
	releaseCommitName    = "release_commit"
	releaseCommitVersion = 7
)

// releaseCommit adds the commit that a tag pointed at when a release file
// was uploaded. A tag can move later, and this says what the file was built
// from. It is empty for files uploaded before the column existed.
var releaseCommit = Migration{
	Name:    releaseCommitName,
	Version: releaseCommitVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		return migrateUp(ctx, tx, releaseCommitVersion, releaseCommitName)
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		return migrateDown(ctx, tx, releaseCommitVersion, releaseCommitName)
	},
}
