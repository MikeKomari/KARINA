// Package store implements app.Repo on PostgreSQL 16 with pgx.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mikekomari/karina/core/internal/app"
	"github.com/mikekomari/karina/core/internal/audit"
	"github.com/mikekomari/karina/core/internal/domain"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store is the Postgres-backed repository.
type Store struct{ Pool *pgxpool.Pool }

// Options tune the pool for the hosting environment.
type Options struct {
	// MaxConns bounds connections per process. Serverless functions should use a small number.
	MaxConns int32
	// SimpleProtocol avoids server-side prepared statements, required behind transaction-mode
	// poolers (Supabase Supavisor port 6543, PgBouncer).
	SimpleProtocol bool
}

// OptionsFromEnv reads DB_MAX_CONNS and DB_SIMPLE_PROTOCOL; the simple protocol is switched on
// automatically for Supabase pooler URLs.
func OptionsFromEnv(url string) Options {
	o := Options{MaxConns: 20}
	if n, err := strconv.ParseInt(os.Getenv("DB_MAX_CONNS"), 10, 32); err == nil && n > 0 {
		o.MaxConns = int32(n) // bounded to int32 by ParseInt
	}
	v := os.Getenv("DB_SIMPLE_PROTOCOL")
	o.SimpleProtocol = v == "1" || v == "true" || (v == "" && (strings.Contains(url, "pooler.supabase.com") || strings.Contains(url, ":6543/")))
	return o
}

// Open connects with a bounded pool, configured from the environment.
func Open(ctx context.Context, url string) (*Store, error) {
	return OpenWith(ctx, url, OptionsFromEnv(url))
}

// OpenWith connects with explicit options.
func OpenWith(ctx context.Context, url string, o Options) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if o.MaxConns > 0 {
		cfg.MaxConns = o.MaxConns
	}
	if o.SimpleProtocol {
		cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{Pool: pool}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.Pool.Close() }

