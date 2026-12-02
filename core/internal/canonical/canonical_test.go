package canonical_test

import (
	"bytes"
	"encoding/hex"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/domain"
	"github.com/mikekomari/karina/core/internal/signing"
)

func fixedMandate() domain.Mandate {
	return domain.Mandate{
		ID: uuid.MustParse("11111111-1111-4111-8111-111111111111"),
		Draft: domain.Draft{
			PrincipalID:       uuid.MustParse("22222222-2222-4222-8222-222222222222"),
			AgentID:           uuid.MustParse("33333333-3333-4333-8333-333333333333"),
			MerchantAllowlist: []uuid.UUID{uuid.MustParse("bbbbbbbb-0000-4000-8000-000000000000"), uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000000")},
			CategoryAllowlist: []domain.Category{domain.CategoryKopi},
			AmountCapIDR:      200_000, TotalCapIDR: 200_000, MaxUses: 1,
			ValidFrom:       time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
			ValidUntil:      time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC),
			DeliveryAddress: "Jl. Melati No. 7, Bandung",
		},
		Nonce:              bytes.Repeat([]byte{7}, 16),
		PublicKeyID:        "mandate-abcd1234",
		RenderedTextSHA256: bytes.Repeat([]byte{9}, 32),
		IssuedAt:           time.Date(2026, 12, 1, 9, 0, 0, 123456000, time.UTC),
		CanonicalVersion:   2,
	}
}

func TestMandateBytesOrderIndependentLists(t *testing.T) {
	a := fixedMandate()
	b := fixedMandate()
	b.MerchantAllowlist = []uuid.UUID{b.MerchantAllowlist[1], b.MerchantAllowlist[0]}
	if !bytes.Equal(canonical.MandateBytes(a), canonical.MandateBytes(b)) {
		t.Fatal("list order must not change canonical bytes")
	}
}

// Golden vector shared with the TypeScript implementation of AuthRequestBytes.
func TestAuthRequestGolden(t *testing.T) {
	r := domain.AuthRequest{
		MandateID:       uuid.MustParse("11111111-1111-4111-8111-111111111111"),
		AgentID:         uuid.MustParse("33333333-3333-4333-8333-333333333333"),
		MerchantID:      uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000000"),
		Category:        domain.CategoryKopi,
		AmountIDR:       150_000,
		Currency:        "IDR",
		CatalogItemID:   uuid.Nil,
		RequestNonce:    bytes.Repeat([]byte{1}, 16),
		AgentKeyID:      "agent-00000000",
		DeliveryAddress: "Jl. Melati No. 7, Bandung",
	}
	got := hex.EncodeToString(canonical.AuthRequestBytes(r))
	const want = "4b4152494e412d415554485245512d7632000111111111111141118111111111111111023333333333334333833333333333333303aaaaaaaa00004000800000000000000004000000046b6f70690500000000000249f006000000034944520700000000000000000000000000000000080000001001010101010101010101010101010101090000000e6167656e742d30303030303030300a000000194a6c2e204d656c617469204e6f2e20372c2042616e64756e67"
	if got != want {
		t.Fatalf("golden mismatch (update agent/src/canonical.test.ts too):\n%s", got)
	}
}

