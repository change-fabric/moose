import { expect, test } from "@playwright/test";

test("@deployed the signed-in session reaches the approvals queue", async ({ page }) => {
  await page.goto("/approve/queue");
  await expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible();
});

test("@deployed a context without the session is asked to sign in", async ({ browser, baseURL }) => {
  const ctx = await browser.newContext({ baseURL });
  const page = await ctx.newPage();
  await page.goto("/approve/queue");
  await expect(page.getByRole("button", { name: "Sign in with passkey" })).toBeVisible();
  await ctx.close();
});
