import { expect, test } from "./fixtures";
import { need, requestSend, sendStatus, uniqueSubject } from "./lib";

// Proof that the credential deployed-setup exported works in a brand-new
// context: this test never enrolled, it only imported the saved credential.
test("@deployed a fresh context approves a send through the imported credential", async ({ approvingPage: page, request }) => {
  const subject = uniqueSubject("fresh");
  const send = await requestSend(request, need("MOOSE_E2E_ALICE_ADDRESS"), need("MOOSE_E2E_BOB_ADDRESS"), subject, "Fresh context approval.");
  await page.goto("/approve/queue");
  await page.getByRole("list", { name: "Pending approvals" }).getByRole("button", { name: new RegExp(subject) }).click();
  await page.getByRole("group", { name: "Decide this request" }).getByRole("button", { name: /^Approve/ }).click();
  await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");
  expect((await sendStatus(request, send.request_id)).status).toBe("sent");
});
