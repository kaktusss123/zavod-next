import { describe, expect, it } from "vitest";
import {
  BUSY_SUBMIT_PREFERENCE_STORAGE_KEY,
  PreferencesStore,
  type PreferencesStorage,
} from "../preferences.svelte.js";

function createMemoryStorage(initial?: Record<string, string>): PreferencesStorage & {
  data: Map<string, string>;
} {
  const data = new Map<string, string>(Object.entries(initial ?? {}));
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => {
      data.set(key, value);
    },
  };
}

describe("PreferencesStore browser busy-submit preference", () => {
  it("defaults to steer and persists only the preference key", () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    expect(prefs.busySubmitMode).toBe("steer");
    expect(storage.data.size).toBe(0);

    prefs.setBusySubmitMode("queue");
    expect(prefs.busySubmitMode).toBe("queue");
    expect(storage.data.get(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY)).toBe("queue");
    expect(storage.data.size).toBe(1);

    const reloaded = new PreferencesStore({ storage });
    expect(reloaded.busySubmitMode).toBe("queue");
  });

  it("falls back to steer on invalid stored data", () => {
    const storage = createMemoryStorage({
      [BUSY_SUBMIT_PREFERENCE_STORAGE_KEY]: "invalid-mode",
    });
    const prefs = new PreferencesStore({ storage });
    expect(prefs.busySubmitMode).toBe("steer");
  });

  it("handles blocked localStorage reads and writes without throwing", () => {
    const blockedStorage: PreferencesStorage = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    };
    const prefs = new PreferencesStore({ storage: blockedStorage });
    expect(prefs.busySubmitMode).toBe("steer");
    expect(() => prefs.setBusySubmitMode("queue")).not.toThrow();
    expect(prefs.busySubmitMode).toBe("queue");
  });
});
