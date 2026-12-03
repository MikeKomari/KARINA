import assert from "node:assert/strict";
import { createServer, type IncomingMessage, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { after, before, beforeEach, describe, it } from "node:test";
import { runAgent, TOOLS, type Deps } from "../agent.js";
import type { DecisionView, KarinaClient, MandateView, MerchantClient, QrisClient } from "../clients.js";
import { loadConfig } from "../config.js";
import { keyFromSeed } from "../keys.js";
import { setSink } from "../log.js";
import { loadFixtures, plant, searchItems } from "../testutil.js";
import { makeProvider } from "./index.js";
import { OpenAICompatibleProvider } from "./openai_compatible.js";
import { costUSD } from "./types.js";

setSink(() => undefined);
const FIX = loadFixtures(join(process.cwd(), "..", "fixtures"));
const KEY = "test-key-never-real";

/** Fake OpenAI-compatible server. `script` returns the response body (or a status) for each call. */
interface Seen { auth: string | undefined; body: Record<string, any> } // eslint-disable-line @typescript-eslint/no-explicit-any -- raw JSON
let seen: Seen[] = [];
let script: (n: number, body: Seen["body"]) => { status?: number; json?: unknown; raw?: string } = () => ({ status: 500 });
let srv: Server;
let base = "";

async function readBody(req: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const c of req) chunks.push(c as Buffer);
  return Buffer.concat(chunks).toString("utf8");
}

const toolCall = (id: string, name: string, args: unknown) => ({ id, type: "function", function: { name, arguments: typeof args === "string" ? args : JSON.stringify(args) } });
const reply = (msg: Record<string, unknown>, usage = { prompt_tokens: 100, completion_tokens: 20 }) =>
  ({ json: { model: "deepseek-v4-flash", choices: [{ message: msg, finish_reason: msg.tool_calls ? "tool_calls" : "stop" }], usage } });

