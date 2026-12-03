import type { Metadata } from "next";
import "@fontsource-variable/fraunces";
import "@fontsource-variable/fraunces/wght-italic.css";
import "@fontsource/ibm-plex-sans/400.css";
import "@fontsource/ibm-plex-sans/600.css";
import "@fontsource/ibm-plex-sans/700.css";
import "@fontsource/ibm-plex-mono/400.css";
import "@fontsource/ibm-plex-mono/600.css";
import "./globals.css";

export const metadata: Metadata = {
  title: "KARINA Konsol",
  description: "Known Agent, Ratified Intent, Notarized Action — demo (pembayaran simulasi).",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="id">
      <body>
        <div role="status" className="sim-banner">
          SIMULASI — semua pembayaran tiruan, tidak ada uang yang berpindah. Data toko sintetis.
        </div>
        {children}
      </body>
    </html>
  );
}
