import { describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import { activeFixture, copy } from "./__fixtures__";
import { renderAccounts } from "./harness";

const row = (address: string) => screen.getByText(address).closest("li") as HTMLElement;

describe("capability chips", () => {
  it("chips follow account services", async () => {
    const fix = copy(activeFixture());
    const a = fix.accounts[0]!;
    fix.accounts = [{ ...a, services: ["calendar"] }];
    await renderAccounts(fix);
    const r = within(row(a.address));
    expect(r.queryByText(/^Read email:/)).toBeNull();
    expect(r.queryByText(/^Send email:/)).toBeNull();
    expect(r.getByText(/^Calendar:/)).toBeTruthy();
  });

  it("keeps every chip on a mail account", async () => {
    const fix = copy(activeFixture());
    const a = fix.accounts[0]!;
    fix.accounts = [{ ...a, services: ["mail"] }];
    await renderAccounts(fix);
    const r = within(row(a.address));
    expect(r.getByText(/^Read email:/)).toBeTruthy();
    expect(r.getByText(/^Calendar:/)).toBeTruthy();
  });
});
