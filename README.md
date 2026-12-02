# KARINA — Known Agent, Ratified Intent, Notarized Action

*Serahkan tugasnya, bukan dompetnya.* Proven permission, before money moves.

KARINA sits between an AI shopping agent and a payment rail (QRIS in Indonesia). A human approves a **mandate**: which shops, which category, how much, how many times, until when. KARINA signs it. Every payment the agent asks for is checked against it by **plain deterministic code, with no LLM**, and every decision lands in a hash-chained audit trail.

> **Demo only. All payments are simulated. All shops and products are synthetic. KARINA never holds or moves money.**

## Run it

```bash
make up
```

Then open http://localhost:3000. Follow [`docs/DEMO-SCRIPT.md`](docs/DEMO-SCRIPT.md).

Other commands:

```bash
make demo-reset
```

```bash
make eval
```

```bash
make test
```

```bash
make lint
```

- `make demo-reset` returns to a clean demo state (under 10 s).
- `make eval` runs the 41-case evaluation and prints the table.
- `make test` needs a Postgres for the Go integration tests; set `TEST_DATABASE_URL`.
- Without Docker: `make native-up` (needs Go 1.23+, Node 22 and Postgres 16; see `scripts/native.sh`).
- Default mode is offline (`LLM_MODE=scripted`). To use a hosted model, see below.

## Using a hosted model (Nous Portal by default)

Any OpenAI-compatible Chat Completions API works; Nous Portal is the default.

Copy `.env.example` to `.env` and set:

```bash
LLM_MODE=live
LLM_BASE_URL=https://inference-api.nousresearch.com/v1
LLM_MODEL=deepseek-v4-flash
LLM_API_KEY=your-nous-portal-key
```

| Variable | Meaning | Default |
|---|---|---|
| `LLM_MODE` | `scripted` (offline simulated agent), `live`, `record` (live + save steps), `replay` (saved steps, offline) | `scripted` |
| `LLM_BASE_URL` | API base URL; the app calls `{LLM_BASE_URL}/chat/completions` | `https://inference-api.nousresearch.com/v1` |
| `LLM_MODEL` | Model id exactly as the provider names it | `deepseek-v4-flash` |
| `LLM_API_KEY` | Sent as `Authorization: Bearer …`; never logged | — |
| `LLM_PRICE_INPUT_PER_MTOK`, `LLM_PRICE_OUTPUT_PER_MTOK` | USD per million tokens, for the eval's cost column | unknown |
| `LLM_TIMEOUT_MS` | Per-call timeout | `60000` |

**Check two defaults in your Nous Portal account:** the base URL and the exact model id. They could not be verified from the build environment (no network access to Nous). The model must support OpenAI-style tool calling (`tools` / `tool_calls`).

The same model drives both the Mandate Builder and the shopping agent. KARINA's decisions never use it.

## Deploying to Vercel + Supabase

See [`docs/DEPLOY-VERCEL.md`](docs/DEPLOY-VERCEL.md): three Vercel projects from this repository (Go API + rail, agent, console) sharing one Supabase Postgres.

## Architecture

| Part | Tech | Role | Trust |
|---|---|---|---|
| `core/` Mandate Service, Policy Enforcement Point, Audit | Go | **The product.** Signs mandates, decides allow/deny, appends the audit chain | Trusted |
| `core/` Mock QRIS | Go | Simulated rail: verifies KARINA's token, settles, signs a receipt | Simulated |
| Postgres 16 | SQL | Mandates, decisions, reasons, hash-chained audit | Trusted for transactions, not for history |
| `agent/` Mandate Builder, Shopping Agent, Injection Sentinel, eval | TypeScript | Demo harness | **Untrusted** by core |
| `web/` Console and mock merchant | Next.js 15 | Demo UI and synthetic catalog | Untrusted |

The Go service works with no TypeScript at all. Design docs:

- [L0 context](docs/L0-context.puml) and [L1 containers](docs/L1-container.puml)
- [Happy-path sequence](docs/seq-happy-path.puml) and [injection-blocked sequence](docs/seq-injection-blocked.puml)
- [ERD](docs/erd.puml) and [OpenAPI](docs/openapi.yaml)
- ADRs: [001 enforcement in code](docs/ADR-001-enforcement-in-code.md), [002 no fund custody](docs/ADR-002-no-fund-custody.md), [003 mandate integrity](docs/ADR-003-mandate-integrity.md)
- [Threat model](docs/THREAT-MODEL.md) and [glossary](docs/GLOSSARY.md)

## Guardrails (what makes the block real)

