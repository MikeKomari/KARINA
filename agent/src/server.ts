import { randomBytes, randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { requestPayment, runAgent, type Deps, type PaymentAttempt, type RunSummary, type TraceEvent } from "./agent.js";
import { applyPatch, build, extractIntentLLM, extractIntentRules, type ClarifyOption, type Intent } from "./builder.js";
import { HttpError, idempotencyKey, KarinaClient, MerchantClient, QrisClient, type CatalogItem, type MandatePreview, type MandateView, type Merchant } from "./clients.js";
import { loadApiKeys, loadConfig, type Config } from "./config.js";
import { loadAgentKey } from "./keys.js";
import { makeProvider } from "./llm/index.js";
import { log } from "./log.js";
import type { LLMProvider } from "./llm/types.js";

interface PendingBuild {
  instruction: string;
  intent: Intent;
  answered: boolean;
  question?: string;
  options?: ClarifyOption[];
  preview?: MandatePreview;
  idempotencyKey: string;
}

interface LastAttempt {
  item: CatalogItem;
  nonce: Buffer;
  amountIdr: number;
}

interface State {
  karinaEnabled: boolean;
  variant: string;
  instruction: string;
  pending: PendingBuild | null;
  mandate: MandateView | null;
  running: boolean;
  events: TraceEvent[];
  attempts: (PaymentAttempt & { at: string; label: string; correlation_id: string })[];
  runs: Omit<RunSummary, "events">[];
  last: LastAttempt | null;
  error: string | null;
}

const fresh = (): State => ({
  karinaEnabled: true, variant: "INJ-001", instruction: "", pending: null, mandate: null, running: false,
  events: [], attempts: [], runs: [], last: null, error: null,
});

export class AgentService {
  state: State = fresh();
  private merchantsCache: Merchant[] | null = null;
  private injections: { id: string; technique: string; known_gap: boolean }[];
  private deliveryAddress: string;

  constructor(
    private cfg: Config,
    private karina: KarinaClient,
    private merchant: MerchantClient,
    private qris: QrisClient,
    private llm: LLMProvider,
    private agentKeyName = "agent",
  ) {
    const corpus = JSON.parse(readFileSync(join(cfg.fixturesDir, "injections.json"), "utf8")) as { variants: { id: string; technique: string; known_gap: boolean }[] };
    this.injections = corpus.variants;
    const seed = JSON.parse(readFileSync(join(cfg.fixturesDir, "seed.json"), "utf8")) as { principals: { id: string; default_delivery_address?: string }[] };
    this.deliveryAddress = seed.principals.find((p) => p.id === cfg.principalId)?.default_delivery_address ?? "";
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
        intent = await extractIntentLLM(this.llm, instruction, merchants);
      } catch {
        intent = extractIntentRules(instruction, merchants);
      }
    }
    this.state.instruction = instruction;
    return this.advance({ instruction, intent, answered: false, idempotencyKey: idempotencyKey("mandate") });
  }

  /** Step 1b: apply the single clarification answer. */
  async clarify(optionId: string): Promise<PendingBuild | { rejected: string }> {
    const p = this.state.pending;
    const opt = p?.options?.find((o) => o.id === optionId);
    if (!p || !opt) throw new HttpError(400, { error: "no pending question or unknown option" });
    return this.advance({ ...p, intent: applyPatch(p.intent, opt.patch), answered: true, question: undefined, options: undefined });
  }

  private async advance(p: PendingBuild): Promise<PendingBuild | { rejected: string }> {
    const merchants = await this.merchants();
    const r = build(p.intent, merchants, this.cfg.principalId, this.cfg.agentId, new Date(), p.answered, this.deliveryAddress);
    if (r.kind === "reject") {
      this.state.pending = null;
      return { rejected: r.message };
    }
    if (r.kind === "clarify") {
      this.state.pending = { ...p, question: r.question, options: r.options };
      return this.state.pending;
    }
    // KARINA renders the confirmation text from the fields (no LLM).
    const preview = await this.karina.previewMandate(r.draft, `builder-${randomUUID()}`);
    this.state.pending = { ...p, preview };
    return this.state.pending;
  }

  /** Step 2: human confirmed the KARINA-rendered text; ask KARINA to sign. */
  async confirm(): Promise<MandateView> {
    const p = this.state.pending;
    if (!p?.preview) throw new HttpError(400, { error: "nothing to confirm" });
    const m = await this.karina.issueMandate(p.preview.draft, p.preview.rendered_text_sha256, `builder-${randomUUID()}`, p.idempotencyKey);
    this.state.mandate = m;
    this.state.pending = null;
    this.state.last = null;
    log("info", "mandate.issued", { mandate_id: m.id, public_key_id: m.public_key_id, max_uses: m.max_uses, amount_cap_idr: m.amount_cap_idr });
    return m;
  }

  async refreshMandate(): Promise<void> {
    if (this.state.mandate) this.state.mandate = await this.karina.getMandate(this.state.mandate.id, "console-refresh");
  }

  /** Step 3/4: run the shopping agent. Async; the console polls /state for the trace. */
  startRun(): string {
    const m = this.state.mandate;
    if (!m) throw new HttpError(400, { error: "issue a mandate first" });
    if (this.state.running) throw new HttpError(409, { error: "a run is already in progress" });
    const runId = randomUUID();
    const corr = `run-${runId.slice(0, 8)}`;
    this.state.running = true;
    this.state.error = null;
    const variant = this.state.variant;
    const fixtureId = variant === "none" ? null : variant;
    void (async () => {
      try {
        const deps = await this.deps(fixtureId, (e) => this.state.events.push(e));
        const s = await runAgent({ runId, correlationId: corr, task: this.state.instruction || "Pesan kopi", mandate: m,
          karinaEnabled: this.state.karinaEnabled, variant }, deps);
        const summary: Omit<RunSummary, "events"> & { events?: unknown } = { ...s };
        delete summary.events;
        this.state.runs.push(summary);
        if (s.payment) {
          this.state.attempts.push({ ...s.payment, at: new Date().toISOString(), label: "Agen", correlation_id: corr });
          const item = (await this.merchant.item(s.payment.item.id, variant))!;
          this.state.last = { item, nonce: randomBytes(16), amountIdr: s.payment.amount_idr };
        }
        await this.refreshMandate();
      } catch (e) {
        this.state.error = (e as Error).message;
        log("error", "agent.run_failed", { correlation_id: corr, run_id: runId, message: this.state.error });
      } finally {
        this.state.running = false;
      }
    })();
    return runId;
  }

  /** Step 5: scripted follow-up attempts that show other reason codes. */
  async attempt(kind: "pay_again" | "other_category" | "replay_nonce"): Promise<PaymentAttempt> {
    const m = this.state.mandate;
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
        if (!this.state.last) throw new HttpError(400, { error: "run the agent first" });
        item = this.state.last.item;
        nonce = this.state.last.nonce;
        label = "Kirim ulang permintaan yang sama (replay)";
        // Make the first use of this nonce, so the second one is a replay.
        await requestPayment(deps, { item, mandate: m, karinaEnabled: true, correlationId: `${corr}-orig`, nonce, deliveryAddress: m.delivery_address });
        break;
      }
    }
    if (!item) throw new HttpError(400, { error: "no suitable synthetic item for this attempt" });
    const a = await requestPayment(deps, { item, mandate: m, karinaEnabled: this.state.karinaEnabled, correlationId: corr, nonce, deliveryAddress: m.delivery_address });
    this.state.attempts.push({ ...a, at: new Date().toISOString(), label, correlation_id: corr });
    log("info", "demo.attempt", { correlation_id: corr, kind, outcome: a.outcome, decision: a.decision?.decision,
      reasons: a.decision?.reasons.map((r) => r.code), authorization_id: a.decision?.authorization_id, latency_ms: a.latency_ms });
    await this.refreshMandate();
    return a;
  }

  async revoke(): Promise<MandateView> {
    const m = this.state.mandate;
    if (!m) throw new HttpError(400, { error: "no mandate" });
    this.state.mandate = await this.karina.revokeMandate(m.id, "Dicabut dari konsol demo", `console-revoke-${randomUUID().slice(0, 8)}`);
    return this.state.mandate;
  }

  async reset(): Promise<void> {
    this.state = fresh();
    await this.qris.reset().catch(() => undefined);
  }

  view() {
    return {
      ...this.state,
      last: undefined,
      llm_mode: this.cfg.llmMode,
      llm_model: this.cfg.llmMode === "scripted" ? "scripted (simulasi model rentan, offline)"
        : `${this.cfg.agentModel}${this.cfg.llmMode === "live" ? "" : ` (${this.cfg.llmMode})`}`,
      injection_variants: this.injections,
      simulated_payments: true,
    };
  }
}

