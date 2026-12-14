import { describe, expect, it } from "vitest";
import { activeCount, applyFilters, canDecide, compactAge, historyRow, historyState, NO_FILTERS, type Row, TYPE_LABEL, typeOf, untilText } from "./model";
import { inSpans, splitDates, stem } from "./searchIndex";
import { merge } from "./useQueue";
import { entry, item, view } from "./__fixtures__";

describe("historyState (A9)", () => {
  const cases: [Record<string, string>, string, string][] = [
    [{ status: "approved", outcome: "sent" }, "sent", "Sent"],
    [{ status: "approved", outcome: "" }, "authorized", "Approved, waiting for Claude"],
    [{ status: "consumed", outcome: "" }, "authorized", "Approved and used"],
    [{ status: "approved", outcome: "executing" }, "executing", "Approved, sending in progress"],
    [{ status: "consumed", outcome: "failed" }, "failed", "Failed"],
    [{ status: "consumed", outcome: "uncertain" }, "uncertain", "Uncertain: check before retrying"],
    [{ status: "denied", outcome: "" }, "denied", "Denied"],
    [{ status: "expired", outcome: "" }, "expired", "Expired before it was decided"],
    [{ status: "approved", outcome: "expired" }, "expired", "Expired: the approval lapsed unused"],
  ];
  it.each(cases)("%j is %s", (e, key, label) => {
    const s = historyState(e as { status: string; outcome?: string });
    expect([s.key, s.label]).toEqual([key, label]);
  });

  it("says sent only for the sent outcome", () => {
    for (const status of ["pending", "approved", "consumed", "denied", "expired"]) {
      for (const outcome of ["", "executing", "failed", "uncertain", "expired"]) {
        expect(historyState({ status, outcome }).label.toLowerCase()).not.toMatch(/^sent|\bsent\b/);
      }
    }
  });
});

describe("kinds", () => {
  it("types every kind the server sends, and an unknown one falls to other", () => {
    expect(["email-send", "email-send-batch", "calendar-invite", "account-send-enable", "account-invite-enable", "contact-trust-batch", "new-kind"].map(typeOf)).toEqual([
      "mail", "mail", "calendar", "other", "other", "other", "other",
    ]);
  });
});

describe("filters", () => {
  const rows = [
    { id: "1", type: "mail", accountKey: "a@x", outcomeKey: "sent", stamp: new Date().toISOString(), created: "" },
    { id: "2", type: "calendar", accountKey: "b@x", outcomeKey: "failed", stamp: "2020-01-01T00:00:00Z", created: "" },
    { id: "3", type: "mail", accountKey: "b@x", outcomeKey: "sent", stamp: new Date().toISOString(), created: "" },
  ] as Row[];
  it("is OR within a facet and AND across facets", () => {
    const f = { ...NO_FILTERS, types: ["mail"], accounts: ["a@x", "b@x"] };
    expect(applyFilters(rows, f, false, Date.now()).map((r) => r.id)).toEqual(["1", "3"]);
    expect(applyFilters(rows, { ...f, accounts: ["b@x"] }, false, Date.now()).map((r) => r.id)).toEqual(["3"]);
  });
  it("applies outcome and date only to history", () => {
    const f = { ...NO_FILTERS, outcomes: ["sent"], range: "30d" as const };
    expect(applyFilters(rows, f, true, Date.now()).map((r) => r.id)).toEqual(["1", "3"]);
    expect(applyFilters(rows, f, false, Date.now())).toHaveLength(3);
    expect(activeCount(f, true)).toBe(2);
    expect(activeCount(f, false)).toBe(0);
  });
});

describe("time", () => {
  it("is compact and honest about expiry", () => {
    const now = Date.parse("2026-03-01T12:00:00Z");
    expect(compactAge("2026-03-01T11:59:50Z", now)).toBe("now");
    expect(compactAge("2026-03-01T11:30:00Z", now)).toBe("30m");
    expect(compactAge("2026-03-01T09:00:00Z", now)).toBe("3h");
    expect(compactAge("2026-02-27T12:00:00Z", now)).toBe("2d");
    expect(untilText("2026-03-01T13:00:00Z", now)).toBe("Expires in 1 h");
    expect(untilText("2026-03-01T11:00:00Z", now)).toBe("Expired");
  });

  it("will not decide a request that is not pending, expired, or gone", () => {
    const now = Date.parse("2026-03-01T12:00:00Z");
    expect(canDecide(view("mail-single"), now).ok).toBe(true);
    expect(canDecide(view("mail-single"), now + 3600_000).ok).toBe(false);
    for (const n of ["denied", "expired", "not-found", "preview-unavailable"]) expect(canDecide(view(n), now).ok, n).toBe(false);
  });
});

