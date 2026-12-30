import { expect, openAccounts, test, WIDE, NARROW } from "./lib";

// The accounts workspace against a seeded stack, in every browser and for both
// provider sets. Nothing here is Google specific: labels, marks and states come
// from the catalog the API serves.
for (const [name, width] of [["desktop", WIDE], ["phone", NARROW]] as const) {
  test.describe(`accounts, ${name}`, () => {
    test.use({ viewport: { width, height: 900 } });

    test.beforeEach(async ({ stack }) => {
      await stack.signIn();
    });

    test(`${name}: an account expands in place to its capabilities and collapses again`, async ({ page }) => {
      await openAccounts(page);
      const toggle = page.getByRole("button", { name: /dana@gmail\.example/ });
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      const panel = page.getByRole("region", { name: "dana@gmail.example details" });
      await expect(panel).toBeVisible();
      await expect(panel.getByRole("heading", { name: "Send", level: 2 })).toBeVisible();
      await expect(panel.getByRole("button", { name: "Disconnect", exact: true })).toBeVisible();
      await toggle.click();
      await expect(panel).toBeHidden();
    });

    test(`${name}: chevrons share one column, and the space around each one expands its row`, async ({ page }) => {
      await openAccounts(page);
      const xs: number[] = [];
      for (const addr of ["bookings@whitfield.example", "dana@gmail.example"]) {
        const box = await page.locator("li.acct", { hasText: addr }).locator(".chevron").boundingBox();
        expect(box).toBeTruthy();
        xs.push(Math.round(box!.x));
      }
      // A row with Reconnect keeps its chevron in the same column as one without.
      expect(xs[0]).toBe(xs[1]);
      // A click 12px above the chevron, in the slot but off the icon, expands the row.
      const toggle = page.getByRole("button", { name: /dana@gmail\.example/ });
      const chev = (await page.locator("li.acct", { hasText: "dana@gmail.example" }).locator(".chevron").boundingBox())!;
      await page.mouse.click(chev.x + chev.width / 2, chev.y - 12);
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
    });

    test(`${name}: Reconnect never squeezes the address`, async ({ page }) => {
      await openAccounts(page);
      const row = page.locator("li.acct", { hasText: "bookings@whitfield.example" });
      const addr = await row.locator(".addr").boundingBox();
      const btn = await row.getByRole("button", { name: "Reconnect", exact: true }).boundingBox();
      expect(addr && btn).toBeTruthy();
      // The address stays on one line at both widths.
      expect(addr!.height).toBeLessThan(30);
      if (name === "phone") {
        // On a phone, Reconnect sits on its own line below the address.
        expect(btn!.y).toBeGreaterThanOrEqual(addr!.y + addr!.height);
      }
    });

    test(`${name}: a custom color applies and persists, and cancel stores nothing`, async ({ page }) => {
      const request = page.request;
      await openAccounts(page);
      await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
      const panel = page.getByRole("region", { name: "studio@whitfield.example details" });
      const plus = panel.getByRole("button", { name: "Custom color" });

      // Cancel: no request is made and focus returns to the + swatch.
      const writes: string[] = [];
      page.on("request", (r) => r.method() === "PATCH" && writes.push(r.url()));
      await plus.click();
      const dialog = page.getByRole("dialog", { name: "Custom color" });
      await expect(dialog.getByLabel("Hex color")).toBeFocused();
      await dialog.getByLabel("Hex color").fill("#112233");
      await dialog.getByRole("button", { name: "Cancel" }).click();
      await expect(dialog).toBeHidden();
      await expect(plus).toBeFocused();
      expect(writes).toEqual([]);
      const before = (await (await request.get("/connect/api/accounts")).json()).accounts.find((a: { id: string }) => a.id === "acct-custom");
      expect(before.color.hex).toBe("#3a6ea5");

      // Apply: stored, and still there after a reload.
      await plus.click();
      await dialog.getByLabel("Hex color").fill("#112233");
      await dialog.getByRole("button", { name: "Apply color" }).click();
      await expect(dialog).toBeHidden();
      await expect(plus).toBeFocused();
      await expect(panel.getByRole("radio", { name: "Custom #112233" })).toHaveAttribute("aria-checked", "true");
      await page.reload();
      await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
      await expect(page.getByRole("region", { name: "studio@whitfield.example details" }).getByRole("radio", { name: "Custom #112233" })).toBeVisible();
    });

    test(`${name}: the picker lists the providers, and a disabled one sends nothing`, async ({ page, stack }) => {
      await openAccounts(page);
      const requests: string[] = [];
      page.on("request", (r) => requests.push(`${r.method()} ${new URL(r.url()).pathname}`));
      await page.getByRole("button", { name: "Connect", exact: true }).click();
      const dialog = page.getByRole("dialog", { name: "Connect an account" });
      await expect(dialog).toBeVisible();
      await expect(dialog.getByRole("heading", { name: "Connect an account" })).toBeFocused();

      const google = dialog.getByRole("button", { name: /Google(?! calendar)/ });
      await expect(google).toBeEnabled();
      const proton = dialog.getByRole("button", { name: /Proton/ });
      await expect(proton).toHaveAttribute("aria-disabled", "true");
      await expect(proton).toContainText("Coming soon");
      const microsoft = dialog.getByRole("button", { name: /Microsoft/ });
      // The list is short: no disclaimer paragraph sits under any row.
      await expect(dialog.locator(".providers p")).toHaveCount(0);
      await expect(dialog.getByText(/Unverified app|403|Bridge/)).toHaveCount(0);
      const labels = await dialog.locator(".provider-sub").allTextContents();
      expect([...labels].sort((a, b) => Number(a === "Coming soon") - Number(b === "Coming soon"))).toEqual(labels);
      if (stack.microsoft) {
        await expect(microsoft).not.toHaveAttribute("aria-disabled", "true");
      } else {
        await expect(microsoft).toHaveAttribute("aria-disabled", "true");
        await expect(microsoft).toContainText("Coming soon");
      }

      requests.length = 0;
      await proton.click({ force: true });
      await page.waitForTimeout(300);
      expect(requests, "a Coming soon row must make no request").toEqual([]);
      await expect(dialog).toBeVisible();

      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      await expect(page.getByRole("button", { name: "Connect", exact: true })).toBeFocused();
    });
  });
}

