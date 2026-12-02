package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/mikekomari/karina/core/internal/bootstrap"
)

var (
	qrisMu sync.Mutex
	qris   http.Handler
)

// Qris is the simulated QRIS rail function, served under /qris (e.g. POST /qris/pay).
// It never moves money; its state lives in the "rail" schema of the same database.
func Qris(w http.ResponseWriter, r *http.Request) {
	restorePath(r)
	qrisMu.Lock()
	h := qris
	if h == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		rl, _, err := bootstrap.NewRail(ctx, logger.With("service", "mockqris"))
		cancel()
		if err != nil {
			qrisMu.Unlock()
			unavailable(w, err)
			return
		}
		qris, h = rl.Handler("/qris"), rl.Handler("/qris")
	}
	qrisMu.Unlock()
	h.ServeHTTP(w, r)
}
