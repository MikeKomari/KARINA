// Command karina runs the KARINA core service.
//
//	karina serve        run the HTTP API (default)
//	karina keygen       create signing keys and API keys in $KEYS_DIR if missing
//	karina keys-bundle  print $KEYS_DIR as one JSON value for KARINA_KEYS_JSON (serverless)
//	karina migrate      apply database migrations
//	karina reset-demo   wipe mandates/decisions/audit, keep seeds (demo only)
package main

import (
	"context"
	"crypto/rand"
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

	"github.com/mikekomari/karina/core/internal/bootstrap"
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
	case "keys-bundle":
		err = printBundle(env("KEYS_DIR", "./keys"))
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
var APIRoles = []string{"issuer", "agent", "rail", "sentinel", "reader", "admin"}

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

// printBundle writes the whole keys directory as one JSON value for KARINA_KEYS_JSON.
func printBundle(dir string) error {
	names := []string{"apikeys.json"}
	for _, n := range KeyNames {
		names = append(names, n+".key", n+".pub")
	}
	b, err := signing.BundleFromDir(dir, names)
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(b))
	return err
}

func serve(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if env("KEYGEN_ON_START", "") == "true" {
		if err := Keygen(env("KEYS_DIR", "./keys")); err != nil {
			return err
		}
	}
	cfg, err := bootstrap.FromEnv()
	if err != nil {
		return err
	}
	k, err := bootstrap.NewKarina(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer k.Store.Close()
	go func() { // long-running server: keep the skew measurement fresh in the background too
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				k.Service.CheckClock(ctx)
			}
		}
	}()
	hs := &http.Server{Addr: env("ADDR", ":8080"), Handler: k.Handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	log.Info("listening", "addr", hs.Addr)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
