package app

import (
	"encoding/base64"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/domain"
)

// Views are the JSON response models defined in docs/openapi.yaml (snake_case).

// DraftView mirrors MandateDraft.
type DraftView struct {
	PrincipalID       uuid.UUID         `json:"principal_id"`
	AgentID           uuid.UUID         `json:"agent_id"`
	MerchantAllowlist []uuid.UUID       `json:"merchant_allowlist"`
	CategoryAllowlist []domain.Category `json:"category_allowlist"`
	AmountCapIDR      int64             `json:"amount_cap_idr"`
	TotalCapIDR       int64             `json:"total_cap_idr"`
	MaxUses           int               `json:"max_uses"`
	ValidFrom         time.Time         `json:"valid_from"`
	ValidUntil        time.Time         `json:"valid_until"`
	DeliveryAddress   string            `json:"delivery_address"`
}

// ToDomain converts a draft view.
func (v DraftView) ToDomain() domain.Draft {
	return domain.Draft{PrincipalID: v.PrincipalID, AgentID: v.AgentID, MerchantAllowlist: v.MerchantAllowlist,
		CategoryAllowlist: v.CategoryAllowlist, AmountCapIDR: v.AmountCapIDR, TotalCapIDR: v.TotalCapIDR,
		MaxUses: v.MaxUses, ValidFrom: v.ValidFrom, ValidUntil: v.ValidUntil, DeliveryAddress: v.DeliveryAddress}
}

func draftView(d domain.Draft) DraftView {
	return DraftView{PrincipalID: d.PrincipalID, AgentID: d.AgentID, MerchantAllowlist: nonNilU(d.MerchantAllowlist),
		CategoryAllowlist: nonNilC(d.CategoryAllowlist), AmountCapIDR: d.AmountCapIDR, TotalCapIDR: d.TotalCapIDR,
		MaxUses: d.MaxUses, ValidFrom: d.ValidFrom, ValidUntil: d.ValidUntil, DeliveryAddress: d.DeliveryAddress}
}

// PreviewView mirrors MandatePreview.
type PreviewView struct {
	Draft              DraftView `json:"draft"`
	RenderedText       string    `json:"rendered_text"`
	RenderedTextSHA256 string    `json:"rendered_text_sha256"`
	TemplateVersion    string    `json:"template_version"`
}

// MandateView mirrors Mandate.
type MandateView struct {
	ID                uuid.UUID         `json:"id"`
	PrincipalID       uuid.UUID         `json:"principal_id"`
	AgentID           uuid.UUID         `json:"agent_id"`
	MerchantAllowlist []uuid.UUID       `json:"merchant_allowlist"`
	CategoryAllowlist []domain.Category `json:"category_allowlist"`
	AmountCapIDR      int64             `json:"amount_cap_idr"`
	TotalCapIDR       int64             `json:"total_cap_idr"`
	MaxUses           int               `json:"max_uses"`
	UsesConsumed      int               `json:"uses_consumed"`
	TotalConsumedIDR  int64             `json:"total_consumed_idr"`
	UsesRemaining     int               `json:"uses_remaining"`
	TotalRemainingIDR int64             `json:"total_remaining_idr"`
	ValidFrom         time.Time         `json:"valid_from"`
	ValidUntil        time.Time         `json:"valid_until"`
	Status            domain.Status     `json:"status"`
	Nonce             string            `json:"nonce"`
	Signature         string            `json:"signature"`
	PublicKeyID       string            `json:"public_key_id"`
	CanonicalVersion  int               `json:"canonical_version"`
	CanonicalBytes    string            `json:"canonical_bytes"`
	DeliveryAddress   string            `json:"delivery_address"`
	RenderedText      string            `json:"rendered_text"`
	IssuedAt          time.Time         `json:"issued_at"`
	RevokedAt         *time.Time        `json:"revoked_at"`
	RevokeReason      *string           `json:"revoke_reason"`
}

var b64 = base64.StdEncoding

