package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mikekomari/karina/core/internal/app"
	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/domain"
)

// Tx implements app.Tx.
type Tx struct{ tx pgx.Tx }

// ClaimIdempotency inserts the key; on conflict it waits for the other transaction and returns its record.
func (t *Tx) ClaimIdempotency(ctx context.Context, scope, key string, reqHash []byte) (*app.StoredResponse, error) {
	tag, err := t.tx.Exec(ctx, `INSERT INTO idempotency_record(scope, idempotency_key, request_sha256) VALUES ($1,$2,$3)
		ON CONFLICT (scope, idempotency_key) DO NOTHING`, scope, key, reqHash)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 1 {
		return nil, nil
	}
	var r app.StoredResponse
	var status *int
	err = t.tx.QueryRow(ctx, `SELECT request_sha256, response_status, response_body FROM idempotency_record
		WHERE scope=$1 AND idempotency_key=$2`, scope, key).Scan(&r.RequestSHA256, &status, &r.Body)
	if status != nil {
		r.Status = *status
	}
	return &r, err
}

// SaveIdempotencyResponse stores the response for later replays.
func (t *Tx) SaveIdempotencyResponse(ctx context.Context, scope, key string, status int, body []byte) error {
	_, err := t.tx.Exec(ctx, `UPDATE idempotency_record SET response_status=$3, response_body=$4
		WHERE scope=$1 AND idempotency_key=$2`, scope, key, status, string(body)) // text, not bytea: works in simple-protocol mode
	return err
}

// GetMandate reads a mandate inside the transaction (no lock).
func (t *Tx) GetMandate(ctx context.Context, id uuid.UUID) (*domain.Mandate, error) {
	return getMandate(ctx, t.tx, id, false)
}

// GetMandateForUpdate reads and row-locks a mandate.
func (t *Tx) GetMandateForUpdate(ctx context.Context, id uuid.UUID) (*domain.Mandate, error) {
	return getMandate(ctx, t.tx, id, true)
}

// InsertMandate stores a signed mandate and its allowlists.
func (t *Tx) InsertMandate(ctx context.Context, m domain.Mandate) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO mandate (id, principal_id, agent_id, amount_cap_idr, total_cap_idr, max_uses,
		valid_from, valid_until, status, nonce, rendered_text, rendered_text_sha256, canonical_bytes, signature,
		public_key_id, issued_at, version, delivery_address) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'active',$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
		m.ID, m.PrincipalID, m.AgentID, m.AmountCapIDR, m.TotalCapIDR, m.MaxUses, m.ValidFrom, m.ValidUntil,
		m.Nonce, m.RenderedText, m.RenderedTextSHA256, m.CanonicalBytes, m.Signature, m.PublicKeyID, m.IssuedAt, m.CanonicalVersion,
		m.DeliveryAddress)
	if err != nil {
		return err
	}
	for _, id := range m.MerchantAllowlist {
		if _, err := t.tx.Exec(ctx, `INSERT INTO mandate_constraint VALUES ($1,'merchant',$2)`, m.ID, id.String()); err != nil {
			return err
		}
	}
	for _, c := range m.CategoryAllowlist {
		if _, err := t.tx.Exec(ctx, `INSERT INTO mandate_constraint VALUES ($1,'category',$2)`, m.ID, string(c)); err != nil {
			return err
		}
	}
	return nil
}

// RevokeMandate marks a mandate revoked.
func (t *Tx) RevokeMandate(ctx context.Context, id uuid.UUID, reason string, now time.Time) error {
	_, err := t.tx.Exec(ctx, `UPDATE mandate SET status='revoked', revoked_at=$2, revoke_reason=$3 WHERE id=$1`, id, now, reason)
	return err
}

// ConsumeQuota is the atomic guard of ADR-003 §2: a conditional UPDATE, never read-then-write.
func (t *Tx) ConsumeQuota(ctx context.Context, id uuid.UUID, amount int64, now time.Time) (bool, int, int64, error) {
	var uses int
	var total int64
	err := t.tx.QueryRow(ctx, `UPDATE mandate
		   SET uses_consumed      = uses_consumed + 1,
		       total_consumed_idr = total_consumed_idr + $2,
		       status = CASE WHEN uses_consumed + 1 = max_uses OR total_consumed_idr + $2 = total_cap_idr
		                     THEN 'exhausted' ELSE status END
		 WHERE id = $1
		   AND status = 'active'
		   AND uses_consumed < max_uses
		   AND total_consumed_idr + $2 <= total_cap_idr
		   AND $3 >= valid_from AND $3 < valid_until
		RETURNING uses_consumed, total_consumed_idr`, id, amount, now).Scan(&uses, &total)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, 0, nil
	}
	return err == nil, uses, total, err
}

