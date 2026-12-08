import { useLayoutEffect, useRef, type ReactNode } from "react";

export interface Paint {
  hex: string;
  ink: string;
  overlay: string;
  pattern: string;
}

// Swatch paints one account's color. The values go through the CSSOM, never a
// style attribute, because the page's CSP forbids inline styles; and the server
// derives them from a validated hex, so no raw string reaches CSS.
export function Swatch({ paint, className = "", children }: { paint: Paint; className?: string; children?: ReactNode }) {
  const ref = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.style.setProperty("--swatch", paint.hex);
    el.style.setProperty("--swatch-ink", paint.ink);
    el.style.setProperty("--pat", paint.overlay);
  }, [paint.hex, paint.ink, paint.overlay]);
  return (
    <span ref={ref} className={`swatch pat-${paint.pattern} ${className}`.trim()}>
      {children}
    </span>
  );
}