describe("search helpers", () => {
  it("stems prose lightly and leaves addresses and short words alone", () => {
    expect(["meetings", "rescheduling", "scheduled", "parties", "sessions"].map(stem)).toEqual(["meeting", "reschedul", "schedul", "party", "session"]);
    expect(stem("bob@elsewhere.example")).toBe("bob@elsewhere.example");
    expect(stem("see")).toBe("see");
    expect(stem("2026")).toBe("2026");
  });

  it("takes dates out of a query and leaves the words", () => {
    expect(splitDates("2026-03-01 carol")).toMatchObject({ rest: "carol", spans: [{}] });
    expect(splitDates("march 2026")).toMatchObject({ rest: "", spans: [{}] });
    expect(splitDates("march madness")).toMatchObject({ rest: "march madness", spans: [] });
    expect(splitDates("march")).toMatchObject({ rest: "", monthOnly: [2] });
    const { spans } = splitDates("2026-03");
    expect(inSpans(["2026-03-15T00:00:00Z"], spans, [])).toBe(true);
    expect(inSpans(["2026-04-01T00:00:00Z"], spans, [])).toBe(false);
  });
});

describe("merge", () => {
  it("keeps the identity of an unchanged item and holds new arrivals only when asked", () => {
    const a = item("mail-single", { n: 1 });
    const b = item("mail-cc-bcc", { n: 2 });
    const prev = [a];
    const same = { ...a };
    const held = merge(prev, [same, b], true, false);
    expect(held.items[0]).toBe(a);
    expect(held.waiting.map((i) => i.id)).toEqual(["apr_ccbcc"]);
    const shown = merge(prev, [same, b], false, false);
    expect(shown.items.map((i) => i.id)).toEqual(["apr_ccbcc", "apr_single"]);
    expect(merge([], [a, b], true, true).items).toHaveLength(2); // the first load is never held
  });
});

describe("history rows", () => {
  it("history titles are kind aware", () => {
    const kinds: [string, string][] = [
      ["account-send-enable", "Turn on sending"],
      ["contact-trust-batch", "Trust contacts"],
      ["calendar-invite", "Calendar invite"],
      ["account-invite-enable", "Turn on calendar invites"],
      ["email-send-batch", "Batch of emails"],
    ];
    for (const [kind, title] of kinds) {
      const r = historyRow({ ...entry("enable-send"), kind, view: undefined, account_id: "acct_1" });
      expect(r.title).toBe(title);
      expect(r.accountLabel).not.toBe("No account");
      expect(r.accountLabel).toContain("acct_1");
    }
  });

  it("labels the account by nickname then address", () => {
    const e = entry("enable-send");
    const from = e.view?.from;
    expect(from).toBeTruthy();
    const r = historyRow({ ...e, view: { ...e.view!, from: { ...from!, nickname: "work", address: "a@example.com" } } });
    expect(r.accountLabel).toBe("work (a@example.com)");
  });

  it("account settings chip label", () => {
    expect(TYPE_LABEL.other).toBe("Account settings");
  });
});

describe("account facets", () => {
  it("facets key by account id, so two accounts at one address stay apart", () => {
    const a = entry("enable-send");
    const mk = (id: string, nick: string) =>
      historyRow({ ...a, view: { ...a.view!, from: { ...a.view!.from!, account_id: id, nickname: nick, address: "pat@example.com" } } });
    const x = mk("acc_mail", "pat-proton");
    const y = mk("acc_cal", "pat-google");
    expect(x.accountKey).toBe("acc_mail");
    expect(y.accountKey).toBe("acc_cal");
    expect(x.accountLabel).toBe("pat-proton (pat@example.com)");
    expect(applyFilters([x, y], { ...NO_FILTERS, accounts: ["acc_cal"] }, true, Date.now()).map((r) => r.accountKey)).toEqual(["acc_cal"]);
  });
});
