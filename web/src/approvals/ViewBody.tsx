import { useEffect, useId, useLayoutEffect, useRef } from "react";
import { AccountMark } from "../accounts/AccountMark";
import { WarningIcon } from "./icons";
import { paintOf } from "./model";
import type { ApprovalView, Calendar, Mail, Recipient, Segment, TrustApplied, Warning } from "./types";

// Account tint: the derived colors go through the CSSOM, never a style
// attribute (the page's CSP forbids inline styles), and the server derived them
// from a validated hex.
export function useTint(ref: React.RefObject<HTMLElement | null>, v: ApprovalView | undefined, hex?: string) {
  const t = v?.from?.tokens;
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    if (t) {
      el.style.setProperty("--acct-tint", t.tint);
      el.style.setProperty("--acct-tint-dark", t.tint_dark);
      el.style.setProperty("--acct-border", t.border);
      el.style.setProperty("--acct-ring", t.ring);
    } else if (hex && /^#[0-9a-f]{6}$/i.test(hex)) {
      el.style.setProperty("--acct-tint", `color-mix(in srgb, ${hex} 10%, var(--surface))`);
      el.style.setProperty("--acct-tint-dark", `color-mix(in srgb, ${hex} 16%, var(--surface))`);
      el.style.setProperty("--acct-border", hex);
      el.style.setProperty("--acct-ring", hex);
    } else {
      for (const k of ["--acct-tint", "--acct-tint-dark", "--acct-border", "--acct-ring"]) el.style.removeProperty(k);
    }
  }, [ref, t, hex]);
}

function Diff({ parts }: { parts: Segment[] }) {
  return (
    <>
      {parts.map((s, i) =>
        s.diff ? (
          <mark key={i} className="diff">
            {s.text}
          </mark>
        ) : (
          <span key={i}>{s.text}</span>
        ),
      )}
    </>
  );
}

// A look-alike warning compares the two exact strings, names what matched, and
// is a warning (icon and words), not an error.
function LookAlike({ w }: { w: Warning }) {
  return (
    <div className="warn-card" role="group" aria-label={`Look-alike of ${w.nickname}`}>
      <p className="warn-title">
        <WarningIcon /> This account looks like your other account {w.nickname}
        {w.source ? ` (${w.source}${w.services?.length ? `, ${w.services.join(" and ")}` : ""})` : ""}: {w.reasons.join(", ")}.
      </p>
      <dl className="compare">
        <dt>This account</dt>
        <dd className="mono">
          <Diff parts={w.ours} />
        </dd>
        <dt>{w.nickname}</dt>
        <dd className="mono">
          <Diff parts={w.theirs} />
        </dd>
      </dl>
      {w.shared_name && <p className="hint">Both use the display name {w.shared_name}.</p>}
    </div>
  );
}

function Who({ label, list }: { label: string; list?: Recipient[] }) {
  if (!list?.length) return null;
  return (
    <>
      <dt>{label}</dt>
      <dd>
        <ul className="plain">
          {list.map((r) => (
            <li key={r.address}>
              <span className="addr-text">{r.address}</span>
              {r.flags?.includes("new_recipient") && <span className="tag subtle">New recipient</span>}
              {r.flags?.filter((f) => f !== "new_recipient").map((f) => (
                <span key={f} className="tag">
                  {f.replace(/_/g, " ")}
                </span>
              ))}
            </li>
          ))}
        </ul>
      </dd>
    </>
  );
}

// TrustOutcome is what a History record can say about its trust change. With
// reported results: applied (every address trusted), partly_applied (some
// were), none_applied (none were) or partly_reported (none trusted and some
// unreported). Without them: requested (sent, but the
// record predates those reports), not_applied (confirmed not sent: failed,
// denied or expired) or unconfirmed (the send's outcome is not known yet).
export type TrustOutcome = "applied" | "partly_applied" | "none_applied" | "partly_reported" | "requested" | "not_applied" | "unconfirmed";

const trustTitle: Record<TrustOutcome, string> = {
  applied: "Trust applied",
  partly_applied: "Trust change partly applied",
  none_applied: "Trust change not applied",
  partly_reported: "Trust change partly reported",
  requested: "Trust change requested with this email",
  not_applied: "Trust change not applied",
  unconfirmed: "Trust change waiting on the send's outcome",
};
const trustHint: Record<TrustOutcome, string> = {
  applied: "What moose did after the email was sent. An address you blocked stays blocked.",
  partly_applied: "What moose did after the email was sent. An address you blocked stays blocked.",
  none_applied: "What moose did after the email was sent. An address you blocked stays blocked.",
  partly_reported: "moose did not report a result for every address. An address you blocked stays blocked.",
  requested: "moose applies a trust change when the email is sent, unless you had blocked the address. No per-address result was recorded for this one.",
  not_applied: "moose applies a trust change only when the email is sent, and this one was not.",
  unconfirmed: "moose applies it only if the email was sent, and that is not confirmed yet.",
};

