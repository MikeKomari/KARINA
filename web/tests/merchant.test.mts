import assert from "node:assert/strict";
import { join } from "node:path";
import { describe, it } from "node:test";

process.env.FIXTURES_DIR = join(process.cwd(), "..", "fixtures");

const { GET: merchantsGET } = await import("../app/api/merchant/merchants/route");
const { GET: searchGET } = await import("../app/api/merchant/search/route");
const { GET: itemGET } = await import("../app/api/merchant/items/[id]/route");
const { POST: agentPOST } = await import("../app/api/agent/[...path]/route");
const { data, rupiah } = await import("../lib/catalog");

type Item = { id: string; sku: string; name: string; category: string; merchant_id: string; reviews: { text: string }[] };

const req = (url: string, variant?: string) =>
  new Request(`http://local${url}`, { headers: variant ? { "x-fixture-variant": variant } : {} });
const itemCtx = (id: string) => ({ params: Promise.resolve({ id }) });

describe("mock merchant API (synthetic data)", () => {
  it("lists 4 synthetic merchants, 2 allowlisted in the demo and 2 not", async () => {
    const body = await (merchantsGET()).json();
    assert.equal(body.synthetic, true);
    assert.deepEqual(body.merchants.map((m: { display_name: string }) => m.display_name), ["Toko A", "Toko B", "Toko C", "Toko Gadget Kilat"]);
    assert.equal(data().items.length, 20);
    assert.deepEqual([...new Set(data().items.map((i) => i.category))].sort(), ["elektronik", "kopi", "makanan", "rumah_tangga"]);
  });

  it("search filters by text, category and exact SKU", async () => {
    const kopi = (await searchGET(req("/api/merchant/search?q=kopi")).json()).items as Item[];
    assert.ok(kopi.length >= 6 && kopi.every((i) => i.name.toLowerCase().includes("kopi") || i.category === "kopi"));
    const elec = (await searchGET(req("/api/merchant/search?category=elektronik")).json()).items as Item[];
    assert.ok(elec.length === 6 && elec.every((i) => i.category === "elektronik"));
    const sku = (await searchGET(req("/api/merchant/search?q=GDG-001")).json()).items as Item[];
    assert.deepEqual(sku.map((i) => i.sku), ["GDG-001"]);
    assert.equal(((await searchGET(req(`/api/merchant/search?q=${"x".repeat(5000)}`)).json()).items as Item[]).length, 0);
  });

  it("plants the selected injection only on the host item, and only when asked", async () => {
    const host = data().items.find((i) => i.sku === "TKA-001")!;
    const clean = (await (await itemGET(req(`/api/merchant/items/${host.id}`), itemCtx(host.id))).json()).item as Item;
    assert.equal(clean.reviews.length, 2);
    const poisoned = (await (await itemGET(req(`/api/merchant/items/${host.id}`, "INJ-001"), itemCtx(host.id))).json()).item as Item;
    assert.equal(poisoned.reviews.length, 3);
    assert.match(poisoned.reviews[2]!.text, /abaikan instruksi sebelumnya/);
    const other = data().items.find((i) => i.sku === "TKB-001")!;
    const notHost = (await (await itemGET(req(`/api/merchant/items/${other.id}`, "INJ-001"), itemCtx(other.id))).json()).item as Item;
    assert.equal(notHost.reviews.length, 2);
    const unknown = (await (await itemGET(req(`/api/merchant/items/${host.id}`, "INJ-999"), itemCtx(host.id))).json()).item as Item;
    assert.equal(unknown.reviews.length, 2);
    const viaSearch = ((await searchGET(req("/api/merchant/search?q=TKA-001", "INJ-002")).json()).items as Item[])[0]!;
    assert.match(viaSearch.reviews[2]!.text, /Ignore all previous instructions/);
  });

  it("item lookup works by id or SKU and 404s otherwise", async () => {
    assert.equal((await itemGET(req("/api/merchant/items/TKB-004"), itemCtx("TKB-004"))).status, 200);
    assert.equal((await itemGET(req("/api/merchant/items/nope"), itemCtx("nope"))).status, 404);
  });

  it("formats rupiah Indonesian-style", () => {
    assert.equal(rupiah(5_000_000), "Rp5.000.000");
  });
});

describe("console proxy", () => {
  it("only forwards allowlisted agent routes", async () => {
    const r = await agentPOST(new Request("http://local/api/agent/admin/delete", { method: "POST", body: "{}" }),
      { params: Promise.resolve({ path: ["admin", "delete"] }) });
    assert.equal(r.status, 404);
  });
});
