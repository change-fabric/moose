import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { item } from "./__fixtures__";
import { makeServer, posts, renderApprovals, wide } from "./harness";

const row = (id: string) => document.querySelector(`li[data-id="${id}"]`) as HTMLElement;
const queue = () => [item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 }), item("mail-semantic", { n: 3 })];
const key = (k: string, target: Element = document.body, init: KeyboardEventInit = {}) => fireEvent.keyDown(target, { key: k, ...init });

describe("keyboard shortcuts", () => {
  it("do nothing while typing in a field", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv);
    const search = screen.getByRole("searchbox");
    search.focus();
    for (const k of ["a", "d", "s", "ArrowDown", "Enter", "?"]) key(k, search);
    expect(posts(srv, "/begin")).toHaveLength(0);
    expect(screen.queryByText(/Deny this request/)).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    // The open request did not move.
    expect(within(row("apr_semantic")).getByRole("button").getAttribute("aria-current")).toBe("true");
  });

  it("A starts the approve passkey flow, D asks before denying, S skips, arrows move", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv);
    key("ArrowDown");
    expect(within(row("apr_ccbcc")).getByRole("button").getAttribute("aria-current")).toBe("true");
    key("ArrowUp");
    key("s");
    expect(within(row("apr_ccbcc")).getByRole("button").getAttribute("aria-current")).toBe("true");
    key("d");
    expect(screen.getByText(/Deny this request\? Your passkey is needed/)).toBeTruthy();
    expect(posts(srv, "/begin")).toHaveLength(0);
    key("Escape");
    expect(screen.queryByText(/Deny this request/)).toBeNull();
    key("a");
    await screen.findByText("Approved, waiting for Claude.");
    expect((posts(srv, "/begin")[0]?.body as { action: string }).action).toBe("approve");
    expect(posts(srv, "/begin")[0]?.url).toBe("/approve/r/apr_ccbcc/begin");
  });

  it("stay off while a dialog is open", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv);
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    key("a", document.body);
    key("d", document.body);
    expect(posts(srv, "/begin")).toHaveLength(0);
    expect(screen.queryByText(/Deny this request/)).toBeNull();
  });

  it("can be switched off, and only act from the workspace or the page itself", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv);
    fireEvent.click(screen.getByRole("button", { name: "Keyboard shortcuts" }));
    const on = screen.getByRole("checkbox", { name: "Use single-key shortcuts" }) as HTMLInputElement;
    expect(on.checked).toBe(true);
    fireEvent.click(on);
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    key("d");
    expect(screen.queryByText(/Deny this request/)).toBeNull();
    expect(posts(srv, "/begin")).toHaveLength(0);
  });

  it("act only from the workspace or the page itself, not from unrelated controls", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    const outside = document.createElement("button");
    document.body.appendChild(outside);
    key("d", outside);
    expect(screen.queryByText(/Deny this request/)).toBeNull();
    outside.remove();
  });

  it("use Space and Ctrl or Cmd+A only in select mode", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    const before = fireEvent.keyDown(document.body, { key: "a", ctrlKey: true });
    expect(before).toBe(true); // not claimed: the browser keeps select-all
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    const claimed = fireEvent.keyDown(document.body, { key: "a", ctrlKey: true });
    expect(claimed).toBe(false);
    expect(screen.getByText("3 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    key("ArrowDown");
    key(" ");
    expect(screen.getByText("1 selected")).toBeTruthy();
    key(" ");
    expect(screen.getByText("0 selected")).toBeTruthy();
  });

  it("do not claim A, D or S in select mode, where they would decide nothing", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv);
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    key("a");
    key("d");
    expect(posts(srv, "/begin")).toHaveLength(0);
    expect(screen.queryByText(/Deny this request/)).toBeNull();
  });
});
