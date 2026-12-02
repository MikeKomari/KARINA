package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/canonical"
)

func hexs(b []byte) string { return hex.EncodeToString(b) }

// AuditEntryView mirrors AuditEntry.
type AuditEntryView struct {
	Seq              int64           `json:"seq"`
	EventType        string          `json:"event_type"`
	SubjectID        uuid.UUID       `json:"subject_id"`
	CorrelationID    string          `json:"correlation_id"`
	Payload          json.RawMessage `json:"payload"`
	PayloadCanonical string          `json:"payload_canonical"`
	PayloadHash      string          `json:"payload_hash"`
	PrevHash         string          `json:"prev_hash"`
	EntryHash        string          `json:"entry_hash"`
	CreatedAt        time.Time       `json:"created_at"`
}

// AuditPageView mirrors AuditPage.
type AuditPageView struct {
	Items        []AuditEntryView `json:"items"`
	NextAfterSeq *int64           `json:"next_after_seq"`
	HeadSeq      int64            `json:"head_seq"`
}

// ListAudit pages through the chain in seq order.
func (s *Service) ListAudit(ctx context.Context, afterSeq int64, limit int, eventType, corr string) (AuditPageView, error) {
	es, err := s.Repo.ListAudit(ctx, afterSeq, limit, eventType, corr)
	if err != nil {
		return AuditPageView{}, err
	}
	head, err := s.Repo.AuditHeadSeq(ctx)
	if err != nil {
		return AuditPageView{}, err
	}
	out := AuditPageView{Items: make([]AuditEntryView, 0, len(es)), HeadSeq: head}
	for _, e := range es {
		payload := json.RawMessage(e.PayloadCanonical)
		if !json.Valid(payload) { // tampered rows may hold non-JSON bytes; still show them
			payload, _ = json.Marshal(map[string]string{"_raw_hex": hexs(e.PayloadCanonical)})
		}
		out.Items = append(out.Items, AuditEntryView{Seq: e.Seq, EventType: e.EventType, SubjectID: e.SubjectID,
			CorrelationID: e.CorrelationID, Payload: payload, PayloadCanonical: b64.EncodeToString(e.PayloadCanonical),
			PayloadHash: hexs(e.PayloadHash), PrevHash: hexs(e.PrevHash), EntryHash: hexs(e.EntryHash), CreatedAt: e.CreatedAt})
	}
	if len(es) == limit {
		n := es[len(es)-1].Seq
		out.NextAfterSeq = &n
	}
	return out, nil
}

// VerifyView mirrors AuditVerifyResult.
type VerifyView struct {
	Valid            bool            `json:"valid"`
	CheckedFromSeq   int64           `json:"checked_from_seq"`
	CheckedToSeq     int64           `json:"checked_to_seq"`
	EntriesChecked   int64           `json:"entries_checked"`
	FirstBroken      *BreakView      `json:"first_broken"`
	LatestCheckpoint *CheckpointView `json:"latest_checkpoint"`
	VerifiedAt       time.Time       `json:"verified_at"`
}

// BreakView mirrors AuditVerifyResult.first_broken.
type BreakView struct {
	Seq      int64  `json:"seq"`
	Failure  string `json:"failure"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// CheckpointView mirrors AuditVerifyResult.latest_checkpoint.
type CheckpointView struct {
	Seq            int64  `json:"seq"`
	EntryHash      string `json:"entry_hash"`
	SignatureValid bool   `json:"signature_valid"`
}

const verifyPage = 1000

// VerifyAudit recomputes the chain from fromSeq to toSeq (0 = head) and checks the latest checkpoint.
func (s *Service) VerifyAudit(ctx context.Context, fromSeq, toSeq int64) (VerifyView, error) {
	head, err := s.Repo.AuditHeadSeq(ctx)
	if err != nil {
		return VerifyView{}, err
	}
	if toSeq == 0 || toSeq > head {
		toSeq = head
	}
	if fromSeq < 1 {
		fromSeq = 1
	}
	prev := audit.GenesisHash
	if fromSeq > 1 {
		if prev, err = s.Repo.AuditEntryHash(ctx, fromSeq-1); err != nil {
			return VerifyView{}, err
		}
	}
	v := audit.NewVerifier(fromSeq, prev)
	hashes := map[int64][]byte{}
	cp, err := s.Repo.LatestCheckpoint(ctx, toSeq)
	if err != nil {
		return VerifyView{}, err
	}
	for cur := fromSeq; cur <= toSeq && v.Broken == nil; {
		es, err := s.Repo.AuditRange(ctx, cur, toSeq, verifyPage)
		if err != nil {
			return VerifyView{}, err
		}
		if len(es) == 0 {
			v.Check(audit.Entry{Seq: -1}) // forces a seq_gap at cur
			break
		}
		for _, e := range es {
			if cp != nil && e.Seq == cp.Seq {
				hashes[e.Seq] = e.EntryHash
			}
			if !v.Check(e) {
				break
			}
		}
		cur = es[len(es)-1].Seq + 1
	}
	out := VerifyView{Valid: v.Broken == nil, CheckedFromSeq: fromSeq, CheckedToSeq: toSeq,
		EntriesChecked: v.Checked, VerifiedAt: s.Clock.Now()}
	if v.Broken != nil {
		out.FirstBroken = &BreakView{Seq: v.Broken.Seq, Failure: v.Broken.Failure, Expected: v.Broken.Expected, Actual: v.Broken.Actual}
	}
	if cp != nil {
		sigOK := s.Keys.Checkpoint.ID == cp.KeyID && s.Keys.Checkpoint.Verify(canonical.CheckpointBytes(cp.Seq, cp.EntryHash), cp.Signature)
		out.LatestCheckpoint = &CheckpointView{Seq: cp.Seq, EntryHash: hexs(cp.EntryHash), SignatureValid: sigOK}
		if h, seen := hashes[cp.Seq]; out.Valid && (!sigOK || seen && !bytes.Equal(h, cp.EntryHash)) {
			out.Valid = false
			out.FirstBroken = &BreakView{Seq: cp.Seq, Failure: audit.FailCheckpoint, Expected: hexs(cp.EntryHash), Actual: hexs(h)}
		}
	}
	if out.EntriesChecked == 0 && toSeq < fromSeq {
		out.CheckedToSeq = fromSeq - 1
	}
	return out, nil
}
