// Package httpapi exposes the use cases over HTTP per docs/openapi.yaml.
package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/app"
)

// Roles a caller API key can hold.
const (
	RoleIssuer   = "issuer"
	RoleAgent    = "agent"
	RoleRail     = "rail"
	RoleSentinel = "sentinel"
	RoleReader   = "reader"
	RoleAdmin    = "admin"
)

// PublicKey is a published verification key.
type PublicKey struct {
	KeyID     string `json:"key_id"`
	Purpose   string `json:"purpose"`
	Algorithm string `json:"algorithm"`
	PublicKey string `json:"public_key"`
	Status    string `json:"status"`
}

// Server wires handlers.
type Server struct {
	Svc     *app.Service
	APIKeys map[string]string // role -> key
	Keys    func(ctx context.Context) ([]PublicKey, error)
	Log     *slog.Logger
	// ResetDemo, when set, enables POST /v1/admin/reset-demo (admin key). Demo deployments only.
	ResetDemo func(ctx context.Context) error
}

type ctxKey int

const corrKey ctxKey = 1

var corrRe = regexp.MustCompile(`^[A-Za-z0-9_\-.:]{1,128}$`)
var idemRe = regexp.MustCompile(`^[A-Za-z0-9_\-]{16,128}$`)

const maxBody = 64 << 10

// Handler returns the full routed handler with middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	w := func(role string, h func(http.ResponseWriter, *http.Request)) http.Handler {
		return s.auth(role, http.HandlerFunc(h))
	}
	mux.Handle("POST /v1/mandates/preview", w(RoleIssuer, s.previewMandate))
	mux.Handle("POST /v1/mandates", w(RoleIssuer, s.issueMandate))
	mux.Handle("GET /v1/mandates", w(RoleReader, s.listMandates))
	mux.Handle("GET /v1/mandates/{mandate_id}", w(RoleReader, s.getMandate))
	mux.Handle("POST /v1/mandates/{mandate_id}/revoke", w(RoleIssuer, s.revokeMandate))
	mux.Handle("POST /v1/authorizations", w(RoleAgent, s.authorize))
	mux.Handle("GET /v1/authorizations/{authorization_id}", w(RoleReader, s.getAuthorization))
	mux.Handle("POST /v1/authorizations/{authorization_id}/settlements", w(RoleRail, s.reportSettlement))
	mux.Handle("POST /v1/injection-events", w(RoleSentinel, s.reportInjection))
	mux.Handle("GET /v1/audit", w(RoleReader, s.listAudit))
	mux.Handle("GET /v1/audit/verify", w(RoleReader, s.verifyAudit))
	mux.HandleFunc("GET /v1/keys", s.listKeys)
	mux.Handle("POST /v1/admin/reset-demo", w(RoleAdmin, s.resetDemo))
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.problem(w, r, &app.Error{Status: 404, Code: app.CodeNotFound, Detail: "no such route"})
	})
	return s.recoverer(s.correlate(mux))
}

func corr(r *http.Request) string { v, _ := r.Context().Value(corrKey).(string); return v }

// correlate threads X-Correlation-Id and logs every request.
func (s *Server) correlate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := r.Header.Get("X-Correlation-Id")
		if !corrRe.MatchString(c) {
			c = uuid.NewString()
		}
		w.Header().Set("X-Correlation-Id", c)
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		start := time.Now()
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), corrKey, c)))
		s.Log.Info("http", "correlation_id", c, "method", r.Method, "path", r.URL.Path,
			"status", rec.status, "duration_ms", float64(time.Since(start).Microseconds())/1000)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.Log.Error("panic", "value", v, "stack", string(debug.Stack()))
				s.problem(w, r, &app.Error{Status: 500, Code: "INTERNAL", Detail: "internal error; not authorized"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// auth checks X-Api-Key. Reads are allowed for any valid key; writes need the exact role.
func (s *Server) auth(role string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Api-Key")
		matched := ""
		for rl, k := range s.APIKeys {
			if k != "" && subtle.ConstantTimeCompare([]byte(got), []byte(k)) == 1 {
				matched = rl
			}
		}
		if matched == "" {
			s.problem(w, r, &app.Error{Status: 401, Code: "UNAUTHENTICATED", Detail: "missing or unknown X-Api-Key"})
			return
		}
		if matched != role && role != RoleReader {
			s.problem(w, r, &app.Error{Status: 403, Code: "FORBIDDEN", Detail: "role " + matched + " may not call this operation"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type problemBody struct {
	Type          string       `json:"type"`
	Title         string       `json:"title"`
	Status        int          `json:"status"`
	Detail        string       `json:"detail,omitempty"`
	ErrorCode     string       `json:"error_code"`
	CorrelationID string       `json:"correlation_id"`
	FieldErrors   []fieldError `json:"field_errors,omitempty"`
}

type fieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (s *Server) problem(w http.ResponseWriter, r *http.Request, e *app.Error) {
	b := problemBody{Type: "https://karina.local/problems/" + e.Code, Title: http.StatusText(e.Status), Status: e.Status,
		Detail: e.Detail, ErrorCode: e.Code, CorrelationID: corr(r)}
	for _, f := range e.Fields {
		b.FieldErrors = append(b.FieldErrors, fieldError{f.Field, f.Message})
	}
	if e.Status == 503 {
		w.Header().Set("Retry-After", "2")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(b)
}

// fail maps any error to a problem response. Unknown errors are 500 (and for authorizations, "not authorized").
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *app.Error
	if errors.As(err, &ae) {
		s.problem(w, r, ae)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.problem(w, r, &app.Error{Status: 503, Code: app.CodeUnavailable, Detail: "request timed out; not authorized"})
		return
	}
	s.Log.Error("request failed", "correlation_id", corr(r), "err", err)
	s.problem(w, r, &app.Error{Status: 503, Code: app.CodeUnavailable, Detail: "dependency failure; not authorized"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// readBody reads a bounded body and strictly decodes it (unknown fields rejected).
func readBody(r *http.Request, v any) ([]byte, *app.Error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return nil, &app.Error{Status: 400, Code: app.CodeValidation, Detail: "body too large or unreadable"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return nil, &app.Error{Status: 400, Code: app.CodeValidation, Detail: "invalid JSON: " + err.Error()}
	}
	if dec.More() {
		return nil, &app.Error{Status: 400, Code: app.CodeValidation, Detail: "trailing data after JSON body"}
	}
	return raw, nil
}

func idemKey(r *http.Request) (string, *app.Error) {
	k := r.Header.Get("Idempotency-Key")
	if !idemRe.MatchString(k) {
		return "", &app.Error{Status: 400, Code: app.CodeValidation, Detail: "Idempotency-Key header required (16-128 chars [A-Za-z0-9_-])"}
	}
	return k, nil
}

func pathUUID(r *http.Request, name string) (uuid.UUID, *app.Error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, &app.Error{Status: 400, Code: app.CodeValidation, Detail: name + " must be a uuid"}
	}
	return id, nil
}

// resetDemo wipes mandates, decisions and the audit chain. Disabled unless explicitly configured.
func (s *Server) resetDemo(w http.ResponseWriter, r *http.Request) {
	if s.ResetDemo == nil {
		s.problem(w, r, &app.Error{Status: 404, Code: app.CodeNotFound, Detail: "demo reset is disabled"})
		return
	}
	if err := s.ResetDemo(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.Log.Warn("demo reset: transactional data wiped", "correlation_id", corr(r))
	writeJSON(w, 200, map[string]any{"reset": true})
}
