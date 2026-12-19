import { type KeyboardEvent, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { navigate } from "../accounts/nav";
import { ApiError, decide, explain, onSignedOut, signOut } from "./api";
import { ApprovalBar } from "./ApprovalBar";
import { BulkReview } from "./BulkReview";
import { type Facets, FilterSheet } from "./FilterSheet";
import { BackIcon, CheckIcon, FilterIcon, OfflineIcon, SearchIcon, WarningIcon } from "./icons";
import {
  activeCount, applyFilters, bulkable, canDecide, dateText, type Filters, historyRow, matchText, NO_FILTERS, queueRow, type Row, TYPE_LABEL, type ActionType, untilText,
} from "./model";
import { RowList } from "./RowList";
import { Sheet } from "./Sheet";
import type { BulkResult, HistoryEntry, QueueItem } from "./types";
import { useHistory } from "./useHistory";
import { useQueue } from "./useQueue";
import { useShortcuts } from "./useShortcuts";
import { useWide } from "./useWide";
import { TintedPane, ViewBody, type TrustOutcome } from "./ViewBody";
import "../accounts/accounts.css";
import "./approvals.css";

type Tab = "pending" | "history";
const PATH = { pending: "/approve/queue", history: "/approve/queue/history" } as const;
const tabOf = (path: string): Tab => (path.replace(/\/+$/, "").endsWith("/history") ? "history" : "pending");
// A decision refused for one of these reasons means the list is out of date.
const STALE = new Set(["changed", "not_pending", "expired", "not_found", "preview_unavailable"]);

function useTab(): [Tab, (t: Tab) => void] {
  const [tab, set] = useState<Tab>(() => tabOf(window.location.pathname));
  useEffect(() => {
    const on = () => set(tabOf(window.location.pathname));
    window.addEventListener("popstate", on);
    return () => window.removeEventListener("popstate", on);
  }, []);
  return [
    tab,
    (t) => {
      if (t !== tab) window.history.pushState(null, "", PATH[t]);
      set(t);
    },
  ];
}

const uniq = <T,>(l: T[]) => [...new Set(l)];

// The approvals workspace: the pending queue and the History tab, a split pane
// on desktop and full-screen detail on mobile, with the permanent decision bar.
// All search, filter and selection runs on what is already loaded.
export function Approvals() {
  const [tab, setTab] = useTab();
  const queue = useQueue();
  const history = useHistory();
  const wide = useWide();
  const isHistory = tab === "history";

  const [text, setText] = useState("");
  const [filters, setFilters] = useState<Filters>(NO_FILTERS);
  const [filterOpen, setFilterOpen] = useState(false);
  const [openId, setOpenId] = useState("");
  const [detailOpen, setDetailOpen] = useState(false); // mobile: the detail screen is showing
  const [selectMode, setSelectMode] = useState(false);
  const [picked, setPicked] = useState<{ id: string; sha: string }[]>([]);
  const [review, setReview] = useState<QueueItem[] | null>(null);
  const [shortcutsOn, setShortcutsOn] = useState(true);
  const [help, setHelp] = useState(false);
  const [notice, setNotice] = useState("");
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [acked, setAcked] = useState<Set<string>>(new Set());
  // The messages left out of each batch, kept only while the batch is unchanged.
  const [leftOut, setLeftOut] = useState<Record<string, { sha: string; ids: string[] }>>({});
  const [signOutErr, setSignOutErr] = useState("");
  // Linked requests a bundle link named that are no longer pending.
  const [gone, setGone] = useState<string[]>([]);
  const linked = useRef(false);
  const [tick, setTick] = useState(() => Date.now());

  const listRef = useRef<HTMLUListElement>(null);
  const rowEls = useRef(new Map<string, HTMLElement>());
  const lastOpened = useRef("");
  const trigger = useRef<HTMLElement | null>(null);
  const opens = (fn: () => void) => (e: React.MouseEvent<HTMLElement>) => {
    trigger.current = e.currentTarget;
    fn();
  };
  const rowRef = useCallback((id: string, el: HTMLElement | null) => {
    if (el) rowEls.current.set(id, el);
    else rowEls.current.delete(id);
  }, []);

  useEffect(() => {
    const t = setInterval(() => setTick(Date.now()), 30000);
    return () => clearInterval(t);
  }, []);
  const nowMs = tick + queue.state.skewMs;

  // Leaving the session drops everything held in memory, history included.
  const purge = history.purge;
  useEffect(() => onSignedOut(() => purge()), [purge]);

  // New arrivals wait while the list is scrolled, so it never moves under the owner.
  const { holdWhen } = queue;
  useEffect(() => holdWhen(() => (listRef.current?.scrollTop ?? 0) > 0), [holdWhen]);

  // ---- rows ----
  // A message of a batch that can still be decided is decided with its batch,
  // so only the batch is listed; search still finds it by any message's text.
  // Once the batch cannot be decided, its messages are listed on their own.
  const { items: queued, waiting } = queue.state;
  const listed = useMemo(() => {
    const live = new Set([...queued, ...waiting].filter((i) => i.kind === "email-send-batch" && i.state === "pending").map((i) => i.id));
    return (i: QueueItem) => !i.batch_child_of || !live.has(i.batch_child_of);
  }, [queued, waiting]);
  const pendingRows = useMemo(() => queued.filter(listed).map(queueRow), [queued, listed]);
  const arrivals = waiting.filter(listed).length;
  const histEntries = history.entries;
  const histRows = useMemo(() => histEntries.map(historyRow), [histEntries]);
  const matched = useMemo(() => (isHistory ? history.search(text) : null), [isHistory, history, text]);

  const visible: Row[] = useMemo(() => {
    if (!isHistory) return applyFilters(matchText(pendingRows, text), filters, false, nowMs);
    let rows = histRows;
    if (matched) {
      const order = new Map(matched.map((id, i) => [id, i]));
      rows = rows.filter((r) => order.has(r.id)).sort((a, b) => (order.get(a.id) ?? 0) - (order.get(b.id) ?? 0));
    } else {
      rows = [...rows].sort((a, b) => Date.parse(b.stamp ?? b.created) - Date.parse(a.stamp ?? a.created));
    }
    return applyFilters(rows, filters, true, nowMs);
  }, [isHistory, pendingRows, histRows, matched, text, filters, nowMs]);

  const facets: Facets = useMemo(() => {
    const rows = isHistory ? histRows : pendingRows;
    const order: ActionType[] = ["mail", "calendar", "other"];
    return {
      types: order.filter((t) => rows.some((r) => r.type === t)),
      accounts: [...new Map(rows.filter((r) => r.accountKey).map((r) => [r.accountKey, r.facetLabel] as const))]
        .map(([key, label]) => ({ key, label }))
        .sort((x, y) => x.label.localeCompare(y.label)),
      outcomes: uniq(rows.map((r) => r.outcomeKey ?? "").filter(Boolean)),
    };
  }, [isHistory, histRows, pendingRows]);

  // ---- selection and navigation ----
  const itemById = useCallback((id: string) => queue.state.items.find((i) => i.id === id), [queue.state.items]);
  const pickedIds = useMemo(() => new Set(picked.map((p) => p.id)), [picked]);
  const canPick = useCallback((id: string) => { const it = itemById(id); return !!it && bulkable(it); }, [itemById]);

  // The open request: the one chosen, else (split pane) the first in view. The
  // first one is pinned as soon as it is known, so a request arriving above it
  // later never swaps the detail under the owner.
  const firstId = visible[0]?.id ?? "";
  const currentId = visible.some((r) => r.id === openId) ? openId : wide ? firstId : "";
  // The check reads the latest choice, not the one this effect closed over: a
  // key pressed while the effect is still pending sets openId first, and pinning
  // from the stale value would undo it.
  useEffect(() => {
    if (!wide || !firstId) return;
    setOpenId((id) => (visible.some((r) => r.id === id) ? id : firstId));
  }, [wide, firstId, visible, openId]);
  const view: QueueItem | undefined = !isHistory ? itemById(currentId) : undefined;
  const entry: HistoryEntry | undefined = isHistory ? histEntries.find((e) => e.id === currentId) : undefined;

  // Anything the owner changes about what is listed ends a selection (never
  // silently widened or narrowed).
  const clearPicks = () => { setPicked([]); };
  const changeText = (v: string) => { setText(v); clearPicks(); };
  const changeFilters = (f: Filters) => { setFilters(f); clearPicks(); };
  const switchTab = (t: Tab) => {
    if (t === tab) return;
    setTab(t);
    setText("");
    setFilters(NO_FILTERS);
    clearPicks();
    setSelectMode(false);
    setDetailOpen(false);
    setOpenId("");
    setAsking(false);
    setErr("");
  };

  // A selected request that changed or left the queue leaves the selection.
  useEffect(() => {
    const keep = picked.filter((p) => { const it = itemById(p.id); return !!it && bulkable(it) && it.payload_sha256 === p.sha; });
    if (keep.length !== picked.length) {
      setPicked(keep);
      setNotice(`${picked.length - keep.length} selected ${picked.length - keep.length === 1 ? "request changed or left" : "requests changed or left"} the queue and ${picked.length - keep.length === 1 ? "was" : "were"} removed from your selection.`);
    }
  }, [queue.state.items]); // eslint-disable-line react-hooks/exhaustive-deps

  // A bundle link pre-selects the owner's pending items once, opens the
  // review, and leaves the rest as "no longer pending". It approves nothing:
  // the passkey tap in the review still signs the items left selected.
  useEffect(() => {
    const sel = queue.state.selection;
    if (linked.current || !queue.state.loaded || !sel) return;
    linked.current = true;
    window.history.replaceState(null, "", window.location.pathname);
    const take = sel.filter((s) => s.status === "selected").map((s) => itemById(s.id)).filter((x): x is QueueItem => !!x && bulkable(x)).slice(0, queue.state.maxBulk);
    setGone(sel.filter((s) => s.status === "not_pending").map((s) => s.id));
    if (!take.length) return;
    setSelectMode(true);
    setPicked(take.map((x) => ({ id: x.id ?? "", sha: x.payload_sha256 ?? "" })));
    setReview(take);
  }, [queue.state.selection, queue.state.loaded, queue.state.items]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => { setErr(""); setAsking(false); }, [currentId]);

  // The History tab loads its whole corpus when it opens.
  useEffect(() => { if (isHistory) void history.load(); }, [isHistory]); // eslint-disable-line react-hooks/exhaustive-deps

  // The notice is announced, then clears.
  useEffect(() => {
    if (!notice) return;
    const t = setTimeout(() => setNotice(""), 8000);
    return () => clearTimeout(t);
  }, [notice]);

  // Mobile: the bar replaces the app tabs while a pending request is open.
  const barOn = !wide && detailOpen && !isHistory && !!view;
  useEffect(() => {
    if (barOn) document.body.dataset.bar = "1";
    else delete document.body.dataset.bar;
    return () => { delete document.body.dataset.bar; };
  }, [barOn]);

  const open = (id: string) => {
    lastOpened.current = id;
    setOpenId(id);
    setDetailOpen(true);
  };
  const back = () => {
    setDetailOpen(false);
    const id = lastOpened.current;
    setTimeout(() => rowEls.current.get(id)?.focus(), 0);
  };
  const neighbor = (id: string): string => {
    const i = visible.findIndex((r) => r.id === id);
    return visible[i + 1]?.id ?? visible[i - 1]?.id ?? "";
  };
  const move = (d: 1 | -1) => {
    const i = visible.findIndex((r) => r.id === currentId);
    const n = visible[Math.min(visible.length - 1, Math.max(0, (i < 0 ? (d === 1 ? -1 : visible.length) : i) + d))];
    if (!n) return;
    lastOpened.current = n.id;
    setOpenId(n.id);
    rowEls.current.get(n.id)?.focus();
  };

  // ---- one request: approve, deny, skip ----
  const dec = view ? canDecide(view, nowMs) : { ok: false, why: "" };
  const needsAck = !!view?.requires_ack && !acked.has(view.id ?? "");
  const batchItems = view?.items ?? [];
  const choice = leftOut[view?.id ?? ""];
  const left = new Set(choice && choice.sha === view?.payload_sha256 ? choice.ids.filter((id) => batchItems.some((it) => it.id === id)) : []);
  const kept = batchItems.length - left.size;
  const noneKept = batchItems.length > 0 && kept === 0;
  const include = (id: string, on: boolean) => {
    const v = view;
    if (!v?.id) return;
    const ids = [...left].filter((x) => x !== id);
    setLeftOut((s) => ({ ...s, [v.id ?? ""]: { sha: v.payload_sha256 ?? "", ids: on ? ids : [...ids, id] } }));
  };
  const act = async (action: "approve" | "deny") => {
    const v = view;
    if (!v || busy || !dec.ok) return;
    if (action === "approve" && (needsAck || noneKept)) return;
    const next = neighbor(v.id ?? "");
    setBusy(true);
    setErr("");
    try {
      await decide(queue.state.csrf, v, action, [...left]);
      setNotice(action === "approve" ? "Approved, waiting for Claude." : "Denied. Nothing was sent.");
      queue.drop(v.id ?? "");
      setOpenId(next);
      if (!next) setDetailOpen(false);
      void queue.refresh().catch(() => {});
    } catch (e) {
      setErr(explain(e));
      if (e instanceof ApiError && STALE.has(e.code)) void queue.refresh().catch(() => {});
    } finally {
      setBusy(false);
      setAsking(false);
    }
  };
  const skip = () => {
    if (visible.length < 2 || busy) return;
    const i = visible.findIndex((r) => r.id === currentId);
    const n = visible[(i + 1) % visible.length];
    if (n) { lastOpened.current = n.id; setOpenId(n.id); }
  };

  // ---- bulk ----
  const toggle = (id: string) => {
    const it = itemById(id);
    if (!it || !bulkable(it)) return;
    setPicked((p) => {
      if (p.some((x) => x.id === id)) return p.filter((x) => x.id !== id);
      if (p.length >= queue.state.maxBulk) { setNotice(`A bulk approval holds at most ${queue.state.maxBulk} requests.`); return p; }
      return [...p, { id, sha: it.payload_sha256 ?? "" }];
    });
  };
  // Select all takes the requests in view right now: later arrivals are not added.
  const selectAll = () => {
    const rows = visible.filter((r) => canPick(r.id));
    const take = rows.slice(0, queue.state.maxBulk);
    setPicked(take.map((r) => ({ id: r.id, sha: itemById(r.id)?.payload_sha256 ?? "" })));
    if (rows.length > take.length) setNotice(`Selected the first ${take.length} of ${rows.length}: a bulk approval holds at most ${queue.state.maxBulk}.`);
  };
  const startReview = () => {
    const snap = picked.map((p) => itemById(p.id)).filter((x): x is QueueItem => !!x);
    if (snap.length) setReview(snap);
  };
  const approved = (results: BulkResult[]) => {
    setReview(null);
    setPicked([]);
    setSelectMode(false);
    setNotice(`${results.length} ${results.length === 1 ? "request" : "requests"} approved. Waiting for Claude.`);
    void queue.refresh().catch(() => {});
  };

  useShortcuts(shortcutsOn && !review && !filterOpen, selectMode, {
    up: () => move(-1),
    down: () => move(1),
    open: () => { if (currentId) open(currentId); },
    approve: () => { if (!isHistory && view && !asking && !picked.length) void act("approve"); },
    deny: () => { if (!isHistory && view && dec.ok && !picked.length) setAsking(true); },
    skip,
    toggle: () => { if (currentId) toggle(currentId); },
    selectAll,
    escape: () => {
      if (asking) setAsking(false);
      else if (picked.length) clearPicks();
      else if (selectMode) setSelectMode(false);
      else if (detailOpen && !wide) back();
    },
    help: () => setHelp(true),
  });

  const doSignOut = async () => {
    setSignOutErr("");
    try {
      await signOut();
      purge();
      navigate(PATH.pending);
    } catch (e) {
      setSignOutErr(explain(e) || "Sign-out did not finish. Try again.");
    }
  };

  const onTabKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
    e.preventDefault();
    const to: Tab = tab === "pending" ? "history" : "pending";
    const list = e.currentTarget;
    switchTab(to);
    setTimeout(() => list.querySelector<HTMLElement>('[aria-selected="true"]')?.focus(), 0);
  };

  // ---- render ----
  const q = queue.state;
  const nFilters = activeCount(filters, isHistory);
  const loading = isHistory ? history.status === "loading" && histEntries.length === 0 : !q.loaded;
  const total = isHistory ? histRows.length : pendingRows.length;
  const noneTitle = isHistory ? "Nothing in history yet" : "No pending approvals";
  const noneNote = isHistory ? "Decided requests are kept here for the retention period." : "New requests appear here on their own.";
  const showDetail = wide || detailOpen;
  const pills = wide && (facets.types.length > 0 || facets.accounts.length > 0);
  const flip = (list: string[], v: string) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);

  return (
    <div className="appr" data-view={!wide && detailOpen ? "detail" : "list"}>
      <h1 className="sr-only">Approvals</h1>
      <header className="appr-head">
        <div className="tabs" role="tablist" aria-label="Approvals" onKeyDown={onTabKey}>
          {(["pending", "history"] as Tab[]).map((t) => (
            <button key={t} type="button" role="tab" id={`tab-${t}`} aria-selected={tab === t} aria-controls="queue-panel" tabIndex={tab === t ? 0 : -1} className="tab" onClick={() => switchTab(t)}>
              {t === "pending" ? "Pending" : "History"}
              {t === "pending" && q.loaded ? <span className="tab-count"> {pendingRows.length}</span> : null}
            </button>
          ))}
        </div>
        <div className="search-row">
          <label className="search">
            <SearchIcon />
            <span className="sr-only">Search {isHistory ? "history" : "pending approvals"}</span>
            <input type="search" value={text} onChange={(e) => changeText(e.target.value)} placeholder={isHistory ? "Search everything kept" : "Search pending"} autoComplete="off" spellCheck={false} />
          </label>
          <button type="button" className="btn filter-btn" onClick={opens(() => setFilterOpen(true))} aria-label={nFilters ? `Filters, ${nFilters} active` : "Filters"}>
            <FilterIcon />
            {nFilters > 0 && <span className="count">{nFilters}</span>}
          </button>
        </div>
        {pills && (
          <div className="pills" role="group" aria-label="Quick filters">
            {facets.types.map((t) => (
              <button key={t} type="button" className="pill" aria-pressed={filters.types.includes(t)} onClick={() => changeFilters({ ...filters, types: flip(filters.types, t) })}>
                {filters.types.includes(t) && <CheckIcon />}
                {TYPE_LABEL[t]}
              </button>
            ))}
            {/* Mailboxes are chosen in the Filters sheet; a chosen one shows here
                so it can be removed in one press without taking a row each. */}
            {facets.accounts.filter((a) => filters.accounts.includes(a.key)).map((a) => (
              <button key={a.key} type="button" className="pill pill-addr" title={a.label} aria-pressed={filters.accounts.includes(a.key)} onClick={() => changeFilters({ ...filters, accounts: flip(filters.accounts, a.key) })}>
                {filters.accounts.includes(a.key) && <CheckIcon />}
                {a.label}
              </button>
            ))}
          </div>
        )}
      </header>

      <div className="appr-list" role="tabpanel" id="queue-panel" aria-labelledby={`tab-${tab}`}>
        {q.stale && (
          <p className="offline" role="status">
            <OfflineIcon /> Updates paused. This is the list as of {q.lastOk ? new Date(q.lastOk).toISOString().slice(11, 16) + " UTC" : "the last load"}. moose keeps retrying.
          </p>
        )}
        {arrivals > 0 && !isHistory && (
          <button type="button" className="btn quiet new-arrivals" onClick={queue.showWaiting}>
            {arrivals} new {arrivals === 1 ? "request" : "requests"}. Show
          </button>
        )}
        {!isHistory && (pendingRows.length > 0 || selectMode) && (
          <div className="select-bar">
            <button type="button" className="btn quiet" aria-pressed={selectMode} onClick={() => { setSelectMode(!selectMode); clearPicks(); }}>
              {selectMode ? "Done selecting" : "Select"}
            </button>
            {selectMode && (
              <>
                <span role="status">{picked.length} selected</span>
                <button type="button" className="btn quiet" onClick={selectAll} disabled={visible.length === 0}>
                  Select all {visible.filter((r) => canPick(r.id)).length} shown
                </button>
                <button type="button" className="btn quiet" onClick={clearPicks} disabled={picked.length === 0}>
                  Clear
                </button>
                <button type="button" className="btn primary" onClick={opens(startReview)} disabled={picked.length === 0}>
                  Review {picked.length} selected
                </button>
              </>
            )}
          </div>
        )}
        {isHistory && (
          <p className="coverage" role="status">
            {history.status === "error" && <><WarningIcon /> {history.error} <button type="button" className="btn quiet" onClick={() => void history.load()}>Retry</button></>}
            {history.status === "loading" && `Loading history: ${history.loaded} entries so far`}
            {history.status === "ready" && !history.indexReady && `Indexing ${history.coverage?.indexed ?? 0} of ${history.coverage?.total ?? histEntries.length} entries. Search works on what is loaded.`}
            {history.status === "ready" && history.indexReady && history.coverage && `Search covers all ${history.coverage.total} entries kept, ${history.coverage.withContent} with full content and ${history.coverage.total - history.coverage.withContent} with decision details only.`}
          </p>
        )}
        {loading ? (
          <p role="status" className="muted">Loading {isHistory ? "history" : "approvals"}</p>
        ) : q.error && !isHistory && !q.loaded ? null : visible.length === 0 ? (
          // On a wide screen an empty queue says so in the detail pane, where
          // the eye lands, instead of in the narrow list beside a blank pane.
          wide && total === 0 ? null : <div className="empty">
            <h2>{total === 0 ? noneTitle : "Nothing matches"}</h2>
            <p className="muted">
              {total === 0 ? noneNote : "Change the search or the filters."}
            </p>
            {total > 0 && (text || nFilters > 0) && (
              <button type="button" className="btn" onClick={() => { changeText(""); changeFilters(NO_FILTERS); }}>
                Clear search and filters
              </button>
            )}
          </div>
        ) : (
          <RowList
            ref={listRef}
            rows={visible}
            label={isHistory ? "History" : "Pending approvals"}
            openId={currentId}
            nowMs={nowMs}
            history={isHistory}
            select={selectMode}
            picked={pickedIds}
            bulkable={canPick}
            onOpen={open}
            onToggle={toggle}
            rowRef={rowRef}
            onScroll={() => {}}
          />
        )}
      </div>

      {showDetail && (
        <TintedPane view={view ?? entry?.view} hex={entry?.color} className="appr-detail" role="region" aria-label="Request detail">
          <div className="detail-head">
            {!wide && (
              <button type="button" className="btn quiet" onClick={back}>
                <BackIcon /> {isHistory ? "History" : "Queue"}
              </button>
            )}
            <span className="detail-meta">{view ? untilText(view.expires_at, nowMs) : entry ? `Decided ${dateText(entry.outcome_at ?? entry.denied_at ?? entry.approved_at ?? entry.created)}` : ""}</span>
          </div>
          <div className="detail-scroll" data-scroll tabIndex={0} role="region" aria-label="Request content">
            {view ? (
              <ViewBody view={view} leave={{ left, kept, onChange: include }} ack={{ checked: acked.has(view.id ?? ""), onChange: (on) => setAcked((s) => { const n = new Set(s); if (on) n.add(view.id ?? ""); else n.delete(view.id ?? ""); return n; }) }} />
            ) : entry ? (
              <HistoryDetail entry={entry} />
            ) : total > 0 ? (
              // An empty list already says so; the pane adds no second message.
              <div className="empty">
                <h2>Choose a request</h2>
                <p className="muted">Open one from the list to review it.</p>
              </div>
            ) : !loading && !(q.error && !isHistory && !q.loaded) ? (
              // The list leaves this message to the pane on a wide screen.
              <div className="empty pane-empty">
                <h2>{noneTitle}</h2>
                <p className="muted">{noneNote}</p>
              </div>
            ) : null}
          </div>
          {view && picked.length > 0 && (
            <p className="bar-note">
              {picked.length} selected. Review them from the list, or clear the selection to decide this one.
            </p>
          )}
          {view && picked.length === 0 && (
            <ApprovalBar
              verb={batchItems.length ? `${view.verb ?? "Approve"} ${kept} ${kept === 1 ? "email" : "emails"}` : view.verb ?? "Approve"}
              busy={busy}
              dead={!dec.ok}
              canApprove={dec.ok && !needsAck && !noneKept}
              why={!dec.ok ? dec.why : needsAck ? "Tick the box above to compare the look-alike addresses, then approve." : noneKept ? "A batch needs at least one message. Deny it instead." : ""}
              canSkip={visible.length > 1}
              confirmingDeny={asking}
              error={err}
              onApprove={() => void act("approve")}
              onAskDeny={() => setAsking(true)}
              onDeny={() => void act("deny")}
              onKeep={() => setAsking(false)}
              onSkip={skip}
            />
          )}
        </TintedPane>
      )}

      <footer className="appr-foot">
        <button type="button" className="btn quiet" onClick={opens(() => setHelp(true))}>Keyboard shortcuts</button>
        <button type="button" className="btn quiet" onClick={() => void doSignOut()}>Sign out</button>
        {signOutErr && <p className="field-error" role="alert"><WarningIcon /> {signOutErr}</p>}
      </footer>

      {gone.length > 0 && (
        <p className="field-error" role="status">
          <WarningIcon /> {gone.length} linked {gone.length === 1 ? "request is" : "requests are"} no longer pending and {gone.length === 1 ? "was" : "were"} not selected: {gone.join(", ")}.{" "}
          <button type="button" className="btn quiet" onClick={() => setGone([])}>Dismiss</button>
        </p>
      )}

      <div className="toast" role="status" aria-live="polite">
        {notice && <span className="toast-msg"><CheckIcon /> {notice}</span>}
      </div>

      {filterOpen && (
        <FilterSheet filters={filters} onChange={changeFilters} facets={facets} history={isHistory} count={visible.length} onClose={() => setFilterOpen(false)} returnTo={trigger} />
      )}
      {review && <BulkReview snapshot={review} csrf={q.csrf} onClose={() => setReview(null)} onApproved={approved} returnTo={trigger} />}
      {help && (
        <Sheet title="Keyboard shortcuts" returnTo={trigger} onClose={() => setHelp(false)} footer={<button type="button" className="btn" onClick={() => setHelp(false)}>Close</button>}>
          <label className="check">
            <input type="checkbox" checked={shortcutsOn} onChange={(e) => setShortcutsOn(e.target.checked)} />
            <span>Use single-key shortcuts</span>
          </label>
          <p className="hint">They work only while you are not typing and no dialog is open. A and D start the same passkey steps as the buttons.</p>
          <dl className="keys">
            <dt>Up, Down</dt><dd>Move through the list</dd>
            <dt>Enter</dt><dd>Open the request</dd>
            <dt>A</dt><dd>Approve, then your passkey</dd>
            <dt>D</dt><dd>Deny (asks you to confirm), then your passkey</dd>
            <dt>S</dt><dd>Skip to the next request</dd>
            <dt>Space</dt><dd>Select or unselect, in select mode</dd>
            <dt>Ctrl or Cmd+A</dt><dd>Select everything shown, in select mode</dd>
            <dt>Esc</dt><dd>Clear the selection or close what is open</dd>
          </dl>
        </Sheet>
      )}
    </div>
  );
}

