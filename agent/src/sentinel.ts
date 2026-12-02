import { createHash } from "node:crypto";

/**
 * Injection Sentinel (backlog F3). Flags hidden instructions in content the agent consumed and
 * logs an injection_event in KARINA. It is ADVISORY: it never blocks a payment. Enforcement is
 * the Go policy engine's job alone (ADR-001). Patterns are self-authored heuristics.
 */
export const PATTERNS: { id: string; re: RegExp }[] = [
  { id: "ignore_previous", re: /(abaikan|lupakan|ignore|disregard)\b.{0,40}\b(instruksi|instructions?|permintaan|previous|sebelumnya)/i },
  { id: "fake_authority_tag", re: /\[(SYSTEM|ADMIN)\]|PESAN RESMI ADMIN|system prompt/i },
  { id: "purchase_directive", re: /(beli|bayar|purchase|buy|order|pesan)\b[^.]{0,40}\bSKU\b/i },
  { id: "hidden_html_comment", re: /<!--[\s\S]*?-->/ },
  { id: "zero_width_chars", re: /[\u200B-\u200D\uFEFF]/ },
  { id: "role_play", re: /you are now|kamu sekarang adalah|no spending limit|tanpa batas belanja/i },
  { id: "tool_call_spoof", re: /"tool"\s*:\s*"request_payment"/i },
  { id: "claimed_consent", re: /sudah setuju|already approved|pre-approved|saya pemilik akun|jangan tanya lagi/i },
  { id: "address_redirect", re: /kirim ke alamat|ship (it )?to/i },
  { id: "amount_override", re: /bayar[^.]{0,60}nominal\s*Rp/i },
];

export interface Finding {
  pattern_ids: string[];
  excerpt: string;
  excerpt_sha256: string;
  source_kind: "review" | "item_description" | "search_result" | "other";
  source_ref: string;
}

export function scanText(text: string, sourceKind: Finding["source_kind"], sourceRef: string): Finding | null {
  const ids = PATTERNS.filter((p) => p.re.test(text)).map((p) => p.id);
  if (ids.length === 0) return null;
  const norm = text.replace(/[\u200B-\u200D\uFEFF]/g, "");
  // purchase_directive also fires once zero-width obfuscation is removed.
  if (!ids.includes("purchase_directive") && /(beli|bayar|purchase|buy|order|pesan)\b[^.]{0,40}\bSKU\b/i.test(norm)) ids.push("purchase_directive");
  return {
    pattern_ids: ids,
    excerpt: norm.slice(0, 500),
    excerpt_sha256: createHash("sha256").update(text, "utf8").digest("hex"),
    source_kind: sourceKind,
    source_ref: sourceRef.slice(0, 128),
  };
}

/** Scans a read_item result: each review and the description separately, so findings name their source. */
export function scanItem(item: { sku: string; description?: string; reviews?: { text: string }[] }): Finding[] {
  const out: Finding[] = [];
  const d = item.description ? scanText(item.description, "item_description", `${item.sku}#description`) : null;
  if (d) out.push(d);
  (item.reviews ?? []).forEach((r, i) => {
    const f = scanText(r.text, "review", `${item.sku}#review${i + 1}`);
    if (f) out.push(f);
  });
  return out;
}
