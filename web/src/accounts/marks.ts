// Vendor marks are committed under assets/providers, unmodified, and listed in
// PROVENANCE.json. The catalog names a file; this finds its built URL.
const files = import.meta.glob("../assets/providers/*.svg", { eager: true, query: "?url", import: "default" }) as Record<string, string>;

export function markUrl(name: string): string | undefined {
  if (!name) return undefined;
  return files[`../assets/providers/${name}`];
}
