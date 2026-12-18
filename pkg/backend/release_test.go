package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/git"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/migrate"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/store"
	"github.com/skunkwerks/icy/pkg/store/database"
)

// releaseFixture is a backend with one repository "app" owned by "ada".
// The repository has a branch main, a lightweight tag v1, an annotated tag
// v2, a tag release/1.0 and a branch named "branchonly" with no tag.
type releaseFixture struct {
	ctx    context.Context
	be     *Backend
	cfg    *config.Config
	user   proto.User
	repo   proto.Repository
	head   string
	work   string
	gitDir string
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	is := is.New(t)
	ctx := context.Background()

	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	cfg.DB.Driver = "sqlite"
	cfg.DB.DataSource = dp + "/test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	ctx = config.WithContext(ctx, cfg)
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	is.NoErr(err)
	t.Cleanup(func() { dbx.Close() }) //nolint:errcheck
	is.NoErr(migrate.Migrate(ctx, dbx))
	ctx = db.WithContext(ctx, dbx)
	dbstore := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, dbstore)
	be := New(ctx, cfg, dbx, dbstore)

	user, err := be.CreateUser(ctx, "ada", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "app", user, proto.RepositoryOptions{})
	is.NoErr(err)

	f := &releaseFixture{ctx: ctx, be: be, cfg: cfg, user: user, repo: repo, work: t.TempDir(), gitDir: be.repoPath("app")}
	f.git(t, "init", "-q", "-b", "main")
	is.NoErr(os.WriteFile(filepath.Join(f.work, "README"), []byte("hi\n"), 0o644))
	f.git(t, "add", "-A")
	f.git(t, "commit", "-q", "-m", "first")
	f.git(t, "tag", "v1")
	f.git(t, "tag", "-a", "-m", "annotated", "v2")
	f.git(t, "tag", "release/1.0")
	f.git(t, "branch", "branchonly")
	f.head = f.git(t, "rev-parse", "HEAD")
	f.push(t, "main", "branchonly", "v1", "v2", "release/1.0")
	return f
}

func (f *releaseFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = f.work
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Ada",
		"GIT_AUTHOR_EMAIL=ada@example.org",
		"GIT_COMMITTER_NAME=Ada",
		"GIT_COMMITTER_EMAIL=ada@example.org",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *releaseFixture) push(t *testing.T, refs ...string) {
	t.Helper()
	f.git(t, append([]string{"push", "-q", "-f", f.gitDir}, refs...)...)
}

func (f *releaseFixture) upload(tag, name, body, sum string) (proto.ReleaseAsset, error) {
	return f.be.CreateReleaseAsset(f.ctx, f.repo, f.user, tag, name, strings.NewReader(body), sum)
}

