import { type RefObject, useCallback, useMemo, useState } from "react";
import { Swatch } from "../accounts/Swatch";
import { ApiError, bulkBegin, bulkFinish, explain } from "./api";
import { CheckIcon, WarningIcon } from "./icons";
import { paintOf, titleOf } from "./model";
import { Sheet } from "./Sheet";
import type { Assertion } from "./passkey";
import type { BulkResult, CapWarning, QueueItem } from "./types";
import { TintedPane, ViewBody } from "./ViewBody";

// An item can be in a bulk approval only when its full content arrived: a
// pending view with its digest and the content its kind carries.
export function contentComplete(v: QueueItem): boolean {
  if (v.state !== "pending" || !v.id || !v.payload_sha256) return false;
  switch (v.kind) {
    case "email-send":
      return !!v.mail && !!v.from;
    case "calendar-invite":
      return !!v.calendar && !!v.from;
    case "contact-trust-batch":
      return !!v.trust;
    default:
      return !!v.from;
  }
}

interface Group {
  key: string;
  label: string;
  items: QueueItem[];
}

function groupBySender(items: QueueItem[]): Group[] {
  const by = new Map<string, Group>();
  for (const it of items) {
    const key = it.from?.account_id ?? "";
    let g = by.get(key);
    if (!g) {
      g = { key, label: it.from ? `${it.from.address}${it.from.show_nick && it.from.nickname ? ` (${it.from.nickname})` : ""}` : "Account changes", items: [] };
      by.set(key, g);
    }
    g.items.push(it);
  }
  return [...by.values()];
}

type Phase = "review" | "begin" | "warn" | "passkey";

interface Props {
  // snapshot is the views the owner selected, as they were when review opened.
  snapshot: QueueItem[];
  csrf: string;
  onClose: () => void;
  onApproved: (results: BulkResult[]) => void;
  returnTo?: RefObject<HTMLElement | null>;
}

