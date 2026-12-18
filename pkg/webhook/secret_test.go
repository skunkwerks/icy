package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/secrets"
)

// setSecret seals a signing secret with the secrets key of the test config,
// making a key if there is none, and stores it on the webhook.
func (e *queueEnv) setSecret(hook int64, secret string) {
	e.t.Helper()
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
	sealed, err := keys.Seal([]byte(secret))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.UpdateWebhookSecret(e.ctx, e.db, e.repoID, hook, sealed); err != nil {
		e.t.Fatal(err)
	}
}

func signatureOf(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body)) //nolint:errcheck
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// TestSealedSecretSignsDelivery checks that a signing secret that is stored
// encrypted signs the body as the secret itself would.
func TestSealedSecretSignsDelivery(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	hook := e.addWebhook(rcv.URL, "", EventPush)
	e.setSecret(hook, "s3cret")

	e.push()
	if n := e.worker().ProcessDue(e.ctx); n != 1 {
		t.Fatalf("ProcessDue sent %d, want 1", n)
	}
	got := rcv.requests[0].Header.Get("X-Icy-Signature")
	if want := signatureOf("s3cret", rcv.bodies[0]); got != want {
		t.Errorf("X-Icy-Signature = %q, want %q", got, want)
	}
}

// TestSecretStoredInClearStillSigns checks that a secret from before they
// were encrypted keeps working until the server seals it.
func TestSecretStoredInClearStillSigns(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	e.addWebhook(rcv.URL, "old secret", EventPush)

	e.push()
	e.worker().ProcessDue(e.ctx)
	if rcv.count() != 1 {
		t.Fatalf("receiver got %d requests, want 1", rcv.count())
	}
	got := rcv.requests[0].Header.Get("X-Icy-Signature")
	if want := signatureOf("old secret", rcv.bodies[0]); got != want {
		t.Errorf("X-Icy-Signature = %q, want %q", got, want)
	}
}

// TestNeverSentUnsignedWithoutKey checks that a delivery whose signing
// secret cannot be opened is not sent at all. A receiver that checks the
// signature would refuse it, and one that does not would accept a body
// that nothing vouches for.
func TestNeverSentUnsignedWithoutKey(t *testing.T) {
	for name, breakKey := range map[string]func(cfg *config.Config){
		"missing": func(cfg *config.Config) { cfg.SecretsKey = "" },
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
			e.setSecret(hook, "s3cret")
			breakKey(e.cfg)

			e.push()
			e.worker().ProcessDue(e.ctx)
			if rcv.count() != 0 {
				t.Fatal("delivery sent without its signature")
			}
			ds := e.delivered(hook)
			if len(ds) != 1 || ds[0].RequestError.String != errSecretUnavailable.Error() {
				t.Fatalf("recorded %+v, want the signing secret error", ds)
			}
			if len(e.queued(hook)) != 1 {
				t.Error("delivery not kept for a retry once the key is back")
			}
		})
	}
}

// sealURL stores the URL of a webhook encrypted, as the backend does.
func (e *queueEnv) sealURL(hook int64, url string) {
	e.t.Helper()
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
	sealed, err := keys.Seal([]byte(url))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.UpdateWebhookURL(e.ctx, e.db, e.repoID, hook, sealed); err != nil {
		e.t.Fatal(err)
	}
}

// TestSealedURLIsDelivered checks that a webhook whose URL is stored
// encrypted is sent to that URL, and that the delivery log keeps the URL
// encrypted too.
func TestSealedURLIsDelivered(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	url := rcv.URL + "/hook?token=abc"
	hook := e.addWebhook(url, "", EventPush)
	e.sealURL(hook, url)

	e.push()
	if n := e.worker().ProcessDue(e.ctx); n != 1 {
		t.Fatalf("ProcessDue sent %d, want 1", n)
	}
	if rcv.count() != 1 || rcv.requests[0].URL.RequestURI() != "/hook?token=abc" {
		t.Fatalf("receiver got %d requests, want 1 to /hook?token=abc", rcv.count())
	}

	ds := e.delivered(hook)
	if len(ds) != 1 {
		t.Fatalf("recorded %d deliveries, want 1", len(ds))
	}
	logged, err := e.store.GetWebhookDeliveryByID(e.ctx, e.db, hook, ds[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !secrets.IsSealed(logged.RequestURL) {
		t.Errorf("the delivery log has the URL in clear: %q", logged.RequestURL)
	}
	keys, _ := e.cfg.Secrets()
	if plain, err := keys.Open(logged.RequestURL); err != nil || string(plain) != url {
		t.Errorf("logged URL opens to %q, %v, want %q", plain, err, url)
	}
}

// TestNotSentWhenURLCannotBeOpened checks a delivery whose URL the server
// cannot decrypt: nothing is sent, and it is kept for a retry.
func TestNotSentWhenURLCannotBeOpened(t *testing.T) {
	e := newQueueEnv(t)
	rcv := newReceiver(t)
	hook := e.addWebhook(rcv.URL, "", EventPush)
	e.sealURL(hook, rcv.URL)
	other, err := secrets.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.SecretsKey = secrets.EncodeKey(other)

	e.push()
	e.worker().ProcessDue(e.ctx)
	if rcv.count() != 0 {
		t.Fatal("delivery sent to a URL that could not be decrypted")
	}
	ds := e.delivered(hook)
	if len(ds) != 1 || ds[0].RequestError.String != errURLUnavailable.Error() {
		t.Fatalf("recorded %+v, want the URL error", ds)
	}
	if len(e.queued(hook)) != 1 {
		t.Error("delivery not kept for a retry once the key is back")
	}
}
