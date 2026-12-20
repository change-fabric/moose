import { navigate } from "../accounts/nav";
import { getAssertion, PasskeyCancelled, type Assertion } from "./passkey";
import type { ApprovalView, BoundItem, BulkProblem, BulkResult, CapWarning, HistoryPage, QueueResponse } from "./types";

export const CSRF_HEADER = "X-CSRF-Token";
export const QUEUE_PATH = "/approve/queue";
const API = "/approve/queue/api/";

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly problems: BulkProblem[];
  constructor(status: number, code: string, message: string, problems: BulkProblem[] = []) {
    super(message);
    this.status = status;
    this.code = code;
    this.problems = problems;
  }
}

// The words for a refusal. The server's own message wins when it sent one.
const WORDS: Record<string, string> = {
  changed: "This request changed since you opened it. Review it again.",
  not_found: "This request no longer exists.",
  not_pending: "This request was already decided or has expired. Nothing was approved.",
  expired: "This request expired. To try again, ask Claude for a new one.",
  from_not_confirmed: "The sending account was not confirmed. Nothing was approved.",
  from_mismatch: "The sending account shown is not this request's sending account. Nothing was approved.",
  preview_unavailable: "The preview is gone, so this cannot be approved. Ask for a new request.",
  no_passkey: "No passkey is enrolled. Run moose-approver enroll first.",
  assertion_rejected: "The passkey was not accepted. Nothing was approved.",
  too_many: "Too many requests are selected for one approval.",
  ack_required: "Acknowledge each look-alike warning to approve.",
  csrf: "The page's token expired. Reload and try again.",
  bad_origin: "The request did not come from this site. Reload and try again.",
  offline: "moose could not be reached. Check your connection and try again.",
  cancelled: "The passkey prompt was cancelled. Nothing was approved.",
};

export function explain(e: unknown): string {
  if (e instanceof ApiError) return e.message || WORDS[e.code] || "moose could not complete that. Nothing was approved.";
  if (e instanceof PasskeyCancelled) return WORDS.cancelled ?? e.message;
  return "moose could not complete that. Nothing was approved.";
}

// When the session ends mid-use, the workspace drops everything it holds
// (history included) and returns to the sign-in page.
let signedOut: () => void = () => {};
export function onSignedOut(fn: () => void): () => void {
  signedOut = fn;
  return () => {
    if (signedOut === fn) signedOut = () => {};
  };
}

async function failure(res: Response): Promise<ApiError> {
  let code = "error";
  let message = "";
  let problems: BulkProblem[] = [];
  try {
    const b = (await res.json()) as { error?: string; message?: string; items?: BulkProblem[] };
    code = b.error ?? code;
    message = b.message ?? "";
    problems = b.items ?? [];
  } catch {
    // not JSON: the generic wording applies
  }
  return new ApiError(res.status, code, message || WORDS[code] || "", problems);
}

async function call<T>(method: string, path: string, csrf = "", body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      credentials: "same-origin",
      cache: "no-store",
      headers: {
        Accept: "application/json",
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
        ...(csrf ? { [CSRF_HEADER]: csrf } : {}),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, "offline", WORDS.offline ?? "");
  }
  if (res.status === 401) {
    signedOut();
    navigate(QUEUE_PATH);
    throw await failure(res);
  }
  if (!res.ok) throw await failure(res);
  return (await res.json()) as T;
}

// The server encodes an empty Go slice as null. Every list a view reads is an
// array from here on.
function mailOf<T extends { to?: unknown; cc?: unknown; bcc?: unknown; flags?: unknown; trust_changes?: unknown }>(m: T): T {
  return { ...m, to: m.to ?? [], cc: m.cc ?? [], bcc: m.bcc ?? [], flags: m.flags ?? [], trust_changes: m.trust_changes ?? [] };
}

export function fixView<V extends ApprovalView>(v: V): V {
  const out = { ...v, warnings: v.warnings ?? [] } as V;
  if (v.mail) out.mail = mailOf(v.mail);
  if (v.items) out.items = v.items.map((i) => ({ ...i, mail: mailOf(i.mail) }));
  if (v.calendar) out.calendar = { ...v.calendar, rows: v.calendar.rows ?? [], recipients: v.calendar.recipients ?? [], attendees: v.calendar.attendees ?? [] };
  if (v.trust) out.trust = { ...v.trust, changes: v.trust.changes ?? [] };
  return out;
}

// A bundle link (/approve/queue?select=a,b) is passed through so the server
// can say, per id, what it found. It selects rows; it approves nothing.
export const getQueue = () => {
  const sel = new URLSearchParams(window.location.search).get("select");
  return call<QueueResponse>("GET", API + "queue" + (sel ? "?select=" + encodeURIComponent(sel) : "")).then((q) => ({ ...q, items: (q.items ?? []).map(fixView) }));
};
export const getVersion = () => call<{ version: number }>("GET", API + "version");
export const getHistoryPage = (cursor: string) =>
  call<HistoryPage>("GET", API + "history" + (cursor ? "?cursor=" + encodeURIComponent(cursor) : "")).then((p) => ({
    ...p,
    items: (p.items ?? []).map((e) => (e.view ? { ...e, view: fixView(e.view) } : e)),
  }));

export async function signOut(): Promise<void> {
  await call<{ ok: boolean }>("POST", "/approve/queue/signout", "", {});
}

// What the owner is deciding on is what the screen rendered: the request and,
// for a batch, each message, each with its payload_sha256. The server refuses
// the decision if any of it no longer matches the live request.
export function rendered(v: ApprovalView): BoundItem[] {
  const out: BoundItem[] = [];
  if (v.id && v.payload_sha256) out.push({ id: v.id, payload_sha256: v.payload_sha256 });
  for (const it of v.items ?? []) out.push({ id: it.id, payload_sha256: it.payload_sha256 });
  return out;
}

// decide runs one request's passkey ceremony: begin (which also records the
// FROM confirmation for an approval, D7), the authenticator, finish. drop names
// the messages of a batch the owner left out; the server signs what is left.
export async function decide(csrf: string, v: ApprovalView, action: "approve" | "deny", drop: string[] = []): Promise<{ status: string }> {
  const id = encodeURIComponent(v.id ?? "");
  const body: Record<string, unknown> = { action, drop: action === "approve" ? drop : [], items: rendered(v) };
  if (action === "approve" && v.needs_from && v.from?.account_id) body.confirm_from = [v.from.account_id];
  const assertion = await call<Assertion>("POST", `/approve/r/${id}/begin`, csrf, body);
  const signed = await getAssertion(assertion);
  return call<{ status: string }>("POST", `/approve/r/${id}/finish`, csrf, signed);
}

export interface BulkBegin {
  assertion: Assertion;
  count: number;
  from_confirmed: string[];
  cap_warnings: CapWarning[];
}

export const bulkBegin = (csrf: string, items: BoundItem[], confirmFrom: string[], acks: string[]) =>
  call<BulkBegin>("POST", API + "bulk/begin", csrf, { items, confirm_from: confirmFrom, acks });

export async function bulkFinish(csrf: string, assertion: Assertion): Promise<{ approved: number; results: BulkResult[] }> {
  const signed = await getAssertion(assertion);
  return call("POST", API + "bulk/finish", csrf, signed);
}
