# ADR-002 — KARINA returns decisions; it never holds or moves money

**Status:** Proposed · **Date:** 2026-12-01

## Context
In Indonesia, holding customer funds or initiating fund transfers puts a company inside Bank Indonesia payment-system licensing (e.g. PJP categories under PBI 22/23/2020). That is a long, costly process and changes what the company is. KARINA's value is proof of authorization, not moving money.

## Decision
KARINA is an **authorization oracle**:

1. It answers one question: *is this specific payment covered by what the human signed?*
2. On ALLOW it returns a **single-use authorization token**, signed by KARINA, bound to the exact payee (merchant QRIS NMID), exact amount, and a 5-minute expiry.
3. The **payment rail** (in the demo: Mock QRIS) checks the token with KARINA's public key and executes the payment. The rail owns the money movement, settlement, refunds and its own compliance.
4. The rail reports the outcome back (`POST /v1/authorizations/{id}/settlements`) so the audit trail links "who authorized" to "what was paid".

KARINA stores no account numbers, card data, balances or credentials to any rail.

## Alternatives considered

| Option | Why not |
|---|---|
| **A. KARINA initiates the payment** (calls the bank/QRIS API on the agent's behalf) | Makes KARINA a payment initiator: licensing scope, holds rail credentials (high-value target), and couples the product to one rail. |
| **B. Escrow / wallet** (user tops up KARINA, KARINA pays out) | Full custody: e-money licensing, reconciliation, safeguarding. Months of work for no extra proof of intent. |
| **Chosen: decision + signed token** | Stays outside custody. Any rail that can verify an ed25519 signature can integrate. |

## Consequences
- **Good:** smaller regulatory footprint; smaller attack value (no money or rail credentials to steal); rail-agnostic.
- **Cost:** KARINA cannot *force* a rail to honour a deny. Protection holds only where the rail checks the token. This is the real adoption dependency — the pitch is to PJPs and aggregators, not end users.
- **Cost:** an ALLOW consumes quota even if the payment then fails at the rail. **Accepted for the demo** (fails closed: the human can issue a new mandate). Production option: release quota on a rail-signed `failed` report, guarded by the same conditional-update pattern.
- **Demo rule:** every payment is simulated. Mock QRIS stamps `simulated: true` on every response, KARINA rejects settlement reports where `simulated` is not `true`, and every screen shows "SIMULASI".
- This is a product position, not legal advice. A licensing opinion from Indonesian counsel is needed before any pilot with real money.
