package signing

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/canonical"
)

func TestTokenRoundTripAndTamper(t *testing.T) {
	k, err := FromSeed("token", bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	c := canonical.TokenClaims{AuthorizationID: uuid.New(), MandateID: uuid.New(), MerchantQRISNMID: "ID001",
		AmountIDR: 150_000, ExpiresAt: time.Now().UTC().Truncate(time.Microsecond)}
	tok := EncodeToken(c, k)
	keys := map[string]Key{k.ID: k}
	got, err := ParseToken(tok, keys)
	if err != nil || got.AmountIDR != 150_000 || got.KeyID != k.ID {
		t.Fatalf("parse: %v %+v", err, got)
	}
	// Change the amount in the claims and re-attach the old signature.
	c2 := got
	c2.AmountIDR = 5_000_000
	forged := b64url.EncodeToString(c2.Encode()) + tok[len(b64url.EncodeToString(got.Encode())):]
	for _, bad := range []string{forged, "x", "a.b", tok + "x", ""} {
		if _, err := ParseToken(bad, keys); err == nil {
			t.Fatalf("accepted bad token %q", bad)
		}
	}
	other, _ := FromSeed("token", bytes.Repeat([]byte{4}, 32))
	if _, err := ParseToken(EncodeToken(c, other), keys); err == nil {
		t.Fatal("accepted token from unknown key")
	}
}

func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	if err := GenerateFiles(dir, "mandate"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "mandate.key"))
	if err := GenerateFiles(dir, "mandate"); err != nil { // idempotent
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "mandate.key"))
	if !bytes.Equal(before, after) {
		t.Fatal("GenerateFiles overwrote an existing key")
	}
	priv, err := LoadPrivate(dir, "mandate", "mandate")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := LoadPublic(dir, "mandate", "mandate")
	if err != nil || pub.ID != priv.ID {
		t.Fatalf("pub/priv mismatch %v", err)
	}
	if !pub.Verify([]byte("m"), priv.Sign([]byte("m"))) || pub.Verify([]byte("m"), []byte("short")) {
		t.Fatal("verify")
	}
	if _, err := LoadPrivate(dir, "missing", "x"); err == nil {
		t.Fatal("missing key loaded")
	}
	if _, err := FromSeed("x", []byte{1}); err == nil {
		t.Fatal("short seed")
	}
	if _, err := PublicOnly("x", []byte{1}); err == nil {
		t.Fatal("short pub")
	}
}
