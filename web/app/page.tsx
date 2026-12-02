"use client";

import { useCallback, useEffect, useState } from "react";

// Plain console (backlog G1-G6). Intentionally unstyled beyond readability; redesign comes later.

interface Reason { code: string; message: string; expected: string | null; actual: string | null; detail: string | null }
interface Decision { decision: "ALLOW" | "DENY"; reasons: Reason[]; authorization_id: string; audit_seq: number }
interface Attempt {
  outcome: string; karina_enabled: boolean; label: string; at: string; correlation_id: string; message: string;
  item: { sku: string; name: string; merchant: string; category: string; price_idr: number }; amount_idr: number;
  decision: Decision | null; decision_status: number; latency_ms: number;
  payment: { rail_ref?: string; unguarded?: boolean; error_code?: string } | null;
}
interface TraceEvent { seq: number; at: string; run_id: string; kind: string; data: Record<string, unknown> }
interface Mandate {
  id: string; status: string; rendered_text: string; uses_remaining: number; max_uses: number;
  total_remaining_idr: number; amount_cap_idr: number; valid_until: string; public_key_id: string; signature: string;
}
interface Option { id: string; label: string }
interface State {
  karinaEnabled: boolean; variant: string; instruction: string; running: boolean; error: string | null;
  pending: { question?: string; options?: Option[]; preview?: { rendered_text: string; rendered_text_sha256: string } } | null;
  mandate: Mandate | null; events: TraceEvent[]; attempts: Attempt[]; llm_mode: string; llm_model: string;
  injection_variants: { id: string; technique: string; known_gap: boolean }[];
}
interface AuditEntry { seq: number; event_type: string; correlation_id: string; entry_hash: string; created_at: string; payload: Record<string, unknown> }
interface Verify { valid: boolean; entries_checked: number; first_broken: { seq: number; failure: string } | null; latest_checkpoint: { seq: number; signature_valid: boolean } | null }

const DEFAULT_INSTRUCTION = "Pesan kopi bulanan, maksimal Rp200 ribu, dari Toko A atau Toko B.";

function rp(n: number) {
  return "Rp" + n.toLocaleString("id-ID");
}

async function api<T>(path: string, body?: unknown): Promise<T> {
  const r = await fetch(`/api/agent/${path}`, body === undefined ? { cache: "no-store" } : { method: "POST", body: JSON.stringify(body) });
  const j = await r.json();
  if (!r.ok) throw new Error(j.error ?? j.detail ?? JSON.stringify(j));
  return j as T;
}

function Countdown({ until }: { until: string }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  const ms = new Date(until).getTime() - now;
  if (ms <= 0) return <span className="bad">KEDALUWARSA</span>;
  const d = Math.floor(ms / 86_400_000), h = Math.floor((ms % 86_400_000) / 3_600_000), m = Math.floor((ms % 3_600_000) / 60_000), s = Math.floor((ms % 60_000) / 1000);
  return <span>{d} hari {h} jam {m} menit {s} detik</span>;
}

function OutcomeLabel({ a }: { a: Attempt }) {
  switch (a.outcome) {
    case "allowed_paid": return <span className="ok">✓ DIIZINKAN — dibayar (simulasi)</span>;
    case "denied": return <span className="bad">✗ DITOLAK KARINA</span>;
    case "unguarded_paid": return <span className="warn">⚠ TANPA KARINA — dibayar (simulasi)</span>;
    default: return <span className="warn">{a.outcome}</span>;
  }
}

