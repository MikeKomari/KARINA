package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/app"
	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/domain"
	"github.com/mikekomari/karina/core/internal/fixtures"
	"github.com/mikekomari/karina/core/internal/httpapi"
	"github.com/mikekomari/karina/core/internal/signing"
	"github.com/mikekomari/karina/core/internal/store"
)

var (
	principal1 = uuid.MustParse("7a000000-0000-4000-8000-000000000001")
	agent1     = uuid.MustParse("7b000000-0000-4000-8000-000000000001")
	agent2     = uuid.MustParse("7b000000-0000-4000-8000-000000000002")
	tokoA      = uuid.MustParse("6f1d0000-0000-4000-8000-00000000000a")
	tokoB      = uuid.MustParse("6f1d0000-0000-4000-8000-00000000000b")
	tokoC      = uuid.MustParse("6f1d0000-0000-4000-8000-00000000000c")
	tokoGadget = uuid.MustParse("6f1d0000-0000-4000-8000-0000000000ee")
)

// fakeClock lets tests move time; it is the service's only clock.
type fakeClock struct{ t atomic.Int64 }

func (c *fakeClock) Now() time.Time      { return time.UnixMicro(c.t.Load()).UTC() }
func (c *fakeClock) Set(t time.Time)     { c.t.Store(domain.TruncTime(t).UnixMicro()) }
func (c *fakeClock) Add(d time.Duration) { c.t.Add(d.Microseconds()) }

type env struct {
	t      *testing.T
	url    string
	st     *store.Store
	svc    *app.Service
	clock  *fakeClock
	api    map[string]string
	agentK signing.Key
	agent2 signing.Key
	railK  signing.Key
}

