import { expect, NARROW, openAccounts, openApprovals, row, setScheme, test, WIDE } from "./lib";

// A 4x4 red PNG.
const PNG = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAQAAAAECAIAAAAmkwkpAAAAEElEQVR4nGM4ISICRwzEcQCRgw8BHmM0FAAAAABJRU5ErkJggg==", "base64");
const ADDRESS = "studio@whitfield.example";

for (const [name, width] of [["desktop", WIDE], ["phone", NARROW]] as const) {
  test.describe(`account logo, ${name}`, () => {
    test.use({ viewport: { width, height: 900 } });

    test(`${name}: set it on Accounts, see it beside the From address, remove it`, async ({ page, stack }) => {
      const blocked: string[] = [];
      page.on("console", (m) => /Content.Security.Policy/i.test(m.text()) && blocked.push(m.text()));
      await stack.signIn();
      await openAccounts(page);
      const toggle = page.getByRole("button", { name: new RegExp(ADDRESS) });
      await toggle.click();
      const panel = page.getByRole("region", { name: `${ADDRESS} details` });

      // The button opens the browser's file chooser.
      const chooser = page.waitForEvent("filechooser");
      await panel.getByRole("button", { name: "Add logo" }).click();
      await (await chooser).setFiles({ name: "logo.png", mimeType: "image/png", buffer: PNG });
      await expect(panel.getByRole("status")).toHaveText("Logo saved.");
      const mark = toggle.getByRole("img", { name: "Account logo" });
      // It really loaded, and it is the server's drawing, not the 4x4 file.
      await expect.poll(() => mark.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(128);
      await page.reload();
      await expect(mark).toBeVisible();

      // A request made now carries it; the address stays the larger thing.
      const id = await stack.request("logo", "Wearing a logo", "studio");
      await openApprovals(page);
      await row(page, /Wearing a logo/).click();
      const from = page.getByRole("group", { name: new RegExp(`Sending account: .*${ADDRESS}`) });
      const logo = from.getByRole("img", { name: "Account logo" });
      await expect.poll(() => logo.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(128);
      const addr = from.locator(".from-addr");
      await expect(addr).toHaveText(ADDRESS);
      const [l, a] = [await logo.boundingBox(), await addr.boundingBox()];
      expect(l!.width).toBe(32);
      expect(a!.width * a!.height).toBeGreaterThan(3 * l!.width * l!.height);

      // The link from chat opens signed out, and shows it too.
      const cookies = await page.context().cookies();
      await page.context().clearCookies();
      await page.goto(`/approve/r/${id}`);
      const banner = page.getByRole("region", { name: new RegExp(ADDRESS) });
      const linked = banner.getByRole("img", { name: "Account logo" });
      await expect(linked).toBeVisible();
      expect(await linked.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(128);
      await expect(banner.locator(".monogram span")).toBeHidden();
      const [ll, la] = [await linked.boundingBox(), await banner.locator(".addr").boundingBox()];
      expect(ll!.width).toBe(width === NARROW ? 32 : 40);
      expect(la!.width * la!.height).toBeGreaterThan(3 * ll!.width * ll!.height);
      await page.context().addCookies(cookies);

      // Removed: Accounts and the open request both go back to the color.
      await openAccounts(page);
      await toggle.click();
      await panel.getByRole("button", { name: "Remove logo" }).click();
      await expect(panel.getByRole("status")).toHaveText("Logo removed.");
      await expect(panel.getByRole("button", { name: "Add logo" })).toBeFocused();
      await expect(mark).toHaveCount(0);
      await openApprovals(page);
      await row(page, /Wearing a logo/).click();
      await expect(addr).toHaveText(ADDRESS);
      await expect(from.locator(".swatch-id")).toHaveText("S");
      await expect(logo).toHaveCount(0);
      await page.context().clearCookies();
      await page.goto(`/approve/r/${id}`);
      await expect(banner.locator(".monogram span")).toBeVisible();
      await expect(linked).toHaveCount(0);
      expect(blocked, "the page policy allows the logo").toEqual([]);
    });
  });
}

test("an SVG is refused with the reason, and nothing is stored", async ({ page, stack }) => {
  await stack.signIn();
  await openAccounts(page);
  await page.getByRole("button", { name: new RegExp(ADDRESS) }).click();
  const panel = page.getByRole("region", { name: `${ADDRESS} details` });
  await panel.locator('input[type="file"]').setInputFiles({ name: "logo.svg", mimeType: "image/svg+xml", buffer: Buffer.from('<svg xmlns="http://www.w3.org/2000/svg"/>') });
  await expect(panel.getByRole("alert")).toContainText("Choose a PNG, JPEG or WebP image.");
  const { accounts } = await (await page.request.get("/connect/api/accounts")).json();
  expect(accounts.find((a: { id: string }) => a.id === "acct-custom").logo).toBeUndefined();
});

// The stored logo is opaque, so its ink reads the same in both modes: pale ink
// sits on near-black and dark ink on white.
test("pale and dark logos both keep contrast in light and dark", async ({ page, stack }) => {
  await stack.signIn();
  for (const scheme of ["light", "dark"] as const) {
    await setScheme(page, scheme);
    await openAccounts(page);
    for (const who of ["light@whitfield.example", "ink@whitfield.example"]) {
      const img = page.getByRole("button", { name: new RegExp(`${who}`) }).getByRole("img", { name: "Account logo" });
      await expect(img).toBeVisible();
      await expect.poll(() => img.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(128);
      const ratio = await img.evaluate((i: HTMLImageElement) => {
        const c = document.createElement("canvas");
        c.width = c.height = 128;
        const g = c.getContext("2d")!;
        g.drawImage(i, 0, 0);
        const lum = (x: number, y: number) => {
          const [r, gr, b] = Array.from(g.getImageData(x, y, 1, 1).data).map((v) => ((v /= 255) <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)) as [number, number, number];
          return 0.2126 * r + 0.7152 * gr + 0.0722 * b;
        };
        const [plate, ink] = [lum(1, 1), lum(64, 22)]; // the corner, and the ring
        return (Math.max(plate, ink) + 0.05) / (Math.min(plate, ink) + 0.05);
      });
      expect(ratio, `${who} in ${scheme}`).toBeGreaterThan(3);
    }
  }
});
