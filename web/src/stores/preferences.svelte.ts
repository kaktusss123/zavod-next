import type { LocalPreferenceFieldId } from "../lib/settingsCatalog.js";

export type BusySubmitPreference = "steer" | "queue";
export type ActionGroupDefaultPreference = "collapsed" | "expanded";

export const BUSY_SUBMIT_PREFERENCE_STORAGE_KEY = "zavod.busySubmitPreference.v1";
export const DEFAULT_BUSY_SUBMIT_PREFERENCE: BusySubmitPreference = "steer";

export const ACTION_GROUP_DEFAULT_STORAGE_KEY = "zavod.actionGroupDefault.v1";
export const DEFAULT_ACTION_GROUP_PREFERENCE: ActionGroupDefaultPreference = "collapsed";

export type PreferencesStorage = Pick<Storage, "getItem" | "setItem">;

export interface PreferencesStoreOptions {
  readonly storage?: PreferencesStorage | null;
}

export interface LocalFieldChange {
  readonly field: LocalPreferenceFieldId;
  readonly label: string;
  readonly previousValue: string;
  readonly nextValue: string;
}

export interface SectionResetBatch {
  readonly sectionId: "delivery" | "display";
  readonly changes: readonly LocalFieldChange[];
}

export interface SectionResetUndoResult {
  readonly restored: readonly LocalPreferenceFieldId[];
  readonly skippedConcurrent: readonly LocalPreferenceFieldId[];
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

export function parseActionGroupDefault(
  raw: string | null | undefined,
): ActionGroupDefaultPreference {
  if (raw === "collapsed" || raw === "expanded") {
    return raw;
  }
  return DEFAULT_ACTION_GROUP_PREFERENCE;
}

function safeReadKey(storage: PreferencesStorage | null, key: string): {
  readonly ok: boolean;
  readonly raw: string | null;
} {
  if (!storage) return { ok: false, raw: null };
  try {
    return { ok: true, raw: storage.getItem(key) };
  } catch {
    return { ok: false, raw: null };
  }
}

export function formatLocalPreferenceValue(
  field: LocalPreferenceFieldId,
  value: string,
): string {
  if (field === "busySubmitMode") {
    return value === "queue" ? "Поставить в очередь" : "Уточнить сейчас";
  }
  return value === "expanded" ? "Развёрнуты" : "Свёрнуты";
}

/**
 * Browser-local preferences store.
 * Persists strictly validated browser-local preferences with graceful in-memory
 * fallback, honest persistence error surfacing, cross-tab storage sync, and
 * concurrent-edit-safe section reset + undo.
 */
export class PreferencesStore {
  busySubmitMode = $state<BusySubmitPreference>(DEFAULT_BUSY_SUBMIT_PREFERENCE);
  actionGroupDefault = $state<ActionGroupDefaultPreference>(
    DEFAULT_ACTION_GROUP_PREFERENCE,
  );
  storageError = $state<string | null>(null);

  private readonly storage: PreferencesStorage | null;
  private readonly usesWindowStorage: boolean;

  private readonly handleStorageEvent = (event: StorageEvent): void => {
    if (!event.key) {
      this.syncFromStorage();
      return;
    }
    if (event.key === BUSY_SUBMIT_PREFERENCE_STORAGE_KEY) {
      this.busySubmitMode = parseBusySubmitPreference(event.newValue);
    } else if (event.key === ACTION_GROUP_DEFAULT_STORAGE_KEY) {
      this.actionGroupDefault = parseActionGroupDefault(event.newValue);
    }
  };

  constructor(options?: PreferencesStoreOptions) {
    const hasExplicitStorage = Boolean(options && "storage" in options);
    this.storage = hasExplicitStorage ? (options?.storage ?? null) : getDefaultStorage();
    this.usesWindowStorage = !hasExplicitStorage && this.storage !== null;

    this.syncFromStorage();

    if (this.usesWindowStorage && typeof window !== "undefined") {
      window.addEventListener("storage", this.handleStorageEvent);
    }
  }

  syncFromStorage(): void {
    const busyRead = safeReadKey(this.storage, BUSY_SUBMIT_PREFERENCE_STORAGE_KEY);
    this.busySubmitMode = busyRead.ok
      ? parseBusySubmitPreference(busyRead.raw)
      : this.busySubmitMode;

    const groupRead = safeReadKey(this.storage, ACTION_GROUP_DEFAULT_STORAGE_KEY);
    this.actionGroupDefault = groupRead.ok
      ? parseActionGroupDefault(groupRead.raw)
      : this.actionGroupDefault;
  }

