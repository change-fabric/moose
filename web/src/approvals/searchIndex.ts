import type { default as MiniSearchT } from "minisearch";
import { historyState, TYPE_LABEL, typeOf } from "./model";
import type { ApprovalView, HistoryEntry } from "./types";

// The History search (A5). The corpus is the whole retained history, held in
// memory; MiniSearch is imported on first use so it stays out of the initial
// bundle. Nothing here touches the network or browser storage.

type Doc = {
  id: string;
  subject: string;
  title: string;
  addresses: string;
  names: string;
  body: string;
  place: string;
  action: string;
};

const ADDRESS_FIELDS = new Set(["addresses"]);
const PROSE_FIELDS = new Set(["subject", "title", "names", "body", "place", "action"]);

const strip = (s: string) => s.normalize("NFKD").replace(/\p{M}+/gu, "").toLowerCase();

// stem is a light English suffix stripper for prose. It never touches an
// address, a number or a short word.
export function stem(t: string): string {
  if (t.length < 5 || !/^[a-z]+$/.test(t)) return t;
  for (const [suf, to] of [["ies", "y"], ["ing", ""], ["ed", ""], ["es", ""], ["ly", ""], ["s", ""]] as const) {
    if (t.endsWith(suf) && t.length - suf.length >= 3) {
      const base = t.slice(0, -suf.length) + to;
      return base.length >= 3 ? base : t;
    }
  }
  return t;
}

