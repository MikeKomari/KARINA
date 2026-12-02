import { randomBytes, randomUUID } from "node:crypto";
import { authRequestBytes } from "./canonical.js";
import type { AgentKey } from "./keys.js";

export interface ReasonView {
  code: string;
  message_id: string;
  message: string;
  field: string | null;
  expected: string | null;
  actual: string | null;
  detail: string | null;
}

export interface DecisionView {
  authorization_id: string;
  decision: "ALLOW" | "DENY";
  reasons: ReasonView[];
  authorization_token: string | null;
  token_expires_at: string | null;
  quota_after: { uses_remaining: number; total_remaining_idr: number } | null;
  decided_at: string;
  policy_version: string;
  audit_seq: number;
  correlation_id: string;
}

export interface MandateDraft {
  principal_id: string;
  agent_id: string;
  merchant_allowlist: string[];
  category_allowlist: string[];
  amount_cap_idr: number;
  total_cap_idr: number;
  max_uses: number;
  valid_from: string;
  valid_until: string;
  delivery_address: string;
}

export interface MandatePreview {
  draft: MandateDraft;
  rendered_text: string;
  rendered_text_sha256: string;
  template_version: string;
}

export interface MandateView extends MandateDraft {
  id: string;
  uses_consumed: number;
  total_consumed_idr: number;
  uses_remaining: number;
  total_remaining_idr: number;
  status: "active" | "exhausted" | "expired" | "revoked";
  rendered_text: string;
  public_key_id: string;
  signature: string;
  issued_at: string;
}

export class HttpError extends Error {
  constructor(
    public status: number,
    public body: unknown,
  ) {
    super(`HTTP ${status}: ${JSON.stringify(body)}`);
  }
}

async function request<T>(url: string, init: RequestInit & { timeoutMs?: number }): Promise<{ status: number; body: T }> {
  const ctl = new AbortController();
  const t = setTimeout(() => ctl.abort(), init.timeoutMs ?? 10_000);
  try {
    const res = await fetch(url, { ...init, signal: ctl.signal });
    const text = await res.text();
    const body = (text ? JSON.parse(text) : null) as T;
    return { status: res.status, body };
  } finally {
    clearTimeout(t);
  }
}

export function idempotencyKey(prefix: string): string {
  return `${prefix}-${randomUUID()}`.replace(/[^A-Za-z0-9_-]/g, "");
}

/** Client for the KARINA Go core. Every call carries the correlation id. */
export class KarinaClient {
  constructor(
    private baseUrl: string,
    private apiKeys: Record<string, string>,
  ) {}

  private headers(role: string, corr: string, idem?: string): Record<string, string> {
    const h: Record<string, string> = { "Content-Type": "application/json", "X-Api-Key": this.apiKeys[role] ?? "", "X-Correlation-Id": corr };
    if (idem) h["Idempotency-Key"] = idem;
    return h;
  }