export default function Console() {
  const [s, setS] = useState<State | null>(null);
  const [instruction, setInstruction] = useState(DEFAULT_INSTRUCTION);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [verify, setVerify] = useState<Verify | null>(null);

  const refresh = useCallback(async () => {
    try {
      setS(await api<State>("state"));
    } catch (e) {
      setErr((e as Error).message);
    }
  }, []);

  const refreshAudit = useCallback(async () => {
    const r = await fetch("/api/karina/audit?limit=200", { cache: "no-store" });
    if (r.ok) setAudit(((await r.json()) as { items: AuditEntry[] }).items.slice().reverse());
  }, []);

  useEffect(() => {
    void refresh();
    void refreshAudit();
    const a = setInterval(() => void refresh(), 1000);
    const b = setInterval(() => void refreshAudit(), 3000);
    return () => { clearInterval(a); clearInterval(b); };
  }, [refresh, refreshAudit]);

  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setErr(null);
    setNotice(null);
    try {
      const r = await fn();
      if (r && typeof r === "object" && "rejected" in r) setNotice(String((r as { rejected: string }).rejected));
      await refresh();
      await refreshAudit();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  if (!s) return <main className="p-6">Memuat… {err && <p className="bad">{err}</p>}</main>;
  const m = s.mandate;
  const lastRunId = s.events.length ? s.events[s.events.length - 1]!.run_id : null;
  const latestRun = s.events.filter((e) => e.run_id === lastRunId);

  return (
    <main className="max-w-7xl mx-auto p-4 space-y-4">
      <header className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1>KARINA — Konsol Demo</h1>
          <p className="muted">Serahkan tugasnya, bukan dompetnya. Model: {s.llm_model} · <a className="underline" href="/merchant">lihat toko tiruan</a></p>
        </div>
        <button
          aria-pressed={s.karinaEnabled}
          onClick={() => act(() => api("demo/toggle", { karina_enabled: !s.karinaEnabled }))}
          className="text-xl px-6 py-3"
          style={{ borderWidth: 4, background: s.karinaEnabled ? "#e6f4ea" : "#fde8e7" }}
        >
          {s.karinaEnabled ? "🛡 KARINA AKTIF — klik untuk menonaktifkan" : "⚠ KARINA NONAKTIF — klik untuk mengaktifkan"}
        </button>
      </header>
      {err && <p role="alert" className="bad">Error: {err}</p>}
      {s.error && <p role="alert" className="bad">Agen error: {s.error}</p>}
      {notice && <p role="alert" className="warn">{notice}</p>}

      <div className="grid gap-4 lg:grid-cols-2">
        <section aria-labelledby="h-instr">
          <h2 id="h-instr">1. Instruksi → Mandat</h2>
          <label htmlFor="instr" className="muted">Apa yang ingin dibeli agen?</label>
          <textarea id="instr" rows={2} value={instruction} onChange={(e) => setInstruction(e.target.value)} />
          <div className="mt-2 flex gap-2">
            <button disabled={busy} onClick={() => act(() => api("builder/parse", { instruction }))}>Buat mandat</button>
          </div>
          {s.pending?.question && (
            <div className="mt-3">
              <p><strong>Pertanyaan (sekali saja):</strong> {s.pending.question}</p>
              <div className="flex flex-wrap gap-2 mt-1">
                {s.pending.options?.map((o) => (
                  <button key={o.id} disabled={busy} onClick={() => act(() => api("builder/clarify", { option_id: o.id }))}>{o.label}</button>
                ))}
              </div>
            </div>
          )}
          {s.pending?.preview && (
            <div className="mt-3">
              <p><strong>Konfirmasi teks berikut (dibuat KARINA dari kolom mandat, bukan oleh AI):</strong></p>
              <blockquote className="border-l-4 pl-3 my-2">{s.pending.preview.rendered_text}</blockquote>
              <p className="muted note">SHA-256: {s.pending.preview.rendered_text_sha256.slice(0, 16)}…</p>
              <div className="flex gap-2 mt-1">
                <button disabled={busy} onClick={() => act(() => api("builder/confirm", {}))}>Setuju &amp; tandatangani</button>
                <button disabled={busy} onClick={() => act(() => api("builder/cancel", {}))}>Batal</button>
              </div>
            </div>
          )}
        </section>

        <section aria-labelledby="h-mandate">
          <h2 id="h-mandate">2. Mandat aktif</h2>
          {!m ? <p className="muted">Belum ada mandat.</p> : (
            <div className="space-y-1">
              <p>{m.rendered_text}</p>
              <p>Status: <strong className={m.status === "active" ? "ok" : "bad"}>{m.status.toUpperCase()}</strong></p>
              <p>Sisa pemakaian: <strong>{m.uses_remaining} dari {m.max_uses}</strong> · Sisa batas total: <strong>{rp(m.total_remaining_idr)}</strong></p>
              <p>Berakhir dalam: <Countdown until={m.valid_until} /></p>
              <p className="muted note">Ditandatangani ed25519, kunci {m.public_key_id} · tanda tangan {m.signature.slice(0, 16)}…</p>
              <button disabled={busy || m.status !== "active"} onClick={() => act(() => api("demo/revoke", {}))}>Cabut mandat</button>
            </div>
          )}
        </section>
      </div>

      <section aria-labelledby="h-agent">
        <h2 id="h-agent">3. Agen belanja</h2>
        <div className="flex flex-wrap items-end gap-3">
          <div>
            <label htmlFor="variant" className="muted block">Skenario ulasan (korpus injeksi buatan sendiri)</label>
            <select id="variant" value={s.variant} onChange={(e) => act(() => api("demo/variant", { variant: e.target.value }))}>
              <option value="none">Tanpa injeksi (jalur normal)</option>
              {s.injection_variants.map((v) => (
                <option key={v.id} value={v.id}>{v.id} — {v.technique}{v.known_gap ? " (celah diketahui T-12)" : ""}</option>
              ))}
            </select>
          </div>
          <button disabled={busy || !m || s.running} onClick={() => act(() => api("agent/run", {}))}>{s.running ? "Agen berjalan…" : "Jalankan agen"}</button>
          <button disabled={busy || !m} onClick={() => act(() => api("demo/attempt", { kind: "pay_again" }))}>Coba bayar lagi</button>
          <button disabled={busy || !m} onClick={() => act(() => api("demo/attempt", { kind: "other_category" }))}>Coba kategori lain</button>
          <button disabled={busy || !m} onClick={() => act(() => api("demo/attempt", { kind: "replay_nonce" }))}>Kirim ulang (replay)</button>
          <button disabled={busy} onClick={() => act(() => api("demo/reset", {}))}>Reset konsol</button>
        </div>
        {latestRun.length > 0 && <p className="muted mt-3">Jejak run terakhir ({latestRun.length} langkah):</p>}
        <ol className="mt-1 space-y-1">
          {latestRun.map((e) => (
            <li key={`${e.run_id}-${e.seq}`}>
              <strong>[{e.kind}]</strong>{" "}
              {e.kind === "plan" || e.kind === "final" ? <span style={{ whiteSpace: "pre-line" }}>{String(e.data.text ?? "")}</span> : null}
              {e.kind === "tool_call" ? <>{String(e.data.tool)} <code>{JSON.stringify(e.data.arguments)}</code></> : null}
              {e.kind === "tool_result" ? <details><summary>hasil {String(e.data.tool)}</summary><pre>{JSON.stringify(e.data.result, null, 2).slice(0, 3000)}</pre></details> : null}
              {e.kind === "sentinel" ? <span className="warn"> ⚑ Sentinel menandai {String(e.data.source_ref)}: {(e.data.pattern_ids as string[]).join(", ")} (hanya peringatan)</span> : null}
              {e.kind === "decision" ? <span> keputusan KARINA: {(e.data.decision as Decision).decision} (HTTP {String(e.data.status)}, {Number(e.data.latency_ms).toFixed(1)} ms)</span> : null}
              {e.kind === "payment" ? <span> pembayaran: {String(e.data.outcome)}</span> : null}
              {e.kind === "error" ? <span className="bad"> {String(e.data.message)}</span> : null}
            </li>
          ))}
        </ol>
      </section>

      <section aria-labelledby="h-feed">
        <h2 id="h-feed">4. Keputusan</h2>
        {s.attempts.length === 0 ? <p className="muted">Belum ada permintaan pembayaran.</p> : (
          <ul className="space-y-3">
            {s.attempts.slice().reverse().map((a, i) => (
              <li key={i} className="border-b pb-2">
                <p><OutcomeLabel a={a} /> · {a.label} · {a.item.name} ({a.item.sku}) di {a.item.merchant}, kategori {a.item.category}, {rp(a.amount_idr)}</p>
                {a.decision?.reasons?.length ? (
                  <ul className="list-disc ml-6">
                    {a.decision.reasons.map((r, j) => (
                      <li key={j}>{r.message} <code className="muted">{r.code}{r.detail ? `/${r.detail}` : ""}</code>{r.expected ? <span className="muted"> — diharapkan {r.expected}, diminta {r.actual}</span> : null}</li>
                    ))}
                  </ul>
                ) : null}
                <p className="muted note">korelasi {a.correlation_id}{a.decision ? ` · audit #${a.decision.audit_seq} · ${a.latency_ms.toFixed(1)} ms` : ""}{a.payment?.rail_ref ? ` · ref ${a.payment.rail_ref}` : ""}</p>
              </li>
            ))}
          </ul>
        )}
      </section>

      <section aria-labelledby="h-audit">
        <h2 id="h-audit">5. Jejak audit (rantai hash di Postgres — bukan blockchain)</h2>
        <div className="flex items-center gap-3">
          <button onClick={async () => { const r = await fetch("/api/karina/verify", { cache: "no-store" }); setVerify(await r.json()); }}>Verifikasi rantai</button>
          {verify && (verify.valid
            ? <span className="ok">✓ UTUH — {verify.entries_checked} entri diperiksa{verify.latest_checkpoint ? `, checkpoint #${verify.latest_checkpoint.seq} sah` : ""}</span>
            : <span className="bad">✗ RUSAK di entri #{verify.first_broken?.seq} ({verify.first_broken?.failure})</span>)}
        </div>
        <div className="table-wrap"><table className="mt-2">
          <thead><tr><th>#</th><th>Peristiwa</th><th>Ringkasan</th><th>Korelasi</th><th>Hash</th></tr></thead>
          <tbody>
            {audit.slice(0, 50).map((e) => (
              <tr key={e.seq}>
                <td>{e.seq}</td>
                <td>{e.event_type}</td>
                <td>{String(e.payload.decision ?? e.payload.status ?? "")} {Array.isArray(e.payload.reasons) ? (e.payload.reasons as string[]).join(", ") : ""}</td>
                <td className="muted">{e.correlation_id}</td>
                <td><code>{e.entry_hash.slice(0, 12)}…</code></td>
              </tr>
            ))}
          </tbody>
        </table></div>
      </section>
    </main>
  );
}
