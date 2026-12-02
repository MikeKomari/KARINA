// Package rail is a SIMULATED QRIS payment rail for the demo. It never moves money; every
// response carries "simulated": true. It verifies KARINA's authorization token offline with
// KARINA's published key, checks payee and amount, enforces single use, signs a receipt and
// reports the settlement back to KARINA. State lives in a Store (memory or Postgres).
package rail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/signing"
)

// Notice is shown on every response.
const Notice = "SIMULASI — tidak ada uang yang berpindah"

// Rail holds configuration and the token-key cache.
type Rail struct {
	KarinaURL      string
	RailAPIKey     string
	RailKey        signing.Key
	AllowUnguarded bool
	HTTP           *http.Client
	Log            *slog.Logger
	Now            func() time.Time
	Store          Store

	mu              sync.Mutex
	tokenKeys       map[string]signing.Key
	lastKeysRefresh time.Time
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

// Response is a status and JSON body, stored for idempotent replay.
type Response struct {
	Status int
	Body   []byte
}

type payReq struct {
	AuthorizationToken string `json:"authorization_token"`
	MerchantNMID       string `json:"merchant_qris_nmid"`
	AmountIDR          int64  `json:"amount_idr"`
	Unguarded          bool   `json:"unguarded"`
}

func jsonResp(status int, v any) Response {
	b, _ := json.Marshal(v)
	return Response{Status: status, Body: b}
}

func reject(status int, code, msg string) Response {
	return jsonResp(status, map[string]any{"simulated": true, "status": "rejected", "error_code": code, "message": msg, "notice": Notice})
}

func randRef() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "SIM-" + hex.EncodeToString(b)
}

