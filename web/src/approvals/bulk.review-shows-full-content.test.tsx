import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { copy, item, view } from "./__fixtures__";
import { makeServer, posts, renderApprovals, wide, type Server } from "./harness";
import { tabStops } from "./harness";

const row = (id: string) => document.querySelector(`li[data-id="${id}"]`) as HTMLElement;
const tick = (id: string) => fireEvent.click(within(row(id)).getByRole("checkbox"));
const sheet = () => screen.getByRole("dialog");
const cta = () => within(sheet()).getByRole("button", { name: /^Approve \d+ requests?$|Waiting for your passkey/ }) as HTMLButtonElement;

const BEGIN = "POST /approve/queue/api/bulk/begin";
const FINISH = "POST /approve/queue/api/bulk/finish";
const assertion = { publicKey: { challenge: "AAAA", allowCredentials: [{ id: "AQID", type: "public-key" }] } };

function server(extra: ReturnType<typeof item>[] = []): Server {
  const srv = makeServer([item("mail-cc-bcc", { n: 1 }), item("lookalike-ack", { n: 2 }), item("calendar-invite", { n: 3 }), item("mail-semantic", { n: 4 }), ...extra]);
  srv.routes[BEGIN] = () => ({ body: { assertion, count: 4, from_confirmed: ["acc_ms", "acc_work"], cap_warnings: [] } });
  srv.routes[FINISH] = () => ({
    body: { approved: 4, results: ["apr_ccbcc", "apr_lookalike", "apr_cal", "apr_semantic"].map((id) => ({ id, status: "approved", approval_expires: "2026-03-01T12:20:00Z" })) },
  });
  return srv;
}

async function review(srv: Server, pick: string[]) {
  wide(true);
  const r = await renderApprovals(srv);
  fireEvent.click(screen.getByRole("button", { name: "Select" }));
  for (const id of pick) tick(id);
  fireEvent.click(screen.getByRole("button", { name: `Review ${pick.length} selected` }));
  return r;
}

