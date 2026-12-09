import { afterEach, describe, expect, it, vi } from "vitest";
import { sessionAddressKey } from "../../lib/sessionList.js";
import {
  formatSnoozeUntil,
  parseCustomSnoozeDuration,
  SnoozeStore,
} from "../snooze.svelte.js";

describe("SnoozeStore bounds and auto-expiry", () => {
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

    expect(() => formatSnoozeUntil(Number.MAX_VALUE, now)).not.toThrow();
    expect(() => formatSnoozeUntil(1e20, now)).not.toThrow();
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
    expect(store.entries).toEqual({});
    expect(window.localStorage.getItem("zavod:snoozed:v1")).toBe("{}");
    store.destroy();
  });
});