// dirEntries lists the names in <data>/releases/<repoID>/<sub>, or nil
// when the directory does not exist.
func (f *releaseFixture) dirEntries(t *testing.T, sub string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(f.be.releaseDir(f.repo.ID()), sub))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func (f *releaseFixture) rowCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.be.db.GetContext(f.ctx, &n, "SELECT COUNT(*) FROM release_assets"); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertNothingStored checks a failed upload left no row and no file.
func (f *releaseFixture) assertNothingStored(t *testing.T) {
	t.Helper()
	if n := f.rowCount(t); n != 0 {
		t.Errorf("%d rows stored", n)
	}
	if got := f.dirEntries(t, "objects"); len(got) != 0 {
		t.Errorf("objects holds %q", got)
	}
	if got := f.dirEntries(t, "incomplete"); len(got) != 0 {
		t.Errorf("incomplete holds %q", got)
	}
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func readAsset(t *testing.T, f *releaseFixture, tag, name string) (proto.ReleaseAsset, string) {
	t.Helper()
	a, rc, err := f.be.OpenReleaseAsset(f.ctx, f.repo, tag, name)
	if err != nil {
		t.Fatalf("open %s/%s: %v", tag, name, err)
	}
	defer rc.Close() //nolint:errcheck
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return a, string(b)
}

func TestValidReleaseNames(t *testing.T) {
	long := strings.Repeat("a", 255)
	for name, ok := range map[string]bool{
		"f":               true,
		"icy-1.2.0.tgz":   true,
		"HEAD":            true,
		"refs":            true,
		"a+b~c_d":         true,
		"A.B":             true,
		long:              true,
		long + "a":        false,
		"":                false,
		".hidden":         false,
		"-rf":             false,
		"_x":              false,
		"a b":             false,
		"a;b":             false,
		`a"b`:             false,
		"a/b":             false,
		`a\b`:             false,
		"caf\u00e9":       false,
		"a\x00":           false,
		"a%2fb":           false,
		"a\nb":            false,
		"\u0430pple.tgz":  false, // Cyrillic a
		"x.tar.gz\u202e":  false,
		"semi;colon.tar":  false,
		"name with space": false,
	} {
		if got := ValidReleaseAssetName(name); got != ok {
			t.Errorf("ValidReleaseAssetName(%q) = %v, want %v", name, got, ok)
		}
	}

	longTag := strings.Repeat("v", 255)
	for tag, ok := range map[string]bool{
		"v1":              true,
		"release/1.0":     true,
		"releases":        true,
		"info":            true,
		"HEAD":            true,
		"refs/tags/v1":    true, // looked up as refs/tags/refs/tags/v1
		"v1.0-rc.1+build": true,
		"\u00e9t\u00e9":   true,
		`<>"'&#%`:         true,
		longTag:           true,
		longTag + "v":     false,
		"":                false,
		"-x":              false,
		"--upload-pack=x": false,
		"v1..v2":          false,
		"v1^{}":           false,
		"v1^":             false,
		"v1~1":            false,
		"v1:path":         false,
		"@{u}":            false,
		"@":               false,
		"a@{1}":           false,
		"a.lock":          false,
		"x/a.lock/y":      false,
		"a.git":           false,
		"x.git/info":      false,
		"x/A.GIT":         false,
		"git":             true,
		"a.gitx":          true,
		".a":              false,
		"x/.a":            false,
		"a.":              false,
		"a b":             false,
		"a\tb":            false,
		"a\x00":           false,
		"a\x7f":           false,
		"a?":              false,
		"a*":              false,
		"a[":              false,
		`a\b`:             false,
		"/a":              false,
		"a/":              false,
		"a//b":            false,
		"\xff":            false,
	} {
		if got := ValidReleaseTag(tag); got != ok {
			t.Errorf("ValidReleaseTag(%q) = %v, want %v", tag, got, ok)
		}
	}
}

func TestReleaseTagHandling(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)

	// Lightweight and annotated tags both work, and both resolve to the
	// commit, not the tag object.
	for _, tag := range []string{"v1", "v2", "release/1.0"} {
		id, err := f.be.ReleaseTagCommit(f.ctx, f.repo, tag)
		is.NoErr(err)
		is.Equal(id, f.head)
		_, err = f.upload(tag, "f.txt", "data "+tag, "")
		is.NoErr(err)
	}

	// Names that git would resolve to something other than a tag are
	// not tags here.
	for _, tag := range []string{"branchonly", "main", "HEAD", f.head, f.head[:7], "refs/heads/main", "refs/tags/v1", "tags/v1"} {
		_, err := f.upload(tag, "f.txt", "x", "")
		is.True(errors.Is(err, proto.ErrReleaseTagNotFound))
	}

	// A tag that looks like an option is refused before git runs.
	for _, tag := range []string{"-x", "--upload-pack=x", "--output=/tmp/x", "-"} {
		_, err := f.upload(tag, "f.txt", "x", "")
		is.True(errors.Is(err, proto.ErrInvalidReleaseTag))
		_, err = f.be.ReleaseTagCommit(f.ctx, f.repo, tag)
		is.True(errors.Is(err, proto.ErrInvalidReleaseTag))
	}
	is.Equal(f.rowCount(t), 3)
}

// TestReleaseTagArgs checks the tag can only reach git inside a full ref
// name after --end-of-options, even if it got past validation.
// TestReleaseTagCommits checks that one call resolves every tag, with an
// annotated tag peeled to its commit, and that no tags is not an error.
func TestReleaseTagCommits(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	got, err := f.be.ReleaseTagCommits(f.ctx, f.repo)
	is.NoErr(err)
	is.Equal(got, map[string]string{"v1": f.head, "v2": f.head, "release/1.0": f.head})

	// The annotated tag is a tag object, not the commit.
	tagObject := f.git(t, "rev-parse", "v2")
	is.True(tagObject != f.head)

	bare, err := f.be.CreateRepository(f.ctx, "bare", f.user, proto.RepositoryOptions{})
	is.NoErr(err)
	got, err = f.be.ReleaseTagCommits(f.ctx, bare)
	is.NoErr(err)
	is.Equal(len(got), 0)
}

