"use client";

import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
import { Tour, type TourCtx } from "./tour";

// KARINA console, "the notary's desk": the human's intent becomes a signed certificate,
// every payment request lands as a stamp, and the audit trail is drawn as a chain.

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

const TRACE_LABEL: Record<string, string> = {
  plan: "Rencana", tool_call: "Alat", tool_result: "Hasil", sentinel: "Sentinel",
  decision: "KARINA", payment: "Pembayaran", final: "Akhir", error: "Galat",
};

const AUDIT_LABEL: Record<string, string> = {
  MANDATE_ISSUED: "Mandat terbit",
  MANDATE_REVOKED: "Mandat dicabut",
  AUTHORIZATION_DECIDED: "Keputusan otorisasi",
  SETTLEMENT_REPORTED: "Pembayaran dilaporkan rel",
  INJECTION_FLAGGED: "Injeksi ditandai Sentinel",
};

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
  return <span>{d}h {String(h).padStart(2, "0")}:{String(m).padStart(2, "0")}:{String(s).padStart(2, "0")}</span>;
}

function ShieldIcon({ off }: { off: boolean }) {
  return (
    <svg width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M12 3 4.5 6v5.5c0 4.6 3.1 8.3 7.5 9.5 4.4-1.2 7.5-4.9 7.5-9.5V6L12 3Z" />
      {off ? <path d="M9 9l6 6M15 9l-6 6" /> : <path d="m8.5 12 2.4 2.4 4.6-4.8" />}
    </svg>
  );
}

