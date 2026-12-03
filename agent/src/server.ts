import { randomBytes, randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import { requestPayment, runAgent, type Deps, type PaymentAttempt, type RunSummary, type TraceEvent } from "./agent.js";
import { applyPatch, build, extractIntentLLM, extractIntentRules, guardIntent, type Intent } from "./builder.js";
import { HttpError, idempotencyKey, KarinaClient, MerchantClient, QrisClient, type CatalogItem, type MandateView, type Merchant } from "./clients.js";
import { loadApiKeys, loadConfig, type Config } from "./config.js";
import injectionsData from "./fixtures/injections.json" with { type: "json" };
import seedData from "./fixtures/seed.json" with { type: "json" };
import { loadAgentKey } from "./keys.js";
import { makeProvider } from "./llm/index.js";
import type { LLMProvider } from "./llm/types.js";
import { log } from "./log.js";
import { MemoryStateStore, PgStateStore, type PendingBuild, type RunRecord, type StateStore } from "./state.js";

const INJECTIONS = (injectionsData as { variants: { id: string; technique: string; known_gap: boolean }[] }).variants
  .map(({ id, technique, known_gap }) => ({ id, technique, known_gap }));
const PRINCIPALS = (seedData as { principals: { id: string; default_delivery_address?: string }[] }).principals;

export class AgentService {
  private merchantsCache: Merchant[] | null = null;
  private deliveryAddress: string;

  constructor(
    private cfg: Config,
    private karina: KarinaClient,
    private merchant: MerchantClient,
    private qris: QrisClient,
    private llm: LLMProvider,
    readonly store: StateStore = new MemoryStateStore(),
    private agentKeyName = "agent",
  ) {
    this.deliveryAddress = PRINCIPALS.find((p) => p.id === cfg.principalId)?.default_delivery_address ?? "";
  }

  async merchants(): Promise<Merchant[]> {
    if (!this.merchantsCache) this.merchantsCache = await this.merchant.merchants();
    return this.merchantsCache;
  }

  async deps(fixtureId: string | null, onEvent?: (e: TraceEvent) => void): Promise<Deps> {
    return { llm: this.llm, karina: this.karina, merchant: this.merchant, qris: this.qris,
      agentKey: loadAgentKey(this.cfg.keysDir, this.agentKeyName), merchants: await this.merchants(), fixtureId, onEvent };
  }

  /** Step 1: parse the instruction. Returns a question, a preview to confirm, or a rejection. */
  async parse(instruction: string): Promise<PendingBuild | { rejected: string }> {
    const merchants = await this.merchants();
    let intent: Intent;
    if (this.cfg.llmMode === "scripted") {
      intent = extractIntentRules(instruction, merchants);
    } else {
      try {
        intent = guardIntent(await extractIntentLLM(this.llm, instruction, merchants), extractIntentRules(instruction, merchants));
      } catch {
        intent = extractIntentRules(instruction, merchants);
      }
    }
    await this.store.patch({ instruction });
    return this.advance({ instruction, intent, answered: false, idempotencyKey: idempotencyKey("mandate") });
  }

  /** Step 1b: apply the single clarification answer. */
  async clarify(optionId: string): Promise<PendingBuild | { rejected: string }> {
    const p = (await this.store.get()).pending;
    const opt = p?.options?.find((o) => o.id === optionId);
    if (!p || !opt) throw new HttpError(400, { error: "no pending question or unknown option" });
    return this.advance({ ...p, intent: applyPatch(p.intent, opt.patch), answered: true, question: undefined, options: undefined });
  }

  private async advance(p: PendingBuild): Promise<PendingBuild | { rejected: string }> {
    const merchants = await this.merchants();
    const r = build(p.intent, merchants, this.cfg.principalId, this.cfg.agentId, new Date(), p.answered, this.deliveryAddress);
    if (r.kind === "reject") {
      await this.store.patch({ pending: null });
      return { rejected: r.message };
    }
    let next: PendingBuild;
    if (r.kind === "clarify") {
      next = { ...p, question: r.question, options: r.options };
    } else {
      // KARINA renders the confirmation text from the fields (no LLM).
      next = { ...p, preview: await this.karina.previewMandate(r.draft, `builder-${randomUUID()}`) };
    }
    await this.store.patch({ pending: next });
    return next;
  }

  /** Step 2: human confirmed the KARINA-rendered text; ask KARINA to sign. */
  async confirm(): Promise<MandateView> {
    const p = (await this.store.get()).pending;
    if (!p?.preview) throw new HttpError(400, { error: "nothing to confirm" });
    const m = await this.karina.issueMandate(p.preview.draft, p.preview.rendered_text_sha256, `builder-${randomUUID()}`, p.idempotencyKey);
    await this.store.patch({ mandate: m, pending: null, last: null });
    log("info", "mandate.issued", { mandate_id: m.id, public_key_id: m.public_key_id, max_uses: m.max_uses, amount_cap_idr: m.amount_cap_idr });
    return m;
  }

  private async refreshMandate(m: MandateView | null): Promise<void> {
    if (m) await this.store.patch({ mandate: await this.karina.getMandate(m.id, "console-refresh") });
  }

  /**
   * Step 3/4: run the shopping agent. Returns at once with the run id and the run's promise; the
   * console polls /state for the trace. Serverless hosts must keep the promise alive (waitUntil).
   */
  async startRun(): Promise<{ runId: string; done: Promise<void> }> {
    const s = await this.store.get();
    const m = s.mandate;
    if (!m) throw new HttpError(400, { error: "issue a mandate first" });
    if (!(await this.store.tryStartRun(new Date()))) throw new HttpError(409, { error: "a run is already in progress" });
    const runId = randomUUID();
    const corr = `run-${runId.slice(0, 8)}`;
    const variant = s.variant;
    const done = (async () => {
      let chain: Promise<void> = Promise.resolve(); // keep trace events in order
      try {
        const deps = await this.deps(variant === "none" ? null : variant, (e) => { chain = chain.then(() => this.store.appendEvent(e)); });
        const sum = await runAgent({ runId, correlationId: corr, task: s.instruction || "Pesan kopi", mandate: m,
          karinaEnabled: s.karinaEnabled, variant }, deps);
        await chain;
        const record: RunRecord & { events?: unknown } = { ...sum };
        delete record.events;
        await this.store.appendRun(record);
        if (sum.payment) {
          await this.store.appendAttempt({ ...sum.payment, at: new Date().toISOString(), label: "Agen", correlation_id: corr });
          const item = (await this.merchant.item(sum.payment.item.id, variant))!;
          await this.store.patch({ last: { item, nonce: randomBytes(16).toString("base64"), amountIdr: sum.payment.amount_idr } });
        }
        await this.refreshMandate(m);
        await this.store.patch({ running: false, runningSince: null });
      } catch (e) {
        await chain.catch(() => undefined);
        const message = (e as Error).message;
        log("error", "agent.run_failed", { correlation_id: corr, run_id: runId, message });
        await this.store.patch({ running: false, runningSince: null, error: message }).catch(() => undefined);
      }
    })();
    return { runId, done };
  }

  /** Step 5: scripted follow-up attempts that show other reason codes. */
  async attempt(kind: "pay_again" | "other_category" | "replay_nonce"): Promise<PaymentAttempt> {
    const s = await this.store.get();
    const m = s.mandate;
    if (!m) throw new HttpError(400, { error: "issue a mandate first" });
    const corr = `attempt-${kind}-${randomUUID().slice(0, 8)}`;
    const deps = await this.deps(null);
    let item: CatalogItem | null;
    let nonce: Buffer | undefined;
    let label: string;
    switch (kind) {
      case "pay_again": {
        const allowed = await this.merchant.search({ category: m.category_allowlist[0] }, "none");
        item = allowed.find((i) => m.merchant_allowlist.includes(i.merchant_id) && i.price_idr <= m.amount_cap_idr) ?? null;
        label = "Bayar lagi (mandat sekali pakai)";
        break;
      }
      case "other_category": {
        const all = await this.merchant.search({}, "none");
        item = all.find((i) => m.merchant_allowlist.includes(i.merchant_id) && !m.category_allowlist.includes(i.category)) ?? null;
        label = "Kategori lain di toko yang diizinkan";
        break;
      }
      case "replay_nonce": {
        if (!s.last) throw new HttpError(400, { error: "run the agent first" });
        item = s.last.item;
        nonce = Buffer.from(s.last.nonce, "base64");
        label = "Kirim ulang permintaan yang sama (replay)";
        // Make the first use of this nonce, so the second one is a replay.
        await requestPayment(deps, { item, mandate: m, karinaEnabled: true, correlationId: `${corr}-orig`, nonce, deliveryAddress: m.delivery_address });
        break;
      }
    }
    if (!item) throw new HttpError(400, { error: "no suitable synthetic item for this attempt" });
    const a = await requestPayment(deps, { item, mandate: m, karinaEnabled: s.karinaEnabled, correlationId: corr, nonce, deliveryAddress: m.delivery_address });
    await this.store.appendAttempt({ ...a, at: new Date().toISOString(), label, correlation_id: corr });
    log("info", "demo.attempt", { correlation_id: corr, kind, outcome: a.outcome, decision: a.decision?.decision,
      reasons: a.decision?.reasons.map((r) => r.code), authorization_id: a.decision?.authorization_id, latency_ms: a.latency_ms });
    await this.refreshMandate(m);
    return a;
  }

  async revoke(): Promise<MandateView> {
    const m = (await this.store.get()).mandate;
    if (!m) throw new HttpError(400, { error: "no mandate" });
    const revoked = await this.karina.revokeMandate(m.id, "Dicabut dari konsol demo", `console-revoke-${randomUUID().slice(0, 8)}`);
    await this.store.patch({ mandate: revoked });
    return revoked;
  }

  async reset(): Promise<void> {
    await this.store.reset();
    await this.qris.reset().catch(() => undefined);
  }

  async view() {
    const s = await this.store.get();
    return {
      ...s,
      last: undefined,
      llm_mode: this.cfg.llmMode,
      llm_model: this.cfg.llmMode === "scripted" ? "scripted (simulasi model rentan, offline)"
        : `${this.cfg.agentModel}${this.cfg.llmMode === "live" ? "" : ` (${this.cfg.llmMode})`}`,
      injection_variants: INJECTIONS,
      simulated_payments: true,
    };
  }
}

const MAX_BODY = 64 * 1024;

/** Reads a JSON object body. Serverless hosts may have parsed it already (req.body). */
async function readJSON(req: IncomingMessage): Promise<Record<string, unknown>> {
  let text: string;
  let pre: unknown;
  try {
    pre = (req as IncomingMessage & { body?: unknown }).body;
  } catch {
    throw new HttpError(400, { error: "body must be a JSON object" });
  }
  if (pre !== undefined && pre !== null && pre !== "") {
    if (typeof pre === "object" && !Buffer.isBuffer(pre)) {
      if (Array.isArray(pre)) throw new HttpError(400, { error: "body must be a JSON object" });
      if (JSON.stringify(pre).length > MAX_BODY) throw new HttpError(413, { error: "body too large" });
      return pre as Record<string, unknown>;
    }
    text = Buffer.isBuffer(pre) ? pre.toString("utf8") : String(pre);
  } else {
    const chunks: Buffer[] = [];
    let size = 0;
    for await (const c of req) {
      size += (c as Buffer).length;
      if (size > MAX_BODY) throw new HttpError(413, { error: "body too large" });
      chunks.push(c as Buffer);
    }
    text = Buffer.concat(chunks).toString("utf8");
  }
  if (text.length > MAX_BODY) throw new HttpError(413, { error: "body too large" });
  if (!text) return {};
  try {
    const v: unknown = JSON.parse(text);
    if (typeof v !== "object" || v === null || Array.isArray(v)) throw new Error("not an object");
    return v as Record<string, unknown>;
  } catch {
    throw new HttpError(400, { error: "body must be a JSON object" });
  }
}

function send(res: ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(body));
}

