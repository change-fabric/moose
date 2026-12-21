import { useId, useRef, useState, type FormEvent } from "react";
import type { CatalogEntry } from "./types";
import { WarningIcon } from "./icons";

export const SMTPIMAP_ACTION = "/connect/smtpimap/connect";
export const DEFAULT_SMTP_PORT = "587";
export const DEFAULT_IMAP_PORT = "993";

type Field = "address" | "smtp_host" | "smtp_port" | "imap_host" | "imap_port" | "username" | "password";
type Values = Record<Field, string>;

const ORDER: Field[] = ["address", "smtp_host", "smtp_port", "imap_host", "imap_port", "username", "password"];

const HOST = /^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/;

// validate returns one message per invalid field, in form order. Port, host and
// address checks are the same ones the server makes; the server still decides.
export function validate(v: Values): Partial<Record<Field, string>> {
  const out: Partial<Record<Field, string>> = {};
  const addr = v.address.trim();
  if (!/^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/.test(addr)) out.address = "Enter the mailbox address, like name@example.com.";
  if (!HOST.test(v.smtp_host.trim())) out.smtp_host = "Enter the SMTP server as a host name only, like smtp.example.com.";
  const port = (p: string) => /^\d{1,5}$/.test(p.trim()) && Number(p) >= 1 && Number(p) <= 65535;
  if (!port(v.smtp_port)) out.smtp_port = "The SMTP port must be a number from 1 to 65535. 587 is usual.";
  if (!HOST.test(v.imap_host.trim())) out.imap_host = "Enter the IMAP server as a host name only, like imap.example.com.";
  if (!port(v.imap_port)) out.imap_port = "The IMAP port must be a number from 1 to 65535. 993 is usual.";
  if (v.username.trim() === "") out.username = "Enter the login name for the mail servers.";
  if (v.password === "") out.password = "Enter the password for the mail servers.";
  return out;
}

const LABELS: Record<Field, string> = {
  address: "Mailbox address",
  smtp_host: "SMTP server",
  smtp_port: "SMTP port",
  imap_host: "IMAP server",
  imap_port: "IMAP port",
  username: "Login name",
  password: "Password",
};

// The credential form for a provider that connects without OAuth. It is a real
// form post (a top-level navigation) with the CSRF token as a field, like the
// OAuth rows, so the password goes to one route and never through the JSON
// API. The server checks the hosts against its allowlist, logs in to both
// servers and only then stores the sealed credential.
export function SmtpImapForm({ entry, csrf, prefill = "", onBack }: { entry: CatalogEntry; csrf: string; prefill?: string; onBack: () => void }) {
  const [values, setValues] = useState<Values>({
    address: prefill, smtp_host: "", smtp_port: DEFAULT_SMTP_PORT, imap_host: "", imap_port: DEFAULT_IMAP_PORT, username: prefill, password: "",
  });
  const [errors, setErrors] = useState<Partial<Record<Field, string>>>({});
  const [userEdited, setUserEdited] = useState(false);
  const form = useRef<HTMLFormElement>(null);
  const id = useId();

  const set = (f: Field, v: string) =>
    setValues((cur) => {
      const next = { ...cur, [f]: v };
      // The login is usually the address until the owner says otherwise.
      if (f === "address" && !userEdited) next.username = v;
      return next;
    });

  const onSubmit = (e: FormEvent<HTMLFormElement>) => {
    const found = validate(values);
    setErrors(found);
    const first = ORDER.find((f) => found[f]);
    if (first) {
      e.preventDefault();
      (form.current?.elements.namedItem(first) as HTMLElement | null)?.focus();
    }
  };

  const bad = ORDER.filter((f) => errors[f]);
  const input = (f: Field, props: { type?: string; autoComplete?: string; inputMode?: "numeric" | "email"; hint?: string }) => {
    const fid = `${id}-${f}`;
    const msg = errors[f];
    return (
      <div className="field" key={f}>
        <label htmlFor={fid}>{LABELS[f]}</label>
        <input
          id={fid}
          name={f}
          className="input"
          type={props.type ?? "text"}
          inputMode={props.inputMode}
          autoComplete={props.autoComplete ?? "off"}
          autoCapitalize="off"
          spellCheck={false}
          value={values[f]}
          aria-invalid={msg ? "true" : undefined}
          aria-describedby={msg ? `${fid}-err` : props.hint ? `${fid}-hint` : undefined}
          onChange={(e) => {
            if (f === "username") setUserEdited(true);
            set(f, e.target.value);
          }}
        />
        {props.hint && !msg && (
          <p id={`${fid}-hint`} className="muted">
            {props.hint}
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
    <form ref={form} method="post" action={SMTPIMAP_ACTION} noValidate onSubmit={onSubmit} className="smtpimap-form">
      <input type="hidden" name="csrf" value={csrf} />
      <p className="muted">{entry.help}</p>
      {bad.length > 0 && (
        <p role="alert" className="field-error">
          <WarningIcon /> {bad.length === 1 ? "One field needs attention." : `${bad.length} fields need attention.`}
        </p>
      )}
      {input("address", { type: "email", inputMode: "email", autoComplete: "off" })}
      {input("smtp_host", { hint: "The server that sends mail. It must offer STARTTLS." })}
      {input("smtp_port", { inputMode: "numeric" })}
      {input("imap_host", { hint: "The server that holds the mail. moose connects with TLS." })}
      {input("imap_port", { inputMode: "numeric" })}
      {input("username", { autoComplete: "off" })}
      {input("password", { type: "password", autoComplete: "off", hint: "moose checks this login on both servers, then keeps it sealed. It is never shown again." })}
      <div className="picker-actions">
        <button type="button" className="btn" onClick={onBack}>
          Back
        </button>
        <button type="submit" className="btn primary">
          Connect and verify
        </button>
      </div>
    </form>
  );
}
