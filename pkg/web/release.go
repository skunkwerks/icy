package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/gorilla/mux"
	"github.com/skunkwerks/icy/pkg/access"
	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/proto"
)

// Release files are served at /{repo}/releases/{tag}/{file}:
//
//	GET, HEAD  the file, for anyone who can read the repository
//	PUT        upload, header credentials only, read-write or better
//	DELETE     remove, header credentials only, read-write or better
//
// The HTML list at /{repo}/releases belongs to the web UI.

// releaseHandler serves release file URLs.
type releaseHandler struct {
	// sessionUser returns the web UI session user of a request, or nil.
	// It is nil itself when the web UI is off.
	sessionUser func(*http.Request) proto.User
}

// ReleaseController registers the release file routes. It must come before
// GitController so the greedy git routes do not take a file named HEAD or
// a tag ending in "info". sessionUser may be nil.
func ReleaseController(_ context.Context, r *mux.Router, sessionUser func(*http.Request) proto.User) {
	h := &releaseHandler{sessionUser: sessionUser}
	r.MatcherFunc(func(req *http.Request, _ *mux.RouteMatch) bool {
		return isReleaseFileRequest(req)
	}).Handler(h)
}

// isReleaseFileRequest picks the requests the release handler answers: the
// first reserved segment is "releases", in any case, with a repository
// name before it and something after it. The handler parses the path
// properly and answers 404 for anything else.
//
// Two kinds of request are left for the routes that follow. With releases
// turned off there are no release URLs at all. And a git request is never a
// release request, see isGitRequest.
func isReleaseFileRequest(r *http.Request) bool {
	if cfg := config.FromContext(r.Context()); cfg == nil || !cfg.Releases.Enabled {
		return false
	}
	repo, page, rest, ok := splitUIPath(r.URL.Path)
	if !ok || repo == "" || page != "releases" || rest == "" {
		return false
	}
	return !isGitRequest(r, strings.Split(rest, "/"))
}

// isGitRequest reports whether a request below /{repo}/releases/ is for
// git and not for a release file. A repository made before "releases" was
// reserved can have that segment in its name, and its git URLs then look
// like release URLs. after is the path after the "releases" segment.
//
// Only the request is looked at, never a repository, so the choice tells a
// caller nothing about which names exist. These are git requests:
//
//	any path with a part ending in .git before the last one
//	GET  .../info/refs?service=git-...
//	POST .../git-upload-pack, git-receive-pack or git-upload-archive
//	any path with ?go-get=1
//
// git-lfs always adds .git to the remote URL, so the first line covers it.
func isGitRequest(r *http.Request, after []string) bool {
	if isGoGet(r) {
		return true
	}
	last := after[len(after)-1]
	for _, seg := range after[:len(after)-1] {
		if strings.HasSuffix(strings.ToLower(seg), ".git") {
			return true
		}
	}
	switch r.Method {
	case http.MethodGet:
		return len(after) >= 2 && after[len(after)-2] == "info" && last == "refs" &&
			strings.HasPrefix(r.URL.Query().Get("service"), "git-")
	case http.MethodPost:
		return last == "git-upload-pack" || last == "git-receive-pack" || last == "git-upload-archive"
	}
	return false
}

// releaseWrite reports whether a method changes a release.
func releaseWrite(method string) bool {
	return method == http.MethodPut || method == http.MethodDelete
}

// authorizeRelease decides what to do with a release file request without
// touching the response, so the order of the checks can be tested as a
// table. readable is false for a missing repository and for one the caller
// may not read alike, so both get the same verdict.
func authorizeRelease(write, readable bool, level access.AccessLevel, anonymous, badCreds, keyless bool) verdict {
	switch {
	case anonymous && !keyless:
		return unauthorized
	case badCreds:
		return forbid
	case !readable:
		return denyUnreadable
	case write && anonymous:
		return unauthorized
	case write && level < access.ReadWriteAccess:
		return forbid
	}
	return serve
}

