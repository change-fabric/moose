export { CheckIcon, WarningIcon } from "../accounts/icons";
const base = { viewBox: "0 0 24 24", "aria-hidden": true, focusable: "false", className: "icon" } as const;

export const MailIcon = () => (
  <svg {...base}>
    <rect x="3.5" y="5.5" width="17" height="13" rx="2" />
    <path d="M4 7l8 6 8-6" />
  </svg>
);

export const CalendarIcon = () => (
  <svg {...base}>
    <rect x="3.5" y="5.5" width="17" height="15" rx="2" />
    <path d="M3.5 10h17M8 3.5v4M16 3.5v4" />
  </svg>
);

export const ShieldIcon = () => (
  <svg {...base}>
    <path d="M12 3.5l7 3v5.5c0 4-3 7-7 8.5-4-1.5-7-4.5-7-8.5V6.5z" />
  </svg>
);

export const SearchIcon = () => (
  <svg {...base}>
    <circle cx="11" cy="11" r="6" />
    <path d="M16 16l4.5 4.5" />
  </svg>
);

export const FilterIcon = () => (
  <svg {...base}>
    <path d="M4 6h16M7 12h10M10 18h4" />
  </svg>
);

export const BackIcon = () => (
  <svg {...base}>
    <path d="M14 6l-6 6 6 6" />
  </svg>
);

export const OfflineIcon = () => (
  <svg {...base}>
    <path d="M3 9a14 14 0 0118 0M6 12.5a9 9 0 0112 0M9.5 16a4 4 0 015 0M12 19.5v.01M4 4l16 16" />
  </svg>
);

export const TypeIcon = ({ type }: { type: string }) => (type === "calendar" ? <CalendarIcon /> : type === "mail" ? <MailIcon /> : <ShieldIcon />);
