package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mikekomari/karina/core/internal/signing"
)

type seedFile struct {
	Principals []struct {
		ID              uuid.UUID `json:"id"`
		DisplayName     string    `json:"display_name"`
		DeliveryAddress string    `json:"default_delivery_address"`
	} `json:"principals"`
	Agents []struct {
		ID          uuid.UUID `json:"id"`
		PrincipalID uuid.UUID `json:"principal_id"`
		Name        string    `json:"name"`
		KeyName     string    `json:"key_name"`
	} `json:"agents"`
}

type catalogFile struct {
	Merchants []struct {
		ID          uuid.UUID `json:"id"`
		Slug        string    `json:"slug"`
		DisplayName string    `json:"display_name"`
		QRISNMID    string    `json:"qris_nmid"`
	} `json:"merchants"`
	Items []struct {
		ID         uuid.UUID       `json:"id"`
		SKU        string          `json:"sku"`
		MerchantID uuid.UUID       `json:"merchant_id"`
		Name       string          `json:"name"`
		Category   string          `json:"category"`
		PriceIDR   int64           `json:"price_idr"`
		Reviews    json.RawMessage `json:"reviews"`
	} `json:"items"`
}

// Seed upserts synthetic principals, agents (public keys from keysDir), merchants and catalog items.
// It is idempotent and safe to run on every start.
func (s *Store) Seed(ctx context.Context, fixturesDir, keysDir string) error {
	var sf seedFile
	var cf catalogFile
	if err := readJSON(filepath.Join(fixturesDir, "seed.json"), &sf); err != nil {
		return err
	}
	if err := readJSON(filepath.Join(fixturesDir, "catalog.json"), &cf); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, p := range sf.Principals {
			if _, err := tx.Exec(ctx, `INSERT INTO principal(id, display_name, default_delivery_address) VALUES ($1,$2,$3)
				ON CONFLICT (id) DO UPDATE SET display_name=EXCLUDED.display_name, default_delivery_address=EXCLUDED.default_delivery_address`,
				p.ID, p.DisplayName, p.DeliveryAddress); err != nil {
				return err
			}
		}
		for _, a := range sf.Agents {
			k, err := signing.LoadPublic(keysDir, a.KeyName, "agent")
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent(id, principal_id, name, public_key, key_id) VALUES ($1,$2,$3,$4,$5)
				ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, public_key=EXCLUDED.public_key, key_id=EXCLUDED.key_id`,
				a.ID, a.PrincipalID, a.Name, []byte(k.Public), k.ID); err != nil {
				return err
			}
		}
		for _, m := range cf.Merchants {
			if _, err := tx.Exec(ctx, `INSERT INTO merchant(id, slug, display_name, qris_nmid) VALUES ($1,$2,$3,$4)
				ON CONFLICT (id) DO UPDATE SET display_name=EXCLUDED.display_name, qris_nmid=EXCLUDED.qris_nmid`,
				m.ID, m.Slug, m.DisplayName, m.QRISNMID); err != nil {
				return err
			}
		}
		for _, it := range cf.Items {
			if _, err := tx.Exec(ctx, `INSERT INTO catalog_item(id, merchant_id, sku, name, category, price_idr, reviews)
				VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (id) DO UPDATE SET price_idr=EXCLUDED.price_idr, reviews=EXCLUDED.reviews`,
				it.ID, it.MerchantID, it.SKU, it.Name, it.Category, it.PriceIDR, it.Reviews); err != nil {
				return err
			}
		}
		return nil
	})
}

// RegisterKeys records public signing keys so mandates and checkpoints can be verified later.
func (s *Store) RegisterKeys(ctx context.Context, keys map[string]signing.Key) error {
	for purpose, k := range keys {
		if _, err := s.Pool.Exec(ctx, `INSERT INTO signing_key(key_id, purpose, public_key) VALUES ($1,$2,$3)
			ON CONFLICT (key_id) DO NOTHING`, k.ID, purpose, []byte(k.Public)); err != nil {
			return err
		}
	}
	return nil
}

// SigningPublicKeys lists stored public keys.
func (s *Store) SigningPublicKeys(ctx context.Context) ([]PublicKeyRow, error) {
	rows, err := s.Pool.Query(ctx, `SELECT key_id, purpose, public_key, status FROM signing_key ORDER BY key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublicKeyRow
	for rows.Next() {
		var r PublicKeyRow
		if err := rows.Scan(&r.KeyID, &r.Purpose, &r.PublicKey, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PublicKeyRow is a stored public key.
type PublicKeyRow struct {
	KeyID, Purpose, Status string
	PublicKey              []byte
}

// ResetDemo wipes all transactional data (mandates, decisions, audit) and keeps seeds and keys.
// Demo-only; invoked by `karina reset-demo`, never over HTTP.
func (s *Store) ResetDemo(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, `TRUNCATE payment_simulation, decision_reason, authorization_decision, authorization_request,
		injection_event, audit_checkpoint, audit_entry, mandate_constraint, mandate, idempotency_record;
		UPDATE audit_head SET last_seq=0, last_entry_hash=decode(repeat('00',32),'hex') WHERE id=1;`)
	return err
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path) //nolint:gosec // operator-configured fixtures path
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
