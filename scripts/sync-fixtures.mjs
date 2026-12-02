// Copies the single source of truth (/fixtures) into each deployable package, because every
// Vercel project builds from its own folder. `--check` fails if any copy has drifted (used by lint).
import { copyFileSync, mkdirSync, readFileSync, existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const files = ["catalog.json", "seed.json", "injections.json"];
const targets = ["core/internal/fixtures/data", "agent/src/fixtures", "web/data"];
const check = process.argv.includes("--check");
let drift = 0;
for (const t of targets) {
  mkdirSync(join(root, t), { recursive: true });
  for (const f of files) {
    const src = join(root, "fixtures", f);
    const dst = join(root, t, f);
    if (check) {
      if (!existsSync(dst) || !readFileSync(src).equals(readFileSync(dst))) {
        console.error(`fixture copy out of date: ${t}/${f} (run: node scripts/sync-fixtures.mjs)`);
        drift++;
      }
    } else {
      copyFileSync(src, dst);
    }
  }
}
if (drift) process.exit(1);
console.log(check ? "fixture copies are in sync" : "fixtures copied");