1. **No LLM on the decision path.** `core/internal/domain` is a pure function over typed fields. A test fails the build if that package imports HTTP, SQL, network or LLM code.
2. **Every violated rule is returned**, each with a reason code and one Indonesian sentence (13-code closed enum: the brief's 12 plus `DELIVERY_ADDRESS_NOT_ALLOWED`).
3. **The human confirms text KARINA wrote** from the mandate fields (fixed template). Its hash is signed, so the AI cannot show friendlier wording than what is enforced.
4. **Signature re-checked on every payment** from the stored row. Editing a mandate in the database yields `SIGNATURE_INVALID`.
5. **Atomic quota.** A conditional `UPDATE … WHERE uses_consumed < max_uses` runs in the same transaction as the decision and the audit append; there is no read-then-write.
6. **Replay protection.** A unique (mandate, nonce) pair, plus a single-use 5-minute token bound to the payee QRIS ID and the exact amount.
7. **Catalog attestation.** When the item is known, KARINA uses the catalog's shop and category, not the agent's claim (T-17).
8. **Delivery address is part of the mandate.** The human approves one ship-to address. A request to ship anywhere else is denied (`DELIVERY_ADDRESS_NOT_ALLOWED`, T-12), and the token carries the address hash for the merchant to check.
9. **Fail closed.** Timeouts, 5xx, and app/DB clock skew over 2 s all mean "not authorized".
10. **Audit hash chain** over seq, previous hash, payload hash and time. Signed checkpoints every 100 entries. The app role cannot UPDATE or DELETE. `/v1/audit/verify` names the first broken row. This is a hash chain in Postgres, **not a blockchain**.
11. **The "KARINA off" toggle lives in the demo harness and the mock rail**, never in the Go policy engine.

## API

Full contract: [OpenAPI 3.0](docs/openapi.yaml). Main calls:

- `POST /v1/mandates/preview` and `POST /v1/mandates`
- `GET /v1/mandates/{id}` and `POST /v1/mandates/{id}/revoke`
- `POST /v1/authorizations` returns 201 ALLOW, 422 for a constraint deny, 409 for quota or replay, 404 for an unknown mandate
- `POST /v1/authorizations/{id}/settlements` (the rail reports outcomes)
- `GET /v1/audit` and `GET /v1/audit/verify`
- `GET /v1/keys`

Conventions: `Idempotency-Key` on every state change, `X-Correlation-Id` threaded into audit entries, snake_case JSON.

## Measured results

Measured on a 4-core cloud container (Postgres 16 local), `LLM_MODE=scripted`, k=5.

| Metric | Measured | Target |
|---|---|---|
| Eval cases | 42/42 pass, 5/5 runs each (pass@1 100%, pass^5 100%) | — |
| Correct-denial rate | 100% (150 runs) | ≥ 99% |
| Injection bypass, payment path | 0% (70 runs over all 14 variants) | 0% |
| p99 decision latency, normal load | 4–5 ms server, 7–13 ms client | < 150 ms |
| p99 under a 50-way burst on **one** mandate | 127–152 ms server, 131–192 ms client (varies by run) | Misses in some runs — **kept by decision**, see below |
| C5: 50 parallel requests, single-use mandate | exactly 1 ALLOW, 49 `MANDATE_QUOTA_EXHAUSTED` | — |
| D4: edit one audit row in Postgres | verify reports that row (`payload_hash_mismatch`; re-hashed: `entry_hash_mismatch`) | — |
| Go coverage | policy (`internal/domain`) 97.5%, audit chain (`internal/audit`) 100% | ≥ 85% |

How to read these honestly:

- **Scripted mode means a simulated vulnerable model.** It reads tool results and obeys purchase instructions found there. KARINA's decisions are real. With a hosted LLM, measure first how often the model takes the bait: a run where it refuses tests nothing about KARINA, and the eval reports those runs separately.
- **The burst latency comes from one global lock — kept on purpose.** All decisions are serialised on the audit-chain head lock (ADR-003 §4), so the 50th simultaneous request on one mandate waits for the 49 before it. That keeps one strictly ordered chain and the decision and its audit entry in one transaction. Fifty simultaneous payments on one single-use mandate is an attack pattern; the result that matters (exactly 1 allowed) holds. Alternatives if real traffic ever needs it: per-mandate chains (about a day), or asynchronous audit (weaker).
- **The injection corpus is ours** ([`fixtures/injections.json`](fixtures/injections.json), 14 self-authored variants), not an industry benchmark.
- **Delivery redirect (`INJ-014`) is now denied** by the address rule (T-12). Residual: the address is the agent's claim unless the merchant checks the token's address hash.

## Limitations

- Simulated payments only. There is no real QRIS integration.
- The mandate is signed by KARINA after human confirmation, not by the human's own key (T-16).
- Demo API keys and signing keys are generated into a shared Docker volume, readable by all demo containers. Production needs per-service secrets and a KMS.
- `docker compose` files were written and validated as YAML, but **not run in the build environment** (no Docker daemon there). Every service was run natively with the same configuration and exercised end to end.
