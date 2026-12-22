import { createSubscriber } from "svelte/reactivity";
import { localDayStartMs, msUntilNextLocalMidnight } from "./archiveList.js";

/**
 * Shared reactive local calendar day start timestamp (ms).
 * Refreshes once at local midnight and on tab wake/focus/pageshow while any
 * component is reading it, without per-message timers.
 */
class LocalDayClock {
  private dayStart = localDayStartMs();
  private subscribe: () => void;

  constructor() {
    this.subscribe = createSubscriber((update) => {
      if (typeof window === "undefined" || typeof document === "undefined") {
        return;
      }
      let timer: ReturnType<typeof setTimeout> | null = null;

      const sync = () => {
        const now = Date.now();
        const next = localDayStartMs(now);
        if (next !== this.dayStart) {
          this.dayStart = next;
          update();
        }
        if (timer !== null) {
          clearTimeout(timer);
        }
        timer = setTimeout(sync, msUntilNextLocalMidnight(now));
      };

      const handleVisibilityChange = () => {
        if (document.visibilityState === "visible") {
          sync();
        }
      };

      sync();
      document.addEventListener("visibilitychange", handleVisibilityChange);
      window.addEventListener("focus", sync);
      window.addEventListener("pageshow", sync);

      return () => {
        if (timer !== null) {
          clearTimeout(timer);
        }
        document.removeEventListener("visibilitychange", handleVisibilityChange);
        window.removeEventListener("focus", sync);
        window.removeEventListener("pageshow", sync);
      };
    });
  }

  get currentDayStartMs(): number {
    this.subscribe();
    const nowStart = localDayStartMs();
    if (nowStart !== this.dayStart) {
      this.dayStart = nowStart;
    }
    return this.dayStart;
  }
}

const clock = new LocalDayClock();

export function getLocalDayStartMs(): number {
  return clock.currentDayStartMs;
}
