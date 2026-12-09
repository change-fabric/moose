import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

// The FROM banner sits on an account-color fill, where --muted can drop below
// 4.5:1. Every secondary text class the banner renders (ViewBody.tsx) must be
// in the rule that sets it in ink.
describe("FROM banner text", () => {
  it("sets every secondary line in ink on the fill", () => {
    const css = readFileSync(join(__dirname, "approvals.css"), "utf8");
    const rule = css.split("\n").find((l) => l.startsWith(".from .eyebrow,") && l.includes("color: var(--ink)")) ?? "";
    for (const cls of ["eyebrow", "from-sub", "hint"]) expect(rule).toContain(`.from .${cls}`);
  });
});
