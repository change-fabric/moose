import { render, screen } from "@testing-library/react";
import { vi } from "vitest";
import { Approvals } from "./Approvals";
import { T0 } from "./__fixtures__";
import type { HistoryEntry, QueueItem } from "./types";

export interface Call {
  method: string;
  url: string;
  csrf: string | null;
  body: unknown;
}

export interface Server {
  items: QueueItem[];
  history: HistoryEntry[];
  version: number;
  now: string;
  pageSize: number;
  calls: Call[];
  // answer overrides a route: "METHOD /path" with :id for the request id.
  routes: Record<string, (c: Call) => { status?: number; body: unknown }>;
  fail: boolean; // every request fails to connect
  gone: string[]; // ids the server knows but are no longer pending
}

export function makeServer(items: QueueItem[], history: HistoryEntry[] = []): Server {
  return { items, history, version: 1, now: new Date(T0 + 5 * 60000).toISOString(), pageSize: 2, calls: [], routes: {}, fail: false, gone: [] };
}

const Q = "/approve/queue/api/";

// install stubs fetch with a fake approver and navigator.credentials with a
// passkey that always answers.
export function install(srv: Server) {
  const f = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const headers = new Headers(init?.headers);
    const call: Call = { method, url, csrf: headers.get("X-CSRF-Token"), body: init?.body ? JSON.parse(String(init.body)) : undefined };
    srv.calls.push(call);
    if (srv.fail) throw new TypeError("network down");
    const key = `${method} ${url.replace(/\/approve\/r\/[^/]+\//, "/approve/r/:id/").split("?")[0]}`;
    const r = srv.routes[key]?.(call);
    const ok = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    if (r) return ok(r.body, r.status ?? 200);
    if (method === "GET" && (url === Q + "queue" || url.startsWith(Q + "queue?"))) {
      const sel = new URL(url, "https://x.test").searchParams.get("select");
      const selection = sel
        ? sel.split(",").slice(0, 25).map((id) => ({ id, status: srv.items.some((i) => i.id === id) ? "selected" : srv.gone.includes(id) ? "not_pending" : "unknown" }))
        : undefined;
      return ok({ version: srv.version, now: srv.now, csrf: "tok-1", max_bulk: 25, items: srv.items, selection });
    }
    if (method === "GET" && url === Q + "version") return ok({ version: srv.version });
    if (method === "GET" && url.startsWith(Q + "history")) {
      const at = Number(new URL(url, "https://x.test").searchParams.get("cursor") || 0);
      const next = at + srv.pageSize;
      return ok({ items: srv.history.slice(at, next), next_cursor: next < srv.history.length ? String(next) : "" });
    }
    if (method === "POST" && key === "POST /approve/r/:id/begin") return ok({ publicKey: { challenge: "AAAA", allowCredentials: [{ id: "AQID", type: "public-key" }] } });
    if (method === "POST" && key === "POST /approve/r/:id/finish") {
      const id = /\/approve\/r\/([^/]+)\//.exec(url)?.[1];
      const was = srv.calls.filter((c) => c.method === "POST" && c.url.endsWith("/begin") && c.url.includes(id ?? "?")).pop();
      srv.items = srv.items.filter((i) => i.id !== id);
      srv.version++;
      return ok({ status: (was?.body as { action?: string })?.action === "deny" ? "denied" : "approved" });
    }
    if (method === "POST" && url === "/approve/queue/signout") return ok({ ok: true });
    throw new Error(`unrouted request ${method} ${url}`);
  });
  vi.stubGlobal("fetch", f);
  const get = vi.fn(async () => ({
    id: "cred",
    rawId: new Uint8Array([1, 2, 3]).buffer,
    type: "public-key",
    authenticatorAttachment: "platform",
    response: { clientDataJSON: new Uint8Array([4]).buffer, authenticatorData: new Uint8Array([5]).buffer, signature: new Uint8Array([6]).buffer, userHandle: null },
    getClientExtensionResults: () => ({}),
  }));
  Object.defineProperty(navigator, "credentials", { value: { get }, configurable: true });
  return { passkey: get };
}

export function posts(srv: Server, suffix: string): Call[] {
  return srv.calls.filter((c) => c.method === "POST" && c.url.endsWith(suffix));
}

export async function renderApprovals(srv: Server, path = "/approve/queue") {
  window.history.replaceState(null, "", path);
  const api = install(srv);
  const view = render(<Approvals />);
  await screen.findByRole("list", { name: path.endsWith("history") ? "History" : "Pending approvals" }).catch(async () => {
    await screen.findByText(/No pending approvals|Nothing in history/);
  });
  return { ...api, ...view };
}

export function wide(on: boolean) {
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: on && q.includes("min-width"),
    media: q,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
}

// The elements Tab visits, in document order.
export function tabStops(root: ParentNode): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>("a[href], button, input, select, textarea, [tabindex]")).filter(
    (el) => !(el as HTMLButtonElement).disabled && el.getAttribute("tabindex") !== "-1" && el.getAttribute("type") !== "hidden" && !el.closest("[hidden]"),
  );
}