// B6: a mandate signed then mutated in any single signed field always fails verification.
func TestPropertyMutationBreaksSignature(t *testing.T) {
	key, _ := signing.FromSeed("mandate", bytes.Repeat([]byte{42}, 32))
	rng := rand.New(rand.NewSource(1))
	mutators := map[string]func(m *domain.Mandate){
		"version":   func(m *domain.Mandate) { m.CanonicalVersion++ },
		"id":        func(m *domain.Mandate) { m.ID = uuid.New() },
		"principal": func(m *domain.Mandate) { m.PrincipalID = uuid.New() },
		"agent":     func(m *domain.Mandate) { m.AgentID = uuid.New() },
		"merchant+": func(m *domain.Mandate) { m.MerchantAllowlist = append(m.MerchantAllowlist, uuid.New()) },
		"merchant~": func(m *domain.Mandate) { m.MerchantAllowlist = []uuid.UUID{uuid.New(), m.MerchantAllowlist[1]} },
		"category":  func(m *domain.Mandate) { m.CategoryAllowlist = []domain.Category{domain.CategoryElektronik} },
		"amount":    func(m *domain.Mandate) { m.AmountCapIDR += 1 + rng.Int63n(1e7) },
		"total":     func(m *domain.Mandate) { m.TotalCapIDR += 1 + rng.Int63n(1e7) },
		"maxuses":   func(m *domain.Mandate) { m.MaxUses += 1 + rng.Intn(50) },
		"from": func(m *domain.Mandate) {
			m.ValidFrom = m.ValidFrom.Add(time.Duration(1+rng.Int63n(1e9)) * time.Microsecond)
		},
		"until": func(m *domain.Mandate) {
			m.ValidUntil = m.ValidUntil.Add(time.Duration(1+rng.Int63n(1e9)) * time.Microsecond)
		},
		"nonce": func(m *domain.Mandate) {
			m.Nonce = append([]byte(nil), m.Nonce...)
			m.Nonce[rng.Intn(16)] ^= byte(1 + rng.Intn(255))
		},
		"keyid": func(m *domain.Mandate) { m.PublicKeyID += "x" },
		"texthash": func(m *domain.Mandate) {
			m.RenderedTextSHA256 = append([]byte(nil), m.RenderedTextSHA256...)
			m.RenderedTextSHA256[rng.Intn(32)] ^= 0x80
		},
		"issued":  func(m *domain.Mandate) { m.IssuedAt = m.IssuedAt.Add(time.Microsecond) },
		"address": func(m *domain.Mandate) { m.DeliveryAddress = "Jl. Penipu No. 9, Bekasi" },
	}
	for i := 0; i < 50; i++ {
		base := fixedMandate()
		base.AmountCapIDR = 1 + rng.Int63n(1e8)
		base.ID = uuid.New()
		sig := key.Sign(canonical.MandateBytes(base))
		if !key.Verify(canonical.MandateBytes(base), sig) {
			t.Fatal("unmodified mandate must verify")
		}
		for name, mut := range mutators {
			m := base
			m.MerchantAllowlist = append([]uuid.UUID(nil), base.MerchantAllowlist...)
			mut(&m)
			if key.Verify(canonical.MandateBytes(m), sig) {
				t.Fatalf("iteration %d: mutation %q still verifies", i, name)
			}
		}
		// Mutable state is intentionally NOT signed.
		m := base
		m.UsesConsumed, m.TotalConsumedIDR, m.StoredStatus = 1, 5, domain.StatusExhausted
		if !key.Verify(canonical.MandateBytes(m), sig) {
			t.Fatal("mutable state must not affect signature")
		}
	}
}

func TestTokenClaimsRoundTrip(t *testing.T) {
	c := canonical.TokenClaims{AuthorizationID: uuid.New(), MandateID: uuid.New(), MerchantQRISNMID: "ID1234",
		AmountIDR: 150_000, ExpiresAt: time.Date(2026, 1, 1, 0, 0, 0, 5000, time.UTC), KeyID: "token-1"}
	c.DeliveryAddressSHA256 = bytes.Repeat([]byte{4}, 32)
	got, err := canonical.DecodeTokenClaims(c.Encode())
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip: %v %+v", err, got)
	}
	enc := c.Encode()
	for _, bad := range [][]byte{nil, enc[:len(enc)-1], append(append([]byte(nil), enc...), 0), []byte("KARINA-MANDATE-v1\x00")} {
		if _, err := canonical.DecodeTokenClaims(bad); err == nil {
			t.Fatalf("expected error for %x", bad)
		}
	}
}

func TestHashHelpers(t *testing.T) {
	h1 := canonical.AuditEntryHash(1, make([]byte, 32), bytes.Repeat([]byte{1}, 32), time.Unix(0, 0))
	h2 := canonical.AuditEntryHash(2, make([]byte, 32), bytes.Repeat([]byte{1}, 32), time.Unix(0, 0))
	if len(h1) != 32 || bytes.Equal(h1, h2) {
		t.Fatal("seq must affect entry hash")
	}
	if bytes.Equal(canonical.CheckpointBytes(1, h1), canonical.CheckpointBytes(2, h1)) {
		t.Fatal("checkpoint")
	}
	if bytes.Equal(canonical.ReceiptBytes(uuid.Nil, "r", "settled", 1, "n", true), canonical.ReceiptBytes(uuid.Nil, "r", "settled", 1, "n", false)) {
		t.Fatal("receipt simulated flag")
	}
}

func TestMandateV1EncodingUnchanged(t *testing.T) {
	m := fixedMandate()
	m.CanonicalVersion = 1
	v1 := canonical.MandateBytes(m)
	m.DeliveryAddress = "something else"
	if !bytes.Equal(v1, canonical.MandateBytes(m)) {
		t.Fatal("v1 mandates must not include the address (old signatures stay valid)")
	}
}