// InsertAuthRequest records a request; if the (mandate, nonce) pair exists it records a replay instead.
func (t *Tx) InsertAuthRequest(ctx context.Context, id uuid.UUID, r domain.AuthRequest, itemDesc, corr string, now time.Time) (bool, error) {
	var item *uuid.UUID
	if r.CatalogItemID != uuid.Nil {
		item = &r.CatalogItemID
	}
	args := []any{id, r.MandateID, r.AgentID, r.MerchantID, string(r.Category), r.AmountIDR, r.Currency, item,
		itemDesc, r.RequestNonce, r.AgentKeyID, r.AgentSignature, corr, now, r.DeliveryAddress}
	tag, err := t.tx.Exec(ctx, `INSERT INTO authorization_request (id, mandate_id, agent_id, merchant_id, category,
		amount_idr, currency, catalog_item_id, item_description, request_nonce, agent_key_id, agent_signature,
		correlation_id, received_at, delivery_address) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		ON CONFLICT (mandate_id, request_nonce) WHERE replay_of IS NULL DO NOTHING`, args...)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return false, nil
	}
	var orig uuid.UUID
	if err := t.tx.QueryRow(ctx, `SELECT id FROM authorization_request WHERE mandate_id=$1 AND request_nonce=$2 AND replay_of IS NULL`,
		r.MandateID, r.RequestNonce).Scan(&orig); err != nil {
		return false, err
	}
	_, err = t.tx.Exec(ctx, `INSERT INTO authorization_request (id, mandate_id, agent_id, merchant_id, category,
		amount_idr, currency, catalog_item_id, item_description, request_nonce, agent_key_id, agent_signature,
		correlation_id, received_at, delivery_address, replay_of) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`, append(args, orig)...)
	return true, err
}

// InsertDecision stores a decision and its reasons.
func (t *Tx) InsertDecision(ctx context.Context, d app.DecisionInsert) error {
	var nmid *string
	if d.MerchantQRISNMID != "" {
		nmid = &d.MerchantQRISNMID
	}
	if _, err := t.tx.Exec(ctx, `INSERT INTO authorization_decision (id, authorization_request_id, outcome, http_status,
		policy_version, decided_at, latency_us, token_id, token_expires_at, merchant_qris_nmid, amount_idr, audit_seq, response_body)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, d.ID, d.RequestID, d.Outcome, d.HTTPStatus,
		domain.PolicyVersion, d.DecidedAt, d.LatencyUS, d.TokenID, d.TokenExpiresAt, nmid, d.AmountIDR, d.AuditSeq,
		string(d.ResponseBody)); err != nil {
		return err
	}
	for _, r := range d.Reasons {
		if _, err := t.tx.Exec(ctx, `INSERT INTO decision_reason (decision_id, code, detail, message_id, field, expected, actual)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, d.ID, string(r.Code), r.Detail, r.Code.MessageID(),
			nullStr(r.Field), nullStr(r.Expected), nullStr(r.Actual)); err != nil {
			return err
		}
	}
	return nil
}

func nullStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// GetDecision reads a decision with its mandate id.
func (t *Tx) GetDecision(ctx context.Context, id uuid.UUID) (*app.DecisionRow, error) {
	var d app.DecisionRow
	var nmid *string
	err := t.tx.QueryRow(ctx, `SELECT d.id, r.mandate_id, d.outcome, d.amount_idr, d.merchant_qris_nmid, d.response_body
		FROM authorization_decision d JOIN authorization_request r ON r.id = d.authorization_request_id WHERE d.id=$1`, id).
		Scan(&d.ID, &d.MandateID, &d.Outcome, &d.AmountIDR, &nmid, &d.ResponseBody)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if nmid != nil {
		d.MerchantQRISNMID = *nmid
	}
	return &d, err
}

