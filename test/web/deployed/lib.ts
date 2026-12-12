import type { APIRequestContext, Page } from "@playwright/test";

// Helpers for the deployed project. Nothing here calls /__fixture/*: the
// deployed stack has no test hooks, only its real MCP endpoint.

export function uniqueSubject(label = "msg"): string {
  const run = process.env.MOOSE_E2E_RUN_ID ?? "local";
  return `qa-${run}-${label}-${Date.now().toString(36)}`;
}

export function need(name: string): string {
  const v = process.env[name];
  if (!v) throw new Error(`${name} is required for the deployed project`);
  return v;
}

let session: string | undefined;
let nextId = 1;

async function rpc(req: APIRequestContext, method: string, params?: unknown): Promise<unknown> {
  const headers: Record<string, string> = {
    authorization: `Bearer ${need("MOOSE_E2E_TOKEN")}`,
    accept: "application/json, text/event-stream",
    "content-type": "application/json",
  };
  if (session) headers["mcp-session-id"] = session;
  const res = await req.post(need("MOOSE_E2E_MCP_URL"), { headers, data: { jsonrpc: "2.0", id: nextId++, method, params } });
  if (!res.ok()) throw new Error(`${method}: ${res.status()} ${await res.text()}`);
  session = res.headers()["mcp-session-id"] ?? session;
  const text = await res.text();
  const data = text.startsWith("event:") || text.includes("\ndata:") || text.startsWith("data:")
    ? text.split("\n").filter((l) => l.startsWith("data:")).map((l) => l.slice(5).trim()).pop() ?? "{}"
    : text;
  const body = JSON.parse(data) as { result?: unknown; error?: { message: string } };
  if (body.error) throw new Error(`${method}: ${body.error.message}`);
  return body.result;
}

export async function callTool<T = Record<string, unknown>>(req: APIRequestContext, name: string, args: Record<string, unknown>): Promise<T> {
  if (!session) await rpc(req, "initialize", { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "moose-e2e", version: "0" } });
  const result = (await rpc(req, "tools/call", { name, arguments: args })) as { structuredContent?: T; content?: { text?: string }[]; isError?: boolean };
  if (result.isError) throw new Error(`${name}: ${result.content?.[0]?.text ?? "error"}`);
  return (result.structuredContent ?? JSON.parse(result.content?.[0]?.text ?? "{}")) as T;
}

export interface SendRequest {
  request_id: string;
  approval_url: string;
}

// requestSend drafts a plain-text mail and asks to send it; the owner then
// approves at the returned approval_url.
export async function requestSend(req: APIRequestContext, from: string, to: string, subject: string, body: string): Promise<SendRequest> {
  const draft = await callTool<{ draft_id: string }>(req, "email_create_draft", { account_id: from, from_address: from, to: [to], subject, body });
  const sent = await callTool<{ items: { request_id: string; approval_url?: string }[]; watch_url?: string }>(req, "email_request_send", {
    account_id: from,
    from_address: from,
    draft_id: draft.draft_id,
  });
  const item = sent.items[0];
  return { request_id: item.request_id, approval_url: item.approval_url ?? sent.watch_url ?? "" };
}

export async function sendStatus(req: APIRequestContext, requestId: string): Promise<{ status: string; error?: string }> {
  return callTool(req, "email_send_status", { request_id: requestId });
}

// pollInbox searches the account for a subject until it appears or the deadline passes.
export async function pollInbox(req: APIRequestContext, account: string, subject: string, deadlineMs = 60_000): Promise<{ id: string; content: string }> {
  const end = Date.now() + deadlineMs;
  for (;;) {
    const out = await callTool<{ results: { id: string; content: string }[] }>(req, "email_search", { account, subject });
    const hit = out.results?.find((m) => m.content.includes(subject));
    if (hit) return hit;
    if (Date.now() > end) throw new Error(`no message "${subject}" in ${account} within ${deadlineMs}ms`);
    await new Promise((r) => setTimeout(r, 2_000));
  }
}

// enableSend turns sending on for an account through the owner's passkey
// approval, driven in the page that holds the imported credential. It does
// nothing when sending is already on.
export async function enableSend(req: APIRequestContext, page: Page, address: string): Promise<void> {
  const ask = () => callTool<{ status: string; send_enabled: boolean; approval_url?: string; watch_url?: string }>(req, "email_account_enable_send", { account_id: address, from_address: address, enable: true });
  const first = await ask();
  if (first.send_enabled) return;
  await page.goto(first.approval_url ?? first.watch_url ?? "");
  await page.getByRole("button", { name: /^(Approve|Enable sending)/ }).click();
  const end = Date.now() + 30_000;
  for (;;) {
    const done = await ask();
    if (done.send_enabled) return;
    if (Date.now() > end) throw new Error(`sending is still off for ${address}: ${done.status}`);
    await new Promise((r) => setTimeout(r, 1_500));
  }
}
