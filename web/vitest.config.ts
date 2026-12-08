import { defineConfig } from "vitest/config";

// Tests run apart from the build config so the committed-bundle plugin never
// touches internal/webui/app during web-test.
export default defineConfig({
  esbuild: { jsx: "automatic" },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
  },
});
