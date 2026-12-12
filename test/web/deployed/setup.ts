import { expect, test as setup } from "@playwright/test";
import { mkdirSync, writeFileSync } from "node:fs";
import { attachVirtualAuthenticator, exportCredentials } from "./webauthn";

// Project deployed-setup. Opens the single-use enrollment link, enrolls a
// passkey in a CDP virtual authenticator, signs in, saves the session, then
// exports the virtual credential so every later context can approve with it.
// The credential file is ephemeral test state under the gitignored results
// directory; qa-run deletes it on exit and at the start of each run.
const AUTH = "results/deployed-auth.json";
const CREDENTIAL = "results/deployed-credential.json";

setup("enroll a passkey and sign in @deployed", async ({ page, context }) => {
  const enroll = process.env.MOOSE_E2E_ENROLL_URL;
  if (!enroll) throw new Error("MOOSE_E2E_ENROLL_URL is required: the single-use passkey enrollment link");
  const authenticator = await attachVirtualAuthenticator(context, page);

  await page.goto(enroll);
  await page.getByRole("button", { name: "Create passkey" }).click();
  await expect(page.locator("#status")).toContainText("Passkey saved.", { timeout: 15_000 });

  await page.goto("/approve/queue");
  await page.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible({ timeout: 15_000 });

  mkdirSync("results", { recursive: true });
  await context.storageState({ path: AUTH });
  const credentials = await exportCredentials(authenticator);
  expect(credentials.length).toBeGreaterThan(0);
  writeFileSync(CREDENTIAL, JSON.stringify(credentials), { mode: 0o600 });
});
