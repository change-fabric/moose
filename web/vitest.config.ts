import { defineConfig } from "vitest/config";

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
  },
});
