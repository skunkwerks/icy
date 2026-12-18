package webhook

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/skunkwerks/icy/pkg/ssrf"
)

// setBearer seals token with the secrets key of the test config, making a
// key if there is none, and stores it on the webhook. An empty token clears
// it. A worker made afterwards has the key.
func (e *queueEnv) setBearer(hook int64, token string) {
	e.t.Helper()
	sealed := ""
	if token != "" {
		if e.cfg.SecretsKey == "" {
			key, err := secrets.NewKey()
			if err != nil {
				e.t.Fatal(err)
			}
			e.cfg.SecretsKey = secrets.EncodeKey(key)
		}
		keys, err := e.cfg.Secrets()
		if err != nil {
			e.t.Fatal(err)
		}
		if sealed, err = keys.Seal([]byte(token)); err != nil {
			e.t.Fatal(err)
		}
	}
	if err := e.store.UpdateWebhookBearerToken(e.ctx, e.db, e.repoID, hook, sealed); err != nil {
		e.t.Fatal(err)
	}
}

func TestBearerTokenSentAndRedacted(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	hook := e.addWebhook(rcv.URL, "s3cret", EventPush)
	e.setBearer(hook, "tok-123")

	e.push()
	w := e.worker()
	if n := w.ProcessDue(e.ctx); n != 1 {
		t.Fatalf("ProcessDue sent %d, want 1", n)
	}
	req := rcv.requests[0]
	if got := req.Header.Get("Authorization"); got != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want Bearer tok-123", got)
	}
	if req.Header.Get("X-Icy-Signature") == "" {
		t.Error("X-Icy-Signature dropped when a bearer token is set")
	}

	ds := e.delivered(hook)
	if len(ds) != 1 {
		t.Fatalf("recorded %d deliveries, want 1", len(ds))
	}
	if !strings.Contains(ds[0].RequestHeaders, "Authorization: Bearer [REDACTED]\n") {
		t.Errorf("delivery log headers = %q, want the token redacted", ds[0].RequestHeaders)
	}
	if strings.Contains(ds[0].RequestHeaders, "tok-123") {
		t.Errorf("delivery log holds the token: %q", ds[0].RequestHeaders)
	}

	// A redelivery still sends the right content type and the token.
	wh, err := e.store.GetWebhookByID(e.ctx, e.db, e.repoID, hook)
	if err != nil {
		t.Fatal(err)
	}
	if err := Redeliver(e.ctx, wh, ds[0]); err != nil {
		t.Fatal(err)
	}
	w.ProcessDue(e.ctx)
	if rcv.count() != 2 {
		t.Fatalf("receiver got %d requests, want 2", rcv.count())
	}
	if got := rcv.requests[1].Header.Get("Authorization"); got != "Bearer tok-123" {
		t.Errorf("redelivery Authorization = %q", got)
	}
	if got := rcv.requests[1].Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("redelivery Content-Type = %q", got)
	}
}

func TestNoRetryOnRefusedCredentials(t *testing.T) {
	for _, tc := range []struct {
		status int
		retry  bool
	}{
		{http.StatusUnauthorized, false},
		{http.StatusForbidden, false},
		{http.StatusInternalServerError, true},
		{http.StatusNotFound, true},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			e := newQueueEnv(t)
			rcv := newReceiver(t, tc.status, tc.status, tc.status)
			hook := e.addWebhook(rcv.URL, "", EventPush)
			e.setBearer(hook, "tok")
			w := e.worker()

			e.push()
			w.ProcessDue(e.ctx)
			ds := e.delivered(hook)
			if len(ds) != 1 || ds[0].ResponseStatus != tc.status {
				t.Fatalf("recorded %+v, want one attempt with status %d", ds, tc.status)
			}
			if got := len(e.queued(hook)) == 1; got != tc.retry {
				t.Errorf("queued for retry = %v, want %v", got, tc.retry)
			}

			e.advance(time.Hour)
			w.ProcessDue(e.ctx)
			want := 1
			if tc.retry {
				want = 2
			}
			if rcv.count() != want {
				t.Errorf("receiver got %d requests, want %d", rcv.count(), want)
			}
		})
	}
}

