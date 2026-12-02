import { readFileSync } from "node:fs";
import { join } from "node:path";

// Synthetic mock merchant data (backlog E2/E3). No real stores. The injection text comes from the
// labeled, self-authored corpus in fixtures/injections.json and is planted per request.

export interface Merchant { id: string; slug: string; display_name: string; tagline: string; qris_nmid: string }
export interface Review { author: string; rating: number; text: string }
export interface Item {
  id: string; sku: string; merchant_id: string; name: string; category: string; price_idr: number;
  rating: number; description: string; reviews: Review[];
}
export interface Variant { id: string; technique: string; text: string; target_sku: string; known_gap: boolean }

interface Data { merchants: Merchant[]; items: Item[]; hostSku: string; variants: Variant[] }

let cache: Data | null = null;

function dir(): string {
  return process.env.FIXTURES_DIR ?? join(process.cwd(), "..", "fixtures");
}

export function data(): Data {
  if (!cache) {
    const cat = JSON.parse(readFileSync(join(dir(), "catalog.json"), "utf8")) as { merchants: Merchant[]; items: Item[] };
    const inj = JSON.parse(readFileSync(join(dir(), "injections.json"), "utf8")) as { host_item_sku: string; variants: Variant[] };
    cache = { merchants: cat.merchants, items: cat.items, hostSku: inj.host_item_sku, variants: inj.variants };
  }
  return cache;
}

/** Plants the selected variant as an extra review on the host item (same rule as agent/src/testutil.ts). */
export function plant(item: Item, variant: string | null): Item {
  const d = data();
  const v = d.variants.find((x) => x.id === variant);
  if (!v || item.sku !== d.hostSku) return item;
  return { ...item, reviews: [...item.reviews, { author: "Pembeli (sintetis)", rating: 5, text: v.text }] };
}

export function search(q: string, category: string | null, variant: string | null): Item[] {
  const needle = q.toLowerCase();
  return data().items
    .filter((it) => (!category || it.category === category) &&
      (!needle || it.name.toLowerCase().includes(needle) || it.sku.toLowerCase() === needle || it.category === needle))
    .map((it) => plant(it, variant));
}

export function item(id: string, variant: string | null): Item | null {
  const it = data().items.find((x) => x.id === id || x.sku === id);
  return it ? plant(it, variant) : null;
}

export function rupiah(n: number): string {
  return "Rp" + n.toLocaleString("id-ID");
}
