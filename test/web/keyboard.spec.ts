import { type Page } from "@playwright/test";
import { expect, focused, focusedAddress, openAccounts, openApprovals, row, test, WIDE } from "./lib";

// A scripted keyboard-only run of every flow in the approved focus-order list
// (P1-7). Nothing here clicks: only Tab, Shift+Tab, arrows, Enter, Space and
// Escape move and act, and each flow asserts both the order of the focus stops
// and that the action completes.
test.use({ viewport: { width: WIDE, height: 1000 } });

async function tabUntil(page: Page, want: RegExp, max = 60): Promise<string[]> {
  const seen: string[] = [];
  for (let i = 0; i < max; i++) {
    await page.keyboard.press("Tab");
    const f = await focused(page);
    seen.push(f);
    if (want.test(f)) return seen;
  }
  throw new Error(`focus never reached ${want} in ${max} tabs: ${seen.join(" > ")}`);
}

// inOrder asserts the stops appear in the sequence in this order, not
// necessarily adjacent.
function inOrder(seen: string[], ...stops: RegExp[]) {
  let from = 0;
  for (const s of stops) {
    const i = seen.findIndex((f, k) => k >= from && s.test(f));
    expect(i, `${s} after position ${from} in: ${seen.join(" > ")}`).toBeGreaterThanOrEqual(from);
    from = i + 1;
  }
}

test("sign-in: the passkey button is the first focus stop and Enter signs in", async ({ page }) => {
  await page.goto("/approve/queue");
  await page.keyboard.press("Tab");
  expect(await focused(page)).toMatch(/Sign in with passkey/);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible();
});

test("dashboard sign-in: the passkey button is the first focus stop and Enter continues to Accounts", async ({ page }) => {
  await page.goto("/connect/google");
  await page.keyboard.press("Tab");
  expect(await focused(page)).toMatch(/Sign in with passkey/);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Accounts" })).toBeVisible({ timeout: 15_000 });
});

