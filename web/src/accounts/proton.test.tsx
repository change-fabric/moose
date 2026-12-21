import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { GOOGLE_ONLY, copy } from "./__fixtures__";
import { renderAccounts } from "./harness";
import { fingerprintText, validate } from "./ProtonForm";

const FP = "ab".repeat(32);

// protonOn is the Google-only catalog with the Proton row as a deployment with
// email.proton.enabled lists it.
function protonOn() {
  const fix = copy(GOOGLE_ONLY);
  const row = fix.catalog.find((e) => e.id === "proton")!;
  Object.assign(row, {
    availability: "active",
    connect: "credentials_pinned",
    capabilities: { read: true, send: "approval", calendar: false },
    help: "Proton Mail through Proton Mail Bridge.",
  });
  return fix;
}

async function openForm(reply: { status?: number; body: unknown } = { body: { fingerprint: FP } }) {
  const api = await renderAccounts(protonOn());
  const posts: URLSearchParams[] = [];
  const base = globalThis.fetch;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/connect/proton/connect") {
        posts.push(init?.body as URLSearchParams);
        return new Response(JSON.stringify(reply.body), { status: reply.status ?? 200, headers: { "Content-Type": "application/json" } });
      }
      return base(input, init);
    }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Connect" }));
  fireEvent.click(within(screen.getByRole("dialog", { name: "Connect an account" })).getByRole("button", { name: /Proton/ }));
  const dialog = screen.getByRole("dialog", { name: "Connect Proton Mail" });
  return { api, dialog, posts };
}

const field = (d: HTMLElement, label: string) => within(d).getByLabelText(label) as HTMLInputElement;
const type = (el: HTMLInputElement, v: string) => fireEvent.change(el, { target: { value: v } });

afterEach(() => vi.unstubAllGlobals());

