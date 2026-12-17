package web

import (
	"html"
	"net/http"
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
