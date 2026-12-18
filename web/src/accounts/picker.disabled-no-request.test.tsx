import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { navigate } from "./nav";
import { ProviderMark } from "./ProviderMark";
import { activeFixture, activeSet } from "./__fixtures__";
import { renderAccounts } from "./harness";

const fix = activeFixture();

// withCalendarOnly is the fixture plus the Google calendar-only entry, which
// the server lists only when the calendar profile is on.
function withCalendarOnly() {
  const withCal = JSON.parse(JSON.stringify(fix)) as typeof fix;
  withCal.catalog.splice(1, 0, {
    id: "google_calendar",
    label: "Google calendar only",
    availability: "active",
    mark: "",
    capabilities: { read: false, send: "unsupported", calendar: true },
    help: "",
    states: [
      { id: "unverified_app", kind: "auth", title: "Unverified app warning", help: "Check." },
      { id: "google_403", kind: "auth", title: "Google shows a 403 access denied page", help: "Owner checks consent." },
    ],
  } as never);
  return withCal;
}

async function openPicker() {
  const api = await renderAccounts(fix);
  const connect = screen.getByRole("button", { name: "Connect" });
  connect.focus();
  fireEvent.click(connect);
  return { api, connect, dialog: screen.getByRole("dialog", { name: "Connect an account" }) };
}

