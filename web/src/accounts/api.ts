import type { AccountsResponse, ActionResponse, ErrorLink } from "./types";
import { navigate } from "./nav";

export const CSRF_HEADER = "X-CSRF-Token";
export const LOGIN_PATH = "/connect/login";

// An API refusal, worded by the server. action is a follow-up it offers.
export class ApiError extends Error {
  readonly code: string;
  readonly status: number;
  readonly action?: ErrorLink;
  constructor(status: number, code: string, message: string, action?: ErrorLink) {
    super(message);
    this.status = status;
    this.code = code;
    this.action = action;
  }
}

async function failure(res: Response): Promise<ApiError> {
  try {
    const body = (await res.json()) as { error?: { code?: string; message?: string; action?: ErrorLink } };
    if (body.error?.message) {
      return new ApiError(res.status, body.error.code ?? "error", body.error.message, body.error.action);
    }
  } catch {
    // not JSON: fall through to the generic wording
  }
  return new ApiError(res.status, "error", "moose could not complete that. Nothing was changed that you need to undo; try again.");
}

async function call<T>(method: string, path: string, csrf: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      credentials: "same-origin",
      headers: {
        Accept: "application/json",
        // A File names its own type; everything else is JSON.
        ...(body === undefined || body instanceof Blob ? {} : { "Content-Type": "application/json" }),
        ...(csrf ? { [CSRF_HEADER]: csrf } : {}),
      },
      body: body === undefined || body instanceof Blob ? body : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, "offline", "moose could not be reached. Check your connection and try again.");
  }
  if (res.status === 401) {
    // The session ended: go to sign-in, which returns here once approved.
    const err = await failure(res);
    navigate(err.action?.href ?? LOGIN_PATH);
    throw err;
  }
  if (!res.ok) throw await failure(res);
  return (await res.json()) as T;
}

export function loadAccounts(search: string): Promise<AccountsResponse> {
  return call<AccountsResponse>("GET", "/connect/api/accounts" + search, "");
}

const acct = (id: string, op: string) => `/connect/api/accounts/${encodeURIComponent(id)}/${op}`;

export const disableSend = (csrf: string, id: string) => call<ActionResponse>("POST", acct(id, "disable-send"), csrf);
export const enableSend = (csrf: string, id: string) => call<ActionResponse>("POST", acct(id, "enable-send"), csrf);
export const grantCalendar = (csrf: string, id: string) => call<ActionResponse>("POST", acct(id, "grant-calendar"), csrf);
export const disconnect = (csrf: string, id: string, confirm: string) =>
  call<ActionResponse>("POST", acct(id, "disconnect"), csrf, { confirm });
export const setColor = (csrf: string, id: string, color: { preset: string } | { hex: string }) =>
  call<ActionResponse>("PATCH", acct(id, "color"), csrf, color);
export const setLogo = (csrf: string, id: string, file: Blob) => call<ActionResponse>("PUT", acct(id, "logo"), csrf, file);
export const removeLogo = (csrf: string, id: string) => call<ActionResponse>("DELETE", acct(id, "logo"), csrf);
export const setSignature = (csrf: string, id: string, signature: string) =>
  call<ActionResponse>("PUT", acct(id, "signature"), csrf, { signature });
