import { expect, test as base, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
import { attachVirtualAuthenticator, importCredentials, type VirtualCredential } from "./webauthn";

export { expect };

// approvingPage is a page whose context carries a fresh virtual authenticator
// holding the credential deployed-setup exported, so any test context can sign
// an approval without enrolling again.
export const test = base.extend<{ approvingPage: Page }>({
  approvingPage: async ({ page, context }, use) => {
    const credentials = JSON.parse(readFileSync("results/deployed-credential.json", "utf8")) as VirtualCredential[];
    const authenticator = await attachVirtualAuthenticator(context, page);
    await importCredentials(authenticator, credentials);
    await use(page);
  },
});
