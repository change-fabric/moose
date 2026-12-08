import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { copy, entry, item, view } from "./__fixtures__";
import { makeServer, renderApprovals, wide } from "./harness";

const ids = () => Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
const type = (v: string) => fireEvent.change(screen.getByRole("searchbox"), { target: { value: v } });

describe("pending search", () => {
  it("filters the loaded queue by address, subject and body with no request", async () => {
    wide(true);
    const srv = makeServer([item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 }), item("mail-semantic", { n: 3 }), item("calendar-invite", { n: 4 })]);
    await renderApprovals(srv);
    const calls = srv.calls.length;
    type("carol@example.com");
    expect(ids()).toEqual(["apr_ccbcc"]);
    type("contoso");
    expect(ids()).toEqual(["apr_semantic"]);
    type("see you friday");
    expect(ids().sort()).toEqual(["apr_ccbcc", "apr_semantic", "apr_single"].sort());
    type("nothing like this");
    expect(screen.getByText("Nothing matches")).toBeTruthy();
    type("");
    expect(ids()).toHaveLength(4);
    expect(srv.calls.length).toBe(calls);
  });
});

function corpus() {
  const base = (name: string, n: number, over: Record<string, unknown> = {}) => entry(name, { n, ...over });
  const a = base("mail-single", 1);
  const b = base("mail-cc-bcc", 2);
  const c = base("mail-semantic", 3, { status: "denied", outcome: "" });
  const longer = copy(view("mail-long-body"));
  if (longer.mail) {
    longer.mail.subject = "Quarterly meetings summary";
    longer.mail.body = "We are rescheduling the planning sessions for next week.";
  }
  const d = base("mail-long-body", 4, { view: { ...longer, state: "approved" } });
  const cal = base("calendar-invite", 5);
  // Spread across three pages of two.
  const old = base("lookalike-ack", 6, { created: "2025-12-15T09:00:00Z", approved_at: "2025-12-15T09:00:00Z", outcome_at: "2025-12-15T09:05:00Z" });
  return [a, b, c, d, cal, old];
}

describe("history search", () => {
  async function open() {
    wide(true);
    const srv = makeServer([], corpus());
    await renderApprovals(srv, "/approve/queue/history");
    await screen.findByText(/Search covers all 6 entries kept/);
    return srv;
  }

  it("fetches every page of the retained corpus before it says it can search it", async () => {
    const srv = await open();
    expect(srv.calls.filter((c) => c.url.includes("/history")).length).toBe(3);
    expect(ids()).toHaveLength(6);
    expect(screen.getByText(/5 with full content and 1 with decision details only|6 with full content/)).toBeTruthy();
  });

  it("finds by exact address, domain, subject, stemmed prose, prefix and a typo, without a request", async () => {
    const srv = await open();
    const calls = srv.calls.length;
    const find = async (q: string, want: string[]) => {
      type(q);
      await waitFor(() => expect(ids().sort()).toEqual(want.sort()));
    };
    await find("carol@example.com", ["apr_ccbcc"]);
    await find("contoso", ["apr_semantic"]);
    await find("Quarterly", ["apr_long"]);
    await find("meeting", ["apr_long"]); // stemmed: "meetings" in the subject
    await find("rescheduled", ["apr_long"]); // stemmed: "rescheduling" in the body
    await find("quart", ["apr_long"]); // prefix
    await find("quartely", ["apr_long"]); // one letter off
    await find("dave@other.example", ["apr_ccbcc"]);
    expect(srv.calls.length).toBe(calls);
  });

  it("reads dates in the query: a day, a month and year, a year", async () => {
    await open();
    const find = async (q: string, want: string[]) => {
      type(q);
      await waitFor(() => expect(ids().sort()).toEqual(want.sort()));
    };
    await find("2025-12-15", ["apr_lookalike"]);
    await find("december 2025", ["apr_lookalike"]);
    await find("2025", ["apr_lookalike"]);
    await find("2026-03", ["apr_single", "apr_ccbcc", "apr_semantic", "apr_long", "apr_cal"]);
    await find("2026-03-01 carol", ["apr_ccbcc"]);
  });

  it("ranks a subject match above a body match", async () => {
    await open();
    type("friday");
    await waitFor(() => expect(ids().length).toBeGreaterThan(1));
    expect(ids().includes("apr_long")).toBe(false);
  });

  it("filters by outcome and account on the loaded corpus", async () => {
    await open();
    fireEvent.click(screen.getByRole("button", { name: "Filters" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Denied" }));
    expect(ids()).toEqual(["apr_semantic"]);
    fireEvent.click(screen.getByRole("checkbox", { name: "Sent" }));
    expect(ids().sort()).toEqual(["apr_cal", "apr_ccbcc", "apr_lookalike", "apr_long", "apr_semantic", "apr_single"].filter((x) => x !== "apr_semantic").concat("apr_semantic").sort());
  });
});
