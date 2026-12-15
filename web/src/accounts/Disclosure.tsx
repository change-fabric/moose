import type { ReactNode } from "react";

// Disclosure is the one place a connect step keeps its long guidance, closed
// until the owner asks for it. A native details element: keyboard and screen
// reader support come with it.
export function Disclosure({ label, children }: { label: string; children: ReactNode }) {
  return (
    <details className="step-more">
      <summary>{label}</summary>
      <div className="step-more-body">{children}</div>
    </details>
  );
}
