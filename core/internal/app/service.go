package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/signing"
)

// Keys holds the service's signing keys and the rail's verify key.
type Keys struct {
	Mandate    signing.Key
	Token      signing.Key
	Checkpoint signing.Key
	Rail       signing.Key            // public only
	ByID       map[string]signing.Key // all known mandate keys (rotation)
}

// TokenTTL is how long an authorization token is valid.
const TokenTTL = 5 * time.Minute

// MaxClockSkew is the allowed difference between app and DB clocks (ADR-003 §3).
const MaxClockSkew = 2 * time.Second

// Service implements every use case.
type Service struct {
	Repo  Repo
	Keys  Keys
	Clock Clock
	Log   *slog.Logger

	skewMS    atomic.Int64
	skewOK    atomic.Bool
	lastCheck atomic.Int64 // unix nanos of the last clock check
}

// ClockRecheckEvery bounds how stale the skew measurement may be when a decision is made.
const ClockRecheckEvery = 30 * time.Second

// EnsureClockFresh re-measures skew if the last check is older than ClockRecheckEvery.
// Serverless instances have no background goroutines, so decisions refresh it on demand.
func (s *Service) EnsureClockFresh(ctx context.Context) {
	if time.Since(time.Unix(0, s.lastCheck.Load())) > ClockRecheckEvery {
		s.CheckClock(ctx)
	}
}

// NewService builds a service. Skew starts as OK until the first check runs.
func NewService(repo Repo, keys Keys, clock Clock, log *slog.Logger) *Service {
	s := &Service{Repo: repo, Keys: keys, Clock: clock, Log: log}
	s.skewOK.Store(true)
	return s
}

// CheckClock compares app and DB clocks and records whether skew is within bound.
func (s *Service) CheckClock(ctx context.Context) (skew time.Duration, dbOK bool) {
	s.lastCheck.Store(time.Now().UnixNano())
	dbNow, err := s.Repo.DBNow(ctx)
	if err != nil {
		s.skewOK.Store(false)
		return 0, false
	}
	skew = s.Clock.Now().Sub(dbNow)
	s.skewMS.Store(skew.Milliseconds())
	ok := skew < MaxClockSkew && skew > -MaxClockSkew
	if !ok && s.skewOK.Load() {
		s.Log.Error("clock skew out of bound; refusing decisions", "skew_ms", skew.Milliseconds())
	}
	s.skewOK.Store(ok)
	return skew, true
}

// Ready reports whether decisions may be made.
func (s *Service) Ready() bool { return s.skewOK.Load() }

// SkewMS returns the last measured skew.
func (s *Service) SkewMS() int64 { return s.skewMS.Load() }

func hashHex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// BodyHash hashes a raw request body for idempotency comparison.
func BodyHash(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

// claim handles the idempotency protocol inside a tx. Returns a replayed response when the key was seen.
func claim(ctx context.Context, tx Tx, scope, key string, reqHash []byte) (*Result, error) {
	stored, err := tx.ClaimIdempotency(ctx, scope, key, reqHash)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, nil
	}
	if !bytes.Equal(stored.RequestSHA256, reqHash) {
		return nil, newErr(400, CodeIdempotencyReused, "Idempotency-Key was used with a different request body")
	}
	if stored.Status == 0 { // should not happen: in-flight claims block until commit
		return nil, newErr(503, CodeUnavailable, "original request still in progress")
	}
	st := stored.Status
	if st == 201 {
		st = 200
	}
	return &Result{Status: st, Body: stored.Body, Replayed: true}, nil
}

// Result is a serialized response produced inside a transaction.
type Result struct {
	Status   int
	Body     []byte
	Replayed bool
}

func finish(ctx context.Context, tx Tx, scope, key string, status int, v any) (*Result, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if err := tx.SaveIdempotencyResponse(ctx, scope, key, status, body); err != nil {
		return nil, err
	}
	return &Result{Status: status, Body: body}, nil
}

// appendAudit appends an entry and signs a checkpoint every audit.CheckpointEvery entries.
func (s *Service) appendAudit(ctx context.Context, tx Tx, event string, subject uuid.UUID, corr string, payload any, now time.Time) (audit.Entry, error) {
	b, err := json.Marshal(payload) // struct field order is fixed; bytes are stored and hashed as-is
	if err != nil {
		return audit.Entry{}, err
	}
	e, err := tx.AppendAudit(ctx, event, subject, corr, b, now)
	if err != nil {
		return e, err
	}
	if e.Seq%audit.CheckpointEvery == 0 {
		sig := s.Keys.Checkpoint.Sign(canonical.CheckpointBytes(e.Seq, e.EntryHash))
		err = tx.InsertCheckpoint(ctx, Checkpoint{Seq: e.Seq, EntryHash: e.EntryHash, Signature: sig, KeyID: s.Keys.Checkpoint.ID}, now)
	}
	return e, err
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return b
}
