import { afterEach, describe, expect, it, vi } from "vitest";
import { sessionAddressKey } from "../../lib/sessionList.js";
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
    expect(store.undoToast?.message).toBe("Отложена без срока");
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
});
