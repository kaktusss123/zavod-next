import type { NodeInfo, Schemas } from "../gen/client.js";
import { ApiError } from "../lib/api.js";
import {
  DEFAULT_NOTIFICATION_EVENTS,
  type NotificationEvents,
} from "../lib/backgroundNotifications.js";
import {
  normalizeNodeColorId,
  normalizeNodeIconId,
  type NodeColorId,
  type NodeIconId,
} from "../lib/nodeIcons.js";
import type { LocalPreferenceFieldId } from "../lib/settingsCatalog.js";

export type BusySubmitPreference = "steer" | "queue";
export type ActionGroupDefaultPreference = "collapsed" | "expanded";
export type ReadingFontPreference = "system" | "sans" | "mono";
export type ReadingFontSizePreference = number;
export type FeedColumnWidthPreference = "narrow" | "normal" | "wide" | "full";

export const MIN_READING_FONT_SIZE = 10;
export const MAX_READING_FONT_SIZE = 28;

export interface HarnessPermissionRules {
  readonly allow: readonly string[];
  readonly deny: readonly string[];
}

export interface AutoRenameSaveResult {
  readonly ok: boolean;
  readonly conflict?: boolean;
  readonly error?: string;
}

function cloneAutoRename(
  value: Schemas["AutoRenameSettings"] | undefined,
): Schemas["AutoRenameSettings"] | undefined {
  return value ? { ...value } : undefined;
}

export function normalizeAutoRenameSettings(
  raw: Schemas["AutoRenameSettings"] | null | undefined,
): Schemas["AutoRenameSettings"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const enabled = Boolean(raw.enabled);
  const harness =
    typeof raw.harness === "string" ? raw.harness.trim().toLowerCase() : "";
  const modelId = typeof raw.modelId === "string" ? raw.modelId.trim() : "";
  const thinkingLevel =
    typeof raw.thinkingLevel === "string" ? raw.thinkingLevel.trim() : "";
  if (!enabled && !harness && !modelId && !thinkingLevel) {
    return undefined;
  }
  return {
    enabled,
    ...(harness ? { harness } : {}),
    ...(modelId ? { modelId } : {}),
    ...(thinkingLevel ? { thinkingLevel } : {}),
  };
}

export function normalizeNotificationEvents(
  raw: Partial<NotificationEvents> | null | undefined,
): NotificationEvents {
  if (!raw || typeof raw !== "object") return { ...DEFAULT_NOTIFICATION_EVENTS };
  return {
    waitingInput:
      typeof raw.waitingInput === "boolean"
        ? raw.waitingInput
        : DEFAULT_NOTIFICATION_EVENTS.waitingInput,
    error: typeof raw.error === "boolean" ? raw.error : DEFAULT_NOTIFICATION_EVENTS.error,
    turnCompleted:
      typeof raw.turnCompleted === "boolean"
        ? raw.turnCompleted
        : DEFAULT_NOTIFICATION_EVENTS.turnCompleted,
  };
}

export function isDefaultNotificationEvents(events: NotificationEvents): boolean {
  return (
    events.waitingInput === DEFAULT_NOTIFICATION_EVENTS.waitingInput &&
    events.error === DEFAULT_NOTIFICATION_EVENTS.error &&
    events.turnCompleted === DEFAULT_NOTIFICATION_EVENTS.turnCompleted
  );
}

export function notificationEventsEqual(
  a: NotificationEvents,
  b: NotificationEvents,
): boolean {
  return (
    a.waitingInput === b.waitingInput &&
    a.error === b.error &&
    a.turnCompleted === b.turnCompleted
  );
}

export function serializeNotificationEvents(events: NotificationEvents): string {
  const normalized = normalizeNotificationEvents(events);
  return JSON.stringify({
    waitingInput: normalized.waitingInput,
    error: normalized.error,
    turnCompleted: normalized.turnCompleted,
  });
}

export function parseNotificationEvents(
  raw: string | null | undefined,
): NotificationEvents {
  if (!raw) return { ...DEFAULT_NOTIFICATION_EVENTS };
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return { ...DEFAULT_NOTIFICATION_EVENTS };
    }
    return normalizeNotificationEvents(parsed as Partial<NotificationEvents>);
  } catch {
    return { ...DEFAULT_NOTIFICATION_EVENTS };
  }
}

/** Returns undefined (automatic selection) when no harness is configured. */
export function normalizeNewSessionDefaults(
  raw: Schemas["NewSessionDefaults"] | null | undefined,
): Schemas["NewSessionDefaults"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const harness =
    typeof raw.harness === "string" ? raw.harness.trim().toLowerCase() : "";
  if (!harness) return undefined;
  const modelId = typeof raw.modelId === "string" ? raw.modelId.trim() : "";
  const thinkingLevel =
    typeof raw.thinkingLevel === "string" ? raw.thinkingLevel.trim() : "";
  return {
    harness,
    ...(modelId ? { modelId } : {}),
    ...(thinkingLevel ? { thinkingLevel } : {}),
  };
}

function cloneNewSessionDefaults(
  value: Schemas["NewSessionDefaults"] | undefined,
): Schemas["NewSessionDefaults"] | undefined {
  return value ? { ...value } : undefined;
}

/** Returns undefined (fallback to session chat model) when harness or modelId is missing. */
export function normalizeTriggerModel(
  raw: Schemas["TriggerModel"] | null | undefined,
): Schemas["TriggerModel"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const harness =
    typeof raw.harness === "string" ? raw.harness.trim().toLowerCase() : "";
  const modelId = typeof raw.modelId === "string" ? raw.modelId.trim() : "";
  if (!harness || !modelId) return undefined;
  const thinkingLevel =
    typeof raw.thinkingLevel === "string" ? raw.thinkingLevel.trim() : "";
  return {
    harness,
    modelId,
    ...(thinkingLevel ? { thinkingLevel } : {}),
  };
}

function cloneTriggerModel(
  value: Schemas["TriggerModel"] | undefined,
): Schemas["TriggerModel"] | undefined {
  return value ? { ...value } : undefined;
}

export interface NodeSettingsSyncApi {
  readonly getNodeSettings?: (
    nodeId: string,
  ) => Promise<Schemas["NodeSettingsResponse"]>;
  readonly updateNodeSettings?: (
    nodeId: string,
    body: Schemas["UpdateNodeSettingsRequest"],
  ) => Promise<Schemas["NodeSettingsResponse"]>;
}

export const BUSY_SUBMIT_PREFERENCE_STORAGE_KEY = "zavod.busySubmitPreference.v1";
export const DEFAULT_BUSY_SUBMIT_PREFERENCE: BusySubmitPreference = "steer";

export const ACTION_GROUP_DEFAULT_STORAGE_KEY = "zavod.actionGroupDefault.v1";
export const DEFAULT_ACTION_GROUP_PREFERENCE: ActionGroupDefaultPreference = "collapsed";

