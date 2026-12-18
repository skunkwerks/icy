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
