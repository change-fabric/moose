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

  it("switches to Approvals in place and keeps the path a hard load would use", () => {
    window.history.replaceState(null, "", "/connect/google");
    render(<Shell />);
    expect(screen.getByRole("link", { name: "Approvals" }).getAttribute("href")).toBe("/approve/queue");
    fireEvent.click(screen.getByRole("link", { name: "Approvals" }));
    expect(window.location.pathname).toBe("/approve/queue");
    expect(screen.getByRole("link", { name: "Approvals" }).getAttribute("aria-current")).toBe("page");
    expect(screen.getByRole("tablist", { name: "Approvals" })).toBeTruthy();
    fireEvent.click(screen.getByRole("link", { name: "Accounts" }));
    expect(window.location.pathname).toBe("/connect/google");
  });

  it("uses no inline style attributes", () => {
    const { container } = render(<Shell />);
    expect(container.querySelector("[style]")).toBeNull();
  });
});
