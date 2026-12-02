package rail

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrKeyReused means an Idempotency-Key was reused with a different body.
var ErrKeyReused = errors.New("idempotency key reused with a different body")

// Store holds the rail's state.
type Store interface {
	// Idempotent runs fn once per key and returns the stored response for later identical requests.
	// Concurrent duplicates wait for the first and get the same response.
	Idempotent(ctx context.Context, key string, bodyHash [32]byte, fn func(context.Context) Response) (Response, bool, error)
	// MarkTokenUsed returns true the first time an authorization is used.
	MarkTokenUsed(ctx context.Context, authorizationID string) (bool, error)
	RecordPayment(ctx context.Context, p Payment) error
	Payments(ctx context.Context, limit int) ([]Payment, error)
	Reset(ctx context.Context) error
}

// ---------- memory (long-running server, tests) ----------

const maxMemEntries = 10_000

type memEntry struct {
	hash [32]byte
	done chan struct{}
	resp Response
}

// MemoryStore keeps state in process memory.
type MemoryStore struct {
	mu       sync.Mutex
	entries  map[string]*memEntry
	order    []string
	used     map[string]bool
	payments []Payment
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{entries: map[string]*memEntry{}, used: map[string]bool{}}
}

// Idempotent implements Store.
func (s *MemoryStore) Idempotent(ctx context.Context, key string, h [32]byte, fn func(context.Context) Response) (Response, bool, error) {
	s.mu.Lock()
	e, seen := s.entries[key]
	if !seen {
		e = &memEntry{hash: h, done: make(chan struct{})}
		s.entries[key] = e
		s.order = append(s.order, key)
		if len(s.order) > maxMemEntries {
			delete(s.entries, s.order[0])
			s.order = s.order[1:]
		}
	}
	s.mu.Unlock()
	if seen {
		if e.hash != h {
			return Response{}, false, ErrKeyReused
		}
		select {
		case <-e.done:
			return e.resp, true, nil
		case <-ctx.Done():
			return Response{}, false, ctx.Err()
		}
	}
	e.resp = fn(ctx)
	close(e.done)
	return e.resp, false, nil
}

// MarkTokenUsed implements Store.
func (s *MemoryStore) MarkTokenUsed(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[id] {
		return false, nil
	}
	s.used[id] = true
	return true, nil
}

// RecordPayment implements Store.
func (s *MemoryStore) RecordPayment(_ context.Context, p Payment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payments = append(s.payments, p)
	if len(s.payments) > 200 {
		s.payments = s.payments[len(s.payments)-200:]
	}
	return nil
}

// Payments implements Store.
func (s *MemoryStore) Payments(_ context.Context, limit int) ([]Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Payment{}, s.payments...)
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// Reset implements Store.
func (s *MemoryStore) Reset(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries, s.order, s.used, s.payments = map[string]*memEntry{}, nil, map[string]bool{}, nil
	return nil
}

// ---------- Postgres (serverless: state must survive between invocations) ----------

// PgStore keeps state in the "rail" schema, separate from KARINA's tables.
type PgStore struct{ Pool *pgxpool.Pool }

