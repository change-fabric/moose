import { expect, test as base, type Page } from "@playwright/test";
import { readFileSync, writeFileSync } from "node:fs";
import { attachVirtualAuthenticator, exportCredentials, importCredentials, type VirtualCredential } from "./webauthn";

export { expect };

const CREDENTIAL = "results/deployed-credential.json";

// approvingPage is a page whose context carries a fresh virtual authenticator
// holding the credential deployed-setup exported, so any test context can sign
// an approval without enrolling again.
export const test = base.extend<{ approvingPage: Page }>({
  approvingPage: async ({ page, context }, use) => {
    const credentials = JSON.parse(readFileSync(CREDENTIAL, "utf8")) as VirtualCredential[];
    const authenticator = await attachVirtualAuthenticator(context, page);
    await importCredentials(authenticator, credentials);
    await use(page);
    // The server remembers the highest signature counter it saw; carry the
    // updated one to the next context or it reads as a cloned authenticator.
    const updated = await exportCredentials(authenticator).catch(() => []);
    if (updated.length > 0) writeFileSync(CREDENTIAL, JSON.stringify(updated), { mode: 0o600 });
  },
});
