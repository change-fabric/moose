import type { RefObject } from "react";
import { type Filters, NO_FILTERS, OUTCOME_FACETS, RANGES, type Range, TYPE_LABEL, type ActionType } from "./model";
import { Sheet } from "./Sheet";

export interface Facets {
  types: ActionType[];
  accounts: { key: string; label: string }[];
  outcomes: string[];
}

const toggle = (list: string[], v: string) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);

interface Props {
  filters: Filters;
  onChange: (f: Filters) => void;
  facets: Facets;
  history: boolean;
  count: number;
  onClose: () => void;
  returnTo?: RefObject<HTMLElement | null>;
}

// The filter sheet. Facets update the count at once; "Show results" only
// dismisses. OR within a facet, AND across facets.
export function FilterSheet({ filters, onChange, facets, history, count, onClose, returnTo }: Props) {
  const none = JSON.stringify(filters) === JSON.stringify(NO_FILTERS);
  return (
    <Sheet
      title="Filters"
      returnTo={returnTo}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="btn quiet" onClick={() => onChange(NO_FILTERS)} disabled={none}>
            Clear all
          </button>
          <button type="button" className="btn primary" onClick={onClose}>
            Show {count} {count === 1 ? "result" : "results"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Close
          </button>
        </>
      }
    >
      <fieldset className="facet">
        <legend>Action type</legend>
        {facets.types.map((t) => (
          <label key={t} className="check">
            <input type="checkbox" checked={filters.types.includes(t)} onChange={() => onChange({ ...filters, types: toggle(filters.types, t) })} />
            <span>{TYPE_LABEL[t]}</span>
          </label>
        ))}
      </fieldset>
      <fieldset className="facet">
        <legend>Account</legend>
        {facets.accounts.length === 0 && <p className="hint">No accounts yet.</p>}
        {facets.accounts.map((a) => (
          <label key={a.key} className="check">
            <input type="checkbox" checked={filters.accounts.includes(a.key)} onChange={() => onChange({ ...filters, accounts: toggle(filters.accounts, a.key) })} />
            <span className="addr-text">{a.label}</span>
          </label>
        ))}
      </fieldset>
      {history && (
        <>
          <fieldset className="facet">
            <legend>Outcome</legend>
            {OUTCOME_FACETS.filter((o) => facets.outcomes.includes(o.key)).map((o) => (
              <label key={o.key} className="check">
                <input type="checkbox" checked={filters.outcomes.includes(o.key)} onChange={() => onChange({ ...filters, outcomes: toggle(filters.outcomes, o.key) })} />
                <span>{o.label}</span>
              </label>
            ))}
          </fieldset>
          <fieldset className="facet">
            <legend>Date</legend>
            {RANGES.map((r) => (
              <label key={r.key} className="check">
                <input type="radio" name="range" checked={filters.range === r.key} onChange={() => onChange({ ...filters, range: r.key as Range })} />
                <span>{r.label}</span>
              </label>
            ))}
          </fieldset>
        </>
      )}
    </Sheet>
  );
}
