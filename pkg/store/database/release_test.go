package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/migrate"
	"github.com/skunkwerks/icy/pkg/db/models"
	"github.com/skunkwerks/icy/pkg/store"
	_ "modernc.org/sqlite" // sqlite driver
)

// newReleaseTestStore returns a migrated sqlite store with a user "ada"
// owning a repository "app".
func newReleaseTestStore(t *testing.T) (context.Context, *db.DB, store.Store, models.User, models.Repo) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	ctx := config.WithContext(context.Background(), cfg)
	dsn := filepath.Join(cfg.DataPath, "test.db") + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	dbx, err := db.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbx.Close() }) //nolint:errcheck
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	s := New(ctx, dbx)
	if err := s.CreateUser(ctx, dbx, "ada", false, nil); err != nil {
		t.Fatal(err)
	}
	u, err := s.FindUserByUsername(ctx, dbx, "ada")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRepo(ctx, dbx, "app", u.ID, "", "", false, false, false); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetRepoByName(ctx, dbx, "app")
	if err != nil {
		t.Fatal(err)
	}
	return ctx, dbx, s, u, r
}

func TestReleaseAssetStore(t *testing.T) {
	ctx, dbx, s, u, r := newReleaseTestStore(t)

	sum := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	a, err := s.CreateReleaseAsset(ctx, dbx, r.ID, u.ID, "v1", "b.tar.gz", 10, sum, "c0ffee")
	if err != nil {
		t.Fatal(err)
	}
	if a.CommitID != "c0ffee" {
		t.Errorf("stored commit %q, want c0ffee", a.CommitID)
	}
	if a.ID == 0 || a.RepoID != r.ID || !a.UserID.Valid || a.UserID.Int64 != u.ID ||
		a.Tag != "v1" || a.Name != "b.tar.gz" || a.Size != 10 || a.SHA256 != sum || a.CreatedAt.IsZero() {
		t.Errorf("created %+v", a)
	}

	// The same repository, tag and name again is a recognisable error.
	if _, err := s.CreateReleaseAsset(ctx, dbx, r.ID, u.ID, "v1", "b.tar.gz", 3, sum, ""); !errors.Is(err, db.ErrDuplicateKey) {
		t.Errorf("duplicate: got %v, want ErrDuplicateKey", err)
	}

	// No uploader is recorded as NULL.
	anon, err := s.CreateReleaseAsset(ctx, dbx, r.ID, 0, "v1", "a.zip", 1, sum, "")
	if err != nil {
		t.Fatal(err)
	}
	if anon.UserID.Valid {
		t.Errorf("user id = %+v, want NULL", anon.UserID)
	}
	if _, err := s.CreateReleaseAsset(ctx, dbx, r.ID, u.ID, "release/0.9", "z", 1, sum, ""); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetReleaseAsset(ctx, dbx, r.ID, "v1", "b.tar.gz")
	if err != nil || got.ID != a.ID {
		t.Errorf("get = %+v, %v", got, err)
	}
	if _, err := s.GetReleaseAsset(ctx, dbx, r.ID, "v1", "missing"); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("get missing: %v", err)
	}

	// Ordered by tag, then name.
	all, err := s.GetReleaseAssets(ctx, dbx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, x := range all {
		order = append(order, x.Tag+" "+x.Name)
	}
	want := []string{"release/0.9 z", "v1 a.zip", "v1 b.tar.gz"}
	if len(order) != len(want) {
		t.Fatalf("order = %q", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Errorf("order = %q, want %q", order, want)
		}
	}

	byTag, err := s.GetReleaseAssetsByTag(ctx, dbx, r.ID, "v1")
	if err != nil || len(byTag) != 2 || byTag[0].Name != "a.zip" {
		t.Errorf("by tag = %+v, %v", byTag, err)
	}

	// Delete is scoped to the repository.
	if err := s.DeleteReleaseAsset(ctx, dbx, r.ID+1, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetReleaseAsset(ctx, dbx, r.ID, "v1", "b.tar.gz"); err != nil {
		t.Errorf("deleted through another repository: %v", err)
	}
	if err := s.DeleteReleaseAsset(ctx, dbx, r.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetReleaseAsset(ctx, dbx, r.ID, "v1", "b.tar.gz"); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

// TestReleaseAssetUploaderDeleted checks deleting the uploader keeps the
// file and forgets who sent it.
func TestReleaseAssetUploaderDeleted(t *testing.T) {
	ctx, dbx, s, _, r := newReleaseTestStore(t)
	if err := s.CreateUser(ctx, dbx, "ci", false, nil); err != nil {
		t.Fatal(err)
	}
	ci, err := s.FindUserByUsername(ctx, dbx, "ci")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateReleaseAsset(ctx, dbx, r.ID, ci.ID, "v1", "f", 1, "x", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUserByUsername(ctx, dbx, "ci"); err != nil {
		t.Fatal(err)
	}
	a, err := s.GetReleaseAsset(ctx, dbx, r.ID, "v1", "f")
	if err != nil {
		t.Fatal(err)
	}
	if a.UserID.Valid {
		t.Errorf("user id = %+v after the uploader was deleted, want NULL", a.UserID)
	}
}

func TestReleaseAssetsCascadeOnRepoDelete(t *testing.T) {
	ctx, dbx, s, u, r := newReleaseTestStore(t)
	if _, err := s.CreateReleaseAsset(ctx, dbx, r.ID, u.ID, "v1", "f", 1, "x", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRepoByName(ctx, dbx, "app"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := dbx.GetContext(ctx, &n, "SELECT COUNT(*) FROM release_assets"); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d release rows left after repo delete", n)
	}

	// A row for a repository that does not exist is refused.
	if _, err := s.CreateReleaseAsset(ctx, dbx, r.ID, u.ID, "v1", "f", 1, "x", ""); err == nil {
		t.Error("created a release file for a deleted repository")
	}
}
