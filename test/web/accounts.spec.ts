import { expect, openAccounts, test, WIDE, NARROW } from "./lib";

// The accounts workspace against a seeded stack, in every browser and for both
// provider sets. Nothing here is Google specific: labels, marks and states come
// from the catalog the API serves.
for (const [name, width] of [["desktop", WIDE], ["phone", NARROW]] as const) {
  test.describe(`accounts, ${name}`, () => {
    test.use({ viewport: { width, height: 900 } });

    test.beforeEach(async ({ stack }) => {
      await stack.signIn();
    });

    test(`${name}: an account expands in place to its capabilities and collapses again`, async ({ page }) => {
      await openAccounts(page);
      const toggle = page.getByRole("button", { name: /dana@gmail\.example/ });
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      const panel = page.getByRole("region", { name: "dana@gmail.example details" });
      await expect(panel).toBeVisible();
      await expect(panel.getByRole("heading", { name: "Send", level: 2 })).toBeVisible();
      await expect(panel.getByRole("button", { name: "Disconnect", exact: true })).toBeVisible();
      await toggle.click();
      await expect(panel).toBeHidden();
    });

    test(`${name}: Reconnect never squeezes the address`, async ({ page }) => {
      await openAccounts(page);
      const row = page.locator("li.acct", { hasText: "bookings@whitfield.example" });
      const addr = await row.locator(".addr").boundingBox();
      const btn = await row.getByRole("button", { name: "Reconnect", exact: true }).boundingBox();
      expect(addr && btn).toBeTruthy();
      // The address stays on one line at both widths.
      expect(addr!.height).toBeLessThan(30);
      if (name === "phone") {
        // On a phone, Reconnect sits on its own line below the address.
        expect(btn!.y).toBeGreaterThanOrEqual(addr!.y + addr!.height);
      }
    });

    test(`${name}: a custom color applies and persists, and cancel stores nothing`, async ({ page }) => {
      const request = page.request;
      await openAccounts(page);
      await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
      const panel = page.getByRole("region", { name: "studio@whitfield.example details" });
      const plus = panel.getByRole("button", { name: "Custom color" });

      // Cancel: no request is made and focus returns to the + swatch.
      const writes: string[] = [];
      page.on("request", (r) => r.method() === "PATCH" && writes.push(r.url()));
      await plus.click();
      const dialog = page.getByRole("dialog", { name: "Custom color" });
      await expect(dialog.getByLabel("Hex color")).toBeFocused();
      await dialog.getByLabel("Hex color").fill("#112233");
      await dialog.getByRole("button", { name: "Cancel" }).click();
      await expect(dialog).toBeHidden();
      await expect(plus).toBeFocused();
      expect(writes).toEqual([]);
      const before = (await (await request.get("/connect/api/accounts")).json()).accounts.find((a: { id: string }) => a.id === "acct-custom");
      expect(before.color.hex).toBe("#3a6ea5");

      // Apply: stored, and still there after a reload.
      await plus.click();
      await dialog.getByLabel("Hex color").fill("#112233");
      await dialog.getByRole("button", { name: "Apply color" }).click();
      await expect(dialog).toBeHidden();
      await expect(plus).toBeFocused();
      await expect(panel.getByRole("radio", { name: "Custom #112233" })).toHaveAttribute("aria-checked", "true");
      await page.reload();
      await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
      await expect(page.getByRole("region", { name: "studio@whitfield.example details" }).getByRole("radio", { name: "Custom #112233" })).toBeVisible();
    });

    test(`${name}: the picker lists the providers, and a disabled one sends nothing`, async ({ page, stack }) => {
      await openAccounts(page);
      const requests: string[] = [];
      page.on("request", (r) => requests.push(`${r.method()} ${new URL(r.url()).pathname}`));
      await page.getByRole("button", { name: "Connect", exact: true }).click();
      const dialog = page.getByRole("dialog", { name: "Connect an account" });
      await expect(dialog).toBeVisible();
      await expect(dialog.getByRole("heading", { name: "Connect an account" })).toBeFocused();

      const google = dialog.getByRole("button", { name: /Google/ });
      await expect(google).toBeEnabled();
      const proton = dialog.getByRole("button", { name: /Proton/ });
      await expect(proton).toHaveAttribute("aria-disabled", "true");
      await expect(proton).toContainText("Coming soon");
      const microsoft = dialog.getByRole("button", { name: /Microsoft/ });
      if (stack.microsoft) {
        await expect(microsoft).not.toHaveAttribute("aria-disabled", "true");
        await expect(dialog.getByText(/work or school/i).first()).toBeVisible();
      } else {
        await expect(microsoft).toHaveAttribute("aria-disabled", "true");
        await expect(microsoft).toContainText("Coming soon");
      }

      requests.length = 0;
      await proton.click({ force: true });
      await page.waitForTimeout(300);
      expect(requests, "a Coming soon row must make no request").toEqual([]);
      await expect(dialog).toBeVisible();

      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      await expect(page.getByRole("button", { name: "Connect", exact: true })).toBeFocused();
    });
  });
}

test.describe("accounts: provider states", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });

  test("an account that needs reconnecting says so and offers Reconnect", async ({ page, stack }) => {
    await stack.signIn();
    await openAccounts(page);
    const row = page.locator('[data-account="acct-reauth"]');
    await expect(row.getByText("Needs reconnect", { exact: false }).first()).toBeVisible();
    await expect(row.getByRole("button", { name: /Reconnect/ })).toBeVisible();
  });

  test("Microsoft read-only send, admin consent and personal vs work tenant render only on a microsoft.enabled stack", async ({ page, stack }) => {
    await stack.signIn();
    await openAccounts(page);
    const ms = page.locator('[data-account="acct-ms-work"], [data-account="acct-ms-personal"]');
    if (!stack.microsoft) {
      await expect(ms).toHaveCount(0);
      return;
    }
    await expect(ms).toHaveCount(2);
    const work = page.locator('[data-account="acct-ms-work"]');
    await work.getByRole("button", { name: /owner@contoso\.example/ }).click();
    const wp = page.getByRole("region", { name: "owner@contoso.example details" });
    // ReadOnly send: the Send capability explains it cannot send.
    await expect(wp.locator('[data-state="read_only"]')).toHaveCount(1);
    await expect(wp.getByText(/read-only|read only/i).first()).toBeVisible();
    // Work or school tenant: the tenant kind is stated, with the admin consent help.
    await expect(wp.getByText(/work or school/i).first()).toBeVisible();
    await expect(wp.getByText(/admin/i).first()).toBeVisible();

    const personal = page.locator('[data-account="acct-ms-personal"]');
    await personal.getByRole("button", { name: /owner@outlook\.example/ }).click();
    const pp = page.getByRole("region", { name: "owner@outlook.example details" });
    await expect(pp.getByText(/personal/i).first()).toBeVisible();
  });
});
