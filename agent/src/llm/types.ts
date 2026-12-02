// Provider-neutral LLM interface (brief §9: hosted LLM behind a swappable interface).
// Nothing here is ever on KARINA's enforcement path; it drives the demo agent only.

export interface ToolDef {
  name: string;
  description: string;
  input_schema: Record<string, unknown>;
}

export interface ToolCall {
  id: string;
  name: string;
  input: Record<string, unknown>;
}

export type Turn =
  | { role: "user"; text: string }
  /** `raw` keeps provider-native content (e.g. thinking blocks) so it can be replayed unchanged. */
  | { role: "assistant"; text: string; toolCalls: ToolCall[]; raw?: unknown }
  | { role: "tool"; results: { id: string; name: string; content: string; isError?: boolean }[] };

export interface Usage {
  input_tokens: number;
  output_tokens: number;
}

export interface Completion {
  text: string;
  toolCalls: ToolCall[];
  usage: Usage;
  model: string;
  stopReason: string;
  raw?: unknown;
}

export interface CompletionRequest {
  system: string;
  transcript: Turn[];
  tools: ToolDef[];
  maxTokens?: number;
}

export interface LLMProvider {
  readonly name: string;
  complete(req: CompletionRequest): Promise<Completion>;
}

/** USD per million tokens (input, output). Hosted-model prices come from LLM_PRICE_* env vars. */
export const PRICES: Record<string, [number, number]> = {
  scripted: [0, 0],
};

/** Registers a price for a model not in the table (LLM_PRICE_INPUT_PER_MTOK / LLM_PRICE_OUTPUT_PER_MTOK). */
export function setPrice(model: string, inputPerMTok: number, outputPerMTok: number): void {
  PRICES[model] = [inputPerMTok, outputPerMTok];
}

/** True when the model's price is known; otherwise cost is reported as unknown, not as $0. */
export function hasPrice(model: string): boolean {
  return model in PRICES;
}

export function costUSD(model: string, u: Usage): number {
  const p = PRICES[model] ?? [0, 0];
  return (u.input_tokens * p[0] + u.output_tokens * p[1]) / 1_000_000;
}