export const READING_FONT_STORAGE_KEY = "zavod:reading-font";
export const DEFAULT_READING_FONT_PREFERENCE: ReadingFontPreference = "system";

export const READING_FONT_SIZE_STORAGE_KEY = "zavod:reading-font-size";
export const DEFAULT_READING_FONT_SIZE_PREFERENCE: ReadingFontSizePreference = 15;

export const FEED_COLUMN_WIDTH_STORAGE_KEY = "zavod:feed-column-width";
export const DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE: FeedColumnWidthPreference = "normal";

export const NOTIFICATIONS_ENABLED_STORAGE_KEY = "zavod:notifications-enabled";
export const NOTIFICATIONS_SOUND_STORAGE_KEY = "zavod:notifications-sound";
export const PERMISSION_RULES_STORAGE_KEY = "zavod:permission-rules:v1";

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
      readonly field: "readingFontSize";
      readonly previousValue: ReadingFontSizePreference;
      readonly expectedValue: ReadingFontSizePreference;
    }
  | {
      readonly field: "feedColumnWidth";
      readonly previousValue: FeedColumnWidthPreference;
      readonly expectedValue: FeedColumnWidthPreference;
    }
  | {
      readonly field: "notificationsEnabled";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
    }
  | {
      readonly field: "notificationEvents";
      readonly previousValue: NotificationEvents;
      readonly expectedValue: NotificationEvents;
    }
  | {
      readonly field: "notificationsSound";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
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

export function parseFeedColumnWidth(
  raw: string | null | undefined,
): FeedColumnWidthPreference {
  if (raw === "narrow" || raw === "normal" || raw === "wide" || raw === "full") {
    return raw;
  }
  return DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE;
}

export function parseBooleanPreference(
  raw: string | null | undefined,
  fallback = false,
): boolean {
  if (raw === "true" || raw === "1") return true;
  if (raw === "false" || raw === "0") return false;
  return fallback;
}

function normalizeRulePatterns(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  const seen: Record<string, true> = Object.create(null);
  const out: string[] = [];
  for (const item of raw) {
    if (typeof item !== "string") continue;
    const trimmed = item.trim();
    if (!trimmed || seen[trimmed]) continue;
    seen[trimmed] = true;
    out.push(trimmed);
  }
  return out;
}

export function normalizePermissionRulesRecord(
  raw: Readonly<Record<string, { readonly allow?: readonly string[]; readonly deny?: readonly string[] }>> | null | undefined,
): Record<string, HarnessPermissionRules> {
  if (!raw || typeof raw !== "object") return {};
  const out: Record<string, HarnessPermissionRules> = {};
  for (const [k, v] of Object.entries(raw)) {
    const key = k.trim().toLowerCase();
    if (!key || !v || typeof v !== "object") continue;
    const allow = normalizeRulePatterns(v.allow);
    const deny = normalizeRulePatterns(v.deny);
    if (allow.length === 0 && deny.length === 0) continue;
    out[key] = { allow, deny };
  }
  return out;
}

export function parsePermissionRules(
  raw: string | null | undefined,
): Record<string, HarnessPermissionRules> {
  if (!raw) return {};
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return {};
    }
    return normalizePermissionRulesRecord(
      parsed as Record<string, { allow?: string[]; deny?: string[] }>,
    );
  } catch {
    return {};
  }
}

export function serializePermissionRules(
  record: Readonly<Record<string, HarnessPermissionRules>>,
): string {
  const normalized = normalizePermissionRulesRecord(record);
  const keys = Object.keys(normalized).sort();
  if (keys.length === 0) return "{}";
  const ordered: Record<string, HarnessPermissionRules> = {};
  for (const key of keys) {
    ordered[key] = normalized[key]!;
  }
  return JSON.stringify(ordered);
}

