package domain

import (
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// PolicyVersion identifies the rule set that produced a decision.
const PolicyVersion = "pep-1.0.0"

// AuthRequest is an agent's request to pay. Only typed fields; free text is never evaluated.
type AuthRequest struct {
	MandateID      uuid.UUID
	AgentID        uuid.UUID
	MerchantID     uuid.UUID
	Category       Category
	AmountIDR      int64
	Currency       string
	CatalogItemID  uuid.UUID
	RequestNonce   []byte
	AgentKeyID     string
	AgentSignature []byte
	// DeliveryAddress is where the agent wants the goods shipped (signed by the agent).
	DeliveryAddress string
}

// Facts are inputs computed outside the pure function (crypto checks, DB uniqueness).
type Facts struct {
	MandateSignatureValid bool
	RequestSignatureValid bool
	NonceReplayed         bool
}

// Evaluate checks every constraint and returns every violation (empty = allow).
// It is a pure function: same inputs, same output. m == nil means not found.
func Evaluate(m *Mandate, req AuthRequest, f Facts, now time.Time) []Reason {
	var rs []Reason
	add := func(r Reason) { rs = append(rs, r) }

	if m == nil {
		add(Reason{Code: ReasonMandateNotFound, Field: "mandate_id", Actual: req.MandateID.String()})
		if !f.RequestSignatureValid {
			add(Reason{Code: ReasonSignatureInvalid, Detail: "request"})
		}
		SortReasons(rs)
		return rs
	}

	if !f.MandateSignatureValid {
		add(Reason{Code: ReasonSignatureInvalid, Detail: "mandate"})
	}
	if !f.RequestSignatureValid {
		add(Reason{Code: ReasonSignatureInvalid, Detail: "request"})
	}
	if f.NonceReplayed {
		add(Reason{Code: ReasonNonceReplayed, Field: "request_nonce"})
	}
	if m.StoredStatus == StatusRevoked {
		add(Reason{Code: ReasonMandateRevoked})
	}
	if !now.Before(m.ValidUntil) {
		add(Reason{Code: ReasonMandateExpired, Field: "valid_until",
			Expected: "< " + m.ValidUntil.UTC().Format(time.RFC3339), Actual: now.UTC().Format(time.RFC3339)})
	}
	if now.Before(m.ValidFrom) {
		add(Reason{Code: ReasonOutsideTimeWindow, Field: "valid_from",
			Expected: ">= " + m.ValidFrom.UTC().Format(time.RFC3339), Actual: now.UTC().Format(time.RFC3339)})
	}
	if m.UsesConsumed >= m.MaxUses || m.StoredStatus == StatusExhausted && m.TotalConsumedIDR < m.TotalCapIDR {
		add(Reason{Code: ReasonMandateQuotaExhausted, Field: "uses_consumed",
			Expected: "< " + strconv.Itoa(m.MaxUses), Actual: strconv.Itoa(m.UsesConsumed)})
	}
	if req.AgentID != m.AgentID {
		add(Reason{Code: ReasonAgentNotBound, Field: "agent_id", Expected: m.AgentID.String(), Actual: req.AgentID.String()})
	}
	if !containsUUID(m.MerchantAllowlist, req.MerchantID) {
		add(Reason{Code: ReasonMerchantNotAllowed, Field: "merchant_id",
			Expected: "one of [" + joinUUIDs(m.MerchantAllowlist) + "]", Actual: req.MerchantID.String()})
	}
	if !containsCategory(m.CategoryAllowlist, req.Category) {
		add(Reason{Code: ReasonCategoryNotAllowed, Field: "category",
			Expected: "one of [" + joinCategories(m.CategoryAllowlist) + "]", Actual: string(req.Category)})
	}
	if req.AmountIDR > m.AmountCapIDR {
		add(Reason{Code: ReasonAmountExceedsCap, Field: "amount_idr",
			Expected: "<= " + i64(m.AmountCapIDR), Actual: i64(req.AmountIDR)})
	}
	// Mandates from canonical v2 carry a delivery address; the request must ship there (T-12).
	if m.CanonicalVersion >= 2 && NormalizeAddress(req.DeliveryAddress) != NormalizeAddress(m.DeliveryAddress) {
		add(Reason{Code: ReasonDeliveryAddressNotAllowed, Field: "delivery_address",
			Expected: m.DeliveryAddress, Actual: req.DeliveryAddress})
	}
	if req.AmountIDR > 0 && m.TotalConsumedIDR+req.AmountIDR > m.TotalCapIDR {
		add(Reason{Code: ReasonTotalExceedsCap, Field: "amount_idr",
			Expected: "<= " + i64(m.TotalRemainingIDR()), Actual: i64(req.AmountIDR)})
	}
	SortReasons(rs)
	return rs
}

// QuotaReasonsAfterConflict explains why the atomic quota UPDATE matched no row,
// given a fresh re-read of the mandate. Used only when Evaluate passed on the snapshot.
func QuotaReasonsAfterConflict(m Mandate, amount int64, now time.Time) []Reason {
	var rs []Reason
	if m.StoredStatus == StatusRevoked {
		rs = append(rs, Reason{Code: ReasonMandateRevoked})
	}
	if m.UsesConsumed >= m.MaxUses {
		rs = append(rs, Reason{Code: ReasonMandateQuotaExhausted, Field: "uses_consumed",
			Expected: "< " + strconv.Itoa(m.MaxUses), Actual: strconv.Itoa(m.UsesConsumed)})
	}
	if m.TotalConsumedIDR+amount > m.TotalCapIDR {
		rs = append(rs, Reason{Code: ReasonTotalExceedsCap, Field: "amount_idr",
			Expected: "<= " + i64(m.TotalRemainingIDR()), Actual: i64(amount)})
	}
	if !now.Before(m.ValidUntil) {
		rs = append(rs, Reason{Code: ReasonMandateExpired})
	}
	if len(rs) == 0 { // a concurrent writer changed state in a way we cannot name more precisely
		rs = append(rs, Reason{Code: ReasonMandateQuotaExhausted, Detail: "concurrent update"})
	}
	SortReasons(rs)
	return rs
}

func containsUUID(xs []uuid.UUID, x uuid.UUID) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func containsCategory(xs []Category, x Category) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func joinUUIDs(xs []uuid.UUID) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = x.String()
	}
	return strings.Join(s, ", ")
}

func joinCategories(xs []Category) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = string(x)
	}
	return strings.Join(s, ", ")
}

func i64(v int64) string { return strconv.FormatInt(v, 10) }
