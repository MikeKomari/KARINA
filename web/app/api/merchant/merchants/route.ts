import { data } from "@/lib/catalog";

export const dynamic = "force-dynamic";

export function GET() {
  return Response.json({ synthetic: true, merchants: data().merchants });
}
