package app

import (
	"errors"

	"github.com/mikekomari/karina/core/internal/domain"
)

// Error codes for non-decision failures (openapi Problem.error_code).
const (
	CodeValidation           = "VALIDATION_FAILED"
	CodeIdempotencyReused    = "IDEMPOTENCY_KEY_REUSED"
	CodeNotFound             = "NOT_FOUND"
	CodeConfirmationMismatch = "CONFIRMATION_MISMATCH"
	CodeMandateExhausted     = "MANDATE_EXHAUSTED"
	CodeDecisionNotAllow     = "DECISION_NOT_ALLOW"
	CodeSettlementConflict   = "SETTLEMENT_CONFLICT"
	CodeSettlementMismatch   = "SETTLEMENT_MISMATCH"
	CodeNotSimulated         = "NOT_SIMULATED"
	CodeClockSkew            = "CLOCK_SKEW"
	CodeUnavailable          = "DEPENDENCY_UNAVAILABLE"
)

// Error is a typed use-case failure that maps to an HTTP problem response.
type Error struct {
	Status int
	Code   string
	Detail string
	Fields []domain.FieldError
}

func (e *Error) Error() string { return e.Code + ": " + e.Detail }

func newErr(status int, code, detail string) *Error {
	return &Error{Status: status, Code: code, Detail: detail}
}

// ErrNotFound is returned by ports when a row does not exist.
var ErrNotFound = errors.New("not found")

func validationErr(fields []domain.FieldError) *Error {
	return &Error{Status: 422, Code: CodeValidation, Detail: "input failed validation", Fields: fields}
}
