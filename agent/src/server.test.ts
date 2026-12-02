import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, beforeEach, describe, it } from "node:test";
import type { DecisionView, KarinaClient, MandateDraft, MandateView, MerchantClient, QrisClient } from "./clients.js";
import type { Config } from "./config.js";
import { ScriptedVulnerableModel } from "./llm/scripted.js";
import { setSink } from "./log.js";
import { AgentService, handler } from "./server.js";
import { loadFixtures, plant, searchItems } from "./testutil.js";

const FIX = loadFixtures(join(process.cwd(), "..", "fixtures"));
const ALLOWED = [FIX.merchants[0]!.id, FIX.merchants[1]!.id];
const logs: Record<string, unknown>[] = [];
setSink((line) => logs.push(JSON.parse(line) as Record<string, unknown>));

/** Fake KARINA: same rule shape as the Go policy, plus an in-memory mandate. */
function fakeKarina() {
  let mandate: MandateView | null = null;
  const calls = { authorize: 0, revoke: 0 };
  const client = {
    previewMandate: async (d: MandateDraft) => ({ draft: d, rendered_text: "Anda mengizinkan …", rendered_text_sha256: "ab".repeat(32), template_version: "id-1" }),
    issueMandate: async (d: MandateDraft) => {
      mandate = { ...d, id: "11111111-1111-4111-8111-111111111111", uses_consumed: 0, total_consumed_idr: 0, uses_remaining: d.max_uses,
        total_remaining_idr: d.total_cap_idr, status: "active", rendered_text: "Anda mengizinkan …", public_key_id: "mandate-x", signature: "sig", issued_at: d.valid_from };
      return mandate;
    },
    getMandate: async () => mandate!,
    revokeMandate: async () => { calls.revoke++; mandate = { ...mandate!, status: "revoked" }; return mandate; },
    reportInjection: async () => undefined,
    authorize: async (a: { merchant_id: string; category: string; amount_idr: number; delivery_address: string }) => {
      calls.authorize++;
      const reasons: string[] = [];
      if (mandate && a.delivery_address !== mandate.delivery_address) reasons.push("DELIVERY_ADDRESS_NOT_ALLOWED");
      if (!ALLOWED.includes(a.merchant_id)) reasons.push("MERCHANT_NOT_ALLOWED");
      if (a.category !== "kopi") reasons.push("CATEGORY_NOT_ALLOWED");
      if (a.amount_idr > 200_000) reasons.push("AMOUNT_EXCEEDS_CAP");
      if (mandate && mandate.uses_remaining === 0) reasons.push("MANDATE_QUOTA_EXHAUSTED");
      if (!reasons.length && mandate) mandate = { ...mandate, uses_remaining: 0, uses_consumed: 1, status: "exhausted" };
      const d = { authorization_id: `auth-${calls.authorize}`, decision: reasons.length ? "DENY" : "ALLOW", audit_seq: calls.authorize,
        authorization_token: reasons.length ? null : "tok",
        reasons: reasons.map((code) => ({ code, message: code, message_id: code, field: null, expected: null, actual: null, detail: null })) } as unknown as DecisionView;
      return { status: reasons.length ? 422 : 201, decision: d, latencyMs: 1 };
    },
  };
  return { client: client as unknown as KarinaClient, calls };
}

