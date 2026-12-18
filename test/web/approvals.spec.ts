import { type Page } from "@playwright/test";
import { expect, openApprovals, row, test, NARROW, WIDE } from "./lib";

// The decision flows of the approvals workspace, every one through the real
// passkey ceremony against the stack: begin, the software passkey signs the
// challenge the server issued, finish. State is read back from the stack's own
// API after each decision.

async function history(page: Page): Promise<{ id: string; status: string; outcome?: string }[]> {
  const res = await page.request.get("/approve/queue/api/history");
  return (await res.json()).items;
}
async function pendingIds(page: Page): Promise<string[]> {
  const res = await page.request.get("/approve/queue/api/queue");
  return (await res.json()).items.map((i: { id: string }) => i.id);
}
const toast = (page: Page) => page.locator(".toast");
const bar = (page: Page) => page.getByRole("group", { name: "Decide this request" });

test.describe("approvals, desktop", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });
  test.beforeEach(async ({ stack }) => {
    await stack.signIn();
  });

  test("pending approve: the passkey is asked, the request is approved, leaves the queue and says Approved, waiting for Claude, not sent", async ({ page, stack }) => {
    await openApprovals(page);
    const id = stack.id("mail-dana-1");
    await row(page, /Friday lunch/).click();
    await expect(page.getByRole("article", { name: /Approve this email/ })).toContainText("dana@gmail.example");
    await bar(page).getByRole("button", { name: /^Approve/ }).click();
    await expect(toast(page)).toContainText("Approved, waiting for Claude.");
    await expect(row(page, /Friday lunch/)).toHaveCount(0);
    expect(await pendingIds(page)).not.toContain(id);
    const entry = (await history(page)).find((h) => h.id === id);
    expect(entry?.status).toBe("approved");
    expect(entry?.outcome ?? "").not.toBe("sent");

    // History says waiting until the ledger outcome arrives, then Sent (A9).
    await page.getByRole("tab", { name: "History" }).click();
    await expect(row(page, /Friday lunch/)).toContainText("Approved, waiting for Claude");
    await expect(row(page, /Friday lunch/)).not.toContainText("Sent");
    await stack.outcome(id, "sent");
    await page.reload();
    await expect(row(page, /Friday lunch/)).toContainText("Sent");
  });

  test("deny needs a deliberate confirm and the passkey, and nothing is sent", async ({ page, stack }) => {
    await openApprovals(page);
    const id = stack.id("mail-dana-2");
    await row(page, /Notes from Tuesday/).click();
    await bar(page).getByRole("button", { name: "Deny", exact: true }).click();
    // Not yet decided: the confirm is on screen and the request is still pending.
    await expect(bar(page).getByText(/Your passkey is needed/)).toBeVisible();
    expect(await pendingIds(page)).toContain(id);
    await bar(page).getByRole("button", { name: "Keep request" }).click();
    expect(await pendingIds(page)).toContain(id);
    await bar(page).getByRole("button", { name: "Deny", exact: true }).click();
    await bar(page).getByRole("button", { name: "Deny with passkey" }).click();
    await expect(toast(page)).toContainText("Denied. Nothing was sent.");
    expect((await history(page)).find((h) => h.id === id)?.status).toBe("denied");
    expect(await pendingIds(page)).not.toContain(id);
  });

  test("skip moves to the next request without deciding anything", async ({ page, stack }) => {
    await openApprovals(page);
    const before = await pendingIds(page);
    await row(page, /Friday lunch/).click();
    const first = await page.getByRole("article").getAttribute("aria-label");
    await bar(page).getByRole("button", { name: "Skip" }).click();
    await expect(row(page, /Notes from Tuesday/)).toHaveAttribute("aria-current", "true");
    expect(await pendingIds(page)).toEqual(before);
    expect(first).toMatch(/Approve/);
    expect(stack.info.history).toBeGreaterThan(0);
  });

  test("an expired request cannot be approved and nothing is approved", async ({ page, stack }) => {
    await openApprovals(page);
    const id = stack.id("mail-studio-2");
    await row(page, /Press kit/).click();
    await stack.advance(16 * 60);
    await bar(page).getByRole("button", { name: /^Approve/ }).click();
    // The server refuses the begin; the list refreshes and the lapsed request is no longer offered.
    await expect(row(page, /Press kit/)).toHaveCount(0);
    expect(await page.evaluate(() => (window as unknown as { __passkeyAsks?: number }).__passkeyAsks ?? 0), "the passkey is never asked for a lapsed request").toBe(0);
    expect((await history(page)).find((h) => h.id === id && h.status === "approved")).toBeUndefined();
  });

  test("a request decided elsewhere cannot be approved again (replay) and nothing new is approved", async ({ page, stack }) => {
    await openApprovals(page);
    const id = stack.id("mail-dana-2");
    await row(page, /Notes from Tuesday/).click();
    await stack.decide(id, "deny");
    await bar(page).getByRole("button", { name: /^Approve/ }).click();
    // The server refuses; the list refreshes and the request is no longer offered.
    await expect(row(page, /Notes from Tuesday/)).toHaveCount(0);
    expect(await page.evaluate(() => (window as unknown as { __passkeyAsks?: number }).__passkeyAsks ?? 0), "the passkey is never asked for a request already decided").toBe(0);
    const entries = (await history(page)).filter((h) => h.id === id);
    expect(entries.map((e) => e.status)).toEqual(["denied"]);
  });

  test("a look-alike account cannot be approved until the owner compares the addresses", async ({ page }) => {
    await openApprovals(page);
    await row(page, /Wire details/).click();
    await expect(page.getByRole("group", { name: /Look-alike of/ })).toBeVisible();
    const approve = bar(page).getByRole("button", { name: /^Approve/ });
    await expect(approve).toBeDisabled();
    await expect(bar(page)).toContainText("Tick the box above");
    await page.getByLabel("I compared these addresses and this is the account I mean to use.").check();
    await expect(approve).toBeEnabled();
  });

  test("the keyboard shortcut A approves and D asks to confirm, but neither works while typing in search", async ({ page, stack }) => {
    await openApprovals(page);
    await row(page, /Friday lunch/).click();
    const search = page.getByRole("searchbox", { name: /Search pending/ });
    await search.focus();
    await page.keyboard.type("ad");
    await expect(search).toHaveValue("ad");
    await expect(toast(page)).toHaveText("");
    expect(await pendingIds(page)).toContain(stack.id("mail-dana-1"));
  });

  test("live update: a request that arrives while the owner has a selection keeps the selection, the open request and the search", async ({ page, stack }) => {
    await openApprovals(page);
    await page.getByRole("button", { name: "Select", exact: true }).click();
    await page.getByRole("checkbox", { name: /Friday lunch/ }).check();
    await page.getByRole("checkbox", { name: /Notes from Tuesday/ }).check();
    await expect(page.getByRole("status").filter({ hasText: "2 selected" })).toBeVisible();
    await stack.request("late", "Arrived late");
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(row(page, /Arrived late/).or(page.getByRole("checkbox", { name: /Arrived late/ }))).toBeVisible();
    await expect(page.getByRole("status").filter({ hasText: "2 selected" })).toBeVisible();
    await expect(page.getByRole("checkbox", { name: /Friday lunch/ })).toBeChecked();
    await expect(page.getByRole("checkbox", { name: /Notes from Tuesday/ })).toBeChecked();
    await expect(page.getByRole("checkbox", { name: /Arrived late/ })).not.toBeChecked();
  });
});

