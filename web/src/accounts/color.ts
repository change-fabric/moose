// Colour helpers for the custom colour preview. The server derives and stores
// every real value; these only draw the live preview before Apply.

const HEX = /^#?([0-9a-fA-F]{6})$/;

// normalizeHex returns "#rrggbb" (lowercase) for a six digit hex with or
// without the leading #, or null.
export function normalizeHex(input: string): string | null {
  const m = HEX.exec(input.trim());
  return m?.[1] ? "#" + m[1].toLowerCase() : null;
}

function luminance(hex: string): number {
  const ch = (i: number) => {
    const v = parseInt(hex.slice(1 + 2 * i, 3 + 2 * i), 16) / 255;
    return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
  };
  return 0.2126 * ch(0) + 0.7152 * ch(1) + 0.0722 * ch(2);
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

// previewInk is black or white, whichever reads better on hex, the same rule
// the server uses.
export function previewInk(hex: string): { ink: string; overlay: string } {
  return contrast(hex, "#000000") > contrast(hex, "#ffffff")
    ? { ink: "#000000", overlay: "#ffffff" }
    : { ink: "#ffffff", overlay: "#000000" };
}
