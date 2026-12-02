package canonical

import (
	"crypto/sha256"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/domain"
)

// MandateBytes encodes the signed fields of a mandate in the fixed order of ADR-003 §1.
// Mutable state (uses_consumed, total_consumed_idr, status) is deliberately excluded.
func MandateBytes(m domain.Mandate) []byte {
	enc := mandateBytesV1(m)
	if m.CanonicalVersion >= 2 { // v2: delivery address appended as field 0x10
		enc.String(0x10, m.DeliveryAddress)
	}
	return enc.Bytes()
}

func mandateBytesV1(m domain.Mandate) *Encoder {
	cats := make([]string, len(m.CategoryAllowlist))
	for i, c := range m.CategoryAllowlist {
		cats[i] = string(c)
	}
	return New(TagMandate).
		Int64(0x01, int64(m.CanonicalVersion)).
		UUID(0x02, m.ID).
		UUID(0x03, m.PrincipalID).
		UUID(0x04, m.AgentID).
		UUIDList(0x05, m.MerchantAllowlist).
		StringList(0x06, cats).
		Int64(0x07, m.AmountCapIDR).
		Int64(0x08, m.TotalCapIDR).
		Int64(0x09, int64(m.MaxUses)).
		Time(0x0A, m.ValidFrom).
		Time(0x0B, m.ValidUntil).
		Raw(0x0C, m.Nonce).
		String(0x0D, m.PublicKeyID).
		Raw(0x0E, m.RenderedTextSHA256).
		Time(0x0F, m.IssuedAt)
}

// AuthRequestBytes encodes what the agent signs (everything except the signature).
func AuthRequestBytes(r domain.AuthRequest) []byte {
	return New(TagAuthRequest).
		UUID(0x01, r.MandateID).
		UUID(0x02, r.AgentID).
		UUID(0x03, r.MerchantID).
		String(0x04, string(r.Category)).
		Int64(0x05, r.AmountIDR).
		String(0x06, r.Currency).
		UUID(0x07, r.CatalogItemID).
		Raw(0x08, r.RequestNonce).
		String(0x09, r.AgentKeyID).
		String(0x0A, r.DeliveryAddress).
		Bytes()
}

// TokenClaims are the facts an authorization token binds (ADR-002).
type TokenClaims struct {
	AuthorizationID  uuid.UUID
	MandateID        uuid.UUID
	MerchantQRISNMID string
	AmountIDR        int64
	ExpiresAt        time.Time
	KeyID            string
	// DeliveryAddressSHA256 lets the merchant check the order ships where the human allowed.
	DeliveryAddressSHA256 []byte
}

// Encode returns the canonical claim bytes.
func (c TokenClaims) Encode() []byte {
	return New(TagToken).
		UUID(0x01, c.AuthorizationID).
		UUID(0x02, c.MandateID).
		String(0x03, c.MerchantQRISNMID).
		Int64(0x04, c.AmountIDR).
		Time(0x05, c.ExpiresAt).
		String(0x06, c.KeyID).
		Raw(0x07, c.DeliveryAddressSHA256).
		Bytes()
}

// DecodeTokenClaims parses claim bytes produced by Encode.
func DecodeTokenClaims(b []byte) (TokenClaims, error) {
	d := NewDecoder(TagToken, b)
	c := TokenClaims{
		AuthorizationID:       d.UUID(0x01),
		MandateID:             d.UUID(0x02),
		MerchantQRISNMID:      d.String(0x03),
		AmountIDR:             d.Int64(0x04),
		ExpiresAt:             d.Time(0x05),
		KeyID:                 d.String(0x06),
		DeliveryAddressSHA256: d.Raw(0x07),
	}
	return c, d.Err()
}

// ReceiptBytes is what the (mock) rail signs for a settlement.
func ReceiptBytes(authorizationID uuid.UUID, railRef, status string, amount int64, nmid string, simulated bool) []byte {
	var sim int64
	if simulated {
		sim = 1
	}
	return New(TagReceipt).
		UUID(0x01, authorizationID).
		String(0x02, railRef).
		String(0x03, status).
		Int64(0x04, amount).
		String(0x05, nmid).
		Int64(0x06, sim).
		Bytes()
}

// AuditEntryHash = SHA-256(tag || seq || prev_hash || payload_hash || created_at) (ADR-003 §4).
func AuditEntryHash(seq int64, prevHash, payloadHash []byte, createdAt time.Time) []byte {
	b := New(TagAudit).
		Int64(0x01, seq).
		Raw(0x02, prevHash).
		Raw(0x03, payloadHash).
		Time(0x04, createdAt).
		Bytes()
	h := sha256.Sum256(b)
	return h[:]
}

// CheckpointBytes is what the checkpoint key signs.
func CheckpointBytes(seq int64, entryHash []byte) []byte {
	return New(TagCheckpoint).Int64(0x01, seq).Raw(0x02, entryHash).Bytes()
}