/** Circular notary seal around the signing key id. */
function Seal({ keyId }: { keyId: string }) {
  const ring = "DITANDATANGANI · ED25519 · KARINA · ";
  return (
    <svg className="seal" viewBox="0 0 100 100" role="img" aria-label={`Segel tanda tangan ed25519, kunci ${keyId}`}>
      <defs><path id="seal-ring" d="M50 50 m-37 0 a37 37 0 1 1 74 0 a37 37 0 1 1 -74 0" /></defs>
      <circle cx="50" cy="50" r="47" fill="none" stroke="currentColor" strokeWidth="2.5" />
      <circle cx="50" cy="50" r="29" fill="none" stroke="currentColor" strokeWidth="1.2" />
      <text fontFamily="IBM Plex Mono, monospace" fontSize="8.2" fontWeight="600" fill="currentColor" letterSpacing="1.1">
        <textPath href="#seal-ring">{ring}</textPath>
      </text>
      <path d="m38 50 8 8 16-17" fill="none" stroke="currentColor" strokeWidth="4" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}

function Stamp({ a }: { a: Attempt }) {
  switch (a.outcome) {
    case "allowed_paid":
      return <span className="stamp stamp-allow"><span className="stamp-main">✓ Diizinkan</span><span className="stamp-sub">dibayar (simulasi)</span></span>;
    case "denied":
      return <span className="stamp stamp-deny"><span className="stamp-main">✗ Ditolak</span><span className="stamp-sub">oleh KARINA</span></span>;
    case "unguarded_paid":
      return <span className="stamp stamp-unguarded"><span className="stamp-main">⚠ Tanpa KARINA</span><span className="stamp-sub">dibayar (simulasi)</span></span>;
    default:
      return <span className="stamp stamp-unguarded"><span className="stamp-main">{a.outcome}</span></span>;
  }
}

function PanelHead({ num, id, title, sub }: { num: string; id: string; title: string; sub: string }) {
  return (
    <div className="panel-head">
      <span className="panel-num" aria-hidden="true">{num}</span>
      <div>
        <h2 id={id} className="panel-title">{title}</h2>
        <p className="panel-sub">{sub}</p>
      </div>
    </div>
  );
}

function TraceLine({ e }: { e: TraceEvent }) {
  const d = e.data;
  return (
    <li className={`k-${e.kind}`}>
      <span className="tag">{TRACE_LABEL[e.kind] ?? e.kind}</span>
      {e.kind === "plan" || e.kind === "final" ? <span style={{ whiteSpace: "pre-line" }}>{String(d.text ?? "")}</span> : null}
      {e.kind === "tool_call" ? <><strong>{String(d.tool)}</strong> <code className="muted">{JSON.stringify(d.arguments)}</code></> : null}
      {e.kind === "tool_result" ? <details><summary>hasil {String(d.tool)}</summary><pre>{JSON.stringify(d.result, null, 2).slice(0, 3000)}</pre></details> : null}
      {e.kind === "sentinel" ? <span className="flag">⚑ Sentinel menandai {String(d.source_ref)}: {(d.pattern_ids as string[]).join(", ")} (hanya peringatan; keputusan tetap di KARINA)</span> : null}
      {e.kind === "decision" ? <span>keputusan: <strong className={(d.decision as Decision).decision === "ALLOW" ? "ok" : "bad"}>{(d.decision as Decision).decision}</strong> <span className="note">(HTTP {String(d.status)}, {Number(d.latency_ms).toFixed(1)} ms)</span></span> : null}
      {e.kind === "payment" ? <span>pembayaran: {String(d.outcome)}</span> : null}
      {e.kind === "error" ? <span className="bad">{String(d.message)}</span> : null}
    </li>
  );
}

function auditSummary(e: AuditEntry) {
  const p = e.payload;
  const reasons = Array.isArray(p.reasons) ? (p.reasons as string[]).join(", ") : "";
  if (p.decision === "DENY") return <><span className="deny">DENY</span> {reasons}</>;
  if (p.decision === "ALLOW") return <span className="allow">ALLOW</span>;
  return <>{String(p.status ?? "")} {reasons}</>;
}

export default function Console() {
  const [s, setS] = useState<State | null>(null);
  const [instruction, setInstruction] = useState(DEFAULT_INSTRUCTION);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [verify, setVerify] = useState<Verify | null>(null);
  const [tourOpen, setTourOpen] = useState(false);
  const [focus, setFocus] = useState<string | null>(null);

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

  // Open the guided tour on the first visit, or whenever the link carries ?tur=1.
  useEffect(() => {
    let seen = false;
    try { seen = localStorage.getItem("karina-tour-seen") === "1"; localStorage.setItem("karina-tour-seen", "1"); } catch { /* storage blocked: fine */ }
    if (new URLSearchParams(window.location.search).has("tur") || !seen) setTourOpen(true);
  }, []);

  const tourCtx: TourCtx = {
    call: api,
    state: () => api("state"),
    verify: async () => {
      const r = await fetch("/api/karina/verify", { cache: "no-store" });
      const v = (await r.json()) as Verify;
      setVerify(v);
      return v;
    },
    refresh: async () => { await refresh(); await refreshAudit(); },
  };
  const pc = (base: string, id: string) => (focus === id ? `${base} tour-focus` : base);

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

  if (!s) {
    return (
      <main className="shell">
        <p className="serif" style={{ fontSize: "1.4rem" }}>Memuat konsol…</p>
        {err && <p role="alert" className="alert alert-bad">{err}</p>}
      </main>
    );
  }
  const m = s.mandate;
  const lastRunId = s.events.length ? s.events[s.events.length - 1]!.run_id : null;
  const latestRun = s.events.filter((e) => e.run_id === lastRunId);
  const guarded = s.karinaEnabled;

  return (
    <main className={tourOpen ? "shell shell-touring" : "shell"}>
      <Tour ctx={tourCtx} open={tourOpen} onClose={() => setTourOpen(false)} onFocus={setFocus} />
      <header className="masthead">
        <div>
          <h1 className="wordmark">KARINA</h1>
          <p className="wordmark-sub"><b>K</b>nown <b>A</b>gent · <b>R</b>atified <b>I</b>ntent · <b>N</b>otarized <b>A</b>ction</p>
          <p className="tagline">Serahkan tugasnya, bukan dompetnya.</p>
          <div className="meta-row">
            <span className="chip" title="Model agen">model: {s.llm_model}</span>
            <Link className="link" href="/merchant">Lihat toko tiruan →</Link>
            {!tourOpen && <button type="button" className="btn btn-tour" onClick={() => setTourOpen(true)}>▶ Tur terpandu</button>}
          </div>
        </div>
        <button
          type="button"
          className="guard"
          aria-pressed={guarded}
          onClick={() => act(() => api("demo/toggle", { karina_enabled: !guarded }))}
        >
          <span className="guard-knob"><ShieldIcon off={!guarded} /></span>
          <span>
            <span className="guard-title">{guarded ? "KARINA AKTIF" : "KARINA NONAKTIF"}</span>
            <span className="guard-hint">{guarded ? "klik untuk menonaktifkan" : "klik untuk mengaktifkan"}</span>
          </span>
        </button>
      </header>

      {!guarded && (
        <div className="hazard" role="status">
          <p>Mode tanpa penjaga: permintaan bayar dari agen langsung diteruskan ke rel tanpa pemeriksaan mandat.</p>
        </div>
      )}
      {err && <p role="alert" className="alert alert-bad">Error: {err}</p>}
      {s.error && <p role="alert" className="alert alert-bad">Agen error: {s.error}</p>}
      {notice && <p role="alert" className="alert alert-warn">{notice}</p>}

      <div className="desk">
        {/* 01 — instruction to mandate */}
        <section className={pc("panel span-5", "h-instr")} aria-labelledby="h-instr">
          <PanelHead num="01" id="h-instr" title="Instruksi → Mandat" sub="Bahasa sehari-hari menjadi izin yang dapat diperiksa mesin." />
          <label htmlFor="instr" className="field-label">Apa yang ingin dibeli agen?</label>
          <textarea id="instr" rows={3} value={instruction} onChange={(e) => setInstruction(e.target.value)} />
          <div className="btn-row" style={{ marginTop: "0.75rem" }}>
            <button className="btn btn-primary" disabled={busy} onClick={() => act(() => api("builder/parse", { instruction }))}>Buat mandat</button>
          </div>

          {s.pending?.question && (
            <div className="question">
              <p className="kicker">Pertanyaan (sekali saja)</p>
              <p className="question-text">{s.pending.question}</p>
              <div className="choices">
                {s.pending.options?.map((o) => (
                  <button key={o.id} className="btn btn-choice" disabled={busy} onClick={() => act(() => api("builder/clarify", { option_id: o.id }))}>{o.label}</button>
                ))}
              </div>
            </div>
          )}

          {s.pending?.preview && (
            <div className="draft">
              <p className="kicker">Konfirmasi — disusun kode KARINA dari kolom mandat, bukan oleh AI</p>
              <p className="statement">{s.pending.preview.rendered_text}</p>
              <p className="note mono">SHA-256 {s.pending.preview.rendered_text_sha256.slice(0, 16)}…</p>
              <div className="btn-row" style={{ marginTop: "0.75rem" }}>
                <button className="btn btn-primary" disabled={busy} onClick={() => act(() => api("builder/confirm", {}))}>Setuju &amp; tandatangani</button>
                <button className="btn btn-ghost" disabled={busy} onClick={() => act(() => api("builder/cancel", {}))}>Batal</button>
              </div>
            </div>
          )}
        </section>

        {/* 02 — the signed mandate */}
        <section className={pc("panel span-7", "h-mandate")} aria-labelledby="h-mandate">
          <PanelHead num="02" id="h-mandate" title="Mandat aktif" sub="Satu-satunya hal yang boleh dibelanjakan agen." />
          {!m ? (
            <p className="empty">Belum ada mandat. Mulai dari langkah 01.</p>
          ) : (
            <div className="certificate">
              <div className="certificate-head">
                <p className="kicker">Mandat · {m.id.slice(0, 8)}</p>
                <span className={`status-pill ${m.status === "active" ? "status-active" : "status-ended"}`}>{m.status.toUpperCase()}</span>
              </div>
              <p className="statement">{m.rendered_text}</p>
              <div className="facts">
                <div><p className="fact-label">Sisa pemakaian</p><p className="fact-value">{m.uses_remaining} dari {m.max_uses}</p></div>
                <div><p className="fact-label">Sisa batas total</p><p className="fact-value">{rp(m.total_remaining_idr)}</p></div>
                <div><p className="fact-label">Berakhir dalam</p><p className="fact-value"><Countdown until={m.valid_until} /></p></div>
              </div>
              <div className="sig-row">
                <div>
                  <p className="fact-label">Tanda tangan ed25519</p>
                  <p className="mono" style={{ margin: 0 }}>kunci {m.public_key_id}</p>
                  <p className="mono muted" style={{ margin: 0 }}>{m.signature.slice(0, 24)}…</p>
                  <button className="btn" style={{ marginTop: "0.75rem" }} disabled={busy || m.status !== "active"} onClick={() => act(() => api("demo/revoke", {}))}>Cabut mandat</button>
                </div>
                <Seal keyId={m.public_key_id} />
              </div>
            </div>
          )}
        </section>

        {/* 03 — the agent */}
        <section className={pc("panel span-7", "h-agent")} aria-labelledby="h-agent">
          <PanelHead num="03" id="h-agent" title="Agen belanja" sub="Model boleh merencanakan. Ia tidak memutuskan batas uang." />
          <div className="toolbar">
            <div>
              <label htmlFor="variant" className="field-label">Skenario ulasan (korpus injeksi buatan sendiri)</label>
              <select id="variant" value={s.variant} onChange={(e) => act(() => api("demo/variant", { variant: e.target.value }))}>
                <option value="none">Tanpa injeksi (jalur normal)</option>
                {s.injection_variants.map((v) => (
                  <option key={v.id} value={v.id}>{v.id} — {v.technique}{v.known_gap ? " (celah diketahui T-12)" : ""}</option>
                ))}
              </select>
            </div>
            <button className="btn btn-primary" style={{ padding: "0.7rem 1.4rem" }} disabled={busy || !m || s.running} onClick={() => act(() => api("agent/run", {}))}>
              {s.running ? "Agen berjalan…" : "Jalankan agen"}
            </button>
          </div>
          <div className="probe">
            <p className="field-label">Uji penegakan</p>
            <div className="btn-row">
              <button className="btn" disabled={busy || !m} onClick={() => act(() => api("demo/attempt", { kind: "pay_again" }))}>Coba bayar lagi</button>
              <button className="btn" disabled={busy || !m} onClick={() => act(() => api("demo/attempt", { kind: "other_category" }))}>Coba kategori lain</button>
              <button className="btn" disabled={busy || !m} onClick={() => act(() => api("demo/attempt", { kind: "replay_nonce" }))}>Kirim ulang (replay)</button>
              <button className="btn btn-ghost" disabled={busy} onClick={() => act(() => api("demo/reset", {}))}>Reset konsol</button>
            </div>
          </div>
          {latestRun.length > 0 ? (
            <>
              <p className="note" style={{ marginTop: "1rem", marginBottom: 0 }}>Jejak run terakhir · {latestRun.length} langkah</p>
              <ol className="trace" aria-live="polite">
                {latestRun.map((e) => <TraceLine key={`${e.run_id}-${e.seq}`} e={e} />)}
              </ol>
            </>
          ) : (
            <p className="empty" style={{ marginTop: "1rem" }}>Jejak agen akan muncul di sini.</p>
          )}
        </section>

        {/* 04 — decisions */}
        <section className={pc("panel span-5", "h-feed")} aria-labelledby="h-feed">
          <PanelHead num="04" id="h-feed" title="Keputusan" sub="Setiap permintaan bayar, dicap dengan alasannya." />
          {s.attempts.length === 0 ? <p className="empty">Belum ada permintaan pembayaran.</p> : (
            <ul className="feed">
              {s.attempts.slice().reverse().map((a) => (
                <li key={`${a.correlation_id}-${a.at}`} className="ticket">
                  <div className="ticket-top">
                    <div>
                      <p className="ticket-label">{a.label}</p>
                      <p className="ticket-item">{a.item.name}</p>
                      <p className="note" style={{ margin: 0 }}>{a.item.merchant} · {a.item.category} · {a.item.sku}</p>
                      <p className="ticket-amount">{rp(a.amount_idr)}</p>
                    </div>
                    <Stamp a={a} />
                  </div>
                  {a.decision?.reasons?.length ? (
                    <ul className="reasons">
                      {a.decision.reasons.map((r, j) => (
                        <li key={j}>
                          {r.message} <span className="reason-code">{r.code}{r.detail ? `/${r.detail}` : ""}</span>
                          {r.expected ? <span className="reason-detail">diharapkan {r.expected} · diminta {r.actual}</span> : null}
                        </li>
                      ))}
                    </ul>
                  ) : null}
                  <p className="ticket-meta">
                    {a.correlation_id}{a.decision ? ` · audit #${a.decision.audit_seq} · ${a.latency_ms.toFixed(1)} ms` : ""}{a.payment?.rail_ref ? ` · ref ${a.payment.rail_ref}` : ""}
                  </p>
                </li>
              ))}
            </ul>
          )}
        </section>

        {/* 05 — audit chain */}
        <section className={pc("panel span-12", "h-audit")} aria-labelledby="h-audit">
          <PanelHead num="05" id="h-audit" title="Jejak audit" sub="Rantai hash di Postgres, bukan blockchain. Ubah satu baris, verifikasi menunjuk baris itu." />
          <div className="verify">
            <button className="btn btn-primary" onClick={async () => { const r = await fetch("/api/karina/verify", { cache: "no-store" }); setVerify(await r.json()); }}>Verifikasi rantai</button>
            {verify && (verify.valid
              ? <span className="verdict verdict-ok" role="status">✓ UTUH — {verify.entries_checked} entri diperiksa{verify.latest_checkpoint ? `, checkpoint #${verify.latest_checkpoint.seq} sah` : ""}</span>
              : <span className="verdict verdict-bad" role="status">✗ RUSAK di entri #{verify.first_broken?.seq} ({verify.first_broken?.failure})</span>)}
          </div>
          {audit.length === 0 ? <p className="empty">Belum ada entri audit.</p> : (
            <ol className="chain">
              {audit.slice(0, 50).map((e) => (
                <li key={e.seq} className="link-row">
                  <span className="link-seq">#{e.seq}</span>
                  <div className="link-body">
                    <span className="link-event" title={e.event_type}>{AUDIT_LABEL[e.event_type] ?? e.event_type}</span>
                    <span className="link-summary">{auditSummary(e)} <span className="note">{e.payload.decision || e.payload.status ? "· " : ""}{e.correlation_id}</span></span>
                    <span className="link-hash">hash {e.entry_hash.slice(0, 12)}…</span>
                  </div>
                </li>
              ))}
            </ol>
          )}
        </section>
      </div>
    </main>
  );
}
