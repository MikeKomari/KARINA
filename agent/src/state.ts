import pg from "pg";
import type { PaymentAttempt, RunSummary, TraceEvent } from "./agent.js";
import type { ClarifyOption, Intent } from "./builder.js";
import type { CatalogItem, MandatePreview, MandateView } from "./clients.js";

/**
 * Demo console state. On a long-running server it can live in memory; on serverless (Vercel) every
 * request may hit a different instance, so it lives in Postgres (schema "demo", separate from
 * KARINA's tables). Session fields are patched atomically; trace items are appended, so a running
 * agent and a concurrent toggle click never overwrite each other.
 */

export interface PendingBuild {
  instruction: string;
  intent: Intent;
  answered: boolean;
  question?: string;
  options?: ClarifyOption[];
  preview?: MandatePreview;
  idempotencyKey: string;
}

export interface LastAttempt {
  item: CatalogItem;
  /** base64 nonce of the last agent request, used by the "replay" demo attempt */
  nonce: string;
  amountIdr: number;
}

export interface Session {
  karinaEnabled: boolean;
  variant: string;
  instruction: string;
  pending: PendingBuild | null;
  mandate: MandateView | null;
  running: boolean;
  runningSince: string | null;
  error: string | null;
  last: LastAttempt | null;
}

export type Attempt = PaymentAttempt & { at: string; label: string; correlation_id: string };
export type RunRecord = Omit<RunSummary, "events">;

export interface State extends Session {
  events: TraceEvent[];
  attempts: Attempt[];
  runs: RunRecord[];
}

export const freshSession = (): Session => ({
  karinaEnabled: true, variant: "INJ-001", instruction: "", pending: null, mandate: null,
  running: false, runningSince: null, error: null, last: null,
});

/** A run whose function died mid-way may be taken over after this long. */
export const RUN_TAKEOVER_MS = 120_000;
const MAX_EVENTS = 300;

export interface StateStore {
  get(): Promise<State>;
  patch(p: Partial<Session>): Promise<void>;
  appendEvent(e: TraceEvent): Promise<void>;
  appendAttempt(a: Attempt): Promise<void>;
  appendRun(r: RunRecord): Promise<void>;
  /** Atomically marks a run as started; false if another run is in progress. */
  tryStartRun(now: Date): Promise<boolean>;
  reset(): Promise<void>;
}

export class MemoryStateStore implements StateStore {
  private s: State = { ...freshSession(), events: [], attempts: [], runs: [] };

  async get(): Promise<State> {
    return structuredClone(this.s);
  }
  async patch(p: Partial<Session>): Promise<void> {
    Object.assign(this.s, structuredClone(p));
  }
  async appendEvent(e: TraceEvent): Promise<void> {
    this.s.events.push(e);
    if (this.s.events.length > MAX_EVENTS) this.s.events.splice(0, this.s.events.length - MAX_EVENTS);
  }
  async appendAttempt(a: Attempt): Promise<void> {
    this.s.attempts.push(a);
  }
  async appendRun(r: RunRecord): Promise<void> {
    this.s.runs.push(r);
  }
  async tryStartRun(now: Date): Promise<boolean> {
    const stale = this.s.runningSince !== null && now.getTime() - Date.parse(this.s.runningSince) > RUN_TAKEOVER_MS;
    if (this.s.running && !stale) return false;
    Object.assign(this.s, { running: true, runningSince: now.toISOString(), error: null });
    return true;
  }
  async reset(): Promise<void> {
    this.s = { ...freshSession(), events: [], attempts: [], runs: [] };
  }
}

/** node-pg options for a connection string. Supabase requires TLS; like libpq's sslmode=require,
 *  the channel is encrypted but the certificate is not verified (accepted risk for the demo). */
export function pgPoolConfig(url: string, max: number): pg.PoolConfig {
  const u = new URL(url);
  const mode = u.searchParams.get("sslmode");
  const tls = mode === "require" || mode === "verify-full" || u.hostname.endsWith(".supabase.com") || u.hostname.endsWith(".supabase.co");
  u.searchParams.delete("sslmode");
  return { connectionString: u.toString(), max, ssl: tls ? { rejectUnauthorized: mode === "verify-full" } : undefined };
}

