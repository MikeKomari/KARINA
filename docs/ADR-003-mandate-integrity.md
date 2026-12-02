# ADR-003 — Mandate integrity: canonical form, atomic quota, clock, audit chain

**Status:** Proposed · **Date:** 2026-12-01

The brief requires these decisions to be recorded. They are grouped because they fail together: a signature is only as good as its byte format, a cap only as good as its concurrency control, a window only as good as its clock.

## 1. Canonical serialization for signing

**Decision:** a fixed, versioned, length-prefixed binary encoding — not JSON.

```
"KARINA-MANDATE-v1\x00"              domain tag (a mandate signature can never verify as a token or audit checkpoint)
then fields in this fixed order, each as: 1-byte field tag + value
  uuid        16 raw bytes
  int64       8 bytes big-endian (two's complement)
  timestamp   int64 big-endian, microseconds since Unix epoch, UTC
  string      uint32 big-endian length + UTF-8 bytes (NFC-normalised, validated on input)
  bytes       uint32 big-endian length + raw bytes
  list        uint32 count + items, sorted ascending by encoded bytes; duplicates rejected at validation
field order: version, id, principal_id, agent_id, merchant_allowlist, category_allowlist,
             amount_cap_idr, total_cap_idr, max_uses, valid_from, valid_until, nonce,
             public_key_id, rendered_text_sha256, issued_at
version 2 appends: delivery_address (tag 0x10). Version-1 mandates keep their exact bytes, so old signatures stay valid.
```

The agent's request (`KARINA-AUTHREQ-v2`) also signs `delivery_address` (tag 0x0A), and the authorization token (`KARINA-TOKEN-v2`) binds `SHA-256(normalized address)` (tag 0x07). Added after Phase 0 to close THREAT-MODEL T-12.

**Signed:** everything the human agreed to, plus identity and replay fields.
**Not signed:** `uses_consumed`, `total_consumed_idr`, `status`, `signature`. These are *state*, protected by the database transaction and the audit chain, not by the signature. B6's property test therefore covers every **signed** field.

| Alternative | Why not |
|---|---|
| JSON with sorted keys | Key order is only one trap. Number formatting (`1e5` vs `100000`), int64 above 2^53 in JS, Unicode escaping, whitespace — each is a cross-language mismatch waiting to happen. |
| RFC 8785 (JCS) | Correct but encodes numbers as IEEE doubles, so int64 money must become strings; needs a library in both Go and TS. |
| Protobuf | Not guaranteed deterministic across implementations. |
| **Chosen** | ~80 lines in any language, no dependencies, nothing to interpret. Golden test vectors checked in for Go and TS. |

**Trap avoided:** Go timestamps carry nanoseconds, Postgres stores microseconds. All times are truncated to microseconds *before* signing, or the signature breaks after one database round trip.

`rendered_text_sha256` binds the signature to the exact Indonesian sentence the human confirmed (see ADR-001).

## 2. Atomic quota consumption

**Decision:** one transaction, conditional `UPDATE`, never read-then-write.

```sql
BEGIN;
INSERT INTO idempotency_record ...;                  -- duplicate key -> return stored response
INSERT INTO authorization_request ...;               -- UNIQUE(mandate_id, request_nonce) -> NONCE_REPLAYED
SELECT ... FROM mandate WHERE id = $1;               -- snapshot for signature + static checks (no lock)
-- Go: verify signatures, evaluate all constraints with `now` (pure function)
-- only if no violation so far:
UPDATE mandate
   SET uses_consumed      = uses_consumed + 1,
       total_consumed_idr = total_consumed_idr + $amount,
       status = CASE WHEN uses_consumed + 1 = max_uses
                       OR total_consumed_idr + $amount = total_cap_idr
                     THEN 'exhausted' ELSE status END
 WHERE id = $1
   AND status = 'active'
   AND uses_consumed < max_uses
   AND total_consumed_idr + $amount <= total_cap_idr
   AND $now >= valid_from AND $now < valid_until
RETURNING uses_consumed, total_consumed_idr;
-- 0 rows -> re-read the row, attach MANDATE_QUOTA_EXHAUSTED and/or TOTAL_EXCEEDS_CAP
--           (or MANDATE_REVOKED if revoked in between), outcome DENY
INSERT INTO authorization_decision ...; INSERT INTO decision_reason ...;
-- audit append (section 4)
COMMIT;
```

Why it holds: Postgres row locking makes concurrent `UPDATE`s on the same row queue up; each re-checks the `WHERE` against the committed value. With `max_uses = 1`, exactly one of 50 parallel requests gets 1 row back. Isolation level: READ COMMITTED is sufficient for this pattern; no `SERIALIZABLE` retry loop needed.

`total_consumed_idr` is **added to the brief's model** — without it `total_cap_idr` cannot be enforced.

## 3. Clock source and skew

**Decision:** the Go service's clock is the only clock. Client-supplied times are never used for any check.

- `now` is read **once per request**, truncated to microseconds, and passed both to the pure evaluator and as `$now` into the SQL guard, so the decision and the database agree on one instant.
- Window semantics: `valid_from <= now < valid_until`. **No grace period** — fail closed.
- Issuance accepts a `valid_from` up to **15 minutes in the past**, so a human has time to read and confirm the rendered text (times are shown to the minute). Decided during build; 60 s was too short for a real person.
- Skew guard: at startup and every 30 s, the service compares its clock with Postgres `now()`. If the difference exceeds **2 s**, `/healthz` reports `degraded` and the PEP returns `503` for all decisions (fail closed) until it recovers.
- `expired` is computed at read time from the same clock; no background job is needed for correctness.
- Containers rely on host NTP. Display uses WIB (Asia/Jakarta); storage is UTC.

## 4. Audit hash chain

```
payload_hash = SHA-256(payload_canonical)
entry_hash   = SHA-256("KARINA-AUDIT-v1\x00" || u64be(seq) || prev_hash || payload_hash || i64be(created_at_us))
prev_hash    = entry_hash of seq-1   (32 zero bytes for seq 1)
```

This extends the brief's `hash(prev_hash || canonical(payload))` by also covering `seq` and `created_at`, so re-ordering or back-dating a row is detected too.

- `payload_canonical` is stored as `bytea` — Postgres `jsonb` re-orders keys and is not byte-stable.
- Appends are serialised by locking a single `audit_head` row (`SELECT ... FOR UPDATE`) inside the decision transaction, giving a gapless `seq`. **Accepted cost:** all decisions are globally serialised on that lock. At ~1–2 ms held per transaction that is a ceiling of roughly 500–1000 decisions/s — far above demo needs; partition chains per mandate if it ever matters.
- The app database role has `INSERT, SELECT` only on `audit_entry`; a trigger rejects `UPDATE`/`DELETE`.
- **Honest limit:** a hash chain detects edits to a row; it does not stop someone with full database access from rewriting *every* row after the edit. Mitigation: every 100 entries (and on demand) KARINA signs the head hash with a separate checkpoint key; `/v1/audit/verify` checks the latest checkpoint. For production, also publish checkpoints outside the database. This is a hash chain in Postgres — not a blockchain.