const resultLabel: Record<NonNullable<TrustApplied["result"]>, string> = {
  trusted: "trusted",
  kept_blocked: "kept blocked",
  failed: "failed",
};

export function MailBody({ mail, label, record, trust, applied }: { mail: Mail; label?: string; record?: boolean; trust?: TrustOutcome; applied?: TrustApplied[] }) {
  const t: TrustOutcome = trust ?? "unconfirmed";
  const results = record && applied?.length ? applied : undefined;
  return (
    <section className="mail" aria-label={label ?? "Email"}>
      <dl className="meta">
        <dt>From</dt>
        <dd className="addr-text">{mail.from}</dd>
        <Who label="To" list={mail.to} />
        <Who label="Cc" list={mail.cc} />
        <Who label="Bcc" list={mail.bcc} />
        <dt>Subject</dt>
        <dd className="subject">{mail.subject || "(no subject)"}</dd>
      </dl>
      {mail.semantic && (
        <p className="hint">This account's mail service rebuilds a message when it sends it. You are approving these fields, not exact bytes.</p>
      )}
      {mail.flags?.filter((f) => !f.address).map((f) => (
        <p key={f.flag} className="warn-title">
          <WarningIcon /> {f.text}
        </p>
      ))}
      {mail.trust_changes && mail.trust_changes.length > 0 && (
        <div className="warn-card" role="group" aria-label={record ? "Trust change in this request" : "Trusted after this"}>
          <p className="warn-title">
            <WarningIcon /> {!record ? "Approving also changes who moose trusts" : trustTitle[t]}
          </p>
          {!record && <p className="hint">Approving also marks these as trusted contacts, so they are no longer flagged as new. Every send still needs your approval.</p>}
          {record && <p className="hint">{trustHint[t]}</p>}
          {results?.some((a) => a.result === "failed") && (
            <p className="hint">moose could not update an address marked failed. You can mark it trusted from Contacts.</p>
          )}
          {results ? (
            <ul className="plain">
              {results.map((a) => (
                <li key={a.address}>
                  <span className="addr-text">{a.address}</span> <span className="tag">{a.result ? resultLabel[a.result] : "requested"}</span>
                </li>
              ))}
            </ul>
          ) : (
          <ul className="plain">
            {mail.trust_changes.map((c) => (
              <li key={c.address}>
                <span className="addr-text">{c.address}</span> <span className="tag">{!record ? `becomes ${c.to}` : t === "not_applied" ? "unchanged" : `requested: ${c.to}`}</span>
              </li>
            ))}
          </ul>
          )}
        </div>
      )}
      {mail.html && (
        <p className="hint">This message has an HTML version. The text alternative is shown first, then what the HTML reads as.</p>
      )}
      {mail.html && mail.text_mismatch && (
        <p className="warn-title" role="alert">
          <WarningIcon /> The text alternative and the HTML say different things. Read both.
        </p>
      )}
      {mail.html &&
        mail.link_warnings?.map((w) => (
          <p key={w} className="warn-title" role="alert">
            <WarningIcon /> Link mismatch: {w}.
          </p>
        ))}
      <div className="body-text" aria-label="Message body">
        {mail.body || "(empty message)"}
      </div>
      {mail.html && (
        <div className="body-text" aria-label="Text extracted from the HTML version">
          {mail.extracted || "(empty)"}
        </div>
      )}
    </section>
  );
}

