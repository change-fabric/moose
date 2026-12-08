import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { activeFixture, copy } from "./__fixtures__";
import { renderAccounts, tabStops } from "./harness";

const fix = activeFixture();
const address = "dana@gmail.example";

async function openCustom(routes = {}) {
  const api = await renderAccounts(fix, routes);
  const row = screen.getByText(address).closest("li") as HTMLElement;
  fireEvent.click(within(row).getAllByRole("button")[0] as HTMLElement);
  const plus = screen.getByRole("button", { name: "Custom color" });
  plus.focus();
  fireEvent.click(plus);
  const dialog = screen.getByRole("dialog", { name: "Custom color" });
  return { api, plus, dialog, row };
}
const blueDot = () => screen.getByRole("radio", { name: "Blue" }).querySelector(".swatch") as HTMLElement;

describe("custom color", () => {
  it("opens on the hex field with the current color and a visible label", async () => {
    const { dialog, plus } = await openCustom();
    const hex = within(dialog).getByLabelText("Hex color") as HTMLInputElement;
    expect(document.activeElement).toBe(hex);
    expect(hex.value).toBe("#4269B1");
    expect(plus.getAttribute("aria-expanded")).toBe("true");
    // Focus order: hex field, native input, Apply, Cancel.
    expect(tabStops(dialog).map((el) => (el as HTMLInputElement).type === "color" ? "native" : (el.getAttribute("id") ? "hex" : el.textContent))).toEqual(["hex", "native", "Apply color", "Cancel"]);
  });

  it("previews live and changes nothing until Apply", async () => {
    const { dialog } = await openCustom();
    const hex = within(dialog).getByLabelText("Hex color");
    fireEvent.change(hex, { target: { value: "#112233" } });
    expect(dialog.querySelector(".preview")?.textContent).toContain("#112233");
    expect((within(dialog).getByLabelText("Pick a color") as HTMLInputElement).value).toBe("#112233");
    expect(blueDot().style.getPropertyValue("--swatch")).toBe("#4269b1");
  });

  it("Cancel stores nothing and returns focus to the plus swatch", async () => {
    const { api, dialog, plus } = await openCustom();
    fireEvent.change(within(dialog).getByLabelText("Hex color"), { target: { value: "#112233" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog", { name: "Custom color" })).toBeNull();
    expect(document.activeElement).toBe(plus);
    expect(api.writes()).toHaveLength(0);
    expect(screen.getByRole("radio", { name: "Blue" }).getAttribute("aria-checked")).toBe("true");
  });

  it("Escape cancels the same way", async () => {
    const { api, dialog, plus } = await openCustom();
    fireEvent.change(within(dialog).getByLabelText("Hex color"), { target: { value: "#112233" } });
    fireEvent.keyDown(within(dialog).getByLabelText("Hex color"), { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Custom color" })).toBeNull();
    expect(document.activeElement).toBe(plus);
    expect(api.writes()).toHaveLength(0);
  });

  it("refuses a bad hex with text next to the field and sends nothing", async () => {
    const { api, dialog } = await openCustom();
    const hex = within(dialog).getByLabelText("Hex color");
    fireEvent.change(hex, { target: { value: "#12" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply color" }));
    const err = within(dialog).getByRole("alert");
    expect(err.textContent).toContain("Enter a color like #3A6EA5.");
    expect(hex.getAttribute("aria-invalid")).toBe("true");
    expect(hex.getAttribute("aria-describedby")).toContain(err.id);
    expect(document.activeElement).toBe(hex);
    expect(api.writes()).toHaveLength(0);
  });

  it("Apply stores the lowercase hex, closes and shows the returned color", async () => {
    const dana = copy(fix.accounts.find((a) => a.id === "acct-sending")!);
    dana.color = { ...dana.color, hex: "#3a6ea5", name: "Custom", preset: false };
    const { api, plus } = await openCustom({ "PATCH /connect/api/accounts/:id/color": () => ({ body: { account: dana } }) });
    const hex = screen.getByLabelText("Hex color");
    fireEvent.change(hex, { target: { value: "3A6EA5" } });
    fireEvent.click(screen.getByRole("button", { name: "Apply color" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Custom color" })).toBeNull());
    expect(api.writes()).toHaveLength(1);
    expect(api.writes()[0]).toMatchObject({ method: "PATCH", csrf: fix.csrf, body: { hex: "#3a6ea5" } });
    expect(document.activeElement).toBe(plus);
    expect(screen.getByRole("radio", { name: "Custom #3A6EA5" }).getAttribute("aria-checked")).toBe("true");
  });

  it("shows a server refusal as text and keeps the dialog open", async () => {
    await openCustom({ "PATCH /connect/api/accounts/:id/color": () => ({ status: 400, body: { error: { code: "invalid_color", message: "Enter a color like #3A6EA5." } } }) });
    fireEvent.change(screen.getByLabelText("Hex color"), { target: { value: "#112233" } });
    fireEvent.click(screen.getByRole("button", { name: "Apply color" }));
    await screen.findByRole("alert");
    expect(screen.getByRole("dialog", { name: "Custom color" })).toBeTruthy();
  });
});
