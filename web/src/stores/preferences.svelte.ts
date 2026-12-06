export type BusySubmitPreference = "steer" | "queue";

export const BUSY_SUBMIT_PREFERENCE_STORAGE_KEY = "zavod.busySubmitPreference.v1";
export const DEFAULT_BUSY_SUBMIT_PREFERENCE: BusySubmitPreference = "steer";

export type PreferencesStorage = Pick<Storage, "getItem" | "setItem">;

export interface PreferencesStoreOptions {
  readonly storage?: PreferencesStorage | null;
}

function getDefaultStorage(): PreferencesStorage | null {
  try {
    if (typeof window !== "undefined" && window.localStorage) {
      return window.localStorage;
    }
  } catch {
    // Restricted environments may block localStorage access.
  }
  return null;
}

export function parseBusySubmitPreference(
  raw: string | null | undefined,
): BusySubmitPreference {
  if (raw === "steer" || raw === "queue") {
    return raw;
  }
  return DEFAULT_BUSY_SUBMIT_PREFERENCE;
}

function loadBusySubmitPreference(
  storage: PreferencesStorage | null,
): BusySubmitPreference {
  if (!storage) return DEFAULT_BUSY_SUBMIT_PREFERENCE;
  try {
    return parseBusySubmitPreference(
      storage.getItem(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY),
    );
  } catch {
    return DEFAULT_BUSY_SUBMIT_PREFERENCE;
  }
}

/**
 * Browser-local preferences store.
 * Persists only the default busy-session submission preference (`steer` | `queue`)
 * with strict validation and graceful fallback when localStorage is unavailable.
 */
export class PreferencesStore {
  busySubmitMode = $state<BusySubmitPreference>(DEFAULT_BUSY_SUBMIT_PREFERENCE);
  private readonly storage: PreferencesStorage | null;

  constructor(options?: PreferencesStoreOptions) {
    this.storage =
      options && "storage" in options
        ? (options.storage ?? null)
        : getDefaultStorage();
    this.busySubmitMode = loadBusySubmitPreference(this.storage);
  }

  setBusySubmitMode(next: BusySubmitPreference): void {
    const validated = parseBusySubmitPreference(next);
    this.busySubmitMode = validated;
    if (!this.storage) return;
    try {
      this.storage.setItem(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, validated);
    } catch {
      // Keep the updated preference in memory when storage writes are blocked.
    }
  }
}
