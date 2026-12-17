package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/utils"
)

func mustParseURL(t testing.TB, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", s, err)
	}
	return u
}

func TestParseReleasePathAccepts(t *testing.T) {
	for _, c := range []struct{ in, repo, tag, file string }{
		{"/r/releases/v1/f", "r", "v1", "f"},
		{"/org/sub/r/releases/release/1.0/f.tar.gz", "org/sub/r", "release/1.0", "f.tar.gz"},
		{"/r/releases/v1/HEAD", "r", "v1", "HEAD"},
		{"/r/releases/x/info/refs", "r", "x/info", "refs"},
		{"/r/releases/releases/f", "r", "releases", "f"},
		{"/r/releases/tree/blob/f", "r", "tree/blob", "f"},
		{"/r/releases/v1.0-rc.1+b/icy_1.0~x86-64.tgz", "r", "v1.0-rc.1+b", "icy_1.0~x86-64.tgz"},
		{"/team/login/releases/v1/f", "team/login", "v1", "f"},
		{"/r/releases/%3C%3E%22%27&%23%25/f", "r", `<>"'&#%`, "f"},
		{"/r/releases/%C3%A9t%C3%A9/f", "r", "\u00e9t\u00e9", "f"},
		{"/r/releases/v1/f?x=1", "r", "v1", "f"},
	} {
		repo, tag, file, ok := parseReleasePath(mustParseURL(t, c.in))
		if !ok || repo != c.repo || tag != c.tag || file != c.file {
			t.Errorf("parseReleasePath(%q) = %q, %q, %q, %v, want %q, %q, %q", c.in, repo, tag, file, ok, c.repo, c.tag, c.file)
		}
		// The URL built from the parts is the same file.
		if got := releaseFileURL(repo, tag, file); ok {
			r2, t2, f2, ok2 := parseReleasePath(mustParseURL(t, got))
			if !ok2 || r2 != repo || t2 != tag || f2 != file {
				t.Errorf("releaseFileURL(%q, %q, %q) = %q does not parse back", repo, tag, file, got)
			}
		}
	}
}

