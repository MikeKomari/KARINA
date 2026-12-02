// Command mockqris runs the SIMULATED QRIS rail as a long-running server. It never moves money.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/mikekomari/karina/core/internal/bootstrap"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "mockqris")
	ctx := context.Background()
	rl, closeFn, err := bootstrap.NewRail(ctx, log)
	if err != nil {
		log.Error("start", "err", err)
		os.Exit(1)
	}
	defer closeFn()
	for i := 0; i < 60; i++ { // wait for KARINA to publish its keys (keys are also fetched lazily)
		if err = rl.RefreshKeys(ctx); err == nil {
			break
		}
		log.Warn("waiting for KARINA keys", "err", err)
		time.Sleep(time.Second)
	}
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8090"
	}
	hs := &http.Server{Addr: addr, Handler: rl.Handler(""), ReadHeaderTimeout: 5 * time.Second}
	log.Info("listening", "addr", hs.Addr, "allow_unguarded_demo", rl.AllowUnguarded)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Error("server", "err", err)
		os.Exit(1)
	}
}
