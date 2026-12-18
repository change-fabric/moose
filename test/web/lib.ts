import { type APIRequestContext, type Page, test as base, expect } from "@playwright/test";

export const WIDTHS = [320, 390, 768, 1280, 1440, 2000] as const;
export const SCHEMES = ["light", "dark"] as const;
export const WIDE = 1280;
export const NARROW = 390;

export interface Info {
  providers: string;
  corpus: string;
  origin: string;
  commit: string;
  enroll_url?: string;
  pending: Record<string, string>;
  history: number;
  accounts: Record<string, string>;
  server_now: string;
  // The in-process mail server of a google,smtpimap stack.
  smtpimap?: { host: string; smtp_port: number; imap_port: number; users: Record<string, string> };
  // The fake Bridge of a google,proton stack: its certificate fingerprint and
  // the Bridge logins. Its host and ports are deployment config, not the form's.
  proton?: { fingerprint: string; users: Record<string, string> };
}

export interface Stack {
  providers: string;
  microsoft: boolean;
  smtpimap: boolean;
  proton: boolean;
  info: Info;
  reset(o?: { corpus?: "small" | "large" | "empty"; enrolled?: boolean }): Promise<Info>;
  signIn(): Promise<void>;
  advance(seconds: number): Promise<void>;
  decide(id: string, action: "approve" | "deny"): Promise<void>;
  outcome(id: string, state: string, o?: { seq?: number; trust?: Record<string, string> }): Promise<void>;
  request(key: string, subject: string, account?: string, to?: string[]): Promise<string>;
  // A batch from dana, one message per subject: its id and its messages' ids.
  batch(key: string, subjects: string[]): Promise<{ id: string; items: string[] }>;
  id(name: string): string;
}

// The software passkey stands in for navigator.credentials.get in every
// browser (WebKit has no virtual authenticator): the page's own script runs its
// real ceremony, and the stack's server verifies a real signature over the
// challenge it issued. The Chromium virtual-authenticator spec turns this off.
export const PASSKEY_STUB = `(() => {
  const u2b = (s) => { s = s.replace(/-/g, "+").replace(/_/g, "/"); while (s.length % 4) s += "="; const r = atob(s); const a = new Uint8Array(r.length); for (let i = 0; i < r.length; i++) a[i] = r.charCodeAt(i); return a.buffer; };
  const b2u = (b) => { let s = ""; for (const x of new Uint8Array(b)) s += String.fromCharCode(x); return btoa(s).replace(/\\+/g, "-").replace(/\\//g, "_").replace(/=+$/, ""); };
  // Playwright's Linux WebKit has no WebAuthn at all: no navigator.credentials
  // and no PublicKeyCredential. Give the page the surface it feature-detects.
  if (!navigator.credentials) Object.defineProperty(navigator, "credentials", { value: {}, configurable: true });
  if (!window.PublicKeyCredential) window.PublicKeyCredential = class PublicKeyCredential { static isUserVerifyingPlatformAuthenticatorAvailable() { return Promise.resolve(true); } };
  const creds = navigator.credentials;
  creds.get = async (opts) => {
    if (!opts || !opts.publicKey) throw new DOMException("unsupported", "NotSupportedError");
    const res = await fetch("/__fixture/webauthn", { method: "POST", body: JSON.stringify({ publicKey: { challenge: b2u(opts.publicKey.challenge) } }) });
    if (!res.ok) throw new DOMException("not allowed", "NotAllowedError");
    const j = await res.json();
    window.__passkeyAsks = (window.__passkeyAsks || 0) + 1;
    return {
      id: j.id, rawId: u2b(j.rawId), type: "public-key", authenticatorAttachment: "platform",
      response: { clientDataJSON: u2b(j.response.clientDataJSON), authenticatorData: u2b(j.response.authenticatorData), signature: u2b(j.response.signature), userHandle: null },
      getClientExtensionResults: () => ({}),
    };
  };
})();`;

async function post(req: APIRequestContext, path: string, body?: unknown) {
  const res = await req.post(path, body === undefined ? {} : { data: body });
  if (!res.ok()) throw new Error(`${path}: ${res.status()} ${await res.text()}`);
  return res;
}

