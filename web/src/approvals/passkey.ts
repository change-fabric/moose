// The WebAuthn assertion ceremony, in the encoding the server speaks: base64url
// without padding for every binary field.

function b2u(buf: ArrayBuffer): string {
  let s = "";
  const b = new Uint8Array(buf);
  for (const x of b) s += String.fromCharCode(x);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function u2b(s: string): ArrayBuffer {
  let t = s.replace(/-/g, "+").replace(/_/g, "/");
  while (t.length % 4) t += "=";
  const r = atob(t);
  const a = new Uint8Array(r.length);
  for (let i = 0; i < r.length; i++) a[i] = r.charCodeAt(i);
  return a.buffer;
}

interface WireKey {
  challenge: string;
  allowCredentials?: { id: string; type: string; transports?: string[] }[];
  [k: string]: unknown;
}

export interface Assertion {
  publicKey: WireKey;
}

export class PasskeyCancelled extends Error {
  constructor() {
    super("The passkey prompt was cancelled or timed out.");
  }
}

// getAssertion asks the authenticator and returns the body the finish call
// expects.
export async function getAssertion(a: Assertion): Promise<unknown> {
  const pk = a.publicKey;
  const opts = {
    ...pk,
    challenge: u2b(pk.challenge),
    allowCredentials: pk.allowCredentials?.map((c) => ({ ...c, id: u2b(c.id) })),
  } as unknown as PublicKeyCredentialRequestOptions;
  let cred: Credential | null;
  try {
    cred = await navigator.credentials.get({ publicKey: opts });
  } catch {
    throw new PasskeyCancelled();
  }
  if (!cred) throw new PasskeyCancelled();
  const c = cred as PublicKeyCredential;
  const r = c.response as AuthenticatorAssertionResponse;
  return {
    id: c.id,
    rawId: b2u(c.rawId),
    type: c.type,
    response: {
      clientDataJSON: b2u(r.clientDataJSON),
      authenticatorData: b2u(r.authenticatorData),
      signature: b2u(r.signature),
      userHandle: r.userHandle ? b2u(r.userHandle) : undefined,
    },
    authenticatorAttachment: c.authenticatorAttachment || undefined,
    clientExtensionResults: c.getClientExtensionResults(),
  };
}
