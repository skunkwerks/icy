package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/access"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/proto"
)

// TestAuthorizeRelease pins the order of the release checks. For a caller
// who cannot read, a private repository (!readable, NoAccess) and a missing
// one (!readable, whatever level a missing name gives) must get the same
// verdict.
func TestAuthorizeRelease(t *testing.T) {
	type caller struct {
		name      string
		anonymous bool
		badCreds  bool
		missing   access.AccessLevel
	}
	callers := []caller{
		{"anonymous", true, false, access.ReadOnlyAccess},
		{"anonymous no-access", true, false, access.NoAccess},
		{"anonymous read-write", true, false, access.ReadWriteAccess},
		{"anonymous admin", true, false, access.AdminAccess},
		{"bad credentials", true, true, access.ReadOnlyAccess},
		{"signed-in", false, false, access.ReadWriteAccess},
	}
	for _, c := range callers {
		for _, write := range []bool{false, true} {
			for _, keyless := range []bool{false, true} {
				private := authorizeRelease(write, false, access.NoAccess, c.anonymous, c.badCreds, keyless)
				missing := authorizeRelease(write, false, c.missing, c.anonymous, c.badCreds, keyless)
				if private != missing {
					t.Errorf("%s write=%v keyless=%v: private %v, missing %v", c.name, write, keyless, private, missing)
				}
			}
		}
	}

	for _, c := range []struct {
		name                         string
		write, readable              bool
		level                        access.AccessLevel
		anonymous, badCreds, keyless bool
		want                         verdict
	}{
		{"anonymous, keyless off", false, true, access.ReadOnlyAccess, true, false, false, unauthorized},
		{"bad credentials, keyless off", false, true, access.ReadOnlyAccess, true, true, false, unauthorized},
		{"bad credentials", false, true, access.ReadOnlyAccess, true, true, true, forbid},
		{"bad credentials, write", true, true, access.ReadOnlyAccess, true, true, true, forbid},
		{"anonymous, unreadable", false, false, access.NoAccess, true, false, true, denyUnreadable},
		{"signed-in, unreadable", false, false, access.NoAccess, false, false, true, denyUnreadable},
		{"signed-in, unreadable, write", true, false, access.NoAccess, false, false, true, denyUnreadable},
		{"anonymous read", false, true, access.ReadOnlyAccess, true, false, true, serve},
		{"anonymous write", true, true, access.ReadOnlyAccess, true, false, true, unauthorized},
		{"anonymous write, anon read-write", true, true, access.ReadWriteAccess, true, false, true, unauthorized},
		{"anonymous write, anon admin", true, true, access.AdminAccess, true, false, true, unauthorized},
		{"reader write", true, true, access.ReadOnlyAccess, false, false, true, forbid},
		{"writer write", true, true, access.ReadWriteAccess, false, false, true, serve},
		{"admin write", true, true, access.AdminAccess, false, false, true, serve},
		{"reader read", false, true, access.ReadOnlyAccess, false, false, false, serve},
	} {
		if got := authorizeRelease(c.write, c.readable, c.level, c.anonymous, c.badCreds, c.keyless); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// releaseFixture adds release files and callers to the web UI fixture.
// Each of pub, hid and secret has a file v1/f.txt.
type releaseFixture struct {
	*uiFixture
	admin, reader, writer, ghost proto.User
}

const releaseBody = "release file contents\n"

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	is := is.New(t)
	f := &releaseFixture{uiFixture: newUIFixture(t)}
	var err error
	f.admin, err = f.be.CreateUser(f.ctx, "boss", proto.UserOptions{Admin: true})
	is.NoErr(err)
	f.reader, err = f.be.CreateUser(f.ctx, "reader", proto.UserOptions{})
	is.NoErr(err)
	f.writer, err = f.be.CreateUser(f.ctx, "writer", proto.UserOptions{})
	is.NoErr(err)
	f.ghost, err = f.be.CreateUser(f.ctx, "ghost", proto.UserOptions{})
	is.NoErr(err)
	ownerCtx := proto.WithUserContext(f.ctx, f.owner)
	for _, name := range []string{"pub", "hid", "secret", "org/nested"} {
		is.NoErr(f.be.AddCollaborator(ownerCtx, name, "reader", access.ReadOnlyAccess))
		is.NoErr(f.be.AddCollaborator(ownerCtx, name, "writer", access.ReadWriteAccess))
		f.put(t, name, "v1", "f.txt", releaseBody)
	}
	return f
}

// put stores a release file through the backend.
func (f *releaseFixture) put(t *testing.T, repo, tag, name, body string) {
	t.Helper()
	r, err := f.be.Repository(f.ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.be.CreateReleaseAsset(f.ctx, r, f.owner, tag, name, strings.NewReader(body), ""); err != nil {
		t.Fatal(err)
	}
}

func (f *releaseFixture) token(t *testing.T, u proto.User) string {
	t.Helper()
	tok, err := f.be.CreateAccessToken(f.ctx, u, "t", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// send serves a request with a body and header pairs.
func (f *releaseFixture) send(method, path string, body io.Reader, cookie *http.Cookie, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, body)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

func (f *releaseFixture) releaseDir(t *testing.T, repo string) string {
	t.Helper()
	r, err := f.be.Repository(f.ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(f.cfg.DataPath, "releases", strconv.FormatInt(r.ID(), 10))
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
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

func (f *releaseFixture) assets(t *testing.T, repo string) []proto.ReleaseAsset {
	t.Helper()
	r, err := f.be.Repository(f.ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.be.ReleaseAssets(f.ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func basicAuth(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// TestReleaseAccessMatrix runs every caller against every method on a
// public, an unlisted and a private repository.
func TestReleaseAccessMatrix(t *testing.T) {
	f := newReleaseFixture(t)

	expired, err := f.be.CreateAccessToken(f.ctx, f.writer, "old", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ghostToken := f.token(t, f.ghost)
	is.New(t).NoErr(f.be.DeleteUser(f.ctx, "ghost"))
	ownerCookie := f.login(t, f.owner)

	type caller struct {
		name   string
		auth   func(repo string) string
		cookie *http.Cookie
		// want gives the status for a method on a repository.
		want func(repo, method string) int
	}
	const (
		ok      = 0 // the method's success status
		noAuth  = http.StatusUnauthorized
		denied  = http.StatusForbidden
		missing = http.StatusNotFound
	)
	readOnly := func(public, private int) func(string, string) int {
		return func(repo, method string) int {
			if repo == "secret" {
				return private
			}
			if releaseWrite(method) {
				return public
			}
			return ok
		}
	}
	all := func(code int) func(string, string) int {
		return func(string, string) int { return code }
	}
	static := func(s string) func(string) string { return func(string) string { return s } }

	callers := []caller{
		{"anonymous", static(""), nil, readOnly(noAuth, noAuth)},
		{"bad token", static("Token icy_nope"), nil, readOnly(noAuth, noAuth)},
		{"expired token", static("Token " + expired), nil, readOnly(noAuth, noAuth)},
		{"deleted user token", static("Token " + ghostToken), nil, readOnly(noAuth, noAuth)},
		{"bad password", static(basicAuth("owner", "nope")), nil, all(denied)},
		{"bad token as user", static(basicAuth("icy_nope", "")), nil, all(denied)},
		{"stranger", static("Token " + f.token(t, f.stranger)), nil, readOnly(denied, missing)},
		{"reader", static("Token " + f.token(t, f.reader)), nil, func(_, method string) int {
			if releaseWrite(method) {
				return denied
			}
			return ok
		}},
		{"writer", static("Token " + f.token(t, f.writer)), nil, all(ok)},
		{"writer basic", static(basicAuth("writer", f.token(t, f.writer))), nil, all(ok)},
		{"owner", static("Token " + f.token(t, f.owner)), nil, all(ok)},
		{"admin", static("Token " + f.token(t, f.admin)), nil, all(ok)},
		{"jwt for this repo", func(repo string) string { return "Bearer " + mintJWT(f.ctx, t, f.writer, repo) }, nil, all(ok)},
		{"jwt for another repo", func(string) string { return "Bearer " + mintJWT(f.ctx, t, f.writer, "org/nested") }, nil, all(denied)},
		{"session cookie only", static(""), ownerCookie, func(repo, method string) int {
			if releaseWrite(method) {
				return noAuth
			}
			return ok
		}},
	}

	n := 0
	for _, c := range callers {
		for _, repo := range []string{"pub", "hid", "secret"} {
			for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete} {
				n++
				name := "f.txt"
				var body io.Reader
				switch method {
				case http.MethodPut:
					name = fmt.Sprintf("new-%d", n)
					body = strings.NewReader("uploaded")
				case http.MethodDelete:
					name = fmt.Sprintf("del-%d", n)
					f.put(t, repo, "v1", name, "to delete")
				}
				w := f.send(method, "/"+repo+"/releases/v1/"+name, body, c.cookie, "Authorization", c.auth(repo))
				want := c.want(repo, method)
				if want == ok {
					want = map[string]int{http.MethodGet: 200, http.MethodHead: 200, http.MethodPut: 201, http.MethodDelete: 204}[method]
				}
				if w.Code != want {
					t.Errorf("%s %s %s: got %d, want %d (%s)", c.name, method, repo, w.Code, want, w.Body.String())
				}
				if w.Code == noAuth && w.Header().Get("WWW-Authenticate") == "" {
					t.Errorf("%s %s %s: 401 without a challenge", c.name, method, repo)
				}
			}
		}
	}
}

// TestReleaseKeylessOff checks anonymous callers get a challenge for
// every method when keyless access is off.
func TestReleaseKeylessOff(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	is.NoErr(f.be.SetAllowKeyless(f.ctx, false))
	for _, repo := range []string{"pub", "hid", "secret", "ghost"} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete} {
			w := f.send(method, "/"+repo+"/releases/v1/f.txt", strings.NewReader("x"), nil)
			is.Equal(w.Code, http.StatusUnauthorized)
			is.True(w.Header().Get("WWW-Authenticate") != "")
		}
	}
	// A token still works.
	is.Equal(f.send(http.MethodGet, "/secret/releases/v1/f.txt", nil, nil, "Authorization", "Token "+f.token(t, f.reader)).Code, http.StatusOK)
}

// TestReleaseSessionNeverWrites checks the session cookie alone never
// authorizes a write, whatever the request says about where it came from.
func TestReleaseSessionNeverWrites(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	for _, u := range []proto.User{f.owner, f.admin, f.writer} {
		cookie := f.login(t, u)
		for _, origin := range []string{"", "http://localhost:23232", "https://evil.example", "null"} {
			for _, site := range []string{"", "same-origin", "same-site", "cross-site", "none"} {
				for _, repo := range []string{"pub", "secret"} {
					hdr := []string{"Origin", origin, "Sec-Fetch-Site", site, "Referer", "http://localhost:23232/" + repo + "/releases"}
					w := f.send(http.MethodPut, "/"+repo+"/releases/v1/sneaky", strings.NewReader("x"), cookie, hdr...)
					is.Equal(w.Code, http.StatusUnauthorized)
					w = f.send(http.MethodDelete, "/"+repo+"/releases/v1/f.txt", nil, cookie, hdr...)
					is.Equal(w.Code, http.StatusUnauthorized)
				}
			}
		}
	}
	for _, repo := range []string{"pub", "secret"} {
		is.Equal(len(f.assets(t, repo)), 1)
	}

	// An Authorization header, even a bad one, means the session is not
	// used for reads either.
	cookie := f.login(t, f.owner)
	is.Equal(f.send(http.MethodGet, "/secret/releases/v1/f.txt", nil, cookie).Code, http.StatusOK)
	is.Equal(f.send(http.MethodGet, "/secret/releases/v1/f.txt", nil, cookie, "Authorization", "Token icy_nope").Code, http.StatusUnauthorized)
}

// TestReleaseAnonymousWriteAccess checks anonymous callers cannot write
// even when anon-access would let them push.
func TestReleaseAnonymousWriteAccess(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	for _, level := range []access.AccessLevel{access.ReadWriteAccess, access.AdminAccess} {
		is.NoErr(f.be.SetAnonAccess(f.ctx, level))
		for _, repo := range []string{"pub", "hid", "secret"} {
			w := f.send(http.MethodPut, "/"+repo+"/releases/v1/anon", strings.NewReader("x"), nil)
			is.Equal(w.Code, http.StatusUnauthorized)
			w = f.send(http.MethodDelete, "/"+repo+"/releases/v1/f.txt", nil, nil)
			is.Equal(w.Code, http.StatusUnauthorized)
			is.Equal(len(f.assets(t, repo)), 1)
		}
	}
}

// TestReleaseMessagesNeedRead checks "no such tag" and "no such file" are
// only told to a caller who can read the repository.
func TestReleaseMessagesNeedRead(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	stranger := "Token " + f.token(t, f.stranger)
	writer := "Token " + f.token(t, f.writer)

	for _, auth := range []string{"", stranger} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			for _, p := range []string{"/secret/releases/nosuchtag/f.txt", "/secret/releases/v1/nosuchfile"} {
				body := f.send(method, p, strings.NewReader("x"), nil, "Authorization", auth).Body.String()
				is.True(!strings.Contains(body, "no such"))
			}
		}
	}

	w := f.send(http.MethodPut, "/secret/releases/nosuchtag/f.txt", strings.NewReader("x"), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusNotFound)
	is.Equal(w.Body.String(), "no such tag\n")
	w = f.send(http.MethodGet, "/secret/releases/v1/nosuchfile", nil, nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusNotFound)
	is.Equal(w.Body.String(), "no such file\n")
	w = f.send(http.MethodDelete, "/secret/releases/v1/nosuchfile", nil, nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusNotFound)
	is.Equal(w.Body.String(), "no such file\n")

	// A branch is not a tag.
	w = f.send(http.MethodPut, "/secret/releases/main/f.txt", strings.NewReader("x"), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusNotFound)
	is.Equal(w.Body.String(), "no such tag\n")
}

// TestReleaseRoutes checks paths that look like git requests reach the
// release handler, and paths the parser refuses answer 404 for everyone.
func TestReleaseRoutes(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	writer := "Token " + f.token(t, f.writer)
	f.put(t, "pub", "v1", "HEAD", "head file")

	is.Equal(f.send(http.MethodGet, "/pub/releases/v1/HEAD", nil, nil).Body.String(), "head file")

	// A tag ending in "info" with a file named "refs".
	f.git(t, "pub", "tag", "x/info", "v1")
	w := f.send(http.MethodPut, "/pub/releases/x/info/refs", strings.NewReader("refs file"), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusCreated)
	is.Equal(f.send(http.MethodGet, "/pub/releases/x/info/refs", nil, nil).Body.String(), "refs file")

	// With the smart HTTP query the same path is a git request, for a
	// repository named pub/releases/x that does not exist.
	w = f.send(http.MethodGet, "/pub/releases/x/info/refs?service=git-upload-pack", nil, nil)
	is.True(w.Code != http.StatusOK)
	is.True(!strings.Contains(w.Body.String(), "refs file"))

	// One URL per file: no .git, no other spelling of "releases", no
	// encoded slash, no dot segments.
	for _, p := range []string{
		"/pub.git/releases/v1/f.txt",
		"/pub/Releases/v1/f.txt",
		"/pub/releases/v1%2Ff.txt",
		"/pub%2Freleases/v1/f.txt",
		"/pub/releases/f.txt",
		"/pub/releases/v1/.hidden",
		"/login/releases/v1/f.txt",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			w := f.send(method, p, strings.NewReader("x"), nil, "Authorization", writer)
			is.Equal(w.Code, http.StatusNotFound)
			is.True(!strings.Contains(w.Body.String(), "release file"))
		}
	}
	is.Equal(len(f.assets(t, "pub")), 3)

	// mux redirects a path with dot segments before any handler runs,
	// and the parser refuses them anyway (see release_path_test.go).
	// Either way nothing is served or stored.
	for _, p := range []string{"/pub/releases/v1/%2e%2e", "/pub/releases/v1/../f.txt", "/pub/releases//v1/f.txt"} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			w := f.send(method, p, strings.NewReader("x"), nil, "Authorization", writer)
			is.True(w.Code == http.StatusNotFound || w.Code == http.StatusMovedPermanently)
			is.True(!strings.Contains(w.Body.String(), "release file"))
		}
	}
	is.Equal(len(f.assets(t, "pub")), 3)

	// Other methods are refused before anything is looked up.
	for _, name := range []string{"pub", "secret", "ghost"} {
		w := f.send(http.MethodPost, "/"+name+"/releases/v1/f.txt", strings.NewReader("x"), nil)
		is.Equal(w.Code, http.StatusMethodNotAllowed)
		is.Equal(w.Header().Get("Allow"), "GET, HEAD, PUT, DELETE")
	}
}

// git runs git in the bare directory of a fixture repository.
func (f *releaseFixture) git(t *testing.T, repo string, args ...string) {
	t.Helper()
	dir := filepath.Join(f.cfg.DataPath, "repos", repo+".git")
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// TestReleaseUploadBody covers the upload rules over HTTP.
func TestReleaseUploadBody(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	writer := "Token " + f.token(t, f.writer)
	dir := f.releaseDir(t, "pub")
	f.cfg.Releases.MaxFileSize = 10

	assertClean := func() {
		t.Helper()
		is.Equal(len(f.assets(t, "pub")), 1)
		is.Equal(dirNames(t, filepath.Join(dir, "objects")), []string{"1"})
		is.Equal(len(dirNames(t, filepath.Join(dir, "incomplete"))), 0)
	}

	// Over the cap with a truthful Content-Length.
	w := f.send(http.MethodPut, "/pub/releases/v1/big", strings.NewReader(strings.Repeat("x", 11)), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusRequestEntityTooLarge)
	assertClean()

	// With a false small one: only the bytes read count.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/pub/releases/v1/big", strings.NewReader(strings.Repeat("x", 100)))
	req.ContentLength = 5
	req.Header.Set("Authorization", writer)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	is.Equal(rec.Code, http.StatusRequestEntityTooLarge)
	assertClean()

	// Chunked, with no length at all.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/pub/releases/v1/big", io.MultiReader(strings.NewReader(strings.Repeat("x", 8)), strings.NewReader(strings.Repeat("x", 8))))
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("Authorization", writer)
	rec = httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	is.Equal(rec.Code, http.StatusRequestEntityTooLarge)
	assertClean()

	// A client that goes away halfway.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/pub/releases/v1/cut", &cutReader{})
	req.ContentLength = -1
	req.Header.Set("Authorization", writer)
	rec = httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	is.Equal(rec.Code, http.StatusBadRequest)
	assertClean()

	// Empty body.
	w = f.send(http.MethodPut, "/pub/releases/v1/empty", strings.NewReader(""), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusBadRequest)
	assertClean()

	// Checksums: wrong, malformed, upper case.
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	w = f.send(http.MethodPut, "/pub/releases/v1/c", strings.NewReader("abc"), nil, "Authorization", writer, "X-Checksum-Sha256", sum("abd"))
	is.Equal(w.Code, http.StatusUnprocessableEntity)
	assertClean()
	for _, bad := range []string{"abc", sum("abc")[:63] + "g", sum("abc") + "00", "sha256:" + sum("abc")[7:]} {
		w = f.send(http.MethodPut, "/pub/releases/v1/c", strings.NewReader("abc"), nil, "Authorization", writer, "X-Checksum-Sha256", bad)
		is.Equal(w.Code, http.StatusBadRequest)
	}
	assertClean()
	w = f.send(http.MethodPut, "/pub/releases/v1/c", strings.NewReader("abc"), nil, "Authorization", writer, "X-Checksum-Sha256", strings.ToUpper(sum("abc")))
	is.Equal(w.Code, http.StatusCreated)

	// The answer to a good upload.
	var got map[string]any
	is.NoErr(json.Unmarshal(w.Body.Bytes(), &got))
	is.Equal(got["tag"], "v1")
	is.Equal(got["name"], "c")
	is.Equal(got["size"], float64(3))
	is.Equal(got["sha256"], sum("abc"))
	_, err := time.Parse(time.RFC3339, got["created_at"].(string))
	is.NoErr(err)
	is.Equal(got["commit"], f.gitOut(t, "pub", "rev-parse", "v1^{commit}"))
	is.Equal(len(got), 6)
	is.Equal(w.Header().Get("Location"), "/pub/releases/v1/c")
	is.Equal(w.Header().Get("Content-Type"), "application/json")

	// A duplicate is 409 and leaves the stored file alone.
	w = f.send(http.MethodPut, "/pub/releases/v1/c", strings.NewReader("zzz"), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusConflict)
	is.Equal(f.send(http.MethodGet, "/pub/releases/v1/c", nil, nil).Body.String(), "abc")
	is.Equal(len(dirNames(t, filepath.Join(dir, "incomplete"))), 0)
}

// cutReader sends a few bytes and then fails like a dropped connection.
type cutReader struct{ sent bool }

func (c *cutReader) Read(p []byte) (int, error) {
	if c.sent {
		return 0, io.ErrUnexpectedEOF
	}
	c.sent = true
	return copy(p, "part"), nil
}

// TestReleaseConcurrentUploadsHTTP checks two uploads of the same name give
// exactly one 201 and one 409, and the winner's bytes are stored.
func TestReleaseConcurrentUploadsHTTP(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	writer := "Token " + f.token(t, f.writer)
	bodies := []string{strings.Repeat("a", 256<<10), strings.Repeat("b", 256<<10)}
	codes := make([]int, len(bodies))
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Go(func() {
			codes[i] = f.send(http.MethodPut, "/pub/releases/v1/race", strings.NewReader(body), nil, "Authorization", writer).Code
		})
	}
	wg.Wait()

	winner := -1
	for i, c := range codes {
		if c == http.StatusCreated {
			is.Equal(winner, -1)
			winner = i
		} else {
			is.Equal(c, http.StatusConflict)
		}
	}
	is.True(winner >= 0)
	w := f.send(http.MethodGet, "/pub/releases/v1/race", nil, nil)
	is.Equal(w.Body.String(), bodies[winner])
	h := sha256.Sum256([]byte(bodies[winner]))
	is.Equal(w.Header().Get("X-Checksum-Sha256"), hex.EncodeToString(h[:]))
	is.Equal(len(dirNames(t, filepath.Join(f.releaseDir(t, "pub"), "incomplete"))), 0)
}

// releaseDownloadHeaders are the headers every download carries.
var releaseDownloadHeaders = []string{"Content-Type", "Content-Disposition", "X-Content-Type-Options", "Content-Security-Policy", "ETag", "X-Checksum-Sha256", "Cache-Control"}

func assertDownloadHeaders(t *testing.T, w *httptest.ResponseRecorder, name, sum string) {
	t.Helper()
	want := map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Disposition":     `attachment; filename="` + name + `"`,
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "sandbox; default-src 'none'",
		"ETag":                    `"` + sum + `"`,
		"X-Checksum-Sha256":       sum,
		"Cache-Control":           "no-cache",
	}
	for _, k := range releaseDownloadHeaders {
		if got := w.Header().Get(k); got != want[k] {
			t.Errorf("%s = %q, want %q", k, got, want[k])
		}
	}
}

func TestReleaseDownload(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	h := sha256.Sum256([]byte(releaseBody))
	sum := hex.EncodeToString(h[:])

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := f.send(method, "/pub/releases/v1/f.txt", nil, nil)
		is.Equal(w.Code, http.StatusOK)
		assertDownloadHeaders(t, w, "f.txt", sum)
		is.Equal(w.Header().Get("Content-Length"), strconv.Itoa(len(releaseBody)))
		if method == http.MethodGet {
			is.Equal(w.Body.String(), releaseBody)
		} else {
			is.Equal(w.Body.Len(), 0)
		}

		w = f.send(method, "/pub/releases/v1/f.txt", nil, nil, "Range", "bytes=0-6")
		is.Equal(w.Code, http.StatusPartialContent)
		assertDownloadHeaders(t, w, "f.txt", sum)
		is.Equal(w.Header().Get("Content-Range"), fmt.Sprintf("bytes 0-6/%d", len(releaseBody)))
		if method == http.MethodGet {
			is.Equal(w.Body.String(), releaseBody[:7])
		}
	}

	// If-None-Match with the sha answers 304.
	w := f.send(http.MethodGet, "/pub/releases/v1/f.txt", nil, nil, "If-None-Match", `"`+sum+`"`)
	is.Equal(w.Code, http.StatusNotModified)
	w = f.send(http.MethodGet, "/pub/releases/v1/f.txt", nil, nil, "If-None-Match", `"other"`)
	is.Equal(w.Code, http.StatusOK)

	// A range past the end.
	w = f.send(http.MethodGet, "/pub/releases/v1/f.txt", nil, nil, "Range", "bytes=1000-2000")
	is.Equal(w.Code, http.StatusRequestedRangeNotSatisfiable)

	// Hostile content is never served as itself.
	f.put(t, "pub", "v1", "page.html", "<html><script>alert(document.cookie)</script></html>")
	f.put(t, "pub", "v1", "img.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	for _, name := range []string{"page.html", "img.svg"} {
		w := f.send(http.MethodGet, "/pub/releases/v1/"+name, nil, nil, "Accept", "text/html")
		is.Equal(w.Code, http.StatusOK)
		is.Equal(w.Header().Get("Content-Type"), "application/octet-stream")
		is.True(strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;"))
		is.Equal(w.Header().Get("X-Content-Type-Options"), "nosniff")
		is.True(strings.HasPrefix(w.Header().Get("Content-Security-Policy"), "sandbox"))
	}
}

func TestReleaseDeleteAndRepoLifecycle(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	owner := "Token " + f.token(t, f.owner)
	dir := f.releaseDir(t, "pub")

	w := f.send(http.MethodDelete, "/pub/releases/v1/f.txt", nil, nil, "Authorization", owner)
	is.Equal(w.Code, http.StatusNoContent)
	is.Equal(w.Body.Len(), 0)
	is.Equal(f.send(http.MethodGet, "/pub/releases/v1/f.txt", nil, nil).Code, http.StatusNotFound)
	is.Equal(len(dirNames(t, filepath.Join(dir, "objects"))), 0)

	// A rename keeps the files at the new name only.
	f.put(t, "pub", "v1", "g.txt", "g")
	is.NoErr(f.be.RenameRepository(proto.WithUserContext(f.ctx, f.owner), "pub", "team/pub"))
	is.Equal(f.send(http.MethodGet, "/team/pub/releases/v1/g.txt", nil, nil).Body.String(), "g")
	is.Equal(f.send(http.MethodGet, "/pub/releases/v1/g.txt", nil, nil).Code, http.StatusUnauthorized)
	is.Equal(f.send(http.MethodGet, "/pub/releases/v1/g.txt", nil, nil, "Authorization", owner).Code, http.StatusNotFound)

	// A repository delete removes the files.
	is.NoErr(f.be.DeleteRepository(proto.WithUserContext(f.ctx, f.owner), "team/pub"))
	_, err := os.Stat(dir)
	is.True(errors.Is(err, os.ErrNotExist))
	var n int
	is.NoErr(db.FromContext(f.ctx).GetContext(f.ctx, &n, "SELECT COUNT(*) FROM release_assets"))
	is.Equal(n, 3) // hid, secret and org/nested keep theirs
}

// TestReleasesDisabledHTTP checks every release URL is 404 when the
// feature is off, for the owner too.
func TestReleasesDisabledHTTP(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	f.addLegacyRepo(t, "a/releases", false)
	owner := "Token " + f.token(t, f.owner)
	f.cfg.Releases.Enabled = false
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodPost} {
		for _, auth := range []string{"", owner} {
			answers := map[string]uiAnswer{}
			for _, repo := range []string{"pub", "secret", "ghost"} {
				w := f.send(method, "/"+repo+"/releases/v1/f.txt", strings.NewReader("x"), nil, "Authorization", auth)
				is.True(w.Code == http.StatusNotFound || w.Code == http.StatusMethodNotAllowed)
				is.True(!strings.Contains(w.Body.String(), releaseBody))
				answers[repo] = uiAnswerOf(w)
			}
			// A private repository still answers like a missing one.
			is.Equal(answers["secret"], answers["ghost"])
		}
	}

	// With releases off no URL is a release URL, so every git request for
	// a repository with a "releases" segment reaches git, as it did before
	// release files existed.
	is.Equal(f.send(http.MethodGet, "/a/releases/HEAD", nil, nil).Code, http.StatusOK)
	is.Equal(f.send(http.MethodGet, "/a/releases/info/refs?service=git-upload-pack", nil, nil).Code, http.StatusOK)

	// Nothing was stored or removed while they were off.
	f.cfg.Releases.Enabled = true
	is.Equal(len(f.assets(t, "pub")), 1)
}

// TestReleasesWithoutWebUI checks uploads, downloads and deletes work when
// the web UI is off.
func TestReleasesWithoutWebUI(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	f.cfg.Web.Enabled = false
	f.handler = NewRouter(f.ctx)
	writer := "Token " + f.token(t, f.writer)

	w := f.send(http.MethodPut, "/pub/releases/v1/new.bin", bytes.NewReader([]byte("bytes")), nil, "Authorization", writer)
	is.Equal(w.Code, http.StatusCreated)
	is.Equal(f.send(http.MethodGet, "/pub/releases/v1/new.bin", nil, nil).Body.String(), "bytes")
	is.Equal(f.send(http.MethodGet, "/secret/releases/v1/f.txt", nil, nil, "Authorization", writer).Body.String(), releaseBody)
	is.Equal(f.send(http.MethodDelete, "/pub/releases/v1/new.bin", nil, nil, "Authorization", writer).Code, http.StatusNoContent)
	is.Equal(f.send(http.MethodGet, "/pub/releases", nil, nil).Code, http.StatusNotFound)
}

// TestReleaseLegacyGitRequests checks that a repository whose name has a
// "releases" segment keeps git, LFS and go-get access over HTTP. Its git
// URLs have the shape of release URLs.
func TestReleaseLegacyGitRequests(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	owner := "Token " + f.token(t, f.owner)
	for _, name := range []string{"a/releases", "a/releases/b"} {
		f.addLegacyRepo(t, name, false)
		for _, base := range []string{"/" + name, "/" + name + ".git"} {
			w := f.send(http.MethodGet, base+"/info/refs?service=git-upload-pack", nil, nil)
			is.Equal(w.Code, http.StatusOK)
			is.Equal(w.Header().Get("Content-Type"), "application/x-git-upload-pack-advertisement")

			w = f.send(http.MethodGet, base+"/info/refs?service=git-receive-pack", nil, nil, "Authorization", owner)
			is.Equal(w.Code, http.StatusOK)
			is.Equal(w.Header().Get("Content-Type"), "application/x-git-receive-pack-advertisement")

			// A fetch with no wants. Git answers it, not the release handler.
			w = f.send(http.MethodPost, base+"/git-upload-pack", strings.NewReader("0000"), nil,
				"Content-Type", "application/x-git-upload-pack-request")
			is.Equal(w.Code, http.StatusOK)
			is.Equal(w.Header().Get("Content-Type"), "application/x-git-upload-pack-result")
		}

		// git-lfs always adds .git to the remote URL. The batch handler
		// answers this broken request, not the release handler.
		w := f.send(http.MethodPost, "/"+name+".git/info/lfs/objects/batch", strings.NewReader("{"), nil,
			"Authorization", owner, "Content-Type", "application/vnd.git-lfs+json", "Accept", "application/vnd.git-lfs+json")
		is.Equal(w.Code, http.StatusUnprocessableEntity)

		w = f.send(http.MethodGet, "/"+name+"?go-get=1", nil, nil)
		is.Equal(w.Code, http.StatusOK)
		is.True(strings.Contains(w.Body.String(), "go-import"))
	}

	// None of this opens a way into release files: the same shapes on an
	// ordinary repository are git requests for a name that does not exist.
	for _, p := range []string{
		"/pub/releases/v1/info/refs?service=git-upload-pack",
		"/pub/releases/v1.git/f.txt",
		"/pub/releases/x.git/v1/f.txt",
	} {
		w := f.send(http.MethodGet, p, nil, nil, "Authorization", owner)
		is.True(w.Code != http.StatusOK)
		is.True(!strings.Contains(w.Body.String(), releaseBody))
	}
	w := f.send(http.MethodPost, "/pub/releases/v1/git-receive-pack", strings.NewReader("0000"), nil,
		"Authorization", owner, "Content-Type", "application/x-git-receive-pack-request")
	is.True(w.Code != http.StatusOK)
	is.Equal(len(f.assets(t, "pub")), 1)
}

// TestReleaseLegacyNames checks repositories whose names became reserved
// keep git access and cannot be reached through any release URL.
func TestReleaseLegacyNames(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	f.addLegacyRepo(t, "a/releases", false)
	f.addLegacyRepo(t, "login", false)
	f.put(t, "a/releases", "v1", "f.txt", "legacy")
	f.put(t, "login", "v1", "f.txt", "legacy")
	owner := "Token " + f.token(t, f.owner)

	// Clone and push still work over HTTP with the .git suffix.
	for _, name := range []string{"a/releases", "login"} {
		is.Equal(f.send(http.MethodGet, "/"+name+".git/info/refs?service=git-upload-pack", nil, nil).Code, http.StatusOK)
		is.Equal(f.send(http.MethodGet, "/"+name+".git/info/refs?service=git-receive-pack", nil, nil, "Authorization", owner).Code, http.StatusOK)
	}

	// Their web pages are gone.
	ownerCookie := f.login(t, f.owner)
	missing := uiAnswerOf(f.get("/ghost", ownerCookie))
	is.Equal(uiAnswerOf(f.get("/a/releases", ownerCookie)), missing)

	// No release URL reaches their files.
	for _, p := range []string{
		"/a/releases/releases/v1/f.txt",
		"/a/releases/v1/f.txt",
		"/a/releases.git/releases/v1/f.txt",
		"/login/releases/v1/f.txt",
		"/login.git/releases/v1/f.txt",
	} {
		for _, auth := range []string{"", owner} {
			w := f.send(http.MethodGet, p, nil, nil, "Authorization", auth)
			is.True(w.Code != http.StatusOK)
			is.True(!strings.Contains(w.Body.String(), "legacy"))
		}
	}
}

// TestReleaseUploadStalls checks that an upload that stops sending is ended
// by the server, and leaves nothing behind. Without a limit a caller with
// write access could hold a connection open for good.
func TestReleaseUploadStalls(t *testing.T) {
	is := is.New(t)
	f := newReleaseFixture(t)
	writer := "Token " + f.token(t, f.writer)

	old := releaseUploadIdle
	releaseUploadIdle = 200 * time.Millisecond
	t.Cleanup(func() { releaseUploadIdle = old })

	srv := httptest.NewServer(f.handler)
	t.Cleanup(srv.Close)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	is.NoErr(err)
	defer conn.Close() //nolint:errcheck

	// Promise 100 bytes, send 3, then say nothing.
	_, err = fmt.Fprintf(conn, "PUT /pub/releases/v1/stalled.bin HTTP/1.1\r\nHost: icy\r\nAuthorization: %s\r\nContent-Length: 100\r\n\r\nabc", writer)
	is.NoErr(err)

	is.NoErr(conn.SetReadDeadline(time.Now().Add(5 * time.Second)))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("the server did not end a stalled upload: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	is.Equal(resp.StatusCode, http.StatusRequestTimeout)

	is.Equal(len(f.assets(t, "pub")), 1)
	is.Equal(len(dirNames(t, filepath.Join(f.releaseDir(t, "pub"), "incomplete"))), 0)

	// A connection that is only idle between two uploads is not cut off:
	// the limit is on a body that stands still, not on the connection.
	keep, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	is.NoErr(err)
	defer keep.Close() //nolint:errcheck
	rd := bufio.NewReader(keep)
	for _, name := range []string{"one.bin", "two.bin"} {
		_, err = fmt.Fprintf(keep, "PUT /pub/releases/v1/%s HTTP/1.1\r\nHost: icy\r\nAuthorization: %s\r\nContent-Length: 3\r\n\r\nabc", name, writer)
		is.NoErr(err)
		is.NoErr(keep.SetReadDeadline(time.Now().Add(5 * time.Second)))
		resp, err := http.ReadResponse(rd, nil)
		is.NoErr(err)
		_, err = io.Copy(io.Discard, resp.Body)
		is.NoErr(err)
		resp.Body.Close() //nolint:errcheck
		is.Equal(resp.StatusCode, http.StatusCreated)
		time.Sleep(3 * releaseUploadIdle)
	}
	is.Equal(len(f.assets(t, "pub")), 3)
}

// TestReleaseLegacyNameGitClient runs git itself against the server, on a
// repository whose name has a "releases" segment: clone and push, with and
// without the .git suffix. Its URLs have the shape of release URLs.
func TestReleaseLegacyNameGitClient(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	is := is.New(t)
	f := newReleaseFixture(t)
	owner := f.token(t, f.owner)
	srv := httptest.NewServer(f.handler)
	t.Cleanup(srv.Close)

	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_TERMINAL_PROMPT=0",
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

	for _, name := range []string{"a/releases", "a/releases/b"} {
		f.addLegacyRepo(t, name, false)
		for i, suffix := range []string{"", ".git"} {
			url := srv.URL + "/" + name + suffix
			dst := filepath.Join(t.TempDir(), "clone")
			git("", "clone", "-q", url, dst)
			head := git(dst, "rev-parse", "HEAD")
			is.Equal(len(head), 40)

			// Push a new branch back with the owner's token.
			branch := fmt.Sprintf("topic-%d", i)
			is.NoErr(os.WriteFile(filepath.Join(dst, "pushed.txt"), []byte(branch), 0o644))
			git(dst, "add", "-A")
			git(dst, "commit", "-q", "-m", "pushed over http")
			git(dst, "-c", "http.extraHeader=Authorization: Token "+owner, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
			bare := filepath.Join(f.cfg.DataPath, "repos", name+".git")
			is.Equal(git(bare, "rev-parse", "refs/heads/"+branch), git(dst, "rev-parse", "HEAD"))
		}
	}
}
