import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ApiError, loadAccounts } from "./api";
import { AccountRow } from "./AccountRow";
import { CheckIcon, WarningIcon } from "./icons";
import { ProviderPicker } from "./ProviderPicker";
import { ROUTES } from "../shell/router";
import type { Account, AccountsResponse } from "./types";
import "./accounts.css";

type Load = { status: "loading" } | { status: "error"; error: ApiError } | { status: "ready"; data: AccountsResponse };

// Blocked says that the browser refused to follow a form to the provider. It
// takes focus because the control that was pressed can be far down the list.
function Blocked() {
  const ref = useRef<HTMLAnchorElement>(null);
  useEffect(() => ref.current?.focus(), []);
  return (
    <div className="blocked" role="alert">
      <p className="field-error">
        <WarningIcon /> Your browser blocked the move to the provider's sign-in page. No account was connected. Load this page again, then retry.
      </p>
      <p className="muted">If it is blocked again, loading the page will not help. Ask whoever runs this moose whether your sign-in page is allowed.</p>
      <a ref={ref} className="btn" href={ROUTES.accounts}>
        Load the page again
      </a>
    </div>
  );
}

// The accounts workspace: one bordered list, a single primary action, and Sign
// out. The primary is Connect (it opens the provider picker) unless an account
// has lost access: then repairing it comes first, so that account's Reconnect
// is the primary and Connect turns outline. Data comes from
// /connect/api/accounts; OAuth start, reconnect and sign-out are real form
// posts because the browser must follow the redirect.
export function Accounts() {
  const [load, setLoad] = useState<Load>({ status: "loading" });
  const [picking, setPicking] = useState(false);
  // How many times the browser has refused a hop; each one shows the message anew.
  const [blocked, setBlocked] = useState(0);
  const connect = useRef<HTMLButtonElement>(null);

  // A form whose redirect the page's policy refuses leaves the page as it was,
  // with nothing to see. The violation event is the only sign of it. The picker
  // closes because it would cover the message.
  useEffect(() => {
    const on = (e: SecurityPolicyViolationEvent) => {
      // A report-only policy fires the same event but blocks nothing.
      if (e.effectiveDirective !== "form-action" || e.disposition !== "enforce") return;
      setPicking(false);
      setBlocked((n) => n + 1);
    };
    document.addEventListener("securitypolicyviolation", on);
    return () => document.removeEventListener("securitypolicyviolation", on);
  }, []);

  const fetchAll = useCallback(() => {
    setLoad({ status: "loading" });
    loadAccounts(window.location.search).then(
      (data) => {
        setLoad({ status: "ready", data });
        // The notice came from the redirect's query; reloading must not repeat it.
        if (window.location.search) window.history.replaceState(null, "", window.location.pathname);
      },
      (error: unknown) => setLoad({ status: "error", error: error instanceof ApiError ? error : new ApiError(0, "error", "Accounts could not be loaded.") }),
    );
  }, []);
  useEffect(fetchAll, [fetchAll]);

  const replace = useCallback((a: Account) => {
    setLoad((cur) => (cur.status === "ready" ? { status: "ready", data: { ...cur.data, accounts: cur.data.accounts.map((x) => (x.id === a.id ? a : x)) } } : cur));
  }, []);

  const entries = useMemo(() => (load.status === "ready" ? new Map(load.data.catalog.map((e) => [e.id, e])) : new Map()), [load]);

  if (load.status === "loading") {
    return (
      <div>
        <h1>Accounts</h1>
        <p role="status" className="muted">
          Loading accounts
        </p>
      </div>
    );
  }
  if (load.status === "error") {
    return (
      <div>
        <h1>Accounts</h1>
        <p className="field-error" role="alert">
          <WarningIcon /> {load.error.message}
          {load.error.action && (
            <>
              {" "}
              <a href={load.error.action.href}>{load.error.action.label}</a>
            </>
          )}
        </p>
        <button type="button" className="btn" onClick={fetchAll}>
          Try again
        </button>
      </div>
    );
  }

  const { data } = load;
  const repair = data.accounts.find((a) => a.attention && a.actions.some((x) => x.id === "reconnect"))?.id;
  return (
    <div className="accounts">
      <header className="acc-head">
        <div>
          <h1>Accounts</h1>
          <p className="muted">{data.summary || "The mail accounts Claude can reach through moose."}</p>
        </div>
        <button ref={connect} type="button" className={repair ? "btn" : "btn primary"} aria-haspopup="dialog" onClick={() => setPicking(true)}>
          Connect
        </button>
      </header>

      {blocked > 0 && <Blocked key={blocked} />}
      {blocked === 0 && data.notice && (
        <div className={data.notice_bad ? "notice bad" : "notice"} role="status">
          {data.notice_bad ? <WarningIcon /> : <CheckIcon />}
          <div className="notice-text">
            <p className="notice-title">{data.notice_parts?.title ?? data.notice}</p>
            {data.notice_parts && <p>{data.notice_parts.account}</p>}
            {data.notice_parts?.detail && <p className="notice-detail">{data.notice_parts.detail}</p>}
          </div>
        </div>
      )}
      {data.send_note && <p className="muted">{data.send_note}</p>}

      {data.accounts.length === 0 ? (
        <div className="empty">
          <h2>No accounts yet</h2>
          <p className="muted">Connect a mail account so Claude can read it. Sending stays off until you turn it on and approve with your passkey.</p>
        </div>
      ) : (
        <ul className="acct-list" aria-label="Connected accounts">
          {data.accounts.map((a) => (
            <AccountRow key={a.id} account={a} entry={entries.get(a.provider)} presets={data.presets} csrf={data.csrf} primary={a.id === repair} onChange={replace} />
          ))}
        </ul>
      )}

      <footer className="acc-foot">
        <form method="post" action="/connect/signout">
          <input type="hidden" name="csrf" value={data.csrf} />
          <button type="submit" className="btn">
            Sign out
          </button>
        </form>
      </footer>

      {picking && (
        <ProviderPicker
          catalog={data.catalog}
          csrf={data.csrf}
          onClose={() => {
            setPicking(false);
            connect.current?.focus();
          }}
        />
      )}
    </div>
  );
}
