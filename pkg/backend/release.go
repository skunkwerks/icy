package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/skunkwerks/icy/git"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/models"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/storage"
)

// releaseAssetNameRE is the release file name rule. File names are a
// single URL segment that needs no escaping and is safe in a
// Content-Disposition header.
var releaseAssetNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,254}$`)

// ValidReleaseAssetName reports whether name follows the release file name
// rule.
func ValidReleaseAssetName(name string) bool {
	return releaseAssetNameRE.MatchString(name)
}

// ValidReleaseTag reports whether tag may name a release. It is a subset of
// what git accepts as a ref name, checked before git is asked anything, so
// a tag can never reach git as an option, a revision expression or a path
// outside refs/tags. No part may end in ".git": such a part in a URL means
// a git request, see the web package.
func ValidReleaseTag(tag string) bool {
	if len(tag) == 0 || len(tag) > 255 || !utf8.ValidString(tag) {
		return false
	}
	if tag == "@" || strings.HasPrefix(tag, "-") ||
		strings.HasPrefix(tag, "/") || strings.HasSuffix(tag, "/") ||
		strings.HasSuffix(tag, ".") ||
		strings.Contains(tag, "//") || strings.Contains(tag, "..") || strings.Contains(tag, "@{") {
		return false
	}
	for _, r := range tag {
		if r == ' ' || unicode.IsControl(r) || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	for _, seg := range strings.Split(tag, "/") {
		if strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".lock") ||
			strings.HasSuffix(strings.ToLower(seg), ".git") {
			return false
		}
	}
	return true
}

// validReleaseChecksum reports whether sum is a sha256 in hex, in either
// case.
func validReleaseChecksum(sum string) bool {
	if len(sum) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(sum)
	return err == nil
}

// releaseTagArgs is the git command line that looks up a release tag. The
// tag only ever appears inside the full ref name, after --end-of-options,
// and show-ref --verify matches that exact ref and nothing else: no
// branch, no HEAD, no commit id, no revision expression.
func releaseTagArgs(tag string) []string {
	return []string{"show-ref", "--verify", "--dereference", "--end-of-options", git.RefsTags + tag}
}

// lookupReleaseTag returns the commit id the tag points at. Annotated tags
// are peeled to their commit.
func lookupReleaseTag(repoPath, tag string) (string, error) {
	if !ValidReleaseTag(tag) {
		return "", proto.ErrInvalidReleaseTag
	}
	out, err := git.NewCommand(releaseTagArgs(tag)...).RunInDir(repoPath)
	if err != nil {
		if strings.Contains(err.Error(), "not a valid ref") {
			return "", proto.ErrReleaseTagNotFound
		}
		return "", err
	}
	var id string
	ref := git.RefsTags + tag
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		oid, name, ok := strings.Cut(line, " ")
		switch {
		case !ok:
		case name == ref && id == "":
			id = oid
		case name == ref+"^{}":
			id = oid
		}
	}
	if id == "" {
		return "", proto.ErrReleaseTagNotFound
	}
	return id, nil
}

// ReleaseTagCommit returns the commit id of a release tag, or
// proto.ErrReleaseTagNotFound when the repository has no such tag.
func (d *Backend) ReleaseTagCommit(_ context.Context, repo proto.Repository, tag string) (string, error) {
	r, err := repo.Open()
	if err != nil {
		return "", err
	}
	return lookupReleaseTag(r.Path, tag)
}

// ReleaseTagCommits returns the commit id of every tag in the repository,
// by tag name, with annotated tags peeled to their commit. It runs git
// once however many tags there are, for a page that lists many releases.
func (d *Backend) ReleaseTagCommits(_ context.Context, repo proto.Repository) (map[string]string, error) {
	r, err := repo.Open()
	if err != nil {
		return nil, err
	}
	out, err := git.NewCommand("show-ref", "--tags", "--dereference").RunInDir(r.Path)
	if err != nil {
		// show-ref fails with no output when there are no tags.
		if len(out) == 0 && strings.Contains(err.Error(), "exit status 1") {
			return map[string]string{}, nil
		}
		return nil, err
	}
	commits := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		oid, ref, ok := strings.Cut(line, " ")
		tag, isTag := strings.CutPrefix(ref, git.RefsTags)
		if !ok || !isTag {
			continue
		}
		// The peeled line of an annotated tag follows its own line.
		if peeled, isPeeled := strings.CutSuffix(tag, "^{}"); isPeeled {
			commits[peeled] = oid
		} else if _, seen := commits[tag]; !seen {
			commits[tag] = oid
		}
	}
	return commits, nil
}

// releaseStorage is where a repository's release files live. Only row ids
// and random names are used below it, never a tag or a file name.
func (d *Backend) releaseStorage(repoID int64) *storage.LocalStorage {
	return storage.NewLocalStorage(d.releaseDir(repoID))
}

func (d *Backend) releaseDir(repoID int64) string {
	return filepath.Join(d.cfg.DataPath, "releases", strconv.FormatInt(repoID, 10))
}

func releaseObjectPath(id int64) string {
	return path.Join("objects", strconv.FormatInt(id, 10))
}

// releaseManifestName is the file written next to archived release files.
const releaseManifestName = "manifest.json"

// archivedReleaseAsset is one entry of that file.
type archivedReleaseAsset struct {
	// Object is the path of the file below the archived directory.
	Object string `json:"object"`
	Tag    string `json:"tag"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Commit is the commit the tag pointed at when the file was uploaded.
	Commit string `json:"commit,omitempty"`
}

