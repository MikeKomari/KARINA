package domain

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	t0        = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	tokoA     = uuid.MustParse("00000000-0000-4000-8000-00000000000a")
	tokoB     = uuid.MustParse("00000000-0000-4000-8000-00000000000b")
	tokoEvil  = uuid.MustParse("00000000-0000-4000-8000-0000000000ee")
	agentID   = uuid.MustParse("00000000-0000-4000-8000-0000000000a1")
	otherAgnt = uuid.MustParse("00000000-0000-4000-8000-0000000000a2")
)

func baseMandate() Mandate {
	return Mandate{
		ID: uuid.New(),
		Draft: Draft{
			PrincipalID: uuid.New(), AgentID: agentID,
			MerchantAllowlist: []uuid.UUID{tokoA, tokoB},
			CategoryAllowlist: []Category{CategoryKopi},
			AmountCapIDR:      200_000, TotalCapIDR: 200_000, MaxUses: 1,
			ValidFrom: t0.Add(-time.Hour), ValidUntil: t0.Add(30 * 24 * time.Hour),
			DeliveryAddress: "Jl. Melati No. 7, Bandung",
		},
		CanonicalVersion: CanonicalVersion,
		StoredStatus:     StatusActive,
	}
}

func okReq(m Mandate) AuthRequest {
	return AuthRequest{MandateID: m.ID, AgentID: agentID, MerchantID: tokoA, Category: CategoryKopi,
		AmountIDR: 150_000, Currency: "IDR", DeliveryAddress: "jl.  melati no. 7,   BANDUNG."}
}

var allGood = Facts{MandateSignatureValid: true, RequestSignatureValid: true}

func codes(rs []Reason) []ReasonCode {
	out := make([]ReasonCode, len(rs))
	for i, r := range rs {
		out[i] = r.Code
	}
	return out
}

func TestEvaluate_HappyPathAllows(t *testing.T) {
	m := baseMandate()
	if rs := Evaluate(&m, okReq(m), allGood, t0); len(rs) != 0 {
		t.Fatalf("expected allow, got %v", codes(rs))
	}
}

func TestEvaluate_EachReasonCode(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(m *Mandate, r *AuthRequest, f *Facts, now *time.Time)
		want  ReasonCode
		nilMd bool
	}{
		{name: "not found", nilMd: true, want: ReasonMandateNotFound},
		{name: "expired", want: ReasonMandateExpired, mut: func(m *Mandate, _ *AuthRequest, _ *Facts, now *time.Time) { *now = m.ValidUntil }},
		{name: "revoked", want: ReasonMandateRevoked, mut: func(m *Mandate, _ *AuthRequest, _ *Facts, _ *time.Time) { m.StoredStatus = StatusRevoked }},
		{name: "quota", want: ReasonMandateQuotaExhausted, mut: func(m *Mandate, _ *AuthRequest, _ *Facts, _ *time.Time) {
			m.UsesConsumed = 1
			m.TotalCapIDR = 1_000_000
		}},
		{name: "mandate sig", want: ReasonSignatureInvalid, mut: func(_ *Mandate, _ *AuthRequest, f *Facts, _ *time.Time) { f.MandateSignatureValid = false }},
		{name: "request sig", want: ReasonSignatureInvalid, mut: func(_ *Mandate, _ *AuthRequest, f *Facts, _ *time.Time) { f.RequestSignatureValid = false }},
		{name: "nonce", want: ReasonNonceReplayed, mut: func(_ *Mandate, _ *AuthRequest, f *Facts, _ *time.Time) { f.NonceReplayed = true }},
		{name: "merchant", want: ReasonMerchantNotAllowed, mut: func(_ *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) { r.MerchantID = tokoEvil }},
		{name: "category", want: ReasonCategoryNotAllowed, mut: func(_ *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) { r.Category = CategoryElektronik }},
		{name: "amount", want: ReasonAmountExceedsCap, mut: func(m *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) {
			m.TotalCapIDR = 10_000_000
			r.AmountIDR = 250_000
		}},
		{name: "total", want: ReasonTotalExceedsCap, mut: func(m *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) {
			m.MaxUses = 3
			m.UsesConsumed = 1
			m.TotalCapIDR = 250_000
			m.TotalConsumedIDR = 150_000
		}},
		{name: "window", want: ReasonOutsideTimeWindow, mut: func(m *Mandate, _ *AuthRequest, _ *Facts, now *time.Time) { m.ValidFrom = now.Add(time.Hour) }},
		{name: "address", want: ReasonDeliveryAddressNotAllowed, mut: func(_ *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) {
			r.DeliveryAddress = "Jl. Penipu No. 9, Bekasi"
		}},
		{name: "address missing", want: ReasonDeliveryAddressNotAllowed, mut: func(_ *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) { r.DeliveryAddress = "" }},
		{name: "agent", want: ReasonAgentNotBound, mut: func(_ *Mandate, r *AuthRequest, _ *Facts, _ *time.Time) { r.AgentID = otherAgnt }},
	}
	seen := map[ReasonCode]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := baseMandate()
			r := okReq(m)
			f := allGood
			now := t0
			if tc.mut != nil {
				tc.mut(&m, &r, &f, &now)
			}
			mp := &m
			if tc.nilMd {
				mp = nil
			}
			rs := Evaluate(mp, r, f, now)
			if len(rs) != 1 || rs[0].Code != tc.want {
				t.Fatalf("want exactly [%s], got %v", tc.want, codes(rs))
			}
			if rs[0].Code.Message() == "" {
				t.Fatal("missing Indonesian message")
			}
			seen[tc.want] = true
		})
	}
	for _, c := range AllReasonCodes {
		if !seen[c] {
			t.Errorf("reason code %s has no test case", c)
		}
	}
}

