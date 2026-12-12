import { expect, test } from "./fixtures";
import { enableSend, need } from "./lib";

// Connects alice and bob through the SMTP and IMAP form. Both are the only
// mailboxes the QA mail host serves.
for (const who of ["ALICE", "BOB"] as const) {
  test(`@deployed ${who.toLowerCase()} connects through the Other mail form`, async ({ approvingPage: page, request }) => {
    const address = need(`MOOSE_E2E_${who}_ADDRESS`);
    await page.goto("/connect/google");
    await expect(page.getByRole("heading", { level: 1, name: "Accounts" })).toBeVisible();
    const list = page.getByRole("list", { name: "Connected accounts" });
    if (await list.locator("li", { hasText: address }).count()) {
      await enableSend(request, page, address);
      return;
    }

    await page.getByRole("button", { name: "Connect", exact: true }).click();
    await page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Other mail/ }).click();
    const dialog = page.getByRole("dialog", { name: "Connect Other mail (SMTP and IMAP)" });
    await dialog.getByLabel("Mailbox address").fill(address);
    await dialog.getByLabel("SMTP server").fill(need("MOOSE_E2E_MAIL_HOST"));
    await dialog.getByLabel("IMAP server").fill(need("MOOSE_E2E_MAIL_HOST"));
    await dialog.getByLabel("Password").fill(need(`MOOSE_E2E_${who}_PASSWORD`));
    await dialog.getByRole("button", { name: "Connect and verify" }).click();
    await expect(page.getByRole("status").filter({ hasText: `Connected ${address}.` })).toBeVisible({ timeout: 30_000 });
    await expect(list.locator("li", { hasText: address })).toBeVisible();
    // A new account cannot send until the owner approves it with the passkey.
    await enableSend(request, page, address);
  });
}