// writeReleaseManifest lists the release files of a removed repository in
// dir, the directory its files were moved to.
func writeReleaseManifest(dir string, assets []models.ReleaseAsset) error {
	entries := make([]archivedReleaseAsset, 0, len(assets))
	for _, a := range assets {
		entries = append(entries, archivedReleaseAsset{
			Object: releaseObjectPath(a.ID),
			Tag:    a.Tag,
			Name:   a.Name,
			Size:   a.Size,
			SHA256: a.SHA256,
			Commit: a.CommitID,
		})
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, releaseManifestName), append(data, '\n'), 0o600)
}

func releaseAssetFromModel(m models.ReleaseAsset) proto.ReleaseAsset {
	return proto.ReleaseAsset{
		ID:        m.ID,
		RepoID:    m.RepoID,
		UserID:    m.UserID.Int64,
		Tag:       m.Tag,
		Name:      m.Name,
		Size:      m.Size,
		SHA256:    m.SHA256,
		CreatedAt: m.CreatedAt,
		Commit:    m.CommitID,
	}
}

// capReader fails once more than max bytes have been read. A max of 0 or
// less means no limit.
type capReader struct {
	r   io.Reader
	n   int64
	max int64
}

func (c *capReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.max > 0 && c.n > c.max {
		return n, proto.ErrReleaseAssetTooLarge
	}
	return n, err
}

// CreateReleaseAsset stores body as the file name of the release for tag.
// The tag must exist in the repository and the release must not already
// have a file of that name. The size cap applies to the bytes read, not
// to anything the caller claims. When wantSHA256 is not empty the bytes
// must match it.
func (d *Backend) CreateReleaseAsset(ctx context.Context, repo proto.Repository, user proto.User, tag, name string, body io.Reader, wantSHA256 string) (proto.ReleaseAsset, error) {
	if !d.cfg.Releases.Enabled {
		return proto.ReleaseAsset{}, proto.ErrReleasesDisabled
	}
	if repo == nil || user == nil {
		return proto.ReleaseAsset{}, proto.ErrUnauthorized
	}
	if !ValidReleaseTag(tag) {
		return proto.ReleaseAsset{}, proto.ErrInvalidReleaseTag
	}
	if !ValidReleaseAssetName(name) {
		return proto.ReleaseAsset{}, proto.ErrInvalidReleaseAssetName
	}
	if wantSHA256 != "" && !validReleaseChecksum(wantSHA256) {
		return proto.ReleaseAsset{}, proto.ErrInvalidReleaseChecksum
	}
	wantSHA256 = strings.ToLower(wantSHA256)

	// The tag can move later, so the file keeps the commit it points at
	// now.
	commit, err := d.ReleaseTagCommit(ctx, repo, tag)
	if err != nil {
		return proto.ReleaseAsset{}, err
	}

	// Refuse a duplicate before reading the body. The unique index
	// settles a race between two uploads of the same name.
	switch _, err := d.store.GetReleaseAsset(ctx, d.db, repo.ID(), tag, name); {
	case err == nil:
		return proto.ReleaseAsset{}, proto.ErrReleaseAssetExists
	case !errors.Is(err, db.ErrRecordNotFound):
		return proto.ReleaseAsset{}, err
	}

	strg := d.releaseStorage(repo.ID())
	tmp, err := randomReleaseTempName()
	if err != nil {
		return proto.ReleaseAsset{}, err
	}
	removeTmp := func() {
		if err := strg.Delete(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.logger.Error("failed to remove release temp file", "repo", repo.Name(), "err", err)
		}
	}

	h := sha256.New()
	cr := &capReader{r: body, max: d.cfg.Releases.MaxFileSize}
	size, err := strg.Put(tmp, io.TeeReader(cr, h))
	if err != nil {
		removeTmp()
		if errors.Is(err, proto.ErrReleaseAssetTooLarge) {
			return proto.ReleaseAsset{}, proto.ErrReleaseAssetTooLarge
		}
		return proto.ReleaseAsset{}, fmt.Errorf("store release file: %w", err)
	}
	if size == 0 {
		removeTmp()
		return proto.ReleaseAsset{}, proto.ErrReleaseAssetEmpty
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if wantSHA256 != "" && sum != wantSHA256 {
		removeTmp()
		return proto.ReleaseAsset{}, proto.ErrReleaseChecksumMismatch
	}

	var m models.ReleaseAsset
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		m, err = d.store.CreateReleaseAsset(ctx, tx, repo.ID(), user.ID(), tag, name, size, sum, commit)
		if err != nil {
			return err
		}
		// A failed rename rolls the row back.
		return strg.Rename(tmp, releaseObjectPath(m.ID))
	}); err != nil {
		removeTmp()
		if errors.Is(err, db.ErrDuplicateKey) {
			return proto.ReleaseAsset{}, proto.ErrReleaseAssetExists
		}
		return proto.ReleaseAsset{}, err
	}

	return releaseAssetFromModel(m), nil
}

