import { readFileSync } from "node:fs";
import { defineConfig } from "vitest/config";

// One floor per top-level src directory, whole percent, measured on lines.
// tools/coverfloor -web checks the same file against the measured summary and
// against the base branch copy.
const floors: Record<string, number> = JSON.parse(
  readFileSync(new URL("./coverage-floors.json", import.meta.url), "utf8"),
);
const thresholds = Object.fromEntries(
  Object.entries(floors).map(([dir, pct]) => [
    `${dir}/**`,
    { lines: pct },
  ]),
);

// Tests run apart from the build config so the committed-bundle plugin never
// touches internal/webui/app during web-test.
export default defineConfig({
  esbuild: { jsx: "automatic" },
  // The accounts fixtures are the Go golden files under internal/.
  server: { fs: { allow: [".."] } },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["src/test-setup.ts"],
    coverage: {
      provider: "v8",
      reporter: ["text-summary", "json-summary"],
      include: ["src/**/*.{ts,tsx}"],
      exclude: ["src/**/*.test.{ts,tsx}", "src/test-setup.ts", "src/main.tsx"],
      thresholds,
    },
  },
});
