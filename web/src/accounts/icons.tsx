// Small outline icons, drawn here. Each is decorative: the words next to it
// carry the meaning, so status is never color or shape alone.
const base = { viewBox: "0 0 24 24", "aria-hidden": true, focusable: "false", className: "icon" } as const;

export const CheckIcon = () => (
  <svg {...base}>
    <path d="M5 12.5l4.5 4.5L19 7.5" />
  </svg>
);

export const WarningIcon = () => (
  <svg {...base}>
    <path d="M12 4l9 16H3z" />
    <path d="M12 10v4.5M12 17.5v.01" />
  </svg>
);

export const MinusIcon = () => (
  <svg {...base}>
    <path d="M6 12h12" />
  </svg>
);

export const ChevronIcon = () => (
  <svg {...base} className="icon chevron">
    <path d="M7 10l5 5 5-5" />
  </svg>
);

export const PlusIcon = () => (
  <svg {...base}>
    <path d="M12 6v12M6 12h12" />
  </svg>
);
