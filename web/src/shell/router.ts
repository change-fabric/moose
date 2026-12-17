// The two workspace tabs live at the paths the Go pages use. Each is its own
// document: moose-email and moose-approver serve the same shell under different
// Content-Security-Policies, and a document keeps the policy it was loaded with,
// so moving between the tabs must be a page load and never history.pushState.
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