// CatalogItem returns the catalog's merchant and category for an item.
func (t *Tx) CatalogItem(ctx context.Context, id uuid.UUID) (*app.CatalogItem, error) {
	var c app.CatalogItem
	var cat string
	err := t.tx.QueryRow(ctx, `SELECT merchant_id, category FROM catalog_item WHERE id=$1`, id).Scan(&c.MerchantID, &cat)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	c.Category = domain.Category(cat)
	return &c, err
}

// MerchantNMID returns the QRIS payee id for a merchant.
func (t *Tx) MerchantNMID(ctx context.Context, id uuid.UUID) (string, error) {
	var n string
	err := t.tx.QueryRow(ctx, `SELECT qris_nmid FROM merchant WHERE id=$1`, id).Scan(&n)
	return n, err
}

func getSettlement(ctx context.Context, q querier, decisionID uuid.UUID) (*app.SettlementRow, error) {
	var s app.SettlementRow
	err := q.QueryRow(ctx, `SELECT id, authorization_decision_id, rail_ref, status, amount_idr, merchant_qris_nmid, reported_at, audit_seq
		FROM payment_simulation WHERE authorization_decision_id=$1`, decisionID).
		Scan(&s.ID, &s.AuthorizationID, &s.RailRef, &s.Status, &s.AmountIDR, &s.NMID, &s.ReportedAt, &s.AuditSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	s.ReportedAt = s.ReportedAt.UTC()
	return &s, err
}

// GetSettlementByDecision returns the settlement for a decision, if any.
func (t *Tx) GetSettlementByDecision(ctx context.Context, id uuid.UUID) (*app.SettlementRow, error) {
	return getSettlement(ctx, t.tx, id)
}

// InsertSettlement stores a rail report.
func (t *Tx) InsertSettlement(ctx context.Context, s app.SettlementRow, sig []byte) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO payment_simulation (id, authorization_decision_id, rail_ref, status, amount_idr,
		merchant_qris_nmid, rail_signature, simulated, reported_at, audit_seq) VALUES ($1,$2,$3,$4,$5,$6,$7,true,$8,$9)`,
		s.ID, s.AuthorizationID, s.RailRef, s.Status, s.AmountIDR, s.NMID, sig, s.ReportedAt, s.AuditSeq)
	return err
}

// InsertInjectionEvent stores a sentinel event.
func (t *Tx) InsertInjectionEvent(ctx context.Context, e app.InjectionRow) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO injection_event (id, correlation_id, mandate_id, source_kind, source_ref,
		pattern_ids, excerpt_sha256, excerpt, fixture_id, detected_at, audit_seq) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		e.ID, e.CorrelationID, e.MandateID, e.SourceKind, nullStr(e.SourceRef), e.PatternIDs, e.ExcerptSHA256,
		nullStr(e.Excerpt), nullStr(e.FixtureID), e.DetectedAt, e.AuditSeq)
	return err
}

// AppendAudit locks the single head row, appends the next entry and advances the head.
func (t *Tx) AppendAudit(ctx context.Context, eventType string, subject uuid.UUID, corr string, payload []byte, now time.Time) (audit.Entry, error) {
	var seq int64
	var prev []byte
	if err := t.tx.QueryRow(ctx, `SELECT last_seq, last_entry_hash FROM audit_head WHERE id=1 FOR UPDATE`).Scan(&seq, &prev); err != nil {
		return audit.Entry{}, err
	}
	e := audit.Build(seq, prev, eventType, subject, corr, payload, now)
	if _, err := t.tx.Exec(ctx, `INSERT INTO audit_entry (`+auditCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		e.Seq, e.EventType, e.SubjectID, e.CorrelationID, e.PayloadCanonical, e.PayloadHash, e.PrevHash, e.EntryHash, e.CreatedAt); err != nil {
		return e, err
	}
	_, err := t.tx.Exec(ctx, `UPDATE audit_head SET last_seq=$1, last_entry_hash=$2 WHERE id=1`, e.Seq, e.EntryHash)
	return e, err
}

// InsertCheckpoint stores a signed head.
func (t *Tx) InsertCheckpoint(ctx context.Context, c app.Checkpoint, now time.Time) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO audit_checkpoint VALUES ($1,$2,$3,$4,$5)`, c.Seq, c.EntryHash, c.Signature, c.KeyID, now)
	return err
}
