import { afterEach, describe, expect, it } from "vitest";
import { render, waitFor, within } from "@testing-library/react";
import { Approvals } from "./Approvals";
import { item } from "./__fixtures__";
import { install, makeServer, wide } from "./harness";

const flag = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
afterEach(() => {
  flag.IS_REACT_ACT_ENVIRONMENT = true;
});

describe("the first key after the queue loads", () => {
  // The queue renders when its fetch resolves, and the effect that opens the
  // first row runs a moment later. A key pressed in between must win: here
  // ArrowDown lands right after the rows are committed, before that effect.
  it("is not undone by the effect that opens the first row", async () => {
    flag.IS_REACT_ACT_ENVIRONMENT = false; // let React schedule effects as a browser would
    wide(true);
    const srv = makeServer([item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 }), item("mail-semantic", { n: 3 })]);
    window.history.replaceState(null, "", "/approve/queue");
    install(srv);
    let pressed = false;
    const mo = new MutationObserver(() => {
      if (pressed || !document.querySelector('li[data-id="apr_ccbcc"]')) return;
      pressed = true;
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    });
    mo.observe(document.body, { childList: true, subtree: true });
    render(<Approvals />);
    await waitFor(() => expect(pressed).toBe(true));
    mo.disconnect();
    const current = (id: string) => within(document.querySelector(`li[data-id="${id}"]`) as HTMLElement).getByRole("button").getAttribute("aria-current");
    await waitFor(() => {
      expect(current("apr_ccbcc")).toBe("true");
      expect(current("apr_semantic")).toBeNull();
    });
  });
});