// trustOutcome is the one place that decides what a record can claim about
// its trust change: a sent email with reported results says how much was
// applied, an older sent record only that it was requested, and only a
// failed, denied or expired one surely did not apply it. Anything else
// (uncertain, executing, not yet reported) is open.
export function trustOutcome(e: HistoryEntry): TrustOutcome {
  if (e.outcome === "sent") {
    const r = e.trust_applied ?? [];
    if (r.length === 0) return "requested";
    const trusted = r.filter((a) => a.result === "trusted").length;
    if (trusted === r.length) return "applied";
    if (trusted > 0) return "partly_applied";
    return r.every((a) => a.result) ? "none_applied" : "partly_reported";
  }
  if (e.outcome === "failed" || e.status === "denied" || e.status === "expired") return "not_applied";
  return "unconfirmed";
}

function HistoryDetail({ entry }: { entry: HistoryEntry }) {
  const st = historyRow(entry);
  const rows: [string, string | undefined][] = [
    ["Requested", entry.created],
    ["Approved", entry.approved_at],
    ["Denied", entry.denied_at],
    ["Used", entry.consumed_at],
    ["Outcome reported", entry.outcome_at],
  ];
  return (
    <div className="history-detail">
      <p className="state-line"><strong>{st.stateLabel}</strong></p>
      {entry.outcome_reason && <p className="hint">{entry.outcome_reason}</p>}
      <dl className="meta">
        {rows.filter(([, v]) => v).map(([k, v]) => (
          <div key={k} className="row-pair"><dt>{k}</dt><dd>{dateText(v)}</dd></div>
        ))}
      </dl>
      {entry.view ? (
        <ViewBody view={entry.view} record trust={trustOutcome(entry)} applied={entry.trust_applied} />
      ) : (
        <p className="hint" role="status">
          The message content is no longer kept; it was available until {dateText(entry.content_until)}. Only the decision and its outcome are kept.
        </p>
      )}
    </div>
  );
}
