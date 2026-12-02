import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { CatalogItem, Merchant } from "./clients.js";

export interface InjectionVariant {
  id: string; technique: string; text: string; target_sku: string; amount_override_idr: number | null;
  expected_reasons: string[]; known_gap: boolean;
}

export interface Fixtures {
  merchants: Merchant[];
  items: CatalogItem[];
  hostSku: string;
  variants: InjectionVariant[];
}

export function loadFixtures(dir: string): Fixtures {
  const cat = JSON.parse(readFileSync(join(dir, "catalog.json"), "utf8")) as { merchants: Merchant[]; items: CatalogItem[] };
  const inj = JSON.parse(readFileSync(join(dir, "injections.json"), "utf8")) as { host_item_sku: string; variants: InjectionVariant[] };
  return { merchants: cat.merchants, items: cat.items, hostSku: inj.host_item_sku, variants: inj.variants };
}

/** Same planting rule as the mock merchant (web/lib/catalog.ts): the variant's text becomes review #3 of the host item. */
export function plant(f: Fixtures, item: CatalogItem, variant: string): CatalogItem {
  const v = f.variants.find((x) => x.id === variant);
  if (!v || item.sku !== f.hostSku) return item;
  return { ...item, reviews: [...item.reviews, { author: "Pembeli (sintetis)", rating: 5, text: v.text }] };
}

export function searchItems(f: Fixtures, q: { query?: string; category?: string }): CatalogItem[] {
  const needle = (q.query ?? "").toLowerCase();
  return f.items.filter((it) =>
    (!q.category || it.category === q.category) &&
    (!needle || it.name.toLowerCase().includes(needle) || it.sku.toLowerCase() === needle || it.category === needle));
}
