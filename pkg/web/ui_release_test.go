package web

import (
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/matryer/is"
)

var hrefRE = regexp.MustCompile(`href="([^"]*)"`)

// hrefs returns the links in a page, unescaped as a browser would.
func hrefs(body string) []string {
	var out []string
	for _, m := range hrefRE.FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func TestUIReleasesPage(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	f.git(t, "pub", "tag", "v2", "main")
	f.put(t, "pub", "v2", "b.tgz", "bbb")
	f.put(t, "pub", "v2", "a.tgz", "aa")

	w := f.get("/pub/releases", nil)
	is.Equal(w.Code, http.StatusOK)
	body := w.Body.String()
	is.True(strings.Contains(body, `class="on">releases</a>`))
	// The newest upload is in v2, so it comes first.
	is.True(strings.Index(body, ">v2</a>") < strings.Index(body, ">v1</a>"))
	is.True(strings.Contains(body, `href="/pub/tree?h=v2"`))
	is.True(strings.Contains(body, `href="/pub/releases/v2/a.tgz"`))
	is.True(strings.Contains(body, `href="/pub/releases/v1/f.txt"`))
	is.True(strings.Contains(body, "<code>"+shortID(f.head)+"</code>"))
	is.True(strings.Contains(body, "2 B"))
	is.True(strings.Contains(body, "961b6dd3ede3cb8ecbaacbd68de040cd78eb2ed5889130cceb4c49268ea4d506")) // sha256 of "aa"
	is.True(!strings.Contains(body, "No releases."))

	// Each file links to the commit its tag pointed at when it was
	// uploaded. Nothing has moved yet.
	built := f.gitOut(t, "pub", "rev-parse", "v1^{commit}")
	is.True(strings.Contains(body, `href="/pub/commit/`+built+`"`))
	is.True(!strings.Contains(body, "tag moved"))

	// Move v1 to a new commit. The file keeps the commit it was built
	// from, and the release is marked.
	moved := f.commitAndRetag(t, "pub", "v1")
	is.True(moved != built)
	body = f.get("/pub/releases", nil).Body.String()
	is.True(strings.Contains(body, "tag moved"))
	is.True(strings.Contains(body, `href="/pub/commit/`+built+`"`))
	is.True(strings.Contains(body, "<code>"+shortID(moved)+"</code>"))

	// A release whose tag is gone is still listed, without a tree link.
	f.git(t, "pub", "tag", "-d", "v2")
	body = f.get("/pub/releases", nil).Body.String()
	is.True(strings.Contains(body, "tag deleted"))
	is.True(!strings.Contains(body, `href="/pub/tree?h=v2"`))
	is.True(strings.Contains(body, `href="/pub/releases/v2/a.tgz"`))
	is.Equal(f.get("/pub/releases/v2/a.tgz", nil).Body.String(), "aa")

	// The refs page links tags with files to their release.
	body = f.get("/pub/refs", nil).Body.String()
	is.True(strings.Contains(body, `href="/pub/releases#`+releaseAnchor("v1")+`">files</a>`))

	// Every repository page has the tab.
	for _, p := range []string{"/pub", "/pub/tree", "/pub/log", "/pub/refs"} {
		is.True(strings.Contains(f.get(p, nil).Body.String(), `href="/pub/releases"`))
	}

	// The page is the web UI's, so it only answers GET and HEAD.
	is.Equal(f.do(http.MethodPost, "/pub/releases", nil).Code, http.StatusMethodNotAllowed)
	is.Equal(f.do(http.MethodHead, "/pub/releases", nil).Code, http.StatusOK)
}

func TestUIReleasesEmpty(t *testing.T) {
	is := is.New(t)
	f := newUIFixture(t)
	body := f.get("/pub/releases", nil).Body.String()
	is.True(strings.Contains(body, "No releases."))
	is.True(strings.Contains(body, `curl -fsS -T FILE -H &#34;Authorization: token $ICY_TOKEN&#34; http://localhost:23232/pub/releases/TAG/FILE`))
	body = f.get("/org/nested/releases", nil).Body.String()
	is.True(strings.Contains(body, "http://localhost:23232/org/nested/releases/TAG/FILE"))
	is.True(!strings.Contains(f.get("/pub/refs", nil).Body.String(), ">files</a>"))
}

func TestUIReleasesDisabled(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	f.cfg.Releases.Enabled = false
	owner := f.login(t, f.owner)
	is.Equal(f.get("/pub/releases", owner).Code, http.StatusNotFound)
	for _, p := range []string{"/pub", "/pub/tree", "/pub/refs"} {
		body := f.get(p, owner).Body.String()
		is.True(!strings.Contains(body, "/pub/releases"))
		is.True(!strings.Contains(body, ">releases</a>"))
	}
}

// TestUIReleasesEscaping checks tag names full of HTML and URL syntax
// render as text and their links lead back to the same release.
func TestUIReleasesEscaping(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	tags := []string{`<b>x</b>`, `a"b'c`, `x&y=1`, `#frag`, `100%`, "\u00e9t\u00e9-\u65e5\u672c"}
	for _, tag := range tags {
		f.git(t, "pub", "tag", tag, "main")
		f.put(t, "pub", tag, "f.txt", "file of "+tag)
	}

	body := f.get("/pub/releases", nil).Body.String()
	is.True(!strings.Contains(body, "<b>x</b>"))
	is.True(strings.Contains(body, "&lt;b&gt;x&lt;/b&gt;"))
	is.True(!strings.Contains(body, `a"b'c`))

	links := hrefs(body)
	for _, tag := range tags {
		var download, tree string
		for _, l := range links {
			if l == releaseFileURL("pub", tag, "f.txt") {
				download = l
			}
			if l == pageURL("pub", "tree", "", tag) {
				tree = l
			}
		}
		if download == "" || tree == "" {
			t.Fatalf("tag %q: links missing from page: %q", tag, links)
		}
		w := f.get(download, nil)
		is.Equal(w.Code, http.StatusOK)
		is.Equal(w.Body.String(), "file of "+tag)
		w = f.get(tree, nil)
		is.Equal(w.Code, http.StatusOK)
		is.True(strings.Contains(w.Body.String(), "README.md"))
	}

	// The refs page links reach the right section.
	refs := f.get("/pub/refs", nil).Body.String()
	for _, tag := range tags {
		want := "/pub/releases#" + releaseAnchor(tag)
		is.True(strings.Contains(strings.Join(hrefs(refs), "\n"), want))
		is.True(strings.Contains(body, `id="`+releaseAnchor(tag)+`"`))
	}
}

// gitOut runs git in the bare directory of a fixture repository and
// returns what it prints.
func (f *releaseFixture) gitOut(t *testing.T, repo string, args ...string) string {
	t.Helper()
	dir := filepath.Join(f.cfg.DataPath, "repos", repo+".git")
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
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

// commitAndRetag makes a new commit in a fixture repository and moves tag
// to it. It returns the new commit id.
func (f *releaseFixture) commitAndRetag(t *testing.T, repo, tag string) string {
	t.Helper()
	id := f.gitOut(t, repo, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "second")
	f.gitOut(t, repo, "tag", "-f", tag, id)
	return id
}
