// Vercel function for the demo agent service. Build first (`npm run build` compiles src/ to dist/).
import { waitUntil } from "@vercel/functions";
import { createServerlessHandler } from "../dist/vercel.js";

const handle = createServerlessHandler(waitUntil);

export default function handler(req, res) {
  return handle(req, res);
}
