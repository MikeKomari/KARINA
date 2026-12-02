import { readFileSync } from "node:fs";
import { join } from "node:path";

/**
 * Reads a key file by name ("agent.key", "apikeys.json"). On serverless hosts all key files are
 * provided as one JSON object in KARINA_KEYS_JSON (same format as `karina keys-bundle`);
 * otherwise they are read from the keys directory.
 */
export function readKeyFile(keysDir: string, name: string): string {
  const bundle = process.env.KARINA_KEYS_JSON?.trim();
  if (bundle) {
    const m = JSON.parse(bundle) as Record<string, string>;
    const v = m[name];
    if (typeof v !== "string") throw new Error(`${name} missing from KARINA_KEYS_JSON`);
    return v;
  }
  return readFileSync(join(keysDir, name), "utf8");
}
