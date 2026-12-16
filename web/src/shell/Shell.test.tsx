import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { Shell } from "./Shell";
import { routeFor } from "./router";

// The accounts tab loads from the API; these tests are about the shell, so the
// load never answers.
beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
});

afterEach(() => {
  cleanup();
  window.history.replaceState(null, "", "/");
});

describe("routeFor", () => {
  it("maps the workspace paths", () => {
    expect(routeFor("/approve/queue")).toBe("approvals");
    expect(routeFor("/approve/queue/")).toBe("approvals");
    expect(routeFor("/approve/queue/abc")).toBe("approvals");
    expect(routeFor("/approve/queue/history")).toBe("approvals");
    expect(routeFor("/connect/google")).toBe("accounts");
    expect(routeFor("/anything")).toBe("accounts");
  });
});

describe("Shell", () => {
  it("marks exactly the active tab with aria-current=page", () => {
    window.history.replaceState(null, "", "/approve/queue");
    render(<Shell />);
    const tabs = screen.getAllByRole("link");
    expect(tabs.map((t) => t.textContent)).toEqual(["Accounts", "Approvals"]);
    expect(tabs[0]?.getAttribute("aria-current")).toBeNull();
    expect(tabs[1]?.getAttribute("aria-current")).toBe("page");
  });

  // Each tab is served under its own policy, so the browser must load the other
  // one. The listener stands in for that load and records who let it happen.
  it.each([
    ["/connect/google", "Accounts", "Approvals", "/approve/queue"],
    ["/approve/queue/history", "Approvals", "Accounts", "/connect/google"],
  ])("on %s leaves the other tab to the browser and stays put on its own", (path, own, other, href) => {
    window.history.replaceState(null, "", path);
    const left: string[] = [];
    const onClick = (e: Event) => {
      if (!e.defaultPrevented) left.push((e.target as Element).closest("a")?.getAttribute("href") ?? "");
      e.preventDefault();
    };
    window.addEventListener("click", onClick);
    try {
      render(<Shell />);
      fireEvent.click(screen.getByRole("link", { name: other }));
      expect(left).toEqual([href]);
      expect(window.location.pathname).toBe(path);
      fireEvent.click(screen.getByRole("link", { name: own }));
      expect(left).toEqual([href]);
      fireEvent.click(screen.getByRole("link", { name: own }), { metaKey: true });
      expect(left).toHaveLength(2);
    } finally {
      window.removeEventListener("click", onClick);
    }
  });

  it("uses no inline style attributes", () => {
    const { container } = render(<Shell />);
    expect(container.querySelector("[style]")).toBeNull();
  });
});
