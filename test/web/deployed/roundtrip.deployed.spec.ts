import { expect, test } from "./fixtures";
import { callTool, need, pollInbox, requestSend, sendStatus, uniqueSubject } from "./lib";

// alice to bob: request the send, approve it in the browser with the imported
// passkey, then read it back from bob's inbox. The send tools take plain text
// only, so no attachment travels in this run.
test("@deployed an approved mail from alice lands in bob's inbox", async ({ approvingPage: page, request }) => {
  const alice = need("MOOSE_E2E_ALICE_ADDRESS");
  const bob = need("MOOSE_E2E_BOB_ADDRESS");
  const subject = uniqueSubject("roundtrip");
  const body = `Round trip ${subject}`;

  const send = await requestSend(request, alice, bob, subject, body);
  await page.goto("/approve/queue");
  await page.getByRole("list", { name: "Pending approvals" }).getByRole("button", { name: new RegExp(subject) }).click();
  await page.getByRole("group", { name: "Decide this request" }).getByRole("button", { name: /^Approve/ }).click();
  await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");

  expect((await sendStatus(request, send.request_id)).status).toBe("sent");
  const hit = await pollInbox(request, bob, subject);
  const msg = await callTool<{ body?: string; text?: string }>(request, "email_get_message", { id: hit.id });
  expect(msg.body ?? msg.text ?? "").toContain(body);
});
