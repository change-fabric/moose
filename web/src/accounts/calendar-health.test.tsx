import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { GOOGLE_ONLY } from "./__fixtures__";
import { AccountRow } from "./AccountRow";
import type { Account } from "./types";

const healthy = GOOGLE_ONLY.accounts.find((a) => a.capabilities.some((c) => c.id === "calendar" && c.state === "granted"))!;
const reconnect = { id: "reconnect", label: "Reconnect" };
const broken: Account = {
  ...healthy,
  attention: true,
  status_label: "Calendar needs reconnect",
  actions: [reconnect],
  capabilities: healthy.capabilities.map((c) =>
    c.id === "calendar" ? { ...c, state: "needs_reconnect", summary: "Needs reconnect", note: "The provider refused moose.", actions: [reconnect] } : c,
  ),
};
const show = (account: Account) =>
  render(<AccountRow account={account} entry={GOOGLE_ONLY.catalog.find((e) => e.id === account.provider)} presets={GOOGLE_ONLY.presets} csrf="t" onChange={() => {}} />);

describe("a calendar that needs reconnecting", () => {
  it("offers Reconnect on the closed row, and on the calendar line once open", () => {
    show(broken);
    expect(screen.getByText("Calendar: Needs reconnect")).toBeTruthy();
    expect(screen.getByText("Read email: Working")).toBeTruthy();
    expect(screen.getAllByRole("button", { name: "Reconnect" })).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { expanded: false }));
    const button = screen.getByRole("button", { name: "Reconnect" });
    const line = button.closest("li.cap") as HTMLElement;
    expect(within(line).getByRole("heading", { name: "Calendar" })).toBeTruthy();
    expect(within(line).getByText("Once reconnected, Claude can read and manage this calendar.")).toBeTruthy();
    const form = button.closest("form")!;
    expect(form.getAttribute("action")).toBe("/connect/google/start");
    expect((form.elements.namedItem("account_id") as HTMLInputElement).value).toBe(broken.id);
  });

  it("keeps Reconnect a plain button on a healthy account", () => {
    show(healthy);
    expect(screen.queryByRole("button", { name: /Reconnect/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    expect(screen.getByRole("button", { name: "Reconnect with Google" }).className).toBe("btn");
  });
});