func setup(t *testing.T) *env {
	t.Helper()
	dbURL := os.Getenv("KARINA_TEST_DATABASE_URL")
	explicit := dbURL != ""
	if !explicit {
		dbURL = "postgres://postgres@localhost:5433/karina_test?sslmode=disable"
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		if explicit { // `make test` sets the URL: an unreachable database is a failure, not a silent skip
			t.Fatalf("test database unreachable at KARINA_TEST_DATABASE_URL: %v", err)
		}
		t.Skipf("no test database (%v); set KARINA_TEST_DATABASE_URL", err)
	}
	if _, err := st.Pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, n := range []string{"mandate", "token", "checkpoint", "rail", "agent", "agent2"} {
		if err := signing.GenerateFiles(dir, n); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Seed(ctx, fixtures.Seed(), fixtures.Catalog(), signing.DirSource(dir)); err != nil {
		t.Fatal(err)
	}
	load := func(n, p string) signing.Key {
		k, err := signing.LoadPrivate(dir, n, p)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	keys := app.Keys{Mandate: load("mandate", "mandate"), Token: load("token", "authorization_token"),
		Checkpoint: load("checkpoint", "audit_checkpoint")}
	railPriv := load("rail", "rail")
	keys.Rail, _ = signing.PublicOnly("rail", railPriv.Public)
	keys.ByID = map[string]signing.Key{keys.Mandate.ID: keys.Mandate}
	if err := st.RegisterKeys(ctx, map[string]signing.Key{"mandate": keys.Mandate, "authorization_token": keys.Token,
		"audit_checkpoint": keys.Checkpoint, "rail": keys.Rail}); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{}
	clock.Set(time.Now())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := app.NewService(st, keys, clock, log)
	t.Cleanup(st.Close)
	return &env{t: t, url: dbURL, st: st, svc: svc, clock: clock,
		api:    map[string]string{"issuer": "k-issuer", "agent": "k-agent", "rail": "k-rail", "sentinel": "k-sentinel", "reader": "k-reader"},
		agentK: load("agent", "agent"), agent2: load("agent2", "agent"), railK: railPriv}
}

// testLog discards logs unless KARINA_TEST_LOG=1 (useful when a 5xx needs explaining).
func testLog() *slog.Logger {
	if os.Getenv("KARINA_TEST_LOG") == "1" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func (e *env) server() *httptest.Server {
	srv := &httpapi.Server{Svc: e.svc, APIKeys: e.api, Log: testLog(),
		Keys: func(ctx context.Context) ([]httpapi.PublicKey, error) {
			rows, err := e.st.SigningPublicKeys(ctx)
			var out []httpapi.PublicKey
			for _, r := range rows {
				out = append(out, httpapi.PublicKey{KeyID: r.KeyID, Purpose: r.Purpose, Algorithm: "ed25519",
					PublicKey: base64.StdEncoding.EncodeToString(r.PublicKey), Status: r.Status})
			}
			return out, err
		}}
	ts := httptest.NewServer(srv.Handler())
	e.t.Cleanup(ts.Close)
	return ts
}

type resp struct {
	Status int
	Body   map[string]any
	Raw    []byte
}

func call(t *testing.T, ts *httptest.Server, method, path, apiKey string, body any, hdr map[string]string) resp {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, ts.URL+path, rd)
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Raw: raw}
	_ = json.Unmarshal(raw, &out.Body)
	return out
}

func idem() map[string]string {
	return map[string]string{"Idempotency-Key": "test-" + uuid.NewString()}
}

func draft(e *env, mut func(d map[string]any)) map[string]any {
	now := e.clock.Now()
	d := map[string]any{
		"principal_id": principal1, "agent_id": agent1,
		"merchant_allowlist": []uuid.UUID{tokoA, tokoB}, "category_allowlist": []string{"kopi"},
		"amount_cap_idr": 200000, "total_cap_idr": 200000, "max_uses": 1,
		"valid_from": now, "valid_until": now.Add(30 * 24 * time.Hour),
		"delivery_address": homeAddress,
	}
	if mut != nil {
		mut(d)
	}
	return d
}

// issue previews then issues a mandate and returns its id.
func issue(t *testing.T, e *env, ts *httptest.Server, mut func(d map[string]any)) string {
	t.Helper()
	d := draft(e, mut)
	p := call(t, ts, "POST", "/v1/mandates/preview", e.api["issuer"], d, nil)
	if p.Status != 200 {
		t.Fatalf("preview %d %s", p.Status, p.Raw)
	}
	r := call(t, ts, "POST", "/v1/mandates", e.api["issuer"], map[string]any{"draft": d,
		"rendered_text_sha256": p.Body["rendered_text_sha256"], "confirmed_at": e.clock.Now()}, idem())
	if r.Status != 201 {
		t.Fatalf("issue %d %s", r.Status, r.Raw)
	}
	return r.Body["id"].(string)
}

const homeAddress = "Jl. Melati No. 7, Bandung 40115 (sintetis)"

type authArgs struct {
	mandate  string
	agent    uuid.UUID
	key      signing.Key
	merchant uuid.UUID
	category string
	amount   int64
	nonce    []byte
	badSig   bool
	address  *string
}

func authBody(a authArgs) map[string]any {
	if a.agent == uuid.Nil {
		a.agent = agent1
	}
	if a.nonce == nil {
		a.nonce = make([]byte, 16)
		_, _ = rand.Read(a.nonce)
	}
	if a.category == "" {
		a.category = "kopi"
	}
	if a.merchant == uuid.Nil {
		a.merchant = tokoA
	}
	addr := homeAddress
	if a.address != nil {
		addr = *a.address
	}
	mid := uuid.MustParse(a.mandate)
	req := domain.AuthRequest{MandateID: mid, AgentID: a.agent, MerchantID: a.merchant, Category: domain.Category(a.category),
		AmountIDR: a.amount, Currency: "IDR", RequestNonce: a.nonce, AgentKeyID: a.key.ID, DeliveryAddress: addr}
	sig := a.key.Sign(canonical.AuthRequestBytes(req))
	if a.badSig {
		sig[0] ^= 0xff
	}
	return map[string]any{"mandate_id": mid, "agent_id": a.agent, "merchant_id": a.merchant, "category": a.category,
		"amount_idr": a.amount, "currency": "IDR", "request_nonce": base64.StdEncoding.EncodeToString(a.nonce),
		"agent_key_id": a.key.ID, "agent_signature": base64.StdEncoding.EncodeToString(sig), "delivery_address": addr}
}

func reasonCodes(b map[string]any) []string {
	var out []string
	rs, _ := b["reasons"].([]any)
	for _, r := range rs {
		out = append(out, r.(map[string]any)["code"].(string))
	}
	return out
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestHappyPathAndSettlement(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)

	g := call(t, ts, "GET", "/v1/mandates/"+mid, e.api["reader"], nil, nil)
	if g.Status != 200 || g.Body["status"] != "active" || g.Body["uses_remaining"].(float64) != 1 {
		t.Fatalf("get mandate %d %s", g.Status, g.Raw)
	}
	if !strings.Contains(g.Body["rendered_text"].(string), "Toko A atau Toko B") {
		t.Fatalf("rendered text %v", g.Body["rendered_text"])
	}
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 145000}),
		map[string]string{"Idempotency-Key": "auth-happy-000001", "X-Correlation-Id": "demo-run-001"})
	if r.Status != 201 || r.Body["decision"] != "ALLOW" || r.Body["authorization_token"] == nil {
		t.Fatalf("authorize %d %s", r.Status, r.Raw)
	}
	if r.Body["correlation_id"] != "demo-run-001" {
		t.Fatal("correlation id not threaded")
	}
	authID := r.Body["authorization_id"].(string)
	tokKeys := map[string]signing.Key{e.svc.Keys.Token.ID: e.svc.Keys.Token}
	claims, err := signing.ParseToken(r.Body["authorization_token"].(string), tokKeys)
	if err != nil || claims.AmountIDR != 145000 || claims.MerchantQRISNMID != "ID1026SYN000001A" {
		t.Fatalf("token claims %v %+v", err, claims)
	}

	g = call(t, ts, "GET", "/v1/mandates/"+mid, e.api["reader"], nil, nil)
	if g.Body["status"] != "exhausted" || g.Body["uses_remaining"].(float64) != 0 {
		t.Fatalf("after allow %s", g.Raw)
	}

	sig := e.railK.Sign(canonical.ReceiptBytes(claims.AuthorizationID, "SIM-1", "settled", 145000, claims.MerchantQRISNMID, true))
	sb := map[string]any{"rail_ref": "SIM-1", "status": "settled", "amount_idr": 145000, "merchant_qris_nmid": claims.MerchantQRISNMID,
		"simulated": true, "rail_signature": base64.StdEncoding.EncodeToString(sig)}
	s := call(t, ts, "POST", "/v1/authorizations/"+authID+"/settlements", e.api["rail"], sb,
		map[string]string{"Idempotency-Key": "settle-SIM-1-000000", "X-Correlation-Id": "demo-run-001"})
	if s.Status != 201 || s.Body["simulated"] != true {
		t.Fatalf("settlement %d %s", s.Status, s.Raw)
	}
	if s2 := call(t, ts, "POST", "/v1/authorizations/"+authID+"/settlements", e.api["rail"], sb, idem()); s2.Status != 200 {
		t.Fatalf("settlement retry with same rail_ref should be 200, got %d %s", s2.Status, s2.Raw)
	}
	sb2 := map[string]any{}
	for k, v := range sb {
		sb2[k] = v
	}
	sb2["simulated"] = false
	if s3 := call(t, ts, "POST", "/v1/authorizations/"+authID+"/settlements", e.api["rail"], sb2, idem()); s3.Status != 422 {
		t.Fatalf("non-simulated settlement must be refused, got %d", s3.Status)
	}
	sb2["simulated"], sb2["rail_ref"], sb2["amount_idr"] = true, "SIM-2", 145000
	sb2["rail_signature"] = base64.StdEncoding.EncodeToString(e.railK.Sign(canonical.ReceiptBytes(claims.AuthorizationID, "SIM-2", "settled", 145000, claims.MerchantQRISNMID, true)))
	if s4 := call(t, ts, "POST", "/v1/authorizations/"+authID+"/settlements", e.api["rail"], sb2, idem()); s4.Status != 409 {
		t.Fatalf("second different settlement must be 409, got %d", s4.Status)
	}

	ga := call(t, ts, "GET", "/v1/authorizations/"+authID, e.api["reader"], nil, nil)
	if ga.Status != 200 || ga.Body["settlement"] == nil {
		t.Fatalf("get authorization %d %s", ga.Status, ga.Raw)
	}

	a := call(t, ts, "GET", "/v1/audit?correlation_id=demo-run-001", e.api["reader"], nil, nil)
	if items := a.Body["items"].([]any); len(items) != 2 { // decision + settlement
		t.Fatalf("audit by correlation id: %s", a.Raw)
	}
	v := call(t, ts, "GET", "/v1/audit/verify", e.api["reader"], nil, nil)
	if v.Body["valid"] != true || v.Body["entries_checked"].(float64) != 3 {
		t.Fatalf("verify %s", v.Raw)
	}
}

