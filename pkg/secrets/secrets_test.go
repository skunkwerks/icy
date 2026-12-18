package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"", "token", "bkua_0123456789abcdef", "ünïcødé\n"} {
		enc, err := Encrypt(key, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(enc, "v1:") {
			t.Errorf("Encrypt(%q) = %q, want a v1: prefix", plain, enc)
		}
		if plain != "" && strings.Contains(enc, plain) {
			t.Errorf("Encrypt(%q) = %q holds the plaintext", plain, enc)
		}
		got, err := Decrypt(key, enc)
		if err != nil {
			t.Fatalf("Decrypt(%q): %v", enc, err)
		}
		if string(got) != plain {
			t.Errorf("round trip = %q, want %q", got, plain)
		}
	}
}

func TestEncryptUsesFreshNonce(t *testing.T) {
	key, _ := NewKey()
	a, _ := Encrypt(key, []byte("same"))
	b, _ := Encrypt(key, []byte("same"))
	if a == b {
		t.Error("two encryptions of the same value are equal")
	}
}

func TestDecryptWrongKey(t *testing.T) {
	key, _ := NewKey()
	other, _ := NewKey()
	enc, err := Encrypt(key, []byte("token"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(other, enc); !errors.Is(err, ErrDecrypt) {
		t.Errorf("Decrypt with the wrong key = %v, want ErrDecrypt", err)
	}
}

func TestDecryptTampered(t *testing.T) {
	key, _ := NewKey()
	enc, err := Encrypt(key, []byte("token"))
	if err != nil {
		t.Fatal(err)
	}

	// Flip one bit in each byte of the nonce, ciphertext and tag in turn.
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		bad := bytes.Clone(raw)
		bad[i] ^= 0x01
		if _, err := Decrypt(key, "v1:"+base64.StdEncoding.EncodeToString(bad)); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("Decrypt of a value changed at byte %d = %v, want ErrDecrypt", i, err)
		}
	}

	for _, bad := range []string{"", "token", "v1:", "v1:!!!", "v1:AAAA", "v2:" + enc[3:]} {
		if _, err := Decrypt(key, bad); !errors.Is(err, ErrDecrypt) {
			t.Errorf("Decrypt(%q) = %v, want ErrDecrypt", bad, err)
		}
	}
}

// TestParseKey checks the text form of a key: 32 bytes in base64, with or
// without padding, and with the white space that a shell or a file adds.
func TestParseKey(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	text := EncodeKey(key)
	for _, in := range []string{text, text + "\n", "  " + text + " ", strings.TrimRight(text, "=")} {
		got, err := ParseKey(in)
		if err != nil || !bytes.Equal(got, key) {
			t.Errorf("ParseKey(%q) = %x, %v, want the key", in, got, err)
		}
	}

	short := base64.StdEncoding.EncodeToString([]byte("short"))
	long := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, KeySize+1))
	for _, in := range []string{"", " ", "not base64 !!", short, long} {
		if _, err := ParseKey(in); !errors.Is(err, ErrBadKey) {
			t.Errorf("ParseKey(%q) = %v, want ErrBadKey", in, err)
		}
	}
	// The error never repeats the value, which may be most of a real key.
	if _, err := ParseKey(text[:40]); err == nil || strings.Contains(err.Error(), text[:40]) {
		t.Errorf("ParseKey error repeats the key: %v", err)
	}
}

// TestKeys checks the pair of keys a server has: the current one seals and
// opens, and the old one only opens.
func TestKeys(t *testing.T) {
	current, _ := NewKey()
	old, _ := NewKey()
	other, _ := NewKey()

	// No keys at all.
	none, err := ParseKeys("", "")
	if err != nil {
		t.Fatal(err)
	}
	if none.HasCurrent() {
		t.Error("empty keys report a current key")
	}
	if _, err := none.Seal([]byte("tok")); !errors.Is(err, ErrNoKey) {
		t.Errorf("Seal with no key = %v, want ErrNoKey", err)
	}
	if _, err := none.Open("v1:AAAA"); !errors.Is(err, ErrNoKey) {
		t.Errorf("Open with no key = %v, want ErrNoKey", err)
	}

	keys, err := ParseKeys(EncodeKey(current), EncodeKey(old))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := keys.Seal([]byte("tok"))
	if err != nil {
		t.Fatal(err)
	}
	// It is sealed with the current key, not the old one.
	if plain, err := Decrypt(current, sealed); err != nil || string(plain) != "tok" {
		t.Errorf("sealed value does not open with the current key: %v", err)
	}
	if _, err := Decrypt(old, sealed); !errors.Is(err, ErrDecrypt) {
		t.Errorf("sealed value opens with the old key: %v", err)
	}

	// A value sealed with the old key still opens, and is known as old.
	fromOld, err := Encrypt(old, []byte("older"))
	if err != nil {
		t.Fatal(err)
	}
	plain, usedOld, err := keys.OpenWith(fromOld)
	if err != nil || string(plain) != "older" || !usedOld {
		t.Errorf("OpenWith(old value) = %q, %v, %v", plain, usedOld, err)
	}
	plain, usedOld, err = keys.OpenWith(sealed)
	if err != nil || string(plain) != "tok" || usedOld {
		t.Errorf("OpenWith(current value) = %q, %v, %v", plain, usedOld, err)
	}

	// A value sealed with a third key opens with neither.
	foreign, err := Encrypt(other, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Open(foreign); !errors.Is(err, ErrDecrypt) {
		t.Errorf("Open(foreign value) = %v, want ErrDecrypt", err)
	}

	// An old key alone opens but does not seal.
	onlyOld, err := ParseKeys("", EncodeKey(old))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := onlyOld.Seal([]byte("tok")); !errors.Is(err, ErrNoKey) {
		t.Errorf("Seal with only an old key = %v, want ErrNoKey", err)
	}
	if plain, err := onlyOld.Open(fromOld); err != nil || string(plain) != "older" {
		t.Errorf("Open with only an old key = %q, %v", plain, err)
	}

	// A bad key in either place is an error that says which.
	if _, err := ParseKeys("nope", ""); !errors.Is(err, ErrBadKey) || !strings.Contains(err.Error(), EnvKey) {
		t.Errorf("ParseKeys(bad current) = %v", err)
	}
	if _, err := ParseKeys("", "nope"); !errors.Is(err, ErrBadKey) || !strings.Contains(err.Error(), EnvOldKey) {
		t.Errorf("ParseKeys(bad old) = %v", err)
	}
}