describe("bulk review", () => {
  it("renders every selected item's full content and warnings before Approve N is enabled", async () => {
    await review(server(), ["apr_ccbcc", "apr_lookalike", "apr_cal", "apr_semantic"]);
    const d = sheet();
    // Full content of each: every recipient incl. Cc and Bcc, subjects, whole bodies.
    expect(within(d).getByText("Bob <bob@elsewhere.example>")).toBeTruthy();
    expect(within(d).getByText("carol@example.com")).toBeTruthy();
    expect(within(d).getByText("dave@other.example")).toBeTruthy();
    expect(within(d).getByText("bob@contoso.example")).toBeTruthy();
    const bodies = within(d).getAllByLabelText("Message body").map((b) => b.textContent);
    expect(bodies).toContain(view("mail-cc-bcc").mail?.body);
    expect(bodies).toContain(view("lookalike-ack").mail?.body);
    expect(bodies).toContain(view("mail-semantic").mail?.body);
    const cal = view("calendar-invite").calendar;
    expect(within(d).getByText(cal?.headline ?? "?")).toBeTruthy();
    for (const r of cal?.rows ?? []) if (r.value) expect(d.textContent).toContain(r.value);
    // The required warning is in the review and is a gate.
    expect(within(d).getByText(/This account looks like your other account Typo/)).toBeTruthy();
    expect(cta().disabled).toBe(true);
    expect(cta().textContent).toBe("Approve 4 requests");
    fireEvent.click(within(d).getByRole("checkbox", { name: /I compared these addresses/ }));
    expect(cta().disabled).toBe(false);
  });

  it("groups by sender account, each under its own tinted surface", async () => {
    await review(server(), ["apr_ccbcc", "apr_lookalike", "apr_cal", "apr_semantic"]);
    const groups = within(sheet()).getAllByRole("region").filter((r) => r.className.includes("bulk-group"));
    expect(groups.map((g) => g.getAttribute("aria-label"))).toEqual(["From alice@example.com (Work)", "From alice@contoso.example (Contoso)"]);
    expect(groups[0]?.querySelector(".tinted")).toBeTruthy();
  });

  it("sends the digests of the views it rendered, the sender accounts shown and the acknowledgments", async () => {
    const srv = server();
    const { passkey } = await review(srv, ["apr_ccbcc", "apr_lookalike", "apr_cal", "apr_semantic"]);
    fireEvent.click(within(sheet()).getByRole("checkbox", { name: /I compared these addresses/ }));
    fireEvent.click(cta());
    await waitFor(() => expect(posts(srv, "/bulk/finish")).toHaveLength(1));
    const begin = posts(srv, "/bulk/begin")[0]?.body as { items: { id: string; payload_sha256: string }[]; confirm_from: string[]; acks: string[] };
    const want = Object.fromEntries(["mail-cc-bcc", "lookalike-ack", "calendar-invite", "mail-semantic"].map((n) => [view(n).id, view(n).payload_sha256]));
    expect(Object.fromEntries(begin.items.map((i) => [i.id, i.payload_sha256]))).toEqual(want);
    expect(begin.confirm_from).toEqual(["acc_ms", "acc_work"]);
    expect(begin.acks).toEqual(["apr_lookalike"]);
    expect(passkey).toHaveBeenCalledTimes(1);
    expect(posts(srv, "/bulk/begin")[0]?.csrf).toBe("tok-1");
    await screen.findByText("4 requests approved. Waiting for Claude.");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByText(/\d+ selected$/)).toBeNull(); // select mode ended
  });

  it("keeps an item whose content did not arrive out of the approval and says why", async () => {
    const partial = copy(item("mail-single", { n: 5 }));
    delete partial.mail;
    const srv = server([partial]);
    await review(srv, ["apr_ccbcc", "apr_single"]);
    const d = sheet();
    expect(within(d).getByText(/1 selected request cannot be included because its full content is not available/)).toBeTruthy();
    expect(cta().textContent).toBe("Approve 1 request");
    fireEvent.click(cta());
    await waitFor(() => expect(posts(srv, "/bulk/begin")).toHaveLength(1));
    expect((posts(srv, "/bulk/begin")[0]?.body as { items: { id: string }[] }).items.map((i) => i.id)).toEqual(["apr_ccbcc"]);
  });

  it("shows the hourly-cap warning before asking for the passkey", async () => {
    const srv = server();
    srv.routes[BEGIN] = () => ({
      body: { assertion, count: 1, from_confirmed: ["acc_work"], cap_warnings: [{ account_id: "acc_work", address: "alice@example.com", selected: 3, hourly_cap: 10, sent_this_hour: 9, over_by: 2 }] },
    });
    const { passkey } = await review(srv, ["apr_ccbcc"]);
    fireEvent.click(cta());
    const warn = await screen.findByText(/Some sending accounts may reach their hourly limit/);
    expect(warn).toBeTruthy();
    expect(within(sheet()).getByText(/3 selected, 9 already sent this hour, limit 10 an hour/)).toBeTruthy();
    expect(passkey).not.toHaveBeenCalled();
    expect(posts(srv, "/bulk/finish")).toHaveLength(0);
    fireEvent.click(within(sheet()).getByRole("button", { name: "Continue to passkey" }));
    await waitFor(() => expect(posts(srv, "/bulk/finish")).toHaveLength(1));
    expect(passkey).toHaveBeenCalledTimes(1);
  });

  it("puts the failing requests first and says nothing was approved when the server refuses the set", async () => {
    const srv = server();
    srv.routes[BEGIN] = () => ({
      status: 409,
      body: { error: "changed", message: "This request changed. Review it again.", items: [{ id: "apr_ccbcc", code: "changed" }, { id: "apr_semantic", code: "expired" }] },
    });
    const { passkey } = await review(srv, ["apr_ccbcc", "apr_semantic"]);
    fireEvent.click(cta());
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("This request changed. Review it again.");
    expect(within(alert).getByText(/alice@example.com: Friday/)).toBeTruthy();
    expect(within(alert).getByText(/alice@contoso.example: Friday/)).toBeTruthy();
    expect(passkey).not.toHaveBeenCalled();
    expect(cta().disabled).toBe(false); // back to review, nothing was approved
  });

  it("is a dialog that traps focus, closes on Escape and returns focus to what opened it", async () => {
    await review(server(), ["apr_ccbcc"]);
    const d = sheet();
    expect(document.activeElement).toBe(within(d).getByRole("heading", { name: "Review 1 selected request" }));
    const stops = tabStops(d);
    // Order: each group's content (acknowledgments first), Approve N, Cancel.
    expect(stops[stops.length - 2]?.textContent).toBe("Approve 1 request");
    expect(stops[stops.length - 1]?.textContent).toBe("Cancel");
    stops[stops.length - 1]?.focus();
    fireEvent.keyDown(stops[stops.length - 1] as HTMLElement, { key: "Tab" });
    expect(document.activeElement).toBe(stops[0]);
    fireEvent.keyDown(d, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(document.activeElement?.textContent).toBe("Review 1 selected");
  });
});
