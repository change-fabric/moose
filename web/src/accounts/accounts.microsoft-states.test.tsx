import { describe, expect, it } from "vitest";
import { fireEvent, screen, within } from "@testing-library/react";
import { GOOGLE_ONLY, MICROSOFT_ENABLED } from "./__fixtures__";
import { renderAccounts } from "./harness";

// Microsoft's states must render from the catalog on a deployment that enables
// it, whatever provider set the matrix leg is running. Nothing here is Google.
const open = (address: string) => {
  const row = screen.getByText(address).closest("li") as HTMLElement;
  fireEvent.click(within(row).getAllByRole("button")[0] as HTMLElement);
  return screen.getByRole("region", { name: `${address} details` });
};

describe("microsoft enabled", () => {
  it("shows ReadOnly send honestly, with no way to enable it", async () => {
    await renderAccounts(MICROSOFT_ENABLED);
    const region = open("pat@contoso.example");
    const send = within(region).getByRole("heading", { name: "Send email" }).closest("li") as HTMLElement;
    expect(within(send).getByText("Read only")).toBeTruthy();
    expect(within(send).queryByRole("button")).toBeNull();
    expect(within(region).getByText(/Send is read only\./)).toBeTruthy();
    expect(within(region).getByText(/can be read, but drafts and sending are not available/)).toBeTruthy();
  });

  it("tells a work or school tenant from a personal account", async () => {
    await renderAccounts(MICROSOFT_ENABLED);
    expect(within(open("pat@contoso.example")).getByText(/Work or school account\./)).toBeTruthy();
    expect(within(open("pat@outlook.example")).getByText(/Personal account\./)).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "pat@outlook.example details" })).queryByText(/Work or school account\./)).toBeNull();
    // An ordinary Microsoft account can enable send like any other provider.
    expect(within(screen.getByRole("region", { name: "pat@outlook.example details" })).getByRole("button", { name: "Enable sending" })).toBeTruthy();
  });

  it("explains admin consent in the picker, from the catalog", async () => {
    await renderAccounts(MICROSOFT_ENABLED);
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    const dialog = screen.getByRole("dialog");
    const ms = within(dialog).getByRole("button", { name: /Microsoft/ });
    expect(ms.getAttribute("aria-disabled")).toBeNull();
    fireEvent.click(ms);
    expect(within(dialog).getByText(/Your organization needs to approve moose\./)).toBeTruthy();
    expect(within(dialog).getByText(/Work or school account\./)).toBeTruthy();
    expect(within(dialog).getByText(/Personal account\./)).toBeTruthy();
  });

  it("carries no Google wording on a Microsoft account", async () => {
    await renderAccounts(MICROSOFT_ENABLED);
    for (const a of ["pat@contoso.example", "pat@outlook.example"]) {
      const text = open(a).textContent ?? "";
      expect(text).not.toMatch(/google|gmail/i);
    }
  });
});

describe("microsoft off (google-only deployment)", () => {
  it("shows a stored Microsoft account as turned off, with nothing to click", async () => {
    await renderAccounts(GOOGLE_ONLY);
    const region = open("pat@contoso.example");
    expect(within(region).getAllByText("Provider turned off").length).toBeGreaterThan(0);
    expect(within(region).queryByRole("button", { name: /Enable sending|Grant|Reconnect/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(within(screen.getByRole("dialog")).getByRole("button", { name: /Microsoft/ }).getAttribute("aria-disabled")).toBe("true");
  });
});
