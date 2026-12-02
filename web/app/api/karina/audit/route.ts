import { KARINA_URL, proxy, readerKey } from "@/lib/backend";

export const dynamic = "force-dynamic";

export function GET(req: Request) {
  const u = new URL(req.url);
  const p = new URLSearchParams();
  for (const k of ["after_seq", "limit", "event_type", "correlation_id"]) {
    const v = u.searchParams.get(k);
    if (v) p.set(k, v);
  }
  return proxy(`${KARINA_URL}/v1/audit?${p}`, { headers: { "X-Api-Key": readerKey() } });
}
