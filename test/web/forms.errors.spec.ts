import { type Page } from "@playwright/test";
import { expect, openAccounts, openApprovals, test, WIDE } from "./lib";

// Form errors are text with an icon next to the field, linked to it with
// aria-describedby, never color alone (P1-7). Every field has a label.
test.use({ viewport: { width: WIDE, height: 1000 } });
test.beforeEach(async ({ stack }) => {
  await stack.signIn();
});

// describedBy returns the text of the elements a field points at.
async function describedBy(page: Page, selector: string): Promise<string[]> {
  return page.locator(selector).evaluate((el) =>
    (el.getAttribute("aria-describedby") ?? "")
      .split(/\s+/)
      .filter(Boolean)
      .map((id) => document.getElementById(id)?.textContent?.trim() ?? ""),
  );
}

test("an invalid custom color shows text with an icon, linked to the field, and says what to enter", async ({ page }) => {
  await openAccounts(page);
  await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
  await page.getByRole("button", { name: "Custom color" }).click();
  const dialog = page.getByRole("dialog", { name: "Custom color" });
  const field = dialog.getByLabel("Hex color");
  await field.fill("blue-ish");
  await dialog.getByRole("button", { name: "Apply color" }).click();

  const error = dialog.getByRole("alert");
  await expect(error).toContainText("Enter a color like #3A6EA5");
  await expect(error.locator("svg")).toHaveCount(1);
  await expect(field).toHaveAttribute("aria-invalid", "true");
  const texts = await describedBy(page, 'dialog, [role="dialog"] >> input[type="text"]');
  expect(texts.some((t) => t.includes("Enter a color like #3A6EA5"))).toBe(true);
  await expect(field).toBeFocused();

  // Fixing it clears the error and applies.
  await field.fill("#3A6EA6");
  await expect(error).toHaveCount(0);
  await dialog.getByRole("button", { name: "Apply color" }).click();
  await expect(dialog).toBeHidden();
});

test("a wrong disconnect confirmation says so in text with an icon, linked to the field, and nothing is disconnected", async ({ page }) => {
  await openAccounts(page);
  await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
  const panel = page.getByRole("region", { name: "studio@whitfield.example details" });
  await panel.getByRole("button", { name: "Disconnect", exact: true }).click();
  const field = panel.getByLabel(/Type studio@whitfield\.example to confirm/);
  await field.fill("someone-else@example.com");
  await panel.getByRole("button", { name: "Disconnect account" }).click();
  const error = panel.getByRole("alert").filter({ hasText: /./ });
  await expect(error.first()).toBeVisible();
  await expect(error.first().locator("svg")).toHaveCount(1);
  await expect(field).toHaveAttribute("aria-invalid", "true");
  const texts = await field.evaluate((el) => (el.getAttribute("aria-describedby") ?? "").split(/\s+/).map((id) => document.getElementById(id)?.textContent?.trim() ?? ""));
  expect(texts.join(" ")).toMatch(/\S/);
  const accounts = (await (await page.request.get("/connect/api/accounts")).json()).accounts;
  expect(accounts.find((a: { id: string }) => a.id === "acct-custom").status).toBe("ok");
});

test("every field on every screen has a name a screen reader announces, and every non-search field a visible label", async ({ page }) => {
  const audit = async (where: string) => {
    const problems = await page.evaluate(() => {
      const out: string[] = [];
      const visible = (e: Element) => {
        const r = e.getBoundingClientRect();
        const s = getComputedStyle(e);
        return r.width > 1 && r.height > 1 && s.visibility !== "hidden" && s.display !== "none" && !(r.width <= 1 || (s.clip && s.clip !== "auto" && r.width < 2));
      };
      for (const el of Array.from(document.querySelectorAll("input:not([type=hidden]), select, textarea"))) {
        if (!visible(el) && !(el as HTMLInputElement).closest("label")) continue;
        const input = el as HTMLInputElement;
        const id = input.id;
        const labels = Array.from(input.labels ?? []);
        const named = labels.length > 0 || !!input.getAttribute("aria-label") || !!input.getAttribute("aria-labelledby");
        if (!named) out.push(`${input.type || input.tagName} has no accessible name`);
        const shown = labels.some((l) => {
          // A label counts when some of its text is on screen, not only screen-reader text.
          return [l, ...Array.from(l.querySelectorAll("span"))].some((n) => (n.textContent ?? "").trim() && !n.classList.contains("sr-only") && visible(n) && !n.querySelector("input"));
        });
        const isSearch = input.type === "search";
        if (!shown && !isSearch && input.type !== "color") out.push(`${input.type || input.tagName}#${id} has no visible label`);
        if (isSearch && !(input.placeholder ?? "").trim()) out.push("search field has neither a visible label nor a visible placeholder");
      }
      return out;
    });
    expect(problems, where).toEqual([]);
  };

  await openAccounts(page);
  await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
  await page.getByRole("button", { name: "Custom color" }).click();
  await audit("accounts: custom color dialog");
  await page.getByRole("dialog", { name: "Custom color" }).getByRole("button", { name: "Cancel" }).click();
  await page.getByRole("region", { name: "studio@whitfield.example details" }).getByRole("button", { name: "Disconnect", exact: true }).click();
  await audit("accounts: disconnect confirmation");

  await openApprovals(page);
  await audit("approvals: search");
  await page.getByRole("button", { name: "Filters" }).click();
  await audit("approvals: filter sheet");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Select", exact: true }).click();
  await audit("approvals: select mode");
});