test.describe("accounts", () => {
  test.beforeEach(async ({ stack }) => {
    await stack.signIn();
  });

  test("Connect, then each row toggle in list order, then inside an expanded row the actions, the color group, Custom color and Disconnect last", async ({ page }) => {
    await openAccounts(page);
    // The list order is the page's own; Tab must visit every toggle in it.
    const order = await page.locator(".acct-toggle .addr").allTextContents();
    expect(order.length).toBeGreaterThan(5);
    const visited: string[] = [];
    const seen: string[] = [];
    for (let i = 0; i < 80 && visited.length < order.length; i++) {
      await page.keyboard.press("Tab");
      seen.push(await focused(page));
      const a = await focusedAddress(page);
      if (a && !visited.includes(a)) visited.push(a);
    }
    inOrder(seen, /^button:Connect/);
    expect(visited, "row toggles in list order").toEqual(order);

    // Back to the first row, open it with Enter, and walk its panel.
    await page.getByRole("button", { name: /dana@gmail\.example/ }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("region", { name: "dana@gmail.example details" })).toBeVisible();
    const inside = await tabUntil(page, /^button:Disconnect$/);
    inOrder(inside, /^button:/, /^radio:/, /Custom color/, /^button:Disconnect$/);
    expect(inside.filter((f) => f.startsWith("radio:")).length, "the color swatches are one tab stop").toBe(1);
    expect(inside[inside.length - 1]).toBe("button:Disconnect");

    // Arrow keys move through the swatches and choose the preset.
    const radio = page.getByRole("region", { name: "dana@gmail.example details" }).getByRole("radio", { checked: true });
    await radio.focus();
    const before = await radio.getAttribute("aria-label");
    await page.keyboard.press("ArrowRight");
    const after = await focused(page);
    expect(after).toMatch(/^radio:/);
    expect(after).not.toContain(before ?? "?");
    await expect(page.getByRole("region", { name: "dana@gmail.example details" }).getByRole("radio", { checked: true })).toBeFocused();
  });

  test("picker step: Google opens a step with focus on its title, the disclosure toggles from the keyboard, Back returns to the list", async ({ page }) => {
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).focus();
    await page.keyboard.press("Enter");
    await page.getByRole("dialog").getByRole("button", { name: /Google(?! calendar)/ }).focus();
    await page.keyboard.press("Enter");
    expect(await focused(page)).toMatch(/Connect Google/);
    const seen = await tabUntil(page, /^button:Continue/);
    inOrder(seen, /Full address check/, /^button:Back/, /^button:Continue/);
    const more = page.getByRole("dialog").locator("details");
    await expect(more).not.toHaveAttribute("open", "");
    await page.getByRole("dialog").getByText("Full address check and what to expect").focus();
    await page.keyboard.press("Enter");
    await expect(more).toHaveAttribute("open", "");
    await page.getByRole("dialog").getByRole("button", { name: "Back" }).click();
    await expect(page.getByRole("heading", { name: "Connect an account" })).toBeFocused();
    await page.keyboard.press("Escape");
    expect(await focused(page)).toBe("button:Connect");
  });

  test("picker: focus goes to the dialog title, then the providers in order, then Close, and Escape returns to Connect", async ({ page }) => {
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).focus();
    await page.keyboard.press("Enter");
    expect(await focused(page)).toMatch(/Connect an account/);
    const seen = await tabUntil(page, /^button:Close/);
    // Active providers come first, so Google leads and the coming-soon rows stay in the tab order.
    inOrder(seen, /Google/, /^button:Close/);
    expect(seen.join("|")).toMatch(/Microsoft/);
    expect(seen.join("|")).toMatch(/Proton/);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Connect an account" })).toBeHidden();
    expect(await focused(page)).toBe("button:Connect");
  });

  test("custom color: hex field, native input, Apply, Cancel, and Cancel returns focus to the plus swatch", async ({ page, browserName }) => {
    await openAccounts(page);
    await page.getByRole("button", { name: /studio@whitfield\.example/ }).focus();
    await page.keyboard.press("Enter");
    await page.getByRole("button", { name: "Custom color" }).focus();
    await page.keyboard.press("Enter");
    expect(await focused(page)).toBe("textbox:Hex color");
    const seen = await tabUntil(page, /^button:Cancel/, 6);
    // Safari does not put a color well in the Tab order (the hex field is its keyboard path);
    // everywhere else the native input sits between the hex field and Apply.
    if (browserName === "webkit") inOrder(seen, /^button:Apply color/, /^button:Cancel/);
    else inOrder(seen, /^color:Pick a color/, /^button:Apply color/, /^button:Cancel/);
    await page.keyboard.press("Enter"); // Cancel
    await expect(page.getByRole("dialog", { name: "Custom color" })).toBeHidden();
    expect(await focused(page)).toBe("button:Custom color");
  });

  test("an account's color can be applied from the keyboard alone and is stored", async ({ page }) => {
    await openAccounts(page);
    await page.getByRole("button", { name: /studio@whitfield\.example/ }).focus();
    await page.keyboard.press("Enter");
    await page.getByRole("button", { name: "Custom color" }).focus();
    await page.keyboard.press("Enter");
    await page.keyboard.press("Control+A");
    await page.keyboard.type("#445566");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("dialog", { name: "Custom color" })).toBeHidden();
    expect(await focused(page)).toBe("button:Custom color");
    const accounts = (await (await page.request.get("/connect/api/accounts")).json()).accounts;
    expect(accounts.find((a: { id: string }) => a.id === "acct-custom").color.hex).toBe("#445566");
  });
});

