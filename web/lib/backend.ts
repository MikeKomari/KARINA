import { readFileSync } from "node:fs";
import { join } from "node:path";

// Server-side only. API keys never reach the browser: the console calls these proxies.

export const AGENT_URL = process.env.AGENT_URL ?? "http://localhost:8070";
export const KARINA_URL = process.env.KARINA_URL ?? "http://localhost:8080";

export function readerKey(): string {
  const dir = process.env.KEYS_DIR ?? join(process.cwd(), "..", "keys");
  const keys = JSON.parse(readFileSync(join(dir, "apikeys.json"), "utf8")) as Record<string, string>;
  return keys.reader ?? "";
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
