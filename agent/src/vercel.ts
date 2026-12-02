import type { IncomingMessage, ServerResponse } from "node:http";
import { handler, serviceFromEnv, type AgentService } from "./server.js";

/**
 * Serverless entry (Vercel). The service is built once per instance from environment variables.
 * Demo state lives in Postgres (DATABASE_URL) because each request may reach a different instance.
 * `defer` must keep the agent run alive after the 202 response (Vercel's waitUntil).
 */
export function createServerlessHandler(defer: (p: Promise<unknown>) => void) {
  let svc: AgentService | null = null;
  return (req: IncomingMessage, res: ServerResponse) => {
    try {
      svc ??= serviceFromEnv();
    } catch (e) {
      res.writeHead(503, { "Content-Type": "application/json", "Retry-After": "2" });
      res.end(JSON.stringify({ error: `agent misconfigured: ${(e as Error).message}` }));
      return;
    }
    return handler(svc, { defer })(req, res);
  };
}
