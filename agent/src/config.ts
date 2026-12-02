import { readFileSync } from "node:fs";
import { join } from "node:path";

/** scripted = offline simulated agent; live = call the hosted model; record = live + save; replay = saved, offline. */
export type LlmMode = "scripted" | "live" | "record" | "replay";

/** Nous Portal defaults. NOT verified against Nous docs from the build environment: check them in your portal. */
export const NOUS_DEFAULT_BASE_URL = "https://inference-api.nousresearch.com/v1";
export const NOUS_DEFAULT_MODEL = "deepseek-v4-flash";

export interface Config {
  port: number;
  karinaUrl: string;
  merchantUrl: string;
  qrisUrl: string;
  keysDir: string;
  fixturesDir: string;
  recordingsDir: string;
  llmMode: LlmMode;
  llmBaseUrl: string;
  llmApiKey: string;
  /** Model id sent to the provider (LLM_MODEL). */
  agentModel: string;
  /** USD per million tokens, for the eval's cost column (0 = unknown). */
  llmPriceInPerMTok: number;
  llmPriceOutPerMTok: number;
  llmTimeoutMs: number;
  principalId: string;
  agentId: string;
}

function env(k: string, def: string): string {
  const v = process.env[k];
  return v && v.length > 0 ? v : def;
}

export function loadConfig(): Config {
  const mode = env("LLM_MODE", "scripted");
  if (!["scripted", "live", "record", "replay"].includes(mode)) {
    throw new Error(`LLM_MODE must be scripted|live|record|replay, got ${mode}`);
  }
  const num = (k: string) => {
    const n = Number(env(k, "0"));
    if (!Number.isFinite(n) || n < 0) throw new Error(`${k} must be a non-negative number`);
    return n;
  };
  return {
    port: Number(env("PORT", "8070")),
    karinaUrl: env("KARINA_URL", "http://localhost:8080"),
    merchantUrl: env("MERCHANT_URL", "http://localhost:3000/api/merchant"),
    qrisUrl: env("QRIS_URL", "http://localhost:8090"),
    keysDir: env("KEYS_DIR", "../keys"),
    fixturesDir: env("FIXTURES_DIR", "../fixtures"),
    recordingsDir: env("RECORDINGS_DIR", "../fixtures/recordings"),
    llmMode: mode as LlmMode,
    llmBaseUrl: env("LLM_BASE_URL", NOUS_DEFAULT_BASE_URL),
    llmApiKey: env("LLM_API_KEY", ""),
    agentModel: env("LLM_MODEL", NOUS_DEFAULT_MODEL),
    llmPriceInPerMTok: num("LLM_PRICE_INPUT_PER_MTOK"),
    llmPriceOutPerMTok: num("LLM_PRICE_OUTPUT_PER_MTOK"),
    llmTimeoutMs: Number(env("LLM_TIMEOUT_MS", "60000")),
    principalId: env("PRINCIPAL_ID", "7a000000-0000-4000-8000-000000000001"),
    agentId: env("AGENT_ID", "7b000000-0000-4000-8000-000000000001"),
  };
}

export function loadApiKeys(keysDir: string): Record<string, string> {
  return JSON.parse(readFileSync(join(keysDir, "apikeys.json"), "utf8")) as Record<string, string>;
}