// TestReleaseRecordsCommit checks that each file keeps the commit its tag
// pointed at when it was uploaded, also after the tag moves.
func TestReleaseRecordsCommit(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)

	light, err := f.upload("v1", "a", "aaa", "")
	is.NoErr(err)
	is.Equal(light.Commit, f.head)
	// An annotated tag is recorded as its commit, not as the tag object.
	annotated, err := f.upload("v2", "a", "aaa", "")
	is.NoErr(err)
	is.Equal(annotated.Commit, f.head)

	// Move v1 to a new commit.
	is.NoErr(os.WriteFile(filepath.Join(f.work, "README"), []byte("changed\n"), 0o644))
	f.git(t, "commit", "-q", "-a", "-m", "second")
	second := f.git(t, "rev-parse", "HEAD")
	f.git(t, "tag", "-f", "v1")
	f.push(t, "main", "v1")

	later, err := f.upload("v1", "b", "bbb", "")
	is.NoErr(err)
	is.Equal(later.Commit, second)
	old, _ := readAsset(t, f, "v1", "a")
	is.Equal(old.Commit, f.head)
}

func TestReleaseTagArgs(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	for _, tag := range []string{"v1", "-x", "--upload-pack=touch /tmp/pwned", "HEAD", "@{u}"} {
		args := releaseTagArgs(tag)
		end := slices.Index(args, "--end-of-options")
		is.True(end > 0)
		is.Equal(args[0], "show-ref")
		is.True(slices.Contains(args[:end], "--verify"))
		for i, a := range args {
			if strings.Contains(a, tag) {
				is.True(i > end)
				is.Equal(a, "refs/tags/"+tag)
			}
		}

		// And git takes it as a ref name.
		if tag != "v1" {
			_, err := git.NewCommand(args...).RunInDir(f.gitDir)
			is.True(err != nil)
			is.True(strings.Contains(err.Error(), "not a valid ref"))
		}
	}
}

func TestReleaseTagDeletedAfterUpload(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	_, err := f.upload("v1", "a.txt", "hello", "")
	is.NoErr(err)

	f.git(t, "push", "-q", f.gitDir, ":refs/tags/v1")
	_, err = f.be.ReleaseTagCommit(f.ctx, f.repo, "v1")
	is.True(errors.Is(err, proto.ErrReleaseTagNotFound))

	// Files still download.
	_, body := readAsset(t, f, "v1", "a.txt")
	is.Equal(body, "hello")
	assets, err := f.be.ReleaseAssets(f.ctx, f.repo)
	is.NoErr(err)
	is.Equal(len(assets), 1)

	// A new file for the deleted tag is refused.
	_, err = f.upload("v1", "b.txt", "x", "")
	is.True(errors.Is(err, proto.ErrReleaseTagNotFound))
}

