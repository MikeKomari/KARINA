package domain

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func validDraft() Draft {
	return Draft{
		PrincipalID: uuid.New(), AgentID: agentID,
		MerchantAllowlist: []uuid.UUID{tokoB, tokoA}, CategoryAllowlist: []Category{CategoryKopi},
		AmountCapIDR: 200_000, TotalCapIDR: 200_000, MaxUses: 1,
		ValidFrom: t0, ValidUntil: t0.Add(30 * 24 * time.Hour), DeliveryAddress: "Jl. Melati No. 7, Bandung",
	}
}

func TestDraftValidate(t *testing.T) {
	if errs := validDraft().Validate(t0); len(errs) != 0 {
		t.Fatalf("valid draft rejected: %v", errs)
	}
	cases := map[string]func(d *Draft){
		"principal_id":       func(d *Draft) { d.PrincipalID = uuid.Nil },
		"agent_id":           func(d *Draft) { d.AgentID = uuid.Nil },
		"merchant_allowlist": func(d *Draft) { d.MerchantAllowlist = []uuid.UUID{tokoA, tokoA} },
		"category_allowlist": func(d *Draft) { d.CategoryAllowlist = []Category{"senjata"} },
		"amount_cap_idr":     func(d *Draft) { d.AmountCapIDR = 0 },
		"total_cap_idr":      func(d *Draft) { d.TotalCapIDR = 100 },
		"max_uses":           func(d *Draft) { d.MaxUses = 0 },
		"valid_from":         func(d *Draft) { d.ValidFrom = t0.Add(-16 * time.Minute) },
		"valid_until":        func(d *Draft) { d.ValidUntil = d.ValidFrom },
		"delivery_address":   func(d *Draft) { d.DeliveryAddress = "Jl.\n" },
	}
	for field, mut := range cases {
		d := validDraft()
		mut(&d)
		errs := d.Validate(t0)
		found := false
		for _, e := range errs {
			if e.Field == field {
				found = true
			}
			_ = e.Error()
		}
		if !found {
			t.Errorf("%s: expected error, got %v", field, errs)
		}
	}
	d := validDraft()
	d.ValidUntil = d.ValidFrom.Add(91 * 24 * time.Hour)
	if len(d.Validate(t0)) == 0 {
		t.Error("validity > 90 days accepted")
	}
	d = validDraft()
	d.MerchantAllowlist, d.CategoryAllowlist = nil, nil
	d.ValidFrom = time.Time{}
	if len(d.Validate(t0)) < 3 {
		t.Error("empty lists/zero time accepted")
	}
}

func TestNormalizeSortsAndTruncates(t *testing.T) {
	d := validDraft()
	d.ValidFrom = t0.Add(123 * time.Nanosecond)
	d.CategoryAllowlist = []Category{CategoryRumahTangga, CategoryKopi}
	n := d.Normalize()
	if n.MerchantAllowlist[0] != tokoA || n.CategoryAllowlist[0] != CategoryKopi {
		t.Fatal("not sorted")
	}
	if n.ValidFrom.Nanosecond()%1000 != 0 {
		t.Fatal("not truncated to microseconds")
	}
	if d.MerchantAllowlist[0] != tokoB {
		t.Fatal("Normalize mutated its input")
	}
}

func TestEffectiveStatusAndRemaining(t *testing.T) {
	m := baseMandate()
	if m.EffectiveStatus(t0) != StatusActive || m.UsesRemaining() != 1 || m.TotalRemainingIDR() != 200_000 {
		t.Fatal("fresh mandate")
	}
	if m.EffectiveStatus(m.ValidUntil) != StatusExpired {
		t.Fatal("expired")
	}
	m.UsesConsumed, m.TotalConsumedIDR = 1, 250_000
	if m.EffectiveStatus(t0) != StatusExhausted || m.UsesRemaining() != 0 || m.TotalRemainingIDR() != 0 {
		t.Fatal("exhausted")
	}
	m.StoredStatus = StatusRevoked
	if m.EffectiveStatus(t0) != StatusRevoked {
		t.Fatal("revoked")
	}
}

func TestRenderMandate(t *testing.T) {
	d := validDraft()
	d.ValidFrom = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	d.ValidUntil = time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	txt := RenderMandate(d, Names{Agent: "Asisten Belanja", Merchants: map[uuid.UUID]string{tokoA: "Toko A", tokoB: "Toko B"}})
	want := `Anda mengizinkan agen "Asisten Belanja" untuk membayar paling banyak 1 kali, maksimal Rp200.000 per transaksi dan Rp200.000 total, hanya di Toko A atau Toko B, hanya untuk kategori kopi, dikirim hanya ke alamat "Jl. Melati No. 7, Bandung", mulai 1 Desember 2026 pukul 16.00 WIB sampai 31 Desember 2026 pukul 16.00 WIB.`
	if txt != want {
		t.Fatalf("\n got: %s\nwant: %s", txt, want)
	}
	if len(TextSHA256(txt)) != 32 {
		t.Fatal("sha")
	}
	d.MaxUses = 3
	d.CategoryAllowlist = []Category{CategoryKopi, CategoryRumahTangga}
	txt = RenderMandate(d, Names{Agent: "X", Merchants: map[uuid.UUID]string{}})
	if !strings.Contains(txt, "3 kali") || !strings.Contains(txt, "kopi atau rumah tangga") || !strings.Contains(txt, tokoA.String()) {
		t.Fatal(txt)
	}
}

func TestFormatHelpers(t *testing.T) {
	for in, want := range map[int64]string{0: "Rp0", 999: "Rp999", 1000: "Rp1.000", 5_000_000: "Rp5.000.000", -1500: "-Rp1.500"} {
		if got := FormatRupiah(in); got != want {
			t.Errorf("FormatRupiah(%d)=%s want %s", in, got, want)
		}
	}
	if JoinAtau(nil) != "" || JoinAtau([]string{"A", "B", "C"}) != "A, B, atau C" {
		t.Error("JoinAtau")
	}
}
