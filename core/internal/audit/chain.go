// Package audit implements the hash chain (docs/ADR-003 §4) as pure functions.
package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/canonical"
)

// Event types.
const (
	EventMandateIssued        = "MANDATE_ISSUED"
	EventMandateRevoked       = "MANDATE_REVOKED"
	EventAuthorizationDecided = "AUTHORIZATION_DECIDED"
	EventSettlementReported   = "SETTLEMENT_REPORTED"
	EventInjectionFlagged     = "INJECTION_FLAGGED"
)

// GenesisHash is prev_hash for seq 1.
var GenesisHash = make([]byte, 32)

// CheckpointEvery controls how often the head is signed.
const CheckpointEvery = 100

// Entry is one row of the chain.
type Entry struct {
	Seq              int64
	EventType        string
	SubjectID        uuid.UUID
	CorrelationID    string
	PayloadCanonical []byte
	PayloadHash      []byte
	PrevHash         []byte
	EntryHash        []byte
	CreatedAt        time.Time
}

// PayloadHash = SHA-256(payload_canonical).
func PayloadHash(payload []byte) []byte { h := sha256.Sum256(payload); return h[:] }

// Build computes the hashes for the entry that follows (prevSeq, prevHash).
func Build(prevSeq int64, prevHash []byte, eventType string, subject uuid.UUID, correlationID string,
	payload []byte, createdAt time.Time) Entry {
	ph := PayloadHash(payload)
	seq := prevSeq + 1
	createdAt = createdAt.UTC().Truncate(time.Microsecond)
	return Entry{
		Seq: seq, EventType: eventType, SubjectID: subject, CorrelationID: correlationID,
		PayloadCanonical: payload, PayloadHash: ph, PrevHash: append([]byte(nil), prevHash...),
		EntryHash: canonical.AuditEntryHash(seq, prevHash, ph, createdAt), CreatedAt: createdAt,
	}
}

// Failure kinds reported by verification.
const (
	FailPayloadHash = "payload_hash_mismatch"
	FailEntryHash   = "entry_hash_mismatch"
	FailPrevHash    = "prev_hash_mismatch"
	FailSeqGap      = "seq_gap"
	FailCheckpoint  = "checkpoint_mismatch"
)

// Break describes the first broken link.
type Break struct {
	Seq      int64
	Failure  string
	Expected string
	Actual   string
}

// Verifier walks entries in seq order and stops at the first break.
type Verifier struct {
	nextSeq  int64
	prevHash []byte
	Checked  int64
	Broken   *Break
}

// NewVerifier starts verification at fromSeq, given the entry hash of fromSeq-1.
func NewVerifier(fromSeq int64, prevHash []byte) *Verifier {
	return &Verifier{nextSeq: fromSeq, prevHash: prevHash}
}

// Check verifies one entry. Returns false once the chain is broken.
func (v *Verifier) Check(e Entry) bool {
	if v.Broken != nil {
		return false
	}
	fail := func(kind string, exp, act []byte) bool {
		v.Broken = &Break{Seq: e.Seq, Failure: kind, Expected: hex.EncodeToString(exp), Actual: hex.EncodeToString(act)}
		return false
	}
	if e.Seq != v.nextSeq {
		v.Broken = &Break{Seq: v.nextSeq, Failure: FailSeqGap, Expected: i64s(v.nextSeq), Actual: i64s(e.Seq)}
		return false
	}
	if ph := PayloadHash(e.PayloadCanonical); !bytes.Equal(ph, e.PayloadHash) {
		return fail(FailPayloadHash, ph, e.PayloadHash)
	}
	if !bytes.Equal(e.PrevHash, v.prevHash) {
		return fail(FailPrevHash, v.prevHash, e.PrevHash)
	}
	if eh := canonical.AuditEntryHash(e.Seq, e.PrevHash, e.PayloadHash, e.CreatedAt); !bytes.Equal(eh, e.EntryHash) {
		return fail(FailEntryHash, eh, e.EntryHash)
	}
	v.prevHash = e.EntryHash
	v.nextSeq++
	v.Checked++
	return true
}

// LastHash returns the entry hash of the last verified entry.
func (v *Verifier) LastHash() []byte { return v.prevHash }

func i64s(v int64) string { return strconv.FormatInt(v, 10) }