test.describe("accounts: provider states", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });

  test("an account that needs reconnecting says so and offers Reconnect", async ({ page, stack }) => {
    await stack.signIn();
    await openAccounts(page);
    const row = page.locator('[data-account="acct-reauth"]');
    await expect(row.getByText("Needs reconnect", { exact: false }).first()).toBeVisible();
    await expect(row.getByRole("button", { name: /Reconnect/ })).toBeVisible();
  });

  test("Microsoft read-only send, admin consent and personal vs work tenant render only on a microsoft.enabled stack", async ({ page, stack }) => {
    await stack.signIn();
    await openAccounts(page);
    const ms = page.locator('[data-account="acct-ms-work"], [data-account="acct-ms-personal"]');
    if (!stack.microsoft) {
      await expect(ms).toHaveCount(0);
      return;
    }
    await expect(ms).toHaveCount(2);
    const work = page.locator('[data-account="acct-ms-work"]');
    await work.getByRole("button", { name: /pat@contoso\.example/ }).click();
    const wp = page.getByRole("region", { name: "pat@contoso.example details" });
    // ReadOnly send: the Send capability explains it cannot send.
    await expect(wp.locator('[data-state="read_only"]')).toHaveCount(1);
    await expect(wp.getByText(/read-only|read only/i).first()).toBeVisible();
    // Work or school tenant: the tenant kind is stated, with the admin consent help.
    await expect(wp.getByText(/work or school/i).first()).toBeVisible();
    await expect(wp.getByText(/admin/i).first()).toBeVisible();

    const personal = page.locator('[data-account="acct-ms-personal"]');
    await personal.getByRole("button", { name: /pat@outlook\.example/ }).click();
    const pp = page.getByRole("region", { name: "pat@outlook.example details" });
    await expect(pp.getByText(/personal/i).first()).toBeVisible();
  });
});

