import { describe, expect, it } from "vitest";
import { fireEvent, screen, within } from "@testing-library/react";
import { item } from "./__fixtures__";
import { makeServer, renderApprovals, wide } from "./harness";

const row = (id: string) => document.querySelector(`li[data-id="${id}"]`) as HTMLElement;
const tick = (id: string) => fireEvent.click(within(row(id)).getByRole("checkbox"));
const queue = () => [item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 }), item("mail-semantic", { n: 3 }), item("calendar-invite", { n: 4 }), item("batch", { n: 5 })];

async function select() {
  wide(true);
  const r = await renderApprovals(makeServer(queue()));
  fireEvent.click(screen.getByRole("button", { name: "Select" }));
  return r;
}

describe("bulk selection", () => {
  it("is optional: a normal click opens the detail and selects nothing", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    // The open batch has its own Include boxes; the list has none.
    expect(within(screen.getByRole("list", { name: "Pending approvals" })).queryByRole("checkbox")).toBeNull();
    fireEvent.click(within(row("apr_single")).getByRole("button"));
    expect(screen.queryByText(/selected$/)).toBeNull();
  });

  it("clears when the search changes", async () => {
    await select();
    tick("apr_single");
    tick("apr_ccbcc");
    expect(screen.getByText("2 selected")).toBeTruthy();
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "Friday" } });
    expect(screen.getByText("0 selected")).toBeTruthy();
    expect((within(row("apr_single")).getByRole("checkbox") as HTMLInputElement).checked).toBe(false);
  });

  it("clears when a filter changes, from the pills and from the sheet", async () => {
    await select();
    tick("apr_single");
    expect(screen.getByText("1 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Calendar" }));
    expect(screen.getByText("0 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Calendar" }));
    tick("apr_single");
    expect(screen.getByText("1 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Email" }));
    expect(screen.getByText("0 selected")).toBeTruthy();
  });

  it("selects all of what is shown right now, and never a request that decides on its own", async () => {
    await select();
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "alice@example.com" } });
    // single, cc/bcc, calendar and the batch are shown; the batch cannot be bulk approved.
    expect(screen.getByRole("button", { name: "Select all 3 shown" })).toBeTruthy();
    expect((within(row("apr_batch")).getByRole("checkbox") as HTMLInputElement).disabled).toBe(true);
    expect(within(row("apr_batch")).getByText("Decide on its own")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Select all 3 shown" }));
    expect(screen.getByText("3 selected")).toBeTruthy();
    expect(row("apr_semantic")).toBeNull(); // not shown, so not selected
  });

  it("holds at most the server's cap", async () => {
    wide(true);
    const many = Array.from({ length: 27 }, (_, i) => ({ ...item("mail-single", { n: i }), id: `apr_m${i}` }));
    await renderApprovals(makeServer(many));
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    fireEvent.click(screen.getByRole("button", { name: "Select all 27 shown" }));
    expect(screen.getByText("25 selected")).toBeTruthy();
    expect(screen.getByText(/Selected the first 25 of 27/)).toBeTruthy();
  });

  it("Escape clears the selection, then leaves select mode", async () => {
    await select();
    tick("apr_single");
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.getByText("0 selected")).toBeTruthy();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByText("0 selected")).toBeNull();
  });

  it("offers one scope at a time: with a selection, the open request's Approve bar steps aside", async () => {
    await select();
    expect(screen.getByRole("group", { name: "Decide this request" })).toBeTruthy();
    tick("apr_single");
    tick("apr_ccbcc");
    expect(screen.queryByRole("group", { name: "Decide this request" })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Approve/ })).toBeNull();
    expect(screen.getByText(/2 selected\. Review them from the list/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Review 2 selected" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    expect(screen.getByRole("group", { name: "Decide this request" })).toBeTruthy();
  });
});