// Migrate applies embedded migrations in order, once each. Every migration runs in its own
// transaction that first takes a transaction-scoped advisory lock, so it is safe with many
// concurrent cold starts and behind transaction-mode poolers (no session-level locks).
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		v := strings.TrimSuffix(strings.TrimPrefix(n, "migrations/"), ".sql")
		sqlb, _ := migrationFS.ReadFile(n)
		err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(727274)`); err != nil {
				return err
			}
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`, v).Scan(&exists); err != nil || exists {
				return err
			}
			if _, err := tx.Exec(ctx, string(sqlb)); err != nil {
				return fmt.Errorf("migration %s: %w", v, err)
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES ($1)`, v)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// InTx runs fn in a READ COMMITTED transaction; any error rolls back.
func (s *Store) InTx(ctx context.Context, fn func(app.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		return fn(&Tx{tx: tx})
	})
}

// GetIdempotency reads a completed stored response (nil if the key is unknown or still in flight).
func (s *Store) GetIdempotency(ctx context.Context, scope, key string) (*app.StoredResponse, error) {
	var r app.StoredResponse
	var status *int
	err := s.Pool.QueryRow(ctx, `SELECT request_sha256, response_status, response_body FROM idempotency_record
		WHERE scope=$1 AND idempotency_key=$2`, scope, key).Scan(&r.RequestSHA256, &status, &r.Body)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && status == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Status = *status
	return &r, nil
}

// DBNow returns the database clock.
func (s *Store) DBNow(ctx context.Context) (time.Time, error) {
	var t time.Time
	err := s.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&t)
	return t, err
}

const mandateCols = `m.id, m.principal_id, m.agent_id, m.amount_cap_idr, m.total_cap_idr, m.max_uses, m.uses_consumed,
 m.total_consumed_idr, m.valid_from, m.valid_until, m.status, m.nonce, m.rendered_text, m.rendered_text_sha256,
 m.canonical_bytes, m.signature, m.public_key_id, m.issued_at, m.revoked_at, coalesce(m.revoke_reason,''), m.version,
 m.delivery_address`

func scanMandate(row pgx.Row) (*domain.Mandate, error) {
	var m domain.Mandate
	var status string
	err := row.Scan(&m.ID, &m.PrincipalID, &m.AgentID, &m.AmountCapIDR, &m.TotalCapIDR, &m.MaxUses, &m.UsesConsumed,
		&m.TotalConsumedIDR, &m.ValidFrom, &m.ValidUntil, &status, &m.Nonce, &m.RenderedText, &m.RenderedTextSHA256,
		&m.CanonicalBytes, &m.Signature, &m.PublicKeyID, &m.IssuedAt, &m.RevokedAt, &m.RevokeReason, &m.CanonicalVersion,
		&m.DeliveryAddress)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.StoredStatus = domain.Status(status)
	m.ValidFrom, m.ValidUntil, m.IssuedAt = m.ValidFrom.UTC(), m.ValidUntil.UTC(), m.IssuedAt.UTC()
	return &m, nil
}

func loadConstraints(ctx context.Context, q querier, m *domain.Mandate) error {
	rows, err := q.Query(ctx, `SELECT kind, value FROM mandate_constraint WHERE mandate_id=$1 ORDER BY kind, value`, m.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	m.MerchantAllowlist, m.CategoryAllowlist = nil, nil
	for rows.Next() {
		var kind, value string
		if err := rows.Scan(&kind, &value); err != nil {
			return err
		}
		switch kind {
		case "merchant":
			id, err := uuid.Parse(value)
			if err != nil {
				return err
			}
			m.MerchantAllowlist = append(m.MerchantAllowlist, id)
		case "category":
			m.CategoryAllowlist = append(m.CategoryAllowlist, domain.Category(value))
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	*m = domain.Mandate{ID: m.ID, Draft: m.Normalize(), Nonce: m.Nonce, PublicKeyID: m.PublicKeyID,
		RenderedText: m.RenderedText, RenderedTextSHA256: m.RenderedTextSHA256, IssuedAt: m.IssuedAt,
		CanonicalVersion: m.CanonicalVersion, Signature: m.Signature, CanonicalBytes: m.CanonicalBytes,
		UsesConsumed: m.UsesConsumed, TotalConsumedIDR: m.TotalConsumedIDR, StoredStatus: m.StoredStatus,
		RevokedAt: m.RevokedAt, RevokeReason: m.RevokeReason}
	return nil
}

func getMandate(ctx context.Context, q querier, id uuid.UUID, forUpdate bool) (*domain.Mandate, error) {
	sql := `SELECT ` + mandateCols + ` FROM mandate m WHERE m.id=$1`
	if forUpdate {
		sql += ` FOR UPDATE`
	}
	m, err := scanMandate(q.QueryRow(ctx, sql, id))
	if err != nil || m == nil {
		return m, err
	}
	return m, loadConstraints(ctx, q, m)
}

// GetMandate reads a mandate outside a transaction.
func (s *Store) GetMandate(ctx context.Context, id uuid.UUID) (*domain.Mandate, error) {
	return getMandate(ctx, s.Pool, id, false)
}

// ListMandates lists a principal's mandates, newest first.
func (s *Store) ListMandates(ctx context.Context, principal uuid.UUID, limit int) ([]domain.Mandate, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+mandateCols+` FROM mandate m WHERE m.principal_id=$1 ORDER BY m.issued_at DESC LIMIT $2`, principal, limit)
	if err != nil {
		return nil, err
	}
	var out []domain.Mandate
	for rows.Next() {
		m, err := scanMandate(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, *m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := loadConstraints(ctx, s.Pool, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PrincipalExists checks a principal id.
func (s *Store) PrincipalExists(ctx context.Context, id uuid.UUID) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM principal WHERE id=$1)`, id).Scan(&ok)
	return ok, err
}