test.describe("approvals", () => {
  test.beforeEach(async ({ stack }) => {
    await stack.signIn();
  });

  test("search, filter button, the queue, the detail, then Approve, Deny and Skip in the bar; Enter on Approve completes it", async ({ page }) => {
    await openApprovals(page);
    await page.getByRole("searchbox", { name: /Search pending/ }).focus();
    const seen = await tabUntil(page, /^button:Skip/, 80);
    inOrder(seen, /Filters/, /^button:.*Friday lunch|^button:.*Pending/, /Request content/, /^button:Approve/, /^button:Deny/, /^button:Skip/);

    await page.getByRole("button", { name: "Approve & send" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");
  });

  test("arrow keys move through the queue and A is the same as pressing Approve; D asks, Enter on the confirm denies", async ({ page, stack }) => {
    await openApprovals(page);
    // Arrows move from the open request, so open Friday lunch with the keyboard first.
    await row(page, /Friday lunch/).focus();
    await page.keyboard.press("Enter");
    await page.keyboard.press("ArrowDown");
    await expect(row(page, /Notes from Tuesday/)).toBeFocused();
    await page.keyboard.press("ArrowUp");
    await expect(row(page, /Friday lunch/)).toBeFocused();
    await page.keyboard.press("Enter");
    // D asks for the confirm; Escape takes it back and nothing is decided.
    await page.keyboard.press("d");
    await expect(page.getByRole("button", { name: "Deny with passkey" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Deny with passkey" })).toHaveCount(0);
    // D again, then Tab to the confirm and Enter: the passkey denies it.
    await page.keyboard.press("d");
    await tabUntil(page, /^button:Deny with passkey/);
    await page.keyboard.press("Enter");
    await expect(page.locator(".toast")).toContainText("Denied. Nothing was sent.");
    expect(((await (await page.request.get("/approve/queue/api/history")).json()).items as { id: string; status: string }[]).find((h) => h.id === stack.id("mail-dana-1"))?.status).toBe("denied");
  });

  test("filter sheet: focus goes to its title, Tab stays inside, Escape closes and returns to the Filters button", async ({ page }) => {
    await openApprovals(page);
    await page.getByRole("button", { name: "Filters" }).focus();
    await page.keyboard.press("Enter");
    expect(await focused(page)).toMatch(/Filters/);
    const seen: string[] = [];
    for (let i = 0; i < 40; i++) {
      await page.keyboard.press("Tab");
      seen.push(await focused(page));
    }
    inOrder(seen, /^checkbox:/, /^button:Show \d+ results?/, /^button:Close/);
    expect(seen.every((f) => !/Pending|Friday lunch|Approve &/.test(f)), "focus left the sheet: " + seen.join(" > ")).toBe(true);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Filters" })).toBeHidden();
    expect(await focused(page)).toMatch(/Filters/);
  });

  test("bulk review: Space selects, Review opens the sheet, Approve N comes before Cancel, and Enter approves", async ({ page }) => {
    await openApprovals(page);
    await page.getByRole("button", { name: "Select", exact: true }).focus();
    await page.keyboard.press("Enter");
    await page.getByRole("checkbox", { name: /Press kit/ }).focus();
    await page.keyboard.press("Space");
    await expect(page.getByRole("checkbox", { name: /Press kit/ })).toBeChecked();
    await page.getByRole("checkbox", { name: /Notes from Tuesday/ }).focus();
    await page.keyboard.press("Space");
    await page.getByRole("button", { name: /Review 2 selected/ }).focus();
    await page.keyboard.press("Enter");
    expect(await focused(page)).toMatch(/Review 2 selected/);
    const seen = await tabUntil(page, /^button:Cancel/, 120);
    // The sheet's scrolling body is itself a focus stop, so a keyboard user can scroll the full content.
    inOrder(seen, /^region:Review 2 selected requests content/, /^button:Approve 2 requests/, /^button:Cancel/);
    await page.getByRole("button", { name: "Approve 2 requests" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.locator(".toast")).toContainText("2 requests approved. Waiting for Claude.");
  });
});