function CalendarBody({ cal }: { cal: Calendar }) {
  return (
    <section className="cal" aria-label="Calendar event">
      <p className="cal-headline">{cal.headline}</p>
      <p className="hint">
        {cal.role} {cal.target}.
      </p>
      <dl className="meta">
        {cal.rows.map((r) => (
          <div key={r.label} className="row-pair">
            <dt>{r.label}</dt>
            <dd className={r.block ? "body-text" : undefined}>
              {r.empty ? <span className="muted-text">none</span> : r.value}
              {r.changed && r.has_was && <span className="was"> (was: {r.was || "none"})</span>}
              {r.untrusted && <span className="tag subtle">written by someone else</span>}
            </dd>
          </div>
        ))}
      </dl>
      {cal.recipients.length > 0 && (
        <>
          <h3>People who will be emailed</h3>
          <ul className="plain">
            {cal.recipients.map((r) => (
              <li key={r.address}>
                <span className="addr-text">{r.address}</span> {r.name && <span>({r.name}) </span>}
                {r.external && <span className="tag">outside your domain</span>} <span className="muted-text">{r.note}</span>
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}

export interface AckProps {
  checked: boolean;
  onChange: (on: boolean) => void;
}

// The owner's choice of which messages of a pending batch to send.
export interface LeaveOutProps {
  left: ReadonlySet<string>;
  onChange: (id: string, include: boolean) => void;
}

interface Props {
  view: ApprovalView;
  // Reports the digest of the view this instance rendered. Bulk review sends
  // exactly what was reported.
  onRendered?: (id: string, sha: string) => void;
  ack?: AckProps;
  leave?: LeaveOutProps;
  headingLevel?: 2 | 3;
  /** A History record: read-only, so the heading names the request instead of asking for approval. */
  record?: boolean;
  /** For a record: what it can say about its trust change. */
  trust?: TrustOutcome;
  /** For a record: each trust change's result, when moose reported them. */
  applied?: TrustApplied[];
}

// ViewBody renders one ApprovalView in full: the sending account (the loudest
// element), warnings, and every field of the request. Untrusted text is only
// ever a text node.
// recordHeading turns a pending heading into a neutral name for a History
// record, whose outcome is shown separately: "Approve email" -> "Email request".
export function recordHeading(title: string): string {
  const m = /^Approve (.)(.*)$/.exec(title);
  return m ? `${(m[1] ?? "").toUpperCase()}${m[2] ?? ""} request` : `${title} request`;
}

export function ViewBody({ view, onRendered, ack, leave, headingLevel = 2, record, trust, applied }: Props) {
  const H = `h${headingLevel}` as "h2" | "h3";
  const ackId = useId();
  const itemId = useId();
  const count = view.items?.length ?? 0;
  const kept = count - (view.items ?? []).filter((it) => leave?.left.has(it.id)).length;
  const from = view.from;
  const paint = paintOf(view);
  useEffect(() => {
    if (view.id && view.payload_sha256) onRendered?.(view.id, view.payload_sha256);
  }, [view.id, view.payload_sha256, onRendered]);
  return (
    <article className="view" aria-label={record ? recordHeading(view.title) : view.heading}>
      {from && (
        <div className="from" role="group" aria-label={from.region}>
          {paint && (
            <AccountMark paint={paint} accountId={from.account_id} logo={from.logo}>
              {from.monogram}
            </AccountMark>
          )}
          <div className="from-text">
            <p className="eyebrow">{from.eyebrow}</p>
            <p className="from-addr">
              <strong>{from.local}</strong>@{from.domain}
            </p>
            <p className="from-sub">
              {from.show_nick && from.nickname ? `${from.nickname}, ` : ""}
              {from.color_name}
              {from.display_name ? `, ${from.display_name}` : ""}
              {from.source ? `, ${from.source}${from.services?.length ? ` (${from.services.join(" and ")})` : ""}` : ""}
            </p>
            {from.last_sent && <p className="hint">{from.last_sent}</p>}
          </div>
        </div>
      )}
      <H className="view-heading">{record ? recordHeading(view.title) : view.heading}</H>
      {view.message && <p className="hint">{view.message}</p>}
      {view.warnings?.map((w) => <LookAlike key={`${w.nickname}|${w.address}`} w={w} />)}
      {view.requires_ack && ack && (
        <label className="ack" htmlFor={ackId}>
          <input id={ackId} type="checkbox" checked={ack.checked} onChange={(e) => ack.onChange(e.target.checked)} />
          <span>I compared these addresses and this is the account I mean to use.</span>
        </label>
      )}
      {view.mail && !view.items && <MailBody mail={view.mail} record={record} trust={trust} applied={applied} label={view.mail.subject ? `Email: ${view.mail.subject}` : undefined} />}
      {view.calendar && <CalendarBody cal={view.calendar} />}
      {view.trust && (
        <section aria-label="Contacts to trust">
          <p>Account: {view.trust.account}</p>
          <ul className="plain">
            {view.trust.changes.map((c) => (
              <li key={c.address}>
                <span className="addr-text">{c.address}</span> <span className="tag">{c.to}</span>
              </li>
            ))}
          </ul>
        </section>
      )}
      {leave && count > 0 && (
        <>
          <p className="hint">Untick a message to leave it out. Each message is sent on its own, within the account's hourly limit.</p>
          <p className="hint" role="status">
            {kept} of {count} messages will be sent.
          </p>
        </>
      )}
      {view.items?.map((it, i) => (
        <div key={it.id} className="batch-item" role="group" aria-labelledby={`${itemId}-${i}`}>
          <h3 id={`${itemId}-${i}`}>
            Message {i + 1} of {count}
          </h3>
          {leave && (
            <label className="check">
              <input type="checkbox" checked={!leave.left.has(it.id)} onChange={(e) => leave.onChange(it.id, e.target.checked)} />
              <span>Include this message</span>
            </label>
          )}
          <MailBody mail={it.mail} record={record} trust={trust} label={`Message ${i + 1}`} />
        </div>
      ))}
    </article>
  );
}

// A detail pane that carries its account's tint.
export function TintedPane({ view, hex, className, children, ...rest }: { view?: ApprovalView; hex?: string; className?: string; children: React.ReactNode } & React.HTMLAttributes<HTMLDivElement>) {
  const ref = useRef<HTMLDivElement>(null);
  useTint(ref, view, hex);
  return (
    <div ref={ref} className={`tinted ${className ?? ""}`.trim()} {...rest}>
      {children}
    </div>
  );
}