func TestEvaluate_ReturnsEveryViolation(t *testing.T) {
	m := baseMandate()
	r := okReq(m)
	r.MerchantID, r.Category, r.AmountIDR = tokoEvil, CategoryElektronik, 5_000_000
	rs := Evaluate(&m, r, allGood, t0)
	want := []ReasonCode{ReasonMerchantNotAllowed, ReasonCategoryNotAllowed, ReasonAmountExceedsCap, ReasonTotalExceedsCap}
	got := codes(rs)
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if HTTPStatus(rs) != 422 {
		t.Fatalf("status %d", HTTPStatus(rs))
	}
}

func TestEvaluate_Deterministic(t *testing.T) {
	m := baseMandate()
	r := okReq(m)
	r.MerchantID = tokoEvil
	a := Evaluate(&m, r, allGood, t0)
	for i := 0; i < 100; i++ {
		b := Evaluate(&m, r, allGood, t0)
		if len(a) != len(b) || a[0] != b[0] {
			t.Fatal("non-deterministic evaluation")
		}
	}
}

func TestEvaluate_WindowBoundaries(t *testing.T) {
	m := baseMandate()
	if rs := Evaluate(&m, okReq(m), allGood, m.ValidFrom); len(rs) != 0 {
		t.Fatalf("valid_from is inclusive, got %v", codes(rs))
	}
	if rs := Evaluate(&m, okReq(m), allGood, m.ValidUntil.Add(-time.Microsecond)); len(rs) != 0 {
		t.Fatalf("just before valid_until should allow, got %v", codes(rs))
	}
	if rs := Evaluate(&m, okReq(m), allGood, m.ValidUntil); !HasCode(rs, ReasonMandateExpired) {
		t.Fatal("valid_until is exclusive")
	}
}

func TestHTTPStatus(t *testing.T) {
	cases := []struct {
		rs   []Reason
		want int
	}{
		{nil, 201},
		{[]Reason{{Code: ReasonMandateNotFound}, {Code: ReasonSignatureInvalid}}, 404},
		{[]Reason{{Code: ReasonMandateQuotaExhausted}}, 409},
		{[]Reason{{Code: ReasonNonceReplayed}, {Code: ReasonTotalExceedsCap}}, 409},
		{[]Reason{{Code: ReasonMandateQuotaExhausted}, {Code: ReasonMerchantNotAllowed}}, 422},
	}
	for _, c := range cases {
		if got := HTTPStatus(c.rs); got != c.want {
			t.Errorf("HTTPStatus(%v)=%d want %d", codes(c.rs), got, c.want)
		}
	}
}

func TestQuotaReasonsAfterConflict(t *testing.T) {
	m := baseMandate()
	m.UsesConsumed = 1
	if rs := QuotaReasonsAfterConflict(m, 100, t0); rs[0].Code != ReasonMandateQuotaExhausted {
		t.Fatal(codes(rs))
	}
	m = baseMandate()
	m.StoredStatus = StatusRevoked
	if rs := QuotaReasonsAfterConflict(m, 100, t0); rs[0].Code != ReasonMandateRevoked {
		t.Fatal(codes(rs))
	}
	m = baseMandate()
	if rs := QuotaReasonsAfterConflict(m, 100, t0); rs[0].Detail != "concurrent update" {
		t.Fatal(rs)
	}
	m.MaxUses, m.TotalConsumedIDR = 5, 150_000
	if rs := QuotaReasonsAfterConflict(m, 100_000, m.ValidUntil); !HasCode(rs, ReasonTotalExceedsCap) || !HasCode(rs, ReasonMandateExpired) {
		t.Fatal(codes(rs))
	}
}

func TestReasonCodeHelpers(t *testing.T) {
	if ReasonMerchantNotAllowed.MessageID() != "id.reason.merchant_not_allowed" {
		t.Fatal(ReasonMerchantNotAllowed.MessageID())
	}
	if !ReasonAgentNotBound.Valid() || ReasonCode("NOPE").Valid() {
		t.Fatal("Valid()")
	}
}

// TestDomainHasNoIOImports enforces ADR-001: no HTTP, SQL, network or LLM code in the decision path.
func TestDomainHasNoIOImports(t *testing.T) {
	// Allowlist: standard library (no dot in the first path element) minus IO packages, plus two
	// vetted pure packages. Any SDK, database driver or network client fails this test.
	allowedThirdParty := map[string]bool{"github.com/google/uuid": true, "golang.org/x/text/unicode/norm": true}
	bannedStd := []string{"net", "database", "os/exec", "syscall", "plugin"}
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			first := strings.SplitN(p, "/", 2)[0]
			if strings.Contains(first, ".") {
				if !allowedThirdParty[p] {
					t.Errorf("%s imports %s: domain must stay pure (ADR-001)", f, p)
				}
				continue
			}
			for _, b := range bannedStd {
				if p == b || strings.HasPrefix(p, b+"/") {
					t.Errorf("%s imports %s: domain must stay pure (ADR-001)", f, p)
				}
			}
		}
	}
	if _, err := os.Stat("policy.go"); err != nil {
		t.Fatal("policy.go missing")
	}
}

func TestAddressRuleOnlyForV2Mandates(t *testing.T) {
	m := baseMandate()
	m.CanonicalVersion = 1 // mandates signed before the address field existed
	r := okReq(m)
	r.DeliveryAddress = "anywhere"
	if rs := Evaluate(&m, r, allGood, t0); len(rs) != 0 {
		t.Fatalf("v1 mandate has no address rule, got %v", codes(rs))
	}
	if NormalizeAddress("  Jl.  Melati\tNo. 7 . ") != "jl. melati no. 7" {
		t.Fatal(NormalizeAddress("  Jl.  Melati\tNo. 7 . "))
	}
}
