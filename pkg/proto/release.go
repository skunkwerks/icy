package proto

import (
	"errors"
	"time"
)

// ReleaseAsset is one file attached to a tag of a repository.
type ReleaseAsset struct {
	ID     int64
	RepoID int64
	// UserID is the uploader, or 0 once that user is deleted.
	UserID    int64
	Tag       string
	Name      string
	Size      int64
	SHA256    string
	CreatedAt time.Time
	// Commit is the commit the tag pointed at when the file was uploaded.
	// The tag can move later. It is empty for a file uploaded before the
	// commit was recorded.
	Commit string
}

var (
	// ErrReleasesDisabled is returned when release files are turned off in
	// the server config.
	ErrReleasesDisabled = errors.New("releases are disabled on this server")
	// ErrReleaseAssetExists is returned when a release already has a file
	// of that name. Files are never overwritten.
	ErrReleaseAssetExists = errors.New("release file already exists")
	// ErrReleaseAssetNotFound is returned when a release has no file of
	// that name.
	ErrReleaseAssetNotFound = errors.New("no such file")
	// ErrReleaseNotFound is returned when a tag has no release files.
	ErrReleaseNotFound = errors.New("no such release")
	// ErrReleaseTagNotFound is returned when the repository has no tag of
	// that name.
	ErrReleaseTagNotFound = errors.New("no such tag")
	// ErrInvalidReleaseAssetName is returned for a file name outside the
	// release file name rule.
	ErrInvalidReleaseAssetName = errors.New("invalid release file name")
	// ErrInvalidReleaseTag is returned for a tag name outside the release
	// tag rule.
	ErrInvalidReleaseTag = errors.New("invalid release tag")
	// ErrInvalidReleaseChecksum is returned for a checksum that is not 64
	// hex digits.
	ErrInvalidReleaseChecksum = errors.New("checksum must be 64 hex digits")
	// ErrReleaseAssetTooLarge is returned when an upload is over the size
	// limit.
	ErrReleaseAssetTooLarge = errors.New("release file too large")
	// ErrReleaseChecksumMismatch is returned when the uploaded bytes do not
	// match the checksum given with them.
	ErrReleaseChecksumMismatch = errors.New("checksum does not match the uploaded file")
	// ErrReleaseAssetEmpty is returned for an upload with no bytes.
	ErrReleaseAssetEmpty = errors.New("release file is empty")
)