describe("Proton connect form", () => {
  it("stays a disabled Coming soon row while the catalog says it is off", async () => {
    await renderAccounts(GOOGLE_ONLY);
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    const row = within(screen.getByRole("dialog")).getByRole("button", { name: /Proton/ });
    expect(row.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(row);
    expect(screen.queryByRole("dialog", { name: "Connect Proton Mail" })).toBeNull();
  });

  it("keeps one sentence and one-line hints visible and the long Bridge guidance behind a closed disclosure", async () => {
    const { dialog } = await openForm();
    expect(within(dialog).getByText("Enter the Bridge username and password from Proton Mail Bridge.")).toBeTruthy();
    expect(within(dialog).getByText("Use the Bridge password, not your Proton password.")).toBeTruthy();
    const more = dialog.querySelector("details") as HTMLDetailsElement;
    expect(more.open).toBe(false);
    expect(more.querySelector("summary")?.textContent).toBe("What to expect");
    expect(more.textContent).toContain("Proton Mail through Proton Mail Bridge.");
    expect(more.textContent).toContain("never shown again");
  });

  it("has only the Bridge username and password, with no server, port or security field", async () => {
    const { dialog } = await openForm();
    const names = Array.from(dialog.querySelectorAll("input")).map((i) => i.getAttribute("name"));
    expect(names).toEqual(["username", "password"]);
    expect(field(dialog, "Bridge password").type).toBe("password");
    expect(field(dialog, "Bridge password").getAttribute("autocomplete")).toBe("off");
  });

  it("names invalid fields, focuses the first and posts nothing", async () => {
    const { dialog, posts } = await openForm();
    fireEvent.submit(dialog.querySelector("form") as HTMLFormElement);
    expect(within(dialog).getByRole("alert").textContent).toContain("2 fields need attention.");
    expect(document.activeElement).toBe(field(dialog, "Bridge username"));
    expect(posts).toEqual([]);
    expect(validate({ username: "a@b.co", password: "x" })).toEqual({});
  });

  it("asks for the fingerprint first, then posts the confirmed pin natively", async () => {
    const { dialog, posts } = await openForm();
    type(field(dialog, "Bridge username"), "alice@proton.example");
    type(field(dialog, "Bridge password"), "bridge-pw");
    fireEvent.submit(dialog.querySelector("form") as HTMLFormElement);
    const fp = await screen.findByTestId("fingerprint");
    expect(fp.textContent).toBe(fingerprintText(FP));
    expect(Object.fromEntries(posts[0]!.entries())).toEqual({ csrf: GOOGLE_ONLY.csrf, username: "alice@proton.example", password: "bridge-pw" });
    expect(posts).toHaveLength(1);

    const form = dialog.querySelector("form") as HTMLFormElement;
    expect(form.method).toBe("post");
    expect(form.getAttribute("action")).toBe("/connect/proton/connect");
    expect(Object.fromEntries(new FormData(form).entries())).toEqual({
      csrf: GOOGLE_ONLY.csrf, username: "alice@proton.example", password: "bridge-pw", pin: FP,
    });
    expect(within(dialog).getByRole("button", { name: "Trust this Bridge and connect" })).toBeTruthy();
    // Cancelling drops the pin and the password and goes back to the fields.
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(field(dialog, "Bridge password").value).toBe("");
  });

  it("says at once that it is connecting when the owner trusts the Bridge, and blocks a second tap", async () => {
    const { dialog } = await openForm();
    type(field(dialog, "Bridge username"), "alice@proton.example");
    type(field(dialog, "Bridge password"), "bridge-pw");
    fireEvent.submit(dialog.querySelector("form") as HTMLFormElement);
    await screen.findByTestId("fingerprint");
    fireEvent.submit(dialog.querySelector("form") as HTMLFormElement);
    const busy = within(dialog).getByRole("button", { name: "Connecting" }) as HTMLButtonElement;
    expect(busy.disabled).toBe(true);
    expect((within(dialog).getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(true);
    expect(within(dialog).getByRole("status").textContent).toContain("Checking that moose can log in to Bridge");
  });

  it("shows the server's words when Bridge cannot be reached and offers no pin", async () => {
    const { dialog } = await openForm({ status: 502, body: { error: "moose could not reach Proton Mail Bridge to read its certificate. Nothing was saved." } });
    type(field(dialog, "Bridge username"), "alice@proton.example");
    type(field(dialog, "Bridge password"), "bridge-pw");
    fireEvent.submit(dialog.querySelector("form") as HTMLFormElement);
    await waitFor(() => expect(within(dialog).getByRole("alert").textContent).toContain("could not reach Proton Mail Bridge"));
    expect(screen.queryByTestId("fingerprint")).toBeNull();
  });
});

describe("Proton reconnect", () => {
  // brokenProton adds a Proton account that lost access, as the server reports it.
  function brokenProton() {
    const fix = protonOn();
    const base = fix.accounts[0]!;
    fix.accounts.unshift({
      ...base,
      id: "acct-proton",
      address: "pat@proton.me",
      provider: "proton",
      status: "needs_reauth",
      status_label: "Needs reconnect",
      attention: true,
      problem: "moose cannot log in to Proton Mail Bridge for this address. Reconnect with the password Bridge shows for it, not your Proton password.",
      states: [],
      actions: [{ id: "reconnect", label: "Reconnect", form: true }],
    });
    return fix;
  }

  it("opens the Proton form from the card with the address filled in, and Back closes it", async () => {
    await renderAccounts(brokenProton());
    const row = document.querySelector('[data-account="acct-proton"]') as HTMLElement;
    const button = within(row).getByRole("button", { name: "Reconnect" });
    expect(button.className).toContain("primary");
    expect(row.querySelector('form[action*="/start"]')).toBeNull();
    fireEvent.click(button);
    const dialog = screen.getByRole("dialog", { name: "Reconnect Proton Mail" });
    expect(field(dialog, "Bridge username").value).toBe("pat@proton.me");
    expect(field(dialog, "Bridge password").value).toBe("");
    fireEvent.click(within(dialog).getByRole("button", { name: "Back" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});