test.describe("accounts: SMTP and IMAP", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });

  async function openForm(page: import("@playwright/test").Page) {
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    await page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Other mail/ }).click();
    const dialog = page.getByRole("dialog", { name: "Connect Other mail (SMTP and IMAP)" });
    await expect(dialog).toBeVisible();
    return dialog;
  }

  async function fill(dialog: import("@playwright/test").Locator, stack: { info: { smtpimap?: { host: string; smtp_port: number; imap_port: number; users: Record<string, string> } } }, address: string, password?: string) {
    const m = stack.info.smtpimap!;
    await dialog.getByLabel("Mailbox address").fill(address);
    await dialog.getByLabel("SMTP server").fill(m.host);
    await dialog.getByLabel("SMTP port").fill(String(m.smtp_port));
    await dialog.getByLabel("IMAP server").fill(m.host);
    await dialog.getByLabel("IMAP port").fill(String(m.imap_port));
    await dialog.getByLabel("Password").fill(password ?? m.users[address]);
  }

  test("only a smtpimap deployment offers the Other mail row", async ({ page, stack }) => {
    test.skip(stack.smtpimap, "the smtpimap stack has its own cases");
    await stack.signIn();
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Other mail/ })).toHaveCount(0);
    // And the credential route does not exist.
    const csrf = ((await (await page.request.get("/connect/api/accounts")).json()) as { csrf: string }).csrf;
    const res = await page.request.post("/connect/smtpimap/connect", { form: { address: "alice@qa.test", csrf } });
    expect(res.status()).toBe(404);
  });

  test("@smtpimap a mailbox connects through the form and is listed", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    await expect(dialog.getByLabel("SMTP port")).toHaveValue("587");
    await expect(dialog.getByLabel("IMAP port")).toHaveValue("993");
    await expect(dialog.getByLabel("Password")).toHaveAttribute("type", "password");
    await expect(dialog.getByLabel("Password")).toHaveAttribute("autocomplete", "off");
    await expect(page.locator('[data-account="acct-smtpimap"]')).toHaveCount(1);

    await fill(dialog, stack, "bob@qa.test");
    await dialog.getByRole("button", { name: "Connect and verify" }).click();
    await expect(page.getByRole("status").filter({ hasText: "bob@qa.test" }).filter({ hasText: /Mail (and calendar )?connected/ })).toBeVisible();
    const bob = page.getByRole("list", { name: "Connected accounts" }).locator("li", { hasText: "bob@qa.test" });
    await expect(bob).toBeVisible();
    await bob.getByRole("button", { name: /bob@qa\.test/ }).click();
    const panel = page.getByRole("region", { name: "bob@qa.test details" });
    // No calendar over IMAP, and nothing in the page holds the password.
    await expect(panel.getByText("Calendar is not available for Other mail")).toBeVisible();
    expect(await page.content()).not.toContain(stack.info.smtpimap!.users["bob@qa.test"]);
    const api = await (await page.request.get("/connect/api/accounts")).text();
    expect(api).not.toContain(stack.info.smtpimap!.users["bob@qa.test"]);
  });

  test("@smtpimap the form names what is missing and posts nothing until it is right", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    const posts: string[] = [];
    page.on("request", (r) => r.method() === "POST" && posts.push(r.url()));
    await dialog.getByRole("button", { name: "Connect and verify" }).click();
    await expect(dialog.getByRole("alert")).toContainText("5 fields need attention.");
    await expect(dialog.getByLabel("Mailbox address")).toBeFocused();
    await expect(dialog.getByText("Enter the mailbox address, like name@example.com.")).toBeVisible();
    expect(posts).toEqual([]);
  });

  test("@smtpimap a wrong password stores nothing and says so", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    await fill(dialog, stack, "bob@qa.test", "not-bobs-password");
    await dialog.getByRole("button", { name: "Connect and verify" }).click();
    await expect(page.getByRole("heading", { name: "Could not log in" })).toBeVisible();
    await expect(page.getByText("The mail server refused the login name or password. Nothing was saved.")).toBeVisible();
    expect(await page.content()).not.toContain("not-bobs-password");
    await page.getByRole("link", { name: "Back to accounts" }).click();
    await expect(page.getByRole("list", { name: "Connected accounts" })).toBeVisible();
    await expect(page.locator("li", { hasText: "bob@qa.test" })).toHaveCount(0);
  });

  test("@smtpimap a mail server that is not allowed is refused before any connection", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    await fill(dialog, stack, "bob@qa.test");
    await dialog.getByLabel("SMTP server").fill("smtp.elsewhere.example");
    await dialog.getByRole("button", { name: "Connect and verify" }).click();
    await expect(page.getByRole("heading", { name: "Mail server not allowed" })).toBeVisible();
    await expect(page.getByText("smtp.elsewhere.example is not an allowed mail server")).toBeVisible();
  });
});