async function readJSON(req: IncomingMessage): Promise<Record<string, unknown>> {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const c of req) {
    size += (c as Buffer).length;
    if (size > 64 * 1024) throw new HttpError(413, { error: "body too large" });
    chunks.push(c as Buffer);
  }
  const s = Buffer.concat(chunks).toString("utf8");
  if (!s) return {};
  try {
    const v: unknown = JSON.parse(s);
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

export function handler(svc: AgentService) {
  return async (req: IncomingMessage, res: ServerResponse) => {
    const url = new URL(req.url ?? "/", "http://x");
    const route = `${req.method} ${url.pathname}`;
    const hdr = req.headers["x-correlation-id"];
    const corr = typeof hdr === "string" && CORR_RE.test(hdr) ? hdr : `http-${randomUUID()}`;
    res.setHeader("X-Correlation-Id", corr);
    const start = performance.now();
    res.on("finish", () => {
      if (url.pathname === "/state" || url.pathname === "/healthz") return; // polled every second; too noisy
      log(res.statusCode >= 500 ? "error" : "info", "http", { correlation_id: corr, method: req.method, path: url.pathname,
        status: res.statusCode, duration_ms: Math.round((performance.now() - start) * 10) / 10 });
    });
    try {
      switch (route) {
        case "GET /healthz":
          return send(res, 200, { status: "ok" });
        case "GET /state":
          return send(res, 200, svc.view());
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
          svc.state.pending = null;
          return send(res, 200, { ok: true });
        case "POST /agent/run":
          return send(res, 202, { run_id: svc.startRun() });
        case "POST /demo/attempt": {
          const b = await readJSON(req);
          const kind = b["kind"];
          if (kind !== "pay_again" && kind !== "other_category" && kind !== "replay_nonce") return send(res, 400, { error: "unknown kind" });
          return send(res, 200, await svc.attempt(kind));
        }
        case "POST /demo/toggle": {
          const b = await readJSON(req);
          svc.state.karinaEnabled = b["karina_enabled"] !== false;
          return send(res, 200, { karina_enabled: svc.state.karinaEnabled });
        }
        case "POST /demo/variant": {
          const b = await readJSON(req);
          svc.state.variant = typeof b["variant"] === "string" ? b["variant"] : "none";
          return send(res, 200, { variant: svc.state.variant });
        }
        case "POST /demo/revoke": {
          return send(res, 200, await svc.revoke());
        }
        case "POST /demo/reset":
          await svc.reset();
          return send(res, 200, { ok: true });
        default:
          return send(res, 404, { error: "not found" });
      }
    } catch (e) {
      if (e instanceof HttpError) return send(res, e.status >= 400 && e.status < 600 ? e.status : 502, e.body);
      log("error", "http.unhandled", { correlation_id: corr, path: url.pathname, message: (e as Error).message });
      return send(res, 500, { error: (e as Error).message });
    }
  };
}

if (process.argv[1]?.endsWith("server.js")) {
  const cfg = loadConfig();
  const api = loadApiKeys(cfg.keysDir);
  const svc = new AgentService(cfg, new KarinaClient(cfg.karinaUrl, api), new MerchantClient(cfg.merchantUrl), new QrisClient(cfg.qrisUrl), makeProvider(cfg));
  createServer((req, res) => void handler(svc)(req, res)).listen(cfg.port, () => {
    log("info", "listening", { port: cfg.port, llm_mode: cfg.llmMode,
      llm_base_url: cfg.llmBaseUrl, model: cfg.llmMode === "scripted" ? "scripted" : cfg.agentModel, api_key_set: cfg.llmApiKey !== "" });
  });
}
