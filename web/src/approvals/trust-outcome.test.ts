import { describe, expect, it } from "vitest";
import { trustOutcome } from "./Approvals";
import type { HistoryEntry } from "./types";

const base: HistoryEntry = {
  id: "apr_1",
  kind: "email-send",
  status: "consumed",
  payload_sha256: "0".repeat(64),
  created: "2026-12-01T00:00:00Z",
  expires: "2026-12-01T01:00:00Z",
  content_until: "2027-03-01T00:00:00Z",
  content_available: true,
};

describe("trustOutcome", () => {
  it("says applied only for a sent record that carries results", () => {
    expect(trustOutcome({ ...base, outcome: "sent", trust_applied: [{ address: "a@x.org", result: "trusted" }] })).toBe("applied");
  });
  it("keeps requested for a sent record from before results were reported", () => {
    expect(trustOutcome({ ...base, outcome: "sent" })).toBe("requested");
    expect(trustOutcome({ ...base, outcome: "sent", trust_applied: [] })).toBe("requested");
  });
  it("never says applied when the email was not sent, even with stray results", () => {
    const stray = [{ address: "a@x.org", result: "trusted" as const }];
    expect(trustOutcome({ ...base, outcome: "failed", trust_applied: stray })).toBe("not_applied");
    expect(trustOutcome({ ...base, outcome: "uncertain", trust_applied: stray })).toBe("unconfirmed");
  });
});
