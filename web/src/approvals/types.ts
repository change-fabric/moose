// The JSON shapes of the approvals workspace API. They mirror
// internal/approver/view (ApprovalView) and internal/approver/pages/queue_api.go;
// the golden files in internal/approver/testdata/views are the fixtures for
// both sides. Nothing here names a mail provider: a request is whatever its
// view says it is.

export interface Tokens {
  ink: string;
  tint: string;
  tint_dark: string;
  border: string;
  ring: string;
  overlay: string;
}

export interface From {
  account_id?: string;
  nickname?: string;
  address: string;
  local: string;
  domain: string;
  display_name?: string;
  // What the account is and grants (mail, calendar), so two accounts at one
  // address read as two. The server names the kind; the client prints it.
  source?: string;
  services?: string[];
  monogram: string;
  color: string;
  color_name: string;
  pattern: string;
  // The id of the account's logo. The server leaves it out beside a look-alike
  // address, where only the address may speak for the account, and beside an
  // account that shares the display name and wears the same stored picture.
  logo?: string;
  tokens: Tokens;
  show_nick: boolean;
  eyebrow: string;
  region: string;
  confirm_label: string;
  last_sent?: string;
}

export interface Segment {
  text: string;
  diff?: boolean;
}

export interface Warning {
  nickname: string;
  address: string;
  reasons: string[];
  shared_name?: string;
  source?: string;
  services?: string[];
  ours: Segment[];
  theirs: Segment[];
}

export interface Recipient {
  address: string;
  flags?: string[];
}

export interface Flag {
  flag: string;
  address?: string;
  text: string;
}

export interface TrustChange {
  address: string;
  to: string;
}

export interface Mail {
  from: string;
  to: Recipient[];
  cc?: Recipient[];
  bcc?: Recipient[];
  subject: string;
  body: string;
  html?: boolean;
  extracted?: string;
  text_mismatch?: boolean;
  link_warnings?: string[];
  flags?: Flag[];
  trust_changes?: TrustChange[];
  semantic?: boolean;
  rfc822_sha256: string;
}

export interface Field {
  label: string;
  value: string;
  was?: string;
  has_was?: boolean;
  changed?: boolean;
  untrusted?: boolean;
  block?: boolean;
  empty?: boolean;
}

export interface CalRecipient {
  address: string;
  name?: string;
  external?: boolean;
  note: string;
}

export interface Calendar {
  op: string;
  headline: string;
  role: string;
  target: string;
  title: string;
  start: string;
  end: string;
  timezone?: string;
  location?: string;
  attendees?: { email: string; name?: string; optional?: boolean }[];
  rows: Field[];
  recipients: CalRecipient[];
  changed: number;
}

export interface Trust {
  account: string;
  changes: TrustChange[];
}

export interface Item {
  id: string;
  payload_sha256: string;
  mail: Mail;
}

export interface ApprovalView {
  version: number;
  id?: string;
  kind?: string;
  workspace: boolean;
  state: string;
  title: string;
  heading: string;
  verb?: string;
  message?: string;
  payload_sha256?: string;
  expires_at?: string;
  needs_from: boolean;
  requires_ack: boolean;
  from?: From;
  warnings?: Warning[];
  mail?: Mail;
  calendar?: Calendar;
  trust?: Trust;
  items?: Item[];
}

export interface QueueItem extends ApprovalView {
  created: string;
  batch_child_of?: string;
}

export interface QueueResponse {
  version: number;
  now: string;
  csrf: string;
  max_bulk: number;
  items: QueueItem[];
  // Present only for a bundle link: what the server found for each id.
  selection?: { id: string; status: "selected" | "not_pending" | "unknown" }[];
}

export interface HistoryEntry {
  id: string;
  kind: string;
  account_id?: string;
  color?: string;
  pattern?: string;
  status: string;
  outcome?: string;
  outcome_reason?: string;
  payload_sha256: string;
  batch_id?: string;
  created: string;
  expires: string;
  approved_at?: string;
  denied_at?: string;
  consumed_at?: string;
  outcome_at?: string;
  /** What moose did with each trust change once the email was sent. Absent on older records. */
  trust_applied?: TrustApplied[];
  content_until: string;
  content_available: boolean;
  view?: ApprovalView;
}

export interface TrustApplied {
  address: string;
  /** Absent when moose reported no result for this address. */
  result?: "trusted" | "kept_blocked" | "failed";
}

export interface HistoryPage {
  items: HistoryEntry[];
  next_cursor: string;
}

export interface BoundItem {
  id: string;
  payload_sha256: string;
}

export interface CapWarning {
  account_id: string;
  address: string;
  nickname?: string;
  selected: number;
  hourly_cap: number;
  sent_this_hour: number;
  over_by: number;
}

export interface BulkProblem {
  id: string;
  code: string;
}

export interface BulkResult {
  id: string;
  status: string;
  approval_expires: string;
}
