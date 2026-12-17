import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { view } from "../approvals/__fixtures__";
import { ViewBody } from "../approvals/ViewBody";
import { activeFixture, copy } from "./__fixtures__";
import { renderAccounts, type Routes } from "./harness";
import type { Account, AccountsResponse } from "./types";

const address = "dana@gmail.example";
const PUT = "PUT /connect/api/accounts/:id/logo";
const DELETE = "DELETE /connect/api/accounts/:id/logo";

function withLogo(logo?: string): AccountsResponse {
  const fix = copy(activeFixture());
  (fix.accounts.find((a) => a.address === address) as Account).logo = logo;
  return fix;
}
const dana = (logo?: string) => withLogo(logo).accounts.find((a) => a.address === address);

async function open(logo?: string, routes: Routes = {}) {
  const api = await renderAccounts(withLogo(logo), routes);
  const row = screen.getByText(address).closest("li") as HTMLElement;
  const toggle = within(row).getAllByRole("button")[0] as HTMLElement;
  fireEvent.click(toggle);
  const file = within(row).getByLabelText(`Logo file for ${address}`, { selector: "input" }) as HTMLInputElement;
  const pick = (f: File) => fireEvent.change(file, { target: { files: [f] } });
  return { api, row, toggle, file, pick };
}
const png = (bytes = 10) => new File([new Uint8Array(bytes)], "logo.png", { type: "image/png" });

describe("account logo", () => {
  it("shows the letter on the color when there is none, and offers only Add", async () => {
    const { row, toggle, file } = await open();
    expect(toggle.querySelector(".swatch")?.textContent).toBe("D");
    expect(within(row).queryByRole("img", { name: /logo/i })).toBeNull();
    expect(within(row).getByRole("button", { name: "Add logo" })).toBeTruthy();
    expect(within(row).queryByRole("button", { name: "Remove logo" })).toBeNull();
    expect(file.accept).toBe("image/png,image/jpeg,image/webp");
  });

  it("sends the file itself with the token, then shows the stored logo inside the color", async () => {
    const { api, row, toggle, pick } = await open(undefined, { [PUT]: () => ({ body: { account: dana("new1") } }) });
    const f = png();
    pick(f);
    await within(row).findByText("Logo saved.");
    const [w] = api.writes();
    expect(w?.body).toBe(f);
    expect(w?.csrf).toBe(withLogo().csrf);
    const img = within(toggle).getByRole("img", { name: "Account logo" });
    expect(img.getAttribute("src")).toBe("/connect/api/accounts/acct-sending/logo/new1");
    // The color and its pattern stay around the logo.
    expect((img.closest(".swatch") as HTMLElement).style.getPropertyValue("--swatch")).toBe("#4269b1");
    expect(within(row).getByRole("img", { name: `Current logo of ${address}` })).toBeTruthy();
    expect(within(row).getByRole("button", { name: "Replace logo" })).toBeTruthy();
  });

  it("says why a file was refused and changes nothing", async () => {
    const { row, toggle, pick } = await open(undefined, {
      [PUT]: () => ({ status: 415, body: { error: { code: "logo_type", message: "Choose a PNG, JPEG or WebP image." } } }),
    });
    pick(new File(["<svg/>"], "logo.svg", { type: "image/svg+xml" }));
    expect((await within(row).findByRole("alert")).textContent).toContain("Choose a PNG, JPEG or WebP image.");
    expect(toggle.querySelector("img.logo")).toBeNull();
  });

  it("refuses a file over the limit without sending it", async () => {
    const { api, row, pick } = await open();
    pick(png(2 * 1024 * 1024 + 1));
    expect((await within(row).findByRole("alert")).textContent).toContain("over 2 MB");
    expect(api.writes()).toHaveLength(0);
  });

  it("does nothing when the chooser is dismissed", async () => {
    const { api, file } = await open();
    fireEvent.change(file, { target: { files: [] } });
    expect(api.writes()).toHaveLength(0);
  });

  it("removes the logo, keeps focus in the section and says so", async () => {
    const { api, row, toggle } = await open("old1", { [DELETE]: () => ({ body: { account: dana() } }) });
    fireEvent.click(within(row).getByRole("button", { name: "Remove logo" }));
    await within(row).findByText("Logo removed.");
    expect(api.writes().map((c) => c.method)).toEqual(["DELETE"]);
    expect(toggle.querySelector(".swatch")?.textContent).toBe("D");
    expect(document.activeElement).toBe(within(row).getByRole("button", { name: "Add logo" }));
  });

  it("falls back to the letter when the logo cannot load, and tries a new one", async () => {
    const { row, toggle, pick } = await open("gone", { [PUT]: () => ({ body: { account: dana("new2") } }) });
    fireEvent.error(within(toggle).getByRole("img", { name: "Account logo" }));
    expect(toggle.querySelector(".swatch")?.textContent).toBe("D");
    pick(png());
    await within(row).findByText("Logo saved.");
    expect(within(toggle).getByRole("img", { name: "Account logo" }).getAttribute("src")).toContain("/logo/new2");
  });

  it("names the logo in what disconnecting deletes", async () => {
    const { row } = await open("old1");
    expect(within(row).getByText(/tokens and the logo for dana@gmail\.example/)).toBeTruthy();
  });
});

describe("the FROM banner", () => {
  const banner = (logo?: string) => {
    const v = view("mail-single");
    if (v.from) v.from.logo = logo;
    render(<ViewBody view={v} />);
    return { group: screen.getByRole("group", { name: v.from?.region }), from: v.from! };
  };

  it("shows the logo beside the address, which it never replaces", async () => {
    const { group, from } = banner("l1");
    expect(within(group).getByRole("img", { name: "Account logo" }).getAttribute("src")).toBe(`/connect/api/accounts/${from.account_id}/logo/l1`);
    expect(group.querySelector(".from-addr")?.textContent).toBe(from.address);
    expect(group.querySelector(".from-sub")?.textContent).toContain(from.color_name);
  });

  it("shows the letter without one", async () => {
    const { group, from } = banner();
    await waitFor(() => expect(group.querySelector(".swatch")?.textContent).toBe(from.monogram));
    expect(within(group).queryByRole("img")).toBeNull();
  });
});