// releaseCaller returns the request with its caller in the context. An
// Authorization header is the only way to authenticate a write, and when
// it is present the session cookie is ignored. Reads without one fall back
// to the web UI session.
func (h *releaseHandler) releaseCaller(r *http.Request, repo string) (*http.Request, error) {
	ctx := r.Context()
	var user proto.User
	var err error
	switch {
	case r.Header.Get("Authorization") != "":
		user, err = authenticate(r, repo)
		if err != nil && !errors.Is(err, ErrInvalidToken) && !errors.Is(err, proto.ErrUserNotFound) {
			log.FromContext(ctx).Error("failed to authenticate", "err", err)
		}
	case isRead(r) && h.sessionUser != nil:
		user = h.sessionUser(r)
	}
	return r.WithContext(proto.WithUserContext(ctx, user)), err
}

// ServeHTTP implements http.Handler.
func (h *releaseHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := config.FromContext(ctx)

	// Nothing is looked up for a path the parser refuses, so this answer
	// cannot tell repositories apart. The router sends nothing here when
	// the feature is off. The check stays for a caller that skips it.
	repoName, tag, file, ok := parseReleasePath(r.URL)
	if !ok || !cfg.Releases.Enabled {
		renderNotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete:
	default:
		w.Header().Set("Allow", "GET, HEAD, PUT, DELETE")
		renderMethodNotAllowed(w, r)
		return
	}

	r, err := h.releaseCaller(r, repoName)
	ctx = r.Context()
	be := backend.FromContext(ctx)
	user := proto.UserFromContext(ctx)

	// repo is nil unless the caller may read it.
	repo, level := be.Readable(ctx, repoName, user)
	switch authorizeRelease(releaseWrite(r.Method), repo != nil, level, user == nil, badCredentials(err), be.AllowKeyless(ctx)) {
	case unauthorized:
		askCredentials(w, r)
		renderUnauthorized(w, r)
		return
	case forbid:
		renderForbidden(w, r)
		return
	case denyUnreadable:
		denyRead(w, r, err, false)
		return
	}

	switch r.Method {
	case http.MethodPut:
		h.upload(w, r, repo, user, tag, file)
	case http.MethodDelete:
		h.remove(w, r, repo, tag, file)
	default:
		h.download(w, r, repo, tag, file)
	}
}

// renderReleaseError answers with a short plain text message.
func renderReleaseError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	io.WriteString(w, msg+"\n") //nolint:errcheck
}

// releaseErrorStatus maps a backend error to the status it is answered
// with. Every error here is only reachable by a caller who passed the
// read check, and the write check for writes.
func releaseErrorStatus(err error) int {
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig), errors.Is(err, proto.ErrReleaseAssetTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, proto.ErrReleaseTagNotFound),
		errors.Is(err, proto.ErrReleaseAssetNotFound),
		errors.Is(err, proto.ErrInvalidReleaseTag),
		errors.Is(err, proto.ErrReleasesDisabled):
		return http.StatusNotFound
	case errors.Is(err, proto.ErrReleaseAssetExists):
		return http.StatusConflict
	case errors.Is(err, proto.ErrReleaseChecksumMismatch):
		return http.StatusUnprocessableEntity
	case errors.Is(err, proto.ErrInvalidReleaseAssetName),
		errors.Is(err, proto.ErrInvalidReleaseChecksum),
		errors.Is(err, proto.ErrReleaseAssetEmpty),
		errors.Is(err, io.ErrUnexpectedEOF):
		return http.StatusBadRequest
	case errors.Is(err, os.ErrDeadlineExceeded):
		return http.StatusRequestTimeout
	}
	return http.StatusInternalServerError
}

func renderReleaseFailure(w http.ResponseWriter, r *http.Request, err error) {
	code := releaseErrorStatus(err)
	switch {
	case code == http.StatusInternalServerError:
		log.FromContext(r.Context()).Error("release request failed", "err", err)
		renderInternalServerError(w, r)
	case errors.Is(err, proto.ErrReleasesDisabled), errors.Is(err, proto.ErrInvalidReleaseTag):
		renderNotFound(w, r)
	case code == http.StatusRequestEntityTooLarge:
		renderReleaseError(w, code, proto.ErrReleaseAssetTooLarge.Error())
	case errors.Is(err, io.ErrUnexpectedEOF):
		renderReleaseError(w, code, "upload ended early")
	case code == http.StatusRequestTimeout:
		renderReleaseError(w, code, "upload stopped sending")
	default:
		renderReleaseError(w, code, err.Error())
	}
}

