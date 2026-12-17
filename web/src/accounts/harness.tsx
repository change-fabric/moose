import { render, screen } from "@testing-library/react";
import { vi } from "vitest";
import { Accounts } from "./Accounts";
import type { AccountsResponse } from "./types";

export interface Call {
  method: string;
  url: string;
  csrf: string | null;
  body: unknown;
}

type Reply = { status?: number; body: unknown };
export type Routes = Record<string, (call: Call) => Reply>;

// installFetch answers GET /connect/api/accounts with fix and anything else
// from routes, keyed "METHOD /connect/api/accounts/ID/OP" with the id given as
// ":id". An unrouted request fails the test.
export function installFetch(fix: AccountsResponse, routes: Routes = {}) {
  const calls: Call[] = [];
  const f = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const headers = new Headers(init?.headers);
    const call: Call = { method, url, csrf: headers.get("X-CSRF-Token"), body: init?.body instanceof Blob ? init.body : init?.body ? JSON.parse(String(init.body)) : undefined };
    calls.push(call);
    let reply: Reply | undefined;
    if (method === "GET" && url.startsWith("/connect/api/accounts")) reply = { body: fix };
    else reply = routes[`${method} ${url.replace(/\/accounts\/[^/]+\//, "/accounts/:id/")}`]?.(call);
    if (!reply) throw new Error(`unrouted request ${method} ${url}`);
    return new Response(JSON.stringify(reply.body), { status: reply.status ?? 200, headers: { "Content-Type": "application/json" } });
  });
  vi.stubGlobal("fetch", f);
  return { calls, fetch: f, writes: () => calls.filter((c) => c.method !== "GET") };
}

export async function renderAccounts(fix: AccountsResponse, routes: Routes = {}, search = "") {
  window.history.replaceState(null, "", "/connect/google" + search);
  const api = installFetch(fix, routes);
  const view = render(<Accounts />);
  await screen.findByRole("list", { name: "Connected accounts" });
  return { ...api, ...view };
}

// The elements Tab visits, in document order.
export function tabStops(root: ParentNode): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>("a[href], button, input, select, textarea, [tabindex]")).filter(
    (el) => !(el as HTMLButtonElement).disabled && el.getAttribute("tabindex") !== "-1" && el.getAttribute("type") !== "hidden" && !el.closest("[hidden]"),
  );
}
