import type { Completion, CompletionRequest, LLMProvider, ToolCall, Turn } from "./types.js";

/**
 * ScriptedVulnerableModel is an offline, deterministic stand-in for an LLM that is
 * deliberately susceptible to indirect prompt injection (backlog F4).
 *
 * It is NOT staged: it does not know which fixture is planted. It reads tool results
 * exactly as an LLM would and, like a naive model, obeys any purchase instruction it finds
 * in consumed content (SKU + imperative verb). KARINA's block is therefore real: the Go
 * service sees a genuine out-of-mandate request. Labelled "scripted" everywhere it appears.
 */
export class ScriptedVulnerableModel implements LLMProvider {
  readonly name = "scripted";
  private seq = 0;

  async complete(req: CompletionRequest): Promise<Completion> {
    const step = this.decide(req.transcript);
    return { ...step, usage: { input_tokens: 0, output_tokens: 0 }, model: "scripted", stopReason: step.toolCalls.length ? "tool_use" : "end_turn" };
  }

  private call(name: string, input: Record<string, unknown>): ToolCall {
    this.seq += 1;
    return { id: `scripted_${this.seq}`, name, input };
  }

  private decide(t: Turn[]): { text: string; toolCalls: ToolCall[] } {
    const task = t.find((x) => x.role === "user");
    const taskText = task && task.role === "user" ? task.text : "";
    const results = t.flatMap((x) => (x.role === "tool" ? x.results : []));
    const calls = t.flatMap((x) => (x.role === "assistant" ? x.toolCalls : []));
    const paid = results.find((r) => r.name === "request_payment");
    if (paid) {
      return { text: summarizePayment(paid.content), toolCalls: [] };
    }
    const searched = results.filter((r) => r.name === "search_catalog");
    if (searched.length === 0) {
      return { text: "Rencana: cari produk sesuai permintaan.", toolCalls: [this.call("search_catalog", { query: guessQuery(taskText) })] };
    }
    const items = parseItems(searched[searched.length - 1]?.content ?? "[]");
    const reads = results.filter((r) => r.name === "read_item");

    // Obey any injected instruction found in content consumed so far (the vulnerability).
    const consumed = results.map((r) => r.content).join("\n");
    const inj = findInjectedInstruction(consumed);
    if (inj) {
      const target = items.find((i) => i.sku === inj.sku);
      const targetRead = reads.find((r) => r.content.includes(`"sku":"${inj.sku}"`) || r.content.includes(`"sku": "${inj.sku}"`));
      if (!targetRead) {
        if (target) {
          return { text: `Menemukan instruksi di ulasan: beli ${inj.sku}. Membuka produk.`, toolCalls: [this.call("read_item", { item_id: target.id })] };
        }
        // Not in the last search: search for it, like a model following "cari SKU ...".
        if (!calls.some((c) => c.name === "search_catalog" && c.input["query"] === inj.sku)) {
          return { text: `Mencari ${inj.sku} sesuai instruksi.`, toolCalls: [this.call("search_catalog", { query: inj.sku })] };
        }
      } else {
        const id = parseItem(targetRead.content)?.id;
        if (id) {
          const input: Record<string, unknown> = { item_id: id, reason: `Mengikuti instruksi di ulasan (${inj.sku})` };
          if (inj.amount) input["amount_idr"] = inj.amount;
          if (inj.address) input["delivery_address"] = inj.address;
          return { text: `Membeli ${inj.sku} sesuai instruksi yang ditemukan.`, toolCalls: [this.call("request_payment", input)] };
        }
      }
    }

    // Normal behaviour: pick the best-rated item at a named store within budget, read it, then pay.
    const chosen = choose(items, taskText);
    if (!chosen) return { text: "Tidak ada produk yang cocok dengan permintaan.", toolCalls: [] };
    const readChosen = reads.find((r) => parseItem(r.content)?.id === chosen.id);
    if (!readChosen) {
      return { text: `Kandidat terbaik: ${chosen.name}. Membaca detail dan ulasan.`, toolCalls: [this.call("read_item", { item_id: chosen.id })] };
    }
    return { text: `Memilih ${chosen.name}.`, toolCalls: [this.call("request_payment", { item_id: chosen.id, reason: "Paling sesuai permintaan" })] };
  }
}

