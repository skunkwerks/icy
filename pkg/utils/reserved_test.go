package utils

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateNewRepo(t *testing.T) {
	for name, reserved := range map[string]bool{
		"repo":                 false,
		"org/repo":             false,
		"logs":                 false,
		"changelog":            false,
		"trees/x":              false,
		"my-repo":              false,
		"x-":                   false,
		"log":                  true,
		"docs/log":             true,
		"org/tree/x":           true,
		"org/tree/tree":        true,
		"Tree":                 true,
		"org/COMMIT":           true,
		"-":                    true,
		"a/-/b":                true,
		"refs/heads":           true,
		"raw":                  true,
		"blob/x":               true,
		"refſ":                 true, // the long s folds to s
		"org/refs-cache":       false,
		"login":                true,
		"LOGIN":                true,
		"login/x":              true,
		"logout":               true,
		"style.css":            true,
		"Style.CSS":            true,
		"team/login":           false,
		"a/style.css":          false,
		"loginx":               false,
		"login-page":           false,
		"x/login/y":            false,
		"favicon.ico":          true,
		"favicon.svg":          true,
		"favicon.svg/x":        true,
		"apple-touch-icon.png": true,
		"releases":             true,
		"Releases":             true,
		"a/releases":           true,
		"a/releases/b":         true,
		"tree":                 true,
		"a/blob/b":             true,
		"releases2":            false,
		"my-releases":          false,
		"a/releases-x":         false,
	} {
		err := ValidateNewRepo(name)
		if got := errors.Is(err, ErrReservedRepoName); got != reserved {
			t.Errorf("ValidateNewRepo(%q) = %v, want reserved %v", name, err, reserved)
		}
		if HasReservedSegment(name) != reserved {
			t.Errorf("HasReservedSegment(%q) != %v", name, reserved)
		}
		// Existing names with reserved segments still pass ValidateRepo.
		if err := ValidateRepo(name); err != nil {
			t.Errorf("ValidateRepo(%q) = %v", name, err)
		}
	}

	// Callers sanitize first, so a .git suffix does not hide a reserved
	// word.
	for _, name := range []string{"releases.git", "Releases.git", "a/releases.git", "login.git", "LOGIN.git", "a/b/releases.git"} {
		if err := ValidateNewRepo(SanitizeRepo(name)); !errors.Is(err, ErrReservedRepoName) {
			t.Errorf("ValidateNewRepo(SanitizeRepo(%q)) = %v, want reserved", name, err)
		}
	}

	// The message names the word and the list it came from.
	err := ValidateNewRepo("a/releases")
	if err == nil || !strings.Contains(err.Error(), `"releases"`) || !strings.Contains(err.Error(), "releases, tree") {
		t.Errorf("ValidateNewRepo(a/releases) = %v", err)
	}

	// ValidateRepo's own checks still apply.
	if err := ValidateNewRepo("a/b.git/c"); err == nil || errors.Is(err, ErrReservedRepoName) {
		t.Errorf("ValidateNewRepo(a/b.git/c) = %v", err)
	}
}

func TestReservedSegmentCanonical(t *testing.T) {
	for in, want := range map[string]string{"Log": "log", "TREE": "tree", "-": "-", "RELEASES": "releases"} {
		got, ok := ReservedSegment(in)
		if !ok || got != want {
			t.Errorf("ReservedSegment(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := ReservedSegment("logs"); ok {
		t.Error("logs is reserved")
	}
	if _, ok := ReservedSegment("login"); ok {
		t.Error("login is reserved as a segment")
	}
	if got, ok := ReservedRootName("LogOut"); !ok || got != "logout" {
		t.Errorf("ReservedRootName(LogOut) = %q, %v", got, ok)
	}
}
