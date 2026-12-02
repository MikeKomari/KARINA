# KARINA — Glossary / Glosarium

| English | Bahasa Indonesia | Meaning (plain English) | Arti (bahasa sederhana) |
|---|---|---|---|
| **Mandate** | **Mandat / Izin belanja** | A signed, limited permission from a person to an agent: which shops, which categories, how much, how many times, until when. | Izin bertanda tangan digital dari seseorang kepada agen: toko mana, kategori apa, berapa banyak, berapa kali, sampai kapan. |
| **Principal** | **Pemilik dana** | The human whose money is spent and who grants the mandate. | Orang yang uangnya dipakai dan yang memberi izin. |
| **Agent** | **Agen** | The AI program that shops on the principal's behalf. It can ask to pay; it cannot decide. | Program AI yang berbelanja atas nama pemilik dana. Boleh meminta bayar, tidak boleh memutuskan. |
| **Constraint** | **Batasan** | One rule inside a mandate, e.g. merchant allowlist, amount cap, time window. | Satu aturan di dalam mandat, misalnya daftar toko, batas nominal, rentang waktu. |
| **Allowlist** | **Daftar yang diizinkan** | The only merchants or categories allowed; everything else is refused. | Satu-satunya toko atau kategori yang boleh; selain itu ditolak. |
| **Amount cap** | **Batas per transaksi** | Maximum rupiah for one payment. | Nominal rupiah tertinggi untuk satu pembayaran. |
| **Total cap** | **Batas total** | Maximum rupiah across all uses of the mandate. | Nominal rupiah tertinggi untuk seluruh pemakaian mandat. |
| **Delivery address** | **Alamat pengiriman** | The only address goods may be shipped to, signed into the mandate. | Satu-satunya alamat tujuan pengiriman, ditandatangani di dalam mandat. |
| **Time window** | **Rentang waktu berlaku** | From–until period in which payments are allowed (server clock). | Periode mulai–sampai di mana pembayaran diizinkan (jam server). |
| **Authorization request** | **Permintaan otorisasi** | The agent's request to pay a specific merchant a specific amount under a mandate. | Permintaan agen untuk membayar toko tertentu dengan nominal tertentu berdasarkan mandat. |
| **Decision** | **Keputusan** | KARINA's answer: ALLOW or DENY, with reasons. Made by code, never by AI. | Jawaban KARINA: IZINKAN atau TOLAK, beserta alasannya. Dibuat oleh kode, bukan oleh AI. |
| **Reason code** | **Kode alasan** | Fixed machine-readable code for why a payment was refused, e.g. `MERCHANT_NOT_ALLOWED`. Each has one Indonesian sentence. | Kode tetap yang menjelaskan alasan penolakan, misalnya `MERCHANT_NOT_ALLOWED`. Setiap kode punya satu kalimat bahasa Indonesia. |
| **Authorization token** | **Token otorisasi** | Single-use signed proof of ALLOW, bound to one payee and one amount, valid 5 minutes. The rail checks it. | Bukti IZINKAN bertanda tangan, sekali pakai, terikat pada satu penerima dan satu nominal, berlaku 5 menit. Diperiksa oleh penyedia pembayaran. |
| **Audit entry** | **Catatan audit** | One permanent record of an event, linked to the previous one by a hash so edits are detectable. | Satu catatan permanen suatu kejadian, terhubung ke catatan sebelumnya lewat hash sehingga perubahan dapat terdeteksi. |
| **Hash chain** | **Rantai hash** | Each audit entry contains a fingerprint of the previous one. Change one, and every later fingerprint stops matching. A table in Postgres — not a blockchain. | Setiap catatan audit memuat sidik jari catatan sebelumnya. Ubah satu, sidik jari berikutnya tidak cocok. Tabel di Postgres — bukan blockchain. |
| **Injection event** | **Kejadian injeksi** | A record that the Sentinel found hidden instructions in content the agent read. Informational; does not block payment. | Catatan bahwa Sentinel menemukan instruksi tersembunyi di konten yang dibaca agen. Bersifat informasi; tidak memblokir pembayaran. |
| **Prompt injection** | **Injeksi perintah** | Text planted in content (e.g. a review) that tries to make the AI do something the user did not ask for. | Teks yang disisipkan di konten (misalnya ulasan) untuk membuat AI melakukan hal yang tidak diminta pengguna. |
| **Nonce** | **Nonce (angka sekali pakai)** | Random value used once, so a copied request cannot be replayed. | Nilai acak sekali pakai agar permintaan yang disalin tidak bisa diulang. |
| **Signature** | **Tanda tangan digital** | Cryptographic proof (ed25519) that a mandate or token was issued by KARINA and not changed. | Bukti kriptografis (ed25519) bahwa mandat atau token diterbitkan KARINA dan tidak diubah. |
| **Policy Enforcement Point (PEP)** | **Titik penegakan kebijakan** | The code that makes the allow/deny decision. | Kode yang memutuskan izinkan/tolak. |
| **Simulated payment** | **Pembayaran simulasi** | A fake QRIS payment for the demo. No money moves. | Pembayaran QRIS tiruan untuk demo. Tidak ada uang yang berpindah. |
| **Revoke** | **Cabut** | Cancel a mandate permanently before it expires. | Membatalkan mandat secara permanen sebelum habis masa berlaku. |
| **Idempotency key** | **Kunci idempoten** | Client-chosen id that makes a retried request return the same result instead of acting twice. | Id dari klien agar permintaan yang diulang memberi hasil yang sama, bukan diproses dua kali. |

## Reason codes / Kode alasan

| Code | Kalimat untuk pengguna |
|---|---|
| `MANDATE_NOT_FOUND` | Izin pembayaran tidak ditemukan. |
| `MANDATE_EXPIRED` | Masa berlaku izin ini sudah habis. |
| `MANDATE_REVOKED` | Izin ini sudah Anda cabut. |
| `MANDATE_QUOTA_EXHAUSTED` | Izin ini sudah dipakai sebanyak batas yang Anda tetapkan. |
| `SIGNATURE_INVALID` | Tanda tangan digital tidak sah; izin atau permintaan mungkin telah diubah. |
| `NONCE_REPLAYED` | Permintaan ini sudah pernah dikirim sebelumnya (percobaan pengulangan). |
| `MERCHANT_NOT_ALLOWED` | Toko ini tidak ada dalam daftar toko yang Anda izinkan. |
| `CATEGORY_NOT_ALLOWED` | Kategori barang ini tidak termasuk yang Anda izinkan. |
| `AMOUNT_EXCEEDS_CAP` | Nominal pembayaran melebihi batas per transaksi yang Anda tetapkan. |
| `TOTAL_EXCEEDS_CAP` | Total belanja akan melebihi batas keseluruhan yang Anda tetapkan. |
| `OUTSIDE_TIME_WINDOW` | Pembayaran diminta di luar rentang waktu yang Anda izinkan. |
| `AGENT_NOT_BOUND` | Agen ini bukan agen yang Anda beri izin. |
| `DELIVERY_ADDRESS_NOT_ALLOWED` | Alamat pengiriman berbeda dari alamat yang Anda izinkan. |

`MANDATE_EXPIRED` vs `OUTSIDE_TIME_WINDOW`: *expired* = `now >= valid_until`; *outside window* = `now < valid_from` (not yet valid).
