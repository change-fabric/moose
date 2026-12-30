import { useId, useState } from "react";
import { AccountMark } from "./AccountMark";
import { ApiError, disableSend, disconnect, enableSend, grantCalendar } from "./api";
import { ColorPicker } from "./ColorPicker";
import { CheckIcon, ChevronIcon, MinusIcon, WarningIcon } from "./icons";
import { LogoPicker } from "./LogoPicker";
import { SignatureEditor } from "./SignatureEditor";
import { ProviderPicker } from "./ProviderPicker";
import { navigate } from "./nav";
import { ProviderMark } from "./ProviderMark";
import type { Account, ActionResponse, CapabilityId, CatalogEntry, Capability, Preset } from "./types";

const CAP_TITLE: Record<CapabilityId, string> = { read: "Read email", send: "Send email", calendar: "Calendar" };
// What a capability gives Claude: stated as fact only while it works, and as
// what it would give otherwise, so a broken or ungranted row never claims access.
const CAP_BLURB: Record<CapabilityId, { now: string; then: string }> = {
  read: { now: "Claude can read this mailbox.", then: "Once this works, Claude can read this mailbox." },
  send: { now: "Every send needs your passkey approval.", then: "When sending is on, every send needs your passkey approval." },
  calendar: { now: "Claude can read and manage this calendar.", then: "Once granted, Claude can read and manage this calendar." },
};

// States that mean the capability works, as opposed to one that is off or needs you.
// capsFor hides the mail capabilities (read, send) on an account that did not
// grant mail, such as a calendar-only connect. Calendar always stays: on a mail
// account it is where the owner grants it. A server that does not say what the
// account granted keeps every capability.
export function capsFor(account: Pick<Account, "capabilities" | "services">): Capability[] {
  const s = account.services;
  return s && !s.includes("mail") ? account.capabilities.filter((c) => c.id === "calendar") : account.capabilities;
}

function blurb(c: Capability): string {
  if (GOOD.has(c.state)) return CAP_BLURB[c.id].now;
  if (c.id === "calendar" && c.state === "needs_reconnect") return "Once reconnected, Claude can read and manage this calendar.";
  return CAP_BLURB[c.id].then;
}

const GOOD = new Set(["ok", "on", "granted"]);
const BAD = new Set(["needs_reconnect", "error", "partial"]);

function StateMark({ state }: { state: string }) {
  if (GOOD.has(state)) return <CheckIcon />;
  if (BAD.has(state)) return <WarningIcon />;
  return <MinusIcon />;
}

interface Props {
  account: Account;
  entry: CatalogEntry | undefined;
  presets: Preset[];
  csrf: string;
  // primary marks this row's Reconnect as the page's one primary action.
  primary?: boolean;
  onChange: (a: Account) => void;
}