test.describe("accounts: Proton Mail through Bridge", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });

  async function openForm(page: import("@playwright/test").Page) {
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    await page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Proton/ }).click();
    const dialog = page.getByRole("dialog", { name: "Connect Proton Mail" });
    await expect(dialog).toBeVisible();
    return dialog;
  }

  test("with email.proton.enabled off the row is disabled and the route does not exist", async ({ page, stack }) => {
    test.skip(stack.proton, "the proton stack has its own cases");
    await stack.signIn();
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    const row = page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Proton/ });
    await expect(row).toHaveAttribute("aria-disabled", "true");
    await expect(row).toContainText("Coming soon");
    const csrf = ((await (await page.request.get("/connect/api/accounts")).json()) as { csrf: string }).csrf;
    const res = await page.request.post("/connect/proton/connect", { form: { username: "alice@qa.test", password: "x", csrf } });
    expect(res.status()).toBe(404);
  });

  test("@proton with the flag on the row is enabled and the form has no server fields", async ({ page, stack }) => {
    await stack.signIn();
    await openAccounts(page);
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    const row = page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Proton/ });
    await expect(row).not.toHaveAttribute("aria-disabled", "true");
    await expect(row).toContainText("Mail");
    await row.click();
    const dialog = page.getByRole("dialog", { name: "Connect Proton Mail" });
    await expect(dialog.getByLabel("Bridge username")).toBeVisible();
    await expect(dialog.getByLabel("Bridge password")).toHaveAttribute("type", "password");
    await expect(dialog.locator("input:not([type=hidden])")).toHaveCount(2);
    await expect(dialog.getByLabel(/server|port|host/i)).toHaveCount(0);
  });

  test("@proton the owner confirms the fingerprint, then the mailbox connects pinned", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    const login = "alice@qa.test";
    const password = stack.info.proton!.users[login];
    await dialog.getByLabel("Bridge username").fill(login);
    await dialog.getByLabel("Bridge password").fill(password);
    await dialog.getByRole("button", { name: "Continue" }).click();
    const fp = stack.info.proton!.fingerprint.toUpperCase().match(/.{2}/g)!.join(":");
    await expect(dialog.getByTestId("fingerprint")).toHaveText(fp);
    // Nothing is stored until the owner confirms.
    const before = (await (await page.request.get("/connect/api/accounts")).json()) as { accounts: { address: string }[] };
    expect(before.accounts.some((a) => a.address === login && a.address !== "")).toBe(false);
    await dialog.getByRole("button", { name: "Trust this Bridge and connect" }).click();
    await expect(page.getByRole("status").filter({ hasText: login }).filter({ hasText: /Mail (and calendar )?connected/ })).toBeVisible();
    const api = await (await page.request.get("/connect/api/accounts")).text();
    expect(api).not.toContain(password);
    expect(await page.content()).not.toContain(password);
  });

  test("@proton a wrong Bridge password stores nothing and says so", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    await dialog.getByLabel("Bridge username").fill("alice@qa.test");
    await dialog.getByLabel("Bridge password").fill("not-the-bridge-password");
    await dialog.getByRole("button", { name: "Continue" }).click();
    await dialog.getByRole("button", { name: "Trust this Bridge and connect" }).click();
    await expect(page.getByRole("heading", { name: "Could not log in" })).toBeVisible();
    await expect(page.getByText("Nothing was saved.")).toBeVisible();
    expect(await page.content()).not.toContain("not-the-bridge-password");
  });

  test("@proton a form with nothing in it names the fields and posts nothing", async ({ page, stack }) => {
    await stack.signIn();
    const dialog = await openForm(page);
    const posts: string[] = [];
    page.on("request", (r) => r.method() === "POST" && posts.push(r.url()));
    await dialog.getByRole("button", { name: "Continue" }).click();
    await expect(dialog.getByRole("alert")).toContainText("2 fields need attention.");
    await expect(dialog.getByLabel("Bridge username")).toBeFocused();
    expect(posts).toEqual([]);
  });
});

test.describe("accounts: disconnect and reconnect", () => {
  test.use({ viewport: { width: WIDE, height: 900 } });

  type Listed = { id: string; address: string; nickname: string; status: string };
  const list = async (page: import("@playwright/test").Page): Promise<Listed[]> =>
    (await (await page.request.get("/connect/api/accounts")).json()).accounts;

  test("a disconnected account leaves the list and a reconnect brings back the same account", async ({ page, stack }) => {
    await stack.signIn();
    await openAccounts(page);
    const before = (await list(page)).find((a) => a.id === "acct-custom")!;
    expect(before.address).toBe("studio@whitfield.example");

    await page.getByRole("button", { name: /studio@whitfield\.example/ }).click();
    const panel = page.getByRole("region", { name: "studio@whitfield.example details" });
    await panel.getByRole("button", { name: "Disconnect", exact: true }).click();
    await panel.getByLabel(/Type studio@whitfield\.example to confirm/).fill("studio@whitfield.example");
    await panel.getByRole("button", { name: "Disconnect account" }).click();

    // The page confirms in place; the account is gone from the API list and,
    // after a reload, from the page.
    await expect(page.getByText(/Disconnected/).first()).toBeVisible();
    expect((await list(page)).some((a) => a.id === "acct-custom")).toBe(false);
    await page.reload();
    await expect(page.locator('[data-account="acct-custom"]')).toHaveCount(0);

    // Reconnecting the same address restores the same id and nickname.
    const q = new URLSearchParams({ provider: "google", address: "studio@whitfield.example", deny: "false" });
    expect((await page.request.post(`/__fixture/oauth/next?${q}`)).ok()).toBe(true);
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    await page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Google(?! calendar)/ }).click();
    await page.getByRole("dialog", { name: "Connect Google" }).getByRole("button", { name: "Continue" }).click();
    await expect(page.locator('[data-account="acct-custom"]')).toHaveCount(1);
    const after = (await list(page)).find((a) => a.id === "acct-custom")!;
    expect(after.nickname).toBe(before.nickname);
    expect(after.status).toBe("ok");
  });
});
