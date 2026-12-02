import { item } from "@/lib/catalog";

export const dynamic = "force-dynamic";

export async function GET(req: Request, ctx: { params: Promise<{ id: string }> }) {
  const { id } = await ctx.params;
  const it = item(id, req.headers.get("x-fixture-variant"));
  if (!it) return Response.json({ error: "not found" }, { status: 404 });
  return Response.json({ synthetic: true, item: it });
}
