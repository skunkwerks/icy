package models

import (
	"database/sql"
	"time"
)

// ReleaseAsset is one file attached to a tag of a repository. UserID is
// the uploader and is empty once that user is deleted. CommitID is the
// commit the tag pointed at on upload, and is empty for an older file.
type ReleaseAsset struct {
	ID        int64         `db:"id"`
	RepoID    int64         `db:"repo_id"`
	UserID    sql.NullInt64 `db:"user_id"`
	Tag       string        `db:"tag"`
	Name      string        `db:"name"`
	Size      int64         `db:"size"`
	SHA256    string        `db:"sha256"`
	CreatedAt time.Time     `db:"created_at"`
	CommitID  string        `db:"commit_id"`
}