describe("provider picker", () => {
  it("lists providers from the catalog in order, with focus on the title", async () => {
    const { dialog } = await openPicker();
    expect(document.activeElement).toBe(within(dialog).getByRole("heading", { name: "Connect an account" }));
    const names = Array.from(dialog.querySelectorAll(".provider-name")).map((e) => e.textContent);
    expect(names).toEqual(fix.catalog.map((e) => e.label));
    expect(names).toEqual(
      activeSet() === "google,smtpimap" ? ["Google", "Other mail (SMTP and IMAP)", "Microsoft", "Proton Mail"] : ["Google", "Microsoft", "Proton Mail"],
    );
    // Active providers come first, coming-soon ones last, in the catalog's order.
    const flags = fix.catalog.map((e) => e.availability === "active");
    expect(flags).toEqual([...flags].sort((a, b) => Number(b) - Number(a)));
    // Tab order: the providers, then Close.
    const stops = Array.from(dialog.querySelectorAll<HTMLElement>("button, a[href]")).map((b) => b.textContent);
    expect(stops[stops.length - 1]).toBe("Close");
  });

  it("makes no request and goes nowhere when a coming-soon row is clicked", async () => {
    const { api, dialog } = await openPicker();
    const before = api.fetch.mock.calls.length;
    const submit = vi.fn();
    document.addEventListener("submit", submit);
    const disabled = within(dialog)
      .getAllByRole("button")
      .filter((b) => b.getAttribute("aria-disabled") === "true");
    // Proton is always coming soon; Microsoft unless email.microsoft.enabled.
    expect(disabled.length).toBe(activeSet() === "google,microsoft" ? 1 : 2);
    for (const b of disabled) {
      expect(b.textContent).toContain("Coming soon");
      expect(b.closest("form")).toBeNull();
      fireEvent.click(b);
      fireEvent.keyDown(b, { key: "Enter" });
    }
    expect(api.fetch.mock.calls.length).toBe(before);
    expect(submit).not.toHaveBeenCalled();
    expect(navigate).not.toHaveBeenCalled();
    expect(within(dialog).getByRole("heading", { name: "Connect an account" })).toBeTruthy();
    document.removeEventListener("submit", submit);
  });

  it("keeps the list to a logo, a name and one short subtitle, with no disclaimer text", async () => {
    const { dialog } = await openPicker();
    for (const li of Array.from(dialog.querySelectorAll(".providers li"))) {
      expect(li.querySelectorAll("p").length).toBe(0);
      expect(li.querySelector(".provider-sub")?.textContent ?? "").toMatch(/^(Mail and calendar|Mail|Calendar only|Coming soon)$/);
    }
    expect(dialog.textContent ?? "").not.toMatch(/Unverified app|403|Bridge|click Advanced/i);
  });

  it("opens a short step for an active provider and posts only from Continue", async () => {
    const { dialog } = await openPicker();
    expect(dialog.querySelector("form")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: /Google/ }));
    expect(document.activeElement).toBe(within(dialog).getByRole("heading", { name: "Connect Google" }));
    const form = dialog.querySelector("form") as HTMLFormElement;
    expect(form.method).toBe("post");
    expect(form.getAttribute("action")).toBe("/connect/google/start");
    expect((form.elements.namedItem("csrf") as HTMLInputElement).value).toBe(fix.csrf);
    expect(within(dialog).getByRole("button", { name: "Continue" }).getAttribute("type")).toBe("submit");
    expect(within(dialog).getByText("You will go to Google to approve access, then come back here.")).toBeTruthy();
  });

  it("Back returns to the list with focus on the heading", async () => {
    const { dialog } = await openPicker();
    fireEvent.click(within(dialog).getByRole("button", { name: /Google/ }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Back" }));
    expect(within(dialog).getByRole("heading", { name: "Connect an account" })).toBe(document.activeElement);
    expect(within(dialog).getByRole("button", { name: /Google/ })).toBeTruthy();
  });

  it("closes the sheet on Escape from a step and returns focus to Connect", async () => {
    const { connect, dialog } = await openPicker();
    fireEvent.click(within(dialog).getByRole("button", { name: /Google/ }));
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(connect);
  });

  it("gives a coming-soon row its words as accessible text, not only dimming", async () => {
    const { dialog } = await openPicker();
    const proton = within(dialog).getByRole("button", { name: /Proton Mail.*Coming soon/ });
    expect(proton.getAttribute("aria-disabled")).toBe("true");
  });

  it("follows the catalog for Microsoft and never for Proton", async () => {
    const { dialog } = await openPicker();
    const ms = within(dialog).getByRole("button", { name: /Microsoft/ });
    if (activeSet() === "google,microsoft") {
      expect(ms.getAttribute("aria-disabled")).toBeNull();
      fireEvent.click(ms);
      expect(dialog.querySelector("form")?.getAttribute("action")).toBe("/connect/microsoft/start");
    } else {
      expect(ms.getAttribute("aria-disabled")).toBe("true");
    }
  });

  it("shows Proton as a text-only coming-soon row", async () => {
    const { dialog } = await openPicker();
    const proton = within(dialog).getByRole("button", { name: /Proton Mail/ });
    expect(proton.getAttribute("aria-disabled")).toBe("true");
    expect(proton.closest("form")).toBeNull();
    // Proton shows its own logomark, not the empty dashed placeholder.
    expect(proton.querySelector("img.mark")).not.toBeNull();
    expect(proton.querySelector(".mark-none")).toBeNull();
    // Vendor marks are plain images in their own colors, never dimmed by a class.
    for (const img of Array.from(dialog.querySelectorAll("img"))) expect(img.className).toBe("mark");
  });

  it("closes on Escape and returns focus to Connect", async () => {
    const { connect, dialog } = await openPicker();
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(connect);
  });

  it("closes from the Close button", async () => {
    const { connect, dialog } = await openPicker();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(connect);
  });

  it("keeps the unverified-app address check visible in the step, with the full text and this page's address", async () => {
    const { dialog } = await openPicker();
    fireEvent.click(within(dialog).getByRole("button", { name: /Google/ }));
    const line = within(dialog).getByText(/If Google says the app is unverified/).closest("p") as HTMLElement;
    expect(line.closest("details")).toBeNull();
    expect(line.textContent).toContain(`This page's address: ${window.location.host}`);
    expect(window.location.host).not.toBe("");
    const more = dialog.querySelector("details") as HTMLDetailsElement;
    expect(more.open).toBe(false);
    expect(within(more).getByText(/Unverified app warning\./)).toBeTruthy();
    expect(within(more).getByText(/note the address of this page/)).toBeTruthy();
    expect(more.querySelector("summary")?.textContent).toBe("Full address check and what to expect");
  });

  it("never shows the Google 403 guidance in a step", async () => {
    await renderAccounts(withCalendarOnly());
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: /Google calendar only/ }));
    expect(screen.getByRole("dialog").textContent).not.toMatch(/403|access denied/i);
  });

  it("says the calendar-only entry offers calendar only, never mail", async () => {
    await renderAccounts(withCalendarOnly());
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    const row = within(screen.getByRole("dialog")).getByRole("button", { name: /Google calendar only/ });
    expect(row.querySelector(".provider-sub")?.textContent).toBe("Calendar only");
  });

  it("an empty mark still renders the placeholder tile", () => {
    render(<ProviderMark name="" />);
    expect(screen.getByTestId("mark-placeholder").className).toContain("mark-none");
  });

  it("the Proton row shows an image mark, not the placeholder", async () => {
    const { dialog } = await openPicker();
    const proton = within(dialog).getByRole("button", { name: /Proton Mail/ });
    expect(within(proton).queryByTestId("mark-placeholder")).toBeNull();
    expect(proton.querySelector("img.mark")).not.toBeNull();
  });
});
