import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { navigate } from "./nav";
import { ProviderMark } from "./ProviderMark";
import { activeFixture, activeSet } from "./__fixtures__";
import { renderAccounts } from "./harness";

const fix = activeFixture();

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
      activeSet() === "google,smtpimap" ? ["Google", "Microsoft", "Other mail (SMTP and IMAP)", "Proton Mail"] : ["Google", "Microsoft", "Proton Mail"],
    );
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
    document.removeEventListener("submit", submit);
  });

  it("posts an active provider as a top-level form with the CSRF token", async () => {
    const { dialog } = await openPicker();
    const google = within(dialog).getByRole("button", { name: /Google/ });
    const form = google.closest("form") as HTMLFormElement;
    expect(form.method).toBe("post");
    expect(form.getAttribute("action")).toBe("/connect/google/start");
    expect((form.elements.namedItem("csrf") as HTMLInputElement).value).toBe(fix.csrf);
    expect(google.textContent).toContain("Mail and calendar");
  });

  it("follows the catalog for Microsoft and never for Proton", async () => {
    const { dialog } = await openPicker();
    const ms = within(dialog).getByRole("button", { name: /Microsoft/ });
    if (activeSet() === "google,microsoft") {
      expect(ms.getAttribute("aria-disabled")).toBeNull();
      expect(ms.closest("form")?.getAttribute("action")).toBe("/connect/microsoft/start");
    } else {
      expect(ms.getAttribute("aria-disabled")).toBe("true");
    }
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

  it("names this page's own address beside the unverified-app step, for the owner to compare", async () => {
    const { dialog } = await openPicker();
    const step = within(dialog).getByText(/Unverified app warning/).closest("p") as HTMLElement;
    expect(step.textContent).toContain(`This page's address: ${window.location.host}`);
    expect(window.location.host).not.toBe("");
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
