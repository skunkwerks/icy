package cmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/access"
	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/proto"
)

// setupReleaseRepo makes a private repository "app" owned by "owner" with
// tags v1 and v2, two files on v1 and one on v2. "reader" and "writer" are
// collaborators, "stranger" is not.
func setupReleaseRepo(t *testing.T) (context.Context, *backend.Backend) {
	t.Helper()
	is := is.New(t)
	ctx, be := newAuthTestContext(t)
	ownerCtx := withUser(t, ctx, be, "owner", false)
	owner := proto.UserFromContext(ownerCtx)
	repo, err := be.CreateRepository(ownerCtx, "app", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	for _, u := range []string{"reader", "writer", "stranger"} {
		_ = withUser(t, ctx, be, u, false)
	}
	is.NoErr(be.AddCollaborator(ownerCtx, "app", "reader", access.ReadOnlyAccess))
	is.NoErr(be.AddCollaborator(ownerCtx, "app", "writer", access.ReadWriteAccess))

	work := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.org", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.org")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	is.NoErr(os.WriteFile(filepath.Join(work, "README"), []byte("x\n"), 0o644))
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	git("tag", "v1")
	git("tag", "v2")
	git("push", "-q", filepath.Join(config.FromContext(ctx).DataPath, "repos", "app.git"), "main", "v1", "v2")

	for _, f := range [][2]string{{"v1", "a.tgz"}, {"v1", "b.tgz"}, {"v2", "c.tgz"}} {
		_, err := be.CreateReleaseAsset(ctx, repo, owner, f[0], f[1], strings.NewReader("data "+f[1]), "")
		is.NoErr(err)
	}
	return ctx, be
}

func asUser(t *testing.T, ctx context.Context, be *backend.Backend, name string) context.Context {
	t.Helper()
	u, err := be.User(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return proto.WithUserContext(ctx, u)
}

func TestReleaseList(t *testing.T) {
	is := is.New(t)
	ctx, be := setupReleaseRepo(t)
	reader := asUser(t, ctx, be, "reader")

	out, _, err := runRepoOutput(t, reader, "release", "list", "app")
	is.NoErr(err)
	for _, want := range []string{"Tag", "Name", "Size", "SHA256", "Commit", "a.tgz", "b.tgz", "c.tgz", "v2", "10"} {
		is.True(strings.Contains(out, want))
	}

	out, _, err = runRepoOutput(t, reader, "release", "list", "app", "v2")
	is.NoErr(err)
	is.True(strings.Contains(out, "c.tgz"))
	is.True(!strings.Contains(out, "a.tgz"))

	out, _, err = runRepoOutput(t, reader, "release", "ls", "app", "v9")
	is.NoErr(err)
	is.True(strings.Contains(out, "No release files found"))

	// Callers who cannot read get the answer for a missing repository.
	_, _, err = runRepoOutput(t, asUser(t, ctx, be, "stranger"), "release", "list", "app")
	is.True(errors.Is(err, proto.ErrRepoNotFound))
	_, _, err = runRepoOutput(t, ctx, "release", "list", "app")
	is.True(errors.Is(err, proto.ErrUnauthorized))
}

func TestReleaseDeleteCommand(t *testing.T) {
	is := is.New(t)
	ctx, be := setupReleaseRepo(t)
	repo, err := be.Repository(ctx, "app")
	is.NoErr(err)
	count := func() int {
		a, err := be.ReleaseAssets(ctx, repo)
		is.NoErr(err)
		return len(a)
	}

	// Read is not enough.
	reader := asUser(t, ctx, be, "reader")
	is.True(errors.Is(runRepo(t, reader, "release", "delete", "app", "v1", "a.tgz"), proto.ErrUnauthorized))
	is.True(errors.Is(runRepo(t, reader, "release", "delete", "app", "v1"), proto.ErrUnauthorized))
	is.True(errors.Is(runRepo(t, asUser(t, ctx, be, "stranger"), "release", "delete", "app", "v1"), proto.ErrRepoNotFound))
	is.Equal(count(), 3)

	writer := asUser(t, ctx, be, "writer")
	is.NoErr(runRepo(t, writer, "release", "rm", "app", "v1", "a.tgz"))
	is.Equal(count(), 2)
	is.True(errors.Is(runRepo(t, writer, "release", "delete", "app", "v1", "a.tgz"), proto.ErrReleaseAssetNotFound))
	is.True(errors.Is(runRepo(t, writer, "release", "delete", "app", "--", "-v1"), proto.ErrInvalidReleaseTag))

	// Without a file the whole release goes, and the tag stays.
	is.NoErr(runRepo(t, writer, "release", "delete", "app", "v1"))
	is.Equal(count(), 1)
	is.True(errors.Is(runRepo(t, writer, "release", "delete", "app", "v1"), proto.ErrReleaseNotFound))
	_, err = be.ReleaseTagCommit(ctx, repo, "v1")
	is.NoErr(err)

	// Too many arguments.
	is.True(runRepo(t, writer, "release", "delete", "app", "v2", "c.tgz", "extra") != nil)
}