export const test = base.extend<{ providers: string; stub: boolean; stack: Stack }>({
  providers: ["google", { option: true }],
  stub: [true, { option: true }],
  context: async ({ context, stub }, use) => {
    if (stub) await context.addInitScript(PASSKEY_STUB);
    await use(context);
  },
  stack: async ({ request, context, providers }, use) => {
    let info: Info;
    const stack: Stack = {
      providers,
      microsoft: providers.includes("microsoft"),
      smtpimap: providers.includes("smtpimap"),
      proton: providers.includes("proton"),
      get info() {
        return info;
      },
      async reset(o = {}) {
        const q = new URLSearchParams({ providers, corpus: o.corpus ?? "small", enrolled: String(o.enrolled ?? true) });
        info = (await (await post(request, `/__fixture/reset?${q}`)).json()) as Info;
        return info;
      },
      async signIn() {
        const res = await context.request.get("/__fixture/session");
        if (res.status() !== 204) throw new Error(`session: ${res.status()}`);
      },
      async advance(seconds) {
        await post(request, `/__fixture/advance?seconds=${seconds}`);
      },
      async decide(id, action) {
        await post(request, `/__fixture/decide?id=${encodeURIComponent(id)}&action=${action}`);
      },
      async outcome(id, state, o = {}) {
        const q = new URLSearchParams({ id, state, seq: String(o.seq ?? 1) });
        if (o.trust) q.set("trust", Object.entries(o.trust).map(([a, r]) => `${a}:${r}`).join(","));
        await post(request, `/__fixture/outcome?${q}`);
      },
      async request(key, subject, account = "dana", to) {
        const r = (await (await post(request, "/__fixture/request", { key, subject, account, to, body: `Body of ${subject}.` })).json()) as { request_id: string };
        return r.request_id;
      },
      async batch(key, subjects) {
        return (await (await post(request, "/__fixture/batch", { key, subjects })).json()) as { id: string; items: string[] };
      },
      id(name) {
        const v = info.pending[name];
        if (!v) throw new Error(`no pending request ${name} in ${Object.keys(info.pending).join(", ")}`);
        return v;
      },
    } as Stack;
    await stack.reset();
    await use(stack);
  },
});

export { expect };

export async function openApprovals(page: Page, path = "/approve/queue") {
  await page.goto(path);
  await expect(page.getByRole("tablist", { name: "Approvals" })).toBeVisible();
}

export async function openAccounts(page: Page) {
  await page.goto("/connect/google");
  await expect(page.getByRole("heading", { level: 1, name: "Accounts" })).toBeVisible();
  await expect(page.getByRole("list", { name: "Connected accounts" })).toBeVisible();
}

// A row of the pending or history list, by a word in its title.
export const row = (page: Page, text: string | RegExp) => page.getByRole("list", { name: /Pending approvals|History/ }).getByRole("button", { name: text });

export async function setScheme(page: Page, scheme: "light" | "dark") {
  await page.emulateMedia({ colorScheme: scheme });
}

// The element that has focus, as role:name for focus-order assertions. A
// field is named by its label, then its placeholder.
export async function focused(page: Page): Promise<string> {
  return page.evaluate(() => {
    const e = document.activeElement as HTMLElement | null;
    if (!e || e === document.body) return "body";
    const input = e as HTMLInputElement;
    const label = input.labels?.[0]?.textContent?.trim().replace(/\s+/g, " ");
    const name = e.getAttribute("aria-label") || label || input.placeholder || (e.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40) || e.tagName;
    const type = e.tagName === "INPUT" ? input.type : "";
    const role = e.getAttribute("role") || ({ checkbox: "checkbox", radio: "radio", search: "searchbox", text: "textbox", color: "color" } as Record<string, string>)[type] || (e.tagName === "A" ? "link" : e.tagName.toLowerCase());
    return `${role}:${name}`;
  });
}

// The address of the account row toggle that has focus, "" when focus is elsewhere.
export async function focusedAddress(page: Page): Promise<string> {
  return page.evaluate(() => (document.activeElement as HTMLElement | null)?.closest(".acct-head")?.querySelector(".acct-toggle .addr")?.textContent ?? "");
}
