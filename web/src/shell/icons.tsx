// Outline icons, drawn here. Accounts is a user silhouette (not mail);
// Approvals is a checklist.
export function UserIcon() {
  return (
    <svg className="nav-icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
      <circle cx="12" cy="8" r="3.5" />
      <path d="M5 20c0-3.9 3.1-6.5 7-6.5s7 2.6 7 6.5" />
    </svg>
  );
}

export function ChecklistIcon() {
  return (
    <svg className="nav-icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
      <path d="M4 6.5l1.5 1.5L8 5.5" />
      <path d="M4 12.5l1.5 1.5L8 11.5" />
      <path d="M4 18.5l1.5 1.5L8 17.5" />
      <path d="M11 7h9M11 13h9M11 19h9" />
    </svg>
  );
}