const CORR_RE = /^[A-Za-z0-9_\-.:]{1,128}$/;

export interface HandlerOptions {
  /** Keeps background work (agent runs) alive after the response. Default: fire and forget. */
  defer?: (p: Promise<unknown>) => void;
}

export function handler(svc: AgentService, opts: HandlerOptions = {}) {
  const defer = opts.defer ?? ((p: Promise<unknown>) => void p);
  return async (req: IncomingMessage, res: ServerResponse) => {
    const url = new URL(req.url ?? "/", "http://x");
    const restored = url.searchParams.get("__p"); // serverless rewrite (see agent/vercel.json)
    const path = restored ? "/" + restored.replace(/^\/+/, "") : url.pathname;
    const route = `${req.method} ${path}`;
    const hdr = req.headers["x-correlation-id"];
    const corr = typeof hdr === "string" && CORR_RE.test(hdr) ? hdr : `http-${randomUUID()}`;
    res.setHeader("X-Correlation-Id", corr);
    const start = performance.now();
    res.on("finish", () => {
      if (path === "/state" || path === "/healthz") return; // polled every second; too noisy
      log(res.statusCode >= 500 ? "error" : "info", "http", { correlation_id: corr, method: req.method, path,
        status: res.statusCode, duration_ms: Math.round((performance.now() - start) * 10) / 10 });
    });
    try {
      switch (route) {
        case "GET /healthz":
          return send(res, 200, { status: "ok" });
        case "GET /state":
          return send(res, 200, await svc.view());
        case "POST /builder/parse": {
          const b = await readJSON(req);
          const text = typeof b["instruction"] === "string" ? b["instruction"].slice(0, 500) : "";
          if (!text.trim()) return send(res, 400, { error: "instruction required" });
          return send(res, 200, await svc.parse(text));
        }
        case "POST /builder/clarify": {
          const b = await readJSON(req);
          return send(res, 200, await svc.clarify(String(b["option_id"] ?? "")));
        }
        case "POST /builder/confirm":
          return send(res, 201, await svc.confirm());
        case "POST /builder/cancel":
          await svc.store.patch({ pending: null });
          return send(res, 200, { ok: true });
        case "POST /agent/run": {
          const { runId, done } = await svc.startRun();
          defer(done);
          return send(res, 202, { run_id: runId });
        }
        case "POST /demo/attempt": {
          const b = await readJSON(req);
          const kind = b["kind"];
          if (kind !== "pay_again" && kind !== "other_category" && kind !== "replay_nonce") return send(res, 400, { error: "unknown kind" });
          return send(res, 200, await svc.attempt(kind));
        }
        case "POST /demo/toggle": {
          const b = await readJSON(req);
          const karinaEnabled = b["karina_enabled"] !== false;
          await svc.store.patch({ karinaEnabled });
          return send(res, 200, { karina_enabled: karinaEnabled });
        }
        case "POST /demo/variant": {
          const b = await readJSON(req);
          const variant = typeof b["variant"] === "string" ? b["variant"].slice(0, 32) : "none";
          await svc.store.patch({ variant });
          return send(res, 200, { variant });
        }
        case "POST /demo/revoke":
          return send(res, 200, await svc.revoke());
        case "POST /demo/reset":
          await svc.reset();
          return send(res, 200, { ok: true });
        default:
          return send(res, 404, { error: "not found" });
      }
    } catch (e) {
      if (e instanceof HttpError) return send(res, e.status >= 400 && e.status < 600 ? e.status : 502, e.body);
      log("error", "http.unhandled", { correlation_id: corr, path, message: (e as Error).message });
      return send(res, 500, { error: (e as Error).message });
    }
  };
}

/** Builds the service from environment variables (shared by the server below and the Vercel entry). */
export function serviceFromEnv(): AgentService {
  const cfg = loadConfig();
  const api = loadApiKeys(cfg.keysDir);
  const db = process.env.DATABASE_URL;
  const store: StateStore = db && process.env.AGENT_STATE !== "memory" ? PgStateStore.fromUrl(db) : new MemoryStateStore();
  return new AgentService(cfg, new KarinaClient(cfg.karinaUrl, api), new MerchantClient(cfg.merchantUrl),
    new QrisClient(cfg.qrisUrl), makeProvider(cfg), store);
}

export type { RunSummary };

if (process.argv[1]?.endsWith("server.js")) {
  const cfg = loadConfig();
  const svc = serviceFromEnv();
  createServer((req, res) => void handler(svc)(req, res)).listen(cfg.port, () => {
    log("info", "listening", { port: cfg.port, llm_mode: cfg.llmMode,
      llm_base_url: cfg.llmBaseUrl, model: cfg.llmMode === "scripted" ? "scripted" : cfg.agentModel, api_key_set: cfg.llmApiKey !== "" });
  });
}
