// The fixtures are the Go golden files, so the client is tested against what
// the server really sends (TestAccountsAPIGolden keeps them true).
import googleOnly from "../../../../internal/accounts/connect/testdata/accounts/google.json";
import googleMicrosoft from "../../../../internal/accounts/connect/testdata/accounts/google-microsoft.json";
import type { AccountsResponse } from "../types";

export const GOOGLE_ONLY = googleOnly as unknown as AccountsResponse;
export const MICROSOFT_ENABLED = googleMicrosoft as unknown as AccountsResponse;

// activeFixture is the provider set this matrix leg runs: MOOSE_PROVIDERS is
// "google" (default) or "google,microsoft".
export function activeSet(): "google" | "google,microsoft" {
  const v = process.env.MOOSE_PROVIDERS ?? "";
  if (v === "" || v === "google") return "google";
  if (v === "google,microsoft") return "google,microsoft";
  throw new Error(`MOOSE_PROVIDERS=${v}: want "google" or "google,microsoft"`);
}

export function activeFixture(): AccountsResponse {
  return activeSet() === "google" ? GOOGLE_ONLY : MICROSOFT_ENABLED;
}

// copy returns a deep copy a test can edit.
export function copy<T>(v: T): T {
  return structuredClone(v);
}
