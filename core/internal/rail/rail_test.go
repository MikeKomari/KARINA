package rail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/signing"
)

// stores returns the stores to test: always memory; Postgres when a test database is reachable.
func stores(t *testing.T) map[string]func() Store {
	out := map[string]func() Store{"memory": func() Store { return NewMemoryStore() }}
	url := os.Getenv("KARINA_TEST_DATABASE_URL")
	explicit := url != ""
	if !explicit {
		url = "postgres://postgres@localhost:5433/karina_test?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err == nil {
		if os.Getenv("DB_SIMPLE_PROTOCOL") == "1" {
			cfg.ConnConfig.DefaultQueryExecMode = 4 // pgx.QueryExecModeSimpleProtocol
		}
		var pool *pgxpool.Pool
		if pool, err = pgxpool.NewWithConfig(context.Background(), cfg); err == nil {
			err = pool.Ping(context.Background())
		}
		if err == nil {
			t.Cleanup(pool.Close)
			out["postgres"] = func() Store {
				s := &PgStore{Pool: pool}
				if err := s.EnsureSchema(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := s.Reset(context.Background()); err != nil {
					t.Fatal(err)
				}
				return s
			}
		}
	}
	if err != nil && explicit {
		t.Fatalf("test database unreachable: %v", err)
	}
	return out
}

func newRail(t *testing.T, st Store, allowUnguarded bool) (*Rail, signing.Key, *atomic.Int32) {
	t.Helper()
	tokKey, _ := signing.FromSeed("authorization_token", bytes.Repeat([]byte{1}, 32))
	railKey, _ := signing.FromSeed("rail", bytes.Repeat([]byte{2}, 32))
	var reports atomic.Int32
	karina := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"key_id": tokKey.ID,
				"purpose": "authorization_token", "public_key": base64.StdEncoding.EncodeToString(tokKey.Public)}}})
		case r.Method == "POST" && r.Header.Get("X-Api-Key") == "rail-key":
			reports.Add(1)
			w.WriteHeader(201)
		default:
			w.WriteHeader(401)
		}
	}))
	t.Cleanup(karina.Close)
	return &Rail{KarinaURL: karina.URL, RailAPIKey: "rail-key", RailKey: railKey, AllowUnguarded: allowUnguarded,
		HTTP: karina.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, Store: st}, tokKey, &reports
}

func payKey(t *testing.T, ts *httptest.Server, body map[string]any, key string) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", ts.URL+"/pay", bytes.NewReader(raw))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out["simulated"] != true {
		t.Fatalf("every response must be flagged simulated: %v", out)
	}
	return res.StatusCode, out
}

func pay(t *testing.T, ts *httptest.Server, body map[string]any) (int, map[string]any) {
	return payKey(t, ts, body, "test-"+uuid.NewString())
}

func TestPayWithToken(t *testing.T) {
	for name, mk := range stores(t) {
		t.Run(name, func(t *testing.T) {
			rl, tokKey, reports := newRail(t, mk(), false)
			ts := httptest.NewServer(rl.Handler(""))
			defer ts.Close()
			claims := canonical.TokenClaims{AuthorizationID: uuid.New(), MandateID: uuid.New(), MerchantQRISNMID: "NMID-A",
				AmountIDR: 145000, ExpiresAt: time.Now().Add(time.Minute)}
			tok := signing.EncodeToken(claims, tokKey)
			cases := []struct {
				name string
				body map[string]any
				want int
				code string
			}{
				{"missing token", map[string]any{"merchant_qris_nmid": "NMID-A", "amount_idr": 145000}, 403, "TOKEN_MISSING"},
				{"unguarded not allowed", map[string]any{"merchant_qris_nmid": "NMID-A", "amount_idr": 145000, "unguarded": true}, 403, "TOKEN_MISSING"},
				{"amount mismatch", map[string]any{"authorization_token": tok, "merchant_qris_nmid": "NMID-A", "amount_idr": 5000000}, 403, "AMOUNT_MISMATCH"},
				{"payee mismatch", map[string]any{"authorization_token": tok, "merchant_qris_nmid": "NMID-EVIL", "amount_idr": 145000}, 403, "PAYEE_MISMATCH"},
				{"forged token", map[string]any{"authorization_token": tok + "x", "merchant_qris_nmid": "NMID-A", "amount_idr": 145000}, 403, "TOKEN_INVALID"},
				{"bad request", map[string]any{"amount_idr": 1}, 400, "BAD_REQUEST"},
				{"valid", map[string]any{"authorization_token": tok, "merchant_qris_nmid": "NMID-A", "amount_idr": 145000}, 201, ""},
				{"reuse", map[string]any{"authorization_token": tok, "merchant_qris_nmid": "NMID-A", "amount_idr": 145000}, 409, "TOKEN_ALREADY_USED"},
			}
			for _, c := range cases {
				st, out := pay(t, ts, c.body)
				if st != c.want || (c.code != "" && out["error_code"] != c.code) {
					t.Errorf("%s: got %d %v", c.name, st, out)
				}
				if c.name == "valid" && (out["karina_recorded"] != true || out["authorization_id"] != claims.AuthorizationID.String()) {
					t.Errorf("valid payment not reported: %v", out)
				}
			}
			if reports.Load() != 1 {
				t.Fatalf("expected exactly one settlement report, got %d", reports.Load())
			}
			expired := claims
			expired.AuthorizationID, expired.ExpiresAt = uuid.New(), time.Now().Add(-time.Second)
			if st, out := pay(t, ts, map[string]any{"authorization_token": signing.EncodeToken(expired, tokKey),
				"merchant_qris_nmid": "NMID-A", "amount_idr": 145000}); st != 403 || out["error_code"] != "TOKEN_EXPIRED" {
				t.Errorf("expired: %d %v", st, out)
			}
		})
	}
}

