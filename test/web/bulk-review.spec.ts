import { expect, openApprovals, test, WIDE } from "./lib";

// Bulk review shows every selected request in full before Approve N can be
// pressed, and the hourly-cap warning is read before the passkey is asked for.
test.use({ viewport: { width: WIDE, height: 1000 } });

test("the review lists each request's full body, recipients and warning before Approve N is enabled", async ({ page, stack }) => {
  await stack.signIn();
  await openApprovals(page);
  await page.getByRole("button", { name: "Select", exact: true }).click();
  await page.getByRole("checkbox", { name: /Proposal with all recipients/ }).check();
  await page.getByRole("checkbox", { name: /Wire details/ }).check();
  await page.getByRole("button", { name: /Review 2 selected/ }).click();
  const sheet = page.getByRole("dialog", { name: /Review 2 selected/ });
  // Full content: the last line of a long body, CC and BCC recipients, and the look-alike warning.
  await expect(sheet).toContainText("END-OF-PROPOSAL");
  await expect(sheet).toContainText("partner@customer.example");
  await expect(sheet).toContainText("archive@whitfield.example");
  await expect(sheet.getByRole("group", { name: /Look-alike of/ })).toBeVisible();
  // The look-alike needs its acknowledgment inside the bulk too.
  const go = sheet.getByRole("button", { name: "Approve 2 requests" });
  await expect(go).toBeDisabled();
  await sheet.getByLabel("I compared these addresses and this is the account I mean to use.").check();
  await expect(go).toBeEnabled();
  expect(await sheet.getByText("Content shown in full").count()).toBe(2);
});

test("a sending account near its hourly cap is warned about before the passkey is asked for", async ({ page, stack }) => {
  await stack.signIn();
  await openApprovals(page);
  await page.getByRole("button", { name: "Select", exact: true }).click();
  // Friday lunch carries 9 sends this hour against a cap of 10.
  await page.getByRole("checkbox", { name: /Friday lunch/ }).check();
  await page.getByRole("checkbox", { name: /Notes from Tuesday/ }).check();
  await page.getByRole("button", { name: /Review 2 selected/ }).click();
  const sheet = page.getByRole("dialog", { name: /Review 2 selected/ });
  await sheet.getByRole("button", { name: "Approve 2 requests" }).click();
  await expect(sheet.getByRole("alert").filter({ hasText: "hourly limit" })).toBeVisible();
  const asks = await page.evaluate(() => (window as unknown as { __passkeyAsks?: number }).__passkeyAsks ?? 0);
  expect(asks, "the passkey must not be asked for before the warning is read").toBe(0);
  await sheet.getByRole("button", { name: "Continue to passkey" }).click();
  await expect(page.locator(".toast")).toContainText("2 requests approved. Waiting for Claude.");
});
