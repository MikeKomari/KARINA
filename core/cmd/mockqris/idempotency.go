package main

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"regexp"
	"sync"
)

// Idempotency for POST /pay. A retry with the same Idempotency-Key and the same body gets the
// original response (status and body), so a client that lost the response on the network still
// receives its receipt instead of TOKEN_ALREADY_USED. Same key with a different body is refused.

var idemKeyRe = regexp.MustCompile(`^[A-Za-z0-9_\-]{16,128}$`)

const maxIdemEntries = 10_000

type idemEntry struct {
	bodyHash [32]byte
	done     chan struct{} // closed when the first request has finished
	status   int
	header   http.Header
	body     []byte
}

// IdemStore keeps responses in memory (the rail is a mock; a real rail persists them).
type IdemStore struct {
	mu      sync.Mutex
	entries map[string]*idemEntry
	order   []string
}

// NewIdemStore returns an empty store.
func NewIdemStore() *IdemStore { return &IdemStore{entries: map[string]*idemEntry{}} }

// Reset forgets every key (demo reset).
func (s *IdemStore) Reset() {
	s.mu.Lock()
	s.entries, s.order = map[string]*idemEntry{}, nil
	s.mu.Unlock()
}

type captureWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (c *captureWriter) WriteHeader(code int) { c.status = code; c.ResponseWriter.WriteHeader(code) }
func (c *captureWriter) Write(b []byte) (int, error) {
	c.buf.Write(b)
	return c.ResponseWriter.Write(b)
}

// Wrap makes next idempotent on the Idempotency-Key header, which is required.
func (s *IdemStore) Wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if !idemKeyRe.MatchString(key) {
			reject(w, 400, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header required (16-128 chars [A-Za-z0-9_-])")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		if err != nil {
			reject(w, 400, "BAD_REQUEST", "unreadable body")
			return
		}
		hash := sha256.Sum256(raw)

		s.mu.Lock()
		e, seen := s.entries[key]
		if !seen {
			e = &idemEntry{bodyHash: hash, done: make(chan struct{})}
			s.entries[key] = e
			s.order = append(s.order, key)
			if len(s.order) > maxIdemEntries {
				delete(s.entries, s.order[0])
				s.order = s.order[1:]
			}
		}
		s.mu.Unlock()

		if seen {
			if e.bodyHash != hash {
				reject(w, 400, "IDEMPOTENCY_KEY_REUSED", "Idempotency-Key was used with a different request body")
				return
			}
			select {
			case <-e.done:
			case <-r.Context().Done():
				return
			}
			for k, v := range e.header {
				w.Header()[k] = v
			}
			w.Header().Set("Idempotent-Replayed", "true")
			w.WriteHeader(e.status)
			_, _ = w.Write(e.body)
			return
		}

		r.Body = io.NopCloser(bytes.NewReader(raw))
		cw := &captureWriter{ResponseWriter: w, status: 200}
		defer func() {
			e.status, e.header, e.body = cw.status, w.Header().Clone(), cw.buf.Bytes()
			close(e.done)
		}()
		next(cw, r)
	}
}