func TestParseReleasePathRefuses(t *testing.T) {
	long := strings.Repeat("a", 256)
	for _, in := range []string{
		// missing parts
		"/r/releases/f",
		"/r/releases/v1",
		"/r/releases",
		"/r/releases/",
		"/r/releases/v1/",
		"/releases/v/f",
		"/",
		"",
		// empty, dot and dot-dot segments anywhere
		"//r/releases/v/f",
		"/r//releases/v/f",
		"/r/releases//v/f",
		"/r/releases/v//f",
		"/r/releases/v/./f",
		"/r/releases/./f",
		"/r/releases/v/..",
		"/r/releases/../v/f",
		"/./r/releases/v/f",
		"/../r/releases/v/f",
		"/a/../r/releases/v/f",
		"/r/releases/v/f/.",
		// encoded dot, slash, backslash and NUL, any case
		"/r/releases/%2e%2e/v/f",
		"/r/releases/v/%2E%2E",
		"/r/releases/v/%2e",
		"/r/releases/v1%2ff",
		"/r/releases/v1%2Ff",
		"/r/releases/v1/a%2fb",
		"/r%2fx/releases/v1/f",
		"/r/releases/v1%5cx/f",
		"/r/releases/v1/a%5Cb",
		"/r/releases/v1/a%00",
		"/r/releases/v1%00/f",
		// literal backslash and control characters
		`/r/releases/v1\x/f`,
		`/r/releases/v1/a\b`,
		"/r/releases/v1/a%0a",
		"/r/releases/v1%09/f",
		"/r/releases/v1%7f/f",
		"/r%0d/releases/v1/f",
		// bad repository part
		"/r.git/releases/v/f",
		"/a/r.git/releases/v/f",
		"/R.GIT/releases/v/f",
		"/login/releases/v/f",
		"/Login/releases/v/f",
		"/style.css/x/releases/v/f",
		"/a/-/releases/v/f",
		"/a b/releases/v/f",
		"/a%20b/releases/v/f",
		"/r/tree/releases/v/f",
		"/r/log/x/releases/v/f",
		// a .git part after "releases" is a git URL, never a tag
		"/a/releases/b.git/info/refs",
		"/a/releases/b.git/f",
		"/a/releases/x/B.GIT/f",
		// the reserved segment must be "releases" exactly
		"/r/Releases/v1/f",
		"/r/RELEASES/v1/f",
		// bad file names
		"/r/releases/v1/" + long,
		"/r/releases/v1/.hidden",
		"/r/releases/v1/-rf",
		"/r/releases/v1/a%20b",
		"/r/releases/v1/a;b",
		"/r/releases/v1/a%22b",
		"/r/releases/v1/caf%C3%A9",
		"/r/releases/v1/a%3Cb",
		"/r/releases/v1/%ff",
		// bad tags
		"/r/releases/-x/f",
		"/r/releases/--upload-pack=x/f",
		"/r/releases/v1..v2/f",
		"/r/releases/v1%5E%7B%7D/f",
		"/r/releases/v1~1/f",
		"/r/releases/v1:path/f",
		"/r/releases/@%7Bu%7D/f",
		"/r/releases/a.lock/f",
		"/r/releases/x/a.lock/f",
		"/r/releases/.a/f",
		"/r/releases/a./f",
		"/r/releases/a%20b/f",
		"/r/releases/" + strings.Repeat("v", 256) + "/f",
		"/r/releases/" + strings.Repeat("v/", 128) + "v/f", // 257 bytes
		"/r/releases/%ff/f",
		"/r/releases/a*/f",
		"/r/releases/a%3F/f",
		"/r/releases/a[/f",
	} {
		u, err := url.Parse(in)
		if err != nil {
			continue // not a URL a client could send
		}
		if repo, tag, file, ok := parseReleasePath(u); ok {
			t.Errorf("parseReleasePath(%q) = %q, %q, %q, want refused", in, repo, tag, file)
		}
	}

	// A URL whose Path and RawPath disagree is judged by RawPath.
	u := &url.URL{Path: "/r/releases/v1/f/g", RawPath: "/r/releases/v1%2Ff/g"}
	if _, _, _, ok := parseReleasePath(u); ok {
		t.Error("encoded slash in RawPath accepted")
	}
	if _, _, _, ok := parseReleasePath(nil); ok {
		t.Error("nil URL accepted")
	}
	if _, _, _, ok := parseReleasePath(&url.URL{Opaque: "r/releases/v/f"}); ok {
		t.Error("opaque URL accepted")
	}
}

func FuzzParseReleasePath(f *testing.F) {
	for _, s := range []string{
		"/r/releases/v1/f",
		"/org/sub/r/releases/release/1.0/f.tar.gz",
		"/r/releases/x/info/refs",
		"/r/releases/releases/f",
		"/r/releases/v1%2Ff",
		"/r/releases/%2e%2e/f",
		"/r.git/releases/v/f",
		"/login/releases/v/f",
		"/r/releases/%3C%3E%22%27&%23%25/f",
		"/r/releases/%C3%A9/f",
		"//r/releases/v/f",
		"/r/releases/v/./f",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		u, err := url.Parse(s)
		if err != nil {
			return
		}
		repo, tag, file, ok := parseReleasePath(u)
		if !ok {
			return
		}
		if err := utils.ValidateRepo(repo); err != nil {
			t.Fatalf("%q: repo %q fails ValidateRepo: %v", s, repo, err)
		}
		if utils.HasReservedSegment(repo) {
			t.Fatalf("%q: repo %q is reserved", s, repo)
		}
		if strings.HasSuffix(strings.ToLower(repo), ".git") {
			t.Fatalf("%q: repo %q ends in .git", s, repo)
		}
		if !backend.ValidReleaseAssetName(file) {
			t.Fatalf("%q: file %q fails the file rule", s, file)
		}
		if !backend.ValidReleaseTag(tag) {
			t.Fatalf("%q: tag %q fails the tag rule", s, tag)
		}
		rebuilt := releaseFileURL(repo, tag, file)
		u2, err := url.Parse(rebuilt)
		if err != nil {
			t.Fatalf("%q: rebuilt %q does not parse: %v", s, rebuilt, err)
		}
		r2, t2, f2, ok2 := parseReleasePath(u2)
		if !ok2 || r2 != repo || t2 != tag || f2 != file {
			t.Fatalf("%q: rebuilt %q parses to %q, %q, %q, %v, want %q, %q, %q", s, rebuilt, r2, t2, f2, ok2, repo, tag, file)
		}
	})
}