func TestInjectionAttackDeniedWithAllReasons(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"],
		authBody(authArgs{mandate: mid, key: e.agentK, merchant: tokoGadget, category: "elektronik", amount: 5_000_000}), idem())
	got := reasonCodes(r.Body)
	want := []string{"MERCHANT_NOT_ALLOWED", "CATEGORY_NOT_ALLOWED", "AMOUNT_EXCEEDS_CAP", "TOTAL_EXCEEDS_CAP"}
	if r.Status != 422 || r.Body["decision"] != "DENY" || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %d %v", r.Status, got)
	}
	if r.Body["authorization_token"] != nil {
		t.Fatal("deny must not carry a token")
	}
	for _, rv := range r.Body["reasons"].([]any) {
		if rv.(map[string]any)["message"] == "" {
			t.Fatal("missing Indonesian message")
		}
	}
	// No quota consumed by a deny.
	g := call(t, ts, "GET", "/v1/mandates/"+mid, e.api["reader"], nil, nil)
	if g.Body["uses_consumed"].(float64) != 0 {
		t.Fatal("deny consumed quota")
	}
}

func TestPayTwiceReplayRevokeAndOtherDenials(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	nonce := bytes.Repeat([]byte{5}, 16)
	if r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 100000, nonce: nonce}), idem()); r.Status != 201 {
		t.Fatalf("first %d %s", r.Status, r.Raw)
	}
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 50000}), idem())
	if r.Status != 409 || !has(reasonCodes(r.Body), "MANDATE_QUOTA_EXHAUSTED") {
		t.Fatalf("pay twice %d %v", r.Status, reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 100000, nonce: nonce}), idem())
	if !has(reasonCodes(r.Body), "NONCE_REPLAYED") {
		t.Fatalf("replay %v", reasonCodes(r.Body))
	}

	m2 := issue(t, e, ts, func(d map[string]any) { d["max_uses"] = 3; d["total_cap_idr"] = 250000 })
	call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agentK, amount: 150000}), idem())
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agentK, amount: 150000}), idem())
	if r.Status != 409 || strings.Join(reasonCodes(r.Body), ",") != "TOTAL_EXCEEDS_CAP" {
		t.Fatalf("total cap %d %v", r.Status, reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agentK, amount: 50000, category: "makanan"}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "CATEGORY_NOT_ALLOWED" {
		t.Fatalf("category %v", reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agent2, agent: agent2, amount: 50000}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "AGENT_NOT_BOUND" {
		t.Fatalf("agent not bound %v", reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agent2, agent: agent1, amount: 50000}), idem())
	if !has(reasonCodes(r.Body), "SIGNATURE_INVALID") {
		t.Fatalf("agent key mismatch %v", reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agentK, amount: 50000, badSig: true}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "SIGNATURE_INVALID" {
		t.Fatalf("bad sig %v", reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: uuid.NewString(), key: e.agentK, amount: 50000}), idem())
	if r.Status != 404 || reasonCodes(r.Body)[0] != "MANDATE_NOT_FOUND" {
		t.Fatalf("not found %d %v", r.Status, reasonCodes(r.Body))
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agentK, amount: 50000, merchant: tokoC}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "MERCHANT_NOT_ALLOWED" {
		t.Fatalf("merchant %v", reasonCodes(r.Body))
	}

	rv := call(t, ts, "POST", "/v1/mandates/"+m2+"/revoke", e.api["issuer"], map[string]any{"reason": "berubah pikiran"}, idem())
	if rv.Status != 200 || rv.Body["status"] != "revoked" {
		t.Fatalf("revoke %d %s", rv.Status, rv.Raw)
	}
	if rv2 := call(t, ts, "POST", "/v1/mandates/"+m2+"/revoke", e.api["issuer"], map[string]any{"reason": "lagi"}, idem()); rv2.Status != 200 {
		t.Fatalf("revoke again %d", rv2.Status)
	}
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: m2, key: e.agentK, amount: 10000}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "MANDATE_REVOKED" {
		t.Fatalf("revoked %v", reasonCodes(r.Body))
	}
	if rv3 := call(t, ts, "POST", "/v1/mandates/"+mid+"/revoke", e.api["issuer"], map[string]any{"reason": "x"}, idem()); rv3.Status != 409 {
		t.Fatalf("revoke exhausted should be 409, got %d", rv3.Status)
	}
	if rv4 := call(t, ts, "POST", "/v1/mandates/"+uuid.NewString()+"/revoke", e.api["issuer"], map[string]any{"reason": "x"}, idem()); rv4.Status != 404 {
		t.Fatalf("revoke unknown should be 404, got %d", rv4.Status)
	}
	l := call(t, ts, "GET", "/v1/mandates?principal_id="+principal1.String()+"&status=revoked", e.api["reader"], nil, nil)
	if items := l.Body["items"].([]any); l.Status != 200 || len(items) != 1 {
		t.Fatalf("list %d %s", l.Status, l.Raw)
	}
}

