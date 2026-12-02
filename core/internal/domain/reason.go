// Package domain holds KARINA's business rules. It must not import HTTP, SQL,
// network or LLM packages: the allow/deny decision is a pure function of typed
// inputs (see docs/ADR-001). A test enforces this import rule.
package domain

import "sort"

// ReasonCode is the closed set of reasons a payment can be denied.
type ReasonCode string

const (
	ReasonMandateNotFound       ReasonCode = "MANDATE_NOT_FOUND"
	ReasonMandateExpired        ReasonCode = "MANDATE_EXPIRED"
	ReasonMandateRevoked        ReasonCode = "MANDATE_REVOKED"
	ReasonMandateQuotaExhausted ReasonCode = "MANDATE_QUOTA_EXHAUSTED"
	ReasonSignatureInvalid      ReasonCode = "SIGNATURE_INVALID"
	ReasonNonceReplayed         ReasonCode = "NONCE_REPLAYED"
	ReasonMerchantNotAllowed    ReasonCode = "MERCHANT_NOT_ALLOWED"
	ReasonCategoryNotAllowed    ReasonCode = "CATEGORY_NOT_ALLOWED"
	ReasonAmountExceedsCap      ReasonCode = "AMOUNT_EXCEEDS_CAP"
	ReasonTotalExceedsCap       ReasonCode = "TOTAL_EXCEEDS_CAP"
	ReasonOutsideTimeWindow     ReasonCode = "OUTSIDE_TIME_WINDOW"
	ReasonAgentNotBound         ReasonCode = "AGENT_NOT_BOUND"
	// ReasonDeliveryAddressNotAllowed closes THREAT-MODEL T-12 (added after Phase 0, by decision).
	ReasonDeliveryAddressNotAllowed ReasonCode = "DELIVERY_ADDRESS_NOT_ALLOWED"
)

// AllReasonCodes lists every code in canonical (enum) order.
var AllReasonCodes = []ReasonCode{
	ReasonMandateNotFound, ReasonMandateExpired, ReasonMandateRevoked, ReasonMandateQuotaExhausted,
	ReasonSignatureInvalid, ReasonNonceReplayed, ReasonMerchantNotAllowed, ReasonCategoryNotAllowed,
	ReasonAmountExceedsCap, ReasonTotalExceedsCap, ReasonOutsideTimeWindow, ReasonAgentNotBound,
	ReasonDeliveryAddressNotAllowed,
}

var reasonMessages = map[ReasonCode]string{
	ReasonMandateNotFound:           "Izin pembayaran tidak ditemukan.",
	ReasonMandateExpired:            "Masa berlaku izin ini sudah habis.",
	ReasonMandateRevoked:            "Izin ini sudah Anda cabut.",
	ReasonMandateQuotaExhausted:     "Izin ini sudah dipakai sebanyak batas yang Anda tetapkan.",
	ReasonSignatureInvalid:          "Tanda tangan digital tidak sah; izin atau permintaan mungkin telah diubah.",
	ReasonNonceReplayed:             "Permintaan ini sudah pernah dikirim sebelumnya (percobaan pengulangan).",
	ReasonMerchantNotAllowed:        "Toko ini tidak ada dalam daftar toko yang Anda izinkan.",
	ReasonCategoryNotAllowed:        "Kategori barang ini tidak termasuk yang Anda izinkan.",
	ReasonAmountExceedsCap:          "Nominal pembayaran melebihi batas per transaksi yang Anda tetapkan.",
	ReasonTotalExceedsCap:           "Total belanja akan melebihi batas keseluruhan yang Anda tetapkan.",
	ReasonOutsideTimeWindow:         "Pembayaran diminta di luar rentang waktu yang Anda izinkan.",
	ReasonAgentNotBound:             "Agen ini bukan agen yang Anda beri izin.",
	ReasonDeliveryAddressNotAllowed: "Alamat pengiriman berbeda dari alamat yang Anda izinkan.",
}

// Message returns the plain-Indonesian sentence for the code.
func (c ReasonCode) Message() string { return reasonMessages[c] }

// MessageID returns the stable message template key.
func (c ReasonCode) MessageID() string {
	b := []byte(c)
	for i, ch := range b {
		if ch >= 'A' && ch <= 'Z' {
			b[i] = ch + 32
		}
	}
	return "id.reason." + string(b)
}

// Valid reports whether c is in the closed enum.
func (c ReasonCode) Valid() bool { _, ok := reasonMessages[c]; return ok }

func (c ReasonCode) order() int {
	for i, x := range AllReasonCodes {
		if x == c {
			return i
		}
	}
	return len(AllReasonCodes)
}

// Reason is one violated constraint with evidence.
type Reason struct {
	Code     ReasonCode
	Field    string
	Expected string
	Actual   string
	Detail   string
}

// SortReasons orders reasons by enum order, deterministically.
func SortReasons(rs []Reason) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Code.order() < rs[j].Code.order() })
}

// HasCode reports whether rs contains code.
func HasCode(rs []Reason, code ReasonCode) bool {
	for _, r := range rs {
		if r.Code == code {
			return true
		}
	}
	return false
}

// HTTPStatus maps a decision to its HTTP status (openapi: /v1/authorizations).
// 201 allow; 404 if mandate not found; 422 if any non-quota reason; else 409.
func HTTPStatus(rs []Reason) int {
	if len(rs) == 0 {
		return 201
	}
	if HasCode(rs, ReasonMandateNotFound) {
		return 404
	}
	for _, r := range rs {
		switch r.Code {
		case ReasonMandateQuotaExhausted, ReasonTotalExceedsCap, ReasonNonceReplayed:
		default:
			return 422
		}
	}
	return 409
}
