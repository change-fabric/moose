import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { entry, item, view } from "./__fixtures__";
import { makeServer, posts, renderApprovals, tabStops, wide } from "./harness";

const requestedHint = "moose applies a trust change when the email is sent, unless you had blocked the address. No per-address result was recorded for this one.";

const row = (id: string) => document.querySelector(`li[data-id="${id}"]`) as HTMLElement;
const detail = () => screen.getByRole("region", { name: "Request detail" });

// Newest first: the one with the largest n is on top.
const queue = () => [item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 3 }), item("lookalike-ack", { n: 2 }), item("mail-semantic", { n: 4 })];

describe("pending queue", () => {
  it("lists newest first with each sender's full address, and opens the first in the split pane", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    const ids = Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
    expect(ids).toEqual(["apr_semantic", "apr_ccbcc", "apr_lookalike", "apr_single"]);
    expect(within(row("apr_semantic")).getByText("alice@contoso.example")).toBeTruthy();
    // The detail pane shows the first in view: the sender is the loudest element.
    expect(within(detail()).getByText("Sending from")).toBeTruthy();
    expect(within(detail()).getByRole("group", { name: /Sending account: Contoso/ })).toBeTruthy();
  });

  it("shows every recipient including Cc and Bcc, the subject and the whole body", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-cc-bcc")]));
    const d = detail();
    for (const t of ["Bob <bob@elsewhere.example>", "carol@example.com", "dave@other.example", "Friday"]) expect(within(d).getByText(t)).toBeTruthy();
    expect(within(d).getByLabelText("Message body").textContent).toBe(view("mail-cc-bcc").mail?.body);
  });

  it("renders message text as text, never as markup", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-script-body")]));
    const d = detail();
    expect(d.querySelector("script, b")).toBeNull();
    expect(within(d).getByText('<b>Invoice</b> & "terms"')).toBeTruthy();
  });

  it("states what a provider that rebuilds messages means, from the view alone", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-semantic")]));
    expect(within(detail()).getByText(/rebuilds a message when it sends it/)).toBeTruthy();
    expect(within(detail()).getByText("alice@contoso.example", { exact: false })).toBeTruthy();
  });

  it("renders every workspace fixture the server can send, with no inline style", async () => {
    wide(true);
    const names = ["mail-single", "mail-cc-bcc", "mail-long-body", "mail-semantic", "lookalike-ack", "calendar-invite", "enable-send", "trust-contact", "batch", "color-near-black", "color-near-white"];
    await renderApprovals(makeServer(names.map((n, i) => item(n, { n: i }))));
    for (const li of Array.from(document.querySelectorAll("li[data-id] button"))) {
      fireEvent.click(li);
      expect(detail().textContent?.length).toBeGreaterThan(20);
      expect(within(detail()).getByRole("button", { name: /Approve|Enable|Trust/ })).toBeTruthy();
    }
    expect(document.querySelector("[style]:not(.swatch):not(.tinted)")).toBeNull();
  });
});