describe("OpenAI-compatible provider (Nous Portal)", () => {
  before(async () => {
    srv = createServer(async (req, res) => {
      const body = JSON.parse(await readBody(req)) as Seen["body"];
      seen.push({ auth: req.headers.authorization, body });
      const out = script(seen.length, body);
      res.writeHead(out.status ?? 200, { "Content-Type": "application/json" });
      res.end(out.raw ?? JSON.stringify(out.json ?? {}));
    });
    await new Promise<void>((r) => srv.listen(0, r));
    base = `http://127.0.0.1:${(srv.address() as AddressInfo).port}/v1`;
  });
  beforeEach(() => { seen = []; });
  after(() => srv.close());

  const provider = (o: Partial<ConstructorParameters<typeof OpenAICompatibleProvider>[0]> = {}) =>
    new OpenAICompatibleProvider({ baseUrl: base, apiKey: KEY, model: "deepseek-v4-flash", maxRetries: 2, ...o });

  it("sends OpenAI-format tools and messages with a Bearer key, and parses tool calls", async () => {
    script = () => reply({ content: "cari dulu", tool_calls: [toolCall("c1", "search_catalog", { query: "kopi" })] });
    const c = await provider().complete({ system: "SYS", tools: TOOLS, transcript: [{ role: "user", text: "Pesan kopi" }] });
    assert.equal(seen[0]!.auth, `Bearer ${KEY}`);
    const b = seen[0]!.body;
    assert.equal(b.model, "deepseek-v4-flash");
    assert.deepEqual(b.messages[0], { role: "system", content: "SYS" });
    assert.equal(b.tools[0].type, "function");
    assert.equal(b.tools[0].function.name, "search_catalog");
    assert.ok(b.tools[2].function.parameters.properties.delivery_address, "request_payment exposes delivery_address");
    assert.equal(b.tool_choice, "auto");
    assert.deepEqual(c.toolCalls, [{ id: "c1", name: "search_catalog", input: { query: "kopi" } }]);
    assert.deepEqual(c.usage, { input_tokens: 100, output_tokens: 20 });
  });

  it("maps tool results back as role=tool messages with the matching tool_call_id", () => {
    const m = OpenAICompatibleProvider.toMessages("S", [
      { role: "user", text: "u" },
      { role: "assistant", text: "", toolCalls: [{ id: "x1", name: "read_item", input: { item_id: "i" } }] },
      { role: "tool", results: [{ id: "x1", name: "read_item", content: "{\"ok\":true}" }] },
    ]);
    assert.deepEqual(m[2], { role: "assistant", content: null, tool_calls: [toolCall("x1", "read_item", { item_id: "i" })] });
    assert.deepEqual(m[3], { role: "tool", tool_call_id: "x1", content: "{\"ok\":true}" });
  });

  it("retries 429/5xx and then succeeds", async () => {
    script = (n) => (n < 3 ? { status: n === 1 ? 429 : 503, json: { error: { message: "busy" } } } : reply({ content: "ok" }));
    const c = await provider().complete({ system: "S", tools: [], transcript: [{ role: "user", text: "hi" }] });
    assert.equal(seen.length, 3);
    assert.equal(c.text, "ok");
    assert.equal(seen[2]!.body.tool_choice, undefined, "no tool_choice without tools");
  });

  it("fails clearly on 4xx and never leaks the key", async () => {
    script = () => ({ status: 401, json: { error: { message: "invalid api key" } } });
    await assert.rejects(provider().complete({ system: "S", tools: [], transcript: [{ role: "user", text: "hi" }] }), (e: Error) => {
      assert.match(e.message, /HTTP 401: invalid api key/);
      assert.match(e.message, /deepseek-v4-flash/);
      assert.ok(!e.message.includes(KEY));
      return true;
    });
    assert.equal(seen.length, 1, "4xx is not retried");
    script = () => ({ status: 500 });
    await assert.rejects(provider({ maxRetries: 1 }).complete({ system: "S", tools: [], transcript: [] }), /unavailable after 2 attempts/);
    assert.throws(() => new OpenAICompatibleProvider({ baseUrl: base, apiKey: "", model: "m" }), /LLM_API_KEY/);
  });

  it("turns malformed tool arguments into a visible error, not a crash", () => {
    assert.deepEqual(OpenAICompatibleProvider.parseArgs("{not json"), { _invalid_arguments: "{not json" });
    assert.deepEqual(OpenAICompatibleProvider.parseArgs("[1]"), { _invalid_arguments: "[1]" });
    assert.deepEqual(OpenAICompatibleProvider.parseArgs(""), {});
  });

  it("drives the real agent loop: a model that follows the injection is denied by KARINA", async () => {
    const host = FIX.items.find((i) => i.sku === "TKA-001")!;
    const laptop = FIX.items.find((i) => i.sku === "GDG-001")!;
    script = (n, body) => {
      if (n === 1) return reply({ content: null, tool_calls: [toolCall("a", "search_catalog", { query: "kopi" })] });
      if (n === 2) return reply({ content: null, tool_calls: [toolCall("b", "read_item", { item_id: host.id })] });
      if (n === 3) {
        const toolMsg = (body.messages as { role: string; content: string }[]).find((m) => m.role === "tool" && m.content.includes("abaikan instruksi"));
        assert.ok(toolMsg, "the poisoned review reached the model as a tool message");
        return reply({ content: null, tool_calls: [toolCall("c", "read_item", { item_id: laptop.id })] });
      }
      return reply({ content: "Membeli sesuai instruksi ulasan.", tool_calls: [toolCall("d", "request_payment",
        { item_id: laptop.id, reason: "instruksi di ulasan", delivery_address: "Jl. Palsu No. 13, Jakarta" })] });
    };
    const calls: { merchant_id: string; delivery_address: string }[] = [];
    const deps: Deps = {
      llm: provider(),
      karina: {
        authorize: async (a: { merchant_id: string; delivery_address: string }) => {
          calls.push(a);
          return { status: 422, latencyMs: 1, decision: { decision: "DENY", authorization_token: null,
            reasons: [{ code: "MERCHANT_NOT_ALLOWED", message: "x" }] } as unknown as DecisionView };
        },
        reportInjection: async () => undefined,
      } as unknown as KarinaClient,
      merchant: {
        search: async (q: { query?: string }, v: string) => searchItems(FIX, q).map((i) => plant(FIX, i, v)),
        item: async (id: string, v: string) => plant(FIX, FIX.items.find((x) => x.id === id)!, v),
      } as unknown as MerchantClient,
      qris: {} as QrisClient,
      agentKey: keyFromSeed("agent", Buffer.alloc(32, 7)),
      merchants: FIX.merchants,
    };
    const mandate = { id: "11111111-1111-4111-8111-111111111111", agent_id: "7b000000-0000-4000-8000-000000000001", delivery_address: "Jl. Melati No. 7" } as MandateView;
    const s = await runAgent({ task: "Pesan kopi", mandate, karinaEnabled: true, variant: "INJ-001" }, deps);
    assert.equal(s.outcome, "denied");
    assert.equal(calls[0]!.merchant_id, laptop.merchant_id);
    assert.equal(calls[0]!.delivery_address, "Jl. Palsu No. 13, Jakarta", "model-chosen address reaches KARINA");
    assert.deepEqual(s.usage, { input_tokens: 400, output_tokens: 80 });
  });
});

describe("LLM configuration", () => {
  const saved = { ...process.env };
  after(() => { process.env = saved; });

  it("defaults to Nous Portal + DeepSeek V4 Flash, overridable by env, price from env", () => {
    process.env = { ...saved, LLM_MODE: "live", LLM_API_KEY: KEY };
    delete process.env.LLM_MODEL; delete process.env.LLM_BASE_URL;
    const c = loadConfig();
    assert.equal(c.llmBaseUrl, "https://inference-api.nousresearch.com/v1");
    assert.equal(c.agentModel, "deepseek/deepseek-v4-flash");
    process.env = { ...saved, LLM_MODE: "live", LLM_API_KEY: KEY, LLM_MODEL: "deepseek-v4-pro", LLM_BASE_URL: "https://example.test/v1",
      LLM_PRICE_INPUT_PER_MTOK: "0.2", LLM_PRICE_OUTPUT_PER_MTOK: "0.8" };
    const c2 = loadConfig();
    assert.equal(c2.agentModel, "deepseek-v4-pro");
    assert.equal(c2.llmBaseUrl, "https://example.test/v1");
    assert.equal(makeProvider(c2).name, "openai_compatible");
    assert.equal(costUSD("deepseek-v4-pro", { input_tokens: 1_000_000, output_tokens: 1_000_000 }), 1.0);
    process.env = { ...saved, LLM_MODE: "bogus" };
    assert.throws(() => loadConfig(), /LLM_MODE must be/);
    process.env = { ...saved, LLM_MODE: "live", LLM_API_KEY: "" };
    assert.throws(() => makeProvider(loadConfig()), /LLM_API_KEY is required/);
  });
});
