import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, within } from "@testing-library/react";
import { item, view } from "./__fixtures__";
import { makeServer, posts, renderApprovals, wide } from "./harness";

const detail = () => screen.getByRole("region", { name: "Request detail" });
const approveBtn = () => within(detail()).getByRole("button", { name: /^Approve & send/ }) as HTMLButtonElement;
const include = (n: number) => within(within(detail()).getByRole("group", { name: `Message ${n} of 2` })).getByRole("checkbox", { name: "Include this message" }) as HTMLInputElement;
const batch = view("batch");
const [one, two] = batch.items ?? [];
if (!one || !two || batch.items?.length !== 2) throw new Error("the batch fixture must hold two messages");
const all = [
  { id: "apr_batch", payload_sha256: batch.payload_sha256 },
  { id: one.id, payload_sha256: one.payload_sha256 },
  { id: two.id, payload_sha256: two.payload_sha256 },
];

// A message of a pending batch, as the queue lists it beside the batch.
const child = (id: string, n: number) => item("mail-single", { n, id, batch_child_of: "apr_batch" });

describe("a batch in the queue (#217)", () => {
  beforeEach(() => wide(true));

  it("lists only the batch, not each of its messages", async () => {
    await renderApprovals(makeServer([item("batch", { n: 3 }), child("apr_batch_one", 2), child("apr_batch_two", 1), item("mail-cc-bcc", { n: 0 })]));
    const ids = Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
    expect(ids).toEqual(["apr_batch", "apr_ccbcc"]);
    expect(screen.getByRole("tab", { name: /Pending/ }).textContent).toBe("Pending 2");
  });

  it("lists the messages of a batch that can no longer be decided, so they can be decided one by one", async () => {
    // One message of the batch was decided on its own, so the server shows the
    // batch as unavailable while its other messages are still pending.
    const dead = item("batch", { n: 3, state: "batch_unavailable", items: undefined, verb: "" });
    await renderApprovals(makeServer([dead, child("apr_batch_one", 2), child("apr_batch_two", 1)]));
    const ids = Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
    expect(ids).toEqual(["apr_batch", "apr_batch_one", "apr_batch_two"]);
  });

  it("offers Include this message for each message, ticked, and counts them on the button", async () => {
    await renderApprovals(makeServer([item("batch")]));
    expect(within(detail()).getByText(/Untick a message to leave it out\. Each message is sent on its own, within the account's hourly limit\./)).toBeTruthy();
    expect(include(1).checked).toBe(true);
    expect(include(2).checked).toBe(true);
    expect(approveBtn().textContent).toBe("Approve & send 2 emails");
    fireEvent.click(include(1));
    expect(approveBtn().textContent).toBe("Approve & send 1 email");
    expect(within(detail()).getByRole("status").textContent).toBe("1 of 2 messages will be sent.");
  });

  it("signs the final list: the left-out message is in drop, every rendered message still in items", async () => {
    const srv = makeServer([item("batch")]);
    await renderApprovals(srv);
    fireEvent.click(include(2));
    fireEvent.click(approveBtn());
    await screen.findByText("Approved, waiting for Claude.");
    expect(posts(srv, "/begin")[0]?.body).toEqual({ action: "approve", drop: [two.id], items: all, confirm_from: ["acc_work"] });
  });

  it("holds Approve, for the button and the A key, when every message is left out", async () => {
    const srv = makeServer([item("batch")]);
    await renderApprovals(srv);
    fireEvent.click(include(1));
    fireEvent.click(include(2));
    expect(approveBtn().disabled).toBe(true);
    const why = within(detail()).getByText("A batch needs at least one message. Deny it instead.");
    expect(approveBtn().getAttribute("aria-describedby")).toBe(why.id);
    fireEvent.keyDown(include(2), { key: "a" });
    fireEvent.keyDown(document.body, { key: "a" });
    expect(posts(srv, "/begin")).toHaveLength(0);
    fireEvent.click(include(1));
    expect(approveBtn().disabled).toBe(false);
  });

  it("approves with the current choice from the A key, even with focus on a checkbox", async () => {
    const srv = makeServer([item("batch")]);
    await renderApprovals(srv);
    const box = include(1);
    box.focus();
    fireEvent.click(box);
    fireEvent.keyDown(box, { key: "a" });
    await screen.findByText("Approved, waiting for Claude.");
    expect((posts(srv, "/begin")[0]?.body as { drop: string[] }).drop).toEqual([one.id]);
  });

  it("denies the whole batch whatever is ticked", async () => {
    const srv = makeServer([item("batch")]);
    await renderApprovals(srv);
    fireEvent.click(include(1));
    fireEvent.click(within(detail()).getByRole("button", { name: "Deny" }));
    fireEvent.click(within(detail()).getByRole("button", { name: "Deny with passkey" }));
    await screen.findByText("Denied. Nothing was sent.");
    expect(posts(srv, "/begin")[0]?.body).toEqual({ action: "deny", drop: [], items: all });
  });

  it("ticks every message again when the batch changes under the owner", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    try {
      const srv = makeServer([item("batch")]);
      await renderApprovals(srv);
      fireEvent.click(include(1));
      expect(include(1).checked).toBe(false);
      srv.items = [item("batch", { payload_sha256: "f".repeat(64) })];
      srv.version = 2;
      await act(async () => { await vi.advanceTimersByTimeAsync(16000); });
      expect(include(1).checked).toBe(true);
      expect(approveBtn().textContent).toBe("Approve & send 2 emails");
    } finally {
      vi.useRealTimers();
      vi.restoreAllMocks();
    }
  });
});