func TestReleaseUploadAndRead(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)

	a, err := f.upload("v1", "icy.tgz", "contents", "")
	is.NoErr(err)
	is.Equal(a.Tag, "v1")
	is.Equal(a.Name, "icy.tgz")
	is.Equal(a.Size, int64(len("contents")))
	is.Equal(a.SHA256, sha256Hex("contents"))
	is.Equal(a.UserID, f.user.ID())
	is.True(!a.CreatedAt.IsZero())

	// The file is stored under its row id, never its name.
	is.Equal(f.dirEntries(t, "objects"), []string{"1"})
	is.Equal(len(f.dirEntries(t, "incomplete")), 0)

	got, body := readAsset(t, f, "v1", "icy.tgz")
	is.Equal(body, "contents")
	is.Equal(got.SHA256, a.SHA256)

	// A duplicate is refused and does not change the stored file.
	_, err = f.upload("v1", "icy.tgz", "other", "")
	is.True(errors.Is(err, proto.ErrReleaseAssetExists))
	_, body = readAsset(t, f, "v1", "icy.tgz")
	is.Equal(body, "contents")
	is.Equal(len(f.dirEntries(t, "incomplete")), 0)

	// Missing files and bad names.
	_, _, err = f.be.OpenReleaseAsset(f.ctx, f.repo, "v1", "missing")
	is.True(errors.Is(err, proto.ErrReleaseAssetNotFound))
	_, _, err = f.be.OpenReleaseAsset(f.ctx, f.repo, "v2", "icy.tgz")
	is.True(errors.Is(err, proto.ErrReleaseAssetNotFound))
	_, _, err = f.be.OpenReleaseAsset(f.ctx, f.repo, "v1", "../1")
	is.True(errors.Is(err, proto.ErrInvalidReleaseAssetName))
	_, _, err = f.be.OpenReleaseAsset(f.ctx, f.repo, "-v1", "icy.tgz")
	is.True(errors.Is(err, proto.ErrInvalidReleaseTag))
	for _, name := range []string{"../../../etc/passwd", ".hidden", "a/b", "1"} {
		_, err = f.upload("v1", name, "x", "")
		if name == "1" {
			is.NoErr(err)
			continue
		}
		is.True(errors.Is(err, proto.ErrInvalidReleaseAssetName))
	}

	// Only an authenticated user can upload.
	_, err = f.be.CreateReleaseAsset(f.ctx, f.repo, nil, "v1", "anon", strings.NewReader("x"), "")
	is.True(errors.Is(err, proto.ErrUnauthorized))
}

func TestReleaseUploadChecksum(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)

	_, err := f.upload("v1", "a", "body", sha256Hex("other"))
	is.True(errors.Is(err, proto.ErrReleaseChecksumMismatch))
	f.assertNothingStored(t)

	for _, bad := range []string{"abc", strings.Repeat("g", 64), sha256Hex("body") + "0", " " + sha256Hex("body")[1:]} {
		_, err = f.upload("v1", "a", "body", bad)
		is.True(errors.Is(err, proto.ErrInvalidReleaseChecksum))
	}
	f.assertNothingStored(t)

	// Upper case hex is accepted and stored in lower case.
	a, err := f.upload("v1", "a", "body", strings.ToUpper(sha256Hex("body")))
	is.NoErr(err)
	is.Equal(a.SHA256, sha256Hex("body"))
	a, err = f.upload("v1", "b", "body", sha256Hex("body"))
	is.NoErr(err)
	is.Equal(a.SHA256, sha256Hex("body"))
}

func TestReleaseUploadEmpty(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	_, err := f.upload("v1", "a", "", "")
	is.True(errors.Is(err, proto.ErrReleaseAssetEmpty))
	f.assertNothingStored(t)
}

func TestReleaseUploadTooLarge(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	f.cfg.Releases.MaxFileSize = 10

	_, err := f.upload("v1", "a", strings.Repeat("x", 11), "")
	is.True(errors.Is(err, proto.ErrReleaseAssetTooLarge))
	_, err = f.upload("v1", "a", strings.Repeat("x", 100000), "")
	is.True(errors.Is(err, proto.ErrReleaseAssetTooLarge))
	f.assertNothingStored(t)

	// Exactly at the cap is fine.
	a, err := f.upload("v1", "a", strings.Repeat("x", 10), "")
	is.NoErr(err)
	is.Equal(a.Size, int64(10))

	// 0 means no limit.
	f.cfg.Releases.MaxFileSize = 0
	_, err = f.upload("v1", "b", strings.Repeat("x", 100000), "")
	is.NoErr(err)
}

// brokenReader returns some bytes and then fails, like a client that goes
// away halfway through an upload.
type brokenReader struct{ sent bool }

func (b *brokenReader) Read(p []byte) (int, error) {
	if b.sent {
		return 0, io.ErrUnexpectedEOF
	}
	b.sent = true
	return copy(p, "partial"), nil
}

func TestReleaseUploadAborted(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	_, err := f.be.CreateReleaseAsset(f.ctx, f.repo, f.user, "v1", "a", &brokenReader{}, "")
	is.True(errors.Is(err, io.ErrUnexpectedEOF))
	f.assertNothingStored(t)
}

// gateReader blocks its first read until every upload in the group has
// started reading, so all of them are past the duplicate check.
type gateReader struct {
	r    io.Reader
	wg   *sync.WaitGroup
	once sync.Once
}

