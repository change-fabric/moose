import { expect, test } from "./lib";

// An attachment fetched by part id: the text comes back, the link downloads the
// file as an opaque attachment, and once the 15 minute link has run out it
// refuses with a clear error instead of serving the bytes.
interface Fetched {
  part_id: string;
  status: string;
  text: string;
  url: string;
  size: number;
}

async function fetchPart(request: import("@playwright/test").APIRequestContext, partId: string, filename: string, content: string) {
  const res = await request.post("/__fixture/attachment", { data: { part_id: partId, filename, mime: "text/plain", content } });
  expect(res.ok()).toBe(true);
  return (await res.json()) as Fetched;
}

test("an attachment opens by its part id and the link downloads the file", async ({ page, request }) => {
  const nested = await fetchPart(request, "1.2.1", "../../q3 report.txt", "Q3 revenue 42");
  expect(nested.part_id).toBe("1.2.1");
  expect(nested.status).toBe("extracted");
  expect(nested.text).toContain("Q3 revenue");

  // A second part of the same message is its own file, not the first one again.
  const other = await fetchPart(request, "1.3", "notes.txt", "Second part");
  expect(other.url).not.toBe(nested.url);

  await page.goto("/__fixture/info");

  const [download] = await Promise.all([page.waitForEvent("download"), page.evaluate((u) => { window.location.href = u; }, nested.url)]);
  expect(download.suggestedFilename()).toBe("q3_report.txt");
  const body = await (await request.get(nested.url)).text();
  expect(body).toBe("Q3 revenue 42");
  const head = await request.get(other.url);
  expect(head.headers()["content-type"]).toBe("application/octet-stream");
  expect(head.headers()["content-disposition"]).toContain("attachment");
  expect(await head.text()).toBe("Second part");
});

test("an expired attachment link shows a clear error", async ({ page, request, stack }) => {
  const a = await fetchPart(request, "2.1", "invoice.txt", "Invoice 7");
  expect((await request.get(a.url)).ok()).toBe(true);
  await stack.advance(16 * 60);
  const res = await page.goto(a.url);
  expect(res?.status()).toBe(403);
  await expect(page.locator("body")).toContainText("Request has expired");
  await expect(page.locator("body")).not.toContainText("Invoice 7");
});