function tokenize(text: string, field?: string): string[] {
  const t = strip(text);
  if (field && ADDRESS_FIELDS.has(field)) {
    const out: string[] = [];
    for (const piece of t.split(/[\s,;<>"()]+/).filter(Boolean)) {
      out.push(piece);
      if (piece.includes("@")) {
        const [local = "", domain = ""] = piece.split("@");
        out.push(...local.split(/[._+-]+/).filter(Boolean), ...domain.split(".").filter(Boolean));
      }
    }
    return out;
  }
  if (!field) {
    // A query: an address stays whole, anything else splits on punctuation.
    return t.split(/\s+/).flatMap((p) => (p.includes("@") ? [p] : p.split(/[^\p{L}\p{N}]+/u))).filter(Boolean);
  }
  return t.split(/[^\p{L}\p{N}]+/u).filter(Boolean);
}

const processTerm = (term: string, field?: string): string | null => {
  const t = strip(term);
  if (!t) return null;
  return field && PROSE_FIELDS.has(field) ? stem(t) : t;
};

function peopleOf(v: ApprovalView | undefined): { addresses: string[]; names: string[] } {
  const addresses: string[] = [];
  const names: string[] = [];
  if (!v) return { addresses, names };
  if (v.from) {
    addresses.push(v.from.address);
    names.push(v.from.nickname ?? "", v.from.display_name ?? "");
  }
  const mails = [v.mail, ...(v.items ?? []).map((i) => i.mail)].filter((m) => !!m);
  for (const m of mails) if (m) addresses.push(...[...(m.to ?? []), ...(m.cc ?? []), ...(m.bcc ?? [])].map((r) => r.address));
  for (const a of v.calendar?.attendees ?? []) {
    addresses.push(a.email);
    names.push(a.name ?? "");
  }
  for (const r of v.calendar?.recipients ?? []) addresses.push(r.address);
  if (v.trust) {
    names.push(v.trust.account);
    addresses.push(...v.trust.changes.map((c) => c.address));
  }
  return { addresses, names };
}

export function docOf(e: HistoryEntry): Doc {
  const v = e.view;
  const { addresses, names } = peopleOf(v);
  const mails = [v?.mail, ...(v?.items ?? []).map((i) => i.mail)].filter((m) => !!m);
  const cal = v?.calendar;
  return {
    id: e.id,
    subject: mails.map((m) => m?.subject ?? "").join("\n"),
    title: [cal?.title ?? "", v?.title ?? "", v?.heading ?? ""].join("\n"),
    addresses: addresses.join(" "),
    names: names.join("\n"),
    body: [...mails.map((m) => m?.body ?? ""), cal?.rows.map((r) => r.value).join("\n") ?? ""].join("\n"),
    place: cal?.location ?? "",
    action: `${TYPE_LABEL[typeOf(e.kind)]} ${e.kind} ${historyState(e).label} ${e.status} ${e.outcome ?? ""}`,
  };
}

export interface Coverage {
  total: number;
  withContent: number;
  indexed: number;
  done: boolean;
}

export class HistoryIndex {
  private ms: MiniSearchT<Doc>;
  private known = new Map<string, string>(); // id -> signature, for incremental sync
  readonly coverage: Coverage = { total: 0, withContent: 0, indexed: 0, done: false };

  private constructor(ms: MiniSearchT<Doc>) {
    this.ms = ms;
  }

  static async create(): Promise<HistoryIndex> {
    const { default: MiniSearch } = await import("minisearch");
    return new HistoryIndex(
      new MiniSearch<Doc>({
        fields: ["subject", "title", "addresses", "names", "body", "place", "action"],
        storeFields: [],
        tokenize,
        processTerm,
        searchOptions: {
          boost: { subject: 3, title: 3, addresses: 2, names: 2 },
          prefix: true,
          fuzzy: 0.2,
          // At query time MiniSearch has no field to hand processTerm, so a
          // query is only normalized; its stemmed twin is searched beside it.
          processTerm: (t: string) => strip(t) || null,
        },
      }),
    );
  }

  private static sig = (e: HistoryEntry) => [e.status, e.outcome ?? "", e.content_available ? "c" : "m"].join("|");

  // sync makes the index hold exactly entries: new ones are added, changed
  // ones replaced, vanished ones discarded. Adding is chunked so a large corpus
  // never blocks the main thread for long.
  async sync(entries: HistoryEntry[], chunk = 40): Promise<void> {
    const want = new Map(entries.map((e) => [e.id, e]));
    for (const id of [...this.known.keys()]) {
      if (!want.has(id)) {
        this.ms.discard(id);
        this.known.delete(id);
      }
    }
    const todo: Doc[] = [];
    for (const e of entries) {
      const sig = HistoryIndex.sig(e);
      const was = this.known.get(e.id);
      if (was === sig) continue;
      if (was !== undefined) this.ms.discard(e.id);
      this.known.set(e.id, sig);
      todo.push(docOf(e));
    }
    this.coverage.total = entries.length;
    this.coverage.withContent = entries.filter((e) => e.content_available).length;
    this.coverage.done = false;
    this.coverage.indexed = this.known.size - todo.length;
    for (let i = 0; i < todo.length; i += chunk) {
      this.ms.addAll(todo.slice(i, i + chunk));
      this.coverage.indexed += Math.min(chunk, todo.length - i);
      await new Promise<void>((r) => setTimeout(r, 0));
    }
    this.coverage.done = true;
  }

  // ids returns the ids matching terms, best first. Every word must match
  // (prefix and typo tolerant); a word and its stem count as the same word.
  ids(terms: string): string[] {
    const words = tokenize(terms);
    if (!words.length) return [];
    const queries = words.map((w) => {
      const s = stem(w);
      return s === w ? w : { combineWith: "OR" as const, queries: [w, s] };
    });
    return this.ms.search({ combineWith: "AND", queries }).map((r) => String(r.id));
  }
}

// ---- dates in a query ----

export interface DateSpan {
  from: number;
  to: number;
}

const MONTH_NAMES = ["january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"];

function monthOf(w: string): number {
  const k = w.toLowerCase();
  if (k.length < 3) return -1;
  return MONTH_NAMES.findIndex((n) => n === k || (k.length === 3 && n.startsWith(k)) || (k === "sept" && n === "september"));
}

// splitDates takes the date expressions out of a query: 2026-03-01, 2026-03,
// 2026, "march 2026" and a bare month when nothing else was typed. It returns
// the remaining words and the spans every result must fall inside.
export function splitDates(q: string): { rest: string; spans: DateSpan[]; monthOnly: number[] } {
  const words = q.trim().split(/\s+/).filter(Boolean);
  const spans: DateSpan[] = [];
  const monthOnly: number[] = [];
  const rest: string[] = [];
  for (let i = 0; i < words.length; i++) {
    const w = words[i] ?? "";
    let m: RegExpExecArray | null;
    if ((m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(w))) {
      const [y, mo, d] = [Number(m[1]), Number(m[2]), Number(m[3])];
      spans.push({ from: Date.UTC(y, mo - 1, d), to: Date.UTC(y, mo - 1, d + 1) });
    } else if ((m = /^(\d{4})-(\d{2})$/.exec(w))) {
      spans.push({ from: Date.UTC(Number(m[1]), Number(m[2]) - 1, 1), to: Date.UTC(Number(m[1]), Number(m[2]), 1) });
    } else if (/^(19|20)\d{2}$/.test(w)) {
      spans.push({ from: Date.UTC(Number(w), 0, 1), to: Date.UTC(Number(w) + 1, 0, 1) });
    } else if (monthOf(w) >= 0) {
      const next = words[i + 1] ?? "";
      if (/^(19|20)\d{2}$/.test(next)) {
        spans.push({ from: Date.UTC(Number(next), monthOf(w), 1), to: Date.UTC(Number(next), monthOf(w) + 1, 1) });
        i++;
      } else {
        monthOnly.push(monthOf(w));
        rest.push(w);
      }
    } else {
      rest.push(w);
    }
  }
  // A month name alone is a date only when the whole query is dates.
  if (rest.length === monthOnly.length && monthOnly.length > 0) rest.length = 0;
  else monthOnly.length = 0;
  return { rest: rest.join(" "), spans, monthOnly };
}

export function inSpans(isoDates: string[], spans: DateSpan[], months: number[]): boolean {
  const ts = isoDates.map((d) => Date.parse(d)).filter((t) => !Number.isNaN(t));
  const ok = (t: number) => spans.every((s) => t >= s.from && t < s.to) && (months.length === 0 || months.includes(new Date(t).getUTCMonth()));
  return ts.some(ok);
}
