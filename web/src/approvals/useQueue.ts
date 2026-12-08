import { useCallback, useEffect, useRef, useState } from "react";
import { getQueue, getVersion } from "./api";
import type { QueueItem } from "./types";

// A7: adaptive short polling of the owner's version counter. 15 s while the
// page is visible with jitter, suspended while it is hidden, an immediate check
// on focus, and exponential backoff with jitter after an error. A change in the
// version fetches the queue and merges it without touching what the owner is
// doing.
export const POLL_MS = 15000;
const MAX_BACKOFF_MS = 120000;

export interface QueueState {
  items: QueueItem[];
  // Arrivals held back while the owner is scrolled away from the top: showing
  // them would move the list under their hand.
  waiting: QueueItem[];
  csrf: string;
  maxBulk: number;
  loaded: boolean;
  error: string;
  stale: boolean;
  lastOk: number;
  skewMs: number; // server clock minus this browser's clock
}

const EMPTY: QueueState = { items: [], waiting: [], csrf: "", maxBulk: 25, loaded: false, error: "", stale: false, lastOk: 0, skewMs: 0 };

const newestFirst = (a: QueueItem, b: QueueItem) => (a.created === b.created ? (a.id ?? "").localeCompare(b.id ?? "") : a.created < b.created ? 1 : -1);

// merge keeps the identity of every item that did not change, so React leaves
// its element (and its focus) alone.
export function merge(prev: QueueItem[], next: QueueItem[], hold: boolean, first: boolean): { items: QueueItem[]; waiting: QueueItem[] } {
  const before = new Map(prev.map((p) => [p.id, p]));
  const items: QueueItem[] = [];
  const waiting: QueueItem[] = [];
  for (const n of next) {
    const p = before.get(n.id);
    if (p) items.push(p.payload_sha256 === n.payload_sha256 && p.state === n.state && p.expires_at === n.expires_at && p.batch_child_of === n.batch_child_of ? p : n);
    else if (hold && !first) waiting.push(n);
    else items.push(n);
  }
  return { items: items.sort(newestFirst), waiting: waiting.sort(newestFirst) };
}

export function useQueue(random: () => number = Math.random) {
  const [state, setState] = useState<QueueState>(EMPTY);
  const ver = useRef<number>(-1);
  const hold = useRef<() => boolean>(() => false);
  const busy = useRef(false);
  const rnd = useRef(random);
  rnd.current = random;

  const refresh = useCallback(async () => {
    const q = await getQueue();
    ver.current = q.version;
    setState((s) => {
      const m = merge(s.items, q.items, hold.current(), !s.loaded);
      // Items already waiting stay waiting while they are still pending.
      const stillWaiting = s.waiting.filter((w) => q.items.some((n) => n.id === w.id) && !m.items.some((i) => i.id === w.id));
      const waiting = [...new Map([...stillWaiting, ...m.waiting].map((w) => [w.id, w])).values()].sort(newestFirst);
      return {
        items: m.items, waiting, csrf: q.csrf, maxBulk: q.max_bulk, loaded: true, error: "", stale: false,
        lastOk: Date.now(), skewMs: Date.parse(q.now) - Date.now(),
      };
    });
  }, []);

  useEffect(() => {
    let dead = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let fails = 0;
    const delay = () =>
      fails === 0 ? POLL_MS * (0.85 + 0.3 * rnd.current()) : Math.min(MAX_BACKOFF_MS, POLL_MS * 2 ** fails) * (0.5 + rnd.current());
    const schedule = () => {
      clearTimeout(timer);
      if (dead || document.visibilityState === "hidden") return;
      timer = setTimeout(tick, delay());
    };
    const tick = async () => {
      if (dead || busy.current) return;
      busy.current = true;
      clearTimeout(timer);
      try {
        const v = await getVersion();
        if (v.version !== ver.current) await refresh();
        fails = 0;
        if (!dead) setState((s) => (s.stale ? { ...s, stale: false } : s));
      } catch {
        fails++;
        if (!dead) setState((s) => (s.stale ? s : { ...s, stale: true }));
      } finally {
        busy.current = false;
        schedule();
      }
    };
    const onVisible = () => {
      if (document.visibilityState === "hidden") clearTimeout(timer);
      else void tick();
    };
    const onFocus = () => {
      if (document.visibilityState !== "hidden") void tick();
    };
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", onFocus);
    refresh()
      .catch((e: unknown) => {
        fails++;
        if (!dead) setState((s) => ({ ...s, loaded: true, stale: true, error: e instanceof Error ? e.message : "" }));
      })
      .finally(schedule);
    return () => {
      dead = true;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", onFocus);
    };
  }, [refresh]);

  return {
    state,
    refresh,
    // holdWhen says when new arrivals must wait (the owner is scrolled away
    // from the top, so inserting rows would move the list under their hand).
    holdWhen: (fn: () => boolean) => {
      hold.current = fn;
    },
    // showWaiting merges held arrivals into the list.
    showWaiting: () => setState((s) => ({ ...s, items: [...s.items, ...s.waiting].sort(newestFirst), waiting: [] })),
    drop: (id: string) => setState((s) => ({ ...s, items: s.items.filter((i) => i.id !== id), waiting: s.waiting.filter((i) => i.id !== id) })),
  };
}
