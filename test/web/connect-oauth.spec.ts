import type { APIRequestContext, Page } from "@playwright/test";
import { expect, NARROW, openAccounts, SCHEMES, type Stack, test, WIDE } from "./lib";

// The connect flow end to end: the browser leaves for the provider's authorize
// page, comes back with a code, and moose exchanges it (state, PKCE) and stores
// the account. The fixture's fake provider stands in for Google and Microsoft;
// every moose step is the real one.
test.use({ viewport: { width: WIDE, height: 900 } });

async function nextSignIn(request: APIRequestContext, provider: string, o: { address?: string; deny?: boolean; without?: string }) {
  const q = new URLSearchParams({ provider, address: o.address ?? "", deny: String(o.deny ?? false), without: o.without ?? "" });
  const res = await request.post(`/__fixture/oauth/next?${q}`);
  expect(res.ok()).toBe(true);
}

async function connectWith(page: Page, provider: RegExp) {
  await page.getByRole("button", { name: "Connect", exact: true }).click();
  await page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: provider }).click();
  // The second step: one sentence, then Continue posts to the provider.
  await page.getByRole("dialog").getByRole("button", { name: "Continue" }).click();
}

async function stored(request: APIRequestContext, address: string) {
  const { accounts } = (await (await request.get("/connect/api/accounts")).json()) as { accounts: { address: string; status: string }[] };
  return accounts.find((a) => a.address === address);
}

test("connecting a Google account stores it, with sending off", async ({ page, stack, request }) => {
  await stack.signIn();
  await nextSignIn(request, "google", { address: "fresh@example.com" });
  await openAccounts(page);
  expect(await stored(page.request, "fresh@example.com")).toBeUndefined();

  await connectWith(page, /Google/);
  await expect(page.getByRole("status").filter({ hasText: "fresh@example.com" }).filter({ hasText: "Sending is off." })).toBeVisible();
  expect(await stored(page.request, "fresh@example.com")).toBeTruthy();
});

test("declining at the provider saves nothing", async ({ page, stack, request }) => {
  await stack.signIn();
  await nextSignIn(request, "google", { address: "declined@example.com", deny: true });
  await openAccounts(page);

  await connectWith(page, /Google/);
  await expect(page.getByRole("heading", { name: "Google did not connect the account" })).toBeVisible();
  await expect(page.getByText("Nothing was saved.", { exact: false })).toBeVisible();
  expect(await stored(page.request, "declined@example.com")).toBeUndefined();
});

test("Reconnect on an account that lost access restores it", async ({ page, stack, request }) => {
  await stack.signIn();
  await nextSignIn(request, "google", { address: "bookings@whitfield.example" });
  await openAccounts(page);
  const row = page.locator('[data-account="acct-reauth"]');
  await expect(row.getByText("Needs reconnect", { exact: false }).first()).toBeVisible();

  await row.getByRole("button", { name: /Reconnect/ }).click();
  await expect(page.getByRole("status").filter({ hasText: "reconnected" }).filter({ hasText: "bookings@whitfield.example" })).toBeVisible();
  await expect(page.locator('[data-account="acct-reauth"]').getByText("Needs reconnect", { exact: false })).toHaveCount(0);
});

