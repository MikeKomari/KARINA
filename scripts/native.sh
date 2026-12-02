#!/usr/bin/env bash
# Runs the KARINA stack natively (no Docker). Used for development and as a venue fallback.
# Needs: Go 1.23+, Node 22, a PostgreSQL 16 database at $DATABASE_URL.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
RUN="${RUN_DIR:-$ROOT/.run}"
export DATABASE_URL="${DATABASE_URL:-postgres://postgres@localhost:5433/karina_dev?sslmode=disable}"
export KEYS_DIR="$ROOT/keys" FIXTURES_DIR="$ROOT/fixtures"
# Load .env (LLM settings etc.) if present; its values override the current environment.
if [ -f "$ROOT/.env" ]; then set -a; . "$ROOT/.env"; set +a; fi

up() {
  mkdir -p "$RUN"
  (cd "$ROOT/core" && go build -o "$RUN/karina" ./cmd/karina && go build -o "$RUN/mockqris" ./cmd/mockqris)
  "$RUN/karina" keygen
  (cd "$ROOT/agent" && npm ci --silent && npx tsc -p tsconfig.json)
  (cd "$ROOT/web" && npm ci --silent && NEXT_TELEMETRY_DISABLED=1 npx next build >/dev/null)
  ADDR=:8080 nohup "$RUN/karina" serve >"$RUN/karina.log" 2>&1 &
  echo $! >"$RUN/karina.pid"
  sleep 2
  ADDR=:8090 KARINA_URL=http://localhost:8080 ALLOW_UNGUARDED_DEMO=true nohup "$RUN/mockqris" >"$RUN/qris.log" 2>&1 &
  echo $! >"$RUN/qris.pid"
  (cd "$ROOT/web" && KARINA_URL=http://localhost:8080 AGENT_URL=http://localhost:8070 nohup npx next start -p 3000 >"$RUN/web.log" 2>&1 &)
  (cd "$ROOT/agent" && PORT=8070 KARINA_URL=http://localhost:8080 MERCHANT_URL=http://localhost:3000/api/merchant \
    QRIS_URL=http://localhost:8090 LLM_MODE="${LLM_MODE:-scripted}" nohup node dist/server.js >"$RUN/agent.log" 2>&1 &)
  echo "Console: http://localhost:3000  (logs in $RUN)"
}

down() {
  for p in "$RUN"/karina.pid "$RUN"/qris.pid; do
    if [ -f "$p" ]; then kill "$(cat "$p")" 2>/dev/null || true; fi
  done
  pkill -f "next start -p 3000" 2>/dev/null || true
  pkill -f "node dist/server.js" 2>/dev/null || true
}

"${1:-up}"
