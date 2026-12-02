// Package api holds the Vercel serverless entry points. Each exported handler is one function:
// Karina serves the KARINA API; Qris serves the simulated QRIS rail. Configuration comes from
// environment variables (DATABASE_URL, KARINA_KEYS_JSON, ...), see core/vercel.json and README.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mikekomari/karina/core/internal/bootstrap"
)

var (
	karinaMu sync.Mutex
	karina   http.Handler
)

var logger = slog.New(slog.NewJSONHandler(os.Stdout, nil))

// restorePath recovers the client's path when a rewrite sent it as ?__p= (see vercel.json).
func restorePath(r *http.Request) {
	q := r.URL.Query()
	if p := q.Get("__p"); p != "" {
		q.Del("__p")
		r.URL.Path = "/" + strings.TrimPrefix(p, "/")
		r.URL.RawPath = ""
		r.URL.RawQuery = q.Encode()
	}
}

func unavailable(w http.ResponseWriter, err error) {
	logger.Error("startup failed", "err", err)
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Retry-After", "2")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"type":"https://karina.local/problems/DEPENDENCY_UNAVAILABLE","title":"Service Unavailable","status":503,"error_code":"DEPENDENCY_UNAVAILABLE","detail":"service starting or misconfigured; not authorized"}`))
}

// Karina is the KARINA API function. The service is built once per instance; a failed start is
// retried on the next request rather than cached.
func Karina(w http.ResponseWriter, r *http.Request) {
	restorePath(r)
	karinaMu.Lock()
	h := karina
	if h == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		cfg, err := bootstrap.FromEnv()
		if err == nil {
			var k *bootstrap.Karina
			if k, err = bootstrap.NewKarina(ctx, cfg, logger.With("service", "karina")); err == nil {
				karina, h = k.Handler, k.Handler
			}
		}
		cancel()
		if err != nil {
			karinaMu.Unlock()
			unavailable(w, err)
			return
		}
	}
	karinaMu.Unlock()
	h.ServeHTTP(w, r)
}
