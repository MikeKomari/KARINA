// Package signing manages ed25519 keys and compact authorization tokens.
package signing

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mikekomari/karina/core/internal/canonical"
)

// Key is a named ed25519 key pair. Private may be nil for verify-only keys.
type Key struct {
	ID      string
	Purpose string
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
}

// KeyID derives a stable id from purpose and public key.
func KeyID(purpose string, pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return purpose + "-" + hex.EncodeToString(h[:4])
}

// FromSeed builds a key from a 32-byte seed.
func FromSeed(purpose string, seed []byte) (Key, error) {
	if len(seed) != ed25519.SeedSize {
		return Key{}, fmt.Errorf("signing: %s seed must be %d bytes", purpose, ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return Key{ID: KeyID(purpose, pub), Purpose: purpose, Private: priv, Public: pub}, nil
}

// PublicOnly builds a verify-only key.
func PublicOnly(purpose string, pub []byte) (Key, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Key{}, fmt.Errorf("signing: %s public key must be %d bytes", purpose, ed25519.PublicKeySize)
	}
	p := ed25519.PublicKey(append([]byte(nil), pub...))
	return Key{ID: KeyID(purpose, p), Purpose: purpose, Public: p}, nil
}

// Sign signs msg. Panics if the key has no private half (programming error).
func (k Key) Sign(msg []byte) []byte { return ed25519.Sign(k.Private, msg) }

// Verify checks sig over msg.
func (k Key) Verify(msg, sig []byte) bool {
	return len(sig) == ed25519.SignatureSize && ed25519.Verify(k.Public, msg, sig)
}

var b64 = base64.StdEncoding

// GenerateFiles writes <name>.key (base64 seed, 0600) and <name>.pub (base64 public key)
// if they do not already exist. Idempotent.
func GenerateFiles(dir, name string) error {
	keyPath := filepath.Join(dir, name+".key")
	if _, err := os.Stat(keyPath); err == nil {
		return nil
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return err
	}
	k, err := FromSeed(name, seed)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyPath, []byte(b64.EncodeToString(seed)), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name+".pub"), []byte(b64.EncodeToString(k.Public)), 0o644) //nolint:gosec // public key
}

// LoadPrivate reads <dir>/<name>.key.
func LoadPrivate(dir, name, purpose string) (Key, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name+".key")) //nolint:gosec // operator-configured path
	if err != nil {
		return Key{}, err
	}
	seed, err := b64.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return Key{}, err
	}
	return FromSeed(purpose, seed)
}

// LoadPublic reads <dir>/<name>.pub.
func LoadPublic(dir, name, purpose string) (Key, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name+".pub")) //nolint:gosec // operator-configured path
	if err != nil {
		return Key{}, err
	}
	pub, err := b64.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return Key{}, err
	}
	return PublicOnly(purpose, pub)
}

var b64url = base64.RawURLEncoding

// ErrToken is returned for any malformed or unverifiable token.
var ErrToken = errors.New("signing: invalid authorization token")

// EncodeToken returns base64url(claims).base64url(sig).
func EncodeToken(c canonical.TokenClaims, k Key) string {
	c.KeyID = k.ID
	msg := c.Encode()
	return b64url.EncodeToString(msg) + "." + b64url.EncodeToString(k.Sign(msg))
}

// ParseToken decodes and verifies a token with the key that matches its key id.
func ParseToken(tok string, keys map[string]Key) (canonical.TokenClaims, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 {
		return canonical.TokenClaims{}, ErrToken
	}
	msg, err1 := b64url.DecodeString(parts[0])
	sig, err2 := b64url.DecodeString(parts[1])
	if err1 != nil || err2 != nil {
		return canonical.TokenClaims{}, ErrToken
	}
	c, err := canonical.DecodeTokenClaims(msg)
	if err != nil {
		return canonical.TokenClaims{}, ErrToken
	}
	k, ok := keys[c.KeyID]
	if !ok || !k.Verify(msg, sig) {
		return canonical.TokenClaims{}, ErrToken
	}
	return c, nil
}
