import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { ApiError, setColor } from "./api";
import { normalizeHex, previewInk } from "./color";
import { CheckIcon, PlusIcon, WarningIcon } from "./icons";
import { Swatch } from "./Swatch";
import type { Account, Preset } from "./types";

const HEX_HELP = "Enter a color like #3A6EA5";

interface Props {
  account: Account;
  presets: Preset[];
  csrf: string;
  onChange: (a: Account) => void;
}

type Choice = { kind: "preset"; preset: Preset } | { kind: "custom" };

// Account color: the presets as a radio group (arrow keys move and select, one
// tab stop), then an outlined + that opens the custom color editor. A preset
// persists on selection. The pattern is never chosen here: it is assigned when
// the account is created and is the cue for readers who cannot tell colors apart.
export function ColorPicker({ account, presets, csrf, onChange }: Props) {
  const titleId = useId();
  const [error, setError] = useState<string | null>(null);
  const [customOpen, setCustomOpen] = useState(false);
  const plus = useRef<HTMLButtonElement>(null);
  const radios = useRef<Array<HTMLButtonElement | null>>([]);
  // Selections run one after another so the last one made is the one stored.
  const queue = useRef<Promise<unknown>>(Promise.resolve());

  const current = account.color.hex;
  const choices: Choice[] = presets.map((preset) => ({ kind: "preset", preset }));
  if (!account.color.preset) choices.push({ kind: "custom" });
  const selected = choices.findIndex((c) => (c.kind === "preset" ? c.preset.hex === current : true));
  const tabStop = selected >= 0 ? selected : 0;

  const choose = (p: Preset) => {
    if (p.hex === current) return;
    setError(null);
    queue.current = queue.current.then(async () => {
      try {
        const r = await setColor(csrf, account.id, { preset: p.name });
        if (r.account) onChange(r.account);
      } catch (e) {
        setError(e instanceof ApiError ? e.message : "The color could not be saved. Try again.");
      }
    });
  };

  const onKey = (i: number) => (e: KeyboardEvent<HTMLButtonElement>) => {
    const n = choices.length;
    let to = -1;
    if (e.key === "ArrowRight" || e.key === "ArrowDown") to = (i + 1) % n;
    else if (e.key === "ArrowLeft" || e.key === "ArrowUp") to = (i - 1 + n) % n;
    else if (e.key === "Home") to = 0;
    else if (e.key === "End") to = n - 1;
    if (to < 0) return;
    e.preventDefault();
    radios.current[to]?.focus();
    const c = choices[to];
    if (c?.kind === "preset") choose(c.preset);
  };

  return (
    <section className="color" aria-labelledby={titleId}>
      <h2 id={titleId}>Account color</h2>
      <div className="swatches">
        <div role="radiogroup" aria-labelledby={titleId} className="swatch-group">
          {choices.map((c, i) => {
            const on = i === selected;
            const name = c.kind === "preset" ? c.preset.name : `Custom ${current.toUpperCase()}`;
            const paint =
              c.kind === "preset"
                ? { hex: c.preset.hex, ink: c.preset.ink, overlay: previewInk(c.preset.hex).overlay, pattern: account.color.pattern }
                : { hex: account.color.hex, ink: account.color.ink, overlay: account.color.overlay, pattern: account.color.pattern };
            return (
              <button
                key={name}
                ref={(el) => {
                  radios.current[i] = el;
                }}
                type="button"
                role="radio"
                aria-checked={on}
                aria-label={name}
                title={name}
                tabIndex={i === tabStop ? 0 : -1}
                className={`swatch-btn${on ? " is-selected" : ""}`}
                onClick={() => c.kind === "preset" && choose(c.preset)}
                onKeyDown={onKey(i)}
              >
                <Swatch paint={paint} className="swatch-dot">
                  {on && <CheckIcon />}
                </Swatch>
              </button>
            );
          })}
        </div>
        <button
          ref={plus}
          type="button"
          className="swatch-btn swatch-plus"
          aria-label="Custom color"
          title="Custom color"
          aria-haspopup="dialog"
          aria-expanded={customOpen}
          onClick={() => setCustomOpen(true)}
        >
          <span className="swatch-dot swatch-plus-dot">
            <PlusIcon />
          </span>
        </button>
      </div>
      {error && (
        <p className="field-error" role="alert">
          <WarningIcon /> {error}
        </p>
      )}
      {customOpen && (
        <CustomColor
          account={account}
          csrf={csrf}
          onClose={() => {
            setCustomOpen(false);
            plus.current?.focus();
          }}
          onApplied={(a) => {
            onChange(a);
            setCustomOpen(false);
            plus.current?.focus();
          }}
        />
      )}
    </section>
  );
}

// CustomColor edits one hex: a text field and the native picker kept in step,
// a live preview, Apply and Cancel. Dismissing (Cancel, Escape, the backdrop)
// stores nothing and returns focus to the + swatch.
function CustomColor({ account, csrf, onClose, onApplied }: { account: Account; csrf: string; onClose: () => void; onApplied: (a: Account) => void }) {
  const id = useId();
  const [text, setText] = useState(account.color.hex.toUpperCase());
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const field = useRef<HTMLInputElement>(null);
  const valid = normalizeHex(text);
  const shown = valid ?? account.color.hex;
  const { ink, overlay } = previewInk(shown);

  useEffect(() => {
    field.current?.focus();
    field.current?.select();
  }, []);

  const apply = async () => {
    const hex = normalizeHex(text);
    if (!hex) {
      setError(HEX_HELP + ".");
      field.current?.focus();
      return;
    }
    setSaving(true);
    setError(null);
    try {
      const r = await setColor(csrf, account.id, { hex });
      if (r.account) onApplied(r.account);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "The color could not be saved. Try again.");
      setSaving(false);
    }
  };

  return (
    <div className="custom-wrap">
      <div className="custom-backdrop" onClick={onClose} />
      <div
        role="dialog"
        aria-labelledby={`${id}-t`}
        className="custom"
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            onClose();
          }
        }}
      >
        <h3 id={`${id}-t`}>Custom color</h3>
        <div className="field">
          <label htmlFor={`${id}-hex`}>Hex color</label>
          <input
            ref={field}
            id={`${id}-hex`}
            type="text"
            className="input mono"
            value={text}
            maxLength={7}
            autoComplete="off"
            spellCheck={false}
            aria-invalid={error ? true : undefined}
            aria-describedby={`${id}-hint${error ? ` ${id}-err` : ""}`}
            onChange={(e) => {
              setText(e.target.value);
              setError(null);
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                void apply();
              }
            }}
          />
          <p id={`${id}-hint`} className="hint">
            {HEX_HELP}
          </p>
          {error && (
            <p id={`${id}-err`} className="field-error" role="alert">
              <WarningIcon /> {error}
            </p>
          )}
        </div>
        <div className="field">
          <label htmlFor={`${id}-native`}>Pick a color</label>
          <input
            id={`${id}-native`}
            type="color"
            className="native-color"
            value={shown}
            onChange={(e) => {
              setText(e.target.value.toUpperCase());
              setError(null);
            }}
          />
        </div>
        <div className="preview" aria-hidden="true">
          <Swatch paint={{ hex: shown, ink, overlay, pattern: account.color.pattern }} className="swatch-preview">
            {account.address.slice(0, 1).toUpperCase()}
          </Swatch>
          <span className="mono">{shown.toUpperCase()}</span>
        </div>
        <div className="custom-actions">
          <button type="button" className="btn primary" disabled={saving} onClick={() => void apply()}>
            Apply color
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
        </div>
      </div>
    </div>
  );
}
