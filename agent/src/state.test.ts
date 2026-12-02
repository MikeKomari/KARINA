import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PassThrough } from "node:stream";
import { after, describe, it } from "node:test";
import pg from "pg";
import type { TraceEvent } from "./agent.js";
import { setSink } from "./log.js";
import { MemoryStateStore, PgStateStore, RUN_TAKEOVER_MS, pgPoolConfig, type StateStore } from "./state.js";
import { createServerlessHandler } from "./vercel.js";

setSink(() => undefined);

const TEST_DB = process.env.KARINA_TEST_DATABASE_URL ?? "postgres://postgres@localhost:5433/karina_test?sslmode=disable";

async function pgAvailable(): Promise<boolean> {
  const c = new pg.Client(pgPoolConfig(TEST_DB, 1));
  try {
    await c.connect();
    await c.end();
    return true;
  } catch {
    if (process.env.KARINA_TEST_DATABASE_URL) throw new Error("KARINA_TEST_DATABASE_URL set but unreachable");
    return false;
  }
}

const ev = (seq: number): TraceEvent => ({ seq, at: new Date().toISOString(), run_id: "r", correlation_id: "c", kind: "plan", data: { text: `step ${seq}` } });

async function contract(name: string, make: () => Promise<StateStore>) {
  describe(`state store contract: ${name}`, () => {
    it("patches session fields without clobbering others, appends in order, resets", async () => {
      const s = await make();
      await s.reset();
      await s.patch({ variant: "INJ-005" });
      await s.patch({ karinaEnabled: false });
      await Promise.all([s.appendEvent(ev(1)), s.appendAttempt({ outcome: "denied" } as never)]);
      await s.appendEvent(ev(2));
      const st = await s.get();
      assert.equal(st.variant, "INJ-005");
      assert.equal(st.karinaEnabled, false, "a second patch must not undo the first");
      assert.deepEqual(st.events.map((e) => e.seq), [1, 2]);
      assert.equal(st.attempts.length, 1);
      await s.reset();
      const r = await s.get();
      assert.equal(r.karinaEnabled, true);
      assert.equal(r.events.length, 0);
    });

    it("starts exactly one run at a time, with takeover of a stale run", async () => {
      const s = await make();
      await s.reset();
      const now = new Date();
      const results = await Promise.all(Array.from({ length: 10 }, () => s.tryStartRun(now)));
      assert.equal(results.filter(Boolean).length, 1, "exactly one concurrent start wins");
      assert.equal(await s.tryStartRun(new Date(now.getTime() + 1000)), false);
      assert.equal(await s.tryStartRun(new Date(now.getTime() + RUN_TAKEOVER_MS + 1000)), true, "stale run can be taken over");
      await s.patch({ running: false, runningSince: null });
      assert.equal(await s.tryStartRun(new Date()), true);
    });
  });
}

await contract("memory", async () => new MemoryStateStore());
const pools: PgStateStore[] = [];
if (await pgAvailable()) {
  await contract("postgres", async () => {
    const s = PgStateStore.fromUrl(TEST_DB, 5);
    pools.push(s);
    return s;
  });
}
after(async () => { await Promise.all(pools.map((p) => p.close())); });

describe("pgPoolConfig", () => {
  it("uses TLS for Supabase hosts and sslmode=require, verifies only with verify-full", () => {
    assert.deepEqual(pgPoolConfig("postgresql://u:p@aws-0-x.pooler.supabase.com:6543/postgres", 3).ssl, { rejectUnauthorized: false });
    assert.equal(pgPoolConfig("postgres://u@localhost:5432/db?sslmode=disable", 3).ssl, undefined);
    assert.deepEqual(pgPoolConfig("postgres://u@h/db?sslmode=verify-full", 3).ssl, { rejectUnauthorized: true });
    assert.ok(!pgPoolConfig("postgres://u@h/db?sslmode=require", 3).connectionString!.includes("sslmode"));
  });
});

describe("serverless handler", () => {
  it("restores the rewritten path, accepts a pre-parsed body, and defers background work", async () => {
    const keys = mkdtempSync(join(tmpdir(), "karina-keys-"));
    writeFileSync(join(keys, "agent.key"), Buffer.alloc(32, 7).toString("base64"));
    process.env.KARINA_KEYS_JSON = JSON.stringify({ "apikeys.json": "{}", "agent.key": Buffer.alloc(32, 7).toString("base64") });
    process.env.AGENT_STATE = "memory";
    delete process.env.DATABASE_URL;
    const deferred: Promise<unknown>[] = [];
    const h = createServerlessHandler((p) => deferred.push(p));
    const call = async (url: string, method: string, body?: unknown) => {
      const req = Object.assign(new PassThrough(), { url, method, headers: {}, body }) as unknown as IncomingMessage;
      (req as unknown as PassThrough).end();
      let status = 0;
      let out = "";
      const res = {
        setHeader() {}, on() {},
        writeHead(s: number) { status = s; },
        end(b: string) { out = b; },
      } as unknown as ServerResponse;
      await h(req, res);
      return { status, body: JSON.parse(out) as Record<string, unknown> };
    };
    assert.equal((await call("/api/index?__p=/healthz", "GET")).status, 200);
    const t = await call("/api/index?__p=/demo/toggle", "POST", { karina_enabled: false });
    assert.equal(t.status, 200);
    assert.equal(t.body.karina_enabled, false, "pre-parsed body was used");
    assert.equal((await call("/api/index?__p=/demo/variant", "POST", "{\"variant\":\"INJ-002\"}")).body.variant, "INJ-002");
    assert.equal((await call("/api/index?__p=/demo/toggle", "POST", [1, 2])).status, 400);
    assert.equal((await call("/api/index?__p=/nope", "GET")).status, 404);
    assert.equal((await call("/api/index?__p=/agent/run", "POST", {})).status, 400, "no mandate yet");
    assert.equal(deferred.length, 0);
    delete process.env.KARINA_KEYS_JSON;
    delete process.env.AGENT_STATE;
  });
});
