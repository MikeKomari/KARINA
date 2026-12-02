// Command mockqris is a SIMULATED QRIS rail for the demo. It never moves money.
// Every response carries "simulated": true.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/signing"
)

const notice = "SIMULASI — tidak ada uang yang berpindah"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// Rail holds the mock rail state.
type Rail struct {
	KarinaURL       string
	RailAPIKey      string
	RailKey         signing.Key
	AllowUnguarded  bool
	HTTP            *http.Client
	Log             *slog.Logger
	Now             func() time.Time
	mu              sync.Mutex
	tokenKeys       map[string]signing.Key
	used            map[string]bool
	payments        []Payment
	lastKeysRefresh time.Time
	idem            *IdemStore
}

// Payment is one simulated settlement.
type Payment struct {
	Simulated       bool      `json:"simulated"`
	Unguarded       bool      `json:"unguarded"`
	RailRef         string    `json:"rail_ref"`
	Status          string    `json:"status"`
	AmountIDR       int64     `json:"amount_idr"`
	MerchantNMID    string    `json:"merchant_qris_nmid"`
	AuthorizationID string    `json:"authorization_id,omitempty"`
	RailSignature   string    `json:"rail_signature"`
	KarinaRecorded  bool      `json:"karina_recorded"`
	SettledAt       time.Time `json:"settled_at"`
	Notice          string    `json:"notice"`
	CorrelationID   string    `json:"correlation_id"`
}

type payReq struct {
	AuthorizationToken string `json:"authorization_token"`
	MerchantNMID       string `json:"merchant_qris_nmid"`
	AmountIDR          int64  `json:"amount_idr"`
	Unguarded          bool   `json:"unguarded"`
}

