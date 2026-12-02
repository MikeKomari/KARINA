import { createHash, createPrivateKey, createPublicKey, sign, type KeyObject } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// PKCS#8 DER prefix for a raw 32-byte ed25519 seed.
const PKCS8_ED25519_PREFIX = Buffer.from("302e020100300506032b657004220420", "hex");

export interface AgentKey {
  id: string;
  sign(msg: Buffer): Buffer;
}

export function keyFromSeed(purpose: string, seed: Buffer): AgentKey {
  if (seed.length !== 32) throw new Error("ed25519 seed must be 32 bytes");
  const priv: KeyObject = createPrivateKey({ key: Buffer.concat([PKCS8_ED25519_PREFIX, seed]), format: "der", type: "pkcs8" });
  const spki = createPublicKey(priv).export({ format: "der", type: "spki" });
  const pub = spki.subarray(spki.length - 32);
  // Same derivation as Go signing.KeyID: purpose + "-" + hex(sha256(pub)[:4]).
  const id = `${purpose}-${createHash("sha256").update(pub).digest("hex").slice(0, 8)}`;
  return { id, sign: (msg) => sign(null, msg, priv) };
}

export function loadAgentKey(keysDir: string, name: string): AgentKey {
  const seed = Buffer.from(readFileSync(join(keysDir, `${name}.key`), "utf8").trim(), "base64");
  return keyFromSeed("agent", seed);
}
