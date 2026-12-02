// Structured JSON logs (one object per line) with a correlation id wherever one exists,
// so an agent request can be followed into KARINA's audit entries.

export type Level = "debug" | "info" | "warn" | "error";

const order: Record<Level, number> = { debug: 10, info: 20, warn: 30, error: 40 };
const min = order[(process.env.LOG_LEVEL as Level) ?? "info"] ?? 20;

export type Sink = (line: string) => void;
let sink: Sink = (line) => process.stdout.write(line + "\n");

/** Replace the output (tests). Returns the previous sink. */
export function setSink(s: Sink): Sink {
  const prev = sink;
  sink = s;
  return prev;
}

export function log(level: Level, msg: string, fields: Record<string, unknown> = {}): void {
  if (order[level] < min) return;
  sink(JSON.stringify({ time: new Date().toISOString(), level, service: "agent", msg, ...fields }));
}
