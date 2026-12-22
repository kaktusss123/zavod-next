import { afterEach, describe, expect, it, vi } from "vitest";
import { sessionAddressKey } from "../../lib/sessionList.js";
import { createAppStores } from "../app.svelte.js";
import {
  formatSnoozeRemaining,
  formatSnoozeUntil,
  formatSnoozeWoken,
  parseCustomSnoozeDuration,
  SnoozeStore,
} from "../snooze.svelte.js";

describe("SnoozeStore bounds, natural date parsing, auto-wake, and undo", () => {
  afterEach(() => {
    vi.useRealTimers();
    window.localStorage.clear();
  });

  it("rejects overflowing custom snooze durations and never throws when formatting", () => {
    const now = Date.UTC(2026, 11, 10, 12, 0, 0);
    expect(parseCustomSnoozeDuration("999999999999w", now)).toBeNull();
    expect(parseCustomSnoozeDuration("100000d", now)).toBeNull();
    expect(parseCustomSnoozeDuration("0m", now)).toBeNull();
    expect(parseCustomSnoozeDuration("15m", now)).toBe(now + 15 * 60 * 1000);
    expect(parseCustomSnoozeDuration("1.5h", now)).toBe(now + 90 * 60 * 1000);
    expect(parseCustomSnoozeDuration("1,5ч", now)).toBe(now + 90 * 60 * 1000);
    expect(parseCustomSnoozeDuration("45м", now)).toBe(now + 45 * 60 * 1000);
    expect(parseCustomSnoozeDuration("3д", now)).toBe(now + 3 * 24 * 60 * 60 * 1000);

    expect(() => formatSnoozeUntil(Number.MAX_VALUE, now)).not.toThrow();
    expect(() => formatSnoozeUntil(1e20, now)).not.toThrow();
  });

  it("parses natural weekdays, tomorrow, bare clocks, and DD.MM dates while rejecting invalid calendar inputs", () => {
    // 2026-12-10 is a Thursday (day = 4) at 12:00 local time.
    const now = new Date(2026, 11, 10, 12, 0, 0, 0).getTime();

    // Bare HH:MM: future today vs past today -> tomorrow
    expect(parseCustomSnoozeDuration("18:30", now)).toBe(
      new Date(2026, 11, 10, 18, 30, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("09:00", now)).toBe(
      new Date(2026, 11, 11, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("24:00", now)).toBeNull();
    expect(parseCustomSnoozeDuration("12:60", now)).toBeNull();

    // tomorrow / tmr / завтра
    expect(parseCustomSnoozeDuration("tomorrow", now)).toBe(
      new Date(2026, 11, 11, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("tmr 14:15", now)).toBe(
      new Date(2026, 11, 11, 14, 15, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("завтра 16:45", now)).toBe(
      new Date(2026, 11, 11, 16, 45, 0, 0).getTime(),
    );

    // Weekdays EN/RU: always at least +1 day (never today!)
    expect(parseCustomSnoozeDuration("fri", now)).toBe(
      new Date(2026, 11, 11, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("пн 10:30", now)).toBe(
      new Date(2026, 11, 14, 10, 30, 0, 0).getTime(),
    );
    // Same weekday (Thursday -> next Thursday, +7 days, even with evening time)
    expect(parseCustomSnoozeDuration("thursday 18:00", now)).toBe(
      new Date(2026, 11, 17, 18, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("чт", now)).toBe(
      new Date(2026, 11, 17, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("вс 11:00", now)).toBe(
      new Date(2026, 11, 13, 11, 0, 0, 0).getTime(),
    );

    // DD.MM [HH:MM]: future date this year, past date next year, leap day, invalid calendar dates
    expect(parseCustomSnoozeDuration("15.12", now)).toBe(
      new Date(2026, 11, 15, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("15.12 13:20", now)).toBe(
      new Date(2026, 11, 15, 13, 20, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("05.01", now)).toBe(
      new Date(2027, 0, 5, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("29.02", now)).toBe(
      new Date(2028, 1, 29, 9, 0, 0, 0).getTime(),
    );
    expect(parseCustomSnoozeDuration("31.02", now)).toBeNull();
    expect(parseCustomSnoozeDuration("30.02 10:00", now)).toBeNull();
    expect(parseCustomSnoozeDuration("31.04", now)).toBeNull();
    expect(parseCustomSnoozeDuration("00.05", now)).toBeNull();
    expect(parseCustomSnoozeDuration("15.13", now)).toBeNull();
  });

  it("formats remaining timed snooze durations across all buckets", () => {
    const now = Date.UTC(2026, 11, 10, 12, 0, 0);
    expect(formatSnoozeRemaining(now + 20_000, now)).toBe("<1 мин");
    expect(formatSnoozeRemaining(now + 45 * 60_000, now)).toBe("45 мин");
    expect(formatSnoozeRemaining(now + 60 * 60_000, now)).toBe("1 ч");
    expect(formatSnoozeRemaining(now + 75 * 60_000, now)).toBe("1 ч 15 мин");
    expect(formatSnoozeRemaining(now + 119 * 60_000, now)).toBe("1 ч 59 мин");
    expect(formatSnoozeRemaining(now + 120 * 60_000, now)).toBe("2 ч");
    expect(formatSnoozeRemaining(now + 5 * 3_600_000, now)).toBe("5 ч");
    expect(formatSnoozeRemaining(now + 48 * 3_600_000, now)).toBe("2 дн");
  });

  it("ignores invalid stored timestamps on reload and expires timed snoozes automatically", () => {
    vi.useFakeTimers();
    const start = new Date(2026, 11, 10, 12, 0, 0).getTime();
    vi.setSystemTime(start);

    window.localStorage.setItem(
      "zavod:snoozed:v1",
      JSON.stringify({
        [sessionAddressKey("n1", "bad")]: { kind: "timed", untilMs: 1e20 },
        [sessionAddressKey("n1", "ok")]: { kind: "timed", untilMs: start + 60_000 },
      }),
    );

    const store = new SnoozeStore();
    expect(store.get("n1", "bad")).toBeNull();
    expect(store.get("n1", "ok")).toEqual({
      kind: "timed",
      untilMs: start + 60_000,
    });

    vi.advanceTimersByTime(61_000);
    expect(store.get("n1", "ok")).toBeNull();
    expect(store.getWokenAt("n1", "ok")).toBe(start + 60_000);
    expect(store.getWokenAt("n1", "bad")).toBeNull();
    expect(store.entries).toEqual({});
    expect(window.localStorage.getItem("zavod:snoozed:v1")).toBe("{}");
    store.destroy();
  });

  it("formats woken reminder timestamps for today, yesterday, earlier dates, and invalid values", () => {
    const now = new Date(2026, 11, 10, 22, 0, 0, 0).getTime();
    const today = new Date(2026, 11, 10, 19, 30, 0, 0).getTime();
    const yesterday = new Date(2026, 11, 9, 19, 30, 0, 0).getTime();
    const older = new Date(2026, 11, 7, 9, 5, 0, 0).getTime();

    expect(formatSnoozeWoken(today, now)).toBe("Напоминание сработало в 19:30");
    expect(formatSnoozeWoken(yesterday, now)).toBe("Напоминание сработало вчера в 19:30");
    expect(formatSnoozeWoken(older, now)).toMatch(/^Напоминание сработало 7 .+ в 09:05$/);
    expect(formatSnoozeWoken(Number.MAX_VALUE, now)).toBe("Напоминание сработало");
  });

  it("persists timer-woken state across reload, promotes past-due snoozes on startup, and clears on acknowledge/archive/re-snooze", () => {
    vi.useFakeTimers();
    const start = new Date(2026, 11, 10, 16, 30, 0, 0).getTime();
    const wakeAt = new Date(2026, 11, 10, 19, 30, 0, 0).getTime();
    vi.setSystemTime(start);

    // Past-due timed snooze loaded on startup promotes immediately to woken
    window.localStorage.setItem(
      "zavod:snoozed:v1",
      JSON.stringify({
        [sessionAddressKey("n1", "missed")]: { kind: "timed", untilMs: start - 5 * 60_000 },
        [sessionAddressKey("n1", "future")]: { kind: "timed", untilMs: wakeAt },
        [sessionAddressKey("n1", "manual")]: { kind: "timed", untilMs: wakeAt },
      }),
    );

    const store = new SnoozeStore();
    let reloaded: SnoozeStore | null = null;
    try {
      expect(store.get("n1", "missed")).toBeNull();
      expect(store.getWokenAt("n1", "missed")).toBe(start - 5 * 60_000);

      // Manual unsnooze does NOT mark woken
      store.unsnooze("n1", "manual", { silent: true });
      expect(store.getWokenAt("n1", "manual")).toBeNull();

      // Advance across 3h timer -> "future" becomes woken and persists across reload
      vi.advanceTimersByTime(3 * 60 * 60 * 1000 + 100);
      expect(store.get("n1", "future")).toBeNull();
      expect(store.getWokenAt("n1", "future")).toBe(wakeAt);
      store.destroy();

      reloaded = new SnoozeStore();
      expect(reloaded.getWokenAt("n1", "future")).toBe(wakeAt);
      expect(reloaded.getWokenAt("n1", "missed")).toBe(start - 5 * 60_000);

      // Re-snooze clears woken, and undo restores the woken timestamp
      reloaded.snoozeTimed("n1", "future", wakeAt + 3_600_000);
      expect(reloaded.getWokenAt("n1", "future")).toBeNull();
      reloaded.undoLast();
      expect(reloaded.get("n1", "future")).toBeNull();
      expect(reloaded.getWokenAt("n1", "future")).toBe(wakeAt);

      // Acknowledging clears woken
      reloaded.clearWoken("n1", "future");
      expect(reloaded.getWokenAt("n1", "future")).toBeNull();

      // Archiving clears both promoted woken entries and unpromoted expired timed snoozes
      const unpromotedExpiredAt = Date.now() + 1_000;
      reloaded.snoozeTimed("n1", "archive-race", unpromotedExpiredAt, { silent: true });
      vi.setSystemTime(unpromotedExpiredAt + 10);
      reloaded.syncAutoWake([
        { nodeId: "n1", id: "missed", status: "idle", archivedAt: "2026-12-10T20:00:00Z" },
        { nodeId: "n1", id: "archive-race", status: "idle", archivedAt: "2026-12-10T20:00:00Z" },
      ]);
      expect(reloaded.getWokenAt("n1", "missed")).toBeNull();
      expect(reloaded.getWokenAt("n1", "archive-race")).toBeNull();
      vi.advanceTimersByTime(100);
      expect(reloaded.getWokenAt("n1", "archive-race")).toBeNull();

      // Undo of a timed snooze after its timestamp has passed still schedules promotion
      const overdueTarget = Date.now() + 2_000;
      reloaded.snoozeTimed("n1", "undo-overdue", overdueTarget, { silent: true });
      reloaded.unsnooze("n1", "undo-overdue");
      vi.setSystemTime(overdueTarget + 500);
      reloaded.undoLast();
      vi.advanceTimersByTime(100);
      expect(reloaded.get("n1", "undo-overdue")).toBeNull();
      expect(reloaded.getWokenAt("n1", "undo-overdue")).toBe(overdueTarget);
      reloaded.clearWoken("n1", "undo-overdue");

      // Window focus & visibilitychange refresh promotes timed snooze after clock jump
      const jumpTarget = Date.now() + 10 * 60_000;
      reloaded.snoozeTimed("n1", "sleep-jump", jumpTarget, { silent: true });
      vi.setSystemTime(jumpTarget + 5_000);
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "hidden",
      });
      document.dispatchEvent(new Event("visibilitychange"));
      expect(Object.hasOwn(reloaded.wokenEntries, sessionAddressKey("n1", "sleep-jump"))).toBe(
        false,
      );
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "visible",
      });
      document.dispatchEvent(new Event("visibilitychange"));
      expect(reloaded.get("n1", "sleep-jump")).toBeNull();
      expect(reloaded.getWokenAt("n1", "sleep-jump")).toBe(jumpTarget);

      // clearForNodeSessions clears woken entries too
      reloaded.clearForNodeSessions("n1", ["sleep-jump"]);
      expect(reloaded.getWokenAt("n1", "sleep-jump")).toBeNull();
    } finally {
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "visible",
      });
      store.destroy();
      reloaded?.destroy();
    }
  });

  it("ignores corrupt or array-shaped woken storage without poisoning wokenEntries", () => {
    window.localStorage.setItem("zavod:snooze-woken:v1", "[123456]");
    const store = new SnoozeStore();
    try {
      expect(store.wokenEntries).toEqual({});
    } finally {
      store.destroy();
    }
  });

  it("auto-wakes snoozed sessions only on real transitions into waiting_input or error and skips archived ones", () => {
    const store = new SnoozeStore();
    const until = Date.now() + 3_600_000;
    store.snoozeTimed("n1", "settled-waiting", until, { silent: true });
    store.snoozeTimed("n1", "live-run", until, { silent: true });
    store.snoozeForever("n1", "forever-run", { silent: true });
    store.snoozeTimed("n1", "archived-run", until, { silent: true });

    // First observation records baseline without waking already-settled sessions
    expect(
      store.syncAutoWake([
        { nodeId: "n1", id: "settled-waiting", status: "waiting_input" },
        { nodeId: "n1", id: "live-run", status: "running" },
        { nodeId: "n1", id: "forever-run", status: "running" },
        { nodeId: "n1", id: "archived-run", status: "running", archivedAt: "2026-12-10T10:00:00Z" },
      ]),
    ).toEqual([]);
    expect(store.get("n1", "settled-waiting")).not.toBeNull();

    // Transition into waiting_input / error wakes live & forever, ignores already-waiting and archived
    const woken = store.syncAutoWake([
      { nodeId: "n1", id: "settled-waiting", status: "waiting_input" },
      { nodeId: "n1", id: "live-run", status: "waiting_input" },
      { nodeId: "n1", id: "forever-run", status: "error" },
      { nodeId: "n1", id: "archived-run", status: "error", archivedAt: "2026-12-10T10:00:00Z" },
    ]);
    expect(woken).toEqual([
      sessionAddressKey("n1", "live-run"),
      sessionAddressKey("n1", "forever-run"),
    ]);
    expect(store.get("n1", "settled-waiting")).not.toBeNull();
    expect(store.get("n1", "live-run")).toBeNull();
    expect(store.get("n1", "forever-run")).toBeNull();
    expect(store.getWokenAt("n1", "live-run")).toBeNull();
    expect(store.getWokenAt("n1", "forever-run")).toBeNull();
    expect(store.get("n1", "archived-run")).not.toBeNull();
    expect(store.undoToast).toBeNull();
    store.destroy();
  });

  it("tracks 6500ms undo toast for snooze/unsnooze and restores exact prior state", () => {
    vi.useFakeTimers();
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    vi.setSystemTime(now);

    const store = new SnoozeStore();
    const until = now + 2 * 3_600_000;

    store.snoozeTimed("n1", "s1", until);
    expect(store.undoToast?.durationMs).toBe(6500);
    expect(store.undoToast?.message).toMatch(/^До /);
    store.undoLast();
    expect(store.get("n1", "s1")).toBeNull();
    expect(store.undoToast).toBeNull();

    // Timed -> forever -> undo restores exact timed timestamp
    store.snoozeTimed("n1", "s1", until);
    store.snoozeForever("n1", "s1");
    expect(store.undoToast?.message).toBe("Без срока");
    store.undoLast();
    expect(store.get("n1", "s1")).toEqual({ kind: "timed", untilMs: until });

    // Timed -> unsnooze -> undo restores exact timed timestamp
    store.unsnooze("n1", "s1");
    expect(store.undoToast?.message).toBe("Возвращена");
    store.undoLast();
    expect(store.get("n1", "s1")).toEqual({ kind: "timed", untilMs: until });

    // Auto-dismisses after 6500ms when not paused
    store.snoozeForever("n1", "s1");
    vi.advanceTimersByTime(6600);
    expect(store.undoToast).toBeNull();
    store.destroy();
  });

  it("persists snooze mutations to the server, serializes rapid ops, reconciles newer deltas during in-flight, rolls back safely, and keeps legacy peers in localStorage", async () => {
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    const sentOps: Array<{ sessionId: string; mode: string }> = [];
    let resolveFirst: (() => void) | null = null;
    let resolveSecond: (() => void) | null = null;
    let resolveDeleteTarget: (() => void) | null = null;

    const persistSnooze = vi.fn().mockImplementation(
      (_nodeId: string, sessionId: string, patch: { mode: string }) => {
        sentOps.push({ sessionId, mode: patch.mode });
        if (sessionId === "s-fail") {
          return Promise.reject(new Error("offline"));
        }
        if (sessionId === "s-inflight") {
          return new Promise<{ seq: number; nodeEpoch: string }>((resolve) => {
            resolveFirst = () => resolve({ seq: 20, nodeEpoch: "ep-1" });
          });
        }
        if (sessionId === "s-serial" && patch.mode === "forever") {
          return new Promise<{ seq: number; nodeEpoch: string }>((resolve) => {
            resolveSecond = () => resolve({ seq: 30, nodeEpoch: "ep-1" });
          });
        }
        if (sessionId === "s-del") {
          return new Promise<never>((_resolve, reject) => {
            resolveDeleteTarget = () => reject(new Error("404 not found"));
          });
        }
        return Promise.resolve({ seq: 31, nodeEpoch: "ep-1" });
      },
    );

    const store = new SnoozeStore({
      supportsServerSnooze: (nodeId) => nodeId !== "old-peer",
      persistSnooze,
    });
    const futureIso = new Date(now + 3_600_000).toISOString();

    // 1. Server snapshot syncs timed & forever snoozes across devices.
    store.syncNodeSnapshot(
      "n1",
      "ep-1",
      5,
      [
        { nodeId: "n1", id: "s-timed", status: "idle", snoozedUntil: futureIso },
        { nodeId: "n1", id: "s-forever", status: "idle", snoozeIndefinite: true },
        { nodeId: "n1", id: "s-del", status: "idle", snoozeIndefinite: true },
      ],
      now,
    );
    expect(store.get("n1", "s-timed", now)).toEqual({
      kind: "timed",
      untilMs: Date.parse(futureIso),
    });
    expect(store.get("n1", "s-forever", now)).toEqual({ kind: "forever" });

    // 2. Newer WS delta (seq=21) arriving while seq=20 HTTP PATCH is in flight is NOT dropped:
    // once seq=20 resolves, store immediately reconciles to seq=21 (unsnoozed).
    store.snoozeForever("n1", "s-inflight");
    store.syncNodeDelta("n1", "ep-1", 21, [{ nodeId: "n1", id: "s-inflight", status: "idle" }], [], now);
    expect(store.get("n1", "s-inflight", now)).toEqual({ kind: "forever" });
    resolveFirst!();
    await vi.waitFor(() => {
      expect(store.get("n1", "s-inflight", now)).toBeNull();
    });

    // 3. Rapid snoozeForever -> undoLast serializes requests in exact order (forever, then none).
    store.snoozeForever("n1", "s-serial");
    store.undoLast();
    expect(sentOps.filter((o) => o.sessionId === "s-serial")).toEqual([
      { sessionId: "s-serial", mode: "forever" },
    ]);
    resolveSecond!();
    await vi.waitFor(() => {
      expect(sentOps.filter((o) => o.sessionId === "s-serial")).toEqual([
        { sessionId: "s-serial", mode: "forever" },
        { sessionId: "s-serial", mode: "none" },
      ]);
    });
    expect(store.get("n1", "s-serial", now)).toBeNull();

    // 4. Deleting a session while unsnooze is in-flight never resurrects it on 404 rollback.
    store.unsnooze("n1", "s-del");
    store.syncNodeDelta("n1", "ep-1", 22, [], ["s-del"], now);
    resolveDeleteTarget!();
    await Promise.resolve();
    await Promise.resolve();
    expect(store.get("n1", "s-del", now)).toBeNull();

    // 5. Server rejection rolls back optimistic snooze, clears toast, and exposes errorNotice.
    store.snoozeForever("n1", "s-fail");
    expect(store.get("n1", "s-fail", now)).toEqual({ kind: "forever" });
    await vi.waitFor(() => {
      expect(store.get("n1", "s-fail", now)).toBeNull();
    });
    expect(store.undoToast).toBeNull();
    expect(store.errorNotice).toContain("Не удалось сохранить");

    // 6. Legacy peer (supportsServerSnooze=false) skips RPC and persists to localStorage.
    store.snoozeForever("old-peer", "s-legacy");
    expect(persistSnooze).not.toHaveBeenCalledWith("old-peer", expect.anything(), expect.anything());
    expect(store.get("old-peer", "s-legacy", now)).toEqual({ kind: "forever" });
    const rawSaved = window.localStorage.getItem("zavod:snoozed:v1") ?? "";
    expect(rawSaved).toContain("old-peer");
    expect(rawSaved).not.toContain("s-timed");

    store.destroy();
  });

  it("reconciles cross-epoch snapshot during in-flight patch and preserves legacy localStorage entries while node catalog is unknown", async () => {
    vi.useFakeTimers();
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    vi.setSystemTime(now);

    // Pre-populate localStorage with a legacy peer forever snooze and an expiring timed snooze.
    const legacyKey = "legacy-node\u0000s-forever";
    const expiringKey = "modern-node\u0000s-expiring";
    window.localStorage.setItem(
      "zavod:snoozed:v1",
      JSON.stringify({
        [legacyKey]: { kind: "forever" },
        [expiringKey]: { kind: "timed", untilMs: now + 100 },
      }),
    );

    const catalogSupport: Record<string, boolean | undefined> = {
      "legacy-node": undefined,
      "modern-node": undefined,
    };
    let resolveEpochPatch: (() => void) | null = null;
    const store = new SnoozeStore({
      supportsServerSnooze: (nodeId) => catalogSupport[nodeId],
      persistSnooze: () =>
        new Promise((resolve) => {
          resolveEpochPatch = () => resolve({ seq: 10, nodeEpoch: "ep-1" });
        }),
    });

    // Expiry timer fires BEFORE catalog loads -> must preserve legacy-node entry in localStorage.
    vi.advanceTimersByTime(200);
    const savedBeforeCatalog = JSON.parse(window.localStorage.getItem("zavod:snoozed:v1") ?? "{}") as Record<string, unknown>;
    expect(savedBeforeCatalog[legacyKey]).toEqual({ kind: "forever" });

    // Confirm modern-node as server-backed and test cross-epoch snapshot during in-flight PATCH.
    catalogSupport["modern-node"] = true;
    catalogSupport["legacy-node"] = false;
    store.syncNodeSnapshot("modern-node", "ep-1", 5, [{ nodeId: "modern-node", id: "s-ep", status: "idle" }], now + 200);
    store.snoozeForever("modern-node", "s-ep");
    // Node restarts (ep-2) with session unsnoozed before ep-1 HTTP PATCH resolves.
    store.syncNodeSnapshot("modern-node", "ep-2", 1, [{ nodeId: "modern-node", id: "s-ep", status: "idle" }], now + 200);
    resolveEpochPatch!();
    await Promise.resolve();
    await Promise.resolve();
    expect(store.get("modern-node", "s-ep", now + 200)).toBeNull();

    store.destroy();
  });

  it("reconciles server snoozes and keeps subsequent shell.delta working when WS shell.snapshot arrives before GET /api/nodes", async () => {
    const now = Date.now();
    const futureIso = new Date(now + 3_600_000).toISOString();
    class FakeWS {
      static readonly OPEN = 1;
      static latest: FakeWS | null = null;
      readyState = 1;
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onerror: (() => void) | null = null;
      onclose: (() => void) | null = null;
      send = vi.fn();
      close = vi.fn();
      constructor() {
        FakeWS.latest = this;
      }
    }

    const mockApi = {
      listNodes: vi.fn().mockResolvedValue({
        localNodeId: "local",
        nodes: [
          {
            nodeId: "local",
            name: "Local",
            role: "hub",
            state: "online",
            nodeEpoch: "ep-1",
            supportsServerSnooze: true,
            capabilities: [],
          },
        ],
      }),
      patchSession: vi.fn(),
    } as unknown as import("../../lib/api.js").ZavodApi;

    const app = createAppStores({
      api: mockApi,
      wsOptions: { WebSocketImpl: FakeWS as unknown as typeof WebSocket },
      preferencesStorage: null,
      firstSendStorage: null,
    });
    app.ws.connect();
    expect(FakeWS.latest).not.toBeNull();

    // 1. WS shell.snapshot arrives BEFORE GET /api/nodes resolves -> must hydrate
    // server snooze immediately without polluting localStorage.
    FakeWS.latest!.onmessage?.({
      data: JSON.stringify({
        type: "shell.snapshot",
        nodeId: "local",
        nodeEpoch: "ep-1",
        seq: 10,
        items: [
          {
            id: "sess-a",
            nodeId: "local",
            title: "Task A",
            harness: "pi",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            snoozedUntil: futureIso,
            createdAt: new Date(now).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      }),
    });
    expect(app.snooze.get("local", "sess-a", now)).toEqual({
      kind: "timed",
      untilMs: Date.parse(futureIso),
    });
    expect(window.localStorage.getItem("zavod:snoozed:v1")).toBeNull();

    // 2. GET /api/nodes resolves with supportsServerSnooze: true -> keeps snooze cleanly.
    await app.shell.loadNodes();
    expect(app.snooze.get("local", "sess-a", now)).toEqual({
      kind: "timed",
      untilMs: Date.parse(futureIso),
    });

    // 3. Subsequent live shell.delta clearing snooze (server wake) must apply cleanly.
    FakeWS.latest!.onmessage?.({
      data: JSON.stringify({
        type: "shell.delta",
        nodeId: "local",
        nodeEpoch: "ep-1",
        seq: 11,
        upserts: [
          {
            id: "sess-a",
            nodeId: "local",
            title: "Task A",
            harness: "pi",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            createdAt: new Date(now).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
        removedIds: [],
      }),
    });
    expect(app.snooze.get("local", "sess-a", now)).toBeNull();
    app.destroy();
  });

  it("defers snooze clicks made while node capability catalog is loading and flushes once server support is confirmed", async () => {
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    let support: boolean | undefined = undefined;
    const sentOps: Array<{ sessionId: string; mode: string }> = [];

    const store = new SnoozeStore({
      supportsServerSnooze: () => support,
      persistSnooze: async (_nodeId, sessionId, patch) => {
        sentOps.push({ sessionId, mode: patch.mode });
        return { seq: 15, nodeEpoch: "ep-1" };
      },
    });

    // User clicks snooze while catalog is still loading (support === undefined)
    store.snoozeForever("local", "sess-1");
    expect(store.get("local", "sess-1", now)).toEqual({ kind: "forever" });
    expect(sentOps).toEqual([]);

    // Catalog resolves with supportsServerSnooze: true and shell snapshot reconciles
    support = true;
    store.syncNodeSnapshot("local", "ep-1", 10, [{ id: "sess-1", nodeId: "local", status: "idle" }], now);
    await Promise.resolve();
    await Promise.resolve();

    // Local optimistic snooze was NOT overwritten by stale snapshot, and mutation flushed to server
    expect(store.get("local", "sess-1", now)).toEqual({ kind: "forever" });
    expect(sentOps).toEqual([{ sessionId: "sess-1", mode: "forever" }]);
    store.destroy();
  });

  it("restores a missed server reminder on cold start and acknowledges its exact deadline", async () => {
    const persistSnooze = vi.fn(async () => ({ seq: 3, nodeEpoch: "ep" }));
    const store = new SnoozeStore({ persistSnooze });
    const until = "2026-12-22T06:00:00.000Z";
    const now = Date.parse("2026-12-22T07:07:41Z");
    const session = { id: "s", nodeId: "n", status: "idle", snoozeWokenAt: until };
    try {
      store.syncNodeSnapshot("n", "ep", 2, [session], now);
      expect(store.get("n", "s", now)).toBeNull();
      expect(store.getWokenAt("n", "s", now)).toBe(Date.parse(until));
      store.clearWoken("n", "s");
      expect(persistSnooze).toHaveBeenCalledWith("n", "s", { mode: "ack", until });
      await Promise.resolve();
      store.syncNodeSnapshot("n", "ep", 2, [session], now);
      expect(store.getWokenAt("n", "s", now)).toBeNull();
      store.syncNodeDelta("n", "ep", 3, [{ ...session, snoozeWokenAt: null }], [], now);
      expect(store.getWokenAt("n", "s", now)).toBeNull();
    } finally {
      store.destroy();
    }
  });

  it("reconciles a remote acknowledgement and rolls back a failed local acknowledgement", async () => {
    const persistSnooze = vi.fn(async () => { throw new Error("offline"); });
    const store = new SnoozeStore({ persistSnooze });
    const until = new Date(Date.now() - 1000).toISOString();
    const session = { id: "s", nodeId: "n", status: "idle" };
    try {
      store.syncNodeSnapshot("n", "ep", 1, [session]);
      store.syncNodeDelta("n", "ep", 2, [{ ...session, snoozeWokenAt: until }], []);
      expect(store.getWokenAt("n", "s")).toBe(Date.parse(until));
      expect(window.localStorage.getItem("zavod:snooze-woken:v1")).not.toContain(String(Date.parse(until)));
      store.clearWoken("n", "s");
      await vi.waitFor(() => expect(store.errorNotice).toBeTruthy());
      expect(store.getWokenAt("n", "s")).toBe(Date.parse(until));
      store.syncNodeDelta("n", "ep", 3, [session], []);
      expect(store.getWokenAt("n", "s")).toBeNull();
      store.syncNodeDelta("n", "ep", 4, [{ ...session, snoozeWokenAt: until }], []);
      store.syncNodeSnapshot("n", "new-ep", 1, [session]);
      expect(store.getWokenAt("n", "s")).toBeNull();
    } finally {
      store.destroy();
    }
  });

  it("drops a local timer after missing both the server wake and its acknowledgement", () => {
    vi.useFakeTimers();
    const options = { persistSnooze: async () => ({ seq: 4, nodeEpoch: "ep" }) };
    const until = new Date(Date.now() + 1000).toISOString();
    const session = { id: "s", nodeId: "n", status: "idle", snoozeWakeSupported: true };
    const store = new SnoozeStore(options);
    try {
      store.syncNodeSnapshot("n", "ep", 1, [{ ...session, snoozedUntil: until }]);
      vi.advanceTimersByTime(1100);
      expect(store.getWokenAt("n", "s")).toBe(Date.parse(until));
      store.syncNodeSnapshot("n", "ep", 3, [session]);
      expect(store.getWokenAt("n", "s")).toBeNull();
    } finally {
      store.destroy();
    }
    const reloaded = new SnoozeStore(options);
    try {
      expect(reloaded.getWokenAt("n", "s")).toBeNull();
    } finally {
      reloaded.destroy();
    }
  });

  it.each(["before", "after"])("acknowledges local expiry when the timed snapshot replays %s dismissal", async (order) => {
    vi.useFakeTimers();
    const persistSnooze = vi.fn(async () => ({ seq: 3, nodeEpoch: "ep" }));
    const store = new SnoozeStore({ persistSnooze });
    const until = new Date(Date.now() + 1000).toISOString();
    const session = { id: "s", nodeId: "n", status: "idle", snoozeWakeSupported: true };
    try {
      store.syncNodeSnapshot("n", "ep", 1, [{ ...session, snoozedUntil: until }]);
      vi.advanceTimersByTime(1100);
      const replay = () => store.syncNodeSnapshot("n", "ep", 1, [{ ...session, snoozedUntil: until }]);
      if (order === "before") replay();
      expect(store.getWokenAt("n", "s")).toBe(Date.parse(until));
      store.clearWoken("n", "s");
      if (order === "after") replay();
      expect(persistSnooze).not.toHaveBeenCalled();
      store.syncNodeDelta("n", "ep", 2, [{ ...session, snoozeWokenAt: until }], []);
      await Promise.resolve();
      expect(persistSnooze).toHaveBeenCalledExactlyOnceWith("n", "s", { mode: "ack", until });
      expect(store.getWokenAt("n", "s")).toBeNull();
    } finally {
      store.destroy();
    }
  });

  it("preserves woken highlight when server snapshot or delta clears an expired timed snooze before local timer", () => {
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    const untilMs = now + 60_000;
    const store = new SnoozeStore({
      supportsServerSnooze: () => true,
      persistSnooze: async () => ({ seq: 1, nodeEpoch: "ep-1" }),
    });

    // 1. Delta clears expired timed snooze -> wokenEntries must record untilMs
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [
        {
          id: "sess-delta",
          nodeId: "local",
          status: "idle",
          snoozedUntil: new Date(untilMs).toISOString(),
        },
        {
          id: "sess-snap",
          nodeId: "local",
          status: "idle",
          snoozedUntil: new Date(untilMs).toISOString(),
        },
      ],
      now,
    );
    expect(store.get("local", "sess-delta", now)).toEqual({ kind: "timed", untilMs });

    store.syncNodeDelta(
      "local",
      "ep-1",
      11,
      [{ id: "sess-delta", nodeId: "local", status: "idle" }],
      [],
      untilMs + 1000,
    );
    expect(store.get("local", "sess-delta", untilMs + 1000)).toBeNull();
    expect(store.getWokenAt("local", "sess-delta", untilMs + 1000)).toBe(untilMs);

    // 2. Snapshot clears expired timed snooze -> wokenEntries must record untilMs
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      12,
      [
        { id: "sess-delta", nodeId: "local", status: "idle" },
        { id: "sess-snap", nodeId: "local", status: "idle" },
      ],
      untilMs + 1000,
    );
    expect(store.get("local", "sess-snap", untilMs + 1000)).toBeNull();
    expect(store.getWokenAt("local", "sess-snap", untilMs + 1000)).toBe(untilMs);

    // 3. After clearWoken, reconnecting with a snapshot that still carries an expired snoozedUntil
    // must NOT recreate the dismissed woken highlight.
    store.clearWoken("local", "sess-snap");
    expect(store.getWokenAt("local", "sess-snap", untilMs + 2000)).toBeNull();
    store.syncNodeSnapshot(
      "local",
      "ep-2",
      1,
      [
        {
          id: "sess-snap",
          nodeId: "local",
          status: "idle",
          snoozedUntil: new Date(untilMs).toISOString(),
        },
      ],
      untilMs + 2000,
    );
    expect(store.getWokenAt("local", "sess-snap", untilMs + 2000)).toBeNull();
    store.destroy();
  });

  it("clearWoken does not write server-backed snooze entries into localStorage", () => {
    const now = Date.now();
    const expiredMs = now - 5_000;
    const futureMs = now + 3_600_000;
    localStorage.clear();

    const store = new SnoozeStore({
      supportsServerSnooze: (nodeId) => nodeId === "server-node",
      persistSnooze: async () => ({ seq: 1, nodeEpoch: "ep-1" }),
    });
    store.syncNodeSnapshot(
      "server-node",
      "ep-1",
      1,
      [
        {
          id: "sess-active",
          nodeId: "server-node",
          status: "idle",
          snoozedUntil: new Date(futureMs).toISOString(),
        },
      ],
      now,
    );
    // Simulate an expired entry in memory before promoteExpired runs, plus another active server entry
    store.snoozeTimed("server-node", "sess-expired", expiredMs, { silent: true });
    localStorage.removeItem("zavod.snoozed.v1");

    store.clearWoken("server-node", "sess-expired");
    const raw = localStorage.getItem("zavod.snoozed.v1");
    expect(raw ? JSON.parse(raw) : {}).toEqual({});
    store.destroy();
  });

  it("migrates existing localStorage snoozes to server on first snapshot and preserves backup on failure", async () => {
    const now = Date.now();
    const untilMs = now + 3_600_000;
    localStorage.clear();
    localStorage.setItem(
      "zavod:snoozed:v1",
      JSON.stringify({
        "local\u0000sess-timed": { kind: "timed", untilMs },
        "local\u0000sess-forever": { kind: "forever" },
      }),
    );

    const persisted: Array<{ sessionId: string; mode: string }> = [];
    const store = new SnoozeStore({
      supportsServerSnooze: () => true,
      persistSnooze: async (_nodeId, sessionId, patch) => {
        persisted.push({ sessionId, mode: patch.mode });
        if (sessionId === "sess-forever") {
          throw new Error("transient network error");
        }
        return { seq: 11, nodeEpoch: "ep-1" };
      },
    });

    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [
        { id: "sess-timed", nodeId: "local", status: "idle" },
        { id: "sess-forever", nodeId: "local", status: "idle" },
      ],
      now,
    );
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();

    expect(persisted).toEqual(
      expect.arrayContaining([
        { sessionId: "sess-timed", mode: "timed" },
        { sessionId: "sess-forever", mode: "forever" },
      ]),
    );
    // Confirmed timed snooze stays active and is removed from localStorage;
    // failed forever snooze remains backed up in localStorage even after an unrelated
    // shell.delta and another session's snooze write.
    expect(store.get("local", "sess-timed", now)).toEqual({ kind: "timed", untilMs });
    store.syncNodeDelta(
      "local",
      "ep-1",
      12,
      [{ id: "sess-forever", nodeId: "local", status: "running" }],
      [],
      now + 1000,
    );
    store.snoozeForever("local", "sess-other", { silent: true });
    const storedAfter = JSON.parse(localStorage.getItem("zavod:snoozed:v1") ?? "{}");
    expect(storedAfter["local\u0000sess-timed"]).toBeUndefined();
    expect(storedAfter["local\u0000sess-forever"]).toEqual({ kind: "forever" });
    store.destroy();
  });

  it("clears matching localStorage bootstrap entry immediately on snapshot so unsnooze on another device does not resurrect it", () => {
    const now = Date.now();
    localStorage.clear();
    localStorage.setItem(
      "zavod:snoozed:v1",
      JSON.stringify({
        "local\u0000sess-same": { kind: "forever" },
      }),
    );
    const store = new SnoozeStore({
      supportsServerSnooze: () => true,
      persistSnooze: async () => ({ seq: 1, nodeEpoch: "ep-1" }),
    });
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [{ id: "sess-same", nodeId: "local", status: "idle", snoozeIndefinite: true }],
      now,
    );
    const storedAfter = JSON.parse(localStorage.getItem("zavod:snoozed:v1") ?? "{}");
    expect(storedAfter["local\u0000sess-same"]).toBeUndefined();
    store.destroy();
  });

  it("wakes legacy local snooze silently on accepted user activity without patching server-backed nodes", () => {
    const persistSnooze = vi.fn(async () => ({ seq: 1, nodeEpoch: "ep-1" }));
    const store = new SnoozeStore({
      supportsServerSnooze: (nodeId) => nodeId === "server-node",
      persistSnooze,
    });
    store.snoozeForever("legacy-node", "sess-legacy", { silent: true });
    store.snoozeForever("server-node", "sess-server", { silent: true });
    persistSnooze.mockClear();

    // Legacy node: cleared locally without undo toast or server PATCH
    store.wakeOnAcceptedActivity("legacy-node", "sess-legacy");
    expect(store.get("legacy-node", "sess-legacy")).toBeNull();
    expect(store.undoToast).toBeNull();
    expect(persistSnooze).not.toHaveBeenCalled();

    // Server-backed node: waits for authoritative server delta, no redundant PATCH
    store.wakeOnAcceptedActivity("server-node", "sess-server");
    expect(store.get("server-node", "sess-server")).toEqual({ kind: "forever" });
    expect(persistSnooze).not.toHaveBeenCalled();

    store.destroy();
  });

  it("hydrates server snoozes from snapshot and delta while catalog is pending without polluting localStorage or wiping legacy bootstrap entries", async () => {
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    const futureIso = new Date(now + 3_600_000).toISOString();
    window.localStorage.setItem(
      "zavod:snoozed:v1",
      JSON.stringify({
        [sessionAddressKey("legacy", "s-legacy")]: { kind: "forever" },
        [sessionAddressKey("local", "s-bootstrap")]: { kind: "forever" },
      }),
    );

    const supportByNode: Record<string, boolean | undefined> = {
      local: undefined,
      legacy: undefined,
    };
    const sentOps: Array<{ nodeId: string; sessionId: string; mode: string }> = [];
    const store = new SnoozeStore({
      supportsServerSnooze: (nodeId) => supportByNode[nodeId],
      persistSnooze: async (nodeId, sessionId, patch) => {
        sentOps.push({ nodeId, sessionId, mode: patch.mode });
        return { seq: 15, nodeEpoch: "ep-1" };
      },
    });

    // Provisional snapshot hydrates server-emitted entries immediately while preserving unconfirmed bootstrap entries.
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [
        { nodeId: "local", id: "s-forever", status: "idle", snoozeIndefinite: true },
        { nodeId: "local", id: "s-timed", status: "idle", snoozedUntil: futureIso },
        { nodeId: "local", id: "s-bootstrap", status: "idle" },
      ],
      now,
    );
    store.syncNodeSnapshot("legacy", "ep-1", 5, [{ nodeId: "legacy", id: "s-legacy", status: "idle" }], now);

    expect(store.get("local", "s-forever", now)).toEqual({ kind: "forever" });
    expect(store.get("local", "s-timed", now)).toEqual({ kind: "timed", untilMs: Date.parse(futureIso) });
    expect(store.get("local", "s-bootstrap", now)).toEqual({ kind: "forever" });
    expect(store.get("legacy", "s-legacy", now)).toEqual({ kind: "forever" });
    expect(sentOps).toEqual([]);

    // Provisional delta wakes and deletes server-sourced entries immediately without touching bootstrap entries.
    store.syncNodeDelta(
      "local",
      "ep-1",
      11,
      [
        { nodeId: "local", id: "s-forever", status: "waiting_input" },
        { nodeId: "local", id: "s-bootstrap", status: "running" },
      ],
      ["s-timed"],
      now + 1_000,
    );
    expect(store.get("local", "s-forever", now + 1_000)).toBeNull();
    expect(store.get("local", "s-timed", now + 1_000)).toBeNull();
    expect(store.get("local", "s-bootstrap", now + 1_000)).toEqual({ kind: "forever" });

    // Even when a local write triggers saveLocalOnlyEntries while catalog is pending,
    // server-sourced entries are never leaked into localStorage.
    store.syncNodeDelta(
      "local",
      "ep-1",
      12,
      [{ nodeId: "local", id: "s-server-live", status: "idle", snoozeIndefinite: true }],
      [],
      now + 2_000,
    );
    store.snoozeForever("legacy", "s-legacy-new", { silent: true });
    const storedPending = JSON.parse(window.localStorage.getItem("zavod:snoozed:v1") ?? "{}") as Record<
      string,
      unknown
    >;
    expect(storedPending[sessionAddressKey("local", "s-server-live")]).toBeUndefined();
    expect(storedPending[sessionAddressKey("legacy", "s-legacy")]).toEqual({ kind: "forever" });
    expect(storedPending[sessionAddressKey("legacy", "s-legacy-new")]).toEqual({ kind: "forever" });
    expect(storedPending[sessionAddressKey("local", "s-bootstrap")]).toEqual({ kind: "forever" });

    // Confirm catalog: legacy stays local, server-backed migrates bootstrap entry cleanly.
    supportByNode.legacy = false;
    supportByNode.local = true;
    store.dropDeferredMutationsForLegacyNode("legacy");
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      12,
      [
        { nodeId: "local", id: "s-forever", status: "waiting_input" },
        { nodeId: "local", id: "s-bootstrap", status: "running" },
        { nodeId: "local", id: "s-server-live", status: "idle", snoozeIndefinite: true },
      ],
      now + 2_000,
    );
    await vi.waitFor(() => {
      expect(sentOps).toEqual([{ nodeId: "local", sessionId: "s-bootstrap", mode: "forever" }]);
      const storedConfirmed = JSON.parse(window.localStorage.getItem("zavod:snoozed:v1") ?? "{}") as Record<
        string,
        unknown
      >;
      expect(storedConfirmed[sessionAddressKey("local", "s-bootstrap")]).toBeUndefined();
      expect(storedConfirmed[sessionAddressKey("local", "s-server-live")]).toBeUndefined();
      expect(storedConfirmed[sessionAddressKey("legacy", "s-legacy")]).toEqual({ kind: "forever" });
    });
    expect(store.get("legacy", "s-legacy", now + 2_000)).toEqual({ kind: "forever" });
    expect(store.get("local", "s-server-live", now + 2_000)).toEqual({ kind: "forever" });
    store.destroy();
  });

  it("defers unsnooze of a provisionally hydrated server snooze until catalog confirms and flushes PATCH", async () => {
    const now = new Date(2026, 11, 10, 12, 0, 0).getTime();
    let support: boolean | undefined = undefined;
    const sentOps: Array<{ sessionId: string; mode: string }> = [];
    const store = new SnoozeStore({
      supportsServerSnooze: () => support,
      persistSnooze: async (_nodeId, sessionId, patch) => {
        sentOps.push({ sessionId, mode: patch.mode });
        return { seq: 11, nodeEpoch: "ep-1" };
      },
    });

    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [{ nodeId: "local", id: "s-1", status: "idle", snoozeIndefinite: true }],
      now,
    );
    expect(store.get("local", "s-1", now)).toEqual({ kind: "forever" });

    store.unsnooze("local", "s-1", { silent: true });
    expect(store.get("local", "s-1", now)).toBeNull();
    expect(sentOps).toEqual([]);

    support = true;
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [{ nodeId: "local", id: "s-1", status: "idle", snoozeIndefinite: true }],
      now,
    );
    await vi.waitFor(() => {
      expect(sentOps).toEqual([{ sessionId: "s-1", mode: "none" }]);
    });
    expect(store.get("local", "s-1", now)).toBeNull();
    store.destroy();
  });

  it("hydrates snoozes immediately when an offline peer returns via shell.snapshot and skips unsynced shell.delta", async () => {
    const now = Date.now();
    class FakeWS {
      static readonly OPEN = 1;
      static latest: FakeWS | null = null;
      readyState = 1;
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onerror: (() => void) | null = null;
      onclose: (() => void) | null = null;
      send = vi.fn();
      close = vi.fn();
      constructor() {
        FakeWS.latest = this;
      }
    }

    const pendingCatalogs: Array<(res: import("../../gen/client.js").Schemas["ListNodesResponse"]) => void> = [];
    const mockApi = {
      listNodes: vi.fn(
        () =>
          new Promise<import("../../gen/client.js").Schemas["ListNodesResponse"]>((resolve) => {
            pendingCatalogs.push(resolve);
          }),
      ),
      patchSession: vi.fn(),
    } as unknown as import("../../lib/api.js").ZavodApi;

    const app = createAppStores({
      api: mockApi,
      wsOptions: { WebSocketImpl: FakeWS as unknown as typeof WebSocket },
      preferencesStorage: null,
      firstSendStorage: null,
    });
    app.ws.connect();

    // 1. Initial GET /api/nodes arrives after Hub restart while peer-1 is still offline (no supportsServerSnooze/nodeEpoch).
    const initialLoad = app.shell.loadNodes();
    pendingCatalogs.shift()!({
      localNodeId: "hub",
      nodes: [
        {
          nodeId: "hub",
          name: "Hub",
          role: "hub",
          state: "online",
          nodeEpoch: "hub-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
        {
          nodeId: "peer-1",
          name: "Peer 1",
          role: "node",
          state: "offline",
          capabilities: [],
        },
      ],
    });
    await initialLoad;
    expect(app.shell.isNodeCatalogConfirmed("peer-1")).toBe(true);

    // 2. Peer reconnects and sends shell.snapshot directly (before next GET /api/nodes resolves).
    FakeWS.latest!.onmessage?.({
      data: JSON.stringify({
        type: "shell.snapshot",
        nodeId: "peer-1",
        nodeEpoch: "peer-e1",
        seq: 10,
        items: [
          {
            id: "sess-peer",
            nodeId: "peer-1",
            title: "Peer task",
            harness: "codex",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            snoozeIndefinite: true,
            createdAt: new Date(now).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      }),
    });

    // Snooze must be visible immediately while catalog refresh for peer-1 is still in flight.
    expect(app.shell.isNodeAwaitingCatalog("peer-1")).toBe(true);
    expect(pendingCatalogs).toHaveLength(1);
    expect(app.snooze.get("peer-1", "sess-peer", now)).toEqual({ kind: "forever" });
    expect(window.localStorage.getItem("zavod:snoozed:v1")).toBeNull();

    // 3. Online catalog resolves -> peer-1 is confirmed server-backed and snooze stays active.
    pendingCatalogs.shift()!({
      localNodeId: "hub",
      nodes: [
        {
          nodeId: "hub",
          name: "Hub",
          role: "hub",
          state: "online",
          nodeEpoch: "hub-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
        {
          nodeId: "peer-1",
          name: "Peer 1",
          role: "node",
          state: "online",
          nodeEpoch: "peer-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
      ],
    });
    await vi.waitFor(() => expect(app.shell.isNodeCatalogConfirmed("peer-1")).toBe(true));
    expect(app.snooze.get("peer-1", "sess-peer", now)).toEqual({ kind: "forever" });

    // 4. After reconnect resets nodeSummarySynced on a confirmed server-backed node,
    // an unsynced shell.delta (seq=11) must be ignored by both shell and snooze so
    // snooze.cursorByNode does not advance past shell.shellCursor (seq=10).
    app.shell.handleConnectionOpen();
    FakeWS.latest!.onmessage?.({
      data: JSON.stringify({
        type: "shell.delta",
        nodeId: "peer-1",
        nodeEpoch: "peer-e1",
        seq: 11,
        upserts: [
          {
            id: "sess-peer",
            nodeId: "peer-1",
            title: "Peer task",
            harness: "codex",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            createdAt: new Date(now).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
        removedIds: [],
      }),
    });
    expect(app.snooze.get("peer-1", "sess-peer", now)).toEqual({ kind: "forever" });

    // A subsequent baseline snapshot at seq=10 must still be accepted (proving cursor stayed at 10, not 11).
    const laterIso = new Date(now + 1_800_000).toISOString();
    FakeWS.latest!.onmessage?.({
      data: JSON.stringify({
        type: "shell.snapshot",
        nodeId: "peer-1",
        nodeEpoch: "peer-e1",
        seq: 10,
        items: [
          {
            id: "sess-peer",
            nodeId: "peer-1",
            title: "Peer task",
            harness: "codex",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            snoozedUntil: laterIso,
            createdAt: new Date(now).toISOString(),
            updatedAt: new Date(now).toISOString(),
          },
        ],
      }),
    });
    expect(app.snooze.get("peer-1", "sess-peer", now)).toEqual({
      kind: "timed",
      untilMs: Date.parse(laterIso),
    });
    app.destroy();
  });

  it("treats overdue timed undo while node catalog is pending as woken instead of queueing a past timed PATCH", async () => {
    vi.useFakeTimers();
    const start = new Date(2026, 11, 10, 12, 0, 0).getTime();
    const untilMs = start + 2_000;
    vi.setSystemTime(start);

    let support: boolean | undefined = undefined;
    const sentOps: Array<{ sessionId: string; mode: string }> = [];
    const store = new SnoozeStore({
      supportsServerSnooze: () => support,
      persistSnooze: async (_nodeId, sessionId, patch) => {
        sentOps.push({ sessionId, mode: patch.mode });
        return { seq: 11, nodeEpoch: "ep-1" };
      },
    });

    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [{ nodeId: "local", id: "s-overdue", status: "idle", snoozedUntil: new Date(untilMs).toISOString() }],
      start,
    );
    store.unsnooze("local", "s-overdue");
    vi.setSystemTime(untilMs + 500);
    store.undoLast();

    expect(store.get("local", "s-overdue", untilMs + 500)).toBeNull();
    expect(store.getWokenAt("local", "s-overdue", untilMs + 500)).toBe(untilMs);

    support = true;
    store.syncNodeSnapshot(
      "local",
      "ep-1",
      10,
      [{ nodeId: "local", id: "s-overdue", status: "idle" }],
      untilMs + 500,
    );
    await Promise.resolve();
    expect(sentOps).toEqual([{ sessionId: "s-overdue", mode: "none" }]);
    store.destroy();
  });
});
