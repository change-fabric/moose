import { forwardRef, useId } from "react";
import { WarningIcon } from "./icons";

export interface BarProps {
  verb: string;
  busy: boolean;
  // why says, in words, why Approve is not available (expired, not acknowledged).
  why: string;
  canApprove: boolean;
  // dead is a request that can no longer be decided (expired, replayed, gone).
  dead: boolean;
  canSkip: boolean;
  confirmingDeny: boolean;
  error: string;
  onApprove: () => void;
  onAskDeny: () => void;
  onDeny: () => void;
  onKeep: () => void;
  onSkip: () => void;
}

// The permanent bottom approval bar. It is the last row of the detail grid, so
// it is on screen at every scroll position and the content scrolls above it.
export const ApprovalBar = forwardRef<HTMLButtonElement, BarProps>(function ApprovalBar(p, approveRef) {
  // The reason Approve is held is read out with the button.
  const msgId = useId();
  return (
    <div className="bar" role="group" aria-label="Decide this request">
      {(p.why || p.error) && (
        <p id={msgId} className={p.error ? "bar-msg bad" : "bar-msg"} role={p.error ? "alert" : undefined}>
          {p.error && <WarningIcon />} {p.error || p.why}
        </p>
      )}
      {p.confirmingDeny ? (
        <div className="bar-row">
          <p className="bar-ask" id="deny-ask">
            Deny this request? Your passkey is needed. Nothing will be sent.
          </p>
          <button type="button" className="btn danger-btn" disabled={p.busy} aria-describedby="deny-ask" onClick={p.onDeny} autoFocus>
            Deny with passkey
          </button>
          <button type="button" className="btn" disabled={p.busy} onClick={p.onKeep}>
            Keep request
          </button>
        </div>
      ) : (
        <div className="bar-row">
          <button ref={approveRef} type="button" className="btn primary" disabled={p.busy || !p.canApprove} aria-describedby={p.why || p.error ? msgId : undefined} onClick={p.onApprove}>
            {p.busy ? "Waiting for your passkey" : p.verb}
          </button>
          <button type="button" className="btn deny" disabled={p.busy || p.dead} onClick={p.onAskDeny}>
            Deny
          </button>
          {p.canSkip && (
            <button type="button" className="btn quiet" disabled={p.busy} onClick={p.onSkip}>
              Skip
            </button>
          )}
        </div>
      )}
    </div>
  );
});
