import { markUrl } from "./marks";

// The vendor's own mark, in its own colors. It is never dimmed or recolored,
// not even on a disabled row.
export function ProviderMark({ name }: { name: string }) {
  const src = markUrl(name);
  if (!src) return <span className="mark mark-none" data-testid="mark-placeholder" aria-hidden="true" />;
  return <img className="mark" src={src} alt="" width={20} height={20} />;
}
