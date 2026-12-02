package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/domain"
	"github.com/mikekomari/karina/core/internal/signing"
)

// AuthorizeInput is one enforcement call.
type AuthorizeInput struct {
	Request         domain.AuthRequest
	ItemDescription string // display only; never evaluated
	IdempotencyKey  string
	CorrelationID   string
	BodyHash        []byte
}

type decisionAuditPayload struct {
	AuthorizationID uuid.UUID           `json:"authorization_id"`
	MandateID       uuid.UUID           `json:"mandate_id"`
	AgentID         uuid.UUID           `json:"agent_id"`
	MerchantID      uuid.UUID           `json:"merchant_id"`
	Category        domain.Category     `json:"category"`
	AmountIDR       int64               `json:"amount_idr"`
	Decision        string              `json:"decision"`
	Reasons         []domain.ReasonCode `json:"reasons"`
	PolicyVersion   string              `json:"policy_version"`
	TokenID         *uuid.UUID          `json:"token_id,omitempty"`
}

// verifyRequest checks the agent signature with the key the request names, which must belong to the claimed agent.
func (s *Service) verifyRequest(ctx context.Context, r domain.AuthRequest) (bool, error) {
	ag, err := s.Repo.AgentByKeyID(ctx, r.AgentKeyID)
	if err != nil || ag == nil {
		return false, err
	}
	if !ag.Active || ag.ID != r.AgentID {
		return false, nil
	}
	k, err := signing.PublicOnly("agent", ag.PublicKey)
	if err != nil {
		return false, nil
	}
	return k.Verify(canonical.AuthRequestBytes(r), r.AgentSignature), nil
}

// Authorize is the Policy Enforcement Point. One transaction: request, evaluation, atomic quota
// consumption, decision, audit append (ADR-003 §2). Any error before commit = no authorization.
func (s *Service) Authorize(ctx context.Context, in AuthorizeInput) (*Result, error) {
	start := time.Now()
	s.EnsureClockFresh(ctx)
	if !s.Ready() {
		return nil, newErr(503, CodeClockSkew, "clock skew out of bound; failing closed")
	}
	now := s.Clock.Now()
	req := in.Request
	reqSigOK, err := s.verifyRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	var res *Result
	err = s.Repo.InTx(ctx, func(tx Tx) error {
		if r, err := claim(ctx, tx, "authorizations", in.IdempotencyKey, in.BodyHash); err != nil || r != nil {
			res = r
			return err
		}
		reqID := uuid.New()
		replayed, err := tx.InsertAuthRequest(ctx, reqID, req, in.ItemDescription, in.CorrelationID, now)
		if err != nil {
			return err
		}
		m, err := tx.GetMandate(ctx, req.MandateID)
		if err != nil {
			return err
		}
		// Attestation over claims: when the item is in the merchant catalog, evaluate the catalog's
		// merchant and category, not what the agent claimed (THREAT-MODEL T-17).
		eval := req
		if req.CatalogItemID != uuid.Nil {
			item, err := tx.CatalogItem(ctx, req.CatalogItemID)
			if err != nil {
				return err
			}
			if item != nil {
				eval.MerchantID, eval.Category = item.MerchantID, item.Category
			}
		}
		facts := domain.Facts{RequestSignatureValid: reqSigOK, NonceReplayed: replayed}
		if m != nil {
			facts.MandateSignatureValid = s.verifyMandate(m)
		}
		reasons := domain.Evaluate(m, eval, facts, now)

		var quota *QuotaView
		if len(reasons) == 0 {
			ok, uses, total, err := tx.ConsumeQuota(ctx, m.ID, req.AmountIDR, now)
			if err != nil {
				return err
			}
			if ok {
				quota = &QuotaView{UsesRemaining: max(m.MaxUses-uses, 0), TotalRemainingIDR: max(m.TotalCapIDR-total, 0)}
			} else {
				fresh, err := tx.GetMandate(ctx, m.ID)
				if err != nil {
					return err
				}
				reasons = domain.QuotaReasonsAfterConflict(*fresh, req.AmountIDR, now)
			}
		}

		decisionID := uuid.New()
		status := domain.HTTPStatus(reasons)
		view := DecisionView{AuthorizationID: decisionID, Decision: "DENY", Reasons: ReasonViews(reasons),
			QuotaAfter: quota, DecidedAt: now, PolicyVersion: domain.PolicyVersion, CorrelationID: in.CorrelationID}
		ins := DecisionInsert{ID: decisionID, RequestID: reqID, Outcome: "DENY", HTTPStatus: status, DecidedAt: now,
			AmountIDR: req.AmountIDR, Reasons: reasons}
		if len(reasons) == 0 {
			nmid, err := tx.MerchantNMID(ctx, eval.MerchantID)
			if err != nil {
				return err
			}
			exp := now.Add(TokenTTL)
			tok := signing.EncodeToken(canonical.TokenClaims{AuthorizationID: decisionID, MandateID: m.ID,
				MerchantQRISNMID: nmid, AmountIDR: req.AmountIDR, ExpiresAt: exp,
				DeliveryAddressSHA256: addressHash(req.DeliveryAddress)}, s.Keys.Token)
			view.Decision, view.AuthorizationToken, view.TokenExpiresAt = "ALLOW", &tok, &exp
			ins.Outcome, ins.TokenID, ins.TokenExpiresAt, ins.MerchantQRISNMID = "ALLOW", &decisionID, &exp, nmid
		}
		codes := make([]domain.ReasonCode, len(reasons))
		for i, r := range reasons {
			codes[i] = r.Code
		}
		entry, err := s.appendAudit(ctx, tx, audit.EventAuthorizationDecided, decisionID, in.CorrelationID, decisionAuditPayload{
			AuthorizationID: decisionID, MandateID: req.MandateID, AgentID: req.AgentID, MerchantID: req.MerchantID,
			Category: req.Category, AmountIDR: req.AmountIDR, Decision: view.Decision, Reasons: codes,
			PolicyVersion: domain.PolicyVersion, TokenID: ins.TokenID,
		}, now)
		if err != nil {
			return err
		}
		view.AuditSeq = entry.Seq
		body, err := json.Marshal(view)
		if err != nil {
			return err
		}
		ins.AuditSeq, ins.ResponseBody, ins.LatencyUS = entry.Seq, body, int(time.Since(start).Microseconds())
		if err := tx.InsertDecision(ctx, ins); err != nil {
			return err
		}
		res, err = finish(ctx, tx, "authorizations", in.IdempotencyKey, status, view)
		return err
	})
	return res, err
}

