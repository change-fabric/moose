import { useCallback, useEffect, useRef, useState } from "react";
import { getQueue, getVersion } from "./api";
import type { QueueItem, QueueResponse } from "./types";

// A7: adaptive short polling of the owner's version counter. 15 s with jitter
// for two minutes after the last change or interaction, then 60 s while the
// page stays visible and idle; suspended while hidden, an immediate check on
// focus or visibility, and exponential backoff with jitter after an error. A
// change in the version fetches the queue and merges it without touching what
// the owner is doing.
//
// One poller per browser: visible tabs contend for a Web Lock and only the
// holder polls on a timer. It broadcasts every version it reads, and the other
// tabs fetch the queue when the version differs from theirs. A tab that is
// hidden gives the lock up. Without Web Locks or BroadcastChannel every tab
// polls for itself. Focus and becoming visible still check in every tab.
export const POLL_MS = 15000;
export const IDLE_POLL_MS = 60000;
export const IDLE_AFTER_MS = 120000;
const MAX_BACKOFF_MS = 120000;
const LOCK = "moose-queue-poll";
const CHANNEL = "moose-queue";
// Interactions are shared with the other tabs at most this often.
const SHARE_ACTIVE_MS = 5000;

// The polling tab shares every result: a version, or that its check failed,
// so the other tabs can say updates are paused and clear it on recovery.
type Message = { version: number } | { failed: true } | { active: true };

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
  // What a bundle link found, kept from the load that carried it.
  selection?: NonNullable<QueueResponse["selection"]>;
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
        selection: q.selection ?? s.selection,
      };
    });
  }, []);

  useEffect(() => {
    let dead = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let dueAt = 0;
    let fails = 0;
    let lastActive = Date.now();
    let sharedAt = 0;
    // A shared poller needs both a lock to elect it and a channel to reach the
    // other tabs. Missing either, every tab polls for itself.
    const shared = typeof navigator !== "undefined" && !!navigator.locks && typeof BroadcastChannel !== "undefined";
    const locks = shared ? navigator.locks : undefined;
    const chan = shared ? new BroadcastChannel(CHANNEL) : undefined;
    // Without Web Locks this tab is its own leader.
    let leader = !locks;
    let release: (() => void) | undefined;
    let pending: AbortController | undefined;

    const hidden = () => document.visibilityState === "hidden";
    const delay = () => {
      if (fails > 0) return Math.min(MAX_BACKOFF_MS, POLL_MS * 2 ** fails) * (0.5 + rnd.current());
      const base = Date.now() - lastActive < IDLE_AFTER_MS ? POLL_MS : IDLE_POLL_MS;
      return base * (0.85 + 0.3 * rnd.current());
    };
    const schedule = () => {
      clearTimeout(timer);
      timer = undefined;
      if (dead || hidden() || !leader) return;
      const d = delay();
      dueAt = Date.now() + d;
      timer = setTimeout(tick, d);
    };
    // active restarts the 15 s window. A wait already longer than that is cut
    // short so the next check comes within the window.
    const active = (share: boolean) => {
      const now = Date.now();
      lastActive = now;
      if (share && chan && now - sharedAt >= SHARE_ACTIVE_MS) {
        sharedAt = now;
        chan.postMessage({ active: true } satisfies Message);
      }
      if (leader && fails === 0 && timer !== undefined && dueAt > now + POLL_MS * 1.15) schedule();
    };
    const tick = async () => {
      if (dead) return;
      // A refresh another tab's broadcast started is still running: try again
      // later rather than drop the timer and stop polling.
      if (busy.current) return schedule();
      busy.current = true;
      clearTimeout(timer);
      timer = undefined;
      try {
        const v = await getVersion();
        chan?.postMessage({ version: v.version } satisfies Message);
        if (v.version !== ver.current) {
          active(false);
          await refresh();
        }
        fails = 0;
        if (!dead) setState((s) => (s.stale ? { ...s, stale: false } : s));
      } catch {
        fails++;
        chan?.postMessage({ failed: true } satisfies Message);
        if (!dead) setState((s) => (s.stale ? s : { ...s, stale: true }));
      } finally {
        busy.current = false;
        schedule();
      }
    };
    const contend = () => {
      if (!locks || leader || pending || dead || hidden()) return;
      const ac = new AbortController();
      pending = ac;
      locks
        .request(LOCK, { signal: ac.signal }, () =>
          new Promise<void>((resolve) => {
            pending = undefined;
            if (dead || hidden()) return resolve();
            leader = true;
            release = resolve;
            schedule();
          }),
        )
        .catch(() => {
          if (pending === ac) pending = undefined;
        });
    };
    const resign = () => {
      pending?.abort();
      pending = undefined;
      if (!locks) return;
      leader = false;
      release?.();
      release = undefined;
    };
    if (chan) {
      chan.onmessage = (e: MessageEvent<Message>) => {
        if (dead) return;
        const m = e.data;
        if ("active" in m) active(false);
        else if ("failed" in m) setState((s) => (s.stale ? s : { ...s, stale: true }));
        else if (m.version === ver.current) setState((s) => (s.stale ? { ...s, stale: false } : s));
        // A hidden tab waits: becoming visible checks at once.
        else if (m.version !== ver.current && !busy.current && !hidden()) {
          busy.current = true;
          // refresh clears stale on success; a failure has to say so here,
          // since a tab that is not polling never reaches tick's handler.
          refresh()
            .catch(() => {
              if (!dead) setState((s) => (s.stale ? s : { ...s, stale: true }));
            })
            .finally(() => {
              busy.current = false;
            });
        }
      };
    }
    const onVisible = () => {
      if (hidden()) {
        clearTimeout(timer);
        timer = undefined;
        resign();
      } else {
        active(true);
        void tick();
        contend();
      }
    };
    const onFocus = () => {
      if (hidden()) return;
      active(true);
      void tick();
    };
    const onInteract = () => active(true);
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", onFocus);
    window.addEventListener("pointerdown", onInteract);
    window.addEventListener("keydown", onInteract);
    contend();
    refresh()
      .catch((e: unknown) => {
        fails++;
        if (!dead) setState((s) => ({ ...s, loaded: true, stale: true, error: e instanceof Error ? e.message : "" }));
      })
      .finally(schedule);
    return () => {
      dead = true;
      clearTimeout(timer);
      resign();
      chan?.close();
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", onFocus);
      window.removeEventListener("pointerdown", onInteract);
      window.removeEventListener("keydown", onInteract);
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
