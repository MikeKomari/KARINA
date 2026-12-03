import type { MandateDraft, Merchant } from "./clients.js";
import { parseBudget } from "./llm/scripted.js";
import type { LLMProvider } from "./llm/types.js";

/**
 * Mandate Builder (backlog F1): natural Indonesian instruction -> structured intent -> draft.
 * It asks ONE clarifying question when something is missing or ambiguous, and never guesses.
 * The text the human confirms is rendered by KARINA (Go), not here and not by an LLM.
 */

export type Recurrence = "once" | "monthly" | "unclear";

export interface Intent {
  merchantIds: string[];
  categories: string[];
  amountCapIdr: number | null;
  recurrence: Recurrence | null;
}

export interface ClarifyOption {
  id: string;
  label: string;
  patch: Partial<Intent>;
}

export type BuildResult =
  | { kind: "ready"; intent: Intent; draft: MandateDraft }
  | { kind: "clarify"; intent: Intent; question: string; options: ClarifyOption[] }
  | { kind: "reject"; intent: Intent; message: string };

const CATEGORY_WORDS: [RegExp, string][] = [
  [/\b(kopi|coffee)\b/i, "kopi"],
  [/\b(makanan|makan|snack|camilan|beras|roti)\b/i, "makanan"],
  [/\b(elektronik|gadget|laptop|ponsel|hp)\b/i, "elektronik"],
  [/\b(sabun|sapu|rumah tangga|kebersihan)\b/i, "rumah_tangga"],
];
const CATEGORY_LABEL: Record<string, string> = { kopi: "kopi", makanan: "makanan", elektronik: "elektronik", rumah_tangga: "rumah tangga" };

/** Rule-based extraction. Deterministic; used offline and as the LLM's safety net. */
export function extractIntentRules(text: string, merchants: Merchant[]): Intent {
  const lower = text.toLowerCase();
  // Longest names first so "Toko Gadget Kilat" is not also read as a shorter name.
  const byLen = [...merchants].sort((a, b) => b.display_name.length - a.display_name.length);
  const ids: string[] = [];
  let rest = lower;
  for (const m of byLen) {
    const n = m.display_name.toLowerCase();
    const re = new RegExp(`\\b${n.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\b`);
    if (re.test(rest)) {
      ids.push(m.id);
      rest = rest.replace(re, " ");
    }
  }
  const categories = CATEGORY_WORDS.filter(([re]) => re.test(text)).map(([, c]) => c);
  const recurring = /\b(bulanan|tiap bulan|setiap bulan|per bulan|monthly|langganan|rutin)\b/i.test(text);
  return {
    merchantIds: ids,
    categories: [...new Set(categories)],
    amountCapIdr: parseBudget(text),
    recurrence: recurring ? "unclear" : "once",
  };
}

/**
 * Code keeps the last word on ambiguity: when the rules see a frequency word ("bulanan", "rutin"),
 * the human is asked, whatever the model inferred. The model may fill gaps; it may not skip a question.
 */
export function guardIntent(fromModel: Intent, fromRules: Intent): Intent {
  return fromRules.recurrence === "unclear" ? { ...fromModel, recurrence: "unclear" } : fromModel;
}

/** LLM extraction: the model fills a typed form; null means "not stated". Code decides what to ask. */
export async function extractIntentLLM(llm: LLMProvider, text: string, merchants: Merchant[]): Promise<Intent> {
  const c = await llm.complete({
    system: "Extract a shopping mandate from an Indonesian instruction. Call record_intent exactly once. Use null for anything the user did not state explicitly. Never guess. If the instruction uses a frequency word such as \"bulanan\" without saying whether it means one order or repeated orders, set recurrence to \"unclear\".",
    transcript: [{ role: "user", text }],
    tools: [{
      name: "record_intent",
      description: "Record the structured intent.",
      input_schema: {
        type: "object", additionalProperties: false,
        required: ["merchant_names", "categories", "amount_cap_idr", "recurrence"],
        properties: {
          merchant_names: { type: "array", items: { type: "string", enum: merchants.map((m) => m.display_name) } },
          categories: { type: "array", items: { type: "string", enum: ["kopi", "makanan", "elektronik", "rumah_tangga"] } },
          amount_cap_idr: { type: ["integer", "null"] },
          recurrence: { type: ["string", "null"], enum: ["once", "monthly", "unclear", null] },
        },
      },
    }],
    maxTokens: 2000,
  });
  const call = c.toolCalls.find((x) => x.name === "record_intent");
  if (!call) throw new Error("model did not return an intent");
  const i = call.input as { merchant_names?: string[]; categories?: string[]; amount_cap_idr?: number | null; recurrence?: Recurrence | null };
  const names = new Set((i.merchant_names ?? []).map((n) => n.toLowerCase()));
  return {
    merchantIds: merchants.filter((m) => names.has(m.display_name.toLowerCase())).map((m) => m.id),
    categories: (i.categories ?? []).filter((x) => CATEGORY_LABEL[x]),
    amountCapIdr: typeof i.amount_cap_idr === "number" && i.amount_cap_idr > 0 ? i.amount_cap_idr : null,
    recurrence: i.recurrence ?? null,
  };
}

