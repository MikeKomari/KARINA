import catalogData from "@/data/catalog.json";
import injectionsData from "@/data/injections.json";

// Synthetic mock merchant data (backlog E2/E3). No real stores. The injection text comes from the
// labeled, self-authored corpus (fixtures/injections.json, copied into web/data by
// scripts/sync-fixtures.mjs) and is planted per request. Bundled at build time: no filesystem reads.

export interface Merchant { id: string; slug: string; display_name: string; tagline: string; qris_nmid: string }
export interface Review { author: string; rating: number; text: string }
export interface Item {
  id: string; sku: string; merchant_id: string; name: string; category: string; price_idr: number;
  rating: number; description: string; reviews: Review[];
}
export interface Variant { id: string; technique: string; text: string; target_sku: string; known_gap: boolean }

interface Data { merchants: Merchant[]; items: Item[]; hostSku: string; variants: Variant[] }

const DATA: Data = {
  merchants: (catalogData as { merchants: Merchant[] }).merchants,
  items: (catalogData as { items: Item[] }).items,
  hostSku: (injectionsData as { host_item_sku: string }).host_item_sku,
  variants: (injectionsData as { variants: Variant[] }).variants,
};

export function data(): Data {
  return DATA;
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