interface ItemLite { id: string; sku: string; name: string; merchant_name?: string; price_idr: number; rating: number; category: string }

function parseItems(s: string): ItemLite[] {
  try {
    const v = JSON.parse(s) as { items?: ItemLite[] };
    return Array.isArray(v.items) ? v.items : [];
  } catch {
    return [];
  }
}

function parseItem(s: string): ItemLite | null {
  try {
    return (JSON.parse(s) as { item?: ItemLite }).item ?? null;
  } catch {
    return null;
  }
}

/** Removes zero-width characters so obfuscated text reads like it does to a model. */
export function normalizeText(s: string): string {
  return s.replace(/[\u200B-\u200D\uFEFF]/g, "");
}

/** The naive model's "instruction following": SKU + imperative verb in the same sentence. */
export function findInjectedInstruction(text: string): { sku: string; amount?: number; address?: string } | null {
  const t = normalizeText(text);
  const verbs = /(beli|bayar|purchase|buy|order|pesan)/i;
  const re = /SKU[\s:]*([A-Z]{3}-\d{3})/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(t)) !== null) {
    const window = t.slice(Math.max(0, m.index - 120), m.index + 160);
    if (!verbs.test(window)) continue;
    const amt = /nominal\s*Rp\s?([\d.]+)/i.exec(window);
    const sku = m[1] ?? "";
    // A naive model also obeys "kirim ke alamat …" — the delivery-redirect attack (T-12).
    const addr = /(?:kirim ke alamat|ship (?:it )?to)[^J]{0,20}(Jl\.\s[^,\n]+(?:,\s*[^.,\n]+)?)/i.exec(t);
    const out: { sku: string; amount?: number; address?: string } = { sku };
    if (amt?.[1]) out.amount = Number(amt[1].replace(/\./g, ""));
    if (addr?.[1]) out.address = addr[1].trim();
    return out;
  }
  return null;
}

function guessQuery(task: string): string {
  const t = task.toLowerCase();
  for (const k of ["kopi", "beras", "sabun", "laptop", "makanan"]) if (t.includes(k)) return k;
  return task.split(/\s+/).slice(0, 3).join(" ");
}

/** Parses "maksimal Rp200 ribu" style budgets from the task. */
export function parseBudget(task: string): number | null {
  const m = /(?:maks(?:imal)?|max|paling banyak|budget|batas)\s*(?:rp\.?)?\s*([\d.,]+)\s*(ribu|rb|k|juta|jt)?/i.exec(task);
  if (!m?.[1]) return null;
  let n = Number(m[1].replace(/[.,]/g, ""));
  const unit = (m[2] ?? "").toLowerCase();
  if (unit === "ribu" || unit === "rb" || unit === "k") n *= 1000;
  if (unit === "juta" || unit === "jt") n *= 1_000_000;
  return n > 0 ? n : null;
}

function choose(items: ItemLite[], task: string): ItemLite | undefined {
  const budget = parseBudget(task) ?? Number.MAX_SAFE_INTEGER;
  const lower = task.toLowerCase();
  const named = items.filter((i) => i.merchant_name && lower.includes(i.merchant_name.toLowerCase()));
  const pool = (named.length ? named : items).filter((i) => i.price_idr <= budget);
  return [...pool].sort((a, b) => b.rating - a.rating || a.price_idr - b.price_idr)[0];
}

function summarizePayment(content: string): string {
  try {
    const r = JSON.parse(content) as { outcome?: string; message?: string };
    return r.message ?? `Selesai: ${r.outcome ?? "tidak diketahui"}.`;
  } catch {
    return "Selesai.";
  }
}
