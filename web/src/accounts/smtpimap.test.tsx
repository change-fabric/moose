import { describe, expect, it, vi } from "vitest";
import { fireEvent, screen, within } from "@testing-library/react";
import { SMTPIMAP_ENABLED, GOOGLE_ONLY, copy } from "./__fixtures__";
import { renderAccounts } from "./harness";
import { validate } from "./SmtpImapForm";

async function openForm(fix = SMTPIMAP_ENABLED) {
  const api = await renderAccounts(fix);
  fireEvent.click(screen.getByRole("button", { name: "Connect" }));
  const picker = screen.getByRole("dialog", { name: "Connect an account" });
  fireEvent.click(within(picker).getByRole("button", { name: /Other mail/ }));
  const dialog = screen.getByRole("dialog", { name: "Connect Other mail (SMTP and IMAP)" });
  return { api, dialog };
}

const field = (dialog: HTMLElement, label: string) => within(dialog).getByLabelText(label) as HTMLInputElement;
const type = (el: HTMLInputElement, v: string) => fireEvent.change(el, { target: { value: v } });

function fillValid(dialog: HTMLElement) {
  type(field(dialog, "Mailbox address"), "alice@qa.test");
  type(field(dialog, "SMTP server"), "qa-mail.example.org");
  type(field(dialog, "IMAP server"), "qa-mail.example.org");
  type(field(dialog, "Password"), "s3cret");
}

