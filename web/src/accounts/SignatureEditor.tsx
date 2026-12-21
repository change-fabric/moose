import { useId, useState, type FormEvent } from "react";
import { ApiError, setSignature } from "./api";
import { WarningIcon } from "./icons";
import type { Account } from "./types";

// The server's own limit (store.MaxSignatureRunes), counted in characters.
export const MAX_SIGNATURE = 1000;

interface Props {
  account: Account;
  csrf: string;
  onChange: (a: Account) => void;
}

// Account signature: plain text that moose adds under every message it builds
// for this account, after the "-- " line. Only the owner sets it, here.
export function SignatureEditor({ account, csrf, onChange }: Props) {
  const id = useId();
  const saved = account.signature ?? "";
  const [text, setText] = useState(saved);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState("");
  const length = [...text].length;
  const over = length > MAX_SIGNATURE;

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    if (over) {
      setStatus("");
      setError(`Keep the signature to ${MAX_SIGNATURE} characters.`);
      return;
    }
    setBusy(true);
    setError(null);
    setStatus("");
    try {
      const r = await setSignature(csrf, account.id, text);
      if (r.account) {
        onChange(r.account);
        setText(r.account.signature ?? "");
      }
      setStatus(text.trim() === "" ? "Signature removed." : "Signature saved.");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "The signature could not be saved. Try again.");
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="signature" aria-labelledby={`${id}-t`}>
      <h2 id={`${id}-t`}>Signature</h2>
      <form onSubmit={(e) => void save(e)}>
        <label htmlFor={`${id}-sig`} className="muted" id={`${id}-h`}>
          Plain text added under every message moose sends from {account.address}. Leave it empty for none.
        </label>
        <textarea
          id={`${id}-sig`}
          rows={4}
          value={text}
          aria-describedby={`${id}-n${error ? ` ${id}-e` : ""}`}
          aria-invalid={over || undefined}
          onChange={(e) => {
            setText(e.target.value);
            setStatus("");
          }}
        />
        <p id={`${id}-n`} className="muted">
          {length} of {MAX_SIGNATURE} characters
        </p>
        <button type="submit" className="btn" aria-disabled={busy || undefined} disabled={text === saved && !busy}>
          {busy ? "Saving" : "Save signature"}
        </button>
      </form>
      {/* Only while there is something to say, so the row's other status
          line (the logo's) stays the one status region when this is quiet. */}
      {(busy || status) && (
        <p className="muted" role="status" aria-label="Signature status">
          {busy ? "Saving" : status}
        </p>
      )}
      {error && (
        <p id={`${id}-e`} className="field-error" role="alert">
          <WarningIcon /> {error}
        </p>
      )}
    </section>
  );
}
