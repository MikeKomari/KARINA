# ADR-001 — Payment enforcement is deterministic code, not an LLM

**Status:** Proposed · **Date:** 2026-12-01

## Context
An AI agent reads untrusted content (catalogs, reviews) and then asks to pay. Anything that reads untrusted text can be steered by it. If the component deciding "may this payment happen?" reads text, an attacker can write text that changes its answer.

## Decision
The allow/deny decision is made by the **Policy Enforcement Point (PEP)**, a pure Go function:

```
decide(mandate, request, now) -> (outcome, []reason_code)
```

- Inputs are typed fields only: ids, integers, enums, timestamps. No free text reaches the function. `item_description` is stored for display and is never evaluated.
- No LLM, no prompt, no network call inside the function. Same inputs always produce the same output.
- Every constraint is checked and every failure is returned (not just the first).
- The only state change, quota consumption, is a conditional SQL `UPDATE` in the same transaction (see ADR-003).

LLMs remain where they add value and where a mistake is recoverable:

| Component | Uses LLM | Why it's safe |
|---|---|---|
| Mandate Builder | Yes — parse Indonesian into a draft | The human confirms text **rendered by KARINA from the fields with a fixed template**, not text written by the LLM. KARINA checks the hash of what was shown. A wrong parse is visible before signing. |
| Shopping Agent | Yes — plan and shop | Its output is only a *request*. It holds no authority. |
| Injection Sentinel | Optional classifier | Advisory. Logs, never gates. |
| PEP | **No** | It is the authority. |

## Alternatives considered

| Option | How it works | Why not |
|---|---|---|
| **A. LLM-as-judge** | A second model reviews each payment against the user's instruction | Same attack surface as the agent: the judge reads the attacker's text too. Non-deterministic (cannot prove the same request gets the same answer), adds 0.5–3 s and a per-call cost, and cannot be audited as "rule X failed". A 99% catch rate still means 1 in 100 attacks pays. |
| **B. Post-hoc anomaly detection** | Let payments through, score them after, reverse the bad ones | Money has already moved. QRIS and bank transfers are effectively final; reversal depends on the merchant. Detection is useful for monitoring, not as the control. |
| **Chosen: deterministic code** | Fixed rules over typed fields | Cannot be talked out of a rule. Fast (target p99 < 150 ms end-to-end, evaluation itself < 1 ms). Every deny is explainable with a code. |

## Consequences
- **Good:** prompt injection on the payment path is reduced to "can the attacker get a request that is *inside* the mandate?" The blast radius is bounded by what the human signed.
- **Cost:** expressiveness is limited to what the mandate schema can say. "Only buy if the reviews are good" is not enforceable here — that stays the agent's job, and its failure is bounded by caps.
- **Residual risk (accepted, explicit):** an attack that stays *inside* the mandate (e.g. buys the worst coffee at Toko A for Rp199.000) is allowed. KARINA bounds damage; it does not judge taste. Delivery address is not in the mandate yet — see THREAT-MODEL T-12.
- **Rule for reviewers:** any PR that adds a network call, model call, or free-text field to the `policy` package is rejected. Enforced by a lint/test that checks the package's imports.