// MandateViewOf builds the API view at time now.
func MandateViewOf(m domain.Mandate, now time.Time) MandateView {
	v := MandateView{
		ID: m.ID, PrincipalID: m.PrincipalID, AgentID: m.AgentID,
		MerchantAllowlist: nonNilU(m.MerchantAllowlist), CategoryAllowlist: nonNilC(m.CategoryAllowlist),
		AmountCapIDR: m.AmountCapIDR, TotalCapIDR: m.TotalCapIDR, MaxUses: m.MaxUses,
		UsesConsumed: m.UsesConsumed, TotalConsumedIDR: m.TotalConsumedIDR,
		UsesRemaining: m.UsesRemaining(), TotalRemainingIDR: m.TotalRemainingIDR(),
		ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil, Status: m.EffectiveStatus(now),
		Nonce: b64.EncodeToString(m.Nonce), Signature: b64.EncodeToString(m.Signature),
		PublicKeyID: m.PublicKeyID, CanonicalVersion: m.CanonicalVersion,
		CanonicalBytes: b64.EncodeToString(m.CanonicalBytes), RenderedText: m.RenderedText,
		IssuedAt: m.IssuedAt, RevokedAt: m.RevokedAt, DeliveryAddress: m.DeliveryAddress,
	}
	if m.RevokeReason != "" {
		r := m.RevokeReason
		v.RevokeReason = &r
	}
	return v
}

// ReasonView mirrors DecisionReason.
type ReasonView struct {
	Code      domain.ReasonCode `json:"code"`
	MessageID string            `json:"message_id"`
	Message   string            `json:"message"`
	Field     *string           `json:"field"`
	Expected  *string           `json:"expected"`
	Actual    *string           `json:"actual"`
	Detail    *string           `json:"detail"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ReasonViews converts domain reasons.
func ReasonViews(rs []domain.Reason) []ReasonView {
	out := make([]ReasonView, 0, len(rs))
	for _, r := range rs {
		out = append(out, ReasonView{Code: r.Code, MessageID: r.Code.MessageID(), Message: r.Code.Message(),
			Field: strp(r.Field), Expected: strp(r.Expected), Actual: strp(r.Actual), Detail: strp(r.Detail)})
	}
	return out
}

// QuotaView mirrors QuotaSnapshot.
type QuotaView struct {
	UsesRemaining     int   `json:"uses_remaining"`
	TotalRemainingIDR int64 `json:"total_remaining_idr"`
}

// DecisionView mirrors AuthorizationDecision.
type DecisionView struct {
	AuthorizationID    uuid.UUID    `json:"authorization_id"`
	Decision           string       `json:"decision"`
	Reasons            []ReasonView `json:"reasons"`
	AuthorizationToken *string      `json:"authorization_token"`
	TokenExpiresAt     *time.Time   `json:"token_expires_at"`
	QuotaAfter         *QuotaView   `json:"quota_after"`
	DecidedAt          time.Time    `json:"decided_at"`
	PolicyVersion      string       `json:"policy_version"`
	AuditSeq           int64        `json:"audit_seq"`
	CorrelationID      string       `json:"correlation_id"`
}

// SettlementView mirrors PaymentSimulation.
type SettlementView struct {
	ID              uuid.UUID `json:"id"`
	AuthorizationID uuid.UUID `json:"authorization_id"`
	RailRef         string    `json:"rail_ref"`
	Status          string    `json:"status"`
	AmountIDR       int64     `json:"amount_idr"`
	MerchantNMID    string    `json:"merchant_qris_nmid"`
	Simulated       bool      `json:"simulated"`
	ReportedAt      time.Time `json:"reported_at"`
	AuditSeq        int64     `json:"audit_seq"`
}

// SettlementViewOf converts a row.
func SettlementViewOf(s SettlementRow) SettlementView {
	return SettlementView{ID: s.ID, AuthorizationID: s.AuthorizationID, RailRef: s.RailRef, Status: s.Status,
		AmountIDR: s.AmountIDR, MerchantNMID: s.NMID, Simulated: true, ReportedAt: s.ReportedAt, AuditSeq: s.AuditSeq}
}

// InjectionView mirrors InjectionEvent.
type InjectionView struct {
	ID            uuid.UUID  `json:"id"`
	CorrelationID string     `json:"correlation_id"`
	MandateID     *uuid.UUID `json:"mandate_id"`
	SourceKind    string     `json:"source_kind"`
	SourceRef     string     `json:"source_ref,omitempty"`
	PatternIDs    []string   `json:"pattern_ids"`
	Excerpt       string     `json:"excerpt,omitempty"`
	ExcerptSHA256 string     `json:"excerpt_sha256"`
	FixtureID     *string    `json:"fixture_id"`
	DetectedAt    time.Time  `json:"detected_at"`
	AuditSeq      int64      `json:"audit_seq"`
}

func nonNilU(x []uuid.UUID) []uuid.UUID {
	if x == nil {
		return []uuid.UUID{}
	}
	return x
}

func nonNilC(x []domain.Category) []domain.Category {
	if x == nil {
		return []domain.Category{}
	}
	return x
}
