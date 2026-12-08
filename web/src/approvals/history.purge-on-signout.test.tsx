import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { navigate } from "../accounts/nav";
import { entry } from "./__fixtures__";
import { makeServer, renderApprovals, wide } from "./harness";

const ids = () => Array.from(document.querySelectorAll("li[data-id]")).map((li) => li.getAttribute("data-id"));
const corpus = () => [entry("mail-single", { n: 1 }), entry("mail-cc-bcc", { n: 2 }), entry("mail-semantic", { n: 3 }), entry("calendar-invite", { n: 4 })];

afterEach(() => vi.restoreAllMocks());

describe("history in memory only", () => {
  it("drops the corpus, the index and the detail on Sign out, and goes to sign-in", async () => {
    wide(true);
    const setItem = vi.spyOn(Storage.prototype, "setItem");
    const srv = makeServer([], corpus());
    await renderApprovals(srv, "/approve/queue/history");
    await screen.findByText(/Search covers all 4 entries kept/);
    expect(ids()).toHaveLength(4);
    expect(document.body.textContent).toContain("bob@elsewhere.example");

    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/approve/queue"));
    expect(srv.calls.some((c) => c.method === "POST" && c.url === "/approve/queue/signout")).toBe(true);
    expect(ids()).toHaveLength(0);
    expect(document.body.textContent).not.toContain("bob@elsewhere.example");
    expect(document.body.textContent).not.toContain("alice@contoso.example");
    expect(screen.queryByText(/Search covers/)).toBeNull();

    // Nothing was ever written to browser storage, and there is no worker to clear.
    expect(setItem).not.toHaveBeenCalled();
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
    expect("indexedDB" in window && (window as unknown as { indexedDB?: unknown }).indexedDB).toBeFalsy();
  });

  it("drops it when any call answers 401, and goes to sign-in", async () => {
    wide(true);
    const srv = makeServer([], corpus());
    await renderApprovals(srv, "/approve/queue/history");
    await screen.findByText(/Search covers all 4 entries kept/);
    srv.routes["GET /approve/queue/api/version"] = () => ({ status: 401, body: { error: "signed_out", message: "Sign in with your passkey to continue." } });
    window.dispatchEvent(new Event("focus"));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/approve/queue"));
    await waitFor(() => expect(ids()).toHaveLength(0));
    expect(document.body.textContent).not.toContain("bob@elsewhere.example");
  });

  it("keeps everything when sign-out did not finish, and says so", async () => {
    wide(true);
    const srv = makeServer([], corpus());
    await renderApprovals(srv, "/approve/queue/history");
    await screen.findByText(/Search covers all 4 entries kept/);
    srv.routes["POST /approve/queue/signout"] = () => ({ status: 503, body: { error: "signout_not_finished", message: "sign-out did not finish; retry" } });
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect((await screen.findByRole("alert")).textContent).toContain("sign-out did not finish; retry");
    expect(navigate).not.toHaveBeenCalled();
    expect(ids()).toHaveLength(4);
  });

  it("never touches browser storage while loading, searching and reading", async () => {
    wide(true);
    const setItem = vi.spyOn(Storage.prototype, "setItem");
    const srv = makeServer([], corpus());
    await renderApprovals(srv, "/approve/queue/history");
    await screen.findByText(/Search covers all 4 entries kept/);
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "bob" } });
    expect(setItem).not.toHaveBeenCalled();
    expect(window.localStorage.length).toBe(0);
    expect(navigator.serviceWorker).toBeUndefined();
  });
});
