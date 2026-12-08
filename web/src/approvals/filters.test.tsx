import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { entry, item } from "./__fixtures__";
import { makeServer, renderApprovals, tabStops, wide } from "./harness";

const ids = () => Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
const queue = () => [item("mail-single", { n: 1 }), item("mail-semantic", { n: 2 }), item("calendar-invite", { n: 3 }), item("enable-send", { n: 4 })];

describe("filter sheet", () => {
  it("applies OR within a facet and AND across facets, and counts at once without a request", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv);
    const calls = srv.calls.length;
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    const sheet = screen.getByRole("dialog", { name: "Filters" });
    expect(within(sheet).getByRole("button", { name: "Show 4 results" })).toBeTruthy();
    // Account is a full address, not a label like Work or Personal.
    fireEvent.click(within(sheet).getByRole("checkbox", { name: "alice@example.com" }));
    expect(within(sheet).getByRole("button", { name: "Show 2 results" })).toBeTruthy(); // mail-single and the invite
    fireEvent.click(within(sheet).getByRole("checkbox", { name: "alice@contoso.example" }));
    expect(within(sheet).getByRole("button", { name: "Show 3 results" })).toBeTruthy(); // OR within accounts
    fireEvent.click(within(sheet).getByRole("checkbox", { name: "Calendar" }));
    expect(within(sheet).getByRole("button", { name: "Show 1 result" })).toBeTruthy(); // AND with the type
    expect(ids()).toEqual(["apr_cal"]);
    expect(srv.calls.length).toBe(calls);
    fireEvent.click(within(sheet).getByRole("button", { name: "Clear all" }));
    expect(ids()).toHaveLength(4);
  });

  it("shows how many filters are active on the button, and Show results only dismisses", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Calendar" }));
    fireEvent.click(screen.getByRole("button", { name: "Show 1 result" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(ids()).toEqual(["apr_cal"]);
    expect(screen.getByRole("button", { name: "Filters, 1 active" })).toBeTruthy();
  });

  it("closes on Escape and returns focus to the button that opened it", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    const opener = screen.getByRole("button", { name: "Filters" });
    opener.focus();
    fireEvent.click(opener);
    const sheet = screen.getByRole("dialog", { name: "Filters" });
    expect(document.activeElement).toBe(within(sheet).getByRole("heading", { name: "Filters" }));
    fireEvent.keyDown(sheet, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(document.activeElement).toBe(opener);
  });

  it("tabs through facets, Clear all, Show N results, Close, and wraps inside the dialog", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    const sheet = screen.getByRole("dialog", { name: "Filters" });
    fireEvent.click(within(sheet).getByRole("checkbox", { name: "Calendar" })); // so Clear all is enabled
    const stops = tabStops(sheet);
    const names = stops.map((el) => el.textContent?.trim() || el.getAttribute("aria-label") || "");
    expect(names.slice(-3)).toEqual(["Clear all", "Show 1 result", "Close"]);
    expect(stops.slice(0, -3).every((el) => el instanceof HTMLInputElement && (el.type === "checkbox" || el.type === "radio"))).toBe(true);
    stops[stops.length - 1]?.focus();
    fireEvent.keyDown(stops[stops.length - 1] as HTMLElement, { key: "Tab" });
    expect(document.activeElement).toBe(stops[0]);
    fireEvent.keyDown(stops[0] as HTMLElement, { key: "Tab", shiftKey: true });
    expect(document.activeElement).toBe(stops[stops.length - 1]);
  });

  it("offers outcome and date facets on History and applies them to the loaded corpus", async () => {
    wide(true);
    const old = entry("mail-semantic", { n: 1, created: "2025-01-01T00:00:00Z", approved_at: "2025-01-01T00:00:00Z", outcome_at: "2025-01-01T00:00:00Z" });
    const srv = makeServer([], [entry("mail-single", { n: 2 }), entry("mail-cc-bcc", { n: 3, outcome: "failed" }), old]);
    await renderApprovals(srv, "/approve/queue/history");
    await screen.findByText(/Search covers all 3 entries kept/);
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    const sheet = screen.getByRole("dialog", { name: "Filters" });
    expect(within(sheet).getByRole("group", { name: "Outcome" })).toBeTruthy();
    fireEvent.click(within(sheet).getByRole("checkbox", { name: "Failed" }));
    expect(ids()).toEqual(["apr_ccbcc"]);
    fireEvent.click(within(sheet).getByRole("button", { name: "Clear all" }));
    fireEvent.click(within(sheet).getByRole("radio", { name: "Last 30 days" }));
    // The window is measured on the server's clock (March 2026), so the 2025 entry is out.
    expect(ids()).toEqual(["apr_ccbcc", "apr_single"]);
    fireEvent.click(within(sheet).getByRole("radio", { name: "Any time" }));
    expect(ids()).toHaveLength(3);
  });
});

describe("tabs", () => {
  it("switch Pending and History with the arrow keys and keep one tab stop", async () => {
    wide(true);
    await renderApprovals(makeServer(queue(), [entry("mail-single")]));
    const tabs = screen.getAllByRole("tab");
    expect(tabs.map((t) => t.getAttribute("tabindex"))).toEqual(["0", "-1"]);
    fireEvent.keyDown(tabs[0] as HTMLElement, { key: "ArrowRight" });
    expect(window.location.pathname).toBe("/approve/queue/history");
    expect(screen.getAllByRole("tab").map((t) => t.getAttribute("aria-selected"))).toEqual(["false", "true"]);
    await screen.findByText(/Search covers all 1 entries kept/);
    fireEvent.keyDown(screen.getAllByRole("tab")[1] as HTMLElement, { key: "ArrowLeft" });
    expect(window.location.pathname).toBe("/approve/queue");
  });
});

describe("errors never rely on color", () => {
  it("shows a failed history load as an alert with an icon, words and a Retry", async () => {
    wide(true);
    const srv = makeServer([], [entry("mail-single")]);
    srv.routes["GET /approve/queue/api/history"] = () => ({ status: 500, body: { error: "internal", message: "" } });
    await renderApprovals(srv, "/approve/queue/history");
    await waitFor(() => expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy());
    const line = screen.getByRole("button", { name: "Retry" }).parentElement as HTMLElement;
    expect(line.querySelector("svg")).toBeTruthy();
    expect(line.textContent).toMatch(/could not complete that/);
  });
});
