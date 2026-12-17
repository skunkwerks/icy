package cmd

import (
	"context"
	"errors"
	"testing"

	"github.com/skunkwerks/icy/pkg/utils"
)

// TestCreateRefusesReservedNames checks create and import refuse a name
// with a reserved segment for every caller, before anything that depends
// on whether the name is taken.
func TestCreateRefusesReservedNames(t *testing.T) {
	ctx, be := newAuthTestContext(t)
	callers := map[string]context.Context{
		"anonymous": ctx,
		"user":      withUser(t, ctx, be, "user", false),
		"admin":     withUser(t, ctx, be, "boss", true),
	}
	for who, c := range callers {
		for _, args := range [][]string{
			{"create", "org/tree/x"},
			{"create", "docs/Log"},
			{"create", "-"},
			{"create", "login"},
			{"create", "Logout/x"},
			{"create", "style.css"},
			{"import", "logout", "https://example.com/x.git"},
			{"import", "org/refs", "https://example.com/x.git"},
			{"create", "releases"},
			{"create", "Releases"},
			{"create", "a/releases"},
			{"create", "a/releases/b"},
			{"create", "releases.git"},
			{"create", "LOGIN"},
			{"create", "login/x"},
			{"create", "favicon.ico"},
			{"create", "favicon.svg"},
			{"create", "apple-touch-icon.png"},
			{"create", "a/-/b"},
			{"create", "tree"},
			{"create", "a/blob/b"},
			{"import", "releases", "https://example.com/x.git"},
			{"import", "a/releases.git", "https://example.com/x.git"},
		} {
			if err := runRepo(t, c, args...); !errors.Is(err, utils.ErrReservedRepoName) {
				t.Errorf("%s %v: got %v", who, args, err)
			}
		}
	}
}

// TestRenameRefusesReservedNames checks the new name of a rename is held to
// the rules for a new repository, and that names close to a reserved word
// are allowed.
func TestRenameRefusesReservedNames(t *testing.T) {
	ctx, be := newAuthTestContext(t)
	admin := withUser(t, ctx, be, "boss", true)
	if err := runRepo(t, admin, "create", "src"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"releases", "Releases", "a/releases", "a/releases/b", "releases.git", "login", "LOGIN", "login/x", "logout", "style.css", "favicon.ico", "favicon.svg", "apple-touch-icon.png", "-", "a/-/b", "tree", "a/blob/b"} {
		if err := runRepo(t, admin, "rename", "src", name); !errors.Is(err, utils.ErrReservedRepoName) {
			t.Errorf("rename to %q: got %v", name, err)
		}
	}
	for _, name := range []string{"team/login", "a/style.css", "releases2", "my-releases", "loginx"} {
		if err := runRepo(t, admin, "create", name); err != nil {
			t.Errorf("create %q: %v", name, err)
		}
	}
	if err := runRepo(t, admin, "rename", "src", "releases3"); err != nil {
		t.Errorf("rename to releases3: %v", err)
	}
}
