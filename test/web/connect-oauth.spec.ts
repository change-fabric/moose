import type { APIRequestContext, Page } from "@playwright/test";
import { expect, openAccounts, test, WIDE } from "./lib";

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
  await expect(page.getByText("Connected fresh@example.com. Sending is off", { exact: false })).toBeVisible();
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
  await expect(page.getByText("Reconnected bookings@whitfield.example.", { exact: false })).toBeVisible();
  await expect(page.locator('[data-account="acct-reauth"]').getByText("Needs reconnect", { exact: false })).toHaveCount(0);
});

test("connecting a Microsoft work account stores it", async ({ page, stack, request }) => {
  test.skip(!stack.microsoft, "Microsoft is off in this deployment");
  await stack.signIn();
  await nextSignIn(request, "microsoft", { address: "fresh@contoso.example" });
  await openAccounts(page);

  await connectWith(page, /Microsoft/);
  await expect(page.getByText("Connected fresh@contoso.example. Sending is off", { exact: false })).toBeVisible();
  expect(await stored(page.request, "fresh@contoso.example")).toBeTruthy();
});

for (const c of [
  { name: "an account with no Gmail connects its calendar", address: "pat@nogmail.example", says: "This account has no Gmail." },
  { name: "unticking mail connects the calendar alone", address: "cal.only@example.com", without: "gmail", says: "Mail was not allowed" },
]) {
  test(c.name, async ({ page, stack, request }) => {
    await stack.signIn();
    await nextSignIn(request, "google", c);
    await openAccounts(page);
    await connectWith(page, /Google/);

    await expect(page.getByText(`Connected the calendar for ${c.address}. ${c.says}`, { exact: false })).toBeVisible();
    const { accounts } = (await (await page.request.get("/connect/api/accounts")).json()) as { accounts: { address: string; services: string[] }[] };
    expect(accounts.find((x) => x.address === c.address)?.services).toEqual(["calendar"]);
  });
}
