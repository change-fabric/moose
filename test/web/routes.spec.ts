import { expect, test } from "./lib";

// Every route the product had before the redesign still answers: 200 where it
// served a page, a redirect where it sent the owner on, 401 with the sign-in
// where it needs one, 404 for what is gone.
test("every old route still answers as it did", async ({ page, stack }) => {
  const req = page.request;
  const get = async (path: string, want: number | number[], opts: { redirect?: RegExp } = {}) => {
    const res = await req.get(path, { maxRedirects: 0 });
    const wants = Array.isArray(want) ? want : [want];
    expect(wants, `${path} -> ${res.status()}`).toContain(res.status());
    if (opts.redirect) expect(res.headers()["location"] ?? "", path).toMatch(opts.redirect);
    return res;
  };
  const pending = stack.id("mail-dana-1");

  // Signed out.
  await get("/approve/queue", 401);
  await get("/approve/queue/history", 401);
  await get("/connect/google", 303, { redirect: /\/connect\/login/ });
  await get("/connect/login", 200);
  await get(`/approve/r/${pending}`, 200);
  await get("/approve/r/apr_does_not_exist", 404);
  await get("/approve/register/not-a-real-token", [400, 404, 410]);

  // Signed in.
  await stack.signIn();
  await get("/approve/queue", 200);
  await get("/approve/queue/history", 200);
  await get("/connect/google", 200);
  await get("/connect/api/accounts", 200);
  await get("/approve/queue/api/queue", 200);
  await get("/approve/queue/api/version", 200);
  await get(`/approve/r/${pending}`, 200);
  await get(`/approve/r/${pending}/state`, 200);

  // The hashed bundle the shell names is served, immutable.
  const shell = await (await get("/approve/queue", 200)).text();
  const assets = [...shell.matchAll(/(?:src|href)="(\/assets\/[^"]+)"/g)].map((m) => m[1] as string);
  expect(assets.length).toBeGreaterThan(1);
  for (const a of assets) {
    const res = await get(a, 200);
    expect(res.headers()["cache-control"], a).toContain("immutable");
  }
});

test("a request that expired and one that never existed each get their own page, with no way to approve", async ({ page, stack }) => {
  const id = stack.id("mail-dana-2");
  await stack.advance(16 * 60);
  await page.goto(`/approve/r/${id}`);
  await expect(page.getByText(/expired/i).first()).toBeVisible();
  await expect(page.getByRole("button", { name: /Approve/ })).toHaveCount(0);
  const missing = await page.goto("/approve/r/apr_does_not_exist");
  expect(missing?.status()).toBe(404);
  await expect(page.getByText(/not found|no longer exists|unknown/i).first()).toBeVisible();
  await expect(page.getByRole("button", { name: /Approve/ })).toHaveCount(0);
});

test("the standalone approval link approves the exact request with one passkey and stays on its page", async ({ page, stack }) => {
  const id = stack.id("mail-dana-1");
  await page.goto(`/approve/r/${id}`);
  await expect(page.getByText("dana@gmail.example").first()).toBeVisible();
  const url = page.url();
  await page.locator("#approve").click();
  await expect(page.getByText("Approved. It sends on its own; you do not need to return to your chat.")).toBeVisible({ timeout: 10_000 });
  expect(page.url()).toBe(url);
  await stack.signIn();
  const history = (await (await page.request.get("/approve/queue/api/history")).json()).items as { id: string; status: string }[];
  expect(history.find((h) => h.id === id)?.status).toBe("approved");
});

test("the standalone approval keeps Approve and Deny on screen at the top and bottom of the page, on a phone", async ({ page, stack }) => {
  await page.setViewportSize({ width: 390, height: 640 });
  await page.goto(`/approve/r/${stack.id("mail-dana-1")}`);
  const approve = page.locator("#approve");
  const deny = page.locator("#deny");
  await expect(approve).toBeInViewport({ ratio: 1 });
  await expect(deny).toBeInViewport({ ratio: 1 });
  await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
  await expect(approve).toBeInViewport({ ratio: 1 });
  await expect(deny).toBeInViewport({ ratio: 1 });
});
