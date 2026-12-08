import { afterEach, vi } from "vitest";
import { cleanup } from "@testing-library/react";

// Leaving the app is a full navigation, which jsdom cannot do.
vi.mock("./accounts/nav", () => ({ navigate: vi.fn() }));

// jsdom has no modal <dialog>; give it the two methods the picker calls.
if (typeof HTMLDialogElement !== "undefined") {
  const proto = HTMLDialogElement.prototype as HTMLDialogElement & { showModal?: () => void };
  if (typeof proto.showModal !== "function") {
    proto.showModal = function (this: HTMLDialogElement) {
      this.setAttribute("open", "");
    };
  }
  if (typeof proto.close !== "function") {
    proto.close = function (this: HTMLDialogElement) {
      this.removeAttribute("open");
    };
  }
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  window.history.replaceState(null, "", "/");
});
