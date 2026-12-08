import { describe, expect, it } from "vitest";

// D5b: the approvals workspace holds no provider-specific code or copy. What a
// request is, and who sends it, comes from the ApprovalView.
const sources = import.meta.glob(["./*.ts", "./*.tsx", "./*.css"], { eager: true, query: "?raw", import: "default" }) as Record<string, string>;
const tests = (p: string) => /\.test\.|harness|__fixtures__/.test(p);

describe("provider neutrality", () => {
  it("names no mail provider in any approvals source", () => {
    const names = Object.keys(sources).filter((p) => !tests(p));
    expect(names.length).toBeGreaterThan(10);
    for (const p of names) {
      const hits = (sources[p] ?? "").match(/google|gmail|microsoft|outlook|office365|graph\.|proton|yahoo/gi);
      expect(hits, `${p} mentions a provider: ${hits}`).toBeNull();
    }
  });

  it("never reads a provider field from a view", () => {
    for (const p of Object.keys(sources).filter((p) => !tests(p))) expect(sources[p], p).not.toMatch(/\.provider\b/);
  });
});