// releaseTempDir is where an upload is written before it has a row.
const releaseTempDir = "incomplete"

// RemoveStaleReleaseUploads removes the temp files of uploads that did not
// finish, and returns how many it removed. An upload that fails removes its
// own file, but a crash or a kill leaves it behind. Call this only at
// server start, before any upload can be running.
func (d *Backend) RemoveStaleReleaseUploads() (int, error) {
	stale, err := filepath.Glob(filepath.Join(d.cfg.DataPath, "releases", "*", releaseTempDir, "*"))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range stale {
		if err := os.Remove(p); err != nil {
			d.logger.Error("failed to remove an unfinished release upload", "path", p, "err", err)
			continue
		}
		n++
	}
	if n > 0 {
		d.logger.Info("removed unfinished release uploads", "files", n)
	}
	return n, nil
}

func randomReleaseTempName() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return path.Join(releaseTempDir, hex.EncodeToString(b)), nil
}

// ReleaseAssets returns every release file of a repository, ordered by tag
// and then name.
func (d *Backend) ReleaseAssets(ctx context.Context, repo proto.Repository) ([]proto.ReleaseAsset, error) {
	if !d.cfg.Releases.Enabled {
		return nil, proto.ErrReleasesDisabled
	}
	ms, err := d.store.GetReleaseAssets(ctx, d.db, repo.ID())
	if err != nil {
		return nil, err
	}
	assets := make([]proto.ReleaseAsset, 0, len(ms))
	for _, m := range ms {
		assets = append(assets, releaseAssetFromModel(m))
	}
	return assets, nil
}

// OpenReleaseAsset returns a release file and its contents. The caller
// closes the reader. A file stays readable after its tag is deleted.
func (d *Backend) OpenReleaseAsset(ctx context.Context, repo proto.Repository, tag, name string) (proto.ReleaseAsset, io.ReadSeekCloser, error) {
	m, err := d.releaseAssetRow(ctx, repo, tag, name)
	if err != nil {
		return proto.ReleaseAsset{}, nil, err
	}
	f, err := d.releaseStorage(repo.ID()).Open(releaseObjectPath(m.ID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			d.logger.Error("release file missing on disk", "repo", repo.Name(), "id", m.ID)
			return proto.ReleaseAsset{}, nil, proto.ErrReleaseAssetNotFound
		}
		return proto.ReleaseAsset{}, nil, err
	}
	return releaseAssetFromModel(m), f, nil
}

func (d *Backend) releaseAssetRow(ctx context.Context, repo proto.Repository, tag, name string) (models.ReleaseAsset, error) {
	if !d.cfg.Releases.Enabled {
		return models.ReleaseAsset{}, proto.ErrReleasesDisabled
	}
	if !ValidReleaseTag(tag) {
		return models.ReleaseAsset{}, proto.ErrInvalidReleaseTag
	}
	if !ValidReleaseAssetName(name) {
		return models.ReleaseAsset{}, proto.ErrInvalidReleaseAssetName
	}
	m, err := d.store.GetReleaseAsset(ctx, d.db, repo.ID(), tag, name)
	if errors.Is(err, db.ErrRecordNotFound) {
		return models.ReleaseAsset{}, proto.ErrReleaseAssetNotFound
	}
	return m, err
}

// DeleteReleaseAsset removes one file from a release. The row goes first:
// a file left on disk is harmless, a row without a file is not.
func (d *Backend) DeleteReleaseAsset(ctx context.Context, repo proto.Repository, tag, name string) error {
	m, err := d.releaseAssetRow(ctx, repo, tag, name)
	if err != nil {
		return err
	}
	return d.deleteReleaseAssets(ctx, repo, []models.ReleaseAsset{m})
}

// DeleteRelease removes every file of the release for tag. The tag itself
// is left alone.
func (d *Backend) DeleteRelease(ctx context.Context, repo proto.Repository, tag string) error {
	if !d.cfg.Releases.Enabled {
		return proto.ErrReleasesDisabled
	}
	if !ValidReleaseTag(tag) {
		return proto.ErrInvalidReleaseTag
	}
	ms, err := d.store.GetReleaseAssetsByTag(ctx, d.db, repo.ID(), tag)
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		return proto.ErrReleaseNotFound
	}
	return d.deleteReleaseAssets(ctx, repo, ms)
}

func (d *Backend) deleteReleaseAssets(ctx context.Context, repo proto.Repository, ms []models.ReleaseAsset) error {
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		for _, m := range ms {
			if err := d.store.DeleteReleaseAsset(ctx, tx, repo.ID(), m.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	strg := d.releaseStorage(repo.ID())
	for _, m := range ms {
		if err := strg.Delete(releaseObjectPath(m.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.logger.Error("failed to remove release file", "repo", repo.Name(), "id", m.ID, "err", err)
		}
	}
	return nil
}
