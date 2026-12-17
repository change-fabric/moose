import { useState, type ReactNode } from "react";
import { Swatch, type Paint } from "./Swatch";

// A logo is always asked for by account and logo id on this origin. The server
// never hands the client a URL, so no account can point the page elsewhere.
export const logoSrc = (accountId: string, logo: string) => `/connect/api/accounts/${encodeURIComponent(accountId)}/logo/${encodeURIComponent(logo)}`;

interface Props {
  paint: Paint;
  accountId?: string;
  logo?: string;
  alt?: string;
  // The letter shown on the color when there is no logo.
  children: ReactNode;
}

// AccountMark is an account at a glance: its logo framed by its color and
// pattern, or its letter on the color. The color never goes away, so two
// accounts with one logo still differ, and a logo that cannot load (replaced,
// removed, signed out) falls back to the letter.
export function AccountMark({ paint, accountId, logo, alt = "Account logo", children }: Props) {
  const src = accountId && logo ? logoSrc(accountId, logo) : "";
  const [failed, setFailed] = useState("");
  if (!src || failed === src) {
    return (
      <Swatch paint={paint} className="swatch-id">
        {children}
      </Swatch>
    );
  }
  return (
    <Swatch paint={paint} className="swatch-id has-logo">
      <img className="logo" src={src} alt={alt} width={32} height={32} onError={() => setFailed(src)} />
    </Swatch>
  );
}
