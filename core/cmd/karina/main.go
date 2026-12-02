// Command karina runs the KARINA core service.
//
//	karina serve       run the HTTP API (default)
//	karina keygen      create signing keys and API keys in $KEYS_DIR if missing
//	karina migrate     apply database migrations
//	karina reset-demo  wipe mandates/decisions/audit, keep seeds (demo only)
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mikekomari/karina/core/internal/app"
	"github.com/mikekomari/karina/core/internal/httpapi"
	"github.com/mikekomari/karina/core/internal/signing"
	"github.com/mikekomari/karina/core/internal/store"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})).With("service", "karina")
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(log)
	case "keygen":
		err = Keygen(env("KEYS_DIR", "./keys"))
	case "migrate":
		err = withStore(func(ctx context.Context, s *store.Store) error { return s.Migrate(ctx) })
	case "reset-demo":
		err = withStore(func(ctx context.Context, s *store.Store) error { return s.ResetDemo(ctx) })
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		log.Error("fatal", "cmd", cmd, "err", err)
		os.Exit(1)
	}
}

func withStore(fn func(context.Context, *store.Store) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := store.Open(ctx, env("DATABASE_URL", ""))
	if err != nil {
		return err
	}
	defer s.Close()
	return fn(ctx, s)
}

// KeyNames are the ed25519 keys keygen creates.
var KeyNames = []string{"mandate", "token", "checkpoint", "rail", "agent", "agent2"}

// APIRoles are the caller roles keygen creates API keys for.
var APIRoles = []string{"issuer", "agent", "rail", "sentinel", "reader"}

// Keygen creates missing keys. Existing keys are never overwritten.
func Keygen(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, n := range KeyNames {
		if err := signing.GenerateFiles(dir, n); err != nil {
			return err
		}
	}
	p := filepath.Join(dir, "apikeys.json")
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	keys := map[string]string{}
	for _, r := range APIRoles {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		keys[r] = "kk_" + r + "_" + hex.EncodeToString(b)
	}
	out, _ := json.MarshalIndent(keys, "", "  ")
	return os.WriteFile(p, out, 0o644) //nolint:gosec // demo: shared read-only by sibling containers on the keys volume
}

// LoadKeys loads the service keys from dir.
func LoadKeys(dir string) (app.Keys, map[string]string, error) {
	var k app.Keys
	var err error
	if k.Mandate, err = signing.LoadPrivate(dir, "mandate", "mandate"); err != nil {
		return k, nil, err
	}
	if k.Token, err = signing.LoadPrivate(dir, "token", "authorization_token"); err != nil {
		return k, nil, err
	}
	if k.Checkpoint, err = signing.LoadPrivate(dir, "checkpoint", "audit_checkpoint"); err != nil {
		return k, nil, err
	}
	if k.Rail, err = signing.LoadPublic(dir, "rail", "rail"); err != nil {
		return k, nil, err
	}
	k.ByID = map[string]signing.Key{k.Mandate.ID: k.Mandate}
	raw, err := os.ReadFile(filepath.Join(dir, "apikeys.json")) //nolint:gosec // operator-configured path
	if err != nil {
		return k, nil, err
	}
	api := map[string]string{}
	return k, api, json.Unmarshal(raw, &api)
}

func serve(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	keysDir := env("KEYS_DIR", "./keys")
	if env("KEYGEN_ON_START", "") == "true" {
		if err := Keygen(keysDir); err != nil {
			return err
		}
	}
	keys, apiKeys, err := LoadKeys(keysDir)
	if err != nil {
		return fmt.Errorf("load keys from %s (run `karina keygen`): %w", keysDir, err)
	}
	st, err := openWithRetry(ctx, env("DATABASE_URL", ""), log)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	if err := st.RegisterKeys(ctx, map[string]signing.Key{"mandate": keys.Mandate, "authorization_token": keys.Token,
		"audit_checkpoint": keys.Checkpoint, "rail": keys.Rail}); err != nil {
		return err
	}
	if fx := env("FIXTURES_DIR", ""); fx != "" {
		if err := st.Seed(ctx, fx, keysDir); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	svc := app.NewService(st, keys, app.SystemClock{}, log)
	svc.CheckClock(ctx)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				svc.CheckClock(ctx)
			}
		}
	}()
	srv := &httpapi.Server{Svc: svc, APIKeys: apiKeys, Log: log, Keys: func(ctx context.Context) ([]httpapi.PublicKey, error) {
		rows, err := st.SigningPublicKeys(ctx)
		out := make([]httpapi.PublicKey, 0, len(rows))
		for _, r := range rows {
			out = append(out, httpapi.PublicKey{KeyID: r.KeyID, Purpose: r.Purpose, Algorithm: "ed25519",
				PublicKey: base64.StdEncoding.EncodeToString(r.PublicKey), Status: r.Status})
		}
		return out, err
	}}
	hs := &http.Server{Addr: env("ADDR", ":8080"), Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	log.Info("listening", "addr", hs.Addr, "mandate_key", keys.Mandate.ID)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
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
