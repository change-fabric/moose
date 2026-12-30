import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { navigate } from "./nav";
import { activeFixture, copy } from "./__fixtures__";
import { renderAccounts, tabStops } from "./harness";

const fix = activeFixture();
const row = (address: string) => screen.getByText(address).closest("li") as HTMLElement;
const toggle = (address: string) => within(row(address)).getAllByRole("button")[0] as HTMLElement;

describe("accounts list", () => {
  it("lists every account with its address first and a collapsed toggle", async () => {
    await renderAccounts(fix);
    for (const a of fix.accounts) {
      expect(screen.getByText(a.address)).toBeTruthy();
      expect(within(row(a.address)).getAllByRole("button")[0]?.getAttribute("aria-expanded")).toBe("false");
    }
    // Collapsed rows show no capability rows.
    expect(screen.queryByRole("heading", { name: "Send email" })).toBeNull();
  });

  it("expands in place with the three capability rows and collapses again", async () => {
    await renderAccounts(fix);
    const t = toggle("dana@gmail.example");
    fireEvent.click(t);
    expect(t.getAttribute("aria-expanded")).toBe("true");
    const region = screen.getByRole("region", { name: "dana@gmail.example details" });
    expect(t.getAttribute("aria-controls")).toBe(region.id);
    for (const h of ["Read email", "Send email", "Calendar", "Account color", "Disconnect"]) {
      expect(within(region).getByRole("heading", { name: h })).toBeTruthy();
    }
    expect(within(region).getByRole("button", { name: "Turn off sending" })).toBeTruthy();
    expect(within(region).getByText("Last used by Claude Dec 2, 11:00 UTC")).toBeTruthy();
    fireEvent.click(t);
    expect(t.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("region")).toBeNull();
  });

  it("offers Reconnect on an unhealthy row without expanding, as a real form post", async () => {
    await renderAccounts(fix);
    const form = within(row("bookings@whitfield.example")).getByRole("button", { name: "Reconnect" }).closest("form") as HTMLFormElement;
    expect(form.method).toBe("post");
    expect(form.getAttribute("action")).toBe("/connect/google/start");
    expect((form.elements.namedItem("csrf") as HTMLInputElement).value).toBe(fix.csrf);
    expect((form.elements.namedItem("account_id") as HTMLInputElement).value).toBe("acct-reauth");
    // Status is words plus an icon, never color alone.
    expect(within(row("bookings@whitfield.example")).getByText("Needs reconnect")).toBeTruthy();
    // A healthy row has no Reconnect until expanded.
    expect(within(row("dana@gmail.example")).queryByRole("button", { name: "Reconnect" })).toBeNull();
  });

  it("makes the first lost-access account's Reconnect the one primary, and Connect outline", async () => {
    await renderAccounts(fix);
    const primaries = Array.from(document.querySelectorAll(".btn.primary")).map((b) => [b.textContent, b.closest("li")?.getAttribute("data-account")]);
    expect(primaries).toEqual([["Reconnect", "acct-reauth"]]);
    expect(screen.getByRole("button", { name: "Connect" }).className).toBe("btn");
    // Another row's Reconnect stays outline.
    expect(within(row("old@whitfield.example")).getByRole("button", { name: "Reconnect" }).className).toBe("btn");
  });

  it("keeps Connect the primary when no account has lost access", async () => {
    await renderAccounts({ ...fix, accounts: fix.accounts.filter((a) => !a.attention) });
    expect(Array.from(document.querySelectorAll(".btn.primary")).map((b) => b.textContent)).toEqual(["Connect"]);
  });

  it("says lost access once, with Reconnect right under it", async () => {
    await renderAccounts(fix);
    const acct = fix.accounts.find((a) => a.id === "acct-reauth")!;
    fireEvent.click(toggle(acct.address));
    const region = screen.getByRole("region", { name: `${acct.address} details` });
    expect(acct.problem).toBeTruthy();
    expect(within(region).getAllByText(acct.problem!, { exact: false })).toHaveLength(1);
    expect(within(region).queryByText(/revoked or expired the grant/)).toBeNull();
    const problem = within(region).getByText(acct.problem!, { exact: false });
    const button = within(region).getByRole("button", { name: "Reconnect" });
    // Reconnect is the next thing after the problem line, before the capability rows.
    expect(problem.compareDocumentPosition(button) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(button.compareDocumentPosition(within(region).getByRole("heading", { name: "Read email" })) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("keeps the keyboard order: capability actions, colors, custom color, Disconnect last", async () => {
    await renderAccounts(fix);
    fireEvent.click(toggle("studio@whitfield.example"));
    const region = screen.getByRole("region", { name: "studio@whitfield.example details" });
    const names = tabStops(region).map((el) => el.getAttribute("aria-label") ?? el.textContent ?? "");
    const at = (n: string) => names.findIndex((x) => x.startsWith(n));
    expect(at("Enable sending")).toBeGreaterThanOrEqual(0);
    expect(at("Enable sending")).toBeLessThan(at("Grant"));
    // The colors are one tab stop (roving), then the custom color button.
    expect(names.filter((n) => ["Blue", "Violet", "Crimson", "Amber", "Teal", "Green", "Slate", "Rose"].includes(n) || n.startsWith("Custom #")).length).toBe(1);
    expect(at("Grant")).toBeLessThan(at("Custom color"));
    expect(at("Custom color")).toBeLessThan(at("Disconnect"));
    expect(names[names.length - 1]).toBe("Disconnect");
    // The whole page: Connect first, Sign out last.
    const all = tabStops(document.body).map((el) => el.textContent);
    expect(all.indexOf("Connect")).toBeLessThan(all.indexOf("Sign out"));
  });

  it("names every preset for screen readers and in its tooltip", async () => {
    await renderAccounts(fix);
    fireEvent.click(toggle("dana@gmail.example"));
    const group = screen.getByRole("radiogroup", { name: "Account color" });
    const names = ["Blue", "Violet", "Crimson", "Amber", "Teal", "Green", "Slate", "Rose"];
    expect(fix.presets.map((p) => p.name)).toEqual(names);
    for (const n of names) expect(within(group).getByRole("radio", { name: n }).getAttribute("title")).toBe(n);
    expect(screen.getByRole("button", { name: "Custom color" }).getAttribute("title")).toBe("Custom color");
  });

  it("moves and selects colors with the arrow keys, one preset per press", async () => {
    const dana = fix.accounts.find((a) => a.id === "acct-sending")!;
    const api = await renderAccounts(fix, {
      "PATCH /connect/api/accounts/:id/color": (c) => {
        const next = copy(dana);
        next.color = { ...next.color, hex: "#8253a6", name: "Violet" };
        return { body: { account: next, echo: c.body } };
      },
    });
    fireEvent.click(toggle("dana@gmail.example"));
    const blue = screen.getByRole("radio", { name: "Blue" });
    expect(blue.getAttribute("aria-checked")).toBe("true");
    expect(blue.getAttribute("tabindex")).toBe("0");
    expect(screen.getByRole("radio", { name: "Violet" }).getAttribute("tabindex")).toBe("-1");
    blue.focus();
    fireEvent.keyDown(blue, { key: "ArrowRight" });
    expect(document.activeElement).toBe(screen.getByRole("radio", { name: "Violet" }));
    await waitFor(() => expect(api.writes()).toHaveLength(1));
    expect(api.writes()[0]).toMatchObject({ method: "PATCH", url: "/connect/api/accounts/acct-sending/color", csrf: fix.csrf, body: { preset: "Violet" } });
    await waitFor(() => expect(screen.getByRole("radio", { name: "Violet" }).getAttribute("aria-checked")).toBe("true"));
  });

  it("offers exactly the 8 presets from the API as radios", async () => {
    await renderAccounts(fix);
    fireEvent.click(toggle("dana@gmail.example"));
    const radios = screen.getAllByRole("radio");
    expect(radios).toHaveLength(8);
    expect(radios.map((r) => r.getAttribute("aria-label"))).toEqual(fix.presets.map((p) => p.name));
    expect(fix.presets).toHaveLength(8);
  });

  it("paints account colors through the CSSOM", async () => {
    await renderAccounts(fix);
    const swatch = row("dana@gmail.example").querySelector(".swatch-id") as HTMLElement;
    expect(swatch.style.getPropertyValue("--swatch")).toBe("#4269b1");
    expect(swatch.style.getPropertyValue("--swatch-ink")).toBe("#ffffff");
    expect(swatch.className).toContain("pat-solid");
  });

  it("sends the CSRF header on mutations and applies the returned account", async () => {
    const dana = copy(fix.accounts.find((a) => a.id === "acct-sending")!);
    dana.capabilities[1] = { id: "send", state: "off", summary: "Off", actions: [{ id: "enable-send", label: "Enable sending" }] };
    const api = await renderAccounts(fix, { "POST /connect/api/accounts/:id/disable-send": () => ({ body: { account: dana } }) });
    fireEvent.click(toggle("dana@gmail.example"));
    fireEvent.click(screen.getByRole("button", { name: "Turn off sending" }));
    await screen.findByRole("button", { name: "Enable sending" });
    expect(api.writes()[0]).toMatchObject({ method: "POST", csrf: fix.csrf });
  });

  it("goes to the approval page when enable-send returns one", async () => {
    await renderAccounts(fix, { "POST /connect/api/accounts/:id/enable-send": () => ({ body: { approval_url: "https://moose.test/approve/r/req-1" } }) });
    fireEvent.click(toggle("studio@whitfield.example"));
    fireEvent.click(screen.getByRole("button", { name: "Enable sending" }));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("https://moose.test/approve/r/req-1"));
  });

  it("shows a refusal as text beside the action, with the server's words", async () => {
    await renderAccounts(fix, { "POST /connect/api/accounts/:id/enable-send": () => ({ status: 502, body: { error: { code: "approval_failed", message: "The approver could not create the request. Try again in a moment." } } }) });
    fireEvent.click(toggle("studio@whitfield.example"));
    fireEvent.click(screen.getByRole("button", { name: "Enable sending" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("The approver could not create the request.");
    expect(navigate).not.toHaveBeenCalled();
  });

  it("disconnects only after the typed address, and shows a mismatch as text", async () => {
    const gone = copy(fix.accounts.find((a) => a.id === "acct-custom")!);
    gone.status = "disconnected";
    gone.status_label = "Disconnected";
    gone.can_disconnect = false;
    const api = await renderAccounts(fix, {
      "POST /connect/api/accounts/:id/disconnect": (c) =>
        (c.body as { confirm: string }).confirm === "studio@whitfield.example"
          ? { body: { account: gone } }
          : { status: 400, body: { error: { code: "confirm_mismatch", message: "To disconnect studio@whitfield.example, type its address exactly. Nothing was changed." } } },
    });
    fireEvent.click(toggle("studio@whitfield.example"));
    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    const input = screen.getByLabelText("Type studio@whitfield.example to confirm");
    fireEvent.change(input, { target: { value: "wrong" } });
    fireEvent.click(screen.getByRole("button", { name: "Disconnect account" }));
    const err = await screen.findByText(/type its address exactly/);
    expect(input.getAttribute("aria-describedby")).toBe(err.closest("p")?.id);
    fireEvent.change(input, { target: { value: "studio@whitfield.example" } });
    fireEvent.click(screen.getByRole("button", { name: "Disconnect account" }));
    await screen.findByText("This account is disconnected. Its tokens were deleted.");
    expect(screen.queryByText(/Google did not confirm/)).toBeNull();
    expect(api.writes()).toHaveLength(2);
    // The server refuses a logo now, so none is offered.
    expect(screen.queryByRole("button", { name: "Add logo" })).toBeNull();
  });

  it("says so when Google did not confirm the disconnect", async () => {
    const gone = copy(fix.accounts.find((a) => a.id === "acct-custom")!);
    gone.status = "disconnected";
    gone.can_disconnect = false;
    await renderAccounts(fix, { "POST /connect/api/accounts/:id/disconnect": () => ({ body: { account: gone, google_kept: true } }) });
    fireEvent.click(toggle("studio@whitfield.example"));
    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    fireEvent.change(screen.getByLabelText("Type studio@whitfield.example to confirm"), { target: { value: "studio@whitfield.example" } });
    fireEvent.click(screen.getByRole("button", { name: "Disconnect account" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Google did not confirm");
    expect(screen.getByRole("link", { name: "Remove it in your Google Account" }).getAttribute("href")).toBe("https://myaccount.google.com/connections");
  });

  it("shows the redirect notice once and clears it from the address bar", async () => {
    const withNotice = copy(fix);
    withNotice.notice = "Mail connected: Google · dana@gmail.example. Sending is on.";
    withNotice.notice_parts = { title: "Mail connected", account: "Google · dana@gmail.example", detail: "Sending is on." };
    await renderAccounts(withNotice, {}, "?connected=acct-sending");
    const lines = [...screen.getByRole("status").querySelectorAll("p")].map((p) => p.textContent);
    expect(lines).toEqual(["Mail connected", "Google · dana@gmail.example", "Sending is on."]);
    expect(window.location.search).toBe("");
  });

  it("signs out with a real form post carrying the CSRF token", async () => {
    await renderAccounts(fix);
    const form = screen.getByRole("button", { name: "Sign out" }).closest("form") as HTMLFormElement;
    expect(form.method).toBe("post");
    expect(form.getAttribute("action")).toBe("/connect/signout");
    expect((form.elements.namedItem("csrf") as HTMLInputElement).value).toBe(fix.csrf);
  });

  it("explains an empty list", async () => {
    const empty = copy(fix);
    empty.accounts = [];
    window.history.replaceState(null, "", "/connect");
    const { installFetch } = await import("./harness");
    installFetch(empty);
    const { render } = await import("@testing-library/react");
    const { Accounts } = await import("./Accounts");
    render(<Accounts />);
    await screen.findByText("No accounts yet");
  });
});

describe("account health in the collapsed row", () => {
  it("leaves a disconnected account out and flags faults with a warning", async () => {
    await renderAccounts(fix);
    expect(screen.queryByText("hello@old-shop.example")).toBeNull();
    const bad = row("bookings@whitfield.example").querySelector(".status") as HTMLElement;
    expect(bad.className).toBe("status bad");
    expect(bad.querySelector("svg")).not.toBeNull();
    // The header count uses the same flag as the rows: only faults count.
    const faults = fix.accounts.filter((a) => a.attention).length;
    expect(document.querySelectorAll(".status.bad").length).toBe(faults);
    expect(screen.getByText(new RegExp(`${faults} (needs|need) attention`))).toBeTruthy();
  });

  it("says why a working account offers Reconnect", async () => {
    await renderAccounts(fix);
    const r = row("old@whitfield.example");
    expect(within(r).getAllByRole("button")[0]?.getAttribute("aria-expanded")).toBe("false");
    expect(within(r).getByText("Send email: Needs permission")).toBeTruthy();
    expect(within(r).getByRole("button", { name: "Reconnect" })).toBeTruthy();
  });
});

describe("capability descriptions", () => {
  it("states access as fact only where it works", async () => {
    await renderAccounts(fix);
    fireEvent.click(toggle("bookings@whitfield.example"));
    const broken = screen.getByRole("region", { name: "bookings@whitfield.example details" });
    expect(within(broken).queryByText("Claude can read this mailbox.")).toBeNull();
    expect(within(broken).getByText("Once this works, Claude can read this mailbox.")).toBeTruthy();
    expect(within(broken).queryByText("Claude can read and manage this calendar.")).toBeNull();
    expect(within(broken).getByText("Once granted, Claude can read and manage this calendar.")).toBeTruthy();
    fireEvent.click(toggle("dana@gmail.example"));
    const working = screen.getByRole("region", { name: "dana@gmail.example details" });
    expect(within(working).getByText("Claude can read this mailbox.")).toBeTruthy();
    expect(within(working).getByText("Every send needs your passkey approval.")).toBeTruthy();
    expect(within(working).getByText("Claude can read and manage this calendar.")).toBeTruthy();
    // One account, mixed states: each capability follows its own state.
    fireEvent.click(toggle("studio@whitfield.example"));
    const mixed = screen.getByRole("region", { name: "studio@whitfield.example details" });
    expect(within(mixed).getByText("Claude can read this mailbox.")).toBeTruthy();
    expect(within(mixed).getByText("When sending is on, every send needs your passkey approval.")).toBeTruthy();
    expect(within(mixed).getByText("Once granted, Claude can read and manage this calendar.")).toBeTruthy();
  });
});
