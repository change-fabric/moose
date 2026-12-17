import { useId, useRef, useState, type ChangeEvent } from "react";
import { AccountMark } from "./AccountMark";
import { ApiError, removeLogo, setLogo } from "./api";
import { WarningIcon } from "./icons";
import type { Account, ActionResponse } from "./types";

const TYPES = "image/png,image/jpeg,image/webp";
// The server's own limit (logo.MaxUpload). Checked here too so a large file is
// refused before it is sent.
const MAX_BYTES = 2 * 1024 * 1024;

interface Props {
  account: Account;
  csrf: string;
  onChange: (a: Account) => void;
}

// Account logo: one button that opens the file chooser, and Remove once there
// is a logo. The server redraws whatever is sent, so the picture shown here is
// the stored one, never the file.
export function LogoPicker({ account, csrf, onChange }: Props) {
  const id = useId();
  const file = useRef<HTMLInputElement>(null);
  const choose = useRef<HTMLButtonElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState("");

  const run = async (fn: () => Promise<ActionResponse>, done: string) => {
    setBusy(true);
    setError(null);
    setStatus("");
    try {
      const r = await fn();
      if (r.account) onChange(r.account);
      setStatus(done);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "The logo could not be saved. Try again.");
    } finally {
      setBusy(false);
    }
  };

  const picked = (e: ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0];
    e.target.value = ""; // so choosing the same file again is a change
    if (!f) return;
    if (f.size > MAX_BYTES) {
      setStatus("");
      setError("That file is over 2 MB. Choose a smaller one.");
      return;
    }
    void run(() => setLogo(csrf, account.id, f), "Logo saved.");
  };

  return (
    <section className="logo-pick" aria-labelledby={`${id}-t`}>
      <h2 id={`${id}-t`}>Account logo</h2>
      <p id={`${id}-h`} className="muted">
        A small picture inside the account color. PNG, JPEG or WebP, up to 2 MB.
      </p>
      <div className="logo-row">
        {account.logo && (
          <AccountMark paint={account.color} accountId={account.id} logo={account.logo} alt={`Current logo of ${account.address}`}>
            {account.address.slice(0, 1).toUpperCase()}
          </AccountMark>
        )}
        <input ref={file} type="file" accept={TYPES} hidden aria-label={`Logo file for ${account.address}`} onChange={picked} />
        <button
          ref={choose}
          type="button"
          className="btn"
          aria-disabled={busy || undefined}
          aria-describedby={`${id}-h${error ? ` ${id}-e` : ""}`}
          onClick={() => !busy && file.current?.click()}
        >
          {account.logo ? "Replace logo" : "Add logo"}
        </button>
        {account.logo && (
          <button
            type="button"
            className="btn quiet"
            aria-disabled={busy || undefined}
            onClick={() => {
              if (busy) return;
              // This button goes away with the logo, so focus moves first.
              choose.current?.focus();
              void run(() => removeLogo(csrf, account.id), "Logo removed.");
            }}
          >
            Remove logo
          </button>
        )}
      </div>
      <p className="muted" role="status">
        {busy ? "Saving" : status}
      </p>
      {error && (
        <p id={`${id}-e`} className="field-error" role="alert">
          <WarningIcon /> {error}
        </p>
      )}
    </section>
  );
}