export function applyFeedColumnWidthToDocument(
  width: FeedColumnWidthPreference,
): void {
  if (typeof document === "undefined") return;
  const value =
    width === "narrow"
      ? "40rem"
      : width === "wide"
        ? "58rem"
        : width === "full"
          ? "100%"
          : "46.25rem";
  document.documentElement.style.setProperty("--zavod-column-max", value);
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

export function parseReadingFontSize(
  raw: string | number | null | undefined,
): ReadingFontSizePreference {
  const num = typeof raw === "number" ? raw : Number(String(raw ?? "").trim());
  if (
    Number.isInteger(num) &&
    num >= MIN_READING_FONT_SIZE &&
    num <= MAX_READING_FONT_SIZE
  ) {
    return num;
  }
  return DEFAULT_READING_FONT_SIZE_PREFERENCE;
}

export function applyReadingFontSizeToDocument(
  size: ReadingFontSizePreference,
): void {
  if (typeof document === "undefined") return;
  document.documentElement.style.setProperty("--zavod-reading-font-size", `${size}px`);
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
    const resolved = node.displayName?.trim() || aliases[node.nodeId]?.trim();
    if (!resolved || resolved === node.name) return node;
    changed = true;
    return { ...node, name: resolved };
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
    const resolved = node.displayName?.trim() || aliases[id]?.trim();
    if (resolved && resolved !== node.name) {
      out[id] = { ...node, name: resolved };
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
  if (field === "readingFontSize") {
    return `${parseReadingFontSize(value)} px`;
  }
  if (field === "feedColumnWidth") {
    if (value === "narrow") return "Узкая";
    if (value === "wide") return "Широкая";
    if (value === "full") return "Во всю ширину";
    return "Обычная";
  }
  if (field === "notificationsEnabled" || field === "notificationsSound") {
    return value === "true" ? "Включены" : "Выключены";
  }
  if (field === "notificationEvents") {
    const parsed = parseNotificationEvents(value);
    const active: string[] = [];
    if (parsed.waitingInput) active.push("Ждёт ответа");
    if (parsed.error) active.push("Ошибка");
    if (parsed.turnCompleted) active.push("Ход завершён");
    return active.length > 0 ? active.join(", ") : "Ничего";
  }
  if (field === "permissionRules") {
    const parsed = parsePermissionRules(value);
    const total = Object.values(parsed).reduce(
      (sum, entry) => sum + entry.allow.length + entry.deny.length,
      0,
    );
    return total === 0 ? "Нет правил" : `Правил: ${total}`;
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
  readingFontSize = $state<ReadingFontSizePreference>(
    DEFAULT_READING_FONT_SIZE_PREFERENCE,
  );
  feedColumnWidth = $state<FeedColumnWidthPreference>(
    DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
  );
  notificationsEnabled = $state<boolean>(false);
  notificationsSound = $state<boolean>(false);
  harnessDefaultModes = $state<Record<string, string>>({});
  permissionRules = $state<Record<string, HarnessPermissionRules>>({});
  autoRename = $state<Schemas["AutoRenameSettings"] | undefined>(undefined);
  nodeDisplayName = $state<string>("");
  nodeIcon = $state<NodeIconId | "">("");
  nodeColor = $state<NodeColorId | "">("");
  notificationEvents = $state<NotificationEvents>({
    ...DEFAULT_NOTIFICATION_EVENTS,
  });
  newSessionDefaults = $state<Schemas["NewSessionDefaults"] | undefined>(undefined);
  triggerModel = $state<Schemas["TriggerModel"] | undefined>(undefined);
  nodeAliases = $state<Record<string, string>>({});
  storageError = $state<string | null>(null);

  serverSyncNodeId = $state<string | null>(null);
  serverSyncVersion = $state<number>(0);
  serverSyncLoaded = $state<boolean>(false);
  serverSyncBusy = $state<boolean>(false);
  serverSyncError = $state<string | null>(null);
  serverSyncConflict = $state<boolean>(false);

  private readonly storage: PreferencesStorage | null;
  private readonly usesWindowStorage: boolean;
  private serverSyncApi: NodeSettingsSyncApi | null = null;
  private lastSyncedAutoRename: Schemas["AutoRenameSettings"] | undefined = undefined;
  private autoRenameEditSeq = 0;
  private lastSyncedNodeDisplayName = "";
  private lastSyncedNodeIcon: NodeIconId | "" = "";
  private lastSyncedNodeColor: NodeColorId | "" = "";
  private nodeIdentityEditSeq = 0;
  private lastSyncedNewSessionDefaults: Schemas["NewSessionDefaults"] | undefined =
    undefined;
  private newSessionDefaultsEditSeq = 0;
  private lastSyncedTriggerModel: Schemas["TriggerModel"] | undefined = undefined;
  private triggerModelEditSeq = 0;
  private activeLoadPromise: Promise<boolean> | null = null;
  private activeSavePromise: Promise<void> | null = null;
  private activeSaveEpoch: number | null = null;
  private serverSavePending = false;
  private suppressServerSave = false;
  private serverSyncEpoch = 0;
  private serverLoadInFlight = false;
  private dirtyDuringLoad: Record<string, true> = Object.create(null);
  private pendingHarnessModeOps: Record<string, string> = Object.create(null);
  private pendingRuleOps: Array<{
    readonly op: "add" | "remove";
    readonly harness: string;
    readonly kind: "allow" | "deny";
    readonly pattern: string;
  }> = [];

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
    } else if (event.key === READING_FONT_SIZE_STORAGE_KEY) {
      this.readingFontSize = parseReadingFontSize(event.newValue);
      applyReadingFontSizeToDocument(this.readingFontSize);
    } else if (event.key === FEED_COLUMN_WIDTH_STORAGE_KEY) {
      this.feedColumnWidth = parseFeedColumnWidth(event.newValue);
      applyFeedColumnWidthToDocument(this.feedColumnWidth);
    } else if (event.key === NOTIFICATIONS_ENABLED_STORAGE_KEY) {
      this.notificationsEnabled = parseBooleanPreference(event.newValue, false);
    } else if (event.key === NOTIFICATIONS_SOUND_STORAGE_KEY) {
      this.notificationsSound = parseBooleanPreference(event.newValue, false);
    } else if (event.key === DEFAULT_ACCESS_MODES_STORAGE_KEY) {
      this.harnessDefaultModes = parseStringRecord(event.newValue);
    } else if (event.key === PERMISSION_RULES_STORAGE_KEY) {
      this.permissionRules = parsePermissionRules(event.newValue);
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

    const fontSizeRead = safeReadKey(this.storage, READING_FONT_SIZE_STORAGE_KEY);
    this.readingFontSize = fontSizeRead.ok
      ? parseReadingFontSize(fontSizeRead.raw)
      : this.readingFontSize;
    applyReadingFontSizeToDocument(this.readingFontSize);

    const widthRead = safeReadKey(this.storage, FEED_COLUMN_WIDTH_STORAGE_KEY);
    this.feedColumnWidth = widthRead.ok
      ? parseFeedColumnWidth(widthRead.raw)
      : this.feedColumnWidth;
    applyFeedColumnWidthToDocument(this.feedColumnWidth);

    const notifEnabledRead = safeReadKey(
      this.storage,
      NOTIFICATIONS_ENABLED_STORAGE_KEY,
    );
    if (notifEnabledRead.ok) {
      this.notificationsEnabled = parseBooleanPreference(
        notifEnabledRead.raw,
        false,
      );
    }

    const notifSoundRead = safeReadKey(
      this.storage,
      NOTIFICATIONS_SOUND_STORAGE_KEY,
    );
    if (notifSoundRead.ok) {
      this.notificationsSound = parseBooleanPreference(notifSoundRead.raw, false);
    }

    const modesRead = safeReadKey(this.storage, DEFAULT_ACCESS_MODES_STORAGE_KEY);
    if (modesRead.ok) {
      this.harnessDefaultModes = parseStringRecord(modesRead.raw);
    }

    const rulesRead = safeReadKey(this.storage, PERMISSION_RULES_STORAGE_KEY);
    if (rulesRead.ok) {
      this.permissionRules = parsePermissionRules(rulesRead.raw);
    }

    const aliasesRead = safeReadKey(this.storage, NODE_ALIASES_STORAGE_KEY);
    if (aliasesRead.ok) {
      this.nodeAliases = parseStringRecord(aliasesRead.raw);
    }
  }

  async loadNodeSettings(
    nodeId: string,
    api: NodeSettingsSyncApi,
    _options?: { readonly forceOverwrite?: boolean },
  ): Promise<boolean> {
    if (!api.getNodeSettings) return false;
    const epoch = ++this.serverSyncEpoch;
    const nodeChanged = this.serverSyncNodeId !== nodeId;
    this.serverSyncApi = api;
    this.serverSyncNodeId = nodeId;
    if (nodeChanged) {
      this.serverSyncLoaded = false;
      this.serverSyncVersion = 0;
      this.serverSyncConflict = false;
      this.suppressServerSave = true;
      try {
        this.permissionRules = {};
        this.autoRenameEditSeq += 1;
        this.autoRename = undefined;
        this.lastSyncedAutoRename = undefined;
        this.nodeIdentityEditSeq += 1;
        this.nodeDisplayName = "";
        this.nodeIcon = "";
        this.lastSyncedNodeDisplayName = "";
        this.lastSyncedNodeIcon = "";
        this.nodeColor = "";
        this.lastSyncedNodeColor = "";
        this.newSessionDefaultsEditSeq += 1;
        this.newSessionDefaults = undefined;
        this.lastSyncedNewSessionDefaults = undefined;
        this.triggerModelEditSeq += 1;
        this.triggerModel = undefined;
        this.lastSyncedTriggerModel = undefined;
      } finally {
        this.suppressServerSave = false;
      }
    }
    this.serverLoadInFlight = true;
    this.activeSaveEpoch = null;
    this.activeSavePromise = null;
    this.dirtyDuringLoad = Object.create(null);
    this.pendingHarnessModeOps = Object.create(null);
    this.pendingRuleOps = [];
    this.serverSavePending = false;
    this.serverSyncBusy = true;
    this.serverSyncError = null;
    const loadPromise = (async (): Promise<boolean> => {
      try {
        const res = await api.getNodeSettings!(nodeId);
        if (epoch !== this.serverSyncEpoch) return false;
        this.serverLoadInFlight = false;
        this.serverSyncVersion = res.version;
        this.serverSyncLoaded = true;
        this.serverSyncConflict = false;
        this.serverSyncError = null;
        // Preserve edits performed *after* this load/reload started (including during forceOverwrite reload).
        const dirtyKeys = this.dirtyDuringLoad;
        const modeOps = this.pendingHarnessModeOps;
        const ruleOps = this.pendingRuleOps;
        const hasModeOps = Object.keys(modeOps).length > 0;
        const hadLocalEditsDuringLoad =
          Object.keys(dirtyKeys).length > 0 || hasModeOps || ruleOps.length > 0;
        this.dirtyDuringLoad = Object.create(null);
        this.pendingHarnessModeOps = Object.create(null);
        this.pendingRuleOps = [];
        if (res.version > 0) {
          this.applyServerSettingsSnapshot(res.settings, dirtyKeys);
        } else {
          // Fresh v0 node must never inherit stale cached rules or auto-rename config from a previous node.
          if (!dirtyKeys.autoRename) {
            this.autoRenameEditSeq += 1;
            this.autoRename = undefined;
            this.lastSyncedAutoRename = undefined;
          }
          if (!dirtyKeys.nodeIdentity) {
            this.nodeIdentityEditSeq += 1;
            this.nodeDisplayName = "";
            this.nodeIcon = "";
            this.lastSyncedNodeDisplayName = "";
            this.lastSyncedNodeIcon = "";
            this.nodeColor = "";
            this.lastSyncedNodeColor = "";
          }
          if (!dirtyKeys.newSessionDefaults) {
            this.newSessionDefaultsEditSeq += 1;
            this.newSessionDefaults = undefined;
            this.lastSyncedNewSessionDefaults = undefined;
          }
          if (!dirtyKeys.triggerModel) {
            this.triggerModelEditSeq += 1;
            this.triggerModel = undefined;
            this.lastSyncedTriggerModel = undefined;
          }
          if (!dirtyKeys.permissionRules) {
            this.suppressServerSave = true;
            try {
              this.setPermissionRules({});
            } finally {
              this.suppressServerSave = false;
            }
          }
        }
        if (hasModeOps && !dirtyKeys.harnessDefaultModes) {
          this.suppressServerSave = true;
          try {
            for (const [harness, mode] of Object.entries(modeOps)) {
              this.setHarnessDefaultMode(harness, mode);
            }
          } finally {
            this.suppressServerSave = false;
          }
        }
        if (ruleOps.length > 0 && !dirtyKeys.permissionRules) {
          this.suppressServerSave = true;
          try {
            for (const op of ruleOps) {
              if (op.op === "add") {
                this.addPermissionRule(op.harness, op.kind, op.pattern);
              } else {
                this.removePermissionRule(op.harness, op.kind, op.pattern);
              }
            }
          } finally {
            this.suppressServerSave = false;
          }
        }
        if (hadLocalEditsDuringLoad) {
          this.scheduleServerSave();
        }
        return true;
      } catch (err) {
        if (epoch !== this.serverSyncEpoch) return false;
        this.serverLoadInFlight = false;
        this.dirtyDuringLoad = Object.create(null);
        this.pendingHarnessModeOps = Object.create(null);
        this.pendingRuleOps = [];
        this.serverSyncError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось загрузить настройки узла.";
        return false;
      } finally {
        if (epoch === this.serverSyncEpoch) {
          this.activeLoadPromise = null;
          this.serverLoadInFlight = false;
          if (this.activeSaveEpoch !== epoch) {
            this.serverSyncBusy = false;
          }
        }
      }
    })();
    this.activeLoadPromise = loadPromise;
    return loadPromise;
  }

  async reloadNodeSettings(): Promise<boolean> {
    if (!this.serverSyncNodeId || !this.serverSyncApi) return false;
    return this.loadNodeSettings(this.serverSyncNodeId, this.serverSyncApi, {
      forceOverwrite: true,
    });
  }

  private markDirtyIfLoading(field: LocalPreferenceFieldId): void {
    if (!this.suppressServerSave && this.serverLoadInFlight) {
      this.dirtyDuringLoad[field] = true;
    }
  }

  private buildServerSettingsPayload(): Schemas["NodeSettings"] {
    const permissionRules: Record<string, { allow: string[]; deny: string[] }> = {};
    for (const [harness, entry] of Object.entries(this.permissionRules)) {
      if (entry.allow.length === 0 && entry.deny.length === 0) continue;
      permissionRules[harness] = {
        allow: [...entry.allow],
        deny: [...entry.deny],
      };
    }
    return {
      busySubmitMode: this.busySubmitMode,
      actionGroupDefault: this.actionGroupDefault,
      readingFont: this.readingFont,
      readingFontSize: this.readingFontSize,
      ...(this.nodeDisplayName ? { nodeDisplayName: this.nodeDisplayName } : {}),
      ...(this.nodeIcon ? { nodeIcon: this.nodeIcon } : {}),
      ...(this.nodeColor ? { nodeColor: this.nodeColor } : {}),
      feedColumnWidth: this.feedColumnWidth,
      notificationsEnabled: this.notificationsEnabled,
      notificationsSound: this.notificationsSound,
      ...(isDefaultNotificationEvents(this.notificationEvents)
        ? {}
        : { notificationEvents: { ...this.notificationEvents } }),
      harnessDefaultModes: { ...this.harnessDefaultModes },
      permissionRules,
      ...(this.autoRename ? { autoRename: { ...this.autoRename } } : {}),
      ...(this.newSessionDefaults
        ? { newSessionDefaults: { ...this.newSessionDefaults } }
        : {}),
      ...(this.triggerModel ? { triggerModel: { ...this.triggerModel } } : {}),
    };
  }

  private applyServerSettingsSnapshot(
    settings: Schemas["NodeSettings"],
    skipFields: Readonly<Record<string, true>> = Object.create(null),
  ): void {
    this.suppressServerSave = true;
    try {
      if (settings.busySubmitMode && !skipFields.busySubmitMode) {
        this.setBusySubmitMode(parseBusySubmitPreference(settings.busySubmitMode));
      }
      if (settings.actionGroupDefault && !skipFields.actionGroupDefault) {
        this.setActionGroupDefault(
          parseActionGroupDefault(settings.actionGroupDefault),
        );
      }
      if (settings.readingFont && !skipFields.readingFont) {
        this.setReadingFont(parseReadingFont(settings.readingFont));
      }
      if (settings.readingFontSize !== undefined && !skipFields.readingFontSize) {
        this.setReadingFontSize(parseReadingFontSize(settings.readingFontSize));
      }
      const nextDisplayName =
        typeof settings.nodeDisplayName === "string"
          ? settings.nodeDisplayName.trim()
          : "";
      const nextNodeIcon = normalizeNodeIconId(settings.nodeIcon);
      const nextNodeColor = normalizeNodeColorId(settings.nodeColor);
      this.lastSyncedNodeDisplayName = nextDisplayName;
      this.lastSyncedNodeIcon = nextNodeIcon;
      this.lastSyncedNodeColor = nextNodeColor;
      if (!skipFields.nodeIdentity) {
        this.nodeIdentityEditSeq += 1;
        this.nodeDisplayName = nextDisplayName;
        this.nodeIcon = nextNodeIcon;
        this.nodeColor = nextNodeColor;
      }
      if (settings.feedColumnWidth && !skipFields.feedColumnWidth) {
        this.setFeedColumnWidth(parseFeedColumnWidth(settings.feedColumnWidth));
      }
      if (!skipFields.notificationsEnabled) {
        this.setNotificationsEnabled(Boolean(settings.notificationsEnabled));
      }
      if (!skipFields.notificationsSound) {
        this.setNotificationsSound(Boolean(settings.notificationsSound));
      }
      if (!skipFields.notificationEvents) {
        this.setNotificationEvents(normalizeNotificationEvents(settings.notificationEvents));
      }
      if (!skipFields.harnessDefaultModes) {
        this.setHarnessDefaultModes(settings.harnessDefaultModes ?? {});
      }
      if (!skipFields.permissionRules) {
        this.setPermissionRules(
          normalizePermissionRulesRecord(settings.permissionRules),
        );
      }
      const normalizedAutoRename = normalizeAutoRenameSettings(settings.autoRename);
      this.lastSyncedAutoRename = normalizedAutoRename;
      if (!skipFields.autoRename) {
        this.autoRenameEditSeq += 1;
        this.autoRename = cloneAutoRename(normalizedAutoRename);
      }
      const normalizedDefaults = normalizeNewSessionDefaults(settings.newSessionDefaults);
      this.lastSyncedNewSessionDefaults = normalizedDefaults;
      if (!skipFields.newSessionDefaults) {
        this.newSessionDefaultsEditSeq += 1;
        this.newSessionDefaults = cloneNewSessionDefaults(normalizedDefaults);
      }
      const normalizedTriggerModel = normalizeTriggerModel(settings.triggerModel);
      this.lastSyncedTriggerModel = normalizedTriggerModel;
      if (!skipFields.triggerModel) {
        this.triggerModelEditSeq += 1;
        this.triggerModel = cloneTriggerModel(normalizedTriggerModel);
      }
    } finally {
      this.suppressServerSave = false;
    }
  }

  private enqueueServerSave(): Promise<void> | null {
    if (
      this.suppressServerSave ||
      !this.serverSyncLoaded ||
      this.serverLoadInFlight ||
      !this.serverSyncNodeId ||
      !this.serverSyncApi?.updateNodeSettings ||
      this.serverSyncConflict
    ) {
      return null;
    }
    if (this.activeSaveEpoch === this.serverSyncEpoch && this.activeSavePromise) {
      this.serverSavePending = true;
      return this.activeSavePromise;
    }
    const promise = this.flushServerSave(this.serverSyncEpoch);
    this.activeSavePromise = promise;
    void promise.finally(() => {
      if (this.activeSavePromise === promise) {
        this.activeSavePromise = null;
      }
    });
    return promise;
  }

  private scheduleServerSave(): void {
    void this.enqueueServerSave();
  }

  private async flushServerSave(epoch: number): Promise<void> {
    if (
      epoch !== this.serverSyncEpoch ||
      !this.serverSyncNodeId ||
      !this.serverSyncApi?.updateNodeSettings ||
      this.serverSyncConflict
    ) {
      return;
    }
    this.activeSaveEpoch = epoch;
    this.serverSyncBusy = true;
    try {
      do {
        this.serverSavePending = false;
        const nodeId: string | null = this.serverSyncNodeId;
        if (!nodeId || epoch !== this.serverSyncEpoch) break;
        const expectedVersion = this.serverSyncVersion;
        const settings = this.buildServerSettingsPayload();
        const res = await this.serverSyncApi.updateNodeSettings(nodeId, {
          expectedVersion,
          settings,
        });
        if (epoch !== this.serverSyncEpoch || this.serverSyncNodeId !== nodeId) {
          break;
        }
        this.serverSyncVersion = res.version;
        this.lastSyncedAutoRename = normalizeAutoRenameSettings(
          res.settings?.autoRename ?? settings.autoRename,
        );
        this.lastSyncedNodeDisplayName =
          typeof (res.settings?.nodeDisplayName ?? settings.nodeDisplayName) === "string"
            ? String(res.settings?.nodeDisplayName ?? settings.nodeDisplayName).trim()
            : "";
        this.lastSyncedNodeIcon = normalizeNodeIconId(
          res.settings?.nodeIcon ?? settings.nodeIcon,
        );
        this.lastSyncedNodeColor = normalizeNodeColorId(
          res.settings?.nodeColor ?? settings.nodeColor,
        );
        this.lastSyncedNewSessionDefaults = normalizeNewSessionDefaults(
          res.settings?.newSessionDefaults ?? settings.newSessionDefaults,
        );
        this.lastSyncedTriggerModel = normalizeTriggerModel(
          res.settings?.triggerModel ?? settings.triggerModel,
        );
        this.serverSyncConflict = false;
        this.serverSyncError = null;
      } while (
        this.serverSavePending &&
        !this.serverSyncConflict &&
        epoch === this.serverSyncEpoch
      );
    } catch (err) {
      if (epoch !== this.serverSyncEpoch) {
        return;
      }
      if (err instanceof ApiError && err.status === 409) {
        this.serverSyncConflict = true;
        this.serverSyncError =
          "Настройки на узле изменены в другом браузере. Обновите их с узла, чтобы продолжить синхронизацию.";
      } else {
        this.serverSyncError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось синхронизировать настройки с узлом.";
      }
    } finally {
      if (this.activeSaveEpoch === epoch) {
        this.activeSaveEpoch = null;
        if (epoch === this.serverSyncEpoch && !this.serverLoadInFlight) {
          this.serverSyncBusy = false;
        }
      }
    }
  }

  /**
   * Runs one optimistic node-settings edit through the serialized CAS save
   * loop shared by all node settings, so concurrent preference writes never
   * race `serverSyncVersion` or wipe each other's fields. `apply` sets the
   * optimistic state and returns a rollback used when the save fails.
   */
  private async saveServerEdit(
    apply: () => () => void,
    failureMessage: string,
  ): Promise<AutoRenameSaveResult> {
    const initialNodeId = this.serverSyncNodeId;
    let lastAwaitedLoad: Promise<boolean> | null = null;
    let lastLoadOk = true;
    while (
      this.activeLoadPromise &&
      this.activeLoadPromise !== lastAwaitedLoad
    ) {
      lastAwaitedLoad = this.activeLoadPromise;
      lastLoadOk = await lastAwaitedLoad;
      if (initialNodeId !== null && this.serverSyncNodeId !== initialNodeId) {
        return { ok: false, error: "Настройки узла были перезагружены." };
      }
    }
    if (!lastLoadOk) {
      return {
        ok: false,
        error: this.serverSyncError ?? "Не удалось загрузить настройки узла.",
      };
    }
    if (
      !this.serverSyncLoaded ||
      this.serverLoadInFlight ||
      !this.serverSyncNodeId ||
      !this.serverSyncApi?.updateNodeSettings
    ) {
      return {
        ok: false,
        error: this.serverSyncError ?? "Настройки узла ещё не загружены.",
      };
    }
    if (this.serverSyncConflict) {
      return {
        ok: false,
        conflict: true,
        error:
          this.serverSyncError ??
          "Настройки на узле изменены в другом браузере. Обновите их с узла, чтобы продолжить синхронизацию.",
      };
    }

    const epoch = this.serverSyncEpoch;
    const rollback = apply();
    this.serverSyncError = null;

    const savePromise = this.enqueueServerSave();
    if (!savePromise) {
      rollback();
      return {
        ok: false,
        conflict: this.serverSyncConflict,
        error: this.serverSyncError ?? failureMessage,
      };
    }
    await savePromise;

    if (epoch !== this.serverSyncEpoch) {
      return { ok: false, error: "Настройки узла были перезагружены." };
    }
    if (this.serverSyncConflict || this.serverSyncError) {
      rollback();
      return {
        ok: false,
        conflict: this.serverSyncConflict,
        error: this.serverSyncError ?? failureMessage,
      };
    }
    return { ok: true };
  }

  /** Updates the owning local node's auto-rename settings. */
  setAutoRename(
    next: Schemas["AutoRenameSettings"] | null | undefined,
  ): Promise<AutoRenameSaveResult> {
    const normalized = normalizeAutoRenameSettings(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.autoRenameEditSeq;
      this.autoRename = cloneAutoRename(normalized);
      return () => {
        if (this.autoRenameEditSeq === editSeq) {
          this.autoRename = cloneAutoRename(this.lastSyncedAutoRename);
        }
      };
    }, "Не удалось сохранить настройки автопереименования.");
  }

  /** Updates the owning local node's preferred harness/model for new sessions. */
  setNewSessionDefaults(
    next: Schemas["NewSessionDefaults"] | null | undefined,
  ): Promise<AutoRenameSaveResult> {
    const normalized = normalizeNewSessionDefaults(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.newSessionDefaultsEditSeq;
      this.newSessionDefaults = cloneNewSessionDefaults(normalized);
      return () => {
        if (this.newSessionDefaultsEditSeq === editSeq) {
          this.newSessionDefaults = cloneNewSessionDefaults(
            this.lastSyncedNewSessionDefaults,
          );
        }
      };
    }, "Не удалось сохранить умолчания новой сессии.");
  }

  /** Updates the owning local node's preferred one-shot model for trigger evaluation. */
  setTriggerModel(
    next: Schemas["TriggerModel"] | null | undefined,
  ): Promise<AutoRenameSaveResult> {
    const normalized = normalizeTriggerModel(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.triggerModelEditSeq;
      this.triggerModel = cloneTriggerModel(normalized);
      return () => {
        if (this.triggerModelEditSeq === editSeq) {
          this.triggerModel = cloneTriggerModel(this.lastSyncedTriggerModel);
        }
      };
    }, "Не удалось сохранить модель для триггеров.");
  }

  setNodeIdentity(next: {
    readonly displayName?: string;
    readonly icon?: NodeIconId | "";
    readonly color?: NodeColorId | "";
  }): Promise<AutoRenameSaveResult> {
    return this.saveServerEdit(() => {
      const editSeq = ++this.nodeIdentityEditSeq;
      if (next.displayName !== undefined) {
        this.nodeDisplayName = next.displayName.trim();
      }
      if (next.icon !== undefined) {
        this.nodeIcon = normalizeNodeIconId(next.icon);
      }
      if (next.color !== undefined) {
        this.nodeColor = normalizeNodeColorId(next.color);
      }
      return () => {
        if (this.nodeIdentityEditSeq === editSeq) {
          this.nodeDisplayName = this.lastSyncedNodeDisplayName;
          this.nodeIcon = this.lastSyncedNodeIcon;
          this.nodeColor = this.lastSyncedNodeColor;
        }
      };
    }, "Не удалось сохранить имя и иконку узла.");
  }

  setNotificationEvents(next: Partial<NotificationEvents>): void {
    this.notificationEvents = normalizeNotificationEvents({
      ...this.notificationEvents,
      ...next,
    });
    this.markDirtyIfLoading("notificationEvents");
    this.scheduleServerSave();
  }

  setBusySubmitMode(next: BusySubmitPreference): void {
    const validated = parseBusySubmitPreference(next);
    this.busySubmitMode = validated;
    this.markDirtyIfLoading("busySubmitMode");
    this.persistValue(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, validated);
    this.scheduleServerSave();
  }

  setActionGroupDefault(next: ActionGroupDefaultPreference): void {
    const validated = parseActionGroupDefault(next);
    this.actionGroupDefault = validated;
    this.markDirtyIfLoading("actionGroupDefault");
    this.persistValue(ACTION_GROUP_DEFAULT_STORAGE_KEY, validated);
    this.scheduleServerSave();
  }

  setReadingFont(next: ReadingFontPreference): void {
    const validated = parseReadingFont(next);
    this.readingFont = validated;
    applyReadingFontToDocument(validated);
    this.markDirtyIfLoading("readingFont");
    this.persistValue(READING_FONT_STORAGE_KEY, validated);
    this.scheduleServerSave();
  }

  setReadingFontSize(next: ReadingFontSizePreference): void {
    const validated = parseReadingFontSize(next);
    this.readingFontSize = validated;
    applyReadingFontSizeToDocument(validated);
    this.markDirtyIfLoading("readingFontSize");
    this.persistValue(READING_FONT_SIZE_STORAGE_KEY, String(validated));
    this.scheduleServerSave();
  }

  setFeedColumnWidth(next: FeedColumnWidthPreference): void {
    const validated = parseFeedColumnWidth(next);
    this.feedColumnWidth = validated;
    applyFeedColumnWidthToDocument(validated);
    this.markDirtyIfLoading("feedColumnWidth");
    this.persistValue(FEED_COLUMN_WIDTH_STORAGE_KEY, validated);
    this.scheduleServerSave();
  }

  setNotificationsEnabled(next: boolean): void {
    const normalized = Boolean(next);
    this.notificationsEnabled = normalized;
    this.markDirtyIfLoading("notificationsEnabled");
    this.persistValue(
      NOTIFICATIONS_ENABLED_STORAGE_KEY,
      normalized ? "true" : "false",
    );
    this.scheduleServerSave();
  }

  setNotificationsSound(next: boolean): void {
    const normalized = Boolean(next);
    this.notificationsSound = normalized;
    this.markDirtyIfLoading("notificationsSound");
    this.persistValue(
      NOTIFICATIONS_SOUND_STORAGE_KEY,
      normalized ? "true" : "false",
    );
    this.scheduleServerSave();
  }

  setHarnessDefaultMode(harness: string, mode: string): void {
    const trimmed = mode.trim();
    const next = { ...this.harnessDefaultModes };
    if (trimmed) {
      next[harness] = trimmed;
    } else {
      delete next[harness];
    }
    if (!this.suppressServerSave && this.serverLoadInFlight) {
      this.pendingHarnessModeOps[harness] = trimmed;
    }
    this.applyHarnessDefaultModesState(next, false);
  }

  private applyHarnessDefaultModesState(
    nextModes: Readonly<Record<string, string>>,
    markFullDirty: boolean,
  ): void {
    const cleaned: Record<string, string> = {};
    for (const [key, val] of Object.entries(nextModes)) {
      const trimmed = val.trim();
      if (trimmed) {
        cleaned[key] = trimmed;
      }
    }
    this.harnessDefaultModes = cleaned;
    if (markFullDirty) {
      this.markDirtyIfLoading("harnessDefaultModes");
      if (!this.suppressServerSave && this.serverLoadInFlight) {
        this.pendingHarnessModeOps = Object.create(null);
      }
    }
    this.persistValue(DEFAULT_ACCESS_MODES_STORAGE_KEY, serializeStringRecord(cleaned));
    this.scheduleServerSave();
  }

  setHarnessDefaultModes(nextModes: Readonly<Record<string, string>>): void {
    this.applyHarnessDefaultModesState(nextModes, true);
  }

  private applyPermissionRulesState(
    nextRules: Readonly<Record<string, HarnessPermissionRules>>,
    markFullDirty: boolean,
  ): void {
    const normalized = normalizePermissionRulesRecord(nextRules);
    this.permissionRules = normalized;
    if (markFullDirty) {
      this.markDirtyIfLoading("permissionRules");
      if (!this.suppressServerSave && this.serverLoadInFlight) {
        this.pendingRuleOps = [];
      }
    }
    this.persistValue(
      PERMISSION_RULES_STORAGE_KEY,
      serializePermissionRules(normalized),
    );
    this.scheduleServerSave();
  }

  setPermissionRules(
    nextRules: Readonly<Record<string, HarnessPermissionRules>>,
  ): void {
    this.applyPermissionRulesState(nextRules, true);
  }

  addPermissionRule(
    harness: string,
    kind: "allow" | "deny",
    pattern: string,
  ): boolean {
    const key = harness.trim().toLowerCase();
    const trimmed = pattern.trim();
    if (!key || !trimmed) return false;
    const current = this.permissionRules[key] ?? { allow: [], deny: [] };
    const list = kind === "allow" ? current.allow : current.deny;
    if (list.includes(trimmed)) return false;
    const updated: HarnessPermissionRules =
      kind === "allow"
        ? { allow: [...current.allow, trimmed], deny: [...current.deny] }
        : { allow: [...current.allow], deny: [...current.deny, trimmed] };
    if (!this.suppressServerSave && this.serverLoadInFlight) {
      this.pendingRuleOps.push({ op: "add", harness: key, kind, pattern: trimmed });
    }
    this.applyPermissionRulesState({ ...this.permissionRules, [key]: updated }, false);
    return true;
  }

  removePermissionRule(
    harness: string,
    kind: "allow" | "deny",
    pattern: string,
  ): boolean {
    const key = harness.trim().toLowerCase();
    const current = this.permissionRules[key];
    if (!current) return false;
    const nextAllow =
      kind === "allow"
        ? current.allow.filter((item) => item !== pattern)
        : [...current.allow];
    const nextDeny =
      kind === "deny"
        ? current.deny.filter((item) => item !== pattern)
        : [...current.deny];
    if (
      nextAllow.length === current.allow.length &&
      nextDeny.length === current.deny.length
    ) {
      return false;
    }
    const next = { ...this.permissionRules };
    if (nextAllow.length === 0 && nextDeny.length === 0) {
      delete next[key];
    } else {
      next[key] = { allow: nextAllow, deny: nextDeny };
    }
    if (!this.suppressServerSave && this.serverLoadInFlight) {
      this.pendingRuleOps.push({ op: "remove", harness: key, kind, pattern });
    }
    this.applyPermissionRulesState(next, false);
    return true;
  }

  getNodeDisplayName(
    node: Pick<NodeInfo, "nodeId" | "name"> & { readonly displayName?: string },
  ): string {
    return (
      node.displayName?.trim() ||
      this.nodeAliases[node.nodeId]?.trim() ||
      node.name
    );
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
      changes = [];
      if (this.busySubmitMode !== DEFAULT_BUSY_SUBMIT_PREFERENCE) {
        changes.push({
          field: "busySubmitMode",
          label: "Отправка во время работы",
          previousValue: this.busySubmitMode,
          nextValue: DEFAULT_BUSY_SUBMIT_PREFERENCE,
        });
      }
      if (this.notificationsEnabled) {
        changes.push({
          field: "notificationsEnabled",
          label: "Уведомления в фоне",
          previousValue: "true",
          nextValue: "false",
        });
      }
      if (!isDefaultNotificationEvents(this.notificationEvents)) {
        changes.push({
          field: "notificationEvents",
          label: "О чём сообщать",
          previousValue: serializeNotificationEvents(this.notificationEvents),
          nextValue: serializeNotificationEvents(DEFAULT_NOTIFICATION_EVENTS),
        });
      }
      if (this.notificationsSound) {
        changes.push({
          field: "notificationsSound",
          label: "Тихий звук уведомлений",
          previousValue: "true",
          nextValue: "false",
        });
      }
    } else if (sectionId === "session") {
      changes = [];
      const currentSerialized = serializeStringRecord(this.harnessDefaultModes);
      if (currentSerialized !== "{}") {
        changes.push({
          field: "harnessDefaultModes",
          label: "Режимы доступа для новых сессий",
          previousValue: currentSerialized,
          nextValue: "{}",
        });
      }
      const currentRulesSerialized = serializePermissionRules(this.permissionRules);
      if (currentRulesSerialized !== "{}") {
        changes.push({
          field: "permissionRules",
          label: "Правила разрешений (allow / deny)",
          previousValue: currentRulesSerialized,
          nextValue: "{}",
        });
      }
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
      if (this.readingFontSize !== DEFAULT_READING_FONT_SIZE_PREFERENCE) {
        changes.push({
          field: "readingFontSize",
          label: "Размер шрифта ответов",
          previousValue: String(this.readingFontSize),
          nextValue: String(DEFAULT_READING_FONT_SIZE_PREFERENCE),
        });
      }
      if (this.feedColumnWidth !== DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE) {
        changes.push({
          field: "feedColumnWidth",
          label: "Ширина колонки ленты",
          previousValue: this.feedColumnWidth,
          nextValue: DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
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
      } else if (change.field === "readingFontSize") {
        this.setReadingFontSize(DEFAULT_READING_FONT_SIZE_PREFERENCE);
      } else if (change.field === "feedColumnWidth") {
        this.setFeedColumnWidth(DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE);
      } else if (change.field === "notificationsEnabled") {
        this.setNotificationsEnabled(false);
      } else if (change.field === "notificationEvents") {
        this.setNotificationEvents({ ...DEFAULT_NOTIFICATION_EVENTS });
      } else if (change.field === "notificationsSound") {
        this.setNotificationsSound(false);
      } else if (change.field === "harnessDefaultModes") {
        this.setHarnessDefaultModes({});
      } else if (change.field === "permissionRules") {
        this.setPermissionRules({});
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
    if (spec.field === "readingFontSize") {
      const ok = this.tryRestoreReadingFontSize(
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    if (spec.field === "feedColumnWidth") {
      const ok = this.tryRestoreFeedColumnWidth(
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    if (spec.field === "notificationsEnabled") {
      const ok = this.tryRestoreBooleanPreference(
        NOTIFICATIONS_ENABLED_STORAGE_KEY,
        () => this.notificationsEnabled,
        (v) => {
          this.notificationsEnabled = v;
        },
        (v) => this.setNotificationsEnabled(v),
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    if (spec.field === "notificationEvents") {
      if (!notificationEventsEqual(this.notificationEvents, spec.expectedValue)) {
        return { restored: false, conflict: true };
      }
      this.setNotificationEvents(spec.previousValue);
      return { restored: true, conflict: false };
    }
    if (spec.field === "notificationsSound") {
      const ok = this.tryRestoreBooleanPreference(
        NOTIFICATIONS_SOUND_STORAGE_KEY,
        () => this.notificationsSound,
        (v) => {
          this.notificationsSound = v;
        },
        (v) => this.setNotificationsSound(v),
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
      } else if (change.field === "readingFontSize") {
        if (
          this.tryRestoreReadingFontSize(
            parseReadingFontSize(change.nextValue),
            parseReadingFontSize(change.previousValue),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "feedColumnWidth") {
        if (
          this.tryRestoreFeedColumnWidth(
            parseFeedColumnWidth(change.nextValue),
            parseFeedColumnWidth(change.previousValue),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "notificationsEnabled") {
        if (
          this.tryRestoreBooleanPreference(
            NOTIFICATIONS_ENABLED_STORAGE_KEY,
            () => this.notificationsEnabled,
            (v) => {
              this.notificationsEnabled = v;
            },
            (v) => this.setNotificationsEnabled(v),
            parseBooleanPreference(change.nextValue, false),
            parseBooleanPreference(change.previousValue, false),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "notificationEvents") {
        const expected = parseNotificationEvents(change.nextValue);
        const previous = parseNotificationEvents(change.previousValue);
        if (notificationEventsEqual(this.notificationEvents, expected)) {
          this.setNotificationEvents(previous);
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "notificationsSound") {
        if (
          this.tryRestoreBooleanPreference(
            NOTIFICATIONS_SOUND_STORAGE_KEY,
            () => this.notificationsSound,
            (v) => {
              this.notificationsSound = v;
            },
            (v) => this.setNotificationsSound(v),
            parseBooleanPreference(change.nextValue, false),
            parseBooleanPreference(change.previousValue, false),
          )
        ) {
          restored.push(change.field);
        } else {
          skippedConcurrent.push(change.field);
        }
      } else if (change.field === "permissionRules") {
        const persisted = safeReadKey(this.storage, PERMISSION_RULES_STORAGE_KEY);
        const livePersisted = persisted.ok
          ? parsePermissionRules(persisted.raw)
          : this.permissionRules;
        const liveMemorySerialized = serializePermissionRules(this.permissionRules);
        const livePersistedSerialized = serializePermissionRules(livePersisted);
        const expectedSerialized = serializePermissionRules(
          parsePermissionRules(change.nextValue),
        );
        if (
          liveMemorySerialized !== expectedSerialized ||
          livePersistedSerialized !== expectedSerialized
        ) {
          if (persisted.ok && livePersistedSerialized !== liveMemorySerialized) {
            this.permissionRules = livePersisted;
          }
          skippedConcurrent.push(change.field);
          continue;
        }
        this.setPermissionRules(parsePermissionRules(change.previousValue));
        restored.push(change.field);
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

  private tryRestoreReadingFontSize(
    expectedValue: ReadingFontSizePreference,
    previousValue: ReadingFontSizePreference,
  ): boolean {
    const persisted = safeReadKey(this.storage, READING_FONT_SIZE_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseReadingFontSize(persisted.raw)
      : this.readingFontSize;
    if (
      this.readingFontSize !== expectedValue ||
      livePersisted !== expectedValue
    ) {
      if (persisted.ok && livePersisted !== this.readingFontSize) {
        this.readingFontSize = livePersisted;
        applyReadingFontSizeToDocument(livePersisted);
      }
      return false;
    }
    this.setReadingFontSize(previousValue);
    return true;
  }

  private tryRestoreFeedColumnWidth(
    expectedValue: FeedColumnWidthPreference,
    previousValue: FeedColumnWidthPreference,
  ): boolean {
    const persisted = safeReadKey(this.storage, FEED_COLUMN_WIDTH_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseFeedColumnWidth(persisted.raw)
      : this.feedColumnWidth;
    if (
      this.feedColumnWidth !== expectedValue ||
      livePersisted !== expectedValue
    ) {
      if (persisted.ok && livePersisted !== this.feedColumnWidth) {
        this.feedColumnWidth = livePersisted;
        applyFeedColumnWidthToDocument(livePersisted);
      }
      return false;
    }
    this.setFeedColumnWidth(previousValue);
    return true;
  }

  private tryRestoreBooleanPreference(
    key: string,
    getCurrent: () => boolean,
    applyMemoryOnly: (next: boolean) => void,
    applyValue: (next: boolean) => void,
    expectedValue: boolean,
    previousValue: boolean,
  ): boolean {
    const persisted = safeReadKey(this.storage, key);
    const current = getCurrent();
    const livePersisted = persisted.ok
      ? parseBooleanPreference(persisted.raw, false)
      : current;
    if (current !== expectedValue || livePersisted !== expectedValue) {
      if (persisted.ok && livePersisted !== current) {
        applyMemoryOnly(livePersisted);
      }
      return false;
    }
    applyValue(previousValue);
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
