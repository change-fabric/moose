import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, within } from "@testing-library/react";
import { item } from "./__fixtures__";
import { makeServer, posts, renderApprovals, wide } from "./harness";

const row = (id: string) => document.querySelector(`li[data-id="${id}"]`) as HTMLElement;
const rowButton = (id: string) => within(row(id)).getByRole("button");
const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const ids = () => Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
const versionCalls = (srv: ReturnType<typeof makeServer>) => srv.calls.filter((c) => c.url.endsWith("/version")).length;

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.spyOn(Math, "random").mockReturnValue(0.5);
  wide(true);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
});

describe("live updates", () => {
  it("merges a new arrival without moving focus, the open request, the search, the filters or the selection", async () => {
    const srv = makeServer([item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 })]);
    await renderApprovals(srv);
    const search = screen.getByRole("searchbox") as HTMLInputElement;
    fireEvent.change(search, { target: { value: "friday" } });
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    fireEvent.click(within(row("apr_single")).getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: "Done selecting" }));
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    fireEvent.click(within(row("apr_single")).getByRole("checkbox"));
    const box = within(row("apr_single")).getByRole("checkbox") as HTMLInputElement;
    box.focus();
    expect(screen.getByText("1 selected")).toBeTruthy();
    const openBefore = within(screen.getByRole("region", { name: "Request detail" })).getByRole("region", { name: "Request content" }).textContent;

    srv.items = [...srv.items, item("mail-semantic", { n: 9 })];
    srv.version = 2;
    await advance(16000);

    expect(ids()).toEqual(["apr_semantic", "apr_ccbcc", "apr_single"]);
    expect(document.activeElement).toBe(box);
    expect(search.value).toBe("friday");
    expect(screen.getByText("1 selected")).toBeTruthy();
    expect(box.checked).toBe(true);
    expect(within(screen.getByRole("region", { name: "Request detail" })).getByRole("region", { name: "Request content" }).textContent).toBe(openBefore);
  });

  it("holds an arrival while the list is scrolled and shows it only when asked", async () => {
    const srv = makeServer([item("mail-single", { n: 1 })]);
    await renderApprovals(srv);
    const list = screen.getByRole("list", { name: "Pending approvals" });
    Object.defineProperty(list, "scrollTop", { value: 120, configurable: true });
    srv.items = [...srv.items, item("mail-cc-bcc", { n: 5 })];
    srv.version = 2;
    await advance(16000);
    expect(ids()).toEqual(["apr_single"]);
    fireEvent.click(screen.getByRole("button", { name: "1 new request. Show" }));
    expect(ids()).toEqual(["apr_ccbcc", "apr_single"]);
  });

  it("counts a held batch as one new request, not one per message", async () => {
    const srv = makeServer([item("mail-cc-bcc", { n: 1 })]);
    await renderApprovals(srv);
    const list = screen.getByRole("list", { name: "Pending approvals" });
    Object.defineProperty(list, "scrollTop", { value: 120, configurable: true });
    const child = (id: string, n: number) => item("mail-single", { n, id, batch_child_of: "apr_batch" });
    srv.items = [...srv.items, child("apr_batch_one", 5), child("apr_batch_two", 6), item("batch", { n: 7 })];
    srv.version = 2;
    await advance(16000);
    fireEvent.click(screen.getByRole("button", { name: "1 new request. Show" }));
    expect(ids()).toEqual(["apr_batch", "apr_ccbcc"]);
  });

  it("drops a request decided elsewhere and says nothing else changed", async () => {
    const srv = makeServer([item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 })]);
    await renderApprovals(srv);
    rowButton("apr_single").focus();
    srv.items = srv.items.filter((i) => i.id !== "apr_ccbcc");
    srv.version = 2;
    await advance(16000);
    expect(ids()).toEqual(["apr_single"]);
    expect(document.activeElement).toBe(rowButton("apr_single"));
  });

  it("drops a selected request that changed and tells the owner", async () => {
    const srv = makeServer([item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 })]);
    await renderApprovals(srv);
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    fireEvent.click(within(row("apr_single")).getByRole("checkbox"));
    fireEvent.click(within(row("apr_ccbcc")).getByRole("checkbox"));
    expect(screen.getByText("2 selected")).toBeTruthy();
    srv.items = srv.items.map((i) => (i.id === "apr_single" ? { ...i, payload_sha256: "0".repeat(64) } : i));
    srv.version = 2;
    await advance(16000);
    expect(screen.getByText("1 selected")).toBeTruthy();
    expect(screen.getByText(/1 selected request changed or left the queue and was removed from your selection/)).toBeTruthy();
  });
});

describe("polling", () => {
  it("polls the version about every 15 seconds and fetches the queue only when it changed", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    const queues = () => srv.calls.filter((c) => c.url.endsWith("/queue")).length;
    expect([versionCalls(srv), queues()]).toEqual([0, 1]);
    await advance(14000);
    expect(versionCalls(srv)).toBe(0);
    await advance(2000);
    expect([versionCalls(srv), queues()]).toEqual([1, 1]);
    srv.version = 7;
    await advance(16000);
    expect([versionCalls(srv), queues()]).toEqual([2, 2]);
    expect(srv.calls.filter((c) => c.method !== "GET")).toHaveLength(0);
  });

  it("suspends while hidden and checks at once when the page is visible again", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await advance(120000);
    expect(versionCalls(srv)).toBe(0);
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await advance(10);
    expect(versionCalls(srv)).toBe(1);
  });

  it("refreshes when the window regains focus", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    window.dispatchEvent(new Event("focus"));
    await advance(10);
    expect(versionCalls(srv)).toBe(1);
  });

  it("backs off after errors, says updates are paused, and recovers by itself", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    srv.fail = true;
    await advance(16000);
    expect(screen.getByText(/Updates paused/)).toBeTruthy();
    const afterFirst = versionCalls(srv);
    await advance(20000); // the first retry waits longer than the base interval
    expect(versionCalls(srv)).toBeLessThanOrEqual(afterFirst + 1);
    srv.fail = false;
    await advance(120000);
    await advance(1000);
    expect(screen.queryByText(/Updates paused/)).toBeNull();
    expect(posts(srv, "/begin")).toHaveLength(0);
  });
});