describe("an empty queue", () => {
  it("offers no Select and says nothing is pending once", async () => {
    wide(true);
    await renderApprovals(makeServer([]));
    expect(await screen.findByRole("heading", { name: "No pending approvals" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Select" })).toBeNull();
    expect(screen.queryByText("All caught up")).toBeNull();
    expect(screen.queryByText("Nothing is waiting for you.")).toBeNull();
    expect(screen.getAllByRole("heading", { level: 2 }).filter((h) => h.closest(".empty"))).toHaveLength(1);
  });

  it("still offers Select once a request is pending", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-single")]));
    expect(await screen.findByRole("button", { name: "Select" })).toBeTruthy();
  });
});

describe("a decision", () => {
  it("approve confirms the FROM account then asks for the passkey, and never says sent", async () => {
    wide(true);
    const srv = makeServer([item("mail-single", { n: 2 }), item("mail-cc-bcc", { n: 1 })]);
    const { passkey } = await renderApprovals(srv);
    // The first in view is mail-single (newest).
    fireEvent.click(within(detail()).getByRole("button", { name: "Approve & send" }));
    await screen.findByText("Approved, waiting for Claude.");
    const begin = posts(srv, "/begin")[0];
    expect(begin?.url).toBe("/approve/r/apr_single/begin");
    expect(begin?.body).toEqual({ action: "approve", drop: [], items: [{ id: "apr_single", payload_sha256: view("mail-single").payload_sha256 }], confirm_from: ["acc_work"] });
    expect(passkey).toHaveBeenCalledTimes(1);
    expect(posts(srv, "/finish")).toHaveLength(1);
    // Advanced to the next request, which is still pending.
    await waitFor(() => expect(within(detail()).getByText("Friday")).toBeTruthy());
    expect(screen.queryByText(/\bsent\b/i)).toBeNull();
    expect(document.querySelector("li[data-id=apr_single]")).toBeNull();
  });

  it("holds Approve until a look-alike warning is acknowledged, then sends the same digest", async () => {
    wide(true);
    const srv = makeServer([item("lookalike-ack")]);
    await renderApprovals(srv);
    const approve = within(detail()).getByRole("button", { name: "Approve & send" }) as HTMLButtonElement;
    expect(approve.disabled).toBe(true);
    expect(within(detail()).getByText(/This account looks like your other account Typo/)).toBeTruthy();
    expect(within(detail()).getByText(/Tick the box above/)).toBeTruthy();
    fireEvent.click(within(detail()).getByRole("checkbox", { name: /I compared these addresses/ }));
    expect(approve.disabled).toBe(false);
    fireEvent.click(approve);
    await screen.findByText("Approved, waiting for Claude.");
    expect((posts(srv, "/begin")[0]?.body as { items: unknown[] }).items).toEqual([{ id: "apr_lookalike", payload_sha256: view("lookalike-ack").payload_sha256 }]);
  });

  it("deny needs a deliberate confirmation and confirms no sending account", async () => {
    wide(true);
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    fireEvent.click(within(detail()).getByRole("button", { name: "Deny" }));
    expect(posts(srv, "/begin")).toHaveLength(0);
    expect(within(detail()).getByText(/Deny this request\? Your passkey is needed/)).toBeTruthy();
    fireEvent.click(within(detail()).getByRole("button", { name: "Keep request" }));
    expect(posts(srv, "/begin")).toHaveLength(0);
    fireEvent.click(within(detail()).getByRole("button", { name: "Deny" }));
    fireEvent.click(within(detail()).getByRole("button", { name: "Deny with passkey" }));
    await screen.findByText("Denied. Nothing was sent.");
    const body = posts(srv, "/begin")[0]?.body as Record<string, unknown>;
    expect(body.action).toBe("deny");
    expect(body.confirm_from).toBeUndefined();
  });

  it("skip is client-only, leaves the request pending, and needs other requests to skip to", async () => {
    wide(true);
    const srv = makeServer([item("mail-single", { n: 2 }), item("mail-cc-bcc", { n: 1 })]);
    await renderApprovals(srv);
    const before = srv.calls.length;
    fireEvent.click(within(detail()).getByRole("button", { name: "Skip" }));
    expect(srv.calls.length).toBe(before);
    expect(row("apr_single")).toBeTruthy();
    expect(row("apr_ccbcc").getAttribute("data-id")).toBe("apr_ccbcc");
    expect(within(row("apr_ccbcc")).getByRole("button").getAttribute("aria-current")).toBe("true");
  });

  it("offers no Skip with a single request", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-single")]));
    expect(within(detail()).queryByRole("button", { name: "Skip" })).toBeNull();
  });

  it("cannot approve or deny a request whose time has passed", async () => {
    wide(true);
    const srv = makeServer([item("mail-single")]);
    srv.now = "2026-03-01T14:00:00Z";
    await renderApprovals(srv);
    expect((within(detail()).getByRole("button", { name: "Approve & send" }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(detail()).getByRole("button", { name: "Deny" }) as HTMLButtonElement).disabled).toBe(true);
    expect(within(detail()).getByText("This request expired. To try again, ask Claude for a new one.")).toBeTruthy();
    expect(posts(srv, "/begin")).toHaveLength(0);
  });

  it("says in words why a refused approval was refused and refreshes the list", async () => {
    wide(true);
    const srv = makeServer([item("mail-single")]);
    srv.routes["POST /approve/r/:id/begin"] = () => ({ status: 409, body: { error: "changed", message: "This request changed. Review it again." } });
    await renderApprovals(srv);
    fireEvent.click(within(detail()).getByRole("button", { name: "Approve & send" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("This request changed. Review it again.");
    expect(srv.calls.filter((c) => c.url.endsWith("/queue")).length).toBeGreaterThan(1);
    expect(screen.queryByText("Approved, waiting for Claude.")).toBeNull();
  });
});

describe("layout and focus order", () => {
  it("visits search, the filter button, the queue, the detail, then Approve, Deny, Skip", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-single", { n: 2 }), item("mail-cc-bcc", { n: 1 })]));
    const labels = tabStops(document.querySelector(".appr") as HTMLElement).map((el) => el.getAttribute("aria-label") ?? el.textContent?.trim() ?? "");
    const at = (re: RegExp) => labels.findIndex((l) => re.test(l));
    const order = [/Search|^$/, /^Filters/, /alice@example\.com/, /Request content/, /^Approve & send$/, /^Deny$/, /^Skip$/].map((re, i) => (i === 0 ? labels.findIndex((_, j) => tabStops(document.querySelector(".appr") as HTMLElement)[j]?.tagName === "INPUT") : at(re)));
    expect(order.every((n) => n >= 0)).toBe(true);
    expect([...order].sort((a, b) => a - b)).toEqual(order);
  });

  it("shows the decision bar as the last row of the detail pane, outside the scrolling content", async () => {
    wide(true);
    await renderApprovals(makeServer([item("mail-long-body")]));
    const pane = detail();
    const scroll = within(pane).getByRole("region", { name: "Request content" });
    const bar = within(pane).getByRole("group", { name: "Decide this request" });
    expect(scroll.contains(bar)).toBe(false);
    expect(pane.lastElementChild).toBe(bar);
    expect(scroll.getAttribute("tabindex")).toBe("0");
  });

  it("on a phone shows the detail full screen with the bar in place of the app tabs, and Back returns to the row", async () => {
    wide(false);
    await renderApprovals(makeServer([item("mail-single", { n: 2 }), item("mail-cc-bcc", { n: 1 })]));
    expect(document.querySelector(".appr")?.getAttribute("data-view")).toBe("list");
    expect(screen.queryByRole("region", { name: "Request detail" })).toBeNull();
    expect(document.body.dataset.bar).toBeUndefined();
    fireEvent.click(within(row("apr_single")).getByRole("button"));
    expect(document.querySelector(".appr")?.getAttribute("data-view")).toBe("detail");
    expect(document.body.dataset.bar).toBe("1");
    fireEvent.click(screen.getByRole("button", { name: /Queue/ }));
    expect(document.body.dataset.bar).toBeUndefined();
    await waitFor(() => expect(document.activeElement).toBe(within(row("apr_single")).getByRole("button")));
  });

  it("goes to the next request after approving on a phone, and back to the list when none is left", async () => {
    wide(false);
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    fireEvent.click(within(row("apr_single")).getByRole("button"));
    fireEvent.click(within(detail()).getByRole("button", { name: "Approve & send" }));
    await screen.findByText("Approved, waiting for Claude.");
    await waitFor(() => expect(document.querySelector(".appr")?.getAttribute("data-view")).toBe("list"));
    expect(screen.getByText("No pending approvals")).toBeTruthy();
  });
});

describe("history states", () => {
  it("never says sent unless the outcome says sent", async () => {
    wide(true);
    const h = [
      entry("mail-single", { n: 1, outcome: "sent" }),
      entry("mail-cc-bcc", { n: 2, outcome: "", status: "approved" }),
      entry("lookalike-ack", { n: 3, outcome: "executing" }),
      entry("mail-long-body", { n: 4, outcome: "uncertain" }),
      entry("mail-semantic", { n: 5, outcome: "failed" }),
    ];
    const { container } = await renderApprovals(makeServer([], h), "/approve/queue/history");
    await waitFor(() => expect(container.querySelectorAll("li[data-id]").length).toBe(5));
    const label = (id: string) => row(id).querySelector(".row-state")?.textContent ?? "";
    expect(label("apr_single")).toMatch(/\bSent$/);
    for (const id of ["apr_ccbcc", "apr_lookalike", "apr_long", "apr_semantic"]) expect(label(id)).not.toMatch(/\bsent\b/i);
    expect(label("apr_ccbcc")).toContain("Approved, waiting for Claude");
  });

  it("shows retained content read-only with no decision bar, and says plainly when the body is gone", async () => {
    wide(true);
    const gone = entry("mail-semantic", { n: 1, content_available: false, view: undefined, status: "denied", outcome: "" });
    await renderApprovals(makeServer([], [entry("mail-single", { n: 2 }), gone]), "/approve/queue/history");
    await screen.findByText(/Search covers all 2 entries/);
    expect(within(detail()).queryByRole("group", { name: "Decide this request" })).toBeNull();
    expect(within(detail()).getByLabelText("Message body")).toBeTruthy();
    fireEvent.click(within(row("apr_semantic")).getByRole("button"));
    expect(within(detail()).getByText(/no longer kept/)).toBeTruthy();
    expect(within(detail()).getByText("Denied")).toBeTruthy();
  });
  it("names a history record instead of asking to approve it, and puts its trust change in the past", async () => {
    wide(true);
    const e = entry("mail-single", { n: 1, outcome: "sent" });
    if (e.view?.mail) e.view.mail.trust_changes = [{ address: "bob@elsewhere.example", to: "trusted" }];
    await renderApprovals(makeServer([], [e]), "/approve/queue/history");
    await screen.findByText(/Search covers all 1 entries|Search covers/);
    const d = detail();
    expect(within(d).getByRole("heading", { name: "Email request" })).toBeTruthy();
    expect(within(d).queryByText(/^Approve this/)).toBeNull();
    expect(within(d).queryByText(/Approving also/)).toBeNull();
    const g = within(d).getByRole("group", { name: "Trust change in this request" });
    // An older record has no reported results, so a send alone still reads as requested.
    expect(within(g).getByText("Trust change requested with this email")).toBeTruthy();
    expect(within(g).getByText(requestedHint)).toBeTruthy();
    expect(within(g).queryByText(/applies it after the send/)).toBeNull();
    expect(within(g).getByText("requested: trusted")).toBeTruthy();
    expect(within(g).queryByText(/now trusts/)).toBeNull();
  });

  it("shows the result moose reported for each address once the email was sent", async () => {
    wide(true);
    const e = entry("mail-single", {
      n: 1,
      outcome: "sent",
      trust_applied: [
        { address: "ok@elsewhere.example", result: "trusted" },
        { address: "spam@elsewhere.example", result: "kept_blocked" },
        { address: "broken@elsewhere.example", result: "failed" },
      ],
    });
    if (e.view?.mail)
      e.view.mail.trust_changes = ["ok", "spam", "broken"].map((n) => ({ address: `${n}@elsewhere.example`, to: "trusted" }));
    await renderApprovals(makeServer([], [e]), "/approve/queue/history");
    await screen.findByText(/Search covers/);
    const g = within(detail()).getByRole("group", { name: "Trust change in this request" });
    // Not every address ended trusted, so the heading must not say applied.
    expect(within(g).getByText("Trust change partly applied")).toBeTruthy();
    expect(within(g).queryByText("Trust applied")).toBeNull();
    expect(within(g).getByText(/mark it trusted from Contacts/)).toBeTruthy();
    expect(within(g).queryByText(/requested/)).toBeNull();
    const items = within(g).getAllByRole("listitem").map((li) => li.textContent);
    expect(items).toEqual([
      "ok@elsewhere.example trusted",
      "spam@elsewhere.example kept blocked",
      "broken@elsewhere.example failed",
    ]);
  });

  it("says Trust applied only when every address ended trusted, with no failed hint", async () => {
    wide(true);
    const e = entry("mail-single", { n: 1, outcome: "sent", trust_applied: [{ address: "ok@elsewhere.example", result: "trusted" }] });
    if (e.view?.mail) e.view.mail.trust_changes = [{ address: "ok@elsewhere.example", to: "trusted" }];
    await renderApprovals(makeServer([], [e]), "/approve/queue/history");
    await screen.findByText(/Search covers/);
    const g = within(detail()).getByRole("group", { name: "Trust change in this request" });
    expect(within(g).getByText("Trust applied")).toBeTruthy();
    expect(within(g).queryByText(/from Contacts/)).toBeNull();
  });

  // #106: the send is confirmed here, so the heading must not say it waits on it.
  it("says partly reported for a sent record with failed plus no result, and still lists each result", async () => {
    wide(true);
    const e = entry("mail-single", {
      n: 1,
      outcome: "sent",
      trust_applied: [{ address: "broken@elsewhere.example", result: "failed" }, { address: "carol@elsewhere.example" }],
    });
    if (e.view?.mail)
      e.view.mail.trust_changes = ["broken", "carol"].map((n) => ({ address: `${n}@elsewhere.example`, to: "trusted" }));
    await renderApprovals(makeServer([], [e]), "/approve/queue/history");
    await screen.findByText(/Search covers/);
    const g = within(detail()).getByRole("group", { name: "Trust change in this request" });
    expect(within(g).getByText("Trust change partly reported")).toBeTruthy();
    expect(within(g).queryByText(/waiting|unconfirmed/i)).toBeNull();
    expect(within(g).getByText("moose did not report a result for every address. An address you blocked stays blocked.")).toBeTruthy();
    expect(within(g).queryByText(/not confirmed/)).toBeNull();
    const items = within(g).getAllByRole("listitem").map((li) => li.textContent);
    expect(items).toEqual(["broken@elsewhere.example failed", "carol@elsewhere.example requested"]);
  });

  it("lists every original trust change when results matched only some, the rest as requested", async () => {
    wide(true);
    const e = entry("mail-single", {
      n: 1,
      outcome: "sent",
      trust_applied: [{ address: "carol@elsewhere.example" }, { address: "dave@elsewhere.example", result: "trusted" }],
    });
    if (e.view?.mail)
      e.view.mail.trust_changes = ["carol", "dave"].map((n) => ({ address: `${n}@elsewhere.example`, to: "trusted" }));
    await renderApprovals(makeServer([], [e]), "/approve/queue/history");
    await screen.findByText(/Search covers/);
    const g = within(detail()).getByRole("group", { name: "Trust change in this request" });
    expect(within(g).getByText("Trust change partly applied")).toBeTruthy();
    const items = within(g).getAllByRole("listitem").map((li) => li.textContent);
    expect(items).toEqual(["carol@elsewhere.example requested", "dave@elsewhere.example trusted"]);
  });

  it("keeps the requested wording when a sent record has an empty result list", async () => {
    wide(true);
    const e = entry("mail-single", { n: 1, outcome: "sent", trust_applied: [] });
    if (e.view?.mail) e.view.mail.trust_changes = [{ address: "bob@elsewhere.example", to: "trusted" }];
    await renderApprovals(makeServer([], [e]), "/approve/queue/history");
    await screen.findByText(/Search covers/);
    const g = within(detail()).getByRole("group", { name: "Trust change in this request" });
    expect(within(g).getByText("Trust change requested with this email")).toBeTruthy();
    expect(within(g).getByText(requestedHint)).toBeTruthy();
    expect(within(g).queryByText(/applies it after the send/)).toBeNull();
    expect(within(g).queryByText("Trust applied")).toBeNull();
  });

  for (const [outcome, status, title, tag] of [
    ["failed", "approved", "Trust change not applied", "unchanged"],
    ["", "denied", "Trust change not applied", "unchanged"],
    ["uncertain", "approved", "Trust change waiting on the send's outcome", "requested: trusted"],
    ["", "approved", "Trust change waiting on the send's outcome", "requested: trusted"],
  ] as const) {
    it(`words a trust change for outcome "${outcome}" and status ${status} without overclaiming`, async () => {
      wide(true);
      const e = entry("mail-single", { n: 1, outcome, status });
      if (e.view?.mail) e.view.mail.trust_changes = [{ address: "bob@elsewhere.example", to: "trusted" }];
      await renderApprovals(makeServer([], [e]), "/approve/queue/history");
      await screen.findByText(/Search covers/);
      const g = within(detail()).getByRole("group", { name: "Trust change in this request" });
      expect(within(g).getByText(title)).toBeTruthy();
      expect(within(g).getByText(tag)).toBeTruthy();
      expect(within(g).queryByText(/now trusts/)).toBeNull();
    });
  }
});

describe("address typography", () => {
  it("sets addresses in the sans stack; mono is kept for the exact-string look-alike comparison", async () => {
    wide(true);
    await renderApprovals(makeServer(queue()));
    for (const el of Array.from(document.querySelectorAll(".addr-text, .from-addr, .row-acct"))) {
      expect(el.classList.contains("mono"), el.textContent ?? "").toBe(false);
    }
    fireEvent.click(within(row("apr_lookalike")).getAllByRole("button")[0] ?? row("apr_lookalike"));
    await waitFor(() => expect(document.querySelector(".compare dd.mono")).not.toBeNull());
  });
});
