package web

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/utils"
)

// parseReleasePath is the only place a release file URL is taken apart:
//
//	/{repo}/releases/{tag}/{file}
//
// The tag may hold slashes, the file is always the last segment. It works
// on the escaped path, segment by segment, so an encoded slash can never
// move the boundary between repository, tag and file. ok is false for
// anything that is not exactly one well formed release file URL, and the
// caller answers 404 without looking anything up.
func parseReleasePath(u *url.URL) (repo, tag, file string, ok bool) {
	if u == nil || u.Opaque != "" {
		return "", "", "", false
	}
	esc := u.EscapedPath()
	lower := strings.ToLower(esc)
	for _, bad := range []string{"%2f", "%5c", "%00", "%2e"} {
		if strings.Contains(lower, bad) {
			return "", "", "", false
		}
	}
	if !strings.HasPrefix(esc, "/") {
		return "", "", "", false
	}

	raw := strings.Split(esc[1:], "/")
	segs := make([]string, len(raw))
	for i, r := range raw {
		s, err := url.PathUnescape(r)
		if err != nil || s == "" || s == "." || s == ".." || strings.ContainsAny(s, `/\`) {
			return "", "", "", false
		}
		for _, c := range s {
			if unicode.IsControl(c) {
				return "", "", "", false
			}
		}
		segs[i] = s
	}

	// The repository name is everything before the first reserved
	// segment, as in splitUIPath, and that segment must be "releases"
	// spelled exactly so: there is one URL for each file.
	at := -1
	for i, s := range segs {
		if _, reserved := utils.ReservedSegment(s); reserved {
			at = i
			break
		}
	}
	if at < 1 || segs[at] != "releases" || len(segs)-at-1 < 2 {
		return "", "", "", false
	}

	repo = strings.Join(segs[:at], "/")
	if utils.ValidateRepo(repo) != nil || utils.HasReservedSegment(repo) ||
		strings.HasSuffix(strings.ToLower(repo), ".git") {
		return "", "", "", false
	}

	rest := segs[at+1:]
	file = rest[len(rest)-1]
	tag = strings.Join(rest[:len(rest)-1], "/")
	if !backend.ValidReleaseAssetName(file) || !backend.ValidReleaseTag(tag) {
		return "", "", "", false
	}
	return repo, tag, file, true
}

// releaseFileURL is the download URL of a release file, relative to the
// server root. parseReleasePath takes it back apart into the same three
// parts.
func releaseFileURL(repo, tag, file string) string {
	return pageURL(repo, "releases", tag+"/"+file, "")
}
