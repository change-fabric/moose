import { describe, expect, it } from "vitest";
import { act, fireEvent, screen, within } from "@testing-library/react";
import { GOOGLE_ONLY } from "./__fixtures__";
import { renderAccounts } from "./harness";

const violate = (effectiveDirective: string, disposition = "enforce") =>
  act(() => void document.dispatchEvent(Object.assign(new Event("securitypolicyviolation"), { effectiveDirective, disposition })));

describe("a provider hop the browser blocks", () => {
  it("closes the picker and shows a focused way to load the page again", async () => {
    await renderAccounts(GOOGLE_ONLY);
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    violate("form-action");
    expect(screen.queryByRole("dialog")).toBeNull();
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("No account was connected");
    const again = within(alert).getByRole("link", { name: "Load the page again" });
    expect(again.getAttribute("href")).toBe("/connect/google");
    expect(document.activeElement).toBe(again);

    // A second try without loading the page brings the owner back to it.
    screen.getByRole("button", { name: "Connect" }).focus();
    violate("form-action");
    expect(document.activeElement).toBe(screen.getByRole("link", { name: "Load the page again" }));
  });

  it("replaces the notice of an earlier connect", async () => {
    await renderAccounts({ ...GOOGLE_ONLY, notice: "Connected a@example.com." });
    expect(screen.getByText("Connected a@example.com.")).toBeTruthy();
    violate("form-action");
    expect(screen.queryByText("Connected a@example.com.")).toBeNull();
    expect(screen.getByRole("alert")).toBeTruthy();
  });

  it("says nothing about any other violation", async () => {
    await renderAccounts(GOOGLE_ONLY);
    violate("img-src");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("ignores a report-only policy, which blocks nothing", async () => {
    await renderAccounts(GOOGLE_ONLY);
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    violate("form-action", "report");
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