  setBusySubmitMode(next: BusySubmitPreference): void {
    const validated = parseBusySubmitPreference(next);
    this.busySubmitMode = validated;
    this.persistValue(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, validated);
  }

  setActionGroupDefault(next: ActionGroupDefaultPreference): void {
    const validated = parseActionGroupDefault(next);
    this.actionGroupDefault = validated;
    this.persistValue(ACTION_GROUP_DEFAULT_STORAGE_KEY, validated);
  }

  getModifiedFieldsForSection(
    sectionId: "delivery" | "display",
  ): readonly LocalFieldChange[] {
    if (sectionId === "delivery") {
      if (this.busySubmitMode === DEFAULT_BUSY_SUBMIT_PREFERENCE) return [];
      return [
        {
          field: "busySubmitMode",
          label: "Отправка во время работы",
          previousValue: this.busySubmitMode,
          nextValue: DEFAULT_BUSY_SUBMIT_PREFERENCE,
        },
      ];
    }
    if (this.actionGroupDefault === DEFAULT_ACTION_GROUP_PREFERENCE) return [];
    return [
      {
        field: "actionGroupDefault",
        label: "Раскрытие групп действий по умолчанию",
        previousValue: this.actionGroupDefault,
        nextValue: DEFAULT_ACTION_GROUP_PREFERENCE,
      },
    ];
  }

  resetSection(sectionId: "delivery" | "display"): SectionResetBatch | null {
    const changes = this.getModifiedFieldsForSection(sectionId);
    if (changes.length === 0) return null;
    for (const change of changes) {
      if (change.field === "busySubmitMode") {
        this.setBusySubmitMode(DEFAULT_BUSY_SUBMIT_PREFERENCE);
      } else if (change.field === "actionGroupDefault") {
        this.setActionGroupDefault(DEFAULT_ACTION_GROUP_PREFERENCE);
      }
    }
    return { sectionId, changes };
  }

  /**
   * Reverts a section reset only for fields whose live value (in both memory
   * and localStorage, when readable) still equals the reset default. Concurrent
   * edits in this tab or another tab are preserved and reported explicitly.
   */
  undoSectionReset(batch: SectionResetBatch): SectionResetUndoResult {
    const restored: LocalPreferenceFieldId[] = [];
    const skippedConcurrent: LocalPreferenceFieldId[] = [];

    for (const change of batch.changes) {
      if (change.field === "busySubmitMode") {
        const persisted = safeReadKey(this.storage, BUSY_SUBMIT_PREFERENCE_STORAGE_KEY);
        const livePersisted = persisted.ok
          ? parseBusySubmitPreference(persisted.raw)
          : this.busySubmitMode;
        if (
          this.busySubmitMode !== change.nextValue ||
          livePersisted !== change.nextValue
        ) {
          if (persisted.ok && livePersisted !== this.busySubmitMode) {
            this.busySubmitMode = livePersisted;
          }
          skippedConcurrent.push(change.field);
          continue;
        }
        this.setBusySubmitMode(parseBusySubmitPreference(change.previousValue));
        restored.push(change.field);
      } else if (change.field === "actionGroupDefault") {
        const persisted = safeReadKey(this.storage, ACTION_GROUP_DEFAULT_STORAGE_KEY);
        const livePersisted = persisted.ok
          ? parseActionGroupDefault(persisted.raw)
          : this.actionGroupDefault;
        if (
          this.actionGroupDefault !== change.nextValue ||
          livePersisted !== change.nextValue
        ) {
          if (persisted.ok && livePersisted !== this.actionGroupDefault) {
            this.actionGroupDefault = livePersisted;
          }
          skippedConcurrent.push(change.field);
          continue;
        }
        this.setActionGroupDefault(parseActionGroupDefault(change.previousValue));
        restored.push(change.field);
      }
    }

    return { restored, skippedConcurrent };
  }

  destroy(): void {
    if (this.usesWindowStorage && typeof window !== "undefined") {
      window.removeEventListener("storage", this.handleStorageEvent);
    }
  }

  private persistValue(key: string, value: string): void {
    if (!this.storage) {
      this.storageError =
        "Хранилище браузера недоступно: настройка сохранена только до закрытия вкладки.";
      return;
    }
    try {
      this.storage.setItem(key, value);
      this.storageError = null;
    } catch {
      this.storageError =
        "Не удалось записать настройку в хранилище браузера: изменение действует только до закрытия вкладки.";
    }
  }
}
