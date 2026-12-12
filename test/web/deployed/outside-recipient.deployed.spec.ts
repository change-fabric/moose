import { expect, test } from "./fixtures";
import { need, requestSend, sendStatus, uniqueSubject } from "./lib";

// The QA mail host refuses every recipient but alice and bob (550 5.7.1).
// Approval still succeeds; the send must report the refusal, not "sent".
test("@deployed a send to an outside recipient is approved and then refused clearly", async ({ approvingPage: page, request }) => {
  const subject = uniqueSubject("outside");
  const send = await requestSend(request, need("MOOSE_E2E_ALICE_ADDRESS"), "someone@example.com", subject, "Should not leave the sandbox.");
  await page.goto("/approve/queue");
  await page.getByRole("list", { name: "Pending approvals" }).getByRole("button", { name: new RegExp(subject) }).click();
  await page.getByRole("group", { name: "Decide this request" }).getByRole("button", { name: /^Approve/ }).click();
  await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");

  const status = await sendStatus(request, send.request_id);
  expect(status.status).not.toBe("sent");
  expect(JSON.stringify(status)).toMatch(/550|refus|reject/i);
});
