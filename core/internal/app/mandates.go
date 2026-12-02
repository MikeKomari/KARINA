package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/canonical"
	"github.com/mikekomari/karina/core/internal/domain"
)

// checkRefs validates the draft and that every referenced id exists, then renders the text.
func (s *Service) checkRefs(ctx context.Context, d domain.Draft, now time.Time) (string, error) {
	if errs := d.Validate(now); len(errs) > 0 {
		return "", validationErr(errs)
	}
	ok, err := s.Repo.PrincipalExists(ctx, d.PrincipalID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", newErr(404, CodeNotFound, "principal_id not found")
	}
	ag, err := s.Repo.AgentByID(ctx, d.AgentID)
	if err != nil {
		return "", err
	}
	if ag == nil || !ag.Active {
		return "", newErr(404, CodeNotFound, "agent_id not found or disabled")
	}
	if ag.PrincipalID != d.PrincipalID {
		return "", validationErr([]domain.FieldError{{Field: "agent_id", Message: "agent does not belong to principal"}})
	}
	names, err := s.Repo.MerchantNames(ctx, d.MerchantAllowlist)
	if err != nil {
		return "", err
	}
	for _, m := range d.MerchantAllowlist {
		if _, ok := names[m]; !ok {
			return "", newErr(404, CodeNotFound, "merchant "+m.String()+" not found")
		}
	}
	return domain.RenderMandate(d, domain.Names{Agent: ag.Name, Merchants: names}), nil
}

// PreviewMandate validates a draft and renders the Indonesian text to confirm. No state change.
func (s *Service) PreviewMandate(ctx context.Context, dv DraftView) (PreviewView, error) {
	d := dv.ToDomain().Normalize()
	txt, err := s.checkRefs(ctx, d, s.Clock.Now())
	if err != nil {
		return PreviewView{}, err
	}
	return PreviewView{Draft: draftView(d), RenderedText: txt,
		RenderedTextSHA256: hex.EncodeToString(domain.TextSHA256(txt)), TemplateVersion: domain.TemplateVersion}, nil
}

// IssueInput is the request to sign a confirmed mandate.
type IssueInput struct {
	Draft              DraftView
	RenderedTextSHA256 string
	IdempotencyKey     string
	CorrelationID      string
	BodyHash           []byte
}

type mandateAuditPayload struct {
	MandateID          uuid.UUID         `json:"mandate_id"`
	PrincipalID        uuid.UUID         `json:"principal_id"`
	AgentID            uuid.UUID         `json:"agent_id"`
	MerchantAllowlist  []uuid.UUID       `json:"merchant_allowlist"`
	CategoryAllowlist  []domain.Category `json:"category_allowlist"`
	AmountCapIDR       int64             `json:"amount_cap_idr"`
	TotalCapIDR        int64             `json:"total_cap_idr"`
	MaxUses            int               `json:"max_uses"`
	ValidFrom          time.Time         `json:"valid_from"`
	ValidUntil         time.Time         `json:"valid_until"`
	DeliveryAddress    string            `json:"delivery_address"`
	RenderedTextSHA256 string            `json:"rendered_text_sha256"`
	SignatureSHA256    string            `json:"signature_sha256"`
	PublicKeyID        string            `json:"public_key_id"`
}

