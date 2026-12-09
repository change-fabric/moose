import { expect, openApprovals, test, WIDE } from "./lib";

// Sign-in is one passkey tap. The page's own script runs the real ceremony and
// the stack verifies the signature over the challenge it issued.
test.use({ viewport: { width: WIDE, height: 900 } });

test("the queue sign-in has one passkey button, and one tap lands in the workspace with no second confirmation", async ({ page }) => {
  await page.goto("/approve/queue");
  const login = page.getByRole("button", { name: "Sign in with passkey" });
  await expect(login).toBeVisible();
  await login.click();
  await expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible();
  await expect(page).toHaveURL(/\/approve\/queue$/);
});

test("a deep link to History returns to History after sign-in", async ({ page }) => {
  await page.goto("/approve/queue/history");
  await page.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(page.getByRole("tab", { name: "History", selected: true })).toBeVisible();
  await expect(page).toHaveURL(/\/approve\/queue\/history$/);
});

test("the dashboard sign-in shows a QR code for the phone and one tap on this device continues to Accounts", async ({ page }) => {
  await page.goto("/connect/google");
  await expect(page).toHaveURL(/\/connect\/login/);
  await expect(page.getByRole("heading", { name: "Sign in to moose" })).toBeVisible();
  await page.getByRole("button", { name: "Show the code" }).click();
  await expect(page.getByRole("img", { name: "QR code that opens the approval page" })).toBeVisible();
  await page.getByRole("link", { name: "Sign in with passkey" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Accounts" })).toBeVisible({ timeout: 15_000 });
  await expect(page).toHaveURL(/\/connect\/google/);
});

test("a signed-out API call is refused and carries no data", async ({ page }) => {
  for (const path of ["/approve/queue/api/queue", "/approve/queue/api/history", "/connect/api/accounts"]) {
    const res = await page.request.get(path);
    expect(res.status(), path).toBe(401);
    expect(await res.text(), path).not.toContain("elsewhere.example");
  }
});

test("Sign out ends the session: the next load asks for the passkey again", async ({ page, stack }) => {
  await stack.signIn();
  await openApprovals(page);
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByRole("button", { name: "Sign in with passkey" })).toBeVisible();
  await page.goto("/approve/queue");
  await expect(page.getByRole("button", { name: "Sign in with passkey" })).toBeVisible();
});