// RefreshKeys fetches KARINA's authorization-token public keys.
func (rl *Rail) RefreshKeys(ctx context.Context) error {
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

// pay is the payment logic. It returns the response to send (and to store for replays).
func (rl *Rail) pay(ctx context.Context, raw []byte, corr string) Response {
	var in payReq
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.AmountIDR < 1 || in.MerchantNMID == "" {
		return reject(400, "BAD_REQUEST", "merchant_qris_nmid and amount_idr are required")
	}
	now := rl.Now().UTC()
	p := Payment{Simulated: true, RailRef: randRef(), Status: "settled", AmountIDR: in.AmountIDR,
		MerchantNMID: in.MerchantNMID, SettledAt: now, Notice: Notice, CorrelationID: corr}

	if in.AuthorizationToken == "" {
		if !in.Unguarded || !rl.AllowUnguarded {
			return reject(403, "TOKEN_MISSING", "no KARINA authorization token; payment refused")
		}
		// Demo only: "KARINA off" mode. The rail accepts without any authorization.
		p.Unguarded = true
		p.RailSignature = base64.StdEncoding.EncodeToString(rl.RailKey.Sign(canonical.ReceiptBytes([16]byte{}, p.RailRef, p.Status, p.AmountIDR, p.MerchantNMID, true)))
		rl.record(ctx, p)
		return jsonResp(201, p)
	}

	rl.mu.Lock()
	keys, stale := rl.tokenKeys, time.Since(rl.lastKeysRefresh) > 5*time.Second
	rl.mu.Unlock()
	claims, err := signing.ParseToken(in.AuthorizationToken, keys)
	if err != nil && stale { // cold start or rotated key
		if rerr := rl.RefreshKeys(ctx); rerr == nil {
			rl.mu.Lock()
			keys = rl.tokenKeys
			rl.mu.Unlock()
			claims, err = signing.ParseToken(in.AuthorizationToken, keys)
		}
	}
	switch {
	case err != nil:
		return reject(403, "TOKEN_INVALID", "authorization token signature invalid")
	case !now.Before(claims.ExpiresAt):
		return reject(403, "TOKEN_EXPIRED", "authorization token expired")
	case claims.MerchantQRISNMID != in.MerchantNMID:
		return reject(403, "PAYEE_MISMATCH", "QRIS payee does not match the authorized merchant")
	case claims.AmountIDR != in.AmountIDR:
		return reject(403, "AMOUNT_MISMATCH", "amount does not match the authorized amount")
	}
	authID := claims.AuthorizationID.String()
	first, err := rl.Store.MarkTokenUsed(ctx, authID)
	if err != nil {
		rl.Log.Error("token store failed", "correlation_id", corr, "err", err)
		return reject(503, "RAIL_UNAVAILABLE", "rail storage unavailable; nothing was paid")
	}
	if !first {
		return reject(409, "TOKEN_ALREADY_USED", "authorization token already used")
	}
	p.AuthorizationID = authID
	sig := rl.RailKey.Sign(canonical.ReceiptBytes(claims.AuthorizationID, p.RailRef, p.Status, p.AmountIDR, p.MerchantNMID, true))
	p.RailSignature = base64.StdEncoding.EncodeToString(sig)
	if err := rl.report(ctx, p, corr); err != nil {
		rl.Log.Error("settlement report to KARINA failed", "correlation_id", corr, "err", err)
	} else {
		p.KarinaRecorded = true
	}
	rl.record(ctx, p)
	return jsonResp(201, p)
}

func (rl *Rail) record(ctx context.Context, p Payment) {
	if err := rl.Store.RecordPayment(ctx, p); err != nil {
		rl.Log.Error("record payment failed", "rail_ref", p.RailRef, "err", err)
	}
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

var idemKeyRe = regexp.MustCompile(`^[A-Za-z0-9_\-]{16,128}$`)

func write(w http.ResponseWriter, r Response, replayed bool) {
	w.Header().Set("Content-Type", "application/json")
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.WriteHeader(r.Status)
	_, _ = w.Write(r.Body)
}

// Pay handles POST /pay. Idempotency-Key is required: a retry with the same key and body returns
// the original receipt; the same key with a different body is refused.
func (rl *Rail) Pay(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if !idemKeyRe.MatchString(key) {
		write(w, reject(400, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header required (16-128 chars [A-Za-z0-9_-])"), false)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		write(w, reject(400, "BAD_REQUEST", "unreadable body"), false)
		return
	}
	corr := r.Header.Get("X-Correlation-Id")
	resp, replayed, err := rl.Store.Idempotent(r.Context(), key, sha256.Sum256(raw), func(ctx context.Context) Response {
		return rl.pay(ctx, raw, corr)
	})
	switch {
	case errors.Is(err, ErrKeyReused):
		write(w, reject(400, "IDEMPOTENCY_KEY_REUSED", "Idempotency-Key was used with a different request body"), false)
	case errors.Is(err, ErrInProgress):
		write(w, reject(409, "REQUEST_IN_PROGRESS", "the original request with this Idempotency-Key is still running; retry shortly"), false)
	case err != nil:
		rl.Log.Error("idempotency store failed", "correlation_id", corr, "err", err)
		write(w, reject(503, "RAIL_UNAVAILABLE", "rail storage unavailable; retry with the same Idempotency-Key"), false)
	default:
		write(w, resp, replayed)
	}
}

// Handler routes the rail. prefix is "" when served at the root, e.g. "/qris" behind a router.
func (rl *Rail) Handler(prefix string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+prefix+"/pay", rl.Pay)
	mux.HandleFunc("GET "+prefix+"/payments", func(w http.ResponseWriter, r *http.Request) {
		items, err := rl.Store.Payments(r.Context(), 200)
		if err != nil {
			write(w, reject(503, "RAIL_UNAVAILABLE", "rail storage unavailable"), false)
			return
		}
		write(w, jsonResp(200, map[string]any{"simulated": true, "notice": Notice, "items": items}), false)
	})
	mux.HandleFunc("POST "+prefix+"/reset", func(w http.ResponseWriter, r *http.Request) {
		if err := rl.Store.Reset(r.Context()); err != nil {
			write(w, reject(503, "RAIL_UNAVAILABLE", "rail storage unavailable"), false)
			return
		}
		write(w, jsonResp(200, map[string]any{"simulated": true, "reset": true}), false)
	})
	mux.HandleFunc("GET "+prefix+"/healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, jsonResp(200, map[string]any{"status": "ok", "simulated": true, "allow_unguarded_demo": rl.AllowUnguarded}), false)
	})
	return mux
}
