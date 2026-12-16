import type { MouseEvent, ReactNode } from "react";
import { Accounts } from "../accounts/Accounts";
import { Approvals } from "../approvals/Approvals";
import { ChecklistIcon, UserIcon } from "./icons";
import { ROUTES, type RouteName, routeFor } from "./router";

const TABS: { name: RouteName; label: string; icon: ReactNode }[] = [
  { name: "accounts", label: "Accounts", icon: <UserIcon /> },
  { name: "approvals", label: "Approvals", icon: <ChecklistIcon /> },
];

// The other tab is a plain link: see router.ts for why it must load the page.
// A plain click on the tab already showing does nothing, so a stray one does not
// throw away a selection.
function stay(e: MouseEvent<HTMLAnchorElement>) {
  if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
}

// The rail (at 768px and up) and the bottom tabs (below) are one nav element;
// CSS moves it. The active tab is marked by accent text and a heavier label,
// with aria-current, and never by a pill.
export function Shell() {
  const route = routeFor(window.location.pathname);
  return (
    <div className="shell">
      <nav className="nav" aria-label="Workspace">
        {TABS.map((t) => (
          <a
            key={t.name}
            className="nav-link"
            href={ROUTES[t.name]}
            aria-current={route === t.name ? "page" : undefined}
            onClick={route === t.name ? stay : undefined}
          >
            {t.icon}
            <span>{t.label}</span>
          </a>
        ))}
      </nav>
      <main className={route === "approvals" ? "shell-main full" : "shell-main"}>
        {route === "accounts" ? <Accounts /> : <Approvals />}
      </main>
    </div>
  );
}
