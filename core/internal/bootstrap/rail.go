package bootstrap

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/mikekomari/karina/core/internal/rail"
	"github.com/mikekomari/karina/core/internal/signing"
	"github.com/mikekomari/karina/core/internal/store"
)

// NewRail builds the simulated rail from the environment: KARINA_URL, keys (KEYS_DIR or
// KARINA_KEYS_JSON), ALLOW_UNGUARDED_DEMO, and DATABASE_URL (Postgres store; memory if unset).
// The returned close func releases the database pool, if any.
func NewRail(ctx context.Context, log *slog.Logger) (*rail.Rail, func(), error) {
	src, err := signing.SourceFromEnv(envOr("KEYS_DIR", "./keys"))
	if err != nil {
		return nil, nil, err
	}
	railKey, err := signing.LoadPrivateFrom(src, "rail", "rail")
	if err != nil {
		return nil, nil, err
	}
	raw, err := src.Read("apikeys.json")
	if err != nil {
		return nil, nil, err
	}
	api := map[string]string{}
	if err := json.Unmarshal(raw, &api); err != nil {
		return nil, nil, err
	}
	var st rail.Store = rail.NewMemoryStore()
	closeFn := func() {}
	if url := os.Getenv("DATABASE_URL"); url != "" {
		s, err := store.Open(ctx, url)
		if err != nil {
			return nil, nil, err
		}
		pg := &rail.PgStore{Pool: s.Pool}
		if err := pg.EnsureSchema(ctx); err != nil {
			s.Close()
			return nil, nil, err
		}
		st, closeFn = pg, s.Close
	}
	rl := &rail.Rail{KarinaURL: envOr("KARINA_URL", "http://localhost:8080"), RailAPIKey: api["rail"], RailKey: railKey,
		AllowUnguarded: os.Getenv("ALLOW_UNGUARDED_DEMO") == "true", HTTP: &http.Client{Timeout: 5 * time.Second},
		Log: log, Now: time.Now, Store: st}
	return rl, closeFn, nil
}
