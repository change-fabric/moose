import { expect, openApprovals, test, WIDE } from "./lib";

// History says what became of an email's trust change, from the results moose
// reported for each address. One case per state: the heading, the hint and the
// per-address list the owner reads.
test.use({ viewport: { width: WIDE, height: 1100 } });

type Case = {
  name: string;
  to: string[];
  outcome?: "sent" | "failed";
  trust?: Record<string, string>;
  heading: string;
  hint: RegExp;
  rows: string[];
};

const blockedStays = /What moose did after the email was sent\. An address you blocked stays blocked\./;

const cases: Case[] = [
  {
    name: "applied: every address trusted",
    to: ["a@x.example", "b@x.example"],
    outcome: "sent",
    trust: { "a@x.example": "trusted", "b@x.example": "trusted" },
    heading: "Trust applied",
    hint: blockedStays,
    rows: ["a@x.example trusted", "b@x.example trusted"],
  },
  {
    name: "partly applied: one trusted, one kept blocked",
    to: ["a@x.example", "b@x.example"],
    outcome: "sent",
    trust: { "a@x.example": "trusted", "b@x.example": "kept_blocked" },
    heading: "Trust change partly applied",
    hint: blockedStays,
    rows: ["a@x.example trusted", "b@x.example kept blocked"],
  },
  {
    name: "not applied: kept blocked and failed",
    to: ["a@x.example", "b@x.example"],
    outcome: "sent",
    trust: { "a@x.example": "kept_blocked", "b@x.example": "failed" },
    heading: "Trust change not applied",
    hint: blockedStays,
    rows: ["a@x.example kept blocked", "b@x.example failed"],
  },
  {
    name: "partly reported: sent, one address without a result",
    to: ["a@x.example", "b@x.example"],
    outcome: "sent",
    trust: { "a@x.example": "kept_blocked" },
    heading: "Trust change partly reported",
    hint: /moose did not report a result for every address\./,
    rows: ["a@x.example kept blocked", "b@x.example requested"],
  },
  {
    name: "requested: sent, no results recorded",
    to: ["a@x.example"],
    outcome: "sent",
    heading: "Trust change requested with this email",
    hint: /No per-address result was recorded for this one\./,
    rows: ["a@x.example requested: trusted"],
  },
  {
    name: "not applied: the send failed",
    to: ["a@x.example"],
    outcome: "failed",
    heading: "Trust change not applied",
    hint: /only when the email is sent, and this one was not\./,
    rows: ["a@x.example unchanged"],
  },
  {
    name: "waiting: approved, no outcome yet",
    to: ["a@x.example"],
    heading: "Trust change waiting on the send's outcome",
    hint: /that is not confirmed yet\./,
    rows: ["a@x.example requested: trusted"],
  },
];

for (const c of cases) {
  test(`history trust: ${c.name}`, async ({ page, stack }) => {
    await stack.signIn();
    const subject = `Trust ${c.name}`;
    const id = await stack.request(c.name.replace(/\W+/g, "-"), subject, "dana", c.to);
    await stack.decide(id, "approve");
    if (c.outcome) await stack.outcome(id, c.outcome);
    // Results follow the sent report under a later sequence, as moose-email sends them.
    if (c.trust) await stack.outcome(id, "sent", { seq: 2, trust: c.trust });

    await openApprovals(page, "/approve/queue/history");
    await page.getByRole("list", { name: "History" }).getByRole("button", { name: new RegExp(subject) }).click();
    const card = page.getByRole("region", { name: "Request detail" }).getByRole("group", { name: "Trust change in this request" });
    await expect(card.getByText(c.heading, { exact: true })).toBeVisible();
    await expect(card.getByText(c.hint)).toBeVisible();
    await expect(card.getByRole("listitem")).toHaveText(c.rows);
  });
}