func (rl *Rail) refreshKeys(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", rl.KarinaURL+"/v1/keys", nil)
	resp, err := rl.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Keys []struct {
			KeyID     string `json:"key_id"`
			Purpose   string `json:"purpose"`
			PublicKey string `json:"public_key"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return err
	}
	m := map[string]signing.Key{}
	for _, k := range body.Keys {
		if k.Purpose != "authorization_token" {
			continue
		}
		pub, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil {
			continue
		}
		if key, err := signing.PublicOnly("authorization_token", pub); err == nil && key.ID == k.KeyID {
			m[k.KeyID] = key
		}
	}
	rl.mu.Lock()
	rl.tokenKeys, rl.lastKeysRefresh = m, time.Now()
	rl.mu.Unlock()
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func reject(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"simulated": true, "status": "rejected", "error_code": code, "message": msg, "notice": notice})
}

func randRef() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "SIM-" + hex.EncodeToString(b)
}

// Pay handles POST /pay.
func (rl *Rail) Pay(w http.ResponseWriter, r *http.Request) {
	corr := r.Header.Get("X-Correlation-Id")
	var in payReq
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.AmountIDR < 1 || in.MerchantNMID == "" {
		reject(w, 400, "BAD_REQUEST", "merchant_qris_nmid and amount_idr are required")
		return
	}
	now := rl.Now().UTC()
	p := Payment{Simulated: true, RailRef: randRef(), Status: "settled", AmountIDR: in.AmountIDR,
		MerchantNMID: in.MerchantNMID, SettledAt: now, Notice: notice, CorrelationID: corr}

	if in.AuthorizationToken == "" {
		if !in.Unguarded || !rl.AllowUnguarded {
			reject(w, 403, "TOKEN_MISSING", "no KARINA authorization token; payment refused")
			return
		}
		// Demo only: "KARINA off" mode. The rail accepts without any authorization.
		p.Unguarded = true
		p.RailSignature = base64.StdEncoding.EncodeToString(rl.RailKey.Sign(canonical.ReceiptBytes([16]byte{}, p.RailRef, p.Status, p.AmountIDR, p.MerchantNMID, true)))
		rl.record(p)
		writeJSON(w, 201, p)
		return
	}

	rl.mu.Lock()
	keys := rl.tokenKeys
	rl.mu.Unlock()
	claims, err := signing.ParseToken(in.AuthorizationToken, keys)
	if err != nil && time.Since(rl.lastKeysRefresh) > 5*time.Second { // maybe a rotated key
		if rerr := rl.refreshKeys(r.Context()); rerr == nil {
			rl.mu.Lock()
			keys = rl.tokenKeys
			rl.mu.Unlock()
			claims, err = signing.ParseToken(in.AuthorizationToken, keys)
		}
	}
	switch {
	case err != nil:
		reject(w, 403, "TOKEN_INVALID", "authorization token signature invalid")
		return
	case !now.Before(claims.ExpiresAt):
		reject(w, 403, "TOKEN_EXPIRED", "authorization token expired")
		return
	case claims.MerchantQRISNMID != in.MerchantNMID:
		reject(w, 403, "PAYEE_MISMATCH", "QRIS payee does not match the authorized merchant")
		return
	case claims.AmountIDR != in.AmountIDR:
		reject(w, 403, "AMOUNT_MISMATCH", "amount does not match the authorized amount")
		return
	}
	authID := claims.AuthorizationID.String()
	rl.mu.Lock()
	if rl.used[authID] {
		rl.mu.Unlock()
		reject(w, 409, "TOKEN_ALREADY_USED", "authorization token already used")
		return
	}
	rl.used[authID] = true
	rl.mu.Unlock()

	p.AuthorizationID = authID
	sig := rl.RailKey.Sign(canonical.ReceiptBytes(claims.AuthorizationID, p.RailRef, p.Status, p.AmountIDR, p.MerchantNMID, true))
	p.RailSignature = base64.StdEncoding.EncodeToString(sig)
	if err := rl.report(r.Context(), p, corr); err != nil {
		rl.Log.Error("settlement report to KARINA failed", "correlation_id", corr, "err", err)
	} else {
		p.KarinaRecorded = true
	}
	rl.record(p)
	writeJSON(w, 201, p)
}

func (rl *Rail) record(p Payment) {
	rl.mu.Lock()
	rl.payments = append(rl.payments, p)
	if len(rl.payments) > 200 {
		rl.payments = rl.payments[len(rl.payments)-200:]
	}
	rl.mu.Unlock()
	rl.Log.Info("simulated payment", "correlation_id", p.CorrelationID, "rail_ref", p.RailRef, "amount_idr", p.AmountIDR,
		"unguarded", p.Unguarded, "authorization_id", p.AuthorizationID)
}

// report sends the settlement to KARINA, retrying transient failures. Idempotent on rail_ref.
func (rl *Rail) report(ctx context.Context, p Payment, corr string) error {
	body, _ := json.Marshal(map[string]any{"rail_ref": p.RailRef, "status": p.Status, "amount_idr": p.AmountIDR,
		"merchant_qris_nmid": p.MerchantNMID, "simulated": true, "rail_signature": p.RailSignature})
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, "POST", rl.KarinaURL+"/v1/authorizations/"+p.AuthorizationID+"/settlements", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", rl.RailAPIKey)
		req.Header.Set("Idempotency-Key", "settle-"+p.RailRef)
		if corr != "" {
			req.Header.Set("X-Correlation-Id", corr)
		}
		resp, err := rl.HTTP.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 200 || resp.StatusCode == 201 {
				return nil
			}
			if resp.StatusCode < 500 {
				return fmt.Errorf("KARINA rejected settlement: %d", resp.StatusCode)
			}
			err = fmt.Errorf("KARINA status %d", resp.StatusCode)
		}
		lastErr = err
		time.Sleep(time.Duration(100*(1<<attempt)) * time.Millisecond)
	}
	return lastErr
}

// Handler routes the mock rail.
func (rl *Rail) Handler() http.Handler {
	mux := http.NewServeMux()
	if rl.idem == nil {
		rl.idem = NewIdemStore()
	}
	mux.HandleFunc("POST /pay", rl.idem.Wrap(rl.Pay))
	mux.HandleFunc("GET /payments", func(w http.ResponseWriter, _ *http.Request) {
		rl.mu.Lock()
		out := append([]Payment{}, rl.payments...)
		rl.mu.Unlock()
		writeJSON(w, 200, map[string]any{"simulated": true, "notice": notice, "items": out})
	})
	mux.HandleFunc("POST /reset", func(w http.ResponseWriter, _ *http.Request) {
		rl.mu.Lock()
		rl.used, rl.payments = map[string]bool{}, nil
		rl.mu.Unlock()
		rl.idem.Reset()
		writeJSON(w, 200, map[string]any{"simulated": true, "reset": true})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok", "simulated": true, "allow_unguarded_demo": rl.AllowUnguarded})
	})
	return mux
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "mockqris")
	dir := env("KEYS_DIR", "./keys")
	railKey, err := signing.LoadPrivate(dir, "rail", "rail")
	if err != nil {
		log.Error("load rail key", "err", err)
		os.Exit(1)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "apikeys.json")) //nolint:gosec // operator-configured path
	api := map[string]string{}
	if err == nil {
		err = json.Unmarshal(raw, &api)
	}
	if err != nil {
		log.Error("load api keys", "err", err)
		os.Exit(1)
	}
	rl := &Rail{KarinaURL: env("KARINA_URL", "http://localhost:8080"), RailAPIKey: api["rail"], RailKey: railKey,
		AllowUnguarded: env("ALLOW_UNGUARDED_DEMO", "false") == "true", HTTP: &http.Client{Timeout: 5 * time.Second},
		Log: log, Now: time.Now, tokenKeys: map[string]signing.Key{}, used: map[string]bool{}}
	for i := 0; i < 60; i++ {
		if err = rl.refreshKeys(context.Background()); err == nil {
			break
		}
		log.Warn("waiting for KARINA keys", "err", err)
		time.Sleep(time.Second)
	}
	hs := &http.Server{Addr: env("ADDR", ":8090"), Handler: rl.Handler(), ReadHeaderTimeout: 5 * time.Second}
	log.Info("listening", "addr", hs.Addr, "allow_unguarded_demo", rl.AllowUnguarded)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Error("server", "err", err)
		os.Exit(1)
	}
}
