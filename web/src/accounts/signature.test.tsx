import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { activeFixture, copy } from "./__fixtures__";
import { renderAccounts, type Routes } from "./harness";
import { MAX_SIGNATURE } from "./SignatureEditor";
import type { Account, AccountsResponse } from "./types";

const address = "dana@gmail.example";
const PUT = "PUT /connect/api/accounts/:id/signature";

function withSignature(signature?: string): AccountsResponse {
  const fix = copy(activeFixture());
  (fix.accounts.find((a) => a.address === address) as Account).signature = signature;
  return fix;
}
const dana = (signature?: string) => withSignature(signature).accounts.find((a) => a.address === address);

async function open(signature?: string, routes: Routes = {}) {
  const api = await renderAccounts(withSignature(signature), routes);
  const row = screen.getByText(address).closest("li") as HTMLElement;
  fireEvent.click(within(row).getAllByRole("button")[0] as HTMLElement);
  const box = within(row).getByRole("textbox", { name: /Plain text added under every message/ }) as HTMLTextAreaElement;
  const save = within(row).getByRole("button", { name: "Save signature" }) as HTMLButtonElement;
  return { api, row, box, save };
}

describe("account signature", () => {
  it("shows the stored signature in the expanded row, with Save off until it changes", async () => {
    const { box, save } = await open("Dana\nACME");
    expect(box.value).toBe("Dana\nACME");
    expect(save.disabled).toBe(true);
    fireEvent.change(box, { target: { value: "Dana D." } });
    expect(save.disabled).toBe(false);
  });

  it("saves with the CSRF token and shows what the server stored", async () => {
    const { api, row, box, save } = await open(undefined, { [PUT]: () => ({ body: { account: dana("Dana D.\nACME") } }) });
    fireEvent.change(box, { target: { value: "Dana D.  \nACME\n" } });
    fireEvent.click(save);
    await within(row).findByText("Signature saved.");
    const [w] = api.writes();
    expect(w?.url).toBe("/connect/api/accounts/acct-sending/signature");
    expect(w?.body).toEqual({ signature: "Dana D.  \nACME\n" });
    expect(w?.csrf).toBe(withSignature().csrf);
    expect(box.value).toBe("Dana D.\nACME");
  });

  it("refuses a signature over the limit without sending it", async () => {
    const { api, row, box, save } = await open();
    fireEvent.change(box, { target: { value: "x".repeat(MAX_SIGNATURE + 1) } });
    expect(box.getAttribute("aria-invalid")).toBe("true");
    fireEvent.click(save);
    expect(within(row).getByRole("alert").textContent).toContain(`${MAX_SIGNATURE} characters`);
    expect(api.writes()).toHaveLength(0);
  });

  it("shows the server's refusal", async () => {
    const { row, box, save } = await open(undefined, {
      [PUT]: () => ({ status: 400, body: { error: { code: "invalid_signature", message: "Keep the signature to 1000 characters of plain text." } } }),
    });
    fireEvent.change(box, { target: { value: "a" } });
    fireEvent.click(save);
    expect((await within(row).findByRole("alert")).textContent).toContain("plain text");
  });
});
