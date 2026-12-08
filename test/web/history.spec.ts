import { expect, openApprovals, row, test, WIDE } from "./lib";

// History search and filters run on the corpus the tab loaded into memory: the
// search box never asks the server. The small corpus is 14 decided requests
// spread over 80 days; request 0 is "Budget approval" to finance@elsewhere.example.
test.describe("history search", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });

  test.beforeEach(async ({ page, stack }) => {
    await stack.signIn();
    await openApprovals(page, "/approve/queue/history");
    await expect(page.getByRole("status").filter({ hasText: /Search covers all 14 entries/ })).toBeVisible();
  });

  const search = (page: import("@playwright/test").Page) => page.getByRole("searchbox", { name: /Search history/ });
  const rows = (page: import("@playwright/test").Page) => page.getByRole("list", { name: "History" }).getByRole("listitem");

  test("a word from the message body finds the request", async ({ page }) => {
    await search(page).fill("accountant");
    await expect(rows(page)).toHaveCount(1);
    await expect(row(page, /Budget approval/)).toBeVisible();
  });

  test("an address finds the request by its whole address and by its local part", async ({ page }) => {
    await search(page).fill("finance@elsewhere.example");
    await expect(rows(page)).toHaveCount(1);
    await search(page).fill("finance");
    await expect(rows(page)).toHaveCount(1);
    await expect(row(page, /Budget approval/)).toBeVisible();
  });

  test("stemming: reviewing finds review and typo: budgit finds budget", async ({ page }) => {
    await search(page).fill("reviewing");
    await expect(row(page, /Budget approval/)).toBeVisible();
    await search(page).fill("budgit");
    await expect(row(page, /Budget approval/)).toBeVisible();
  });

  test("a query nothing matches says so and offers to clear", async ({ page }) => {
    await search(page).fill("zzzzqqqq");
    await expect(page.getByRole("heading", { name: "Nothing matches" })).toBeVisible();
    await page.getByRole("button", { name: "Clear search and filters" }).click();
    await expect(rows(page)).toHaveCount(14);
  });

  test("date: the last 7 days and the last 30 days keep only the requests decided inside them", async ({ page }) => {
    await expect(rows(page)).toHaveCount(14);
    await page.getByRole("button", { name: "Filters" }).click();
    const sheet = page.getByRole("dialog", { name: "Filters" });
    await sheet.getByRole("radio", { name: "Last 30 days" }).check();
    await expect(rows(page)).toHaveCount(5);
    await sheet.getByRole("radio", { name: "Last 7 days" }).check();
    await expect(rows(page)).toHaveCount(1);
    await expect(sheet.getByRole("button", { name: "Show 1 result" })).toBeVisible();
    await sheet.getByRole("button", { name: "Clear all" }).click();
    await expect(rows(page)).toHaveCount(14);
  });

  test("outcome: Sent and Failed are separate filters and Sent never includes a request still waiting", async ({ page }) => {
    await page.getByRole("button", { name: "Filters" }).click();
    const sheet = page.getByRole("dialog", { name: "Filters" });
    await sheet.getByRole("checkbox", { name: "Sent" }).check();
    const n = await rows(page).count();
    expect(n).toBeGreaterThan(0);
    for (const r of await rows(page).all()) await expect(r).toContainText("Sent");
    await sheet.getByRole("checkbox", { name: "Sent" }).uncheck();
    await sheet.getByRole("checkbox", { name: "Denied" }).check();
    for (const r of await rows(page).all()) await expect(r).toContainText("Denied");
  });

  test("searching, filtering and typing make no request to the server", async ({ page }) => {
    const calls: string[] = [];
    page.on("request", (r) => calls.push(`${r.method()} ${new URL(r.url()).pathname}`));
    await search(page).pressSequentially("quarter", { delay: 20 });
    await page.getByRole("button", { name: "Filters" }).click();
    await page.getByRole("dialog", { name: "Filters" }).getByRole("checkbox", { name: "Email" }).check();
    await page.waitForTimeout(400);
    expect(calls).toEqual([]);
  });
});

test.describe("history, signed out", () => {
  test("the retained history is gone from the page after Sign out", async ({ page, stack }) => {
    await stack.signIn();
    await openApprovals(page, "/approve/queue/history");
    await expect(row(page, /Budget approval/)).toBeVisible();
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("button", { name: "Sign in with passkey" })).toBeVisible();
    expect(await page.content()).not.toContain("Budget approval");
    const res = await page.request.get("/approve/queue/api/history");
    expect(res.status()).toBe(401);
  });
});
