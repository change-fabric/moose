import { useEffect, useState } from "react";

const Q = "(min-width: 768px)";

// useWide is true at the split-pane width. Without matchMedia (a test DOM) the
// wide layout is assumed.
export function useWide(): boolean {
  const [wide, setWide] = useState(() => (typeof window.matchMedia === "function" ? window.matchMedia(Q).matches : true));
  useEffect(() => {
    if (typeof window.matchMedia !== "function") return;
    const m = window.matchMedia(Q);
    const on = () => setWide(m.matches);
    on();
    m.addEventListener("change", on);
    return () => m.removeEventListener("change", on);
  }, []);
  return wide;
}
