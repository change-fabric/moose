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

// The same send, through an SMTP and IMAP account: the approved bytes go out
// over SMTP submission to the in-process mail server and land in the
// recipient's mailbox, which the test reads over IMAP.
test("@smtpimap an approved mail from the SMTP account lands in the recipient's mailbox", async ({ page, stack, request }) => {
  await stack.signIn();
  const subject = "Hello from the SMTP account";
  const res = await request.post("/__fixture/mail", {
    data: { account: "acct-smtpimap", to: ["bob@qa.test"], subject, body: "Sent over SMTP submission." },
  });
  expect(res.ok()).toBe(true);
  const id = ((await res.json()) as { items: { request_id: string }[] }).items[0].request_id;
  const inbox = async () => (await request.get("/__fixture/inbox?address=bob@qa.test&subject=Hello")).json();
  expect(await inbox()).toEqual([]);

  await openApprovals(page);
  await row(page, new RegExp(subject)).click();
  await page.getByRole("group", { name: "Decide this request" }).getByRole("button", { name: /^Approve/ }).click();
  await expect(page.locator(".toast")).toContainText("Approved, waiting for Claude.");
  expect(await inbox()).toEqual([]);

  const status = await request.post(`/__fixture/send-status?id=${id}`);
  expect(((await status.json()) as { status: string }).status).toBe("sent");
  await expect.poll(inbox).toEqual([{ from: "alice@qa.test", subject }]);
});

// After the owner approves a send on its own page, the send goes out without
// the chat and the page follows it on its own: sending, then sent, or failed, with
// no reload.
test("approved page shows sending then sent", async ({ page, stack, request }) => {
  test.setTimeout(60_000);
  await stack.signIn();
  const mail = async (subject: string) => {
    const res = await request.post("/__fixture/mail", {
      data: { account: "acct-sending", to: ["lee@elsewhere.example"], subject, body: "Body." },
    });
    expect(res.ok()).toBe(true);
    return ((await res.json()) as { items: { request_id: string }[] }).items[0].request_id;
  };
  const wait = { timeout: 20_000 };

  const ok = await mail("Execution sent");
  await stack.decide(ok, "approve");
  await page.goto(`/approve/r/${ok}`);
  await expect(page.getByRole("heading", { name: "Approved" })).toBeVisible();
  await expect(page.getByText("Approved. It sends on its own; you do not need to return to your chat.")).toBeVisible();
  await expect(page.locator("#execution")).toContainText("Sending now");
  await stack.outcome(ok, "executing");
  await expect(page.locator("#execution")).toHaveText("Sending...", wait);
  await stack.outcome(ok, "sent", { seq: 2 });
  await expect(page.locator("#execution")).toHaveText("Sent.", wait);

  const bad = await mail("Execution failed");
  await stack.decide(bad, "approve");
  await page.goto(`/approve/r/${bad}`);
  await expect(page.locator("#execution")).toContainText("Sending now");
  await stack.outcome(bad, "failed", { seq: 1 });
  await expect(page.locator("#execution")).toContainText("The send failed", wait);
});

// The tracker rides out a transient /state error, follows a send the agent's
// watcher already consumed, and ends on uncertain with the check-Sent wording.
test("execution tracker survives a state error and reports uncertain", async ({ page, stack, request }) => {
  test.setTimeout(90_000);
  await stack.signIn();
  const res = await request.post("/__fixture/mail", {
    data: { account: "acct-sending", to: ["lee@elsewhere.example"], subject: "Execution uncertain", body: "Body." },
  });
  const id = ((await res.json()) as { items: { request_id: string }[] }).items[0].request_id;
  await stack.decide(id, "approve");

  let failures = 0;
  await page.route(`**/approve/r/${id}/state`, (route) => {
    if (failures++ === 0) return route.fulfill({ status: 500, contentType: "application/json", body: '{"error":"internal"}' });
    return route.continue();
  });
  await page.goto(`/approve/r/${id}`);
  await expect.poll(() => failures, { timeout: 20_000 }).toBeGreaterThan(1);
  await expect(page.locator("#execution")).toContainText("Sending now");

  await stack.outcome(id, "executing");
  await expect(page.locator("#execution")).toHaveText("Sending...", { timeout: 20_000 });
  await stack.outcome(id, "uncertain", { seq: 2 });
  await expect(page.locator("#execution")).toContainText("may have gone out", { timeout: 20_000 });
  await expect(page.locator("#execution")).toContainText("Sent folder");
});

// A dry run (email.send.live off) ends in would_send: the page says nothing was
// sent and stops asking.
test("execution tracker stops on a dry run", async ({ page, stack, request }) => {
  test.setTimeout(60_000);
  await stack.signIn();
  const res = await request.post("/__fixture/mail", {
    data: { account: "acct-sending", to: ["lee@elsewhere.example"], subject: "Execution dry run", body: "Body." },
  });
  const id = ((await res.json()) as { items: { request_id: string }[] }).items[0].request_id;
  await stack.decide(id, "approve");
  let polls = 0;
  await page.route(`**/approve/r/${id}/state`, (route) => {
    polls++;
    return route.continue();
  });
  await page.goto(`/approve/r/${id}`);
  await expect(page.locator("#execution")).toContainText("Sending now");
  await stack.outcome(id, "would_send", { seq: 1 });
  await expect(page.locator("#execution")).toContainText("dry-run mode", { timeout: 20_000 });
  const seen = polls;
  await page.waitForTimeout(7_000);
  expect(polls).toBe(seen);
});

// An approval that lapsed before it was sent ends the tracker with a plain
// "request again" instead of promising a send that can no longer happen.
test("execution tracker stops when the approval expired", async ({ page, stack, request }) => {
  test.setTimeout(60_000);
  await stack.signIn();
  const res = await request.post("/__fixture/mail", {
    data: { account: "acct-sending", to: ["lee@elsewhere.example"], subject: "Execution expired", body: "Body." },
  });
  const id = ((await res.json()) as { items: { request_id: string }[] }).items[0].request_id;
  await stack.decide(id, "approve");
  let polls = 0;
  await page.route(`**/approve/r/${id}/state`, (route) => {
    polls++;
    return route.continue();
  });
  await page.goto(`/approve/r/${id}`);
  await expect(page.locator("#execution")).toContainText("Sending now");
  await stack.outcome(id, "expired", { seq: 0 });
  await expect(page.locator("#execution")).toContainText("approval expired", { timeout: 20_000 });
  await expect(page.locator("#execution")).toContainText("request the send again");
  const seen = polls;
  await page.waitForTimeout(7_000);
  expect(polls).toBe(seen);
});
