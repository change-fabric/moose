// The fixtures are the Go golden ApprovalViews (internal/approver/testdata/views),
// so the client is tested against what the server really sends.
import type { ApprovalView, HistoryEntry, QueueItem } from "../types";

const files = import.meta.glob("../../../../internal/approver/testdata/views/*.json", { eager: true, import: "default" }) as Record<string, unknown>;

export const VIEWS: Record<string, ApprovalView> = Object.fromEntries(
  Object.entries(files).map(([path, v]) => [path.replace(/^.*\/([^/]+)\.json$/, "$1"), v as ApprovalView]),
);

export function copy<T>(v: T): T {
  return structuredClone(v);
}

export function view(name: string): ApprovalView {
  const v = VIEWS[name];
  if (!v) throw new Error(`no fixture ${name}`);
  return copy(v);
}

// item is a fixture as the queue lists it. created is minutes after a fixed
// start, so later numbers are newer.
export const T0 = Date.parse("2026-03-01T12:00:00Z");
export function item(name: string, over: Partial<QueueItem> & { n?: number } = {}): QueueItem {
  const { n = 0, ...rest } = over;
  return { ...view(name), created: new Date(T0 + n * 60000).toISOString(), ...rest };
}

export function entry(name: string, over: Partial<HistoryEntry> & { n?: number } = {}): HistoryEntry {
  const { n = 0, ...rest } = over;
  const v = view(name);
  const t = new Date(T0 + n * 60000).toISOString();
  return {
    id: v.id ?? name,
    kind: v.kind ?? "",
    account_id: v.from?.account_id,
    color: v.from?.color,
    pattern: v.from?.pattern,
    status: "approved",
    outcome: "sent",
    payload_sha256: v.payload_sha256 ?? "",
    created: t,
    expires: t,
    approved_at: t,
    outcome_at: t,
    content_until: new Date(T0 + 90 * 86400000).toISOString(),
    content_available: true,
    view: { ...v, state: "approved" },
    ...rest,
  };
}
