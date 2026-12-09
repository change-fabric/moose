import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, renderHook } from "@testing-library/react";
import { item } from "./__fixtures__";
import { install, makeServer, renderApprovals, wide } from "./harness";
import { useQueue } from "./useQueue";

const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const versionCalls = (srv: ReturnType<typeof makeServer>) => srv.calls.filter((c) => c.url.endsWith("/version")).length;
const queueCalls = (srv: ReturnType<typeof makeServer>) => srv.calls.filter((c) => c.url.endsWith("/queue")).length;

// fakeLocks is navigator.locks for one browser: one holder at a time, the
// rest wait in order, and an aborted wait leaves the line.
function fakeLocks() {
  let held = false;
  const line: Array<() => void> = [];
  return {
    request(_name: string, opts: { signal?: AbortSignal }, cb: () => Promise<void>) {
      return new Promise<void>((resolve, reject) => {
        const run = () => {
          held = true;
          void cb().then(() => {
            held = false;
            resolve();
            line.shift()?.();
          });
        };
        opts.signal?.addEventListener("abort", () => {
          const i = line.indexOf(run);
          if (i >= 0) {
            line.splice(i, 1);
            reject(new DOMException("aborted", "AbortError"));
          }
        });
        if (held) line.push(run);
        else run();
      });
    },
  };
}

// FakeChannel is BroadcastChannel between the tabs of one test.
class FakeChannel {
  static open: FakeChannel[] = [];
  onmessage: ((e: { data: unknown }) => void) | null = null;
  constructor(readonly name: string) {
    FakeChannel.open.push(this);
  }
  postMessage(data: unknown) {
    for (const c of FakeChannel.open) if (c !== this && c.name === this.name) queueMicrotask(() => c.onmessage?.({ data }));
  }
  close() {
    FakeChannel.open = FakeChannel.open.filter((c) => c !== this);
  }
}

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.spyOn(Math, "random").mockReturnValue(0.5); // no jitter
  wide(true);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  FakeChannel.open = [];
  Object.defineProperty(navigator, "locks", { value: undefined, configurable: true });
  Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
});

describe("idle backoff", () => {
  it("polls every 15 s for two minutes, then every 60 s while visible and idle", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    await advance(121000);
    expect(versionCalls(srv)).toBe(8); // 15 s, 30 s, ... 120 s
    await advance(58000); // 179 s
    expect(versionCalls(srv)).toBe(8);
    await advance(2000); // 181 s
    expect(versionCalls(srv)).toBe(9);
  });

  it("goes back to 15 s at once after an interaction", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    await advance(190000); // idle; next check due at 240 s
    const before = versionCalls(srv);
    fireEvent.keyDown(window, { key: "j" });
    await advance(14000);
    expect(versionCalls(srv)).toBe(before);
    await advance(2000); // 15 s after the key press
    expect(versionCalls(srv)).toBe(before + 1);
    await advance(15000);
    expect(versionCalls(srv)).toBe(before + 2);
  });

  it("treats a change in the queue as activity", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    await advance(181000); // idle: checks at 120 s and 180 s
    const before = versionCalls(srv);
    srv.version = 2;
    await advance(60000); // the 240 s check sees the change
    expect(versionCalls(srv)).toBe(before + 1);
    expect(queueCalls(srv)).toBe(2);
    await advance(15000);
    expect(versionCalls(srv)).toBe(before + 2);
  });

  it("still checks at once on focus while idle", async () => {
    const srv = makeServer([item("mail-single")]);
    await renderApprovals(srv);
    await advance(190000);
    const before = versionCalls(srv);
    window.dispatchEvent(new Event("focus"));
    await advance(10);
    expect(versionCalls(srv)).toBe(before + 1);
  });
});

