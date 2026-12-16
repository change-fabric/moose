import { defineConfig, devices } from "@playwright/test";

// Three fixture stacks, one per provider set, started from the binary
// `make webfixture` builds. Every project is a browser against one of them, so
// each spec runs in Chromium and WebKit, on a Google-only deployment and on one
// with email.microsoft.enabled (fake adapters). The third, email.smtpimap.enabled
// over in-process SMTP and IMAP servers, runs only the cases tagged @smtpimap;
// the other two never run them. The fourth, email.proton.enabled in front of an
// in-process fake Bridge, runs only the cases tagged @proton.
//
// The fake providers sign in on their own https origins (port + 1000, a
// self-signed certificate), so the workspace's form-action policy is in play.
const FIXTURE = process.env.MOOSE_FIXTURE_BIN ?? "/src/dist/webfixture";
const STACKS = {
  google: { port: 8101, providers: "google" },
  microsoft: { port: 8102, providers: "google,microsoft" },
  smtpimap: { port: 8103, providers: "google,smtpimap" },
  proton: { port: 8104, providers: "google,proton" },
} as const;

type Set = keyof typeof STACKS;
const browsers = {
  chromium: { ...devices["Desktop Chrome"], launchOptions: { args: ["--no-sandbox"] } },
  webkit: { ...devices["Desktop Safari"] },
};

const projects = (["chromium", "webkit"] as const).flatMap((b) =>
  (Object.keys(STACKS) as Set[]).map((set) => ({
    name: `${b}-${set}`,
    use: { ...browsers[b], baseURL: `http://localhost:${STACKS[set].port}`, ignoreHTTPSErrors: true, providers: STACKS[set].providers },
    ...(set === "smtpimap" || set === "proton" ? { grep: new RegExp(`@${set}`) } : { grepInvert: /@smtpimap|@proton/ }),
  })),
);

// MOOSE_E2E_SET=screens runs only the screenshot matrix; anything else runs
// every other spec.
const screens = process.env.MOOSE_E2E_SET === "screens";

// MOOSE_E2E_BASE_URL points the run at a deployed environment: no fixture
// stacks, only the @deployed specs in Chromium, after deployed-setup enrolls a
// virtual passkey. Unset, the fixture projects below are the whole config.
const DEPLOYED = process.env.MOOSE_E2E_BASE_URL;

const deployedProjects = DEPLOYED
  ? [
      {
        name: "deployed-setup",
        testMatch: /deployed\/setup\.ts$/,
        use: { ...browsers.chromium, baseURL: DEPLOYED },
      },
      {
        name: "chromium-deployed",
        testMatch: /deployed\/.*\.deployed\.spec\.ts$/,
        grep: /@deployed/,
        dependencies: ["deployed-setup"],
        retries: 0,
        use: { ...browsers.chromium, baseURL: DEPLOYED, storageState: "results/deployed-auth.json", trace: "on" as const },
      },
    ]
  : [];

export default defineConfig({
  testDir: ".",
  testMatch: screens ? "screens.spec.ts" : "*.spec.ts",
  testIgnore: [...(screens ? [] : ["screens.spec.ts"]), ...(DEPLOYED ? [] : ["deployed/**"])],
  outputDir: "test-results",
  // One worker: the specs share one stack per provider set and reset it first.
  workers: 1,
  fullyParallel: false,
  retries: process.env.CI && !DEPLOYED ? 1 : 0,
  timeout: 30_000,
  // In CI a shard that has not finished in 12 minutes (normal: 3 to 9) is hung;
  // stop it so the report and traces upload. Failures stop a run at 20.
  ...(process.env.CI && !DEPLOYED ? { globalTimeout: 12 * 60_000, maxFailures: 20 } : {}),
  expect: { timeout: 8_000 },
  reporter: [["list"], ["json", { outputFile: "results/report.json" }]],
  use: { trace: "retain-on-failure", screenshot: "only-on-failure" },
  webServer: DEPLOYED ? undefined : (Object.keys(STACKS) as Set[]).map((set) => ({
    command: `${FIXTURE} -listen 127.0.0.1:${STACKS[set].port} -providers ${STACKS[set].providers} -provider-listen 127.0.0.1:${STACKS[set].port + 1000}`,
    url: `http://localhost:${STACKS[set].port}/__fixture/info`,
    reuseExistingServer: false,
    timeout: 30_000,
    stderr: "pipe" as const,
    env: { MOOSE_FIXTURE_COMMIT: process.env.MOOSE_FIXTURE_COMMIT ?? "unknown" },
  })),
  projects: DEPLOYED ? deployedProjects : projects,
});
