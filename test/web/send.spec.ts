import { expect, openApprovals, row, test, WIDE } from "./lib";

// A mail sent for real through the fixture: the request comes from moose's own
// send engine, the owner approves it in the queue with the passkey, the status
// call dispatches it, and the fake mailbox holds exactly what was approved.
test.use({ viewport: { width: WIDE, height: 900 } });

test("an approved mail is delivered with the approved recipients and subject", async ({ page, stack, request }) => {
  await stack.signIn();
  const res = await request.post("/__fixture/mail", {
    data: { account: "acct-sending", to: ["lee@elsewhere.example"], subject: "Quarterly figures", body: "Attached below." },
  });
  expect(res.ok()).toBe(true);
  const id = ((await res.json()) as { items: { request_id: string }[] }).items[0].request_id;

  await openApprovals(page);
  await row(page, /Quarterly figures/).click();
  await page.getByRole("group", { name: "Decide this request" }).getByRole("button", { name: /^Approve/ }).click();
  await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");
  expect(await (await request.get("/__fixture/sent")).json()).toEqual([]);

  const status = await request.post(`/__fixture/send-status?id=${id}`);
  expect(((await status.json()) as { status: string }).status).toBe("sent");
  expect(await (await request.get("/__fixture/sent")).json()).toEqual([
    { account_id: "acct-sending", from: expect.stringContaining("dana@gmail.example"), to: ["lee@elsewhere.example"], subject: "Quarterly figures" },
  ]);
});
