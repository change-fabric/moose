// Prints the gzip size of every shipped chunk and fails when the initial JS
// (the entry chunk plus its static imports, from manifest.json) reaches the
// budget. Run through make web-size.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

const app = process.argv[2] ?? "../internal/webui/app";
const budget = Number(process.argv[3] ?? 102400);

const manifest = JSON.parse(readFileSync(join(app, "manifest.json"), "utf8"));
const gz = (file) => statSync(join(app, file + ".gz")).size;

console.log("chunk sizes (gzip bytes):");
for (const name of readdirSync(join(app, "assets")).sort()) {
  if (name.endsWith(".gz")) continue;
  console.log(`  ${String(gz("assets/" + name)).padStart(8)}  ${name}`);
}

// Dynamic imports are lazy and not counted.
const seen = new Set();
const initial = [];
const visit = (key) => {
  if (seen.has(key)) return;
  seen.add(key);
  const e = manifest[key];
  if (e.file.endsWith(".js")) initial.push(e.file);
  for (const i of e.imports ?? []) visit(i);
};
for (const [key, e] of Object.entries(manifest)) if (e.isEntry) visit(key);

const total = initial.reduce((n, f) => n + gz(f), 0);
console.log(`initial JS gzip: ${total} bytes (budget: under ${budget})`);
if (total >= budget) {
  console.error("web-size: initial JS is over budget");
  process.exit(1);
}
