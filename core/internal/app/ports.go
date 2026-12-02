// Package app holds KARINA's use cases. It depends on domain and on the ports
// below; it never imports HTTP or SQL packages. The store package implements the ports.
package app

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/domain"
)

// StoredResponse is a previously saved idempotent response.
type StoredResponse struct {
	RequestSHA256 []byte
	Status        int
	Body          []byte
}

// AgentInfo is an agent's identity and public key.
type AgentInfo struct {
	ID          uuid.UUID
	PrincipalID uuid.UUID
	Name        string
	KeyID       string
	PublicKey   []byte
	Active      bool
}

// DecisionRow is the stored decision needed to accept a settlement.
type DecisionRow struct {
	ID               uuid.UUID
	MandateID        uuid.UUID
	Outcome          string
	AmountIDR        int64
	MerchantQRISNMID string
	ResponseBody     []byte
}

// SettlementRow is a stored rail report.
type SettlementRow struct {
	ID              uuid.UUID
	AuthorizationID uuid.UUID
	RailRef         string
	Status          string
	AmountIDR       int64
	NMID            string
	ReportedAt      time.Time
	AuditSeq        int64
}

// InjectionRow is a stored sentinel event.
type InjectionRow struct {
	ID            uuid.UUID
	CorrelationID string
	MandateID     *uuid.UUID
	SourceKind    string
	SourceRef     string
	PatternIDs    []string
	ExcerptSHA256 []byte
	Excerpt       string
	FixtureID     string
	DetectedAt    time.Time
	AuditSeq      int64
}

// CatalogItem is the merchant-attested view of an item.
type CatalogItem struct {
	MerchantID uuid.UUID
	Category   domain.Category
}

// Checkpoint is a signed audit head.
type Checkpoint struct {
	Seq       int64
	EntryHash []byte
	Signature []byte
	KeyID     string
}

// Tx is the set of operations available inside one database transaction.
type Tx interface {
	// ClaimIdempotency inserts a key, or returns the existing record (waiting for an in-flight one to finish).
	ClaimIdempotency(ctx context.Context, scope, key string, reqHash []byte) (*StoredResponse, error)
	SaveIdempotencyResponse(ctx context.Context, scope, key string, status int, body []byte) error

	GetMandate(ctx context.Context, id uuid.UUID) (*domain.Mandate, error)
	GetMandateForUpdate(ctx context.Context, id uuid.UUID) (*domain.Mandate, error)
	InsertMandate(ctx context.Context, m domain.Mandate) error
	RevokeMandate(ctx context.Context, id uuid.UUID, reason string, now time.Time) error
	// ConsumeQuota is the atomic conditional UPDATE of ADR-003 §2. ok=false means no row matched.
	ConsumeQuota(ctx context.Context, id uuid.UUID, amount int64, now time.Time) (ok bool, uses int, total int64, err error)

	// InsertAuthRequest records the request; replayed=true if (mandate_id, nonce) was already used.
	InsertAuthRequest(ctx context.Context, id uuid.UUID, r domain.AuthRequest, itemDesc, corr string, now time.Time) (replayed bool, err error)
	InsertDecision(ctx context.Context, d DecisionInsert) error
	GetDecision(ctx context.Context, id uuid.UUID) (*DecisionRow, error)
	MerchantNMID(ctx context.Context, id uuid.UUID) (string, error)
	// CatalogItem returns the catalog's merchant and category for an item (nil if unknown).
	CatalogItem(ctx context.Context, id uuid.UUID) (*CatalogItem, error)

	GetSettlementByDecision(ctx context.Context, decisionID uuid.UUID) (*SettlementRow, error)
	InsertSettlement(ctx context.Context, s SettlementRow, railSig []byte) error
	InsertInjectionEvent(ctx context.Context, e InjectionRow) error

	// AppendAudit locks the chain head and appends one entry. Must be the last lock taken in a transaction.
	AppendAudit(ctx context.Context, eventType string, subject uuid.UUID, corr string, payload []byte, now time.Time) (audit.Entry, error)
	InsertCheckpoint(ctx context.Context, c Checkpoint, now time.Time) error
}

// DecisionInsert is everything persisted for one decision.
type DecisionInsert struct {
	ID               uuid.UUID
	RequestID        uuid.UUID
	Outcome          string
	HTTPStatus       int
	DecidedAt        time.Time
	LatencyUS        int
	TokenID          *uuid.UUID
	TokenExpiresAt   *time.Time
	MerchantQRISNMID string
	AmountIDR        int64
	AuditSeq         int64
	Reasons          []domain.Reason
	ResponseBody     []byte
}

// Repo is the persistence port.
type Repo interface {
	InTx(ctx context.Context, fn func(Tx) error) error

	GetMandate(ctx context.Context, id uuid.UUID) (*domain.Mandate, error)
	ListMandates(ctx context.Context, principal uuid.UUID, limit int) ([]domain.Mandate, error)
	PrincipalExists(ctx context.Context, id uuid.UUID) (bool, error)
	AgentByID(ctx context.Context, id uuid.UUID) (*AgentInfo, error)
	AgentByKeyID(ctx context.Context, keyID string) (*AgentInfo, error)
	MerchantNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	GetDecisionBody(ctx context.Context, id uuid.UUID) ([]byte, *SettlementRow, error)

	ListAudit(ctx context.Context, afterSeq int64, limit int, eventType, corr string) ([]audit.Entry, error)
	AuditRange(ctx context.Context, fromSeq, toSeq int64, limit int) ([]audit.Entry, error)
	AuditEntryHash(ctx context.Context, seq int64) ([]byte, error)
	AuditHeadSeq(ctx context.Context) (int64, error)
	LatestCheckpoint(ctx context.Context, upTo int64) (*Checkpoint, error)

	DBNow(ctx context.Context) (time.Time, error)
	// GetIdempotency reads a completed stored response outside any transaction (nil if none).
	GetIdempotency(ctx context.Context, scope, key string) (*StoredResponse, error)
}

// Clock is the single time source (ADR-003 §3).
type Clock interface{ Now() time.Time }

// SystemClock reads the host clock.
type SystemClock struct{}

// Now returns UTC now truncated to microseconds.
func (SystemClock) Now() time.Time { return domain.TruncTime(time.Now()) }