// TestRefusalRetriedWithoutBearerToken checks that a 401 or 403 only ends a
// delivery when a bearer token was sent. Without one the answer says
// nothing about a token, and it is retried like any other failure.
func TestRefusalRetriedWithoutBearerToken(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e := newQueueEnv(t)
			rcv := newReceiver(t, status)
			hook := e.addWebhook(rcv.URL, "s3cret", EventPush)
			w := e.worker()

			e.push()
			w.ProcessDue(e.ctx)
			if got := len(e.queued(hook)); got != 1 {
				t.Fatalf("%d deliveries queued after a %d, want 1 waiting for a retry", got, status)
			}

			e.advance(time.Hour)
			w.ProcessDue(e.ctx)
			if rcv.count() != 2 {
				t.Errorf("receiver got %d requests, want 2", rcv.count())
			}
			if got := len(e.queued(hook)); got != 0 {
				t.Errorf("%d deliveries still queued after the retry was accepted", got)
			}
		})
	}
}

// TestBearerPlainHTTPCheckedWhenSent checks that a token is not sent in
// clear text to an address outside webhook.allowed_networks, even when the
// ordinary client would reach it. That is the case of a host name that
// resolved to an allowed address when the token was set, and resolves to a
// public one now.
func TestBearerPlainHTTPCheckedWhenSent(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	hook := e.addWebhook(rcv.URL, "", EventPush)
	e.setBearer(hook, "tok")

	// The receiver's address is no longer in the allowlist. The plain
	// client stands in for one that reaches a public address.
	e.cfg.Webhook.AllowedNetworks = []string{"10.0.0.0/8"}
	if err := e.cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	w := e.worker()
	w.client = &http.Client{}

	e.push()
	w.ProcessDue(e.ctx)
	if rcv.count() != 0 {
		t.Fatalf("the token was sent in clear text: Authorization %q", rcv.requests[0].Header.Get("Authorization"))
	}
	ds := e.delivered(hook)
	if len(ds) != 1 || ds[0].RequestError.String != ErrBearerNeedsHTTPS.Error() {
		t.Fatalf("recorded %+v, want one attempt refused with %q", ds, ErrBearerNeedsHTTPS)
	}

	// Without a token the same URL is an ordinary delivery.
	e.setBearer(hook, "")
	e.advance(time.Hour)
	w.ProcessDue(e.ctx)
	if rcv.count() != 1 || rcv.requests[0].Header.Get("Authorization") != "" {
		t.Errorf("receiver got %d requests, want 1 with no Authorization header", rcv.count())
	}
}

func TestBearerNotForwardedOnRedirect(t *testing.T) {
	e := newQueueEnv(t)
	target := newReceiver(t)
	var gotAuth []string
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)

	hook := e.addWebhook(redirector.URL, "", EventPush)
	e.setBearer(hook, "tok")
	e.push()
	e.worker().ProcessDue(e.ctx)

	if len(gotAuth) != 1 || gotAuth[0] != "Bearer tok" {
		t.Errorf("redirector got Authorization %q", gotAuth)
	}
	if target.count() != 0 {
		t.Errorf("redirect was followed, target got %d requests", target.count())
	}
	ds := e.delivered(hook)
	if len(ds) != 1 || ds[0].ResponseStatus != http.StatusTemporaryRedirect {
		t.Errorf("recorded %+v, want one 307 attempt", ds)
	}
}

func TestBearerChangeTakesEffectOnNextAttempt(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t, 500, 500)
	hook := e.addWebhook(rcv.URL, "", EventPush)
	e.setBearer(hook, "first")
	w := e.worker()

	e.push()
	w.ProcessDue(e.ctx)

	e.setBearer(hook, "second")
	e.advance(time.Hour)
	w.ProcessDue(e.ctx)

	e.setBearer(hook, "")
	e.advance(time.Hour)
	w.ProcessDue(e.ctx)

	if rcv.count() != 3 {
		t.Fatalf("receiver got %d requests, want 3", rcv.count())
	}
	for i, want := range []string{"Bearer first", "Bearer second", ""} {
		if got := rcv.requests[i].Header.Get("Authorization"); got != want {
			t.Errorf("attempt %d Authorization = %q, want %q", i+1, got, want)
		}
	}
	ds := e.delivered(hook)
	if len(ds) != 3 || strings.Contains(ds[2].RequestHeaders, "Authorization") {
		t.Errorf("attempt after clearing logged an Authorization header: %+v", ds)
	}
}

