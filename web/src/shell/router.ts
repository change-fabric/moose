import { useEffect, useState } from "react";

// A small path router over the History API. The two workspace tabs live at the
// paths the Go pages use today, so a hard load and a client navigation agree.
export const ROUTES = {
  accounts: "/connect/google",
  approvals: "/approve/queue",
} as const;

export type RouteName = keyof typeof ROUTES;

export function routeFor(path: string): RouteName {
  const clean = path.replace(/\/+$/, "");
  if (clean === ROUTES.approvals || clean.startsWith(ROUTES.approvals + "/")) return "approvals";
  return "accounts";
}

export function useRoute(): [RouteName, (to: RouteName) => void] {
  const [route, setRoute] = useState<RouteName>(() => routeFor(window.location.pathname));
  useEffect(() => {
    const onPop = () => setRoute(routeFor(window.location.pathname));
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);
  const go = (to: RouteName) => {
    if (to !== route) window.history.pushState(null, "", ROUTES[to]);
    setRoute(to);
  };
  return [route, go];
}
