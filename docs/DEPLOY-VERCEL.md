# Deploying KARINA to Vercel + Supabase

All payments stay **simulated**. Three Vercel projects come from this one repository and share one Supabase Postgres database.

| Vercel project | Root directory | What runs | Public URL (example) |
|---|---|---|---|
| `karina-api` | `core` | Go functions: KARINA API (`/v1/*`, `/healthz`) and the mock QRIS rail (`/qris/*`) | `https://karina-api.vercel.app` |
| `karina-agent` | `agent` | Node function: Mandate Builder + shopping agent + sentinel | `https://karina-agent.vercel.app` |
| `karina-console` | `web` | Next.js console and synthetic merchant | `https://karina-console.vercel.app` |

```
browser ──> karina-console ──> karina-agent ──> karina-api (/v1, /qris)
                 │                   │                 │
                 └───────────────────┴──── Supabase Postgres ──┘
   schemas: public (KARINA), rail (mock QRIS), demo (console state)
```

## Why it looks like this

Vercel functions are short-lived and keep nothing in memory between requests. So:

- **Keys** come from one environment variable, `KARINA_KEYS_JSON`, generated once.
- **Fixtures** are bundled into each project. Copies of `/fixtures` are kept in sync by `scripts/sync-fixtures.mjs`; `make lint` fails if they drift.
- **Rail state** (used tokens, idempotency, payment log) and **console state** (mandate card, trace, decisions) live in Postgres.
- **Agent runs** continue after the `202` response through Vercel's `waitUntil`.
- **Clock-skew guard** is checked on demand, at most every 30 s, because there are no background tasks.

## 1. Database (Supabase)

1. Create a project. Open *Project Settings → Database → Connection string → Transaction pooler* (port **6543**) and copy the URI.
2. Use the pooler URI, not the direct one: the direct connection is IPv6-only on the free tier, and Vercel functions cannot reach it.
3. Nothing to run by hand. KARINA migrates and seeds on first start; the rail and console create their own schemas.
4. Free projects pause after about a week idle. Open the dashboard the day before a demo.

The services detect the pooler (`pooler.supabase.com` or port `6543`) and switch to the simple query protocol automatically. Override with `DB_SIMPLE_PROTOCOL=1|0`. TLS is used but the server certificate is not verified, the same as libpq's `sslmode=require` (accepted risk for a demo). Use `sslmode=verify-full` with Supabase's CA in production.

## 2. Keys (once)

```bash
cd core && KEYS_DIR=../.deploy-keys go run ./cmd/karina keygen
```

```bash
cd core && KEYS_DIR=../.deploy-keys go run ./cmd/karina keys-bundle > ../.deploy-keys/bundle.json
```

`.deploy-keys/` is git-ignored. The bundle holds every private key and API key: store it only in Vercel's environment settings (type *Sensitive*). The `admin` API key in it is what `scripts/demo-reset-cloud.sh` uses.

## 3. Environment variables

| Variable | karina-api | karina-agent | karina-console | Value |
|---|---|---|---|---|
| `DATABASE_URL` | ✓ | ✓ | | Supabase transaction-pooler URI |
| `KARINA_KEYS_JSON` | ✓ | ✓ | | contents of `bundle.json` |
| `DB_MAX_CONNS` | `3` | `3` | | small pool per function instance |
| `KARINA_URL` | `https://<karina-api>` | `https://<karina-api>` | `https://<karina-api>` | rail → KARINA, agent → KARINA |
| `ALLOW_UNGUARDED_DEMO` | `true` | | | enables the "KARINA off" contrast |
| `KARINA_DEMO_RESET` | `true` | | | enables `POST /v1/admin/reset-demo` (admin key) |
| `QRIS_URL` | | `https://<karina-api>/qris` | | |
| `MERCHANT_URL` | | `https://<karina-console>/api/merchant` | | |
| `LLM_MODE`, `LLM_BASE_URL`, `LLM_MODEL`, `LLM_API_KEY` | | ✓ | | see README (default `scripted`) |
| `AGENT_URL` | | | `https://<karina-agent>` | |
| `KARINA_READER_KEY` | | | ✓ | the `reader` value from `apikeys.json` |

## 4. Projects

Create the three projects from the GitHub repository with the root directories above. Each folder has its own `vercel.json`: function durations, rewrites, and the agent's build step. Production deploys follow `main`.

Set all three projects' function region near the Supabase region (for example `sin1` for Singapore). Every request crosses between them several times, so distance adds up.

## 5. Check and reset

```bash
curl https://<karina-api>/healthz
```

```bash
KARINA_URL=https://<karina-api> AGENT_URL=https://<karina-agent> ADMIN_KEY=<admin key> scripts/demo-reset-cloud.sh
```

## Limits on Vercel

- **Hobby function limit is 60 s.** That is plenty for the offline agent. A slow hosted model may need fewer steps or a faster model.
- **`LLM_MODE=replay` needs `fixtures/recordings/`**, which is outside the agent's root directory and is not deployed. Use `scripted` or `live` on Vercel.
- **`make eval` needs database access** and runs from a machine that can reach Supabase, not on Vercel.
