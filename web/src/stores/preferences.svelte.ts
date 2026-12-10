import type { NodeInfo } from "../gen/client.js";
import type { LocalPreferenceFieldId } from "../lib/settingsCatalog.js";

export type BusySubmitPreference = "steer" | "queue";
export type ActionGroupDefaultPreference = "collapsed" | "expanded";
export type ReadingFontPreference = "system" | "sans" | "mono";

export const BUSY_SUBMIT_PREFERENCE_STORAGE_KEY = "zavod.busySubmitPreference.v1";
export const DEFAULT_BUSY_SUBMIT_PREFERENCE: BusySubmitPreference = "steer";

export const ACTION_GROUP_DEFAULT_STORAGE_KEY = "zavod.actionGroupDefault.v1";
export const DEFAULT_ACTION_GROUP_PREFERENCE: ActionGroupDefaultPreference = "collapsed";

export const READING_FONT_STORAGE_KEY = "zavod:reading-font";
export const DEFAULT_READING_FONT_PREFERENCE: ReadingFontPreference = "system";

export const DEFAULT_ACCESS_MODES_STORAGE_KEY = "zavod:default-access-modes";
export const NODE_ALIASES_STORAGE_KEY = "zavod:node-aliases:v1";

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

export type ResettableSettingsSectionId = "delivery" | "display" | "session";

export interface SectionResetBatch {
  readonly sectionId: ResettableSettingsSectionId;
  readonly changes: readonly LocalFieldChange[];
}

export interface SectionResetUndoResult {
  readonly restored: readonly LocalPreferenceFieldId[];
  readonly skippedConcurrent: readonly LocalPreferenceFieldId[];
}

export type SinglePreferenceUndoSpec =
  | {
      readonly field: "busySubmitMode";
      readonly previousValue: BusySubmitPreference;
      readonly expectedValue: BusySubmitPreference;
    }
  | {
      readonly field: "actionGroupDefault";
      readonly previousValue: ActionGroupDefaultPreference;
      readonly expectedValue: ActionGroupDefaultPreference;
    }
  | {
      readonly field: "readingFont";
      readonly previousValue: ReadingFontPreference;
      readonly expectedValue: ReadingFontPreference;
    }
  | {
      readonly field: "harnessDefaultMode";
      readonly harness: string;
      readonly previousValue: string;
      readonly expectedValue: string;
    }
  | {
      readonly field: "nodeAlias";
      readonly nodeId: string;
      readonly defaultName: string;
      readonly previousValue: string;
      readonly expectedValue: string;
    };

export interface SingleFieldUndoResult {
  readonly restored: boolean;
  readonly conflict: boolean;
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

export function parseReadingFont(
  raw: string | null | undefined,
): ReadingFontPreference {
  if (raw === "system" || raw === "sans" || raw === "mono") {
    return raw;
  }
  return DEFAULT_READING_FONT_PREFERENCE;
}

export function parseStringRecord(
  raw: string | null | undefined,
): Record<string, string> {
  if (!raw) return {};
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return {};
    }
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof v === "string" && v.trim().length > 0) {
        out[k] = v.trim();
      }
    }
    return out;
  } catch {
    return {};
  }
}

export function applyReadingFontToDocument(font: ReadingFontPreference): void {
  if (typeof document === "undefined") return;
  const value =
    font === "mono"
      ? "var(--font-mono)"
      : font === "sans"
        ? '"Avenir Next", "Inter", system-ui, -apple-system, sans-serif'
        : "var(--font-sans)";
  document.documentElement.style.setProperty("--zavod-reading-font", value);
}

export function applyNodeAliasesToList(
  nodes: readonly NodeInfo[],
  aliases: Readonly<Record<string, string>>,
): readonly NodeInfo[] {
  let changed = false;
  const mapped = nodes.map((node) => {
    const alias = aliases[node.nodeId]?.trim();
    if (!alias || alias === node.name) return node;
    changed = true;
    return { ...node, name: alias };
  });
  return changed ? mapped : nodes;
}