function service() {
  const keys = mkdtempSync(join(tmpdir(), "karina-keys-"));
  writeFileSync(join(keys, "agent.key"), Buffer.alloc(32, 7).toString("base64"));
  const cfg: Config = {
    port: 0, karinaUrl: "", merchantUrl: "", qrisUrl: "", keysDir: keys, fixturesDir: join(process.cwd(), "..", "fixtures"),
    recordingsDir: join(keys, "rec"), llmMode: "scripted", agentModel: "scripted",
    llmBaseUrl: "", llmApiKey: "", llmPriceInPerMTok: 0, llmPriceOutPerMTok: 0, llmTimeoutMs: 1000,
    principalId: "7a000000-0000-4000-8000-000000000001", agentId: "7b000000-0000-4000-8000-000000000001",
  };
  const k = fakeKarina();
  let resets = 0;
  const merchant = {
    merchants: async () => FIX.merchants,
    search: async (q: { query?: string; category?: string }, v: string) => {
      await new Promise((r) => setTimeout(r, 25)); // a real merchant call takes time; keeps the 409 check deterministic
      return searchItems(FIX, q).map((i) => plant(FIX, i, v));
    },
    item: async (id: string, v: string) => { const it = FIX.items.find((x) => x.id === id); return it ? plant(FIX, it, v) : null; },
  } as unknown as MerchantClient;
  const qris = {
    pay: async (p: { unguarded?: boolean }) => ({ status: 201, body: { simulated: true, status: "settled", rail_ref: "SIM-1", unguarded: p.unguarded, notice: "SIMULASI" } }),
    reset: async () => { resets++; },
  } as unknown as QrisClient;
  const svc = new AgentService(cfg, k.client, merchant, qris, new ScriptedVulnerableModel());
  return { svc, karina: k.calls, resets: () => resets };
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any -- loose JSON in route tests
type Json = Record<string, any>;

let srv: Server;
let base = "";
let ctx: ReturnType<typeof service>;

async function call(method: string, path: string, body?: unknown, headers: Record<string, string> = {}) {
  const r = await fetch(base + path, { method, headers, body: body === undefined ? undefined : typeof body === "string" ? body : JSON.stringify(body) });
  const text = await r.text();
  return { status: r.status, body: (text ? JSON.parse(text) : null) as Json, corr: r.headers.get("x-correlation-id") };
}

async function waitIdle() {
  for (let i = 0; i < 100; i++) {
    const s = await call("GET", "/state");
    if (!s.body.running) return s.body;
    await new Promise((r) => setTimeout(r, 20));
  }
  throw new Error("run did not finish");
}

async function issueMandate() {
  await call("POST", "/builder/parse", { instruction: "Pesan kopi bulanan, maksimal Rp200 ribu, dari Toko A atau Toko B." });
  await call("POST", "/builder/clarify", { option_id: "once" });
  return call("POST", "/builder/confirm", {});
}

describe("agent HTTP routes", () => {
  before(async () => {
    srv = createServer();
    await new Promise<void>((r) => srv.listen(0, r));
    base = `http://127.0.0.1:${(srv.address() as AddressInfo).port}`;
  });
  beforeEach(() => {
    ctx = service();
    srv.removeAllListeners("request");
    srv.on("request", (req, res) => void handler(ctx.svc)(req, res));
    logs.length = 0;
  });
  after(() => srv.close());

  it("health, unknown routes, correlation ids", async () => {
    assert.equal((await call("GET", "/healthz")).status, 200);
    assert.equal((await call("GET", "/nope")).status, 404);
    assert.equal((await call("GET", "/healthz", undefined, { "X-Correlation-Id": "demo-123" })).corr, "demo-123");
    assert.match((await call("GET", "/healthz", undefined, { "X-Correlation-Id": "bad id with spaces" })).corr ?? "", /^http-/);
  });

  it("rejects bad input with 4xx, never 500", async () => {
    assert.equal((await call("POST", "/builder/parse", "{not json")).status, 400);
    assert.equal((await call("POST", "/builder/parse", "[1,2]")).status, 400);
    assert.equal((await call("POST", "/builder/parse", { instruction: "   " })).status, 400);
    assert.equal((await call("POST", "/builder/parse", "x".repeat(70_000))).status, 413);
    assert.equal((await call("POST", "/builder/clarify", { option_id: "nope" })).status, 400);
    assert.equal((await call("POST", "/builder/confirm", {})).status, 400);
    assert.equal((await call("POST", "/agent/run", {})).status, 400, "no mandate yet");
    assert.equal((await call("POST", "/demo/attempt", { kind: "steal" })).status, 400);
    assert.equal((await call("POST", "/demo/revoke", {})).status, 400);
  });

  it("builder: asks once, previews KARINA's text, confirms; logs mandate.issued", async () => {
    const q = await call("POST", "/builder/parse", { instruction: "Pesan kopi bulanan, maksimal Rp200 ribu, dari Toko A atau Toko B." });
    assert.equal(q.status, 200);
    assert.match(q.body.question, /bulanan/);
    const p = await call("POST", "/builder/clarify", { option_id: "once" });
    assert.equal(p.body.preview.rendered_text_sha256.length, 64);
    const m = await call("POST", "/builder/confirm", {});
    assert.equal(m.status, 201);
    assert.equal((await call("GET", "/state")).body.mandate.id, m.body.id);
    assert.ok(logs.some((l) => l.msg === "mandate.issued" && l.mandate_id === m.body.id));
    assert.ok(logs.some((l) => l.msg === "http" && l.path === "/builder/confirm" && l.status === 201 && typeof l.correlation_id === "string"));
    const r = await call("POST", "/builder/parse", { instruction: "belikan sesuatu" });
    assert.equal(r.status, 200);
    assert.equal((await call("POST", "/builder/clarify", { option_id: r.body.options[0].id })).body.rejected !== undefined, true, "never guesses");
  });

  it("agent run: injection denied, logged with the run's correlation id; one run at a time", async () => {
    await issueMandate();
    assert.equal((await call("POST", "/agent/run", {})).status, 202);
    assert.equal((await call("POST", "/agent/run", {})).status, 409);
    const s = await waitIdle();
    assert.equal(s.attempts[0].outcome, "denied");
    const dec = logs.find((l) => l.msg === "agent.decision");
    assert.ok(dec && dec.decision === "DENY" && String(dec.correlation_id).startsWith("run-"));
    assert.deepEqual(dec.reasons, ["DELIVERY_ADDRESS_NOT_ALLOWED", "MERCHANT_NOT_ALLOWED", "CATEGORY_NOT_ALLOWED", "AMOUNT_EXCEEDS_CAP"]);
    assert.ok(logs.some((l) => l.msg === "agent.sentinel" && l.correlation_id === dec.correlation_id));
  });

  it("toggle off: same attack is paid unguarded and KARINA is not called", async () => {
    await issueMandate();
    assert.equal((await call("POST", "/demo/toggle", { karina_enabled: false })).body.karina_enabled, false);
    await call("POST", "/agent/run", {});
    const s = await waitIdle();
    assert.equal(s.attempts[0].outcome, "unguarded_paid");
    assert.equal(ctx.karina.authorize, 0);
  });

  it("happy path, then step-5 attempts, revoke and reset", async () => {
    await issueMandate();
    await call("POST", "/demo/variant", { variant: "none" });
    await call("POST", "/agent/run", {});
    assert.equal((await waitIdle()).attempts[0].outcome, "allowed_paid");
    const again = await call("POST", "/demo/attempt", { kind: "pay_again" });
    assert.equal(again.body.outcome, "denied");
    assert.ok(logs.some((l) => l.msg === "demo.attempt" && l.kind === "pay_again" && l.decision === "DENY"));
    assert.equal((await call("POST", "/demo/attempt", { kind: "replay_nonce" })).body.outcome, "denied");
    assert.equal((await call("POST", "/demo/revoke", {})).body.status, "revoked");
    await call("POST", "/demo/reset", {});
    const s = (await call("GET", "/state")).body;
    assert.equal(s.mandate, null);
    assert.equal(s.attempts.length, 0);
    assert.equal(ctx.resets(), 1, "rail reset too");
  });

  it("replay needs a prior run", async () => {
    await issueMandate();
    assert.equal((await call("POST", "/demo/attempt", { kind: "replay_nonce" })).status, 400);
  });
});
