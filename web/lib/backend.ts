import { readFileSync } from "node:fs";
import { join } from "node:path";

// Server-side only. API keys never reach the browser: the console calls these proxies.

export const AGENT_URL = process.env.AGENT_URL ?? "http://localhost:8070";
export const KARINA_URL = process.env.KARINA_URL ?? "http://localhost:8080";

/** Reader API key: KARINA_READER_KEY, else the "reader" entry of KARINA_KEYS_JSON, else keys/apikeys.json. */
export function readerKey(): string {
  if (process.env.KARINA_READER_KEY) return process.env.KARINA_READER_KEY;
  const bundle = process.env.KARINA_KEYS_JSON?.trim();
  const raw = bundle
    ? (JSON.parse(bundle) as Record<string, string>)["apikeys.json"] ?? "{}"
    : readFileSync(join(process.env.KEYS_DIR ?? join(process.cwd(), "..", "keys"), "apikeys.json"), "utf8");
  return (JSON.parse(raw) as Record<string, string>).reader ?? "";
}

export async function proxy(url: string, init?: RequestInit): Promise<Response> {
  try {
    const r = await fetch(url, { ...init, cache: "no-store", signal: AbortSignal.timeout(15_000) });
    const body = await r.text();
    return new Response(body, { status: r.status, headers: { "Content-Type": r.headers.get("Content-Type") ?? "application/json" } });
  } catch (e) {
    return Response.json({ error: `upstream unavailable: ${(e as Error).message}` }, { status: 502 });
  }
}
