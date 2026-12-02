import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "KARINA Konsol",
  description: "Known Agent, Ratified Intent, Notarized Action — demo (pembayaran simulasi).",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="id">
      <body>
        <div role="status" className="bg-black text-white text-center py-2 font-bold">
          SIMULASI — semua pembayaran tiruan, tidak ada uang yang berpindah. Data toko sintetis.
        </div>
        {children}
      </body>
    </html>
  );
}