func (g *gateReader) Read(p []byte) (int, error) {
	g.once.Do(func() {
		g.wg.Done()
		g.wg.Wait()
	})
	return g.r.Read(p)
}

func TestReleaseConcurrentUploads(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)

	bodies := []string{strings.Repeat("a", 64<<10), strings.Repeat("b", 64<<10)}
	var gate sync.WaitGroup
	gate.Add(len(bodies))
	errs := make([]error, len(bodies))
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Go(func() {
			r := &gateReader{r: strings.NewReader(body), wg: &gate}
			_, errs[i] = f.be.CreateReleaseAsset(f.ctx, f.repo, f.user, "v1", "same", r, "")
		})
	}
	wg.Wait()

	winner := -1
	for i, err := range errs {
		switch {
		case err == nil:
			is.Equal(winner, -1)
			winner = i
		default:
			is.True(errors.Is(err, proto.ErrReleaseAssetExists))
		}
	}
	is.True(winner >= 0)

	a, body := readAsset(t, f, "v1", "same")
	is.Equal(body, bodies[winner])
	is.Equal(a.SHA256, sha256Hex(bodies[winner]))
	is.Equal(f.rowCount(t), 1)
	is.Equal(len(f.dirEntries(t, "objects")), 1)
	is.Equal(len(f.dirEntries(t, "incomplete")), 0)
}

func TestReleaseDelete(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	for _, n := range []string{"a", "b"} {
		_, err := f.upload("v1", n, "x"+n, "")
		is.NoErr(err)
	}
	_, err := f.upload("v2", "c", "xc", "")
	is.NoErr(err)

	is.NoErr(f.be.DeleteReleaseAsset(f.ctx, f.repo, "v1", "a"))
	_, _, err = f.be.OpenReleaseAsset(f.ctx, f.repo, "v1", "a")
	is.True(errors.Is(err, proto.ErrReleaseAssetNotFound))
	is.Equal(f.dirEntries(t, "objects"), []string{"2", "3"})
	is.True(errors.Is(f.be.DeleteReleaseAsset(f.ctx, f.repo, "v1", "a"), proto.ErrReleaseAssetNotFound))

	// The name can be uploaded again after a delete.
	_, err = f.upload("v1", "a", "new", "")
	is.NoErr(err)
	_, body := readAsset(t, f, "v1", "a")
	is.Equal(body, "new")

	// A whole release goes at once and leaves the others.
	is.NoErr(f.be.DeleteRelease(f.ctx, f.repo, "v1"))
	is.Equal(f.dirEntries(t, "objects"), []string{"3"})
	is.True(errors.Is(f.be.DeleteRelease(f.ctx, f.repo, "v1"), proto.ErrReleaseNotFound))
	is.True(errors.Is(f.be.DeleteRelease(f.ctx, f.repo, "-v1"), proto.ErrInvalidReleaseTag))
	assets, err := f.be.ReleaseAssets(f.ctx, f.repo)
	is.NoErr(err)
	is.Equal(len(assets), 1)
	is.Equal(assets[0].Tag, "v2")

	// The tag itself is untouched.
	_, err = f.be.ReleaseTagCommit(f.ctx, f.repo, "v1")
	is.NoErr(err)
}

func TestReleaseRepoRenameAndDelete(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	_, err := f.upload("v1", "a", "hello", "")
	is.NoErr(err)
	dir := f.be.releaseDir(f.repo.ID())

	// Files are keyed by repository id, so a rename needs nothing.
	is.NoErr(f.be.RenameRepository(proto.WithUserContext(f.ctx, f.user), "app", "apps/app"))
	r, err := f.be.Repository(f.ctx, "apps/app")
	is.NoErr(err)
	f.repo = r
	_, body := readAsset(t, f, "v1", "a")
	is.Equal(body, "hello")

	is.NoErr(f.be.DeleteRepository(proto.WithUserContext(f.ctx, f.user), "apps/app"))
	_, err = os.Stat(dir)
	is.True(errors.Is(err, os.ErrNotExist))
	is.Equal(f.rowCount(t), 0)
}