// IssueMandate signs and stores a mandate after checking the confirmed text hash.
func (s *Service) IssueMandate(ctx context.Context, in IssueInput) (*Result, error) {
	now := s.Clock.Now()
	d := in.Draft.ToDomain().Normalize()
	// A completed retry is answered from the stored response, even if validation would now differ.
	if stored, err := s.Repo.GetIdempotency(ctx, "mandates", in.IdempotencyKey); err != nil {
		return nil, err
	} else if stored != nil {
		if !bytes.Equal(stored.RequestSHA256, in.BodyHash) {
			return nil, newErr(400, CodeIdempotencyReused, "Idempotency-Key was used with a different request body")
		}
		st := stored.Status
		if st == 201 {
			st = 200
		}
		return &Result{Status: st, Body: stored.Body, Replayed: true}, nil
	}
	// Reference lookups happen BEFORE the transaction: inside it only the transaction's own
	// connection is used, so concurrent duplicates cannot exhaust a small serverless pool.
	txt, err := s.checkRefs(ctx, d, now)
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(domain.TextSHA256(txt)) != in.RenderedTextSHA256 {
		return nil, newErr(409, CodeConfirmationMismatch, "rendered_text_sha256 does not match KARINA's rendering of these fields")
	}
	var res *Result
	err = s.Repo.InTx(ctx, func(tx Tx) error {
		if r, err := claim(ctx, tx, "mandates", in.IdempotencyKey, in.BodyHash); err != nil || r != nil {
			res = r
			return err
		}
		m := domain.Mandate{
			ID: uuid.New(), Draft: d, Nonce: randomBytes(16), PublicKeyID: s.Keys.Mandate.ID,
			RenderedText: txt, RenderedTextSHA256: domain.TextSHA256(txt), IssuedAt: now,
			CanonicalVersion: domain.CanonicalVersion, StoredStatus: domain.StatusActive,
		}
		m.CanonicalBytes = canonical.MandateBytes(m)
		m.Signature = s.Keys.Mandate.Sign(m.CanonicalBytes)
		if err := tx.InsertMandate(ctx, m); err != nil {
			return err
		}
		if _, err := s.appendAudit(ctx, tx, audit.EventMandateIssued, m.ID, in.CorrelationID, mandateAuditPayload{
			MandateID: m.ID, PrincipalID: m.PrincipalID, AgentID: m.AgentID, MerchantAllowlist: m.MerchantAllowlist,
			CategoryAllowlist: m.CategoryAllowlist, AmountCapIDR: m.AmountCapIDR, TotalCapIDR: m.TotalCapIDR,
			MaxUses: m.MaxUses, ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil,
			RenderedTextSHA256: hex.EncodeToString(m.RenderedTextSHA256), SignatureSHA256: hashHex(m.Signature),
			PublicKeyID: m.PublicKeyID, DeliveryAddress: m.DeliveryAddress,
		}, now); err != nil {
			return err
		}
		res, err = finish(ctx, tx, "mandates", in.IdempotencyKey, 201, MandateViewOf(m, now))
		return err
	})
	return res, err
}

// GetMandate reads a mandate with remaining quota and effective status.
func (s *Service) GetMandate(ctx context.Context, id uuid.UUID) (MandateView, error) {
	m, err := s.Repo.GetMandate(ctx, id)
	if err != nil {
		return MandateView{}, err
	}
	if m == nil {
		return MandateView{}, newErr(404, CodeNotFound, "mandate not found")
	}
	return MandateViewOf(*m, s.Clock.Now()), nil
}

// ListMandates lists a principal's mandates, newest first.
func (s *Service) ListMandates(ctx context.Context, principal uuid.UUID, status domain.Status, limit int) ([]MandateView, error) {
	ms, err := s.Repo.ListMandates(ctx, principal, 200)
	if err != nil {
		return nil, err
	}
	now := s.Clock.Now()
	out := []MandateView{}
	for _, m := range ms {
		v := MandateViewOf(m, now)
		if status != "" && v.Status != status {
			continue
		}
		out = append(out, v)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// RevokeInput is a revoke request.
type RevokeInput struct {
	MandateID      uuid.UUID
	Reason         string
	IdempotencyKey string
	CorrelationID  string
	BodyHash       []byte
}

// RevokeMandate revokes a mandate. Idempotent; exhausted mandates return 409.
func (s *Service) RevokeMandate(ctx context.Context, in RevokeInput) (*Result, error) {
	now := s.Clock.Now()
	var res *Result
	err := s.Repo.InTx(ctx, func(tx Tx) error {
		if r, err := claim(ctx, tx, "revoke", in.IdempotencyKey, in.BodyHash); err != nil || r != nil {
			res = r
			return err
		}
		m, err := tx.GetMandateForUpdate(ctx, in.MandateID)
		if err != nil {
			return err
		}
		if m == nil {
			return newErr(404, CodeNotFound, "mandate not found")
		}
		if m.StoredStatus != domain.StatusRevoked {
			if m.EffectiveStatus(now) == domain.StatusExhausted {
				return newErr(409, CodeMandateExhausted, "mandate is exhausted; nothing left to revoke")
			}
			if err := tx.RevokeMandate(ctx, m.ID, in.Reason, now); err != nil {
				return err
			}
			if _, err := s.appendAudit(ctx, tx, audit.EventMandateRevoked, m.ID, in.CorrelationID, struct {
				MandateID uuid.UUID `json:"mandate_id"`
				Reason    string    `json:"reason"`
			}{m.ID, in.Reason}, now); err != nil {
				return err
			}
			m.StoredStatus, m.RevokedAt, m.RevokeReason = domain.StatusRevoked, &now, in.Reason
		}
		res, err = finish(ctx, tx, "revoke", in.IdempotencyKey, 200, MandateViewOf(*m, now))
		return err
	})
	return res, err
}

// verifyMandate re-checks a stored mandate's signature from its columns (detects DB tampering).
func (s *Service) verifyMandate(m *domain.Mandate) bool {
	k, ok := s.Keys.ByID[m.PublicKeyID]
	if !ok {
		return false
	}
	msg := canonical.MandateBytes(*m)
	return bytes.Equal(domain.TextSHA256(m.RenderedText), m.RenderedTextSHA256) && k.Verify(msg, m.Signature)
}