func TestPayIdempotency(t *testing.T) {
	for name, mk := range stores(t) {
		t.Run(name, func(t *testing.T) {
			rl, tokKey, reports := newRail(t, mk(), false)
			ts := httptest.NewServer(rl.Handler(""))
			defer ts.Close()
			claims := canonical.TokenClaims{AuthorizationID: uuid.New(), MandateID: uuid.New(), MerchantQRISNMID: "NMID-A",
				AmountIDR: 145000, ExpiresAt: time.Now().Add(time.Minute)}
			body := map[string]any{"authorization_token": signing.EncodeToken(claims, tokKey), "merchant_qris_nmid": "NMID-A", "amount_idr": 145000}
			st1, out1 := payKey(t, ts, body, "retry-key-000000001")
			st2, out2 := payKey(t, ts, body, "retry-key-000000001")
			if st1 != 201 || st2 != 201 || out1["rail_ref"] != out2["rail_ref"] {
				t.Fatalf("retry must replay the original receipt: %d %v / %d %v", st1, out1["rail_ref"], st2, out2["rail_ref"])
			}
			if reports.Load() != 1 {
				t.Fatalf("a replay must not settle twice, reports=%d", reports.Load())
			}
			if st, out := payKey(t, ts, body, "other-key-000000001"); st != 409 || out["error_code"] != "TOKEN_ALREADY_USED" {
				t.Fatalf("new key, same token: %d %v", st, out)
			}
			changed := map[string]any{"authorization_token": body["authorization_token"], "merchant_qris_nmid": "NMID-A", "amount_idr": 1}
			if st, out := payKey(t, ts, changed, "retry-key-000000001"); st != 400 || out["error_code"] != "IDEMPOTENCY_KEY_REUSED" {
				t.Fatalf("same key, different body: %d %v", st, out)
			}
			if st, out := payKey(t, ts, body, ""); st != 400 || out["error_code"] != "IDEMPOTENCY_KEY_REQUIRED" {
				t.Fatalf("missing key: %d %v", st, out)
			}
			claims.AuthorizationID = uuid.New()
			body["authorization_token"] = signing.EncodeToken(claims, tokKey)
			refs := make(chan any, 10)
			var wg sync.WaitGroup
			for i := 0; i < 10; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, out := payKey(t, ts, body, "concurrent-key-000001")
					refs <- out["rail_ref"]
				}()
			}
			wg.Wait()
			close(refs)
			first := <-refs
			for r := range refs {
				if r != first || r == nil {
					t.Fatalf("concurrent duplicates got different receipts: %v vs %v", first, r)
				}
			}
			if reports.Load() != 2 {
				t.Fatalf("expected 2 settlements total, got %d", reports.Load())
			}
		})
	}
}

func TestUnguardedDemoModeAndAdminRoutes(t *testing.T) {
	for name, mk := range stores(t) {
		t.Run(name, func(t *testing.T) {
			rl, _, reports := newRail(t, mk(), true)
			ts := httptest.NewServer(rl.Handler("/qris"))
			defer ts.Close()
			raw, _ := json.Marshal(map[string]any{"merchant_qris_nmid": "NMID-EVIL", "amount_idr": 5000000, "unguarded": true})
			req, _ := http.NewRequest("POST", ts.URL+"/qris/pay", bytes.NewReader(raw))
			req.Header.Set("Idempotency-Key", "unguarded-key-00001")
			res, err := http.DefaultClient.Do(req)
			if err != nil || res.StatusCode != 201 {
				t.Fatalf("unguarded under /qris prefix: %v %v", err, res)
			}
			_ = res.Body.Close()
			if reports.Load() != 0 {
				t.Fatal("unguarded payments must not be reported as KARINA settlements")
			}
			res, _ = http.Get(ts.URL + "/qris/payments")
			var p struct{ Items []Payment }
			_ = json.NewDecoder(res.Body).Decode(&p)
			_ = res.Body.Close()
			if len(p.Items) != 1 || !p.Items[0].Unguarded {
				t.Fatalf("payments: %+v", p.Items)
			}
			for _, path := range []string{"/qris/healthz"} {
				if r, err := http.Get(ts.URL + path); err != nil || r.StatusCode != 200 {
					t.Fatalf("%s: %v", path, err)
				}
			}
			if r, err := http.Post(ts.URL+"/qris/reset", "application/json", nil); err != nil || r.StatusCode != 200 {
				t.Fatal("reset")
			}
			if items, _ := rl.Store.Payments(context.Background(), 10); len(items) != 0 {
				t.Fatal("reset must clear payments")
			}
		})
	}
}
