// The fixtures are the Go golden files, so the client is tested against what
// the server really sends (TestAccountsAPIGolden keeps them true).
import googleOnly from "../../../../internal/accounts/connect/testdata/accounts/google.json";
import googleMicrosoft from "../../../../internal/accounts/connect/testdata/accounts/google-microsoft.json";
import googleSMTPIMAP from "../../../../internal/accounts/connect/testdata/accounts/google-smtpimap.json";
import type { AccountsResponse } from "../types";

export const GOOGLE_ONLY = googleOnly as unknown as AccountsResponse;
export const MICROSOFT_ENABLED = googleMicrosoft as unknown as AccountsResponse;
export const SMTPIMAP_ENABLED = googleSMTPIMAP as unknown as AccountsResponse;

export type ProviderSet = "google" | "google,microsoft" | "google,smtpimap";

// activeSet is the provider set this matrix leg runs: MOOSE_PROVIDERS is
// "google" (default), "google,microsoft" or "google,smtpimap".
export function activeSet(): ProviderSet {
  const v = process.env.MOOSE_PROVIDERS ?? "";
  if (v === "" || v === "google") return "google";
  if (v === "google,microsoft" || v === "google,smtpimap") return v;
  throw new Error(`MOOSE_PROVIDERS=${v}: want "google", "google,microsoft" or "google,smtpimap"`);
}

export function activeFixture(): AccountsResponse {
  return { google: GOOGLE_ONLY, "google,microsoft": MICROSOFT_ENABLED, "google,smtpimap": SMTPIMAP_ENABLED }[activeSet()];
}

// copy returns a deep copy a test can edit.
export function copy<T>(v: T): T {
  return structuredClone(v);
}