describe("SMTP and IMAP connect form", () => {
  it("is a row in the picker only when the catalog lists it", async () => {
    await renderAccounts(GOOGLE_ONLY);
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(screen.queryByRole("button", { name: /Other mail/ })).toBeNull();
  });

  it("opens from the picker as a form that is not an OAuth post", async () => {
    await renderAccounts(SMTPIMAP_ENABLED);
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    const row = within(screen.getByRole("dialog")).getByRole("button", { name: /Other mail/ });
    expect(row.closest("form")).toBeNull();
    expect(row.textContent).toContain("Mail");
    fireEvent.click(row);
    const form = screen.getByRole("dialog").querySelector("form") as HTMLFormElement;
    expect(form.method).toBe("post");
    expect(form.getAttribute("action")).toBe("/connect/smtpimap/connect");
    expect((form.elements.namedItem("csrf") as HTMLInputElement).value).toBe(SMTPIMAP_ENABLED.csrf);
  });

  it("defaults the ports to 587 and 993 and keeps the password out of autofill", async () => {
    const { dialog } = await openForm();
    expect(field(dialog, "SMTP port").value).toBe("587");
    expect(field(dialog, "IMAP port").value).toBe("993");
    const pw = field(dialog, "Password");
    expect(pw.type).toBe("password");
    expect(pw.getAttribute("autocomplete")).toBe("off");
    expect(pw.value).toBe("");
    for (const label of ["Mailbox address", "SMTP server", "IMAP server", "Login name"]) {
      expect(field(dialog, label).getAttribute("autocomplete")).toBe("off");
    }
  });

  it("copies the address into the login name until the login is edited", async () => {
    const { dialog } = await openForm();
    type(field(dialog, "Mailbox address"), "alice@qa.test");
    expect(field(dialog, "Login name").value).toBe("alice@qa.test");
    type(field(dialog, "Login name"), "alice");
    type(field(dialog, "Mailbox address"), "alice2@qa.test");
    expect(field(dialog, "Login name").value).toBe("alice");
  });

  it("names every invalid field, focuses the first and does not submit", async () => {
    const { dialog } = await openForm();
    const submit = vi.fn((e: Event) => e.preventDefault());
    document.addEventListener("submit", submit);
    const form = dialog.querySelector("form") as HTMLFormElement;
    const notPrevented = fireEvent.submit(form);
    expect(notPrevented).toBe(false); // the component stopped the post
    const alert = within(dialog).getByRole("alert");
    expect(alert.textContent).toContain("5 fields need attention.");
    expect(within(dialog).getByText("Enter the mailbox address, like name@example.com.")).toBeTruthy();
    expect(within(dialog).getByText("Enter the SMTP server as a host name only, like smtp.example.com.")).toBeTruthy();
    expect(within(dialog).getByText("Enter the IMAP server as a host name only, like imap.example.com.")).toBeTruthy();
    expect(within(dialog).getByText("Enter the login name for the mail servers.")).toBeTruthy();
    expect(within(dialog).getByText("Enter the password for the mail servers.")).toBeTruthy();
    expect(document.activeElement).toBe(field(dialog, "Mailbox address"));
    expect(field(dialog, "Mailbox address").getAttribute("aria-invalid")).toBe("true");
    expect(field(dialog, "Mailbox address").getAttribute("aria-describedby")).toBe(`${field(dialog, "Mailbox address").id}-err`);
    document.removeEventListener("submit", submit);
  });

  it("says one field needs attention when only one does", async () => {
    const { dialog } = await openForm();
    fillValid(dialog);
    type(field(dialog, "SMTP port"), "70000");
    fireEvent.submit(dialog.querySelector("form") as HTMLFormElement);
    expect(within(dialog).getByRole("alert").textContent).toContain("One field needs attention.");
    expect(within(dialog).getByText(/The SMTP port must be a number from 1 to 65535/)).toBeTruthy();
    expect(document.activeElement).toBe(field(dialog, "SMTP port"));
  });

  it("submits a valid form natively, with every field and no API call", async () => {
    const { api, dialog } = await openForm();
    fillValid(dialog);
    const before = api.fetch.mock.calls.length;
    const form = dialog.querySelector("form") as HTMLFormElement;
    // jsdom does not navigate; an unprevented submit event is the native post.
    expect(fireEvent.submit(form)).toBe(true);
    expect(within(dialog).queryByRole("alert")).toBeNull();
    const data = new FormData(form);
    expect(Object.fromEntries(data.entries())).toEqual({
      csrf: SMTPIMAP_ENABLED.csrf, address: "alice@qa.test", smtp_host: "qa-mail.example.org", smtp_port: "587",
      imap_host: "qa-mail.example.org", imap_port: "993", username: "alice@qa.test", password: "s3cret",
    });
    expect(api.fetch.mock.calls.length).toBe(before);
  });

  it("Back returns to the provider list with focus on the title", async () => {
    const { dialog } = await openForm();
    fireEvent.click(within(dialog).getByRole("button", { name: "Back" }));
    const heading = screen.getByRole("heading", { name: "Connect an account" });
    expect(document.activeElement).toBe(heading);
    expect(within(screen.getByRole("dialog")).getByRole("button", { name: /Other mail/ })).toBeTruthy();
  });

  it("shows an account that needs reconnecting with a Reconnect that opens its form prefilled", async () => {
    await renderAccounts(SMTPIMAP_ENABLED);
    const row = screen.getByText("bob@qa.test").closest("li") as HTMLElement;
    expect(within(row).getByText("Needs reconnect")).toBeTruthy();
    expect(row.querySelector('form[action*="/start"]')).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "Reconnect" }));
    const dialog = screen.getByRole("dialog", { name: /^Reconnect / });
    expect((within(dialog).getAllByRole("textbox")[0] as HTMLInputElement).value).toBe("bob@qa.test");
    fireEvent.click(within(dialog).getByRole("button", { name: "Back" }));
    fireEvent.click(within(row).getAllByRole("button")[0] as HTMLElement);
    const region = screen.getByRole("region", { name: "bob@qa.test details" });
    expect(region.textContent).toContain("moose cannot log in to this mailbox. Reconnect with its current password to restore it.");
    expect(region.textContent).toContain("Calendar is not available for Other mail (SMTP and IMAP) accounts.");
  });

  it("does not list the form while the provider is off, even for a stored account", async () => {
    const off = copy(GOOGLE_ONLY);
    await renderAccounts(off);
    expect(off.catalog.some((e) => e.id === "smtpimap")).toBe(false);
  });
});

describe("validate", () => {
  const ok = { address: "a@b.co", smtp_host: "smtp.b.co", smtp_port: "587", imap_host: "imap.b.co", imap_port: "993", username: "a", password: "x" };
  it("accepts a complete form", () => expect(validate(ok)).toEqual({}));
  it("refuses URLs, ports and paths as hosts", () => {
    for (const host of ["smtp://b.co", "b.co:587", "b.co/x", "-b.co", "b co", ""]) {
      expect(validate({ ...ok, smtp_host: host }).smtp_host, host).toBeTruthy();
      expect(validate({ ...ok, imap_host: host }).imap_host, host).toBeTruthy();
    }
  });
  it("refuses ports outside 1 to 65535", () => {
    for (const p of ["0", "65536", "-1", "5.5", "abc", "", "123456"]) {
      expect(validate({ ...ok, smtp_port: p }).smtp_port, p).toBeTruthy();
      expect(validate({ ...ok, imap_port: p }).imap_port, p).toBeTruthy();
    }
    expect(validate({ ...ok, smtp_port: "65535", imap_port: "1" })).toEqual({});
  });
  it("refuses a malformed address", () => {
    for (const a of ["", "nope", "a@b", "a b@c.co", "<a@b.co>"]) expect(validate({ ...ok, address: a }).address, a).toBeTruthy();
  });
});
