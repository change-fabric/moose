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
  it("says applied only when every reported address is trusted", () => {
    expect(trustOutcome({ ...base, outcome: "sent", trust_applied: [{ address: "a@x.org", result: "trusted" }] })).toBe("applied");
  });
  it("says partly applied when some but not all are trusted, counting a missing result as not trusted", () => {
    expect(
      trustOutcome({ ...base, outcome: "sent", trust_applied: [{ address: "a@x.org", result: "trusted" }, { address: "b@x.org" }] }),
    ).toBe("partly_applied");
  });
  it("waits on the outcome when none is trusted and one address has no result", () => {
    expect(
      trustOutcome({ ...base, outcome: "sent", trust_applied: [{ address: "a@x.org", result: "failed" }, { address: "b@x.org" }] }),
    ).toBe("partly_reported");
  });
  it("says none applied when no address ended trusted", () => {
    expect(
      trustOutcome({
        ...base,
        outcome: "sent",
        trust_applied: [{ address: "a@x.org", result: "kept_blocked" }, { address: "b@x.org", result: "failed" }],
      }),
    ).toBe("none_applied");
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
