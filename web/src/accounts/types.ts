// The JSON shapes of /connect/api/accounts. They mirror
// internal/accounts/connect/api.go; the Go golden files in
// internal/accounts/connect/testdata/accounts are the fixtures for both sides.

export type CapabilityId = "read" | "send" | "calendar";

export interface Action {
  id: string;
  label: string;
  // A Reconnect that reopens the provider's connect form, not an OAuth start.
  form?: boolean;
}

export interface Capability {
  id: CapabilityId;
  state: string;
  summary: string;
  note?: string;
  actions: Action[];
}

export interface AccountColor {
  name: string;
  hex: string;
  ink: string;
  overlay: string;
  tint: string;
  tint_dark: string;
  border: string;
  ring: string;
  pattern: string;
  preset: boolean;
}

export interface Account {
  id: string;
  address: string;
  display_name?: string;
  nickname?: string;
  provider: string;
  status: string;
  status_label: string;
  attention: boolean;
  is_default: boolean;
  color: AccountColor;
  // The id of the account's logo; absent when it has none.
  logo?: string;
  // The plain-text signature moose appends to this account's messages.
  signature?: string;
  last_used: string;
  problem?: string;
  last_error?: string;
  can_disconnect: boolean;
  states: string[];
  actions: Action[];
  capabilities: Capability[];
  // What the account granted: "mail", "calendar". Absent on an older server.
  services?: string[];
}

export interface ProviderState {
  id: string;
  kind: "auth" | "reconnect" | "capability";
  title: string;
  help: string;
}

export interface CatalogEntry {
  id: string;
  label: string;
  availability: "active" | "coming_soon";
  mark: string;
  capabilities: { read: boolean; send: string; calendar: boolean };
  help: string;
  states: ProviderState[];
  // "credentials" when the provider connects with a form of its own,
  // "credentials_pinned" when that form also has the owner confirm a server
  // certificate fingerprint; absent for the usual OAuth redirect.
  connect?: "credentials" | "credentials_pinned";
}

export interface Preset {
  name: string;
  hex: string;
  ink: string;
}

export interface AccountsResponse {
  accounts: Account[];
  catalog: CatalogEntry[];
  presets: Preset[];
  csrf: string;
  approver_ready: boolean;
  calendar_enabled: boolean;
  summary?: string;
  notice?: string;
  // The same outcome in reading order. title stands alone.
  notice_parts?: { title: string; account: string; detail?: string };
  // The notice says something still needs the owner.
  notice_bad?: boolean;
  send_note?: string;
}

export interface ActionResponse {
  account?: Account;
  approval_url?: string;
  redirect_url?: string;
  // Disconnected here, but Google did not confirm that it dropped the grant.
  google_kept?: boolean;
}

export interface ErrorLink {
  label: string;
  href: string;
}
