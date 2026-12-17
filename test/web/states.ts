import { type Page } from "@playwright/test";
import { expect, openAccounts, openApprovals, row, type Stack } from "./lib";

// The screens of the product, each reached the way an owner reaches it. The
// layout checks, the screenshot matrix and the axe run all walk this list.
export interface State {
  name: string;
  // reset picks the corpus; the default is the small one.
  corpus?: "small" | "large" | "empty";
  signedIn?: boolean;
  open(page: Page, stack: Stack): Promise<void>;
}

const wide = (page: Page) => (page.viewportSize()?.width ?? 0) >= 768;

export const STATES: State[] = [
  { name: "signin-queue", signedIn: false, open: async (p) => { await p.goto("/approve/queue"); await expect(p.getByRole("button", { name: "Sign in with passkey" })).toBeVisible(); } },
  { name: "signin-dashboard", signedIn: false, open: async (p) => { await p.goto("/connect/login"); await expect(p.getByRole("link", { name: "Sign in with passkey" })).toBeVisible(); } },
  { name: "signin-dashboard-qr", signedIn: false, open: async (p) => { await p.goto("/connect/login"); await p.getByRole("button", { name: "Show the code" }).click(); await expect(p.getByRole("img", { name: /QR code/ })).toBeVisible(); } },
  { name: "accounts", open: async (p) => { await openAccounts(p); } },
  {
    name: "accounts-expanded",
    open: async (p) => {
      await openAccounts(p);
      await p.getByRole("button", { name: /dana@gmail\.example/ }).click();
      await expect(p.getByRole("region", { name: "dana@gmail.example details" })).toBeVisible();
    },
  },
  {
    name: "accounts-attention",
    open: async (p) => {
      await openAccounts(p);
      await p.getByRole("button", { name: /bookings@whitfield\.example/ }).click();
      await expect(p.getByRole("region", { name: "bookings@whitfield.example details" })).toBeVisible();
    },
  },
  {
    name: "accounts-custom-colors",
    open: async (p) => {
      await openAccounts(p);
      await p.getByRole("button", { name: /light@whitfield\.example/ }).click();
      await expect(p.getByRole("region", { name: "light@whitfield.example details" })).toBeVisible();
    },
  },
  {
    name: "accounts-picker",
    open: async (p) => {
      await openAccounts(p);
      await p.getByRole("button", { name: "Connect", exact: true }).click();
      await expect(p.getByRole("dialog", { name: "Connect an account" })).toBeVisible();
    },
  },
  {
    name: "accounts-picker-step",
    open: async (p) => {
      await openAccounts(p);
      await p.getByRole("button", { name: "Connect", exact: true }).click();
      await p.getByRole("dialog", { name: "Connect an account" }).getByRole("button", { name: /Google(?! calendar)/ }).click();
      await expect(p.getByRole("dialog", { name: "Connect Google" })).toBeVisible();
      await p.getByRole("dialog").getByText("Full address check and what to expect").click();
    },
  },
  {
    name: "accounts-custom-color",
    open: async (p) => {
      await openAccounts(p);
      await p.getByRole("button", { name: /studio@whitfield\.example/ }).click();
      await p.getByRole("button", { name: "Custom color" }).click();
      await expect(p.getByRole("dialog", { name: "Custom color" })).toBeVisible();
    },
  },
  { name: "approvals-pending", open: async (p) => { await openApprovals(p); await expect(row(p, /Friday lunch/)).toBeVisible(); } },
  {
    name: "approvals-detail",
    open: async (p) => {
      await openApprovals(p);
      await row(p, /Proposal with all recipients/).click();
      await expect(p.getByRole("region", { name: "Request detail" })).toBeVisible();
    },
  },
  {
    name: "approvals-lookalike",
    open: async (p) => {
      await openApprovals(p);
      await row(p, /Wire details/).click();
      await expect(p.getByRole("group", { name: /Look-alike of/ })).toBeVisible();
    },
  },
  {
    name: "approvals-logo",
    open: async (p) => {
      await openApprovals(p);
      await row(p, /A long sender address/).click();
      await expect(p.getByRole("img", { name: "Account logo" })).toBeVisible();
    },
  },
  {
    name: "approvals-calendar",
    open: async (p) => {
      await openApprovals(p);
      await row(p, /Quarterly planning/).click();
      await expect(p.getByRole("region", { name: "Request detail" })).toContainText("Quarterly planning");
    },
  },
  {
    name: "approvals-filter-sheet",
    open: async (p) => {
      await openApprovals(p);
      await p.getByRole("button", { name: "Filters" }).click();
      await expect(p.getByRole("dialog", { name: "Filters" })).toBeVisible();
    },
  },
  {
    name: "approvals-select-mode",
    open: async (p) => {
      await openApprovals(p);
      await p.getByRole("button", { name: "Select", exact: true }).click();
      await p.getByRole("checkbox", { name: /Friday lunch/ }).check();
      await p.getByRole("checkbox", { name: /Press kit/ }).check();
    },
  },
  {
    name: "approvals-bulk-review",
    open: async (p) => {
      await openApprovals(p);
      await p.getByRole("button", { name: "Select", exact: true }).click();
      await p.getByRole("checkbox", { name: /Friday lunch/ }).check();
      await p.getByRole("checkbox", { name: /Press kit/ }).check();
      await p.getByRole("button", { name: /Review 2 selected/ }).click();
      await expect(p.getByRole("dialog", { name: /Review 2 selected/ })).toContainText("Content shown in full");
    },
  },
  {
    name: "approvals-history",
    open: async (p) => {
      await openApprovals(p, "/approve/queue/history");
      await expect(p.getByRole("status").filter({ hasText: /Search covers all/ })).toBeVisible();
    },
  },
  {
    name: "approvals-history-detail",
    open: async (p) => {
      await openApprovals(p, "/approve/queue/history");
      await expect(p.getByRole("status").filter({ hasText: /Search covers all/ })).toBeVisible();
      await row(p, /Budget approval/).click();
      await expect(p.getByRole("region", { name: "Request detail" })).toContainText("Budget approval");
    },
  },
  {
    name: "approvals-empty",
    corpus: "empty",
    open: async (p) => {
      await openApprovals(p);
      await expect(p.getByRole("heading", { name: "No pending approvals" })).toBeVisible();
    },
  },
  {
    name: "approval-standalone",
    signedIn: false,
    open: async (p, s) => {
      await p.goto(`/approve/r/${s.id("mail-dana-1")}`);
      await expect(p.locator("#approve")).toBeVisible();
    },
  },
  {
    name: "approval-standalone-logo",
    signedIn: false,
    open: async (p, s) => {
      await p.goto(`/approve/r/${s.id("mail-long")}`);
      await expect(p.getByRole("img", { name: "Account logo" })).toBeVisible();
    },
  },
  {
    name: "approval-expired",
    signedIn: false,
    open: async (p, s) => {
      await s.advance(16 * 60);
      await p.goto(`/approve/r/${s.id("mail-dana-2")}`);
      await expect(p.getByText(/expired/i).first()).toBeVisible();
    },
  },
  {
    name: "approval-not-found",
    signedIn: false,
    open: async (p) => {
      await p.goto("/approve/r/apr_does_not_exist");
      await expect(p.getByText(/not found|no longer exists|unknown/i).first()).toBeVisible();
    },
  },
  {
    name: "register-invalid",
    signedIn: false,
    open: async (p) => {
      await p.goto("/approve/register/bogus");
      await expect(p.getByText(/not valid/i).first()).toBeVisible();
    },
  },
];

export { wide };
