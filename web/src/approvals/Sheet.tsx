import { type KeyboardEvent, type ReactNode, type RefObject, useEffect, useId, useRef } from "react";

const TABBABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

interface Props {
  title: string;
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
  className?: string;
  // returnTo is what opened the sheet. Safari does not focus a button on
  // click, so the opener is named, not read from document.activeElement.
  returnTo?: RefObject<HTMLElement | null>;
  // readable puts the scrolling body in the Tab order, for a sheet whose content
  // is text a keyboard user must be able to scroll (it may hold nothing else to focus).
  readable?: boolean;
}

// Sheet is a modal <dialog>: a bottom sheet below 768px (content-driven height
// up to about 90dvh, scrollable body, pinned footer) and a centered dialog
// above. It moves focus to its title on open, traps Tab, closes on Escape and
// returns focus to what opened it.
export function Sheet({ title, onClose, children, footer, className = "", returnTo, readable = false }: Props) {
  const ref = useRef<HTMLDialogElement>(null);
  const head = useRef<HTMLHeadingElement>(null);
  const id = useId();
  const close = useRef(onClose);
  close.current = onClose;

  useEffect(() => {
    const dlg = ref.current;
    const opener = returnTo?.current ?? (document.activeElement as HTMLElement | null);
    dlg?.showModal();
    head.current?.focus();
    return () => {
      if (dlg?.open) dlg.close();
      if (opener && opener.isConnected) opener.focus();
    };
  }, []);

  const onKeyDown = (e: KeyboardEvent<HTMLDialogElement>) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close.current();
      return;
    }
    if (e.key !== "Tab") return;
    const stops = Array.from(e.currentTarget.querySelectorAll<HTMLElement>(TABBABLE));
    if (!stops.length) return;
    const first = stops[0] as HTMLElement;
    const last = stops[stops.length - 1] as HTMLElement;
    const at = document.activeElement;
    if (e.shiftKey && (at === first || at === head.current)) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && at === last) {
      e.preventDefault();
      first.focus();
    }
  };

  return (
    <dialog
      ref={ref}
      className={`sheet ${className}`.trim()}
      aria-labelledby={id}
      onKeyDown={onKeyDown}
      onCancel={(e) => {
        e.preventDefault();
        close.current();
      }}
      onClick={(e) => {
        // The backdrop is the dialog element itself.
        if (e.target === e.currentTarget) close.current();
      }}
    >
      <div className="sheet-body">
        <h2 id={id} ref={head} tabIndex={-1} className="sheet-title">
          {title}
        </h2>
        <div className="sheet-scroll" {...(readable ? { tabIndex: 0, role: "region", "aria-label": `${title} content` } : {})}>
          {children}
        </div>
        {footer && <div className="sheet-foot">{footer}</div>}
      </div>
    </dialog>
  );
}