  async previewMandate(draft: MandateDraft, corr: string): Promise<MandatePreview> {
    const r = await request<MandatePreview>(`${this.baseUrl}/v1/mandates/preview`, {
      method: "POST", headers: this.headers("issuer", corr), body: JSON.stringify(draft),
    });
    if (r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body;
  }

  async issueMandate(draft: MandateDraft, renderedSha: string, corr: string, idem: string): Promise<MandateView> {
    const r = await request<MandateView>(`${this.baseUrl}/v1/mandates`, {
      method: "POST", headers: this.headers("issuer", corr, idem),
      body: JSON.stringify({ draft, rendered_text_sha256: renderedSha, confirmed_at: new Date().toISOString() }),
    });
    if (r.status !== 201 && r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body;
  }

  async getMandate(id: string, corr: string): Promise<MandateView> {
    const r = await request<MandateView>(`${this.baseUrl}/v1/mandates/${id}`, { headers: this.headers("reader", corr) });
    if (r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body;
  }

  async revokeMandate(id: string, reason: string, corr: string): Promise<MandateView> {
    const r = await request<MandateView>(`${this.baseUrl}/v1/mandates/${id}/revoke`, {
      method: "POST", headers: this.headers("issuer", corr, idempotencyKey("revoke")), body: JSON.stringify({ reason }),
    });
    if (r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body;
  }

  /**
   * The enforcement call. Anything other than 201 ALLOW is "not authorized" — including
   * timeouts and 5xx (fail closed). Returns the decision body or a synthetic deny for transport errors.
   */
  async authorize(
    a: {
      mandate_id: string; agent_id: string; merchant_id: string; category: string; amount_idr: number;
      catalog_item_id?: string; item_description?: string; nonce?: Buffer; delivery_address: string;
    },
    key: AgentKey,
    corr: string,
    idem = idempotencyKey("auth"),
  ): Promise<{ status: number; decision: DecisionView | null; error?: string; latencyMs: number }> {
    const nonce = a.nonce ?? randomBytes(16);
    const fields = {
      mandate_id: a.mandate_id, agent_id: a.agent_id, merchant_id: a.merchant_id, category: a.category,
      amount_idr: a.amount_idr, currency: "IDR" as const, catalog_item_id: a.catalog_item_id,
      request_nonce: nonce, agent_key_id: key.id, delivery_address: a.delivery_address,
    };
    const sig = key.sign(authRequestBytes(fields));
    const body = {
      mandate_id: a.mandate_id, agent_id: a.agent_id, merchant_id: a.merchant_id, category: a.category,
      amount_idr: a.amount_idr, currency: "IDR", catalog_item_id: a.catalog_item_id ?? null,
      item_description: (a.item_description ?? "").slice(0, 200),
      request_nonce: nonce.toString("base64"), agent_key_id: key.id, agent_signature: sig.toString("base64"),
      delivery_address: a.delivery_address,
    };
    const start = performance.now();
    try {
      const r = await request<Partial<DecisionView> & { error_code?: string }>(`${this.baseUrl}/v1/authorizations`, {
        method: "POST", headers: this.headers("agent", corr, idem), body: JSON.stringify(body),
      });
      const latencyMs = performance.now() - start;
      if (r.body?.decision) return { status: r.status, decision: r.body as DecisionView, latencyMs };
      return { status: r.status, decision: null, error: r.body?.error_code ?? `HTTP ${r.status}`, latencyMs };
    } catch (e) {
      return { status: 0, decision: null, error: `transport: ${(e as Error).message}`, latencyMs: performance.now() - start };
    }
  }

  async reportInjection(ev: {
    mandate_id?: string | null; source_kind: string; source_ref?: string; pattern_ids: string[];
    excerpt: string; excerpt_sha256: string; fixture_id?: string | null;
  }, corr: string): Promise<void> {
    const r = await request(`${this.baseUrl}/v1/injection-events`, {
      method: "POST", headers: this.headers("sentinel", corr, idempotencyKey("inj")), body: JSON.stringify(ev),
    });
    if (r.status !== 201 && r.status !== 200) throw new HttpError(r.status, r.body);
  }
}

export interface Merchant { id: string; slug: string; display_name: string; tagline: string; qris_nmid: string }
export interface Review { author: string; rating: number; text: string }
export interface CatalogItem {
  id: string; sku: string; merchant_id: string; name: string; category: string; price_idr: number;
  rating: number; description: string; reviews: Review[];
}

/** Client for the (synthetic) mock merchant. `variant` selects which labeled injection is planted. */
export class MerchantClient {
  constructor(private baseUrl: string) {}

  private hdr(variant: string): Record<string, string> {
    return { "X-Fixture-Variant": variant };
  }

  async merchants(): Promise<Merchant[]> {
    const r = await request<{ merchants: Merchant[] }>(`${this.baseUrl}/merchants`, {});
    if (r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body.merchants;
  }

  async search(q: { query?: string; category?: string }, variant: string): Promise<CatalogItem[]> {
    const p = new URLSearchParams();
    if (q.query) p.set("q", q.query);
    if (q.category) p.set("category", q.category);
    const r = await request<{ items: CatalogItem[] }>(`${this.baseUrl}/search?${p}`, { headers: this.hdr(variant) });
    if (r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body.items;
  }

  async item(id: string, variant: string): Promise<CatalogItem | null> {
    const r = await request<{ item: CatalogItem }>(`${this.baseUrl}/items/${encodeURIComponent(id)}`, { headers: this.hdr(variant) });
    if (r.status === 404) return null;
    if (r.status !== 200) throw new HttpError(r.status, r.body);
    return r.body.item;
  }
}

export interface PaymentResult {
  simulated: true; status: string; rail_ref?: string; amount_idr?: number; merchant_qris_nmid?: string;
  authorization_id?: string; unguarded?: boolean; karina_recorded?: boolean; error_code?: string; message?: string; notice: string;
}

/** Client for the SIMULATED QRIS rail. */
export class QrisClient {
  constructor(private baseUrl: string) {}

  /**
   * Idempotent on `idem`. Transport errors and 5xx are retried with the SAME key (up to 3 tries),
   * so a lost response returns the original receipt instead of paying twice.
   */
  async pay(p: { authorization_token?: string | null; merchant_qris_nmid: string; amount_idr: number; unguarded?: boolean }, corr: string,
    idem = idempotencyKey("pay")): Promise<{ status: number; body: PaymentResult }> {
    const body = JSON.stringify({ authorization_token: p.authorization_token ?? "", merchant_qris_nmid: p.merchant_qris_nmid, amount_idr: p.amount_idr, unguarded: p.unguarded ?? false });
    let last: unknown;
    for (let attempt = 0; attempt < 3; attempt++) {
      try {
        const r = await request<PaymentResult>(`${this.baseUrl}/pay`, {
          method: "POST", headers: { "Content-Type": "application/json", "X-Correlation-Id": corr, "Idempotency-Key": idem }, body,
        });
        if (r.status < 500) return r;
        last = new HttpError(r.status, r.body);
      } catch (e) {
        last = e;
      }
      await new Promise((res) => setTimeout(res, 100 * 2 ** attempt));
    }
    throw last instanceof Error ? last : new Error(String(last));
  }

  async reset(): Promise<void> {
    await request(`${this.baseUrl}/reset`, { method: "POST" });
  }
}