describe("one poller per browser", () => {
  const tabs = async (n: number) => {
    const srv = makeServer([item("mail-single")]);
    install(srv);
    Object.defineProperty(navigator, "locks", { value: fakeLocks(), configurable: true });
    vi.stubGlobal("BroadcastChannel", FakeChannel);
    const hooks = [];
    for (let i = 0; i < n; i++) hooks.push(renderHook(() => useQueue()));
    await advance(10);
    return { srv, hooks };
  };

  it("polls once for all open tabs", async () => {
    const { srv } = await tabs(3);
    expect(queueCalls(srv)).toBe(3); // each tab loads its queue once
    await advance(61000);
    expect(versionCalls(srv)).toBe(4); // one tab, every 15 s
  });

  it("tells the other tabs when the version changes, and they fetch the queue", async () => {
    const { srv, hooks } = await tabs(2);
    srv.items = [...srv.items, item("mail-cc-bcc", { n: 2 })];
    srv.version = 2;
    await advance(16000);
    expect(versionCalls(srv)).toBe(1);
    expect(queueCalls(srv)).toBe(4); // two loads, then both tabs after the change
    for (const h of hooks) expect(h.result.current.state.items.map((i) => i.id)).toContain("apr_ccbcc");
  });

  it("hands polling to another tab when the polling tab closes", async () => {
    const { srv, hooks } = await tabs(2);
    await advance(16000);
    expect(versionCalls(srv)).toBe(1);
    hooks[0]!.unmount();
    await advance(16000);
    expect(versionCalls(srv)).toBe(2);
    await advance(15000);
    expect(versionCalls(srv)).toBe(3);
  });

  it("does not fetch the queue in a hidden tab when told of a change", async () => {
    const { srv } = await tabs(2);
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    const before = queueCalls(srv);
    FakeChannel.open[0]!.postMessage({ version: 5 });
    FakeChannel.open[1]!.postMessage({ version: 5 });
    await advance(10);
    expect(queueCalls(srv)).toBe(before);
  });

  it("says updates are paused when a tab that is not polling fails to fetch a change", async () => {
    const { srv, hooks } = await tabs(2);
    srv.fail = true;
    FakeChannel.open[0]!.postMessage({ version: 5 }); // reaches the second tab
    await advance(10);
    expect(hooks[1]!.result.current.state.stale).toBe(true);
    srv.fail = false;
    FakeChannel.open[0]!.postMessage({ version: 5 });
    await advance(10);
    expect(hooks[1]!.result.current.state.stale).toBe(false);
  });

  it("tells the other tabs when polling fails, and when it recovers", async () => {
    const { srv, hooks } = await tabs(2);
    srv.fail = true;
    await advance(16000); // the polling tab's check fails
    for (const h of hooks) expect(h.result.current.state.stale).toBe(true);
    srv.fail = false;
    await advance(120000); // its backoff ends and a check succeeds
    for (const h of hooks) expect(h.result.current.state.stale).toBe(false);
  });

  it("shares a real key press with the other tabs", async () => {
    await tabs(2);
    const sent: unknown[] = [];
    const post = FakeChannel.prototype.postMessage;
    vi.spyOn(FakeChannel.prototype, "postMessage").mockImplementation(function (this: FakeChannel, data: unknown) {
      sent.push(data);
      post.call(this, data);
    });
    fireEvent.keyDown(window, { key: "j" });
    expect(sent).toContainEqual({ active: true });
  });

  it("lets an interaction in any tab bring polling back to 15 s", async () => {
    const { srv } = await tabs(2);
    await advance(190000); // idle; the polling tab's next check is due at 240 s
    const before = versionCalls(srv);
    // The second tab, which is not polling, shares an interaction. (Both
    // hooks share one window here, so a real key press would reach both.)
    FakeChannel.open[1]!.postMessage({ active: true });
    await advance(16000);
    expect(versionCalls(srv)).toBe(before + 1);
  });
});

describe("Web Locks without BroadcastChannel", () => {
  it("lets every tab poll for itself", async () => {
    const srv = makeServer([item("mail-single")]);
    install(srv);
    Object.defineProperty(navigator, "locks", { value: fakeLocks(), configurable: true });
    vi.stubGlobal("BroadcastChannel", undefined);
    renderHook(() => useQueue());
    renderHook(() => useQueue());
    await advance(16000);
    expect(versionCalls(srv)).toBe(2);
  });
});

describe("one poller per browser, slow queue", () => {
  it("keeps polling when its timer fires during a refresh another tab's broadcast started", async () => {
    const srv = makeServer([item("mail-single")]);
    install(srv);
    // Hold every queue fetch after the first two loads for 20 s.
    const real = globalThis.fetch;
    let loads = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith("/queue") && ++loads > 2) await new Promise((r) => setTimeout(r, 20000));
      return real(input, init);
    });
    Object.defineProperty(navigator, "locks", { value: fakeLocks(), configurable: true });
    vi.stubGlobal("BroadcastChannel", FakeChannel);
    renderHook(() => useQueue());
    renderHook(() => useQueue());
    await advance(10);
    await advance(5000);
    // The second tab saw a new version (a focus check, say) and tells the first.
    FakeChannel.open[1]!.postMessage({ version: 5 });
    await advance(30000); // the 15 s timer fires while that fetch is held
    const before = versionCalls(srv);
    await advance(31000);
    expect(versionCalls(srv)).toBeGreaterThan(before);
  });
});
