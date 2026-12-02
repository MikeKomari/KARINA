package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mikekomari/karina/core/internal/signing"
)

func TestServerlessEntryPoints(t *testing.T) {
	db := os.Getenv("KARINA_TEST_DATABASE_URL")
	if db == "" {
		db = "postgres://postgres@localhost:5433/karina_test?sslmode=disable"
	}
	dir := t.TempDir()
	for _, n := range []string{"mandate", "token", "checkpoint", "rail", "agent", "agent2"} {
		if err := signing.GenerateFiles(dir, n); err != nil {
			t.Fatal(err)
		}
	}
	api, _ := json.Marshal(map[string]string{"issuer": "i", "agent": "a", "rail": "r", "sentinel": "s", "reader": "rd", "admin": "ad"})
	if err := os.WriteFile(filepath.Join(dir, "apikeys.json"), api, 0o600); err != nil {
		t.Fatal(err)
	}
	// Serverless configuration: keys as one env value, no keys directory.
	names := []string{"apikeys.json"}
	for _, n := range []string{"mandate", "token", "checkpoint", "rail", "agent", "agent2"} {
		names = append(names, n+".key", n+".pub")
	}
	bundle, err := signing.BundleFromDir(dir, names)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEYS_DIR", filepath.Join(dir, "does-not-exist"))
	t.Setenv(signing.EnvBundleVar, string(bundle))

	// Misconfigured start: 503, not cached.
	t.Setenv("DATABASE_URL", "")
	w := httptest.NewRecorder()
	Karina(w, httptest.NewRequest("GET", "/api/karina?__p=/healthz", nil))
	if w.Code != 503 {
		t.Fatalf("missing DATABASE_URL should be 503, got %d", w.Code)
	}

	t.Setenv("DATABASE_URL", db)
	for _, path := range []string{"/api/karina?__p=/healthz", "/healthz", "/api/karina?__p=/v1/keys&x=1"} {
		w = httptest.NewRecorder()
		Karina(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	w = httptest.NewRecorder()
	Karina(w, httptest.NewRequest("GET", "/api/karina?__p=/v1/audit", nil))
	if w.Code != 401 {
		t.Fatalf("auth must still apply behind the rewrite, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	Qris(w, httptest.NewRequest("GET", "/api/qris?__p=/qris/healthz", nil))
	if w.Code != 200 {
		t.Fatalf("qris health: %d %s", w.Code, w.Body.String())
	}
}
