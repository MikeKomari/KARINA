import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Completion, CompletionRequest, LLMProvider, Turn } from "./types.js";

/**
 * Record/replay wrapper (backlog I4: offline fallback). In "record" mode it calls the real
 * provider and stores each completion; in "replay" mode it serves stored completions with no
 * network. KARINA enforcement still runs live in both modes: only the model's words are canned.
 */
export class RecordingProvider implements LLMProvider {
  readonly name: string;

  constructor(
    private dir: string,
    private mode: "record" | "replay",
    private inner?: LLMProvider,
  ) {
    this.name = `${mode}:${inner?.name ?? "file"}`;
    mkdirSync(dir, { recursive: true });
  }

  static key(req: CompletionRequest): string {
    // Ids differ between runs; hash only what the model sees semantically.
    const norm = req.transcript.map((t: Turn) =>
      t.role === "assistant" ? { role: t.role, text: t.text, calls: t.toolCalls.map((c) => [c.name, c.input]) }
        : t.role === "tool" ? { role: t.role, results: t.results.map((r) => [r.name, r.content]) } : t,
    );
    return createHash("sha256").update(JSON.stringify({ s: req.system, t: norm, tools: req.tools.map((x) => x.name) })).digest("hex").slice(0, 32);
  }

  async complete(req: CompletionRequest): Promise<Completion> {
    const file = join(this.dir, `${RecordingProvider.key(req)}.json`);
    if (this.mode === "replay") {
      if (!existsSync(file)) throw new Error(`no recording for this step (${file}); record a run first with LLM_MODE=record`);
      return JSON.parse(readFileSync(file, "utf8")) as Completion;
    }
    if (!this.inner) throw new Error("record mode needs a real provider");
    const c = await this.inner.complete(req);
    writeFileSync(file, JSON.stringify(c, null, 2));
    return c;
  }
}