export function applyNodeAliasesToMap(
  nodesById: Readonly<Record<string, NodeInfo>>,
  aliases: Readonly<Record<string, string>>,
): Readonly<Record<string, NodeInfo>> {
  let changed = false;
  const out: Record<string, NodeInfo> = {};
  for (const [id, node] of Object.entries(nodesById)) {
    const alias = aliases[id]?.trim();
    if (alias && alias !== node.name) {
      out[id] = { ...node, name: alias };
      changed = true;
    } else {
      out[id] = node;
    }
  }
  return changed ? out : nodesById;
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

function serializeStringRecord(record: Readonly<Record<string, string>>): string {
  const keys = Object.keys(record).sort();
  if (keys.length === 0) return "{}";
  const ordered: Record<string, string> = {};
  for (const key of keys) {
    const val = record[key]?.trim();
    if (val) {
      ordered[key] = val;
    }
  }
  return JSON.stringify(ordered);
}

export function formatLocalPreferenceValue(
  field: LocalPreferenceFieldId,
  value: string,
): string {
  if (field === "busySubmitMode") {
    return value === "queue" ? "Поставить в очередь" : "Уточнить сейчас";
  }
  if (field === "readingFont") {
    if (value === "sans") return "Avenir Next";
    if (value === "mono") return "Моноширинный";
    return "Системный";
  }
  if (field === "harnessDefaultModes") {
    const parsed = parseStringRecord(value);
    const entries = Object.entries(parsed).sort(([a], [b]) => a.localeCompare(b));
    if (entries.length === 0) return "По умолчанию";
    return entries.map(([harness, mode]) => `${harness}: ${mode}`).join(", ");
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
  readingFont = $state<ReadingFontPreference>(DEFAULT_READING_FONT_PREFERENCE);
  harnessDefaultModes = $state<Record<string, string>>({});
  nodeAliases = $state<Record<string, string>>({});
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
    } else if (event.key === READING_FONT_STORAGE_KEY) {
      this.readingFont = parseReadingFont(event.newValue);
      applyReadingFontToDocument(this.readingFont);
    } else if (event.key === DEFAULT_ACCESS_MODES_STORAGE_KEY) {
      this.harnessDefaultModes = parseStringRecord(event.newValue);
    } else if (event.key === NODE_ALIASES_STORAGE_KEY) {
      this.nodeAliases = parseStringRecord(event.newValue);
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

    const fontRead = safeReadKey(this.storage, READING_FONT_STORAGE_KEY);
    this.readingFont = fontRead.ok
      ? parseReadingFont(fontRead.raw)
      : this.readingFont;
    applyReadingFontToDocument(this.readingFont);

    const modesRead = safeReadKey(this.storage, DEFAULT_ACCESS_MODES_STORAGE_KEY);
    if (modesRead.ok) {
      this.harnessDefaultModes = parseStringRecord(modesRead.raw);
    }

    const aliasesRead = safeReadKey(this.storage, NODE_ALIASES_STORAGE_KEY);
    if (aliasesRead.ok) {
      this.nodeAliases = parseStringRecord(aliasesRead.raw);
    }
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

  setReadingFont(next: ReadingFontPreference): void {
    const validated = parseReadingFont(next);
    this.readingFont = validated;
    applyReadingFontToDocument(validated);
    this.persistValue(READING_FONT_STORAGE_KEY, validated);
  }

  setHarnessDefaultMode(harness: string, mode: string): void {
    const trimmed = mode.trim();
    const next = { ...this.harnessDefaultModes };
    if (trimmed) {
      next[harness] = trimmed;
    } else {
      delete next[harness];
    }
    this.setHarnessDefaultModes(next);
  }

  setHarnessDefaultModes(nextModes: Readonly<Record<string, string>>): void {
    const cleaned: Record<string, string> = {};
    for (const [key, val] of Object.entries(nextModes)) {
      const trimmed = val.trim();
      if (trimmed) {
        cleaned[key] = trimmed;
      }
    }
    this.harnessDefaultModes = cleaned;
    this.persistValue(DEFAULT_ACCESS_MODES_STORAGE_KEY, serializeStringRecord(cleaned));
  }

  getNodeDisplayName(node: Pick<NodeInfo, "nodeId" | "name">): string {
    return this.nodeAliases[node.nodeId]?.trim() || node.name;
  }

  setNodeAlias(nodeId: string, alias: string, defaultName: string): void {
    const trimmed = alias.trim();
    const next = { ...this.nodeAliases };
    if (trimmed && trimmed !== defaultName) {
      next[nodeId] = trimmed;
    } else {
      delete next[nodeId];
    }
    this.nodeAliases = next;
    this.persistValue(NODE_ALIASES_STORAGE_KEY, JSON.stringify(next));
  }

  getModifiedFieldsForSection(
    sectionId: ResettableSettingsSectionId,
    fields?: readonly LocalPreferenceFieldId[],
  ): readonly LocalFieldChange[] {
    let changes: LocalFieldChange[];
    if (sectionId === "delivery") {
      changes =
        this.busySubmitMode === DEFAULT_BUSY_SUBMIT_PREFERENCE
          ? []
          : [
              {
                field: "busySubmitMode",
                label: "Отправка во время работы",
                previousValue: this.busySubmitMode,
                nextValue: DEFAULT_BUSY_SUBMIT_PREFERENCE,
              },
            ];
    } else if (sectionId === "session") {
      const currentSerialized = serializeStringRecord(this.harnessDefaultModes);
      changes =
        currentSerialized === "{}"
          ? []
          : [
              {
                field: "harnessDefaultModes",
                label: "Режимы доступа для новых сессий",
                previousValue: currentSerialized,
                nextValue: "{}",
              },
            ];
    } else {
      changes = [];
      if (this.readingFont !== DEFAULT_READING_FONT_PREFERENCE) {
        changes.push({
          field: "readingFont",
          label: "Шрифт ответов",
          previousValue: this.readingFont,
          nextValue: DEFAULT_READING_FONT_PREFERENCE,
        });
      }
      if (this.actionGroupDefault !== DEFAULT_ACTION_GROUP_PREFERENCE) {
        changes.push({
          field: "actionGroupDefault",
          label: "Раскрытие групп действий по умолчанию",
          previousValue: this.actionGroupDefault,
          nextValue: DEFAULT_ACTION_GROUP_PREFERENCE,
        });
      }
    }
    if (!fields) return changes;
    return changes.filter((change) => fields.includes(change.field));
  }

  resetSection(
    sectionId: ResettableSettingsSectionId,
    fields?: readonly LocalPreferenceFieldId[],
  ): SectionResetBatch | null {
    const changes = this.getModifiedFieldsForSection(sectionId, fields);
    if (changes.length === 0) return null;
    for (const change of changes) {
      if (change.field === "busySubmitMode") {
        this.setBusySubmitMode(DEFAULT_BUSY_SUBMIT_PREFERENCE);
      } else if (change.field === "actionGroupDefault") {
        this.setActionGroupDefault(DEFAULT_ACTION_GROUP_PREFERENCE);
      } else if (change.field === "readingFont") {
        this.setReadingFont(DEFAULT_READING_FONT_PREFERENCE);
      } else if (change.field === "harnessDefaultModes") {
        this.setHarnessDefaultModes({});
      }
    }
    return { sectionId, changes };
  }

  /**
   * Reverts a single local preference save only when live memory AND
   * localStorage (when readable) still match the value written by that save.
   * Map-backed preferences (`harnessDefaultMode`, `nodeAlias`) check and revert
   * only their single key while preserving concurrent edits to other keys.
   */
  undoFieldChange(spec: SinglePreferenceUndoSpec): SingleFieldUndoResult {
    if (spec.field === "busySubmitMode") {
      const ok = this.tryRestoreBusySubmitMode(
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    if (spec.field === "actionGroupDefault") {
      const ok = this.tryRestoreActionGroupDefault(
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    if (spec.field === "readingFont") {
      const ok = this.tryRestoreReadingFont(
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    if (spec.field === "harnessDefaultMode") {
      const persisted = safeReadKey(this.storage, DEFAULT_ACCESS_MODES_STORAGE_KEY);
      const livePersisted = persisted.ok
        ? parseStringRecord(persisted.raw)
        : this.harnessDefaultModes;
      const liveMemoryVal = this.harnessDefaultModes[spec.harness] ?? "";
      const livePersistedVal = livePersisted[spec.harness] ?? "";
      const expected = spec.expectedValue.trim();
      if (liveMemoryVal !== expected || livePersistedVal !== expected) {
        if (
          persisted.ok &&
          serializeStringRecord(livePersisted) !==
            serializeStringRecord(this.harnessDefaultModes)
        ) {
          this.harnessDefaultModes = livePersisted;
        }
        return { restored: false, conflict: true };
      }
      const next = { ...livePersisted };
      const prevTrimmed = spec.previousValue.trim();
      if (prevTrimmed) {
        next[spec.harness] = prevTrimmed;
      } else {
        delete next[spec.harness];
      }
      this.setHarnessDefaultModes(next);
      return { restored: true, conflict: false };
    }
    const persisted = safeReadKey(this.storage, NODE_ALIASES_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseStringRecord(persisted.raw)
      : this.nodeAliases;
    const liveMemoryVal = this.nodeAliases[spec.nodeId] ?? "";
    const livePersistedVal = livePersisted[spec.nodeId] ?? "";
    const expected = spec.expectedValue.trim();
    if (liveMemoryVal !== expected || livePersistedVal !== expected) {
      if (
        persisted.ok &&
        serializeStringRecord(livePersisted) !==
          serializeStringRecord(this.nodeAliases)
      ) {
        this.nodeAliases = livePersisted;
      }
      return { restored: false, conflict: true };
    }
    const next = { ...livePersisted };
    const prevTrimmed = spec.previousValue.trim();
    if (prevTrimmed && prevTrimmed !== spec.defaultName) {
      next[spec.nodeId] = prevTrimmed;
    } else {
      delete next[spec.nodeId];
    }
    this.nodeAliases = next;
    this.persistValue(NODE_ALIASES_STORAGE_KEY, JSON.stringify(next));
    return { restored: true, conflict: false };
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
        if (
          this.tryRestoreBusySubmitMode(
            parseBusySubmitPreference(change.nextValue),
            parseBusySubmitPreference(change.previousValue),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "actionGroupDefault") {
        if (
          this.tryRestoreActionGroupDefault(
            parseActionGroupDefault(change.nextValue),
            parseActionGroupDefault(change.previousValue),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "readingFont") {
        if (
          this.tryRestoreReadingFont(
            parseReadingFont(change.nextValue),
            parseReadingFont(change.previousValue),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "harnessDefaultModes") {
        const persisted = safeReadKey(this.storage, DEFAULT_ACCESS_MODES_STORAGE_KEY);
        const livePersisted = persisted.ok
          ? parseStringRecord(persisted.raw)
          : this.harnessDefaultModes;
        const liveMemorySerialized = serializeStringRecord(this.harnessDefaultModes);
        const livePersistedSerialized = serializeStringRecord(livePersisted);
        const expectedSerialized = serializeStringRecord(
          parseStringRecord(change.nextValue),
        );
        if (
          liveMemorySerialized !== expectedSerialized ||
          livePersistedSerialized !== expectedSerialized
        ) {
          if (persisted.ok && livePersistedSerialized !== liveMemorySerialized) {
            this.harnessDefaultModes = livePersisted;
          }
          skippedConcurrent.push(change.field);
          continue;
        }
        this.setHarnessDefaultModes(parseStringRecord(change.previousValue));
        restored.push(change.field);
      }
    }

    return { restored, skippedConcurrent };
  }

  private tryRestoreBusySubmitMode(
    expectedValue: BusySubmitPreference,
    previousValue: BusySubmitPreference,
  ): boolean {
    const persisted = safeReadKey(this.storage, BUSY_SUBMIT_PREFERENCE_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseBusySubmitPreference(persisted.raw)
      : this.busySubmitMode;
    if (this.busySubmitMode !== expectedValue || livePersisted !== expectedValue) {
      if (persisted.ok && livePersisted !== this.busySubmitMode) {
        this.busySubmitMode = livePersisted;
      }
      return false;
    }
    this.setBusySubmitMode(previousValue);
    return true;
  }

  private tryRestoreActionGroupDefault(
    expectedValue: ActionGroupDefaultPreference,
    previousValue: ActionGroupDefaultPreference,
  ): boolean {
    const persisted = safeReadKey(this.storage, ACTION_GROUP_DEFAULT_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseActionGroupDefault(persisted.raw)
      : this.actionGroupDefault;
    if (
      this.actionGroupDefault !== expectedValue ||
      livePersisted !== expectedValue
    ) {
      if (persisted.ok && livePersisted !== this.actionGroupDefault) {
        this.actionGroupDefault = livePersisted;
      }
      return false;
    }
    this.setActionGroupDefault(previousValue);
    return true;
  }

  private tryRestoreReadingFont(
    expectedValue: ReadingFontPreference,
    previousValue: ReadingFontPreference,
  ): boolean {
    const persisted = safeReadKey(this.storage, READING_FONT_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseReadingFont(persisted.raw)
      : this.readingFont;
    if (this.readingFont !== expectedValue || livePersisted !== expectedValue) {
      if (persisted.ok && livePersisted !== this.readingFont) {
        this.readingFont = livePersisted;
        applyReadingFontToDocument(livePersisted);
      }
      return false;
    }
    this.setReadingFont(previousValue);
    return true;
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