// EnsureSchema creates the rail schema idempotently (safe with concurrent cold starts).
func (s *PgStore) EnsureSchema(ctx context.Context) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(727275)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			CREATE SCHEMA IF NOT EXISTS rail;
			CREATE TABLE IF NOT EXISTS rail.idempotency (
				key text PRIMARY KEY, body_hash bytea NOT NULL, status int, body text,
				claimed_at timestamptz NOT NULL DEFAULT now(), created_at timestamptz NOT NULL DEFAULT now());
			ALTER TABLE rail.idempotency ADD COLUMN IF NOT EXISTS claimed_at timestamptz NOT NULL DEFAULT now();
			CREATE TABLE IF NOT EXISTS rail.used_token (
				authorization_id text PRIMARY KEY, used_at timestamptz NOT NULL DEFAULT now());
			CREATE TABLE IF NOT EXISTS rail.payment (
				id bigserial PRIMARY KEY, data jsonb NOT NULL, created_at timestamptz NOT NULL DEFAULT now());`)
		return err
	})
}

// Idempotency timing for the Postgres store.
const (
	claimTTL  = 60 * time.Second // a claim older than this (crashed request) can be taken over
	waitMax   = 20 * time.Second // how long a duplicate waits for the first request's response
	pollEvery = 50 * time.Millisecond
)

// ErrInProgress means the original request is still running; retry with the same key.
var ErrInProgress = errors.New("original request still in progress")

// Idempotent claims the key with a committed insert, runs fn, then stores the response.
// Duplicates poll for the stored response instead of holding a connection, so concurrent
// duplicates cannot exhaust the pool (a deadlock seen with a lock-holding design). A claim
// older than claimTTL is taken over; single-use tokens still prevent a second settlement.
func (s *PgStore) Idempotent(ctx context.Context, key string, h [32]byte, fn func(context.Context) Response) (Response, bool, error) {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO rail.idempotency(key, body_hash) VALUES ($1,$2) ON CONFLICT (key) DO NOTHING`, key, h[:])
	if err != nil {
		return Response{}, false, err
	}
	if tag.RowsAffected() == 1 {
		return s.runAndStore(ctx, key, fn)
	}
	deadline := time.Now().Add(waitMax)
	for {
		var hash []byte
		var status *int
		var body *string
		var stale bool
		if err := s.Pool.QueryRow(ctx, `SELECT body_hash, status, body, claimed_at < now() - make_interval(secs => $2)
			FROM rail.idempotency WHERE key=$1`, key, claimTTL.Seconds()).Scan(&hash, &status, &body, &stale); err != nil {
			return Response{}, false, err
		}
		if string(hash) != string(h[:]) {
			return Response{}, false, ErrKeyReused
		}
		if status != nil && body != nil {
			return Response{Status: *status, Body: []byte(*body)}, true, nil
		}
		if stale {
			tag, err := s.Pool.Exec(ctx, `UPDATE rail.idempotency SET claimed_at = now()
				WHERE key=$1 AND status IS NULL AND claimed_at < now() - make_interval(secs => $2)`, key, claimTTL.Seconds())
			if err != nil {
				return Response{}, false, err
			}
			if tag.RowsAffected() == 1 {
				return s.runAndStore(ctx, key, fn)
			}
		}
		if time.Now().After(deadline) {
			return Response{}, false, ErrInProgress
		}
		select {
		case <-ctx.Done():
			return Response{}, false, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

func (s *PgStore) runAndStore(ctx context.Context, key string, fn func(context.Context) Response) (Response, bool, error) {
	out := fn(ctx)
	_, err := s.Pool.Exec(ctx, `UPDATE rail.idempotency SET status=$2, body=$3 WHERE key=$1`, key, out.Status, string(out.Body))
	return out, false, err
}

// MarkTokenUsed implements Store.
func (s *PgStore) MarkTokenUsed(ctx context.Context, id string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO rail.used_token(authorization_id) VALUES ($1) ON CONFLICT DO NOTHING`, id)
	return tag.RowsAffected() == 1, err
}

// RecordPayment implements Store.
func (s *PgStore) RecordPayment(ctx context.Context, p Payment) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO rail.payment(data) VALUES ($1)`, string(b))
	return err
}

// Payments implements Store (oldest first, like the memory store).
func (s *PgStore) Payments(ctx context.Context, limit int) ([]Payment, error) {
	rows, err := s.Pool.Query(ctx, `SELECT data FROM (SELECT id, data FROM rail.payment ORDER BY id DESC LIMIT $1) t ORDER BY id`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Payment{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var p Payment
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Reset implements Store.
func (s *PgStore) Reset(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, `TRUNCATE rail.idempotency, rail.used_token, rail.payment`)
	return err
}
