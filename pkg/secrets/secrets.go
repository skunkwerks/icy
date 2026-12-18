// Package secrets encrypts small values, such as webhook URLs, bearer
// tokens and signing secrets, before they go into the database.
//
// The key comes from the environment of the server, as ICY_SECRETS_KEY. It
// is never written to disk by Icy and never stored in the database, so a
// copy of the data directory alone does not reveal the values. Values are
// sealed with AES-256-GCM and a random nonce, and have a version prefix so
// that the scheme can change later.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const (
	// EnvKey is the environment variable with the current key. It seals
	// new values and opens stored ones.
	EnvKey = "ICY_SECRETS_KEY"
	// EnvOldKey is the environment variable with the key that was current
	// before. It only opens stored values, while a key is being changed.
	EnvOldKey = "ICY_SECRETS_KEY_OLD"
	// KeySize is the length of the key in bytes. It selects AES-256.
	KeySize = 32

	// prefixV1 marks a value sealed with AES-256-GCM. The rest of the value
	// is the base64 of the nonce followed by the ciphertext and tag.
	prefixV1 = "v1:"
)

var (
	// ErrNoKey is returned when a value has to be sealed or opened and the
	// server was given no key.
	ErrNoKey = errors.New("no secrets key, set " + EnvKey)
	// ErrBadKey is returned for a key that is not KeySize bytes in base64.
	ErrBadKey = errors.New("a secrets key is 32 bytes in base64")
	// ErrDecrypt is returned when a value cannot be opened: it is
	// malformed, was changed, or was sealed with another key.
	ErrDecrypt = errors.New("cannot decrypt value: wrong key or damaged data")
)

// NewKey returns a new random key.
func NewKey() ([]byte, error) {
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate secrets key: %w", err)
	}
	return key, nil
}

// EncodeKey returns the text form of a key, as it goes in the environment.
func EncodeKey(key []byte) string {
	return base64.StdEncoding.EncodeToString(key)
}

// ParseKey reads the text form of a key: KeySize bytes in base64, with or
// without padding. White space around it is ignored. The error never
// repeats the text, which may be most of a real key.
func ParseKey(text string) ([]byte, error) {
	text = strings.TrimSpace(text)
	key, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		key, err = base64.RawStdEncoding.DecodeString(text)
	}
	if err != nil || len(key) != KeySize {
		return nil, ErrBadKey
	}
	return key, nil
}

// Keys are the keys a server was given. Current seals new values. Old, if
// there is one, is also tried when a value is opened, so that a key can be
// changed without stopping the server. Either may be nil.
type Keys struct {
	Current []byte
	Old     []byte
}

// ParseKeys reads the text of the current and the old key. An empty text
// means that the key was not given, which is not an error.
func ParseKeys(current, old string) (Keys, error) {
	var keys Keys
	var err error
	if strings.TrimSpace(current) != "" {
		if keys.Current, err = ParseKey(current); err != nil {
			return Keys{}, fmt.Errorf("%s: %w", EnvKey, err)
		}
	}
	if strings.TrimSpace(old) != "" {
		if keys.Old, err = ParseKey(old); err != nil {
			return Keys{}, fmt.Errorf("%s: %w", EnvOldKey, err)
		}
	}
	return keys, nil
}

// IsSealed reports whether value has the form that Seal and Encrypt give.
// It does not say that any key opens it. It tells a sealed value from one
// that was stored in clear before values were encrypted.
func IsSealed(value string) bool {
	return strings.HasPrefix(value, prefixV1)
}

// HasCurrent reports whether there is a key to seal new values with.
func (k Keys) HasCurrent() bool {
	return len(k.Current) > 0
}

// Seal encrypts plaintext with the current key. It returns ErrNoKey when
// there is none.
func (k Keys) Seal(plaintext []byte) (string, error) {
	if !k.HasCurrent() {
		return "", ErrNoKey
	}
	return Encrypt(k.Current, plaintext)
}

// Open decrypts a value with the current key, or with the old one.
func (k Keys) Open(value string) ([]byte, error) {
	plaintext, _, err := k.OpenWith(value)
	return plaintext, err
}

// OpenWith is Open, and also reports whether only the old key opened the
// value. Such a value should be sealed again with the current key.
func (k Keys) OpenWith(value string) (plaintext []byte, usedOld bool, err error) {
	if len(k.Current) == 0 && len(k.Old) == 0 {
		return nil, false, ErrNoKey
	}
	if len(k.Current) > 0 {
		if plaintext, err = Decrypt(k.Current, value); err == nil {
			return plaintext, false, nil
		}
	}
	if len(k.Old) > 0 {
		if plaintext, err = Decrypt(k.Old, value); err == nil {
			return plaintext, true, nil
		}
	}
	return nil, false, err
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, ErrBadKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secrets cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secrets cipher: %w", err)
	}
	return gcm, nil
}

// Encrypt seals plaintext with key and a random nonce. The result is text,
// safe to store in a database column.
func Encrypt(key, plaintext []byte) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secrets nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, nil)
	return prefixV1 + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt opens a value made by Encrypt. It returns an error wrapping
// ErrDecrypt if the value is malformed, was changed, or was sealed with
// another key.
func Decrypt(key []byte, value string) ([]byte, error) {
	rest, ok := strings.CutPrefix(value, prefixV1)
	if !ok {
		return nil, fmt.Errorf("%w: unknown format", ErrDecrypt)
	}
	sealed, err := base64.StdEncoding.DecodeString(rest)
	if err != nil {
		return nil, fmt.Errorf("%w: bad encoding", ErrDecrypt)
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize()+gcm.Overhead() {
		return nil, fmt.Errorf("%w: too short", ErrDecrypt)
	}
	nonce, ciphertext := sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}