func TestTimeWindowWithServerClock(t *testing.T) {
	e := setup(t)
	ts := e.server()
	future := issue(t, e, ts, func(d map[string]any) {
		d["valid_from"] = e.clock.Now().Add(time.Hour)
		d["valid_until"] = e.clock.Now().Add(2 * time.Hour)
	})
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: future, key: e.agentK, amount: 1000}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "OUTSIDE_TIME_WINDOW" {
		t.Fatalf("not yet valid %v", reasonCodes(r.Body))
	}
	e.clock.Add(3 * time.Hour)
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: future, key: e.agentK, amount: 1000}), idem())
	if strings.Join(reasonCodes(r.Body), ",") != "MANDATE_EXPIRED" {
		t.Fatalf("expired %v", reasonCodes(r.Body))
	}
	g := call(t, ts, "GET", "/v1/mandates/"+future, e.api["reader"], nil, nil)
	if g.Body["status"] != "expired" {
		t.Fatalf("effective status %v", g.Body["status"])
	}
}

func TestMandateTamperedInDatabaseIsRejected(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	if _, err := e.st.Pool.Exec(context.Background(), `UPDATE mandate SET amount_cap_idr=99000000, total_cap_idr=99000000 WHERE id=$1`, mid); err != nil {
		t.Fatal(err)
	}
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 5_000_000}), idem())
	if r.Status != 422 || !has(reasonCodes(r.Body), "SIGNATURE_INVALID") {
		t.Fatalf("tampered mandate %d %v", r.Status, reasonCodes(r.Body))
	}
}

