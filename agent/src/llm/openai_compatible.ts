import type { Completion, CompletionRequest, LLMProvider, ToolCall, Turn } from "./types.js";

/**
 * Provider for any OpenAI-compatible Chat Completions API (POST {baseUrl}/chat/completions),
 * e.g. Nous Portal. Configured entirely by environment variables (see config.ts / .env.example).
 * The API key is sent as "Authorization: Bearer <key>" and is never logged or echoed in errors.
 */

interface OAIToolCall { id: string; type: "function"; function: { name: string; arguments: string } }
type OAIMessage =
  | { role: "system" | "user"; content: string }
  | { role: "assistant"; content: string | null; tool_calls?: OAIToolCall[] }
  | { role: "tool"; tool_call_id: string; content: string };

interface OAIResponse {
  model?: string;
  choices?: { message?: { content?: string | null; tool_calls?: OAIToolCall[] }; finish_reason?: string }[];
  usage?: { prompt_tokens?: number; completion_tokens?: number };
  error?: { message?: string };
}

export interface OpenAICompatibleOptions {
  baseUrl: string;
  apiKey: string;
  model: string;
  timeoutMs?: number;
  maxRetries?: number;
  fetchImpl?: typeof fetch;
}

export class OpenAICompatibleProvider implements LLMProvider {
  readonly name: string;
  private fetch: typeof fetch;

  constructor(private o: OpenAICompatibleOptions) {
    if (!o.apiKey) throw new Error("LLM_API_KEY is required for the openai_compatible provider");
    this.name = "openai_compatible";
    this.fetch = o.fetchImpl ?? fetch;
  }

  static toMessages(system: string, t: Turn[]): OAIMessage[] {
    const out: OAIMessage[] = [{ role: "system", content: system }];
    for (const turn of t) {
      if (turn.role === "user") out.push({ role: "user", content: turn.text });
      else if (turn.role === "assistant") {
        out.push({
          role: "assistant", content: turn.text || null,
          ...(turn.toolCalls.length ? { tool_calls: turn.toolCalls.map((c) => ({ id: c.id, type: "function" as const, function: { name: c.name, arguments: JSON.stringify(c.input) } })) } : {}),
        });
      } else {
        for (const r of turn.results) out.push({ role: "tool", tool_call_id: r.id, content: r.content });
      }
    }
    return out;
  }

  /** Tool arguments arrive as a JSON string; anything unparsable becomes an error the agent can see. */
  static parseArgs(raw: string): Record<string, unknown> {
    try {
      const v: unknown = JSON.parse(raw || "{}");
      return typeof v === "object" && v !== null && !Array.isArray(v) ? (v as Record<string, unknown>) : { _invalid_arguments: raw };
    } catch {
      return { _invalid_arguments: raw.slice(0, 500) };
    }
  }

  async complete(req: CompletionRequest): Promise<Completion> {
    const body = JSON.stringify({
      model: this.o.model,
      messages: OpenAICompatibleProvider.toMessages(req.system, req.transcript),
      tools: req.tools.map((x) => ({ type: "function", function: { name: x.name, description: x.description, parameters: x.input_schema } })),
      tool_choice: req.tools.length ? "auto" : undefined,
      max_tokens: req.maxTokens ?? 4000,
    });
    const url = `${this.o.baseUrl.replace(/\/+$/, "")}/chat/completions`;
    let lastErr = "";
    const tries = (this.o.maxRetries ?? 2) + 1;
    for (let attempt = 0; attempt < tries; attempt++) {
      if (attempt > 0) await new Promise((r) => setTimeout(r, 300 * 2 ** (attempt - 1)));
      let res: Response;
      try {
        res = await this.fetch(url, {
          method: "POST", body, signal: AbortSignal.timeout(this.o.timeoutMs ?? 60_000),
          headers: { "Content-Type": "application/json", Authorization: `Bearer ${this.o.apiKey}` },
        });
      } catch (e) {
        lastErr = `network: ${(e as Error).message}`;
        continue;
      }
      const text = await res.text();
      let j: OAIResponse = {};
      try {
        j = text ? (JSON.parse(text) as OAIResponse) : {};
      } catch {
        j = { error: { message: text.slice(0, 200) } };
      }
      if (res.status === 429 || res.status >= 500) {
        lastErr = `HTTP ${res.status}: ${j.error?.message ?? ""}`;
        continue;
      }
      if (!res.ok) throw new Error(`LLM API HTTP ${res.status}: ${j.error?.message ?? "request rejected"} (model "${this.o.model}" at ${this.o.baseUrl})`);
      const choice = j.choices?.[0];
      if (!choice?.message) throw new Error("LLM API returned no choices");
      const toolCalls: ToolCall[] = (choice.message.tool_calls ?? []).map((c, i) => ({
        id: c.id || `call_${i}`, name: c.function.name, input: OpenAICompatibleProvider.parseArgs(c.function.arguments),
      }));
      return {
        text: choice.message.content ?? "", toolCalls, model: j.model ?? this.o.model,
        stopReason: choice.finish_reason ?? (toolCalls.length ? "tool_calls" : "stop"),
        usage: { input_tokens: j.usage?.prompt_tokens ?? 0, output_tokens: j.usage?.completion_tokens ?? 0 },
      };
    }
    throw new Error(`LLM API unavailable after ${tries} attempts: ${lastErr}`);
  }
}
