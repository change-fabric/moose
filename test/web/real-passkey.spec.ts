import { expect, test, WIDE } from "./lib";

// The one spec that does not use the software passkey stand-in: Chromium's own
// virtual authenticator (CDP) enrolls through the real registration page and
// signs in through the real sign-in page. WebKit has no virtual authenticator.
test.use({ viewport: { width: WIDE, height: 900 }, stub: false });

test("a passkey enrolled in the browser's authenticator signs in to the workspace", async ({ page, context, stack, browserName }) => {
  test.skip(browserName !== "chromium", "WebKit has no virtual authenticator");
  const info = await stack.reset({ corpus: "empty", enrolled: false });
  expect(info.enroll_url).toBeTruthy();

  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });

  await page.goto(info.enroll_url as string);
  await page.getByRole("button", { name: "Create passkey" }).click();
  await expect(page.locator("#status")).toContainText("Passkey saved.", { timeout: 10_000 });

  await page.goto("/approve/queue");
  await page.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("heading", { name: "No pending approvals" })).toBeVisible();
});

test("the dashboard sign-in page signs in with one tap and creates nothing on load", async ({ page, context, stack, browserName }) => {
  test.skip(browserName !== "chromium", "WebKit has no virtual authenticator");
  const info = await stack.reset({ corpus: "empty", enrolled: false });
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });
  await page.goto(info.enroll_url as string);
  await page.getByRole("button", { name: "Create passkey" }).click();
  await expect(page.locator("#status")).toContainText("Passkey saved.", { timeout: 10_000 });

  await page.goto("/connect/login");
  await expect(page.locator('a[href*="/approve/r/"]')).toHaveCount(0);
  await page.getByRole("link", { name: "Sign in with passkey" }).click();
  await expect(page).toHaveURL(/\/connect\/google/, { timeout: 15_000 });
});