// The bulk review sheet. Every selected item's full view is rendered here, with
// its warnings; Approve N stays off until each one has rendered and every
// required acknowledgment is ticked; and the digests sent to bulk/begin are the
// ones the rendered views reported, never the queue rows'.
export function BulkReview({ snapshot, csrf, onClose, onApproved, returnTo }: Props) {
  const included = useMemo(() => snapshot.filter(contentComplete), [snapshot]);
  const excluded = useMemo(() => snapshot.filter((s) => !contentComplete(s)), [snapshot]);
  const [shown, setShown] = useState<Record<string, string>>({});
  const [acks, setAcks] = useState<Set<string>>(new Set());
  const [phase, setPhase] = useState<Phase>("review");
  const [caps, setCaps] = useState<CapWarning[]>([]);
  const [held, setHeld] = useState<Assertion | null>(null);
  const [error, setError] = useState("");
  const [problems, setProblems] = useState<{ id: string; code: string }[]>([]);

  const onRendered = useCallback((id: string, sha: string) => setShown((s) => (s[id] === sha ? s : { ...s, [id]: sha })), []);
  const groups = useMemo(() => groupBySender(included), [included]);
  const rendered = included.length > 0 && included.every((v) => shown[v.id ?? ""]);
  const needAck = included.filter((v) => v.requires_ack);
  const acked = needAck.every((v) => acks.has(v.id ?? ""));
  const ready = rendered && acked && phase === "review";

  const passkey = async (a: Assertion) => {
    setPhase("passkey");
    try {
      const res = await bulkFinish(csrf, a);
      onApproved(res.results);
    } catch (e) {
      fail(e);
    }
  };

  const fail = (e: unknown) => {
    setPhase("review");
    setHeld(null);
    setError(explain(e));
    setProblems(e instanceof ApiError ? e.problems : []);
  };

  const approve = async () => {
    setError("");
    setProblems([]);
    setPhase("begin");
    try {
      const senders = [...new Set(included.filter((v) => v.needs_from && v.from?.account_id).map((v) => v.from?.account_id ?? ""))].sort();
      const res = await bulkBegin(
        csrf,
        included.map((v) => ({ id: v.id ?? "", payload_sha256: shown[v.id ?? ""] ?? "" })),
        senders,
        needAck.map((v) => v.id ?? ""),
      );
      if (res.cap_warnings.length) {
        // The cap warning is read before the passkey is asked for.
        setCaps(res.cap_warnings);
        setHeld(res.assertion);
        setPhase("warn");
        return;
      }
      await passkey(res.assertion);
    } catch (e) {
      fail(e);
    }
  };

  const label = (id: string) => {
    const v = snapshot.find((s) => s.id === id);
    return v ? `${v.from?.address ?? "Account changes"}: ${titleOf(v)}` : id;
  };
  // Exception-first: the requests that stopped the bulk lead.
  const sorted = [...problems].sort((a, b) => a.code.localeCompare(b.code));
  const busy = phase === "begin" || phase === "passkey";

  return (
    <Sheet
      title={`Review ${snapshot.length} selected ${snapshot.length === 1 ? "request" : "requests"}`}
      onClose={busy ? () => {} : onClose}
      className="sheet-wide"
      readable
      returnTo={returnTo}
      footer={
        phase === "warn" ? (
          <>
            <button type="button" className="btn primary" onClick={() => held && void passkey(held)}>
              Continue to passkey
            </button>
            <button type="button" className="btn" onClick={() => { setPhase("review"); setHeld(null); }}>
              Back to review
            </button>
          </>
        ) : (
          <>
            <button type="button" className="btn primary" disabled={!ready} onClick={() => void approve()}>
              {busy ? "Waiting for your passkey" : `Approve ${included.length} ${included.length === 1 ? "request" : "requests"}`}
            </button>
            <button type="button" className="btn" disabled={busy} onClick={onClose}>
              Cancel
            </button>
          </>
        )
      }
    >
      {error && (
        <div className="problem" role="alert">
          <p className="bar-msg bad">
            <WarningIcon /> {error}
          </p>
          {sorted.length > 0 && (
            <ul className="plain">
              {sorted.map((p) => (
                <li key={p.id}>
                  <strong>{p.code.replace(/_/g, " ")}</strong>: <span className="addr-text">{label(p.id)}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
      {phase === "warn" && (
        <div className="warn-card" role="alert">
          <p className="warn-title">
            <WarningIcon /> Some sending accounts may reach their hourly limit.
          </p>
          <ul className="plain">
            {caps.map((c) => (
              <li key={c.account_id}>
                <span className="mono addr-text">{c.address}</span>: {c.selected} selected, {c.sent_this_hour} already sent this hour, limit {c.hourly_cap} an hour. About{" "}
                {c.over_by} may have to wait for the next hour.
              </li>
            ))}
          </ul>
          <p className="hint">Approving still authorizes all of them. Your passkey is asked for next.</p>
        </div>
      )}
      {excluded.length > 0 && (
        <p className="bar-msg bad" role="status">
          <WarningIcon /> {excluded.length} selected {excluded.length === 1 ? "request cannot" : "requests cannot"} be included because {excluded.length === 1 ? "its" : "their"} full content is not available. Review{" "}
          {excluded.length === 1 ? "it" : "them"} on {excluded.length === 1 ? "its" : "their"} own.
        </p>
      )}
      {!rendered && included.length > 0 && <p role="status" className="hint">Loading the full content of every request</p>}
      {groups.map((g) => (
        <section key={g.key || "none"} className="bulk-group" aria-label={`From ${g.label}`}>
          <TintedPane view={g.items[0]} className="bulk-tint">
            <h3 className="bulk-from">
              {g.items[0] && paintOf(g.items[0]) && (
                <Swatch paint={paintOf(g.items[0]) as NonNullable<ReturnType<typeof paintOf>>} className="swatch-dot-sm" />
              )}
              <span className="mono addr-text">{g.label}</span> <span className="muted-text">{g.items.length} {g.items.length === 1 ? "request" : "requests"}</span>
            </h3>
            {g.items.map((v) => (
              <div key={v.id} className="bulk-item">
                <ViewBody
                  view={v}
                  headingLevel={3}
                  onRendered={onRendered}
                  ack={v.requires_ack ? { checked: acks.has(v.id ?? ""), onChange: (on) => setAcks((s) => { const n = new Set(s); if (on) n.add(v.id ?? ""); else n.delete(v.id ?? ""); return n; }) } : undefined}
                />
                {shown[v.id ?? ""] && (
                  <p className="hint">
                    <CheckIcon /> Content shown in full
                  </p>
                )}
              </div>
            ))}
          </TintedPane>
        </section>
      ))}
    </Sheet>
  );
}
