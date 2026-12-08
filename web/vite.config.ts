import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import { gzipSync } from "node:zlib";
import { fileURLToPath } from "node:url";
import { mkdirSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";

// The bundle is built here, committed under internal/webui/app and embedded in
// the Go binaries. Nothing runs Node in production. The build must be
// byte-reproducible: content-hashed names, a manifest with sorted keys, and
// gzip siblings with a zero mtime (make web-drift fails on any difference).
const outDir = fileURLToPath(new URL("../internal/webui/app", import.meta.url));

// prev/ holds the previous release's bundle (make web-prev); a build never
// touches it.
function reproducible(): Plugin {
  return {
    name: "moose-reproducible",
    apply: "build",
    buildStart() {
      mkdirSync(outDir, { recursive: true });
      for (const name of readdirSync(outDir)) {
        if (name === "prev") continue;
        rmSync(join(outDir, name), { recursive: true, force: true });
      }
    },
    closeBundle() {
      // The Go renderer builds the page itself; index.html is not shipped.
      rmSync(join(outDir, "index.html"), { force: true });
      const manifestPath = join(outDir, "manifest.json");
      const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as Record<string, unknown>;
      const sorted = Object.fromEntries(Object.keys(manifest).sort().map((k) => [k, manifest[k]]));
      writeFileSync(manifestPath, JSON.stringify(sorted, null, 2) + "\n");
      const assets = join(outDir, "assets");
      for (const name of readdirSync(assets).sort()) {
        const file = join(assets, name);
        if (!statSync(file).isFile() || name.endsWith(".gz")) continue;
        // zlib writes mtime 0 and a fixed OS byte, so the output is stable.
        writeFileSync(file + ".gz", gzipSync(readFileSync(file), { level: 9 }));
      }
    },
  };
}

export default defineConfig({
  base: "/",
  plugins: [react(), reproducible()],
  build: {
    outDir,
    emptyOutDir: false,
    manifest: "manifest.json",
    assetsDir: "assets",
    sourcemap: false,
    target: "es2022",
    cssCodeSplit: true,
  },
});
