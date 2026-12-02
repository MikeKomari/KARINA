import { KARINA_URL, proxy, readerKey } from "@/lib/backend";

export const dynamic = "force-dynamic";

export function GET() {
  return proxy(`${KARINA_URL}/v1/audit/verify`, { headers: { "X-Api-Key": readerKey() } });
}
