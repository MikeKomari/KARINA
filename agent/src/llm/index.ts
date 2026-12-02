import type { Config } from "../config.js";
import { OpenAICompatibleProvider } from "./openai_compatible.js";
import { RecordingProvider } from "./recording.js";
import { ScriptedVulnerableModel } from "./scripted.js";
import { setPrice, type LLMProvider } from "./types.js";

/** The hosted model: any OpenAI-compatible Chat Completions API (Nous Portal by default). */
export function liveProvider(cfg: Config): LLMProvider {
  if (cfg.llmPriceInPerMTok || cfg.llmPriceOutPerMTok) setPrice(cfg.agentModel, cfg.llmPriceInPerMTok, cfg.llmPriceOutPerMTok);
  return new OpenAICompatibleProvider({ baseUrl: cfg.llmBaseUrl, apiKey: cfg.llmApiKey, model: cfg.agentModel, timeoutMs: cfg.llmTimeoutMs });
}

/** Builds the provider for the configured mode. */
export function makeProvider(cfg: Config): LLMProvider {
  switch (cfg.llmMode) {
    case "live":
      return liveProvider(cfg);
    case "record":
      return new RecordingProvider(cfg.recordingsDir, "record", liveProvider(cfg));
    case "replay":
      return new RecordingProvider(cfg.recordingsDir, "replay");
    default:
      return new ScriptedVulnerableModel();
  }
}