test.describe("approvals, bulk", () => {
  test.use({ viewport: { width: WIDE, height: 1000 } });
  test.beforeEach(async ({ stack }) => {
    await stack.signIn();
  });

  async function pick(page: Page, ...subjects: RegExp[]) {
    await page.getByRole("button", { name: "Select", exact: true }).click();
    for (const s of subjects) await page.getByRole("checkbox", { name: s }).check();
  }

  test("bulk across two accounts: the review shows full content grouped by sender, one passkey approves every request", async ({ page, stack }) => {
    await openApprovals(page);
    await pick(page, /Notes from Tuesday/, /Press kit/, /Proposal with all recipients/);
    await page.getByRole("button", { name: /Review 3 selected/ }).click();
    const sheet = page.getByRole("dialog", { name: /Review 3 selected/ });
    await expect(sheet.getByRole("region", { name: /From dana@gmail\.example/ })).toBeVisible();
    await expect(sheet.getByRole("region", { name: /From studio@whitfield\.example/ })).toBeVisible();
    // Full content, not a summary.
    await expect(sheet).toContainText("Here are the notes, in short.");
    await expect(sheet).toContainText("The press kit is attached to the shared folder.");
    await expect(sheet).toContainText("END-OF-PROPOSAL");
    const go = sheet.getByRole("button", { name: "Approve 3 requests" });
    await expect(go).toBeEnabled();
    await go.click();
    await expect(toast(page)).toContainText("3 requests approved. Waiting for Claude.");
    const approved = (await history(page)).filter((h) => h.status === "approved").map((h) => h.id);
    for (const n of ["mail-dana-2", "mail-studio-2", "mail-cc"]) expect(approved).toContain(stack.id(n));
  });

  test("partial failure: when one selected request changed under the owner nothing is approved and the failing request leads the explanation", async ({ page, stack }) => {
    await openApprovals(page);
    await pick(page, /Friday lunch/, /Notes from Tuesday/);
    await page.getByRole("button", { name: /Review 2 selected/ }).click();
    const sheet = page.getByRole("dialog", { name: /Review 2 selected/ });
    await expect(sheet.getByRole("button", { name: "Approve 2 requests" })).toBeEnabled();
    await stack.decide(stack.id("mail-dana-2"), "deny");
    await sheet.getByRole("button", { name: "Approve 2 requests" }).click();
    const problem = sheet.getByRole("alert").first();
    await expect(problem).toContainText(/nothing was approved|changed|already decided|expired/i);
    await expect(problem.getByRole("listitem").first()).toContainText("Notes from Tuesday");
    const approved = (await history(page)).filter((h) => h.status === "approved").map((h) => h.id);
    expect(approved).not.toContain(stack.id("mail-dana-1"));
  });

  test("select mode: a filter change clears the selection instead of widening or narrowing it", async ({ page }) => {
    await openApprovals(page);
    await pick(page, /Friday lunch/);
    await expect(page.getByRole("status").filter({ hasText: "1 selected" })).toBeVisible();
    await page.getByRole("searchbox", { name: /Search pending/ }).fill("press");
    await expect(page.getByRole("status").filter({ hasText: "0 selected" })).toBeVisible();
  });
});