func (s *Store) agentBy(ctx context.Context, where string, arg any) (*app.AgentInfo, error) {
	var a app.AgentInfo
	var status string
	err := s.Pool.QueryRow(ctx, `SELECT id, principal_id, name, key_id, public_key, status FROM agent WHERE `+where, arg).
		Scan(&a.ID, &a.PrincipalID, &a.Name, &a.KeyID, &a.PublicKey, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	a.Active = status == "active"
	return &a, err
}

// AgentByID looks up an agent.
func (s *Store) AgentByID(ctx context.Context, id uuid.UUID) (*app.AgentInfo, error) {
	return s.agentBy(ctx, "id=$1", id)
}

// AgentByKeyID looks up an agent by its signing key id.
func (s *Store) AgentByKeyID(ctx context.Context, keyID string) (*app.AgentInfo, error) {
	return s.agentBy(ctx, "key_id=$1", keyID)
}

// MerchantNames resolves merchant display names.
func (s *Store) MerchantNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	// Pass text and cast in SQL: arrays of uuid.UUID cannot be encoded in simple-protocol mode (poolers).
	strs := make([]string, len(ids))
	for i, id := range ids {
		strs[i] = id.String()
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, display_name FROM merchant WHERE id = ANY($1::uuid[])`, strs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var n string
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// GetDecisionBody returns the stored decision JSON and settlement.
func (s *Store) GetDecisionBody(ctx context.Context, id uuid.UUID) ([]byte, *app.SettlementRow, error) {
	var body []byte
	err := s.Pool.QueryRow(ctx, `SELECT response_body FROM authorization_decision WHERE id=$1`, id).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	st, err := getSettlement(ctx, s.Pool, id)
	return body, st, err
}

const auditCols = `seq, event_type, subject_id, correlation_id, payload_canonical, payload_hash, prev_hash, entry_hash, created_at`

func scanAudit(rows pgx.Rows) ([]audit.Entry, error) {
	defer rows.Close()
	var out []audit.Entry
	for rows.Next() {
		var e audit.Entry
		if err := rows.Scan(&e.Seq, &e.EventType, &e.SubjectID, &e.CorrelationID, &e.PayloadCanonical,
			&e.PayloadHash, &e.PrevHash, &e.EntryHash, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.CreatedAt = e.CreatedAt.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListAudit pages entries after afterSeq with optional filters.
func (s *Store) ListAudit(ctx context.Context, afterSeq int64, limit int, eventType, corr string) ([]audit.Entry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+auditCols+` FROM audit_entry
		WHERE seq > $1 AND ($2 = '' OR event_type = $2) AND ($3 = '' OR correlation_id = $3)
		ORDER BY seq LIMIT $4`, afterSeq, eventType, corr, limit)
	if err != nil {
		return nil, err
	}
	return scanAudit(rows)
}

// AuditRange reads entries in [from, to].
func (s *Store) AuditRange(ctx context.Context, from, to int64, limit int) ([]audit.Entry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+auditCols+` FROM audit_entry WHERE seq >= $1 AND seq <= $2 ORDER BY seq LIMIT $3`, from, to, limit)
	if err != nil {
		return nil, err
	}
	return scanAudit(rows)
}

// AuditEntryHash returns the stored entry hash for seq.
func (s *Store) AuditEntryHash(ctx context.Context, seq int64) ([]byte, error) {
	var h []byte
	err := s.Pool.QueryRow(ctx, `SELECT entry_hash FROM audit_entry WHERE seq=$1`, seq).Scan(&h)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, app.ErrNotFound
	}
	return h, err
}

// AuditHeadSeq returns the latest seq.
func (s *Store) AuditHeadSeq(ctx context.Context) (int64, error) {
	var n int64
	err := s.Pool.QueryRow(ctx, `SELECT last_seq FROM audit_head WHERE id=1`).Scan(&n)
	return n, err
}

// LatestCheckpoint returns the newest checkpoint at or before upTo.
func (s *Store) LatestCheckpoint(ctx context.Context, upTo int64) (*app.Checkpoint, error) {
	var c app.Checkpoint
	err := s.Pool.QueryRow(ctx, `SELECT seq, entry_hash, signature, key_id FROM audit_checkpoint WHERE seq <= $1 ORDER BY seq DESC LIMIT 1`, upTo).
		Scan(&c.Seq, &c.EntryHash, &c.Signature, &c.KeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

var (
	_ app.Repo = (*Store)(nil)
	_ app.Tx   = (*Tx)(nil)
)
