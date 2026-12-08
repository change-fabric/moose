import { forwardRef } from "react";
import { Swatch } from "../accounts/Swatch";
import { TypeIcon } from "./icons";
import { compactAge, type Row, TYPE_LABEL } from "./model";

interface Props {
  rows: Row[];
  label: string;
  openId: string;
  nowMs: number;
  history: boolean;
  select: boolean;
  picked: Set<string>;
  // bulkable says whether a row can be ticked in select mode.
  bulkable: (id: string) => boolean;
  onOpen: (id: string) => void;
  onToggle: (id: string) => void;
  rowRef: (id: string, el: HTMLElement | null) => void;
  onScroll: () => void;
}

// The queue: one unified list across action types, newest first. Each row
// leads with the account's full address and color, then the action icon, the
// subject, and a compact age. A normal click opens the detail; selection
// happens only in select mode.
export const RowList = forwardRef<HTMLUListElement, Props>(function RowList(p, ref) {
  return (
    <ul ref={ref} className="rows" aria-label={p.label} onScroll={p.onScroll}>
      {p.rows.map((r) => {
        const open = r.id === p.openId;
        const body = (
          <>
            {r.paint ? <Swatch paint={r.paint} className="swatch-dot-sm" /> : <span className="swatch-dot-sm swatch-none" aria-hidden="true" />}
            <span className="row-main">
              <span className="row-acct mono addr-text">{r.accountLabel}</span>
              <span className="row-title">{r.title}</span>
              <span className="row-meta">
                <TypeIcon type={r.type} /> {TYPE_LABEL[r.type]}
                {p.history && r.stateLabel ? <span className="row-state"> · {r.stateLabel}</span> : null}
              </span>
            </span>
            <span className="row-age" title={r.created}>
              {compactAge(p.history ? (r.stamp ?? r.created) : r.created, p.nowMs)}
            </span>
          </>
        );
        if (p.select && !p.history) {
          const ok = p.bulkable(r.id);
          return (
            <li key={r.id} data-id={r.id} className={`row-item${p.picked.has(r.id) ? " is-picked" : ""}`}>
              <label className="row row-select" ref={(el) => p.rowRef(r.id, el)}>
                <input type="checkbox" checked={p.picked.has(r.id)} disabled={!ok} onChange={() => p.onToggle(r.id)} aria-label={`Select ${r.accountLabel}: ${r.title}`} />
                {body}
                {!ok && <span className="row-note">Decide on its own</span>}
              </label>
            </li>
          );
        }
        return (
          <li key={r.id} data-id={r.id} className="row-item">
            <button type="button" className="row" aria-current={open ? "true" : undefined} onClick={() => p.onOpen(r.id)} ref={(el) => p.rowRef(r.id, el)}>
              {body}
            </button>
          </li>
        );
      })}
    </ul>
  );
});