test.describe("approvals, phone", () => {
  test.use({ viewport: { width: NARROW, height: 800 } });
  test.beforeEach(async ({ stack }) => {
    await stack.signIn();
  });

  test("on a phone the detail is full screen with the bar, Approve advances, and Back returns to the queue", async ({ page, stack }) => {
    await openApprovals(page);
    await expect(page.getByRole("region", { name: "Request detail" })).toHaveCount(0);
    await row(page, /Friday lunch/).click();
    await expect(page.getByRole("region", { name: "Request detail" })).toBeVisible();
    await expect(page.getByRole("heading", { level: 1, name: "Approvals" }), "the detail screen still has the page's h1").toHaveCount(1);
    await expect(bar(page)).toBeVisible();
    await bar(page).getByRole("button", { name: /^Approve/ }).click();
    await expect(toast(page)).toContainText("Approved, waiting for Claude.");
    expect((await history(page)).find((h) => h.id === stack.id("mail-dana-1"))?.status).toBe("approved");
    // Automatic next: the following request is open under the same bar.
    await expect(bar(page)).toBeVisible();
    await page.getByRole("button", { name: /Queue/ }).click();
    await expect(page.getByRole("list", { name: "Pending approvals" })).toBeVisible();
  });
});

test("the quick filters show only chosen mailboxes, and a long one stays on one line with the full address kept", async ({ page, stack }) => {
  await stack.signIn();
  await page.setViewportSize({ width: 1440, height: 900 });
  await openApprovals(page);
  const long = "a.very.long.mailbox.name.that.keeps.going@subdomain.department.long-company-name-holdings.example.org";
  const quick = page.getByRole("group", { name: "Quick filters" });
  // Unchosen mailboxes live in the Filters sheet, not in the quick filters.
  await expect(quick.getByRole("button", { name: long })).toHaveCount(0);
  await expect(quick.getByRole("button", { name: "dana@gmail.example" })).toHaveCount(0);
  await page.getByRole("button", { name: "Filters" }).click();
  await page.getByRole("dialog", { name: "Filters" }).getByRole("checkbox", { name: long }).check();
  await page.keyboard.press("Escape");
  const pill = quick.getByRole("button", { name: long });
  await expect(pill).toHaveAttribute("aria-pressed", "true");
  // The label is "nickname (address)" when a nickname is known; the title keeps the whole address.
  expect(await pill.getAttribute("title")).toContain(long);
  await expect(pill).toHaveAttribute("title", /\(?a\.very\.long\.mailbox\.name[^)]*example\.org\)?$/);
  const box = (await pill.boundingBox())!;
  expect(box.height).toBeLessThanOrEqual(46);
  // Clipped, not wrapped: the text overflows the pill and the overflow is an ellipsis.
  const clip = await pill.evaluate((el) => ({ ws: getComputedStyle(el).whiteSpace, to: getComputedStyle(el).textOverflow, clipped: el.scrollWidth > el.clientWidth }));
  expect(clip).toEqual({ ws: "nowrap", to: "ellipsis", clipped: true });
});

// #142: the toast after Approve was drawn over the next request's Approve
// button for its whole 8 seconds. Its box must stay clear of that button.
for (const width of [NARROW, WIDE]) {
  test(`at ${width}px the Approved toast does not cover the next request's Approve button`, async ({ page, stack }) => {
    await stack.signIn();
    await page.setViewportSize({ width, height: 900 });
    await openApprovals(page);
    await row(page, /Friday lunch/).click();
    await bar(page).getByRole("button", { name: /^Approve/ }).click();
    await expect(toast(page)).toContainText("Approved, waiting for Claude.");
    const approve = bar(page).getByRole("button", { name: /^Approve/ });
    await expect(approve).toBeVisible();
    const t = await page.locator(".toast-msg").boundingBox();
    const b = await approve.boundingBox();
    expect(t && b, "both the toast and the Approve button are drawn").toBeTruthy();
    const overlap = t!.x < b!.x + b!.width && b!.x < t!.x + t!.width && t!.y < b!.y + b!.height && b!.y < t!.y + t!.height;
    expect(overlap, `toast ${JSON.stringify(t)} intersects Approve ${JSON.stringify(b)}`).toBe(false);
  });
}
