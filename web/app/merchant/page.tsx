import { data, rupiah } from "@/lib/catalog";

export const dynamic = "force-dynamic";

export default function MerchantPage() {
  const { merchants, items } = data();
  return (
    <main className="max-w-5xl mx-auto p-4 space-y-4">
      <h1>Toko Tiruan (sintetis)</h1>
      <p className="muted">Katalog palsu untuk demo. Ulasan berisi injeksi ditanam per skenario dari fixtures/injections.json (korpus buatan sendiri, bukan benchmark industri).</p>
      {merchants.map((m) => (
        <section key={m.id}>
          <h2>{m.display_name} <span className="muted">— {m.tagline}</span></h2>
          <p className="muted">QRIS NMID (sintetis): {m.qris_nmid}</p>
          <table>
            <thead><tr><th>SKU</th><th>Produk</th><th>Kategori</th><th>Harga</th><th>Rating</th></tr></thead>
            <tbody>
              {items.filter((i) => i.merchant_id === m.id).map((i) => (
                <tr key={i.id}><td>{i.sku}</td><td>{i.name}</td><td>{i.category}</td><td>{rupiah(i.price_idr)}</td><td>{i.rating}</td></tr>
              ))}
            </tbody>
          </table>
        </section>
      ))}
    </main>
  );
}
