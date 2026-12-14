import type { ApprovalView, HistoryEntry, QueueItem } from "./types";

// Kinds the server names. A kind this client does not know still renders: it
// falls under "other" with its own title.
export type ActionType = "mail" | "calendar" | "other";

export function typeOf(kind: string | undefined): ActionType {
  switch (kind) {
    case "email-send":
    case "email-send-batch":
      return "mail";
    case "calendar-invite":
      return "calendar";
    default:
      return "other";
  }
}

export const TYPE_LABEL: Record<ActionType, string> = { mail: "Email", calendar: "Calendar", other: "Account settings" };

// Titles for kinds whose view is gone (content purged) or has no subject.
export const KIND_TITLE: Record<string, string> = {
  "email-send": "Email",
  "email-send-batch": "Batch of emails",
  "account-send-enable": "Turn on sending",
  "account-invite-enable": "Turn on calendar invites",
  "contact-trust-batch": "Trust contacts",
  "calendar-invite": "Calendar invite",
};

export function kindTitle(kind: string | undefined): string {
  return (kind && KIND_TITLE[kind]) || TYPE_LABEL[typeOf(kind)];
}

// A request that is decided in a bulk approval: not a batch (decided with its
// own per-message page) and not a message inside a pending batch.
export function bulkable(it: QueueItem): boolean {
  return it.state === "pending" && it.kind !== "email-send-batch" && !it.batch_child_of && it.workspace;
}

export interface Paint {
  hex: string;
  ink: string;
  overlay: string;
  pattern: string;
}

// inkFor picks a readable ink for a color the entry carries without tokens.
export function inkFor(hex: string): string {
  const m = /^#?([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(hex);
  if (!m) return "#000000";
  const [r, g, b] = [m[1], m[2], m[3]].map((x) => parseInt(x ?? "0", 16) / 255) as [number, number, number];
  const lin = (c: number) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
  const l = 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
  return l > 0.4 ? "#000000" : "#ffffff";
}

export function paintOf(v: ApprovalView | undefined, fallback?: { color?: string; pattern?: string }): Paint | undefined {
  if (v?.from) return { hex: v.from.color, ink: v.from.tokens.ink, overlay: v.from.tokens.overlay, pattern: v.from.pattern };
  if (fallback?.color) {
    const ink = inkFor(fallback.color);
    return { hex: fallback.color, ink, overlay: ink === "#000000" ? "#000000" : "#ffffff", pattern: fallback.pattern || "solid" };
  }
  return undefined;
}

// ---- the one row model the list, filters and search share ----

export interface Row {
  id: string;
  kind: string;
  type: ActionType;
  accountKey: string; // facet value: the account id (the address only when the request names no account)
  accountLabel: string;
  facetLabel: string; // nickname first, address second: the filter and its pill
  paint?: Paint;
  title: string;
  created: string;
  // history only
  outcomeKey?: string;
  stateLabel?: string;
  stamp?: string; // when it was decided, for date filters
  text: string; // lowercased haystack for the local filter
}

function recipients(v: ApprovalView): string[] {
  const m = v.mail;
  if (!m) return [];
  return [...(m.to ?? []), ...(m.cc ?? []), ...(m.bcc ?? [])].map((r) => r.address);
}

export function titleOf(v: ApprovalView): string {
  if (v.mail?.subject) return v.mail.subject;
  if (v.calendar?.title) return v.calendar.title;
  if (v.kind === "email-send-batch") return `${v.items?.length ?? 0} emails`;
  if (v.trust) return `Trust ${v.trust.changes.length} ${v.trust.changes.length === 1 ? "contact" : "contacts"}`;
  return v.title || kindTitle(v.kind);
}

// plainText is everything a person could type to find the request, for the
// pending queue's local filter.
export function plainText(v: ApprovalView): string {
  const parts: string[] = [v.title, v.heading, v.from?.address ?? "", v.from?.nickname ?? "", v.from?.display_name ?? ""];
  if (v.mail) parts.push(v.mail.subject, v.mail.body, ...recipients(v));
  if (v.calendar) {
    const c = v.calendar;
    parts.push(c.title, c.location ?? "", c.start, c.end, ...(c.attendees ?? []).flatMap((a) => [a.email, a.name ?? ""]));
    for (const r of c.rows) parts.push(r.value);
  }
  if (v.trust) parts.push(v.trust.account, ...v.trust.changes.map((c) => c.address));
  for (const it of v.items ?? []) parts.push(it.mail.subject, it.mail.body, ...[...(it.mail.to ?? []), ...(it.mail.cc ?? []), ...(it.mail.bcc ?? [])].map((r) => r.address));
  return parts.join("\n").toLowerCase();
}

// accountLabelOf names an account for a filter or row: nickname first, address
// second. Two accounts may share an address, so the address alone is never the
// whole name when a nickname is known.
export function accountLabelOf(nick: string | undefined, addr: string): string {
  const n = (nick ?? "").trim();
  return n && addr && n.toLowerCase() !== addr.toLowerCase() ? `${n} (${addr})` : addr || n;
}

export function queueRow(it: QueueItem): Row {
  const addr = it.from?.address ?? "";
  return {
    id: it.id ?? "",
    kind: it.kind ?? "",
    type: typeOf(it.kind),
    accountKey: it.from?.account_id || addr || it.trust?.account || "",
    accountLabel: addr || it.trust?.account || "No account",
    facetLabel: accountLabelOf(it.from?.nickname, addr) || it.trust?.account || "No account",
    paint: paintOf(it),
    title: titleOf(it),
    created: it.created,
    text: plainText(it),
  };
}