export class PgStateStore implements StateStore {
  private ready: Promise<void> | null = null;

  constructor(private pool: pg.Pool) {}

  static fromUrl(url: string, max = Number(process.env.DB_MAX_CONNS ?? "3")): PgStateStore {
    return new PgStateStore(new pg.Pool(pgPoolConfig(url, max)));
  }

  /** Creates the schema once per instance (transaction-scoped lock: safe with many cold starts and poolers). */
  private ensure(): Promise<void> {
    this.ready ??= (async () => {
      const c = await this.pool.connect();
      try {
        await c.query("BEGIN");
        await c.query("SELECT pg_advisory_xact_lock(727276)");
        await c.query(`CREATE SCHEMA IF NOT EXISTS demo;
          CREATE TABLE IF NOT EXISTS demo.session (id int PRIMARY KEY CHECK (id = 1), value jsonb NOT NULL);
          CREATE TABLE IF NOT EXISTS demo.log (id bigserial PRIMARY KEY, kind text NOT NULL CHECK (kind IN ('event','attempt','run')),
            data jsonb NOT NULL, created_at timestamptz NOT NULL DEFAULT now());`);
        await c.query("INSERT INTO demo.session VALUES (1, $1::jsonb) ON CONFLICT (id) DO NOTHING", [JSON.stringify(freshSession())]);
        await c.query("COMMIT");
      } catch (e) {
        await c.query("ROLLBACK").catch(() => undefined);
        this.ready = null;
        throw e;
      } finally {
        c.release();
      }
    })();
    return this.ready;
  }

  async get(): Promise<State> {
    await this.ensure();
    const [s, logs] = await Promise.all([
      this.pool.query<{ value: Session }>("SELECT value FROM demo.session WHERE id = 1"),
      this.pool.query<{ kind: string; data: unknown }>(
        `SELECT kind, data FROM (
           (SELECT id, kind, data FROM demo.log WHERE kind = 'event' ORDER BY id DESC LIMIT ${MAX_EVENTS})
           UNION ALL (SELECT id, kind, data FROM demo.log WHERE kind <> 'event')) t ORDER BY id`),
    ]);
    const state: State = { ...freshSession(), ...(s.rows[0]?.value ?? {}), events: [], attempts: [], runs: [] };
    for (const r of logs.rows) {
      if (r.kind === "event") state.events.push(r.data as TraceEvent);
      else if (r.kind === "attempt") state.attempts.push(r.data as Attempt);
      else state.runs.push(r.data as RunRecord);
    }
    return state;
  }

  async patch(p: Partial<Session>): Promise<void> {
    await this.ensure();
    await this.pool.query("UPDATE demo.session SET value = value || $1::jsonb WHERE id = 1", [JSON.stringify(p)]);
  }

  private async append(kind: string, data: unknown): Promise<void> {
    await this.ensure();
    await this.pool.query("INSERT INTO demo.log(kind, data) VALUES ($1, $2::jsonb)", [kind, JSON.stringify(data)]);
  }
  appendEvent(e: TraceEvent): Promise<void> { return this.append("event", e); }
  appendAttempt(a: Attempt): Promise<void> { return this.append("attempt", a); }
  appendRun(r: RunRecord): Promise<void> { return this.append("run", r); }

  async tryStartRun(now: Date): Promise<boolean> {
    await this.ensure();
    const r = await this.pool.query(
      `UPDATE demo.session SET value = value || jsonb_build_object('running', true, 'runningSince', $1::text, 'error', null)
        WHERE id = 1 AND (coalesce((value->>'running')::boolean, false) = false
          OR (value->>'runningSince')::timestamptz < $1::timestamptz - make_interval(secs => $2))`,
      [now.toISOString(), RUN_TAKEOVER_MS / 1000]);
    return r.rowCount === 1;
  }

  async reset(): Promise<void> {
    await this.ensure();
    await this.pool.query("TRUNCATE demo.log");
    await this.pool.query("UPDATE demo.session SET value = $1::jsonb WHERE id = 1", [JSON.stringify(freshSession())]);
  }

  async close(): Promise<void> {
    await this.pool.end();
  }
}