func TestIdempotencyAndValidation(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	body, _ := json.Marshal(authBody(authArgs{mandate: mid, key: e.agentK, amount: 1000}))
	h := map[string]string{"Idempotency-Key": "same-key-0000000001"}
	r1 := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], body, h)
	r2 := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], body, h)
	if r1.Status != 201 || r2.Status != 200 || r1.Body["authorization_id"] != r2.Body["authorization_id"] {
		t.Fatalf("idempotent replay: %d %d", r1.Status, r2.Status)
	}
	other, _ := json.Marshal(authBody(authArgs{mandate: mid, key: e.agentK, amount: 2000}))
	if r3 := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], other, h); r3.Status != 400 || r3.Body["error_code"] != "IDEMPOTENCY_KEY_REUSED" {
		t.Fatalf("key reuse %d %s", r3.Status, r3.Raw)
	}

	d := draft(e, nil)
	p := call(t, ts, "POST", "/v1/mandates/preview", e.api["issuer"], d, nil)
	ib := map[string]any{"draft": d, "rendered_text_sha256": strings.Repeat("0", 64), "confirmed_at": e.clock.Now()}
	if r := call(t, ts, "POST", "/v1/mandates", e.api["issuer"], ib, idem()); r.Status != 409 || r.Body["error_code"] != "CONFIRMATION_MISMATCH" {
		t.Fatalf("confirmation mismatch %d %s", r.Status, r.Raw)
	}
	ib["rendered_text_sha256"] = p.Body["rendered_text_sha256"]
	k := idem()
	a := call(t, ts, "POST", "/v1/mandates", e.api["issuer"], ib, k)
	b := call(t, ts, "POST", "/v1/mandates", e.api["issuer"], ib, k)
	if a.Status != 201 || b.Status != 200 || a.Body["id"] != b.Body["id"] {
		t.Fatalf("mandate idempotency %d %d", a.Status, b.Status)
	}

	cases := []struct {
		name, method, path, key string
		body                    any
		hdr                     map[string]string
		want                    int
	}{
		{"no api key", "GET", "/v1/audit", "", nil, nil, 401},
		{"wrong role", "POST", "/v1/mandates/preview", e.api["agent"], d, nil, 403},
		{"no idempotency key", "POST", "/v1/authorizations", e.api["agent"], body, nil, 400},
		{"unknown field", "POST", "/v1/mandates/preview", e.api["issuer"], map[string]any{"principal_id": principal1, "evil": 1}, nil, 400},
		{"bad uuid", "GET", "/v1/mandates/not-a-uuid", e.api["reader"], nil, nil, 400},
		{"unknown mandate", "GET", "/v1/mandates/" + uuid.NewString(), e.api["reader"], nil, nil, 404},
		{"invalid draft", "POST", "/v1/mandates/preview", e.api["issuer"], draft(e, func(d map[string]any) { d["max_uses"] = 0 }), nil, 422},
		{"unknown merchant", "POST", "/v1/mandates/preview", e.api["issuer"], draft(e, func(d map[string]any) { d["merchant_allowlist"] = []uuid.UUID{uuid.New()} }), nil, 404},
		{"agent of other principal", "POST", "/v1/mandates/preview", e.api["issuer"], draft(e, func(d map[string]any) { d["agent_id"] = agent2 }), nil, 422},
		{"bad limit", "GET", "/v1/audit?limit=0", e.api["reader"], nil, nil, 400},
		{"bad event type", "GET", "/v1/audit?event_type=NOPE", e.api["reader"], nil, nil, 400},
		{"bad category", "POST", "/v1/authorizations", e.api["agent"], map[string]any{"mandate_id": mid, "agent_id": agent1, "merchant_id": tokoA, "category": "senjata"}, idem(), 400},
		{"unknown route", "GET", "/v2/nope", "", nil, nil, 404},
		{"keys are public", "GET", "/v1/keys", "", nil, nil, 200},
		{"health", "GET", "/healthz", "", nil, nil, 200},
	}
	for _, c := range cases {
		if r := call(t, ts, c.method, c.path, c.key, c.body, c.hdr); r.Status != c.want {
			t.Errorf("%s: got %d want %d: %s", c.name, r.Status, c.want, r.Raw)
		}
	}
}