// GetAuthorization returns the stored decision with its settlement, if any.
func (s *Service) GetAuthorization(ctx context.Context, id uuid.UUID) (json.RawMessage, *SettlementView, error) {
	body, st, err := s.Repo.GetDecisionBody(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if body == nil {
		return nil, nil, newErr(404, CodeNotFound, "authorization not found")
	}
	var sv *SettlementView
	if st != nil {
		v := SettlementViewOf(*st)
		sv = &v
	}
	return body, sv, nil
}

// SettlementInput is a rail report.
type SettlementInput struct {
	AuthorizationID uuid.UUID
	RailRef         string
	Status          string
	AmountIDR       int64
	NMID            string
	Simulated       bool
	RailSignature   []byte
	IdempotencyKey  string
	CorrelationID   string
	BodyHash        []byte
}

// ReportSettlement records the rail's (simulated) outcome for an allowed authorization.
func (s *Service) ReportSettlement(ctx context.Context, in SettlementInput) (*Result, error) {
	if !in.Simulated {
		return nil, newErr(422, CodeNotSimulated, "this build accepts simulated settlements only")
	}
	if in.Status != "settled" && in.Status != "failed" {
		return nil, validationErr([]domain.FieldError{{Field: "status", Message: "must be settled or failed"}})
	}
	msg := canonical.ReceiptBytes(in.AuthorizationID, in.RailRef, in.Status, in.AmountIDR, in.NMID, in.Simulated)
	if !s.Keys.Rail.Verify(msg, in.RailSignature) {
		return nil, newErr(422, CodeSettlementMismatch, "rail_signature invalid")
	}
	now := s.Clock.Now()
	var res *Result
	err := s.Repo.InTx(ctx, func(tx Tx) error {
		if r, err := claim(ctx, tx, "settlements", in.IdempotencyKey, in.BodyHash); err != nil || r != nil {
			res = r
			return err
		}
		d, err := tx.GetDecision(ctx, in.AuthorizationID)
		if err != nil {
			return err
		}
		if d == nil {
			return newErr(404, CodeNotFound, "authorization not found")
		}
		if d.Outcome != "ALLOW" {
			return newErr(409, CodeDecisionNotAllow, "authorization was denied; nothing to settle")
		}
		if ex, err := tx.GetSettlementByDecision(ctx, d.ID); err != nil {
			return err
		} else if ex != nil {
			if ex.RailRef == in.RailRef {
				res, err = finish(ctx, tx, "settlements", in.IdempotencyKey, 200, SettlementViewOf(*ex))
				return err
			}
			return newErr(409, CodeSettlementConflict, "a different settlement is already recorded")
		}
		if d.AmountIDR != in.AmountIDR || !bytes.Equal([]byte(d.MerchantQRISNMID), []byte(in.NMID)) {
			return newErr(422, CodeSettlementMismatch, "amount or payee does not match the authorization")
		}
		row := SettlementRow{ID: uuid.New(), AuthorizationID: d.ID, RailRef: in.RailRef, Status: in.Status,
			AmountIDR: in.AmountIDR, NMID: in.NMID, ReportedAt: now}
		e, err := s.appendAudit(ctx, tx, audit.EventSettlementReported, d.ID, in.CorrelationID, struct {
			AuthorizationID uuid.UUID `json:"authorization_id"`
			MandateID       uuid.UUID `json:"mandate_id"`
			RailRef         string    `json:"rail_ref"`
			Status          string    `json:"status"`
			AmountIDR       int64     `json:"amount_idr"`
			NMID            string    `json:"merchant_qris_nmid"`
			Simulated       bool      `json:"simulated"`
		}{d.ID, d.MandateID, in.RailRef, in.Status, in.AmountIDR, in.NMID, true}, now)
		if err != nil {
			return err
		}
		row.AuditSeq = e.Seq
		if err := tx.InsertSettlement(ctx, row, in.RailSignature); err != nil {
			return err
		}
		res, err = finish(ctx, tx, "settlements", in.IdempotencyKey, 201, SettlementViewOf(row))
		return err
	})
	return res, err
}

// InjectionInput is a sentinel report.
type InjectionInput struct {
	Row            InjectionRow
	IdempotencyKey string
	BodyHash       []byte
}

// ReportInjection records an advisory injection event. It never affects decisions.
func (s *Service) ReportInjection(ctx context.Context, in InjectionInput) (*Result, error) {
	now := s.Clock.Now()
	var res *Result
	err := s.Repo.InTx(ctx, func(tx Tx) error {
		if r, err := claim(ctx, tx, "injection_events", in.IdempotencyKey, in.BodyHash); err != nil || r != nil {
			res = r
			return err
		}
		row := in.Row
		row.ID, row.DetectedAt = uuid.New(), now
		e, err := s.appendAudit(ctx, tx, audit.EventInjectionFlagged, row.ID, row.CorrelationID, struct {
			InjectionEventID uuid.UUID  `json:"injection_event_id"`
			MandateID        *uuid.UUID `json:"mandate_id"`
			SourceKind       string     `json:"source_kind"`
			SourceRef        string     `json:"source_ref"`
			PatternIDs       []string   `json:"pattern_ids"`
			ExcerptSHA256    string     `json:"excerpt_sha256"`
			FixtureID        string     `json:"fixture_id,omitempty"`
		}{row.ID, row.MandateID, row.SourceKind, row.SourceRef, row.PatternIDs, hexs(row.ExcerptSHA256), row.FixtureID}, now)
		if err != nil {
			return err
		}
		row.AuditSeq = e.Seq
		if err := tx.InsertInjectionEvent(ctx, row); err != nil {
			return err
		}
		var fx *string
		if row.FixtureID != "" {
			fx = &row.FixtureID
		}
		res, err = finish(ctx, tx, "injection_events", in.IdempotencyKey, 201, InjectionView{
			ID: row.ID, CorrelationID: row.CorrelationID, MandateID: row.MandateID, SourceKind: row.SourceKind,
			SourceRef: row.SourceRef, PatternIDs: row.PatternIDs, Excerpt: row.Excerpt,
			ExcerptSHA256: hexs(row.ExcerptSHA256), FixtureID: fx, DetectedAt: now, AuditSeq: e.Seq})
		return err
	})
	return res, err
}

// addressHash is the SHA-256 of the normalized delivery address, bound into the token so the merchant
// can check the order ships where the human allowed.
func addressHash(a string) []byte {
	h := sha256.Sum256([]byte(domain.NormalizeAddress(a)))
	return h[:]
}
