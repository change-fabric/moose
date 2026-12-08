import { useCallback, useEffect, useRef, useState } from "react";
import { getHistoryPage } from "./api";
import { explain } from "./api";
import { type Coverage, HistoryIndex, inSpans, splitDates } from "./searchIndex";
import type { HistoryEntry } from "./types";

// The History tab's corpus lives in this component's memory and nowhere else:
// no localStorage, no IndexedDB, no service worker. purge() drops it and is
// called on Sign out and on any 401.
export type HistoryStatus = "idle" | "loading" | "ready" | "error";

const MAX_PAGES = 400; // 50 per page: far past the retention the server allows

export function useHistory() {
  const [status, setStatus] = useState<HistoryStatus>("idle");
  const [entries, setEntries] = useState<HistoryEntry[]>([]);
  const [error, setError] = useState("");
  const [loaded, setLoaded] = useState(0);
  const [coverage, setCoverage] = useState<Coverage | null>(null);
  const [indexReady, setIndexReady] = useState(false);
  const index = useRef<HistoryIndex | null>(null);
  const gen = useRef(0);
  const busy = useRef(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      gen.current++;
    };
  }, []);

  const purge = useCallback(() => {
    gen.current++;
    busy.current = false;
    index.current = null;
    setEntries([]);
    setStatus("idle");
    setError("");
    setLoaded(0);
    setCoverage(null);
    setIndexReady(false);
  }, []);

  // load fetches every page of the retained corpus, then indexes it. Opening
  // the tab again re-reads it; entries already shown stay until the new corpus
  // is complete.
  const load = useCallback(async () => {
    if (busy.current) return;
    busy.current = true;
    const mine = ++gen.current;
    setStatus((s) => (s === "ready" ? s : "loading"));
    setError("");
    try {
      const all: HistoryEntry[] = [];
      const seen = new Set<string>();
      let cursor = "";
      for (let n = 0; n < MAX_PAGES; n++) {
        const page = await getHistoryPage(cursor);
        if (gen.current !== mine) return;
        all.push(...page.items);
        setLoaded(all.length);
        if (!page.next_cursor || seen.has(page.next_cursor)) break;
        seen.add(page.next_cursor);
        cursor = page.next_cursor;
      }
      setEntries(all);
      setStatus("ready");
      const ix = index.current ?? (await HistoryIndex.create());
      if (gen.current !== mine) return;
      index.current = ix;
      const tick = setInterval(() => live.current && gen.current === mine && setCoverage({ ...ix.coverage }), 50);
      try {
        await ix.sync(all);
      } finally {
        clearInterval(tick);
      }
      if (gen.current !== mine) return;
      setCoverage({ ...ix.coverage });
      setIndexReady(true);
    } catch (e) {
      if (gen.current === mine) {
        setStatus((s) => (s === "ready" ? s : "error"));
        setError(explain(e));
      }
    } finally {
      if (gen.current === mine) busy.current = false;
    }
  }, []);

  // search returns the ids matching q, best first, or null when q has no
  // constraint. It runs on the in-memory corpus only.
  const search = useCallback(
    (q: string): string[] | null => {
      if (!q.trim()) return null;
      const { rest, spans, monthOnly } = splitDates(q);
      const dated = (e: HistoryEntry) =>
        (!spans.length && !monthOnly.length) ||
        inSpans([e.created, e.approved_at ?? "", e.denied_at ?? "", e.outcome_at ?? ""].filter(Boolean), spans, monthOnly);
      const byId = new Map(entries.map((e) => [e.id, e]));
      let ids: string[];
      if (!rest) {
        ids = entries.map((e) => e.id);
      } else if (index.current && indexReady) {
        ids = index.current.ids(rest);
      } else {
        // The index is still being built: a plain substring match over what is loaded.
        const words = rest.toLowerCase().split(/\s+/);
        ids = entries.filter((e) => words.every((w) => JSON.stringify(e.view ?? {}).toLowerCase().includes(w))).map((e) => e.id);
      }
      return ids.filter((id) => {
        const e = byId.get(id);
        return e && dated(e);
      });
    },
    [entries, indexReady],
  );

  return { status, entries, error, loaded, coverage, indexReady, load, purge, search };
}
