import { defineConfig, devices } from "@playwright/test";

// Two fixture stacks, one per provider set, started from the binary
// `make webfixture` builds. Every project is a browser against one of them, so
// each spec runs in Chromium and WebKit, on a Google-only deployment and on one
// with email.microsoft.enabled (fake adapters).
const FIXTURE = process.env.MOOSE_FIXTURE_BIN ?? "/src/dist/webfixture";
const STACKS = {
  google: { port: 8101, providers: "google" },
  microsoft: { port: 8102, providers: "google,microsoft" },
} as const;

type Set = keyof typeof STACKS;
const browsers = {
  chromium: { ...devices["Desktop Chrome"], launchOptions: { args: ["--no-sandbox"] } },
  webkit: { ...devices["Desktop Safari"] },
};

const projects = (["chromium", "webkit"] as const).flatMap((b) =>
  (Object.keys(STACKS) as Set[]).map((set) => ({
    name: `${b}-${set}`,
    use: { ...browsers[b], baseURL: `http://localhost:${STACKS[set].port}`, providers: STACKS[set].providers },
  })),
);

// MOOSE_E2E_SET=screens runs only the screenshot matrix; anything else runs
// every other spec.
const screens = process.env.MOOSE_E2E_SET === "screens";

export default defineConfig({
  testDir: ".",
  testMatch: screens ? "screens.spec.ts" : "*.spec.ts",
  testIgnore: screens ? [] : ["screens.spec.ts"],
  outputDir: "test-results",
  // One worker: the specs share one stack per provider set and reset it first.
  workers: 1,
  fullyParallel: false,
  retries: process.env.CI ? 1 : 0,
  timeout: 30_000,
  expect: { timeout: 8_000 },
  reporter: [["list"], ["json", { outputFile: "results/report.json" }]],
  use: { trace: "retain-on-failure", screenshot: "only-on-failure" },
  webServer: (Object.keys(STACKS) as Set[]).map((set) => ({
    command: `${FIXTURE} -listen 127.0.0.1:${STACKS[set].port} -providers ${STACKS[set].providers}`,
    url: `http://localhost:${STACKS[set].port}/__fixture/info`,
    reuseExistingServer: false,
    timeout: 30_000,
    stderr: "pipe" as const,
    env: { MOOSE_FIXTURE_COMMIT: process.env.MOOSE_FIXTURE_COMMIT ?? "unknown" },
  })),
  projects,
});