test.describe("a calendar that stopped working while mail is fine", () => {
  const row = (page: Page) => page.locator('[data-account="acct-sending"]');

  async function broken(page: Page, stack: Stack, request: APIRequestContext) {
    await stack.signIn();
    expect((await request.post("/__fixture/calendar-refused?id=acct-sending")).ok()).toBe(true);
    await openAccounts(page);
  }

  // Nothing in the row is cut off or pushes the page sideways, and the address
  // keeps one line with Reconnect below it.
  async function fits(page: Page) {
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    const box = (await row(page).boundingBox())!;
    const addr = (await row(page).locator(".addr").boundingBox())!;
    expect(addr.height).toBeLessThan(30);
    for (const btn of await row(page).getByRole("button", { name: /^Reconnect/ }).all()) {
      const b = (await btn.boundingBox())!;
      expect(b.x).toBeGreaterThanOrEqual(box.x);
      expect(b.x + b.width).toBeLessThanOrEqual(box.x + box.width);
      expect(b.y).toBeGreaterThanOrEqual(addr.y + addr.height);
      expect(b.height).toBeGreaterThanOrEqual(44);
    }
  }

  for (const width of [320, NARROW]) {
    for (const scheme of SCHEMES) {
      test(`${width} ${scheme}: the closed and open row offer Reconnect, and it restores the calendar`, async ({ page, stack, request }, info) => {
        await page.setViewportSize({ width, height: 844 });
        await page.emulateMedia({ colorScheme: scheme });
        const shot = (state: string) => page.screenshot({ path: `results/calendar/${info.project.name}-${width}-${scheme}-${state}.png` });
        await broken(page, stack, request);

        const r = row(page);
        await expect(r.getByText("Calendar needs reconnect", { exact: true })).toBeVisible();
        await expect(r.getByText("Calendar: Needs reconnect", { exact: true })).toBeVisible();
        await expect(r.getByText("Read email: Working", { exact: true })).toBeVisible();
        await expect(r.getByRole("button", { name: "Reconnect", exact: true })).toBeVisible();
        await fits(page);
        await shot("closed");

        await r.getByRole("button", { name: /dana@gmail\.example/ }).click();
        const line = r.locator("li.cap", { hasText: "Calendar" });
        await expect(r.getByRole("button", { name: "Reconnect", exact: true })).toHaveCount(1);
        await fits(page);
        await line.scrollIntoViewIfNeeded();
        await shot("open");

        await nextSignIn(request, "google", { address: "dana@gmail.example" });
        await line.getByRole("button", { name: "Reconnect", exact: true }).click();
        await expect(page.getByRole("status").filter({ hasText: "Mail and calendar reconnected" }).filter({ hasText: "dana@gmail.example" })).toBeVisible();
        await expect(r.getByText("Calendar: Connected", { exact: true })).toBeVisible();
        await expect(r.getByText("Working", { exact: true })).toBeVisible();
        await shot("recovered");

        // A healthy row still offers a plain, bordered Reconnect once open.
        await r.getByRole("button", { name: /dana@gmail\.example/ }).click();
        const again = r.getByRole("button", { name: "Reconnect with Google", exact: true });
        await again.scrollIntoViewIfNeeded();
        expect(await again.evaluate((e) => getComputedStyle(e).borderTopColor)).not.toBe("rgba(0, 0, 0, 0)");
        await fits(page);
        await shot("healthy-open");
      });
    }
  }

  test("a sign-in the calendar still refuses says so", async ({ page, stack, request }) => {
    await broken(page, stack, request);
    await request.post("/__fixture/calendar-check?answer=refused");
    await nextSignIn(request, "google", { address: "dana@gmail.example" });
    await row(page).getByRole("button", { name: "Reconnect", exact: true }).click();
    await expect(page.getByRole("status").filter({ hasText: "Calendar not working yet" }).filter({ hasText: "dana@gmail.example" })).toBeVisible();
    await expect(row(page).getByText("Calendar: Needs reconnect", { exact: true })).toBeVisible();
  });

  test("a calendar that cannot be checked is not called broken or checked", async ({ page, stack, request }) => {
    await broken(page, stack, request);
    await request.post("/__fixture/calendar-check?answer=unavailable");
    await nextSignIn(request, "google", { address: "dana@gmail.example" });
    await row(page).getByRole("button", { name: "Reconnect", exact: true }).click();
    await expect(page.getByText("The calendar could not be checked just now.", { exact: false })).toBeVisible();
    await expect(row(page).getByText("Calendar: Needs reconnect", { exact: true })).toHaveCount(0);
  });
});

test("connecting a Microsoft work account stores it", async ({ page, stack, request }) => {
  test.skip(!stack.microsoft, "Microsoft is off in this deployment");
  await stack.signIn();
  await nextSignIn(request, "microsoft", { address: "fresh@contoso.example" });
  await openAccounts(page);

  await connectWith(page, /Microsoft/);
  await expect(page.getByRole("status").filter({ hasText: "fresh@contoso.example" }).filter({ hasText: "Sending is off." })).toBeVisible();
  expect(await stored(page.request, "fresh@contoso.example")).toBeTruthy();
});

for (const c of [
  { name: "an account with no Gmail connects its calendar", address: "pat@nogmail.example", says: "You are all set. This account has no Gmail." },
  { name: "unticking mail connects the calendar alone", address: "cal.only@example.com", without: "gmail", says: "You are all set. Mail is not connected." },
]) {
  test(c.name, async ({ page, stack, request }) => {
    await stack.signIn();
    await nextSignIn(request, "google", c);
    await openAccounts(page);
    await connectWith(page, /Google/);

    await expect(page.getByRole("status").filter({ hasText: "Calendar connected" }).filter({ hasText: c.address }).filter({ hasText: c.says })).toBeVisible();
    await expect(page.getByRole("listitem").filter({ hasText: c.address }).getByText("Email: Not connected", { exact: true })).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    await page.emulateMedia({ colorScheme: "dark" });
    await page.screenshot({ path: test.info().outputPath("connected.png") });
    const { accounts } = (await (await page.request.get("/connect/api/accounts")).json()) as { accounts: { address: string; services: string[] }[] };
    expect(accounts.find((x) => x.address === c.address)?.services).toEqual(["calendar"]);
  });
}
