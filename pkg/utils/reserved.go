package utils

import (
	"errors"
	"fmt"
	"strings"
)

// ReservedRepoSegments are the path segments no new repository name may
// contain. The web UI uses them to split a URL into a repository name and a
// page: the first reserved segment ends the name. Because no repository can
// contain one, that split never depends on which repositories exist.
//
// "-" names no page; it stays refused as it always was. The rest are the
// repository pages. Every word added here can break a name that is valid
// today, so keep the list short.
var ReservedRepoSegments = []string{"-", "blob", "commit", "log", "raw", "refs", "releases", "tree"}

// ReservedRootNames are the server's own pages, such as /login. They sit at
// the top of the URL space, so only the first segment of a new repository
// name may not be one: "login" and "login/x" are refused, "team/login" is
// fine.
var ReservedRootNames = []string{"apple-touch-icon.png", "favicon.ico", "favicon.svg", "login", "logout", "style.css"}

// ErrReservedRepoName is returned for a new repository name the web UI
// reserves.
var ErrReservedRepoName = errors.New("repo name is reserved")

func foldIn(list []string, seg string) (string, bool) {
	for _, r := range list {
		if strings.EqualFold(seg, r) {
			return r, true
		}
	}
	return "", false
}

// ReservedSegment reports whether seg is reserved and returns its canonical
// spelling. Case is ignored: a name that differs only in case shares a
// directory with the reserved spelling on a case-insensitive filesystem,
// and the same URL segment should mean the same thing however it is typed.
func ReservedSegment(seg string) (string, bool) {
	return foldIn(ReservedRepoSegments, seg)
}

// ReservedRootName is ReservedSegment for the server's own pages.
func ReservedRootName(seg string) (string, bool) {
	return foldIn(ReservedRootNames, seg)
}

// reservedIn returns the first reserved part of a repository name and the
// list it came from.
func reservedIn(repo string) (string, []string, bool) {
	segs := strings.Split(repo, "/")
	if _, ok := ReservedRootName(segs[0]); ok {
		return segs[0], ReservedRootNames, true
	}
	for _, seg := range segs {
		if _, ok := ReservedSegment(seg); ok {
			return seg, ReservedRepoSegments, true
		}
	}
	return "", nil, false
}

// HasReservedSegment reports whether a repository name is reserved: any
// segment is a reserved one, or the first is a server page.
func HasReservedSegment(repo string) bool {
	_, _, ok := reservedIn(repo)
	return ok
}

// ValidateNewRepo checks a name chosen for a new repository: everything
// ValidateRepo checks, and nothing reserved. Use it where a name is
// created (create, import, the new name of a rename, push-to-create, the
// default repository, declarative config). Lookups of existing
// repositories keep using ValidateRepo, so a repository created before a
// name was reserved keeps working.
func ValidateNewRepo(repo string) error {
	if err := ValidateRepo(repo); err != nil {
		return err
	}
	if seg, list, ok := reservedIn(repo); ok {
		return fmt.Errorf("%w: %q is used by the web UI (reserved: %s)",
			ErrReservedRepoName, seg, strings.Join(list, ", "))
	}
	return nil
}