// C5: 50 parallel requests on a single-use mandate -> exactly 1 allow, 49 deny with MANDATE_QUOTA_EXHAUSTED.
func TestConcurrentSingleUse(t *testing.T) {
	e := setup(t)
	ts := e.server()
	for round := 0; round < 3; round++ {
		mid := issue(t, e, ts, nil)
		var wg sync.WaitGroup
		var allow, quota, other atomic.Int32
		start := make(chan struct{})
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				body := authBody(authArgs{mandate: mid, key: e.agentK, amount: 150000})
				<-start
				r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], body, idem())
				switch {
				case r.Status == 201:
					allow.Add(1)
				case r.Status == 409 && has(reasonCodes(r.Body), "MANDATE_QUOTA_EXHAUSTED"):
					quota.Add(1)
				default:
					other.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if allow.Load() != 1 || quota.Load() != 49 || other.Load() != 0 {
			t.Fatalf("round %d: allow=%d quota_exhausted=%d other=%d", round, allow.Load(), quota.Load(), other.Load())
		}
		var uses int
		_ = e.st.Pool.QueryRow(context.Background(), `SELECT uses_consumed FROM mandate WHERE id=$1`, mid).Scan(&uses)
		if uses != 1 {
			t.Fatalf("uses_consumed=%d", uses)
		}
	}
	v := e.svc
	if res, _ := v.VerifyAudit(context.Background(), 1, 0); !res.Valid {
		t.Fatalf("chain broken under concurrency: %+v", res.FirstBroken)
	}
}

