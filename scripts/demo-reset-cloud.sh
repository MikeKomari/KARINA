#!/usr/bin/env bash
# Resets a deployed demo (Vercel): wipes mandates, decisions and the audit chain in KARINA,
# then the console state and the rail. Needs KARINA_URL, AGENT_URL and ADMIN_KEY.
set -euo pipefail
: "${KARINA_URL:?set KARINA_URL}" "${AGENT_URL:?set AGENT_URL}" "${ADMIN_KEY:?set ADMIN_KEY (admin entry of apikeys.json)}"
start=$(date +%s)
curl -fsS -X POST -H "X-Api-Key: $ADMIN_KEY" "$KARINA_URL/v1/admin/reset-demo" >/dev/null
curl -fsS -X POST "$AGENT_URL/demo/reset" >/dev/null
echo "demo reset in $(( $(date +%s) - start ))s"
