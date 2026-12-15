import { useEffect, useId, useRef, useState, type KeyboardEvent, type MouseEvent } from "react";
import type { CatalogEntry } from "./types";
import { ProviderMark } from "./ProviderMark";
import { SmtpImapForm } from "./SmtpImapForm";
import { ProtonForm } from "./ProtonForm";

function offers(e: CatalogEntry): string {
  if (e.availability !== "active") return "Coming soon";
  return e.capabilities.calendar ? "Mail and calendar" : "Mail";
}

// Form is the credential form a catalog entry asks for.
function Form(props: { entry: CatalogEntry; csrf: string; onBack: () => void }) {
  return props.entry.connect === "credentials_pinned" ? <ProtonForm {...props} /> : <SmtpImapForm {...props} />;
}

// The connect picker: a centered dialog on desktop, a bottom sheet on mobile
// (the same <dialog>; CSS moves it). Everything comes from the catalog. An
// active provider's row is a form that posts to its start route, a top-level
// navigation the browser follows to the provider. A coming-soon row is
// aria-disabled, sends nothing and goes nowhere.
export function ProviderPicker({ catalog, csrf, onClose }: { catalog: CatalogEntry[]; csrf: string; onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null);
  const title = useRef<HTMLHeadingElement>(null);
  const titleId = useId();
  // The provider whose credential form is showing instead of the list.
  const [filling, setFilling] = useState<CatalogEntry | null>(null);

  useEffect(() => {
    const dlg = ref.current;
    if (!dlg) return;
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (typeof dlg.showModal === "function") dlg.showModal();
    else dlg.setAttribute("open", "");
    title.current?.focus();
    return () => {
      if (typeof dlg.close === "function" && dlg.open) dlg.close();
      opener?.focus();
    };
  }, []);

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
          {filling ? `Connect ${filling.label}` : "Connect an account"}
        </h2>
        {filling ? (
          <Form
            entry={filling}
            csrf={csrf}
            onBack={() => {
              setFilling(null);
              title.current?.focus();
            }}
          />
        ) : (
        <>
        <p className="muted">Choose where the mailbox lives. You approve access on that provider's own page.</p>
        <ul className="providers">
          {catalog.map((e) => (
            <li key={e.id}>
              {e.availability === "active" && (e.connect === "credentials" || e.connect === "credentials_pinned") ? (
                <button type="button" className="provider-row" onClick={() => setFilling(e)}>
                  <ProviderMark name={e.mark} />
                  <span className="provider-text">
                    <span className="provider-name">{e.label}</span>
                    <span className="provider-sub">{offers(e)}</span>
                  </span>
                </button>
              ) : e.availability === "active" ? (
                <form method="post" action={`/connect/${encodeURIComponent(e.id)}/start`}>
                  <input type="hidden" name="csrf" value={csrf} />
                  <button type="submit" className="provider-row">
                    <ProviderMark name={e.mark} />
                    <span className="provider-text">
                      <span className="provider-name">{e.label}</span>
                      <span className="provider-sub">{offers(e)}</span>
                    </span>
                  </button>
                </form>
              ) : (
                <button type="button" className="provider-row is-disabled" aria-disabled="true" onClick={(ev) => ev.preventDefault()}>
                  <ProviderMark name={e.mark} />
                  <span className="provider-text">
                    <span className="provider-name">{e.label}</span>
                    <span className="provider-sub">{offers(e)}</span>
                  </span>
                </button>
              )}
              {e.availability === "active" && (
                <div className="provider-help">
                  {e.help && <p>{e.help}</p>}
                  {e.states
                    .filter((s) => s.kind === "auth")
                    .map((s) => (
                      <p key={s.id}>
                        <strong>{s.title}.</strong> {s.help}
                        {s.id === "unverified_app" && (
                          <>
                            {" "}This page's address: <strong className="addr-text">{window.location.host}</strong>
                          </>
                        )}
                      </p>
                    ))}
                </div>
              )}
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