// releaseUploadIdle is how long an upload may send nothing before the
// server ends it. Without it a caller with write access could hold a
// connection open for good.
var releaseUploadIdle = 2 * time.Minute

// idleReader reads a request body, and gives each read its own deadline on
// the connection. A writer that cannot set deadlines is left alone.
type idleReader struct {
	r    io.Reader
	rc   *http.ResponseController
	idle time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	i.rc.SetReadDeadline(time.Now().Add(i.idle)) //nolint:errcheck
	return i.r.Read(p)
}

// releaseAssetJSON is the answer to a successful upload.
type releaseAssetJSON struct {
	Tag       string    `json:"tag"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	// Commit is the commit the tag pointed at when the file was uploaded.
	Commit string `json:"commit"`
}

func (h *releaseHandler) upload(w http.ResponseWriter, r *http.Request, repo proto.Repository, user proto.User, tag, file string) {
	ctx := r.Context()
	cfg := config.FromContext(ctx)
	be := backend.FromContext(ctx)

	// The backend checks the form of the checksum before it reads the body.
	sum := r.Header.Get("X-Checksum-Sha256")

	// An upload may take as long as it needs, but not stand still. The
	// read deadline moves forward with each read. It is left in place at
	// the end on purpose: the server reads what is left of a body before
	// it answers, and that read must not wait for a caller who has
	// stopped sending. The server sets its own deadline for the next
	// request on the connection.
	rc := http.NewResponseController(w)

	// Content-Length is only used to refuse early. The cap that counts is
	// on the bytes read.
	body := io.Reader(&idleReader{r: r.Body, rc: rc, idle: releaseUploadIdle})
	if limit := cfg.Releases.MaxFileSize; limit > 0 {
		if r.ContentLength > limit {
			renderReleaseError(w, http.StatusRequestEntityTooLarge, proto.ErrReleaseAssetTooLarge.Error())
			return
		}
		body = http.MaxBytesReader(w, io.NopCloser(body), limit)
	}

	a, err := be.CreateReleaseAsset(ctx, repo, user, tag, file, body, sum)
	if err != nil {
		renderReleaseFailure(w, r, err)
		return
	}

	w.Header().Set("Location", releaseFileURL(repo.Name(), a.Tag, a.Name))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(releaseAssetJSON{
		Tag:       a.Tag,
		Name:      a.Name,
		Size:      a.Size,
		SHA256:    a.SHA256,
		CreatedAt: a.CreatedAt.UTC(),
		Commit:    a.Commit,
	}); err != nil {
		log.FromContext(ctx).Error("failed to write upload answer", "err", err)
	}
}

func (h *releaseHandler) remove(w http.ResponseWriter, r *http.Request, repo proto.Repository, tag, file string) {
	ctx := r.Context()
	if err := backend.FromContext(ctx).DeleteReleaseAsset(ctx, repo, tag, file); err != nil {
		renderReleaseFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *releaseHandler) download(w http.ResponseWriter, r *http.Request, repo proto.Repository, tag, file string) {
	ctx := r.Context()
	a, rc, err := backend.FromContext(ctx).OpenReleaseAsset(ctx, repo, tag, file)
	if err != nil {
		renderReleaseFailure(w, r, err)
		return
	}
	defer rc.Close() //nolint:errcheck

	// The file is whatever the uploader sent and is served from the icy
	// origin. These headers stop a browser from showing or running it.
	hdr := w.Header()
	hdr.Set("Content-Type", "application/octet-stream")
	hdr.Set("Content-Disposition", `attachment; filename="`+a.Name+`"`)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	hdr.Set("ETag", strconv.Quote(a.SHA256))
	hdr.Set("X-Checksum-Sha256", a.SHA256)
	hdr.Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, a.Name, a.CreatedAt, rc)
}
