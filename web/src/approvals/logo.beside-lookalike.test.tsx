import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { ViewBody } from "./ViewBody";
import { view } from "./__fixtures__";

// The server decides whether the logo may stand beside the address; the
// workspace shows what it is given. Both fixtures come from an account that
// has a logo.
describe("account logo beside a look-alike warning", () => {
  it("shows the logo when the other account only shares the display name", () => {
    render(<ViewBody view={view("namesake-logo")} />);
    const from = screen.getByRole("group", { name: /^Sending account/ });
    expect(within(from).getByRole("img", { name: "Account logo" }).getAttribute("src")).toBe("/connect/api/accounts/acc_work/logo/logo1");
    const card = screen.getByRole("group", { name: "Look-alike of Namesake" });
    expect(card.querySelector(".warn-title")?.textContent).toMatch(/your other account Namesake: same display name\.$/);
  });

  it("keeps the letter when another account has a look-alike address", () => {
    render(<ViewBody view={view("lookalike-ack")} />);
    const from = screen.getByRole("group", { name: /^Sending account/ });
    expect(within(from).queryByRole("img", { name: "Account logo" })).toBeNull();
    expect(within(from).getByText("W")).toBeTruthy();
    screen.getByRole("group", { name: "Look-alike of Typo" });
  });
});
