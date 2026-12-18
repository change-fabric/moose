import { type Page } from "@playwright/test";
import { expect, openApprovals, row, test, WIDE } from "./lib";

// A batch is decided as one request (#217): the queue lists only the batch,
// and the owner can leave messages out before the one passkey approval. The
// server signs the final list, denies what was left out and approves the rest.

test.use({ viewport: { width: WIDE, height: 900 } });

const detail = (page: Page) => page.getByRole("region", { name: "Request detail" });
const include = (page: Page, n: number) =>
  detail(page).getByRole("group", { name: `Message ${n} of 2` }).getByRole("checkbox", { name: "Include this message" });
const approve = (page: Page) => page.getByRole("group", { name: "Decide this request" }).getByRole("button", { name: /^Approve/ });

async function statuses(page: Page): Promise<Record<string, string>> {
  const res = await page.request.get("/approve/queue/api/history");
  return Object.fromEntries((await res.json()).items.map((h: { id: string; status: string }) => [h.id, h.status]));
}

test.describe("a batch in the queue", () => {
  test.beforeEach(async ({ stack }) => {
    await stack.signIn();
  });

  test("lists only the batch; a message left out with the keyboard is denied and the rest approved with one passkey", async ({ page, stack }) => {
    const b = await stack.batch("leave-out", ["Batch first", "Batch second"]);
    await openApprovals(page);
    await expect(row(page, /2 emails/)).toHaveCount(1);
    await expect(row(page, /Batch first|Batch second/)).toHaveCount(0);
    await row(page, /2 emails/).click();

    await expect(include(page, 1)).toBeChecked();
    await expect(approve(page)).toHaveText(/ 2 emails$/);
    await include(page, 2).focus();
    await page.keyboard.press("Space");
    await expect(include(page, 2)).not.toBeChecked();
    await expect(detail(page).getByRole("status")).toHaveText("1 of 2 messages will be sent.");
    await expect(approve(page)).toHaveText(/ 1 email$/);

    await page.keyboard.press("a");
    await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");
    await expect(row(page, /2 emails/)).toHaveCount(0);
    const st = await statuses(page);
    expect([st[b.id], st[b.items[0] ?? ""], st[b.items[1] ?? ""]]).toEqual(["approved", "approved", "denied"]);
  });

  test("holds Approve while every message is left out, and starts no approval", async ({ page, stack }) => {
    const b = await stack.batch("none-kept", ["Batch first", "Batch second"]);
    // The server would refuse an empty batch too, so the check is that the
    // client never asks: no begin request goes out.
    const begins: string[] = [];
    page.on("request", (r) => {
      if (r.method() === "POST" && /\/approve\/r\/[^/]+\/begin$/.test(new URL(r.url()).pathname)) begins.push(r.url());
    });
    await openApprovals(page);
    await row(page, /2 emails/).click();
    await include(page, 1).uncheck();
    await include(page, 2).uncheck();
    await expect(approve(page)).toBeDisabled();
    await expect(detail(page).getByText("A batch needs at least one message. Deny it instead.")).toBeVisible();
    await page.keyboard.press("a");
    await page.waitForLoadState("networkidle");
    expect(begins).toEqual([]);
    const pending = (await (await page.request.get("/approve/queue/api/queue")).json()).items.map((i: { id: string }) => i.id);
    expect(pending).toContain(b.id);
  });
});