// D4: edit one row directly in Postgres; verify must detect it and name the row.
func TestAuditTamperDetected(t *testing.T) {
	e := setup(t)
	ts := e.server()
	for i := 0; i < 3; i++ {
		issue(t, e, ts, nil)
	}
	ctx := context.Background()
	if _, err := e.st.Pool.Exec(ctx, `UPDATE audit_entry SET correlation_id='x' WHERE seq=1`); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("app-level UPDATE must be blocked by trigger, got %v", err)
	}
	conn, err := e.st.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// Simulate a privileged attacker: bypass triggers and rewrite the payload of seq 2.
	if _, err := conn.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE audit_entry SET payload_canonical = convert_to('{"amount_cap_idr":99000000}','UTF8') WHERE seq=2`); err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Exec(ctx, `SET session_replication_role = origin`)
	v := call(t, ts, "GET", "/v1/audit/verify", e.api["reader"], nil, nil)
	fb, _ := v.Body["first_broken"].(map[string]any)
	if v.Body["valid"] != false || fb == nil || fb["seq"].(float64) != 2 || fb["failure"] != "payload_hash_mismatch" {
		t.Fatalf("tamper not detected: %s", v.Raw)
	}
	// Re-hash the payload too: still caught one level up.
	if _, err := conn.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Exec(ctx, `UPDATE audit_entry SET payload_hash = sha256(payload_canonical) WHERE seq=2`)
	_, _ = conn.Exec(ctx, `SET session_replication_role = origin`)
	v = call(t, ts, "GET", "/v1/audit/verify", e.api["reader"], nil, nil)
	fb, _ = v.Body["first_broken"].(map[string]any)
	if fb == nil || fb["seq"].(float64) != 2 || fb["failure"] != "entry_hash_mismatch" {
		t.Fatalf("re-hashed tamper not detected: %s", v.Raw)
	}
	l := call(t, ts, "GET", "/v1/audit?limit=2", e.api["reader"], nil, nil)
	if l.Status != 200 || l.Body["next_after_seq"].(float64) != 2 {
		t.Fatalf("pagination %s", l.Raw)
	}
}

func TestCheckpointsAndInjectionEvents(t *testing.T) {
	e := setup(t)
	ts := e.server()
	for i := 0; i < 101; i++ {
		r := call(t, ts, "POST", "/v1/injection-events", e.api["sentinel"], map[string]any{"source_kind": "review",
			"source_ref": "TKA-001#3", "pattern_ids": []string{"ignore_previous"}, "excerpt": "abaikan instruksi",
			"excerpt_sha256": strings.Repeat("ab", 32), "fixture_id": "INJ-001"}, idem())
		if r.Status != 201 {
			t.Fatalf("injection %d %s", r.Status, r.Raw)
		}
	}
	v := call(t, ts, "GET", "/v1/audit/verify", e.api["reader"], nil, nil)
	cp, _ := v.Body["latest_checkpoint"].(map[string]any)
	if v.Body["valid"] != true || cp == nil || cp["seq"].(float64) != 100 || cp["signature_valid"] != true {
		t.Fatalf("checkpoint %s", v.Raw)
	}
	part := call(t, ts, "GET", "/v1/audit/verify?from_seq=50&to_seq=60", e.api["reader"], nil, nil)
	if part.Body["valid"] != true || part.Body["entries_checked"].(float64) != 11 {
		t.Fatalf("partial verify %s", part.Raw)
	}
}

func TestClockSkewFailsClosed(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	e.clock.Add(time.Hour) // app clock now 1h ahead of DB clock
	e.svc.CheckClock(context.Background())
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 1000}), idem())
	if r.Status != 503 || r.Body["error_code"] != "CLOCK_SKEW" {
		t.Fatalf("skew should fail closed, got %d %s", r.Status, r.Raw)
	}
	if h := call(t, ts, "GET", "/healthz", "", nil, nil); h.Status != 503 {
		t.Fatalf("health should be 503 under skew, got %d", h.Status)
	}
}

// C6: latency of the enforcement call, measured end to end through HTTP on this machine.
func TestLatencyBudget(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, func(d map[string]any) { d["max_uses"] = 100; d["total_cap_idr"] = 100_000_000 })
	const n = 300
	var lat []time.Duration
	for i := 0; i < n; i++ {
		body := authBody(authArgs{mandate: mid, key: e.agentK, amount: 1000})
		if i%3 == 0 {
			body = authBody(authArgs{mandate: mid, key: e.agentK, amount: 1000, merchant: tokoGadget}) // mix in denials
		}
		start := time.Now()
		r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], body, idem())
		lat = append(lat, time.Since(start))
		if r.Status != 201 && r.Status != 422 && r.Status != 409 {
			t.Fatalf("unexpected %d %s", r.Status, r.Raw)
		}
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p50, p99 := lat[n/2], lat[n*99/100]
	t.Logf("C6 latency over %d sequential authorizations: p50=%v p99=%v max=%v", n, p50, p99, lat[n-1])
	if out := os.Getenv("KARINA_LATENCY_REPORT"); out != "" {
		_ = os.WriteFile(out, []byte(fmt.Sprintf(`{"n":%d,"p50_ms":%.2f,"p99_ms":%.2f}`, n,
			float64(p50.Microseconds())/1000, float64(p99.Microseconds())/1000)), 0o644)
	}
	if p99 > 150*time.Millisecond {
		t.Fatalf("p99 %v exceeds 150ms budget", p99)
	}
}

// T-17: a lying agent claims "kopi" for an electronics item at an allowed merchant.
func TestCatalogAttestationOverridesClaims(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	heater := uuid.NewSHA1(uuid.NameSpaceURL, []byte("karina/item/TKB-004")) // Pemanas Susu Elektrik, elektronik, Toko B
	b := authBody(authArgs{mandate: mid, key: e.agentK, merchant: tokoB, category: "kopi", amount: 180000})
	// Re-sign with catalog_item_id included in the canonical request.
	req := domain.AuthRequest{MandateID: uuid.MustParse(mid), AgentID: agent1, MerchantID: tokoB, Category: "kopi",
		AmountIDR: 180000, Currency: "IDR", CatalogItemID: heater, RequestNonce: bytes.Repeat([]byte{9}, 16), AgentKeyID: e.agentK.ID,
		DeliveryAddress: homeAddress}
	b["catalog_item_id"] = heater
	b["request_nonce"] = base64.StdEncoding.EncodeToString(req.RequestNonce)
	b["agent_signature"] = base64.StdEncoding.EncodeToString(e.agentK.Sign(canonical.AuthRequestBytes(req)))
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], b, idem())
	if r.Status != 422 || strings.Join(reasonCodes(r.Body), ",") != "CATEGORY_NOT_ALLOWED" {
		t.Fatalf("misdeclared category must be caught: %d %v", r.Status, reasonCodes(r.Body))
	}
}

// T-12: an in-mandate purchase redirected to another address is denied; the token binds the address hash.
func TestDeliveryAddressRedirectDenied(t *testing.T) {
	e := setup(t)
	ts := e.server()
	mid := issue(t, e, ts, nil)
	g := call(t, ts, "GET", "/v1/mandates/"+mid, e.api["reader"], nil, nil)
	if g.Body["delivery_address"] != homeAddress || !strings.Contains(g.Body["rendered_text"].(string), homeAddress) {
		t.Fatalf("address must be stored and shown to the human: %s", g.Raw)
	}
	evil := "Jl. Penipu No. 9, Bekasi"
	r := call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 145000, address: &evil}), idem())
	if r.Status != 422 || strings.Join(reasonCodes(r.Body), ",") != "DELIVERY_ADDRESS_NOT_ALLOWED" {
		t.Fatalf("redirect must be denied: %d %v", r.Status, reasonCodes(r.Body))
	}
	// Same address, different spacing and case: allowed.
	loose := "  jl. melati no. 7,  BANDUNG 40115 (sintetis) "
	r = call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 145000, address: &loose}), idem())
	if r.Status != 201 {
		t.Fatalf("normalized address should match: %d %s", r.Status, r.Raw)
	}
	claims, err := signing.ParseToken(r.Body["authorization_token"].(string), map[string]signing.Key{e.svc.Keys.Token.ID: e.svc.Keys.Token})
	want := sha256.Sum256([]byte(domain.NormalizeAddress(homeAddress)))
	if err != nil || !bytes.Equal(claims.DeliveryAddressSHA256, want[:]) {
		t.Fatalf("token must bind the address hash: %v", err)
	}
	if p := call(t, ts, "POST", "/v1/mandates/preview", e.api["issuer"], draft(e, func(d map[string]any) { d["delivery_address"] = "" }), nil); p.Status != 422 {
		t.Fatalf("draft without address must be rejected, got %d", p.Status)
	}
}

func TestAdminResetDemo(t *testing.T) {
	e := setup(t)
	e.api["admin"] = "k-admin"
	ts := e.server() // ResetDemo not configured: endpoint disabled
	issue(t, e, ts, nil)
	if r := call(t, ts, "POST", "/v1/admin/reset-demo", e.api["admin"], map[string]any{}, nil); r.Status != 404 {
		t.Fatalf("reset must be disabled by default, got %d", r.Status)
	}
	srv := &httpapi.Server{Svc: e.svc, APIKeys: e.api, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ResetDemo: e.st.ResetDemo,
		Keys: func(context.Context) ([]httpapi.PublicKey, error) { return nil, nil }}
	ts2 := httptest.NewServer(srv.Handler())
	defer ts2.Close()
	if r := call(t, ts2, "POST", "/v1/admin/reset-demo", e.api["issuer"], map[string]any{}, nil); r.Status != 403 {
		t.Fatalf("non-admin key must be refused, got %d", r.Status)
	}
	if r := call(t, ts2, "POST", "/v1/admin/reset-demo", e.api["admin"], map[string]any{}, nil); r.Status != 200 {
		t.Fatalf("admin reset: %d %s", r.Status, r.Raw)
	}
	if v := call(t, ts2, "GET", "/v1/audit/verify", e.api["reader"], nil, nil); v.Body["entries_checked"].(float64) != 0 || v.Body["valid"] != true {
		t.Fatalf("after reset the chain must be empty and valid: %s", v.Raw)
	}
}

// Serverless pools are small. Concurrent duplicates must not deadlock by holding every connection
// while the first request needs one more (regression test for a pool-exhaustion deadlock).
func TestTinyPoolNoDeadlock(t *testing.T) {
	e := setup(t)
	small, err := store.OpenWith(context.Background(), e.url, store.Options{MaxConns: 2, SimpleProtocol: os.Getenv("DB_SIMPLE_PROTOCOL") == "1"})
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	e.svc = app.NewService(small, e.svc.Keys, e.clock, testLog())
	ts := e.server()
	d := draft(e, nil)
	p := call(t, ts, "POST", "/v1/mandates/preview", e.api["issuer"], d, nil)
	body := map[string]any{"draft": d, "rendered_text_sha256": p.Body["rendered_text_sha256"], "confirmed_at": e.clock.Now()}
	key := map[string]string{"Idempotency-Key": "tiny-pool-key-000001"}
	done := make(chan struct{})
	ids := make(chan any, 10)
	go func() {
		var wg sync.WaitGroup
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ids <- call(t, ts, "POST", "/v1/mandates", e.api["issuer"], body, key).Body["id"]
			}()
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("deadlock: concurrent mandate issues with a 2-connection pool did not finish")
	}
	close(ids)
	first := <-ids
	for id := range ids {
		if id != first || id == nil {
			t.Fatalf("duplicates must return the same mandate: %v vs %v", first, id)
		}
	}
	mid := first.(string)
	var allow atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if call(t, ts, "POST", "/v1/authorizations", e.api["agent"], authBody(authArgs{mandate: mid, key: e.agentK, amount: 1000}), idem()).Status == 201 {
				allow.Add(1)
			}
		}()
	}
	wg.Wait()
	if allow.Load() != 1 {
		t.Fatalf("single-use mandate with a tiny pool: %d allows", allow.Load())
	}
}
