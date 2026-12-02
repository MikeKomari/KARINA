package domain

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/google/uuid"
)

// Limits on mandate drafts.
const (
	MaxAmountIDR      int64 = 100_000_000
	MaxUses                 = 100
	MaxMerchants            = 20
	MaxValidity             = 90 * 24 * time.Hour
	ValidFromPastSkew       = 15 * time.Minute // time for a human to read and confirm
	CanonicalVersion        = 2                // v2 adds delivery_address
	MaxAddressLen           = 300
)

// Status is a mandate's lifecycle state.
type Status string

const (
	StatusActive    Status = "active"
	StatusExhausted Status = "exhausted"
	StatusExpired   Status = "expired"
	StatusRevoked   Status = "revoked"
)

// Category is a closed set of ASCII slugs.
type Category string

const (
	CategoryKopi        Category = "kopi"
	CategoryMakanan     Category = "makanan"
	CategoryElektronik  Category = "elektronik"
	CategoryRumahTangga Category = "rumah_tangga"
)

// ValidCategory reports whether c is a known category.
func ValidCategory(c Category) bool {
	switch c {
	case CategoryKopi, CategoryMakanan, CategoryElektronik, CategoryRumahTangga:
		return true
	}
	return false
}

// Label returns the Indonesian display label.
func (c Category) Label() string {
	if c == CategoryRumahTangga {
		return "rumah tangga"
	}
	return string(c)
}

// Draft is what a human is asked to approve.
type Draft struct {
	PrincipalID       uuid.UUID
	AgentID           uuid.UUID
	MerchantAllowlist []uuid.UUID
	CategoryAllowlist []Category
	AmountCapIDR      int64
	TotalCapIDR       int64
	MaxUses           int
	ValidFrom         time.Time
	ValidUntil        time.Time
	// DeliveryAddress is the only address goods may be shipped to (T-12).
	DeliveryAddress string
}

// FieldError is a validation failure on one input field.
type FieldError struct {
	Field   string
	Message string
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

// TruncTime truncates to microseconds in UTC (Postgres precision; see ADR-003).
func TruncTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// Normalize sorts allowlists and truncates times. It does not dedupe: duplicates are rejected by Validate.
func (d Draft) Normalize() Draft {
	out := d
	out.MerchantAllowlist = append([]uuid.UUID(nil), d.MerchantAllowlist...)
	sort.Slice(out.MerchantAllowlist, func(i, j int) bool {
		return bytes.Compare(out.MerchantAllowlist[i][:], out.MerchantAllowlist[j][:]) < 0
	})
	out.CategoryAllowlist = append([]Category(nil), d.CategoryAllowlist...)
	sort.Slice(out.CategoryAllowlist, func(i, j int) bool { return out.CategoryAllowlist[i] < out.CategoryAllowlist[j] })
	out.ValidFrom = TruncTime(d.ValidFrom)
	out.ValidUntil = TruncTime(d.ValidUntil)
	out.DeliveryAddress = strings.TrimSpace(d.DeliveryAddress)
	return out
}

// Validate checks semantic rules against the server clock.
func (d Draft) Validate(now time.Time) []FieldError {
	var errs []FieldError
	add := func(f, m string) { errs = append(errs, FieldError{f, m}) }
	if d.PrincipalID == uuid.Nil {
		add("principal_id", "required")
	}
	if d.AgentID == uuid.Nil {
		add("agent_id", "required")
	}
	if n := len(d.MerchantAllowlist); n == 0 || n > MaxMerchants {
		add("merchant_allowlist", fmt.Sprintf("must have 1-%d entries", MaxMerchants))
	}
	seenM := map[uuid.UUID]bool{}
	for _, m := range d.MerchantAllowlist {
		if m == uuid.Nil {
			add("merchant_allowlist", "contains nil id")
		}
		if seenM[m] {
			add("merchant_allowlist", "duplicate entry")
		}
		seenM[m] = true
	}
	if len(d.CategoryAllowlist) == 0 {
		add("category_allowlist", "must have at least 1 entry")
	}
	seenC := map[Category]bool{}
	for _, c := range d.CategoryAllowlist {
		if !ValidCategory(c) {
			add("category_allowlist", "unknown category "+string(c))
		}
		if seenC[c] {
			add("category_allowlist", "duplicate entry")
		}
		seenC[c] = true
	}
	if d.AmountCapIDR < 1 || d.AmountCapIDR > MaxAmountIDR {
		add("amount_cap_idr", "out of range")
	}
	if d.TotalCapIDR < 1 || d.TotalCapIDR > MaxAmountIDR {
		add("total_cap_idr", "out of range")
	}
	if d.TotalCapIDR < d.AmountCapIDR {
		add("total_cap_idr", "must be >= amount_cap_idr")
	}
	if d.MaxUses < 1 || d.MaxUses > MaxUses {
		add("max_uses", "out of range")
	}
	if a := strings.TrimSpace(d.DeliveryAddress); len(a) < 5 || len(a) > MaxAddressLen || strings.ContainsFunc(a, unicode.IsControl) {
		add("delivery_address", "5-300 characters, no control characters")
	}
	if d.ValidFrom.IsZero() || d.ValidUntil.IsZero() {
		add("valid_from", "valid_from and valid_until are required")
		return errs
	}
	if d.ValidFrom.Before(now.Add(-ValidFromPastSkew)) {
		add("valid_from", "must not be more than 15 minutes in the past")
	}
	if !d.ValidUntil.After(d.ValidFrom) {
		add("valid_until", "must be after valid_from")
	}
	if d.ValidUntil.Sub(d.ValidFrom) > MaxValidity {
		add("valid_until", "must be at most 90 days after valid_from")
	}
	return errs
}

// Mandate is a signed draft plus mutable consumption state.
type Mandate struct {
	ID uuid.UUID
	Draft
	Nonce              []byte
	PublicKeyID        string
	RenderedText       string
	RenderedTextSHA256 []byte
	IssuedAt           time.Time
	CanonicalVersion   int
	Signature          []byte
	CanonicalBytes     []byte

	// Mutable state: NOT covered by the signature (ADR-003 §1).
	UsesConsumed     int
	TotalConsumedIDR int64
	StoredStatus     Status
	RevokedAt        *time.Time
	RevokeReason     string
}

// EffectiveStatus derives the status at time now. Expiry is computed, not stored.
func (m Mandate) EffectiveStatus(now time.Time) Status {
	switch {
	case m.StoredStatus == StatusRevoked:
		return StatusRevoked
	case m.StoredStatus == StatusExhausted || m.UsesConsumed >= m.MaxUses || m.TotalConsumedIDR >= m.TotalCapIDR:
		return StatusExhausted
	case !now.Before(m.ValidUntil):
		return StatusExpired
	}
	return StatusActive
}

// UsesRemaining returns uses left (never negative).
func (m Mandate) UsesRemaining() int {
	if r := m.MaxUses - m.UsesConsumed; r > 0 {
		return r
	}
	return 0
}

// TotalRemainingIDR returns rupiah left under the total cap (never negative).
func (m Mandate) TotalRemainingIDR() int64 {
	if r := m.TotalCapIDR - m.TotalConsumedIDR; r > 0 {
		return r
	}
	return 0
}

// NormalizeAddress makes addresses comparable: NFC, lower case, single spaces, no trailing punctuation.
func NormalizeAddress(s string) string {
	s = strings.ToLower(norm.NFC.String(s))
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimRight(s, " .,;")
}