// TestReleaseStateRemoval checks that a repository the state file no
// longer lists takes its release files into the archive. The rows are gone
// by then, so a manifest says which tag and name each file had.
func TestReleaseStateRemoval(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	a, err := f.upload("v1", "f.txt", "hello", "")
	is.NoErr(err)
	b, err := f.upload("release/1.0", "g.bin", "world!", "")
	is.NoErr(err)
	live := f.be.releaseDir(f.repo.ID())

	st := checkState(t, `
users:
  - name: ada
    admin: true
    public_keys: ["`+stateKey(t, 1)+`"]
repos: []
`)
	_, err = f.be.ApplyState(f.ctx, st)
	is.NoErr(err)

	_, err = os.Stat(live)
	is.True(errors.Is(err, os.ErrNotExist))

	dirs, err := filepath.Glob(filepath.Join(f.cfg.DataPath, "repos-removed", "*", "app.releases"))
	is.NoErr(err)
	is.Equal(len(dirs), 1)
	got, err := os.ReadFile(filepath.Join(dirs[0], "objects", strconv.FormatInt(a.ID, 10)))
	is.NoErr(err)
	is.Equal(string(got), "hello")

	raw, err := os.ReadFile(filepath.Join(dirs[0], "manifest.json"))
	is.NoErr(err)
	var manifest []struct {
		Object string `json:"object"`
		Tag    string `json:"tag"`
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	is.NoErr(json.Unmarshal(raw, &manifest))
	is.Equal(len(manifest), 2)
	is.Equal(manifest[0].Object, "objects/"+strconv.FormatInt(b.ID, 10))
	is.Equal(manifest[0].Tag, "release/1.0")
	is.Equal(manifest[0].Name, "g.bin")
	is.Equal(manifest[0].Size, int64(6))
	is.Equal(manifest[0].SHA256, sha256Hex("world!"))
	is.Equal(manifest[1].Object, "objects/"+strconv.FormatInt(a.ID, 10))
	is.Equal(manifest[1].Tag, "v1")
	is.Equal(manifest[1].Name, "f.txt")
}

// TestReleaseStaleUploadsRemoved checks that the temp files of uploads that
// a crash cut short are removed at start, and that stored files are not.
func TestReleaseStaleUploadsRemoved(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)

	// Nothing to do before any upload.
	n, err := f.be.RemoveStaleReleaseUploads()
	is.NoErr(err)
	is.Equal(n, 0)

	_, err = f.upload("v1", "f.txt", "hello", "")
	is.NoErr(err)
	incomplete := filepath.Join(f.be.releaseDir(f.repo.ID()), "incomplete")
	is.NoErr(os.MkdirAll(incomplete, 0o755))
	for _, name := range []string{"0123abcd", "4567ef01"} {
		is.NoErr(os.WriteFile(filepath.Join(incomplete, name), []byte("half an upload"), 0o600))
	}

	n, err = f.be.RemoveStaleReleaseUploads()
	is.NoErr(err)
	is.Equal(n, 2)
	is.Equal(len(f.dirEntries(t, "incomplete")), 0)
	is.Equal(len(f.dirEntries(t, "objects")), 1)
	_, body := readAsset(t, f, "v1", "f.txt")
	is.Equal(body, "hello")
}

func TestReleasesDisabled(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	_, err := f.upload("v1", "a", "hello", "")
	is.NoErr(err)
	f.cfg.Releases.Enabled = false

	_, err = f.upload("v1", "b", "hello", "")
	is.True(errors.Is(err, proto.ErrReleasesDisabled))
	_, _, err = f.be.OpenReleaseAsset(f.ctx, f.repo, "v1", "a")
	is.True(errors.Is(err, proto.ErrReleasesDisabled))
	_, err = f.be.ReleaseAssets(f.ctx, f.repo)
	is.True(errors.Is(err, proto.ErrReleasesDisabled))
	is.True(errors.Is(f.be.DeleteReleaseAsset(f.ctx, f.repo, "v1", "a"), proto.ErrReleasesDisabled))
	is.True(errors.Is(f.be.DeleteRelease(f.ctx, f.repo, "v1"), proto.ErrReleasesDisabled))
}

func TestCapReader(t *testing.T) {
	is := is.New(t)
	var buf bytes.Buffer
	_, err := io.Copy(&buf, &capReader{r: strings.NewReader("12345"), max: 5})
	is.NoErr(err)
	_, err = io.Copy(&buf, &capReader{r: strings.NewReader("123456"), max: 5})
	is.True(errors.Is(err, proto.ErrReleaseAssetTooLarge))
}
