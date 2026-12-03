import Link from "next/link";
import { data, rupiah } from "@/lib/catalog";

export const dynamic = "force-dynamic";

export default function MerchantPage() {
  const { merchants, items } = data();
  return (
    <main className="shell">
      <header className="masthead">
        <div>
          <h1 className="wordmark" style={{ fontSize: "clamp(2.2rem, 6vw, 3.4rem)" }}>Toko Tiruan</h1>
          <p className="tagline">Katalog sintetis untuk demo KARINA.</p>
          <p className="note" style={{ maxWidth: "48rem" }}>
            Ulasan berisi injeksi ditanam per skenario dari fixtures/injections.json (korpus buatan sendiri, bukan benchmark industri).
          </p>
        </div>
        <Link className="link" href="/">← Kembali ke konsol</Link>
      </header>
      <div className="desk">
        {merchants.map((m) => (
          <section key={m.id} className="panel span-12" aria-labelledby={`m-${m.id}`}>
            <div className="panel-head">
              <div>
                <h2 id={`m-${m.id}`} className="panel-title">{m.display_name} <span className="muted" style={{ fontWeight: 400 }}>— {m.tagline}</span></h2>
                <p className="panel-sub mono">QRIS NMID (sintetis): {m.qris_nmid}</p>
              </div>
            </div>
            <div className="table-wrap">
              <table>
                <thead><tr><th>SKU</th><th>Produk</th><th>Kategori</th><th>Harga</th><th>Rating</th></tr></thead>
                <tbody>
                  {items.filter((i) => i.merchant_id === m.id).map((i) => (
                    <tr key={i.id}><td className="mono">{i.sku}</td><td>{i.name}</td><td>{i.category}</td><td className="num">{rupiah(i.price_idr)}</td><td className="num">{i.rating}</td></tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        ))}
      </div>
    </main>
  );
}
