// Package bootstrap (deliberately not under internal/: Vercel compiles the api/ handlers from outside
// this module, and Go forbids importing internal packages from outside) assembles the KARINA service from configuration. The long-running server
// (cmd/karina) and the serverless entry point (api/karina.go) both use it, so they behave the same.
package bootstrap

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/mikekomari/karina/core/internal/app"
	"github.com/mikekomari/karina/core/internal/fixtures"
	"github.com/mikekomari/karina/core/internal/httpapi"
	"github.com/mikekomari/karina/core/internal/signing"
	"github.com/mikekomari/karina/core/internal/store"
)

// Config is read from the environment.
type Config struct {
	DatabaseURL string
	Keys        signing.Source
	// Seed upserts the synthetic fixtures on start (default on; SEED=false disables).
	Seed bool
	// DemoReset enables POST /v1/admin/reset-demo (admin API key required). Demo only.
	DemoReset bool
}

// FromEnv reads DATABASE_URL, KEYS_DIR or KARINA_KEYS_JSON, SEED and KARINA_DEMO_RESET.
func FromEnv() (Config, error) {
	src, err := signing.SourceFromEnv(envOr("KEYS_DIR", "./keys"))
	if err != nil {
		return Config{}, err
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	return Config{DatabaseURL: url, Keys: src, Seed: os.Getenv("SEED") != "false",
		DemoReset: os.Getenv("KARINA_DEMO_RESET") == "true"}, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// LoadKeys loads the service signing keys, the rail's public key and the caller API keys.
func LoadKeys(src signing.Source) (app.Keys, map[string]string, error) {
	var k app.Keys
	var err error
	if k.Mandate, err = signing.LoadPrivateFrom(src, "mandate", "mandate"); err != nil {
		return k, nil, err
	}
	if k.Token, err = signing.LoadPrivateFrom(src, "token", "authorization_token"); err != nil {
		return k, nil, err
	}
	if k.Checkpoint, err = signing.LoadPrivateFrom(src, "checkpoint", "audit_checkpoint"); err != nil {
		return k, nil, err
	}
	if k.Rail, err = signing.LoadPublicFrom(src, "rail", "rail"); err != nil {
		return k, nil, err
	}
	k.ByID = map[string]signing.Key{k.Mandate.ID: k.Mandate}
	raw, err := src.Read("apikeys.json")
	if err != nil {
		return k, nil, err
	}
	api := map[string]string{}
	return k, api, json.Unmarshal(raw, &api)
}

// Karina is an assembled service.
type Karina struct {
	Store   *store.Store
	Service *app.Service
	Handler http.Handler
}

// NewKarina opens the database, migrates, registers keys, seeds and builds the HTTP handler.
func NewKarina(ctx context.Context, cfg Config, log *slog.Logger) (*Karina, error) {
	keys, apiKeys, err := LoadKeys(cfg.Keys)
	if err != nil {
		return nil, fmt.Errorf("load keys (run `karina keygen`, or set %s): %w", signing.EnvBundleVar, err)
	}
	st, err := openWithRetry(ctx, cfg.DatabaseURL, log)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return nil, err
	}
	if err := st.RegisterKeys(ctx, map[string]signing.Key{"mandate": keys.Mandate, "authorization_token": keys.Token,
		"audit_checkpoint": keys.Checkpoint, "rail": keys.Rail}); err != nil {
		st.Close()
		return nil, err
	}
	if cfg.Seed {
		if err := st.Seed(ctx, fixtures.Seed(), fixtures.Catalog(), cfg.Keys); err != nil {
			st.Close()
			return nil, fmt.Errorf("seed: %w", err)
		}
	}
	svc := app.NewService(st, keys, app.SystemClock{}, log)
	svc.CheckClock(ctx)
	srv := &httpapi.Server{Svc: svc, APIKeys: apiKeys, Log: log, Keys: publicKeys(st)}
	if cfg.DemoReset {
		srv.ResetDemo = st.ResetDemo
	}
	return &Karina{Store: st, Service: svc, Handler: srv.Handler()}, nil
}

func publicKeys(st *store.Store) func(ctx context.Context) ([]httpapi.PublicKey, error) {
	return func(ctx context.Context) ([]httpapi.PublicKey, error) {
		rows, err := st.SigningPublicKeys(ctx)
		out := make([]httpapi.PublicKey, 0, len(rows))
		for _, r := range rows {
			out = append(out, httpapi.PublicKey{KeyID: r.KeyID, Purpose: r.Purpose, Algorithm: "ed25519",
				PublicKey: base64.StdEncoding.EncodeToString(r.PublicKey), Status: r.Status})
		}
		return out, err
	}
}

func openWithRetry(ctx context.Context, url string, log *slog.Logger) (*store.Store, error) {
	var lastErr error
	for i := 0; i < 30; i++ {
		s, err := store.Open(ctx, url)
		if err == nil {
			return s, nil
		}
		lastErr = err
		log.Warn("database not ready, retrying", "attempt", i+1, "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, lastErr
}
