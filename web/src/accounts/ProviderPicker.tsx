import { useEffect, useId, useRef, useState, type KeyboardEvent, type MouseEvent } from "react";
import { Disclosure } from "./Disclosure";
import type { CatalogEntry } from "./types";
import { ProviderMark } from "./ProviderMark";
import { SmtpImapForm } from "./SmtpImapForm";
import { ProtonForm } from "./ProtonForm";

function offers(e: CatalogEntry): string {
  if (e.availability !== "active") return "Coming soon";
  const { read, calendar } = e.capabilities;
  if (!read) return "Calendar only";
  return calendar ? "Mail and calendar" : "Mail";
}

// The state ids the step never shows: the 403 guidance belongs to the one
// return that actually hit it, which the server words as that return's error.
const NEVER_IN_PICKER = new Set(["google_403"]);

// unverifiedState is the catalog's unverified-app instruction, when the
// provider has one.
function unverifiedState(e: CatalogEntry) {
  return e.states.find((s) => s.id === "unverified_app");
}

// Guidance is every long paragraph the catalog carries for an active provider.
export function Guidance({ entry }: { entry: CatalogEntry }) {
  return (
    <>
      {entry.help && <p>{entry.help}</p>}
      {entry.states
        .filter((s) => s.kind === "auth" && !NEVER_IN_PICKER.has(s.id))
        .map((s) => (
          <p key={s.id}>
            <strong>{s.title}.</strong> {s.help}
          </p>
        ))}
    </>
  );
}

// Step is the second step of an OAuth provider: one sentence, the short
// address check when the provider has one, the long guidance behind a
// disclosure, and a Continue that posts to the provider's start route, a
// top-level navigation the browser follows to the provider.
function Step({ entry, csrf, onBack }: { entry: CatalogEntry; csrf: string; onBack: () => void }) {
  const unverified = unverifiedState(entry);
  const vendor = entry.label.split(" ")[0];
  return (
    <form method="post" action={`/connect/${encodeURIComponent(entry.id)}/start`} className="step">
      <input type="hidden" name="csrf" value={csrf} />
      <p>{`You will go to ${vendor} to approve access, then come back here.`}</p>
      {unverified && (
        <p className="step-safety">
          {`If ${vendor} says the app is unverified, tap Advanced and check that the address it names is this page's address. If it differs or none is shown, stop.`}
          <br />
          This page's address: <strong className="addr-text">{window.location.host}</strong>
        </p>
      )}
      <Disclosure label={unverified ? "Full address check and what to expect" : "What to expect"}>
        <Guidance entry={entry} />
      </Disclosure>
      <div className="picker-actions">
        <button type="button" className="btn" onClick={onBack}>
          Back
        </button>
        <button type="submit" className="btn primary">
          Continue
        </button>
      </div>
    </form>
  );
}

// Form is the second step of a provider that connects by credentials.
function Form(props: { entry: CatalogEntry; csrf: string; prefill?: string; onBack: () => void }) {
  if (props.entry.connect === "credentials_pinned") return <ProtonForm {...props} />;
  if (props.entry.connect === "credentials") return <SmtpImapForm {...props} />;
  return <Step {...props} />;
}

function Row({ e, onPick }: { e: CatalogEntry; onPick: (e: CatalogEntry) => void }) {
  const live = e.availability === "active";
  return (
    <button
      type="button"
      className={live ? "provider-row" : "provider-row is-disabled"}
      aria-disabled={live ? undefined : "true"}
      onClick={(ev) => (live ? onPick(e) : ev.preventDefault())}
    >
      <ProviderMark name={e.mark} />
      <span className="provider-text">
        <span className="provider-name">{e.label}</span>
        <span className="provider-sub">{offers(e)}</span>
      </span>
    </button>
  );
}

// The connect picker: a centered dialog on desktop, a bottom sheet on mobile
// (the same <dialog>; CSS moves it). Everything comes from the catalog, in the
// catalog's order (active first). The list is a logo, a name and one subtitle
// per provider; tapping an active one opens its short second step in the same
// dialog. A coming-soon row is aria-disabled, sends nothing and goes nowhere.
// initial opens the dialog at that provider's step, with prefill as the
// address, for a Reconnect; Back then closes it, since there is no list to
// return to.
export function ProviderPicker({
  catalog,
  csrf,
  onClose,
  initial,
  prefill,
}: {
  catalog: CatalogEntry[];
  csrf: string;
  onClose: () => void;
  initial?: CatalogEntry;
  prefill?: string;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const title = useRef<HTMLHeadingElement>(null);
  const titleId = useId();
  // The provider whose step is showing instead of the list.
  const [filling, setFilling] = useState<CatalogEntry | null>(initial ?? null);

  useEffect(() => {
    const dlg = ref.current;
    if (!dlg) return;
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (typeof dlg.showModal === "function") dlg.showModal();
    else dlg.setAttribute("open", "");
    return () => {
      if (typeof dlg.close === "function" && dlg.open) dlg.close();
      opener?.focus();
    };
  }, []);

  // The heading takes focus on open and on every move between list and step,
  // because the control that was tapped is gone.
  useEffect(() => {
    title.current?.focus();
  }, [filling]);

  const onKeyDown = (e: KeyboardEvent<HTMLDialogElement>) => {
    if (e.key === "Escape") {
      e.preventDefault();
      onClose();
    }
  };
  const onBackdrop = (e: MouseEvent<HTMLDialogElement>) => {
    if (e.target === e.currentTarget) onClose();
  };

  return (
    <dialog
      ref={ref}
      className="picker"
      aria-labelledby={titleId}
      onKeyDown={onKeyDown}
      onClick={onBackdrop}
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
    >
      <div className="picker-body">
        <h2 id={titleId} ref={title} tabIndex={-1}>
          {filling ? `${initial ? "Reconnect" : "Connect"} ${filling.label}` : "Connect an account"}
        </h2>
        {filling ? (
          <Form entry={filling} csrf={csrf} prefill={initial ? prefill : undefined} onBack={initial ? onClose : () => setFilling(null)} />
        ) : (
          <>
            <p className="muted">Choose where the mailbox lives.</p>
            <ul className="providers">
              {catalog.map((e) => (
                <li key={e.id}>
                  <Row e={e} onPick={setFilling} />
                </li>
              ))}
            </ul>
            <div className="picker-actions">
              <button type="button" className="btn" onClick={onClose}>
                Close
              </button>
            </div>
          </>
        )}
      </div>
    </dialog>
  );
}
