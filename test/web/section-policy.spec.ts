import type { Page } from "@playwright/test";
import { expect, openAccounts, openApprovals, test, WIDE } from "./lib";

// Accounts and Approvals are one shell under two policies: only Accounts lets a
// form be redirected to a provider. A document keeps the policy it was loaded
// with, so however the owner gets to a section, it must be under its own. The
// fixture's providers are on origins of their own, as real ones are. Each way
// starts in the other section, so a shell that kept one document would fail.
test.use({ viewport: { width: WIDE, height: 900 } });

const accountsShown = (page: Page) => expect(page.getByRole("list", { name: "Connected accounts" })).toBeVisible();
const approvalsShown = (page: Page) => expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible();

async function toAccounts(page: Page) {
  await page.getByRole("link", { name: "Accounts", exact: true }).click();
  await accountsShown(page);
}

async function toApprovals(page: Page) {
  await page.getByRole("link", { name: "Approvals", exact: true }).click();
  await approvalsShown(page);
}

async function pressContinue(page: Page, provider: RegExp) {
  await page.getByRole("button", { name: "Connect", exact: true }).click();
  await page.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: provider }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Continue" }).click();
}

const PROVIDERS = [
  { id: "google", name: /Google(?! calendar)/, address: "hop@example.com" },
  { id: "microsoft", name: /Microsoft/, address: "hop@contoso.example" },
];

const WAYS_TO_ACCOUNTS: Record<string, (page: Page) => Promise<void>> = {
  "the tab, from Approvals": async (page) => {
    await openApprovals(page);
    await toAccounts(page);
  },
  "the tabs, there and back": async (page) => {
    await openApprovals(page);
    await toAccounts(page);
    await toApprovals(page);
    await toAccounts(page);
  },
  "the back button": async (page) => {
    await openApprovals(page);
    await toAccounts(page);
    await toApprovals(page);
    await page.goBack();
    await accountsShown(page);
  },
  "the forward button": async (page) => {
    await openApprovals(page);
    await toAccounts(page);
    await page.goBack();
    await approvalsShown(page);
    await page.goForward();
    await accountsShown(page);
  },
};

for (const p of PROVIDERS) {
  for (const [way, go] of Object.entries(WAYS_TO_ACCOUNTS)) {
    test(`Continue reaches ${p.id} on Accounts reached by ${way}`, async ({ page, stack, request }) => {
      test.skip(p.id === "microsoft" && !stack.microsoft, "Microsoft is off in this deployment");
      await stack.signIn();
      expect((await request.post(`/__fixture/oauth/next?provider=${p.id}&address=${p.address}`)).ok()).toBe(true);
      await go(page);
      await pressContinue(page, p.name);
      await expect(page.getByRole("status").filter({ hasText: p.address }).filter({ hasText: /Mail (and calendar )?connected/ })).toBeVisible();
    });
  }
}

const WAYS_TO_APPROVALS: Record<string, (page: Page) => Promise<void>> = {
  "the tab, from Accounts": async (page) => {
    await openAccounts(page);
    await toApprovals(page);
  },
  "the back button": async (page) => {
    await openAccounts(page);
    await toApprovals(page);
    await toAccounts(page);
    await page.goBack();
    await approvalsShown(page);
  },
  "the forward button": async (page) => {
    await openAccounts(page);
    await toApprovals(page);
    await page.goBack();
    await accountsShown(page);
    await page.goForward();
    await approvalsShown(page);
  },
};

// submitTo sends a form to a provider's origin and returns the directive that
// refused it, or "" when nothing did.
async function submitTo(page: Page, url: string) {
  return page.evaluate(
    (action) =>
      new Promise<string>((done) => {
        document.addEventListener("securitypolicyviolation", (e) => done(e.effectiveDirective), { once: true });
        setTimeout(() => done(""), 2_000);
        const form = document.createElement("form");
        form.action = action;
        document.body.append(form);
        form.submit();
      }),
    url,
  );
}

for (const [way, go] of Object.entries(WAYS_TO_APPROVALS)) {
  test(`Approvals reached by ${way} still refuses a form to a provider`, async ({ page, stack }) => {
    await stack.signIn();
    // An origin Accounts does allow, so a refusal here is Approvals' own.
    const csp = (await page.request.get("/connect")).headers()["content-security-policy"] ?? "";
    const provider = /form-action [^;]*?(https:\/\/[^\s;]+)/.exec(csp)?.[1] ?? "";
    expect(provider, csp).not.toBe("");
    await go(page);
    expect(await submitTo(page, provider + "/")).toBe("form-action");
  });
}

test("a blocked move to the provider says so, and loading the page again recovers", async ({ page, stack, request }) => {
  await stack.signIn();
  await request.post("/__fixture/oauth/next?provider=google&address=hop@example.com");
  // Serve Accounts under the policy that blocks the hop.
  await page.route("**/connect", async (route) => {
    const response = await route.fetch();
    const headers = response.headers();
    headers["content-security-policy"] = (headers["content-security-policy"] ?? "").replace(/form-action [^;]*/, "form-action 'self'");
    await route.fulfill({ response, headers });
  });
  const alert = page.getByRole("alert").filter({ hasText: "Your browser blocked the move" });
  const again = alert.getByRole("link", { name: "Load the page again" });

  await openAccounts(page);
  await expect(alert).toHaveCount(0);
  await page.locator('[data-account="acct-reauth"]').getByRole("button", { name: /Reconnect/ }).click();
  await expect(again).toBeFocused();
  await again.click();
  await accountsShown(page);
  await expect(alert).toHaveCount(0);

  await pressContinue(page, /Google(?! calendar)/);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(again).toBeFocused();

  await page.unroute("**/connect");
  await again.click();
  await accountsShown(page);
  await pressContinue(page, /Google(?! calendar)/);
  await expect(page.getByRole("status").filter({ hasText: "hop@example.com" }).filter({ hasText: /Mail (and calendar )?connected/ })).toBeVisible();
});
