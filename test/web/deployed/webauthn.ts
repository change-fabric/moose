import type { BrowserContext, CDPSession, Page } from "@playwright/test";

// Chromium's virtual authenticator over CDP, shared by real-passkey.spec.ts
// (the local fixture) and the deployed project. WebKit has no equivalent.
export const AUTHENTICATOR_OPTIONS = {
  protocol: "ctap2",
  transport: "internal",
  hasResidentKey: true,
  hasUserVerification: true,
  isUserVerified: true,
  automaticPresenceSimulation: true,
} as const;

export interface VirtualCredential {
  credentialId: string;
  isResidentCredential: boolean;
  rpId?: string;
  privateKey: string;
  userHandle?: string;
  signCount: number;
}

export interface VirtualAuthenticator {
  cdp: CDPSession;
  authenticatorId: string;
}

export async function attachVirtualAuthenticator(context: BrowserContext, page: Page): Promise<VirtualAuthenticator> {
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", { options: AUTHENTICATOR_OPTIONS });
  return { cdp, authenticatorId };
}

export async function exportCredentials(a: VirtualAuthenticator): Promise<VirtualCredential[]> {
  const { credentials } = await a.cdp.send("WebAuthn.getCredentials", { authenticatorId: a.authenticatorId });
  return credentials as VirtualCredential[];
}

export async function importCredentials(a: VirtualAuthenticator, credentials: VirtualCredential[]): Promise<void> {
  for (const credential of credentials) {
    await a.cdp.send("WebAuthn.addCredential", { authenticatorId: a.authenticatorId, credential });
  }
}