function rupiah(n: number): string {
  return "Rp" + n.toLocaleString("id-ID");
}

/** What is still missing, in the order we would ask. */
function missing(i: Intent): ("amount" | "merchant" | "category" | "recurrence")[] {
  const out: ("amount" | "merchant" | "category" | "recurrence")[] = [];
  if (!i.amountCapIdr) out.push("amount");
  if (i.merchantIds.length === 0) out.push("merchant");
  if (i.categories.length === 0) out.push("category");
  if (i.recurrence === null || i.recurrence === "unclear") out.push("recurrence");
  return out;
}

export function question(i: Intent, merchants: Merchant[]): { question: string; options: ClarifyOption[] } | null {
  const first = missing(i)[0];
  switch (first) {
    case "amount":
      return { question: "Berapa batas maksimal per transaksi?", options: [100_000, 200_000, 500_000].map((v) => ({ id: `amount_${v}`, label: rupiah(v), patch: { amountCapIdr: v } })) };
    case "merchant":
      return { question: "Dari toko mana agen boleh membeli?", options: merchants.map((m) => ({ id: `merchant_${m.slug}`, label: m.display_name, patch: { merchantIds: [m.id] } })) };
    case "category":
      return { question: "Kategori barang apa yang boleh dibeli?", options: Object.entries(CATEGORY_LABEL).map(([k, v]) => ({ id: `category_${k}`, label: v, patch: { categories: [k] } })) };
    case "recurrence":
      return {
        question: "Maksud \"bulanan\": sekali pesan untuk bulan ini, atau pesanan berulang setiap bulan?",
        options: [
          { id: "once", label: "Sekali saja (berlaku 30 hari)", patch: { recurrence: "once" } },
          { id: "monthly", label: "Berulang: maks. 3 kali dalam 3 bulan", patch: { recurrence: "monthly" } },
        ],
      };
    default:
      return null;
  }
}

/** Builds the draft once nothing is missing. Times are truncated to the minute (they are shown to the minute). */
export function toDraft(i: Intent, principalId: string, agentId: string, now: Date, deliveryAddress: string): MandateDraft {
  const start = new Date(Math.floor(now.getTime() / 60_000) * 60_000);
  const monthly = i.recurrence === "monthly";
  const days = monthly ? 90 : 30;
  const cap = i.amountCapIdr ?? 0;
  return {
    principal_id: principalId, agent_id: agentId,
    merchant_allowlist: [...i.merchantIds].sort(), category_allowlist: [...i.categories].sort(),
    amount_cap_idr: cap, total_cap_idr: monthly ? cap * 3 : cap, max_uses: monthly ? 3 : 1,
    valid_from: start.toISOString(), valid_until: new Date(start.getTime() + days * 86_400_000).toISOString(),
    delivery_address: deliveryAddress,
  };
}

/**
 * First pass: if something is missing, ask exactly one question. After the answer (answered=true),
 * anything still missing is rejected with a request to restate — the builder never fills gaps itself.
 */
/** `deliveryAddress` is the principal's saved address; the human sees it in KARINA's confirmation text. */
export function build(i: Intent, merchants: Merchant[], principalId: string, agentId: string, now: Date, answered: boolean,
  deliveryAddress: string): BuildResult {
  const q = question(i, merchants);
  if (!q) return { kind: "ready", intent: i, draft: toDraft(i, principalId, agentId, now, deliveryAddress) };
  if (!answered) return { kind: "clarify", intent: i, ...q };
  const labels: Record<string, string> = { amount: "batas nominal", merchant: "toko", category: "kategori", recurrence: "frekuensi" };
  return { kind: "reject", intent: i, message: `Instruksi belum lengkap (${missing(i).map((m) => labels[m]).join(", ")}). Mohon tulis ulang dengan lengkap; saya tidak akan menebak.` };
}

export function applyPatch(i: Intent, patch: Partial<Intent>): Intent {
  return { ...i, ...patch };
}