// One account: a compact row, expanded in place into its capability rows,
// color, last use and a separate danger area. Everything provider-specific
// (label, mark, state wording) comes from the catalog entry.
export function AccountRow({ account, entry, presets, csrf, primary = false, onChange }: Props) {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [typed, setTyped] = useState("");
  const [confirmError, setConfirmError] = useState<string | null>(null);
  const [googleKept, setGoogleKept] = useState(false);
  const uid = useId();
  const panel = `${uid}-panel`;
  const healthy = !account.attention && account.status === "ok";
  // A disconnected or turned-off account is a state the owner chose, not a
  // fault: it reads muted, without the warning icon.
  const tone = healthy ? "ok" : account.attention ? "bad" : "off";
  const label = entry?.label ?? account.provider;

  const run = async (key: string, fn: () => Promise<ActionResponse>): Promise<ActionResponse | null> => {
    setBusy(key);
    setError(null);
    try {
      const r = await fn();
      if (r.approval_url) navigate(r.approval_url);
      else if (r.redirect_url) navigate(r.redirect_url);
      else if (r.account) onChange(r.account);
      return r;
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, "error", "That did not work. Try again."));
      return null;
    } finally {
      setBusy(null);
    }
  };

  const handlers: Record<string, () => Promise<ActionResponse>> = {
    "enable-send": () => enableSend(csrf, account.id),
    "disable-send": () => disableSend(csrf, account.id),
    "grant-calendar": () => grantCalendar(csrf, account.id),
  };

  const [reconnecting, setReconnecting] = useState(false);
  // A form-connected provider has no OAuth start: its Reconnect opens the
  // provider's connect form for this address.
  const startForm = (action: { id: string; label: string; form?: boolean }) =>
    action.form && entry ? (
      <div key={action.id} className="inline-form">
        <button type="button" className={primary ? "btn primary" : "btn"} aria-haspopup="dialog" onClick={() => setReconnecting(true)}>
          {action.label}
        </button>
      </div>
    ) : (
    <form key={action.id} method="post" action={`/connect/${encodeURIComponent(account.provider)}/start`} className="inline-form">
      <input type="hidden" name="csrf" value={csrf} />
      <input type="hidden" name="account_id" value={account.id} />
      <button type="submit" className={primary && action.id === "reconnect" ? "btn primary" : "btn"}>
        {action.label}
      </button>
    </form>
  );
  const reconnect = account.actions.find((a) => a.id === "reconnect");
  // A service that lost access carries Reconnect on its own line.
  const onLine = capsFor(account).some((c) => c.actions.some((a) => a.id === "reconnect"));
  const refresh = account.actions.find((a) => a.id === "refresh-consent");

  const confirmDisconnect = async () => {
    setConfirmError(null);
    try {
      const r = await disconnect(csrf, account.id, typed);
      setGoogleKept(r.google_kept === true);
      if (r.account) onChange(r.account);
      setConfirming(false);
      setTyped("");
    } catch (e) {
      setConfirmError(e instanceof ApiError ? e.message : "That did not work. Try again.");
    }
  };

  return (
    <li className={`acct${account.attention ? " is-attention" : ""}`} data-account={account.id}>
      <div className="acct-head">
        <button type="button" className="acct-toggle" aria-expanded={open} aria-controls={open ? panel : undefined} onClick={() => setOpen(!open)}>
          <AccountMark paint={account.color} accountId={account.id} logo={account.logo}>
            {account.address.slice(0, 1).toUpperCase()}
          </AccountMark>
          <span className="acct-main">
            <span className="addr">{account.address}</span>
            <span className="acct-sub">
              <ProviderMark name={entry?.mark ?? ""} />
              <span>{label}</span>
              <span className={`status ${tone}`}>
                {tone === "ok" ? <CheckIcon /> : tone === "bad" ? <WarningIcon /> : null}
                {account.status_label}
              </span>
            </span>
            <span className="acct-caps">
              {account.status !== "disconnected" && account.services && !account.services.includes("mail") && <span className="cap-ind">Email: Not connected</span>}
              {capsFor(account).map((c) => (
                <span key={c.id} className={c.state === "needs_reconnect" ? "cap-ind bad" : "cap-ind"}>
                  {CAP_TITLE[c.id]}: {c.summary}
                </span>
              ))}
            </span>
          </span>
          <ChevronIcon />
        </button>
        {!open && reconnect && startForm(reconnect)}
      </div>
      {reconnecting && entry && (
        <ProviderPicker catalog={[entry]} csrf={csrf} initial={entry} prefill={account.address} onClose={() => setReconnecting(false)} />
      )}

      {open && (
        <div id={panel} className="acct-panel" role="region" aria-label={`${account.address} details`}>
          {account.problem && (
            <p className="note bad">
              <WarningIcon /> {account.problem}
            </p>
          )}
          {reconnect && !onLine && <div className="row-action">{startForm(reconnect)}</div>}
          {account.states.map((id) => {
            const s = entry?.states.find((x) => x.id === id);
            // The problem line above already says access was lost; its
            // reconnect state would only repeat it.
            if (account.problem && s?.kind === "reconnect") return null;
            return s ? (
              <p key={id} className="note">
                <strong>{s.title}.</strong> {s.help}
              </p>
            ) : null;
          })}
          {error && (
            <p className="field-error" role="alert">
              <WarningIcon /> {error.message}
              {error.action && (
                <>
                  {" "}
                  <a href={error.action.href}>{error.action.label}</a>
                </>
              )}
            </p>
          )}

          <ul className="caps">
            {capsFor(account).map((c: Capability) => (
              <li key={c.id} className="cap" data-state={c.state}>
                <div className="cap-text">
                  <h2>{CAP_TITLE[c.id]}</h2>
                  <p className={`cap-summary ${GOOD.has(c.state) ? "ok" : BAD.has(c.state) ? "bad" : ""}`}>
                    <StateMark state={c.state} /> {c.summary}
                  </p>
                  <p className="muted">{blurb(c)}</p>
                  {c.note && c.note !== account.problem && <p className="muted">{c.note}</p>}
                </div>
                <div className="cap-actions">
                  {c.actions.map((a) => {
                    if (a.id === "reconnect") return startForm(a);
                    const h = handlers[a.id];
                    return h ? (
                      <button key={a.id} type="button" className="btn" disabled={busy !== null} onClick={() => void run(a.id, h)}>
                        {busy === a.id ? "Working" : a.label}
                      </button>
                    ) : null;
                  })}
                </div>
              </li>
            ))}
          </ul>

          {refresh && <div className="row-action">{startForm(refresh)}</div>}

          <ColorPicker account={account} presets={presets} csrf={csrf} onChange={onChange} />
          {account.status !== "disconnected" && <LogoPicker account={account} csrf={csrf} onChange={onChange} />}
          {account.status !== "disconnected" && account.services?.includes("mail") && (
            <SignatureEditor account={account} csrf={csrf} onChange={onChange} />
          )}

          <p className="muted last-used">{account.last_used}</p>

          <section className="danger" aria-labelledby={`${uid}-danger`}>
            <h2 id={`${uid}-danger`}>Disconnect</h2>
            {account.can_disconnect ? (
              <>
                <p className="muted">
                  This deletes the stored {label} tokens{account.logo ? " and the logo" : ""} for {account.address}{account.provider === "google" ? " and removes moose's access at Google" : ""}. Claude loses access until you connect it again.
                </p>
                {!confirming ? (
                  <button type="button" className="btn danger-btn" onClick={() => setConfirming(true)}>
                    Disconnect
                  </button>
                ) : (
                  <form
                    className="confirm"
                    onSubmit={(e) => {
                      e.preventDefault();
                      void confirmDisconnect();
                    }}
                  >
                    <label htmlFor={`${uid}-confirm`}>Type {account.address} to confirm</label>
                    <input
                      id={`${uid}-confirm`}
                      className="input"
                      value={typed}
                      autoComplete="off"
                      spellCheck={false}
                      autoCapitalize="off"
                      aria-describedby={confirmError ? `${uid}-confirm-err` : undefined}
                      aria-invalid={confirmError ? true : undefined}
                      onChange={(e) => {
                        setTyped(e.target.value);
                        setConfirmError(null);
                      }}
                    />
                    {confirmError && (
                      <p id={`${uid}-confirm-err`} className="field-error" role="alert">
                        <WarningIcon /> {confirmError}
                      </p>
                    )}
                    <div className="confirm-actions">
                      <button type="submit" className="btn danger-btn" disabled={typed.trim() === ""}>
                        Disconnect account
                      </button>
                      <button
                        type="button"
                        className="btn"
                        onClick={() => {
                          setConfirming(false);
                          setTyped("");
                          setConfirmError(null);
                        }}
                      >
                        Cancel
                      </button>
                    </div>
                  </form>
                )}
              </>
            ) : (
              <>
                <p className="muted">This account is disconnected. Its tokens were deleted.</p>
                {googleKept && (
                  <p className="field-error" role="alert">
                    <WarningIcon /> Google did not confirm that it removed moose's access.{" "}
                    <a href="https://myaccount.google.com/connections">Remove it in your Google Account</a>
                  </p>
                )}
              </>
            )}
          </section>
        </div>
      )}
    </li>
  );
}
