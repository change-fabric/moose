import { useId, useRef, useState, type FormEvent } from "react";
import type { CatalogEntry } from "./types";
import { WarningIcon } from "./icons";
import { Disclosure } from "./Disclosure";

export const PROTON_ACTION = "/connect/proton/connect";

type Field = "username" | "password";
type Values = Record<Field, string>;

const LABELS: Record<Field, string> = { username: "Bridge username", password: "Bridge password" };
const ORDER: Field[] = ["username", "password"];

// validate is the same check the server makes; the server still decides.
export function validate(v: Values): Partial<Record<Field, string>> {
  const out: Partial<Record<Field, string>> = {};
  if (!/^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/.test(v.username.trim()))
    out.username = "Enter the Bridge username, which is your Proton address like name@proton.me.";
  if (v.password === "") out.password = "Enter the Bridge password shown in Proton Mail Bridge.";
  return out;
}

// fingerprintText groups a hex SHA-256 in pairs so two people can read it out.
export function fingerprintText(hex: string): string {
  return (hex.match(/.{1,2}/g) ?? []).join(":").toUpperCase();
}

// The Proton Mail connect form. It has two fields only: where Bridge is comes
// from the deployment, never from here. Submitting asks the server for the
// certificate fingerprint of Bridge (nothing is saved and no login is sent);
// the owner confirms it, and only then does the second post carry the pin, so
// the server logs in pinned to that certificate and seals the credential. Both
// steps go to one route and the password never touches the JSON API.
export function ProtonForm({ entry, csrf, prefill = "", onBack }: { entry: CatalogEntry; csrf: string; prefill?: string; onBack: () => void }) {
  const [values, setValues] = useState<Values>({ username: prefill, password: "" });
  const [errors, setErrors] = useState<Partial<Record<Field, string>>>({});
  const [fingerprint, setFingerprint] = useState("");
  const [failure, setFailure] = useState("");
  const [busy, setBusy] = useState(false);
  // Set when the owner confirms the certificate: the native post takes a few
  // seconds while the server logs in to Bridge, so the step says so at once.
  const [confirming, setConfirming] = useState(false);
  const form = useRef<HTMLFormElement>(null);
  const id = useId();

  const onSubmit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const found = validate(values);
    setErrors(found);
    setFailure("");
    const first = ORDER.find((f) => found[f]);
    if (first) {
      (form.current?.elements.namedItem(first) as HTMLElement | null)?.focus();
      return;
    }
    setBusy(true);
    try {
      const res = await fetch(PROTON_ACTION, {
        method: "POST",
        credentials: "same-origin",
        headers: { Accept: "application/json" },
        body: new URLSearchParams({ csrf, username: values.username.trim(), password: values.password }),
      });
      const ct = res.headers.get("Content-Type") ?? "";
      const body = ct.includes("json") ? ((await res.json()) as { fingerprint?: string; error?: string }) : {};
      if (res.ok && body.fingerprint) setFingerprint(body.fingerprint);
      else setFailure(body.error ?? "moose could not start the connection. Reload the page and try again. Nothing was saved.");
    } catch {
      setFailure("moose could not be reached. Nothing was saved.");
    } finally {
      setBusy(false);
    }
  };

  if (fingerprint) {
    const pairs = fingerprintText(fingerprint).split(":");
    return (
      <form method="post" action={PROTON_ACTION} className="smtpimap-form trust" onSubmit={() => setConfirming(true)} aria-busy={confirming || undefined}>
        <input type="hidden" name="csrf" value={csrf} />
        <input type="hidden" name="username" value={values.username.trim()} />
        <input type="hidden" name="password" value={values.password} />
        <input type="hidden" name="pin" value={fingerprint} />
        <p>Confirm this is the Proton Mail Bridge on your own computer.</p>
        <p className="muted">
          You are telling moose to trust the Bridge it reached. moose remembers this digital ID and refuses to connect
          later if it ever changes, until you confirm again.
        </p>
        <p className="muted">
          Confirm if you just opened Bridge on your own computer and started connecting this mailbox. If you are unsure,
          cancel.
        </p>
        <div className="trust-id">
          <p className="trust-label">Bridge&apos;s digital ID (certificate fingerprint)</p>
          <p className="mono trust-fp" aria-label="Certificate fingerprint" data-testid="fingerprint">
            {pairs.map((p, i) => (
              <span key={i}>{i < pairs.length - 1 ? `${p}:` : p}</span>
            ))}
          </p>
        </div>
        {confirming && (
          <p role="status" className="muted">
            Checking that moose can log in to Bridge. This takes a few seconds.
          </p>
        )}
        <div className="picker-actions">
          <button
            type="button"
            className="btn"
            disabled={confirming}
            onClick={() => {
              setFingerprint("");
              setValues((v) => ({ ...v, password: "" }));
            }}
          >
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={confirming}>
            {confirming ? "Connecting" : "Trust this Bridge and connect"}
          </button>
        </div>
      </form>
    );
  }

  const bad = ORDER.filter((f) => errors[f]);
  const input = (f: Field, type: string, hint?: string) => {
    const fid = `${id}-${f}`;
    const msg = errors[f];
    return (
      <div className="field" key={f}>
        <label htmlFor={fid}>{LABELS[f]}</label>
        <input
          id={fid}
          name={f}
          className="input"
          type={type}
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          value={values[f]}
          aria-invalid={msg ? "true" : undefined}
          aria-describedby={msg ? `${fid}-err` : hint ? `${fid}-hint` : undefined}
          onChange={(e) => setValues((cur) => ({ ...cur, [f]: e.target.value }))}
        />
        {hint && !msg && (
          <p id={`${fid}-hint`} className="muted">
            {hint}
          </p>
        )}
        {msg && (
          <p id={`${fid}-err`} className="field-error">
            <WarningIcon /> {msg}
          </p>
        )}
      </div>
    );
  };

  return (
    <form ref={form} method="post" action={PROTON_ACTION} noValidate onSubmit={onSubmit} className="smtpimap-form">
      <p>Enter the Bridge username and password from Proton Mail Bridge.</p>
      <Disclosure label="What to expect">
        {entry.help && <p>{entry.help}</p>}
        <p>The Bridge password is the one Bridge generates for mail apps, not your Proton password. It is kept sealed and never shown again.</p>
      </Disclosure>
      {bad.length > 0 && (
        <p role="alert" className="field-error">
          <WarningIcon /> {bad.length === 1 ? "One field needs attention." : `${bad.length} fields need attention.`}
        </p>
      )}
      {failure && (
        <p role="alert" className="field-error">
          <WarningIcon /> {failure}
        </p>
      )}
      {input("username", "text", "Your Proton address, as Bridge shows it for this account.")}
      {input("password", "password", "Use the Bridge password, not your Proton password.")}
      <div className="picker-actions">
        <button type="button" className="btn" onClick={onBack}>
          Back
        </button>
        <button type="submit" className="btn primary" disabled={busy}>
          {busy ? "Contacting Bridge" : "Continue"}
        </button>
      </div>
    </form>
  );
}
