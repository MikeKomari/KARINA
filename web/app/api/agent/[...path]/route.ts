import { AGENT_URL, proxy } from "@/lib/backend";

export const dynamic = "force-dynamic";

const ALLOWED = new Set(["state", "builder/parse", "builder/clarify", "builder/confirm", "builder/cancel", "agent/run",
  "demo/attempt", "demo/toggle", "demo/variant", "demo/revoke", "demo/reset"]);

async function forward(req: Request, ctx: { params: Promise<{ path: string[] }> }) {
  const path = (await ctx.params).path.join("/");
  if (!ALLOWED.has(path)) return Response.json({ error: "not found" }, { status: 404 });
  const body = req.method === "POST" ? await req.text() : undefined;
  return proxy(`${AGENT_URL}/${path}`, { method: req.method, body, headers: { "Content-Type": "application/json" } });
}

export { forward as GET, forward as POST };
