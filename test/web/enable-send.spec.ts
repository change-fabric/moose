import { expect, openAccounts, test, WIDE } from "./lib";

// Enable sending end to end through the real wiring: the accounts page asks
// moose's own send engine for the approval, the owner approves it with a
// passkey, and the accounts page, loaded again, applies the approval and reads Send On. The software passkey signs
// (a seeded corpus needs it), so the approver verifies a real signature.
test.use({ viewport: { width: WIDE, height: 900 } });

test("an approved Enable sending turns the account's Send on when the accounts page loads", async ({ page, stack }) => {
  await stack.signIn();

  const send = async () => {
    await openAccounts(page);
    await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
    const panel = page.getByRole("region", { name: "studio@whitfield.example details" });
    return panel.locator("li.cap").filter({ has: page.getByRole("heading", { name: "Send email", level: 2, exact: true }) });
  };
  let cap = await send();
  await expect(cap.locator(".cap-summary")).toHaveText(/\bOff$/);
  await cap.getByRole("button", { name: "Enable sending" }).click();

  await expect(page).toHaveURL(/\/approve\//, { timeout: 10_000 });
  const approve = page.getByRole("button", { name: "Enable sending with passkey" });
  await approve.click();
  await expect(approve).toBeHidden({ timeout: 10_000 });

  cap = await send();
  await expect(cap.locator(".cap-summary")).toHaveText(/\bOn$/);
  await expect(cap.getByRole("button", { name: "Turn off sending" })).toBeVisible();
  const acct = (await (await page.request.get("/connect/api/accounts")).json()).accounts.find((a: { id: string }) => a.id === "acct-custom");
  expect(acct.capabilities.find((c: { id: string }) => c.id === "send").state).toBe("on");

  // Turning sending off sticks: a reload must not apply an old approval again.
  await cap.getByRole("button", { name: "Turn off sending" }).click();
  await expect(cap.locator(".cap-summary")).toHaveText(/\bOff$/);
  await page.reload();
  cap = await send();
  await expect(cap.locator(".cap-summary")).toHaveText(/\bOff$/);
});