func TestBearerNeverSentWithoutKey(t *testing.T) {
	for name, breakKey := range map[string]func(cfg *config.Config){
		// The server was started without the key.
		"missing": func(cfg *config.Config) { cfg.SecretsKey = "" },
		// The server was started with another key.
		"wrong": func(cfg *config.Config) {
			key, err := secrets.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			cfg.SecretsKey = secrets.EncodeKey(key)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t)
			rcv := newReceiver(t)
			hook := e.addWebhook(rcv.URL, "", EventPush)
			e.setBearer(hook, "tok")
			breakKey(e.cfg)

			e.push()
			e.worker().ProcessDue(e.ctx)
			if rcv.count() != 0 {
				t.Fatal("delivery sent without its bearer token")
			}
			ds := e.delivered(hook)
			if len(ds) != 1 || ds[0].RequestError.String != errBearerUnavailable.Error() {
				t.Fatalf("recorded %+v, want the bearer error", ds)
			}
			if len(e.queued(hook)) != 1 {
				t.Error("delivery not kept for a retry once the key is back")
			}
		})
	}
}

// TestBearerOpensWithOldKey checks that a token sealed with the key that
// was current before is still sent, while the key is being changed.
func TestBearerOpensWithOldKey(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	hook := e.addWebhook(rcv.URL, "", EventPush)
	e.setBearer(hook, "tok")

	// The server is restarted with a new key, and the old one beside it.
	next, err := secrets.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.SecretsKeyOld, e.cfg.SecretsKey = e.cfg.SecretsKey, secrets.EncodeKey(next)

	e.push()
	e.worker().ProcessDue(e.ctx)
	if rcv.count() != 1 || rcv.requests[0].Header.Get("Authorization") != "Bearer tok" {
		t.Fatalf("receiver got %d requests, want 1 with the token", rcv.count())
	}
}

func TestValidateBearerURL(t *testing.T) {
	loopback, err := ssrf.ParseAllowedNetworks([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url   string
		allow ssrf.AllowedNetworks
		ok    bool
	}{
		{"https://1.1.1.1/hook", nil, true},
		{"https://api.buildkite.com/v2/organizations/o/pipelines/p/builds", nil, true},
		{"http://1.1.1.1/hook", nil, false},
		{"http://1.1.1.1/hook", loopback, false},
		{"http://127.0.0.1:8080/hook", nil, false},
		{"http://127.0.0.1:8080/hook", loopback, true},
		{"http://127.0.0.2:8080/hook", loopback, false},
	} {
		err := ValidateBearerURL(tc.url, tc.allow)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateBearerURL(%q, %v) = %v, want ok %v", tc.url, tc.allow, err, tc.ok)
		}
	}
}

// TestValidateBearerURLHostName checks a plain http URL with a host name:
// every address that the name resolves to must be in the allowlist. The
// name localhost resolves on any host, to loopback.
func TestValidateBearerURLHostName(t *testing.T) {
	loopback, err := ssrf.ParseAllowedNetworks([]string{"127.0.0.0/8", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateBearerURL("http://localhost:8080/hook", loopback); err != nil {
		t.Errorf("name that resolves to allowed addresses = %v, want nil", err)
	}

	elsewhere, err := ssrf.ParseAllowedNetworks([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	onlyV6, err := ssrf.ParseAllowedNetworks([]string{"::2"})
	if err != nil {
		t.Fatal(err)
	}
	for name, allow := range map[string]ssrf.AllowedNetworks{
		"no allowlist":    nil,
		"another network": elsewhere,
		"another address": onlyV6,
	} {
		if err := ValidateBearerURL("http://localhost:8080/hook", allow); !errors.Is(err, ErrBearerNeedsHTTPS) {
			t.Errorf("%s: ValidateBearerURL = %v, want ErrBearerNeedsHTTPS", name, err)
		}
	}

	// With https the name is not looked up at all.
	if err := ValidateBearerURL("https://localhost:8080/hook", nil); err != nil {
		t.Errorf("https = %v, want nil", err)
	}
	// A URL with no host cannot have a token.
	if err := ValidateBearerURL("http:///hook", loopback); !errors.Is(err, ErrBearerNeedsHTTPS) {
		t.Errorf("no host = %v, want ErrBearerNeedsHTTPS", err)
	}
}

func TestValidateBearerToken(t *testing.T) {
	for _, tc := range []struct {
		token string
		ok    bool
	}{
		{"bkua_0123456789abcdef", true},
		{"a.b-c_d~e+f/g=", true},
		{"", false},
		{"two words", false},
		{"line\nbreak", false},
		{"tab\t", false},
		{"ünï", false},
		{strings.Repeat("a", 4096), true},
		{strings.Repeat("a", 4097), false},
	} {
		if err := ValidateBearerToken(tc.token); (err == nil) != tc.ok {
			t.Errorf("ValidateBearerToken(%.20q) = %v, want ok %v", tc.token, err, tc.ok)
		}
	}
}