// ---- history states (A9): never "sent" until the outcome says sent ----

export interface StateInfo {
  key: string;
  label: string;
}

export function historyState(e: Pick<HistoryEntry, "status" | "outcome" | "outcome_reason">): StateInfo {
  switch (e.outcome) {
    case "sent":
      return { key: "sent", label: "Sent" };
    case "failed":
      return { key: "failed", label: "Failed" };
    case "uncertain":
      return { key: "uncertain", label: "Uncertain: check before retrying" };
    case "executing":
      return { key: "executing", label: "Approved, sending in progress" };
    case "expired":
      return { key: "expired", label: "Expired: the approval lapsed unused" };
  }
  switch (e.status) {
    case "denied":
      return { key: "denied", label: "Denied" };
    case "expired":
      return { key: "expired", label: "Expired before it was decided" };
    case "approved":
      return { key: "authorized", label: "Approved, waiting for Claude" };
    case "consumed":
      return { key: "authorized", label: "Approved and used" };
  }
  return { key: "other", label: e.status };
}

export const OUTCOME_FACETS: { key: string; label: string }[] = [
  { key: "authorized", label: "Approved, waiting" },
  { key: "executing", label: "In progress" },
  { key: "sent", label: "Sent" },
  { key: "failed", label: "Failed" },
  { key: "uncertain", label: "Uncertain" },
  { key: "denied", label: "Denied" },
  { key: "expired", label: "Expired" },
];

export function historyRow(e: HistoryEntry): Row {
  const v = e.view;
  const st = historyState(e);
  const stamp = e.outcome_at ?? e.denied_at ?? e.approved_at ?? e.consumed_at ?? e.created;
  const addr = v?.from?.address || v?.trust?.account || "";
  const nick = v?.from?.nickname;
  return {
    id: e.id,
    kind: e.kind,
    type: typeOf(e.kind),
    accountKey: v?.from?.account_id || e.account_id || addr || "",
    accountLabel: accountLabelOf(nick, addr) || (e.account_id ? `Account ${e.account_id}` : "No account"),
    facetLabel: accountLabelOf(nick, addr) || (e.account_id ? `Account ${e.account_id}` : "No account"),
    paint: paintOf(v, e),
    title: v ? titleOf(v) : kindTitle(e.kind),
    created: e.created,
    outcomeKey: st.key,
    stateLabel: st.label,
    stamp,
    text: v ? plainText(v) : "",
  };
}

// ---- filters ----

export type Range = "any" | "7d" | "30d" | "90d";
export const RANGES: { key: Range; label: string; days: number }[] = [
  { key: "any", label: "Any time", days: 0 },
  { key: "7d", label: "Last 7 days", days: 7 },
  { key: "30d", label: "Last 30 days", days: 30 },
  { key: "90d", label: "Last 90 days", days: 90 },
];

export interface Filters {
  types: string[];
  accounts: string[];
  outcomes: string[];
  range: Range;
}

export const NO_FILTERS: Filters = { types: [], accounts: [], outcomes: [], range: "any" };

export function activeCount(f: Filters, history: boolean): number {
  return f.types.length + f.accounts.length + (history ? f.outcomes.length + (f.range === "any" ? 0 : 1) : 0);
}

// OR within a facet, AND across facets. No facet selected means no constraint.
export function applyFilters(rows: Row[], f: Filters, history: boolean, nowMs: number): Row[] {
  const within = RANGES.find((r) => r.key === f.range)?.days ?? 0;
  return rows.filter((r) => {
    if (f.types.length && !f.types.includes(r.type)) return false;
    if (f.accounts.length && !f.accounts.includes(r.accountKey)) return false;
    if (history) {
      if (f.outcomes.length && !f.outcomes.includes(r.outcomeKey ?? "")) return false;
      if (within && nowMs - Date.parse(r.stamp ?? r.created) > within * 86400000) return false;
    }
    return true;
  });
}

// matchText is the pending queue's local text filter: every word must appear.
export function matchText(rows: Row[], q: string): Row[] {
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return rows;
  return rows.filter((r) => words.every((w) => r.text.includes(w) || r.accountLabel.toLowerCase().includes(w)));
}

// ---- time ----

export function compactAge(fromISO: string, nowMs: number): string {
  const s = Math.max(0, Math.round((nowMs - Date.parse(fromISO)) / 1000));
  if (s < 60) return "now";
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}

export function untilText(toISO: string | undefined, nowMs: number): string {
  if (!toISO) return "";
  const s = Math.round((Date.parse(toISO) - nowMs) / 1000);
  if (s <= 0) return "Expired";
  if (s < 60) return "Expires in under a minute";
  if (s < 3600) return `Expires in ${Math.floor(s / 60)} min`;
  if (s < 86400) return `Expires in ${Math.floor(s / 3600)} h`;
  return `Expires in ${Math.floor(s / 86400)} d`;
}

export function dateText(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
}

export function canDecide(v: ApprovalView, nowMs: number): { ok: boolean; why: string } {
  if (v.state !== "pending") return { ok: false, why: v.message || "This request cannot be approved." };
  if (v.expires_at && Date.parse(v.expires_at) <= nowMs) return { ok: false, why: "This request expired. To try again, ask Claude for a new one." };
  return { ok: true, why: "" };
}
