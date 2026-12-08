import type { MouseEvent, ReactNode } from "react";
import { Accounts } from "../accounts/Accounts";
import { ChecklistIcon, UserIcon } from "./icons";
import { ROUTES, type RouteName, useRoute } from "./router";

const TABS: { name: RouteName; label: string; icon: ReactNode }[] = [
  { name: "accounts", label: "Accounts", icon: <UserIcon /> },
  { name: "approvals", label: "Approvals", icon: <ChecklistIcon /> },
];

// The rail (at 768px and up) and the bottom tabs (below) are one nav element;
// CSS moves it. The active tab is marked by accent text and a heavier label,
// with aria-current, and never by a pill.
export function Shell() {
  const [route, go] = useRoute();
  const onClick = (name: RouteName) => (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    go(name);
  };
  return (
    <div className="shell">
      <nav className="nav" aria-label="Workspace">
        {TABS.map((t) => (
          <a
            key={t.name}
            className="nav-link"
            href={ROUTES[t.name]}
            aria-current={route === t.name ? "page" : undefined}
            onClick={onClick(t.name)}
          >
            {t.icon}
            <span>{t.label}</span>
          </a>
        ))}
      </nav>
      <main className="shell-main">
        {route === "accounts" ? <Accounts /> : <h1>Approvals</h1>}
      </main>
    </div>
  );
}
