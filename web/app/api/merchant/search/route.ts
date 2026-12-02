import { search } from "@/lib/catalog";

export const dynamic = "force-dynamic";

export function GET(req: Request) {
  const u = new URL(req.url);
  const variant = req.headers.get("x-fixture-variant");
  const items = search((u.searchParams.get("q") ?? "").slice(0, 100), u.searchParams.get("category"), variant);
  return Response.json({ synthetic: true, items });
}
