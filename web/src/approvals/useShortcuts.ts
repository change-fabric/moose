import { useEffect, useRef } from "react";

export interface Shortcuts {
  up: () => void;
  down: () => void;
  open: () => void;
  approve: () => void;
  deny: () => void;
  skip: () => void;
  toggle: () => void;
  selectAll: () => void;
  escape: () => void;
  help: () => void;
}

const TEXT_INPUT = new Set(["text", "search", "email", "url", "tel", "password", "number", "date", "datetime-local", "month", "time", "week", ""]);

// typing is true where a key is text, not a command: a text field, a select, a
// text area or anything editable.
export function typing(t: EventTarget | null): boolean {
  if (!(t instanceof HTMLElement)) return false;
  if (t.isContentEditable) return true;
  if (t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement) return true;
  if (t instanceof HTMLInputElement) return TEXT_INPUT.has(t.type);
  return false;
}

// Single-character shortcuts (WCAG 2.1.4): off while typing or while a dialog
// is open, only live while focus is in the workspace or on the page itself, and
// switchable off. They never decide anything on their own: A and D start the
// same passkey flows as the buttons.
export function useShortcuts(enabled: boolean, selectMode: boolean, h: Shortcuts) {
  const ref = useRef({ enabled, selectMode, h });
  ref.current = { enabled, selectMode, h };
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const { enabled, selectMode, h } = ref.current;
      if (!enabled || e.defaultPrevented || e.isComposing || e.repeat || e.altKey) return;
      if (typing(e.target) || document.querySelector("dialog[open]")) return;
      const t = e.target as HTMLElement | null;
      const body = !t || t === document.body || t === document.documentElement;
      if (!body && !t?.closest(".appr")) return;
      const inScroll = !!t?.closest("[data-scroll]");
      const mod = e.ctrlKey || e.metaKey;
      if (mod) {
        if (selectMode && e.key.toLowerCase() === "a" && !e.shiftKey) {
          e.preventDefault();
          h.selectAll();
        }
        return;
      }
      switch (e.key) {
        case "ArrowDown":
        case "ArrowUp":
          if (inScroll) return;
          e.preventDefault();
          (e.key === "ArrowDown" ? h.down : h.up)();
          return;
        case "Enter":
          if (body) h.open();
          return;
        case " ":
          if (selectMode && body) {
            e.preventDefault();
            h.toggle();
          }
          return;
        case "Escape":
          h.escape();
          return;
        case "?":
          h.help();
          return;
      }
      switch (e.key.toLowerCase()) {
        case "a":
          if (!selectMode) h.approve();
          return;
        case "d":
          if (!selectMode) h.deny();
          return;
        case "s":
          if (!selectMode) h.skip();
          return;
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
}
