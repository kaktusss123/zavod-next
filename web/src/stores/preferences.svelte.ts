import type { NodeInfo, Schemas } from "../gen/client.js";
import { ApiError } from "../lib/api.js";
import {
  DEFAULT_NOTIFICATION_EVENTS,
  type NotificationEvents,
  type NotificationScope,
} from "../lib/backgroundNotifications.js";
import type { MessageTimeFormat } from "../lib/deliveryPresentation.js";
import type { ImageOptimizePreset } from "../lib/imageOptimize.js";
import {
  normalizeNodeColorId,
  normalizeNodeIconId,
  type NodeColorId,
  type NodeIconId,
} from "../lib/nodeIcons.js";
import type { LocalPreferenceFieldId } from "../lib/settingsCatalog.js";
import type { InboxAdvanceScope } from "../lib/sidebarListView.js";
import type { VisualizationMode } from "../lib/visualization.js";

export type BusySubmitPreference = "steer" | "queue";
export type ActionGroupDefaultPreference = "collapsed" | "expanded";
export type ReadingFontPreference = "system" | "sans" | "mono";
export type ReadingFontSizePreference = number;
export type FeedColumnWidthPreference = "narrow" | "normal" | "wide" | "full";
export type VisualizationModePreference = VisualizationMode;
export type MessageTimeFormatPreference = MessageTimeFormat;
export type SubmitShortcutPreference = "enter" | "mod_enter";
export type InboxAdvanceScopePreference = InboxAdvanceScope;
export type ImageOptimizePresetPreference = ImageOptimizePreset;
export type NotificationScopePreference = NotificationScope;

export const MIN_READING_FONT_SIZE = 10;
export const MAX_READING_FONT_SIZE = 28;

export const MIN_SNOOZE_MORNING_HOUR = 5;
export const MAX_SNOOZE_MORNING_HOUR = 12;
export const DEFAULT_SNOOZE_MORNING_HOUR = 9;

export const MIN_SNOOZE_EVENING_HOUR = 15;
export const MAX_SNOOZE_EVENING_HOUR = 23;
export const DEFAULT_SNOOZE_EVENING_HOUR = 18;

export const MAX_AUTO_RENAME_STYLE_HINT_CHARS = 240;
export const MAX_PROJECT_ROOTS = 20;

export interface HarnessPermissionRules {
  readonly allow: readonly string[];
  readonly deny: readonly string[];
}

export interface NodeSettingsSaveResult {
  readonly ok: boolean;
  readonly conflict?: boolean;
  readonly error?: string;
}

export type AutoRenameSaveResult = NodeSettingsSaveResult;

function stripControlRunes(raw: string): string {
  let out = "";
  for (const ch of raw) {
    const code = ch.codePointAt(0) ?? 0;
    if (code < 0x20 || code === 0x7f) {
      out += " ";
    } else {
      out += ch;
    }
  }
  return out;
}

function sanitizeSingleLine(raw: unknown, maxRunes: number): string {
  if (typeof raw !== "string") return "";
  const compact = stripControlRunes(raw).replace(/\s+/g, " ").trim();
  if (!compact) return "";
  const runes = Array.from(compact);
  return runes.length > maxRunes ? runes.slice(0, maxRunes).join("").trim() : compact;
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
  const language =
    raw.language === "ru" || raw.language === "en" ? raw.language : undefined;
  const styleHint = sanitizeSingleLine(raw.styleHint, MAX_AUTO_RENAME_STYLE_HINT_CHARS);
  if (!enabled && !harness && !modelId && !thinkingLevel && !language && !styleHint) {
    return undefined;
  }
  return {
    enabled,
    ...(harness ? { harness } : {}),
    ...(modelId ? { modelId } : {}),
    ...(thinkingLevel ? { thinkingLevel } : {}),
    ...(language ? { language } : {}),
    ...(styleHint ? { styleHint } : {}),
  };
}

export function normalizeMCPSettings(
  raw: Schemas["MCPSettings"] | null | undefined,
): Schemas["MCPSettings"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const accessMode =
    raw.accessMode === "full" ||
    raw.accessMode === "read_only" ||
    raw.accessMode === "disabled"
      ? raw.accessMode
      : undefined;
  const subagentWakeMode =
    raw.subagentWakeMode === "steer" || raw.subagentWakeMode === "queue"
      ? raw.subagentWakeMode
      : undefined;
  if (!accessMode && !subagentWakeMode) return undefined;
  return {
    ...(accessMode ? { accessMode } : {}),
    ...(subagentWakeMode ? { subagentWakeMode } : {}),
  };
}

function cloneMCP(
  value: Schemas["MCPSettings"] | undefined,
): Schemas["MCPSettings"] | undefined {
  return value ? { ...value } : undefined;
}

export function normalizeWorkspaceSettings(
  raw: Schemas["WorkspaceSettings"] | null | undefined,
): Schemas["WorkspaceSettings"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const roots: string[] = [];
  if (Array.isArray(raw.projectRoots)) {
    const seen: Record<string, true> = Object.create(null);
    for (const item of raw.projectRoots) {
      if (typeof item !== "string") continue;
      const cleaned = stripControlRunes(item).trim();
      if (!cleaned || seen[cleaned]) continue;
      seen[cleaned] = true;
      roots.push(cleaned);
      if (roots.length >= MAX_PROJECT_ROOTS) break;
    }
  }
  const cloneTargetDir =
    typeof raw.cloneTargetDir === "string"
      ? stripControlRunes(raw.cloneTargetDir).trim()
      : "";
  const defaultGitMode =
    raw.defaultGitMode === "checkout" || raw.defaultGitMode === "worktree"
      ? raw.defaultGitMode
      : undefined;
  const syncReposCheckout =
    typeof raw.syncReposCheckout === "boolean" ? raw.syncReposCheckout : undefined;
  const syncReposWorktree =
    typeof raw.syncReposWorktree === "boolean" ? raw.syncReposWorktree : undefined;

  if (
    roots.length === 0 &&
    !cloneTargetDir &&
    !defaultGitMode &&
    syncReposCheckout === undefined &&
    syncReposWorktree === undefined
  ) {
    return undefined;
  }
  return {
    ...(roots.length > 0 ? { projectRoots: roots } : {}),
    ...(cloneTargetDir ? { cloneTargetDir } : {}),
    ...(defaultGitMode ? { defaultGitMode } : {}),
    ...(syncReposCheckout !== undefined ? { syncReposCheckout } : {}),
    ...(syncReposWorktree !== undefined ? { syncReposWorktree } : {}),
  };
}

function cloneWorkspace(
  value: Schemas["WorkspaceSettings"] | undefined,
): Schemas["WorkspaceSettings"] | undefined {
  if (!value) return undefined;
  return {
    ...value,
    ...(value.projectRoots ? { projectRoots: [...value.projectRoots] } : {}),
  };
}

export function normalizeRuntimeSettings(
  raw: Schemas["NodeRuntimeSettings"] | null | undefined,
): Schemas["NodeRuntimeSettings"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const idle =
    typeof raw.harnessIdleTimeoutMinutes === "number" &&
    Number.isInteger(raw.harnessIdleTimeoutMinutes) &&
    raw.harnessIdleTimeoutMinutes >= 0 &&
    raw.harnessIdleTimeoutMinutes <= 1440
      ? raw.harnessIdleTimeoutMinutes
      : undefined;
  const shareCodexAppServer =
    typeof raw.shareCodexAppServer === "boolean"
      ? raw.shareCodexAppServer
      : undefined;
  const coldDays =
    typeof raw.coldArchiveAgeDays === "number" &&
    Number.isInteger(raw.coldArchiveAgeDays) &&
    raw.coldArchiveAgeDays >= 0 &&
    raw.coldArchiveAgeDays <= 3650
      ? raw.coldArchiveAgeDays
      : undefined;
  if (
    idle === undefined &&
    shareCodexAppServer === undefined &&
    coldDays === undefined
  ) {
    return undefined;
  }
  return {
    ...(idle !== undefined ? { harnessIdleTimeoutMinutes: idle } : {}),
    ...(shareCodexAppServer !== undefined ? { shareCodexAppServer } : {}),
    ...(coldDays !== undefined ? { coldArchiveAgeDays: coldDays } : {}),
  };
}

function cloneRuntime(
  value: Schemas["NodeRuntimeSettings"] | undefined,
): Schemas["NodeRuntimeSettings"] | undefined {
  return value ? { ...value } : undefined;
}

export function normalizeUpdateSettings(
  raw: Schemas["NodeUpdateSettings"] | null | undefined,
): Schemas["NodeUpdateSettings"] | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const autoCheck =
    typeof raw.autoCheck === "boolean" ? raw.autoCheck : undefined;
  const autoResumeOnUpdate =
    typeof raw.autoResumeOnUpdate === "boolean"
      ? raw.autoResumeOnUpdate
      : undefined;
  if (autoCheck === undefined && autoResumeOnUpdate === undefined) {
    return undefined;
  }
  return {
    ...(autoCheck !== undefined ? { autoCheck } : {}),
    ...(autoResumeOnUpdate !== undefined ? { autoResumeOnUpdate } : {}),
  };
}

function cloneUpdateSettings(
  value: Schemas["NodeUpdateSettings"] | undefined,
): Schemas["NodeUpdateSettings"] | undefined {
  return value ? { ...value } : undefined;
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
    snoozeWoken:
      typeof raw.snoozeWoken === "boolean"
        ? raw.snoozeWoken
        : DEFAULT_NOTIFICATION_EVENTS.snoozeWoken,
  };
}

export function isDefaultNotificationEvents(events: NotificationEvents): boolean {
  return (
    events.waitingInput === DEFAULT_NOTIFICATION_EVENTS.waitingInput &&
    events.error === DEFAULT_NOTIFICATION_EVENTS.error &&
    events.turnCompleted === DEFAULT_NOTIFICATION_EVENTS.turnCompleted &&
    events.snoozeWoken === DEFAULT_NOTIFICATION_EVENTS.snoozeWoken
  );
}

export function notificationEventsEqual(
  a: NotificationEvents,
  b: NotificationEvents,
): boolean {
  return (
    a.waitingInput === b.waitingInput &&
    a.error === b.error &&
    a.turnCompleted === b.turnCompleted &&
    a.snoozeWoken === b.snoozeWoken
  );
}

export function serializeNotificationEvents(events: NotificationEvents): string {
  const normalized = normalizeNotificationEvents(events);
  return JSON.stringify({
    waitingInput: normalized.waitingInput,
    error: normalized.error,
    turnCompleted: normalized.turnCompleted,
    snoozeWoken: normalized.snoozeWoken,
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

// --- Browser-local storage keys & defaults ---
export const BUSY_SUBMIT_PREFERENCE_STORAGE_KEY = "zavod.busySubmitPreference.v1";
export const DEFAULT_BUSY_SUBMIT_PREFERENCE: BusySubmitPreference = "steer";

export const SUBMIT_SHORTCUT_STORAGE_KEY = "zavod:submit-shortcut";
export const DEFAULT_SUBMIT_SHORTCUT_PREFERENCE: SubmitShortcutPreference = "enter";

export const ARCHIVE_AUTO_ADVANCE_STORAGE_KEY = "zavod:archive-auto-advance";
export const DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE = true;

export const INBOX_ADVANCE_SCOPE_STORAGE_KEY = "zavod:inbox-advance-scope";
export const DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE: InboxAdvanceScopePreference = "all";

export const IMAGE_OPTIMIZE_PRESET_STORAGE_KEY = "zavod:image-optimize-preset";
export const DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE: ImageOptimizePresetPreference =
  "balanced";

export const ACTION_GROUP_DEFAULT_STORAGE_KEY = "zavod.actionGroupDefault.v1";
export const DEFAULT_ACTION_GROUP_PREFERENCE: ActionGroupDefaultPreference = "collapsed";

export const READING_FONT_STORAGE_KEY = "zavod:reading-font";
export const DEFAULT_READING_FONT_PREFERENCE: ReadingFontPreference = "system";

export const READING_FONT_SIZE_STORAGE_KEY = "zavod:reading-font-size";
export const DEFAULT_READING_FONT_SIZE_PREFERENCE: ReadingFontSizePreference = 15;

export const FEED_COLUMN_WIDTH_STORAGE_KEY = "zavod:feed-column-width";
export const DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE: FeedColumnWidthPreference = "normal";

export const VISUALIZATION_MODE_STORAGE_KEY = "zavod:visualization-mode";
export const DEFAULT_VISUALIZATION_MODE_PREFERENCE: VisualizationModePreference = "auto";

export const MESSAGE_TIME_FORMAT_STORAGE_KEY = "zavod:message-time-format";
export const DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE: MessageTimeFormatPreference =
  "relative";

export const SHOW_QUOTA_RINGS_STORAGE_KEY = "zavod:show-quota-rings";
export const DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE = true;

export const SHOW_CARD_PREVIEW_STORAGE_KEY = "zavod:show-card-preview";
export const DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE = true;

export const SHOW_CARD_STATUS_AGE_STORAGE_KEY = "zavod:show-card-status-age";
export const DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE = true;

export const NOTIFICATIONS_ENABLED_STORAGE_KEY = "zavod:notifications-enabled";
export const NOTIFICATIONS_SOUND_STORAGE_KEY = "zavod:notifications-sound";
export const NOTIFICATION_SCOPE_STORAGE_KEY = "zavod:notification-scope";
export const DEFAULT_NOTIFICATION_SCOPE_PREFERENCE: NotificationScopePreference =
  "background";
export const NOTIFICATION_EVENTS_STORAGE_KEY = "zavod:notification-events";
export const SNOOZE_MORNING_HOUR_STORAGE_KEY = "zavod:snooze-morning-hour";
export const SNOOZE_EVENING_HOUR_STORAGE_KEY = "zavod:snooze-evening-hour";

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

export type ResettableSettingsSectionId =
  | "delivery"
  | "display"
  | "notifications"
  | "session";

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
      readonly field: "submitShortcut";
      readonly previousValue: SubmitShortcutPreference;
      readonly expectedValue: SubmitShortcutPreference;
    }
  | {
      readonly field: "archiveAutoAdvance";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
    }
  | {
      readonly field: "inboxAdvanceScope";
      readonly previousValue: InboxAdvanceScopePreference;
      readonly expectedValue: InboxAdvanceScopePreference;
    }
  | {
      readonly field: "imageOptimizePreset";
      readonly previousValue: ImageOptimizePresetPreference;
      readonly expectedValue: ImageOptimizePresetPreference;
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
      readonly field: "visualizationMode";
      readonly previousValue: VisualizationModePreference;
      readonly expectedValue: VisualizationModePreference;
    }
  | {
      readonly field: "messageTimeFormat";
      readonly previousValue: MessageTimeFormatPreference;
      readonly expectedValue: MessageTimeFormatPreference;
    }
  | {
      readonly field: "showQuotaRings";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
    }
  | {
      readonly field: "showCardPreview";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
    }
  | {
      readonly field: "showCardStatusAge";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
    }
  | {
      readonly field: "notificationsEnabled";
      readonly previousValue: boolean;
      readonly expectedValue: boolean;
    }
  | {
      readonly field: "notificationScope";
      readonly previousValue: NotificationScopePreference;
      readonly expectedValue: NotificationScopePreference;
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
      readonly field: "snoozeMorningHour";
      readonly previousValue: number;
      readonly expectedValue: number;
    }
  | {
      readonly field: "snoozeEveningHour";
      readonly previousValue: number;
      readonly expectedValue: number;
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
  if (raw === "steer" || raw === "queue") return raw;
  return DEFAULT_BUSY_SUBMIT_PREFERENCE;
}

export function parseSubmitShortcut(
  raw: string | null | undefined,
): SubmitShortcutPreference {
  if (raw === "enter" || raw === "mod_enter") return raw;
  return DEFAULT_SUBMIT_SHORTCUT_PREFERENCE;
}

export function parseInboxAdvanceScope(
  raw: string | null | undefined,
): InboxAdvanceScopePreference {
  if (raw === "all" || raw === "attention_only") return raw;
  return DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE;
}

export function parseImageOptimizePreset(
  raw: string | null | undefined,
): ImageOptimizePresetPreference {
  if (raw === "balanced" || raw === "compact" || raw === "original") return raw;
  return DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE;
}

export function parseActionGroupDefault(
  raw: string | null | undefined,
): ActionGroupDefaultPreference {
  if (raw === "collapsed" || raw === "expanded") return raw;
  return DEFAULT_ACTION_GROUP_PREFERENCE;
}

export function parseReadingFont(
  raw: string | null | undefined,
): ReadingFontPreference {
  if (raw === "system" || raw === "sans" || raw === "mono") return raw;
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

export function parseVisualizationMode(
  raw: string | null | undefined,
): VisualizationModePreference {
  if (raw === "auto" || raw === "collapsed" || raw === "expanded") return raw;
  return DEFAULT_VISUALIZATION_MODE_PREFERENCE;
}

export function parseMessageTimeFormat(
  raw: string | null | undefined,
): MessageTimeFormatPreference {
  if (raw === "relative" || raw === "exact" || raw === "hidden") return raw;
  return DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE;
}

export function parseNotificationScope(
  raw: string | null | undefined,
): NotificationScopePreference {
  if (raw === "background" || raw === "background_or_inactive") return raw;
  return DEFAULT_NOTIFICATION_SCOPE_PREFERENCE;
}

export function parseSnoozeMorningHour(raw: string | number | null | undefined): number {
  const num = typeof raw === "number" ? raw : Number(String(raw ?? "").trim());
  if (
    Number.isInteger(num) &&
    num >= MIN_SNOOZE_MORNING_HOUR &&
    num <= MAX_SNOOZE_MORNING_HOUR
  ) {
    return num;
  }
  return DEFAULT_SNOOZE_MORNING_HOUR;
}

export function parseSnoozeEveningHour(raw: string | number | null | undefined): number {
  const num = typeof raw === "number" ? raw : Number(String(raw ?? "").trim());
  if (
    Number.isInteger(num) &&
    num >= MIN_SNOOZE_EVENING_HOUR &&
    num <= MAX_SNOOZE_EVENING_HOUR
  ) {
    return num;
  }
  return DEFAULT_SNOOZE_EVENING_HOUR;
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
  raw:
    | Readonly<
        Record<
          string,
          { readonly allow?: readonly string[]; readonly deny?: readonly string[] }
        >
      >
    | null
    | undefined,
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

function safeReadKey(
  storage: PreferencesStorage | null,
  key: string,
): {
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

function formatHourLabel(hour: number): string {
  return `${String(hour).padStart(2, "0")}:00`;
}

export function formatLocalPreferenceValue(
  field: LocalPreferenceFieldId,
  value: string,
): string {
  switch (field) {
    case "busySubmitMode":
      return value === "queue" ? "Поставить в очередь" : "Уточнить сейчас";
    case "submitShortcut":
      return value === "mod_enter" ? "⌘/Ctrl+Enter — отправить" : "Enter — отправить";
    case "archiveAutoAdvance":
      return value === "true" ? "Включён" : "Выключен";
    case "inboxAdvanceScope":
      return value === "attention_only"
        ? "Только ошибки и вопросы"
        : "Все из инбокса";
    case "imageOptimizePreset":
      if (value === "compact") return "Компактный";
      if (value === "original") return "Оригинал";
      return "Сбалансированный";
    case "readingFont":
      if (value === "sans") return "Avenir Next";
      if (value === "mono") return "Моноширинный";
      return "Системный";
    case "readingFontSize":
      return `${parseReadingFontSize(value)} px`;
    case "feedColumnWidth":
      if (value === "narrow") return "Узкая";
      if (value === "wide") return "Широкая";
      if (value === "full") return "Во всю ширину";
      return "Обычная";
    case "visualizationMode":
      if (value === "collapsed") return "Свёрнуты";
      if (value === "expanded") return "Развёрнуты";
      return "Авто";
    case "messageTimeFormat":
      if (value === "exact") return "Точное";
      if (value === "hidden") return "Скрыто";
      return "Относительное";
    case "showQuotaRings":
    case "showCardPreview":
    case "showCardStatusAge":
      return value === "true" ? "Показывать" : "Скрыть";
    case "notificationsEnabled":
    case "notificationsSound":
      return value === "true" ? "Включены" : "Выключены";
    case "notificationScope":
      return value === "background_or_inactive"
        ? "В фоне и другие задачи"
        : "Только в фоне";
    case "notificationEvents": {
      const parsed = parseNotificationEvents(value);
      const active: string[] = [];
      if (parsed.waitingInput) active.push("Ждёт ответа");
      if (parsed.error) active.push("Ошибка");
      if (parsed.snoozeWoken) active.push("Напоминание");
      if (parsed.turnCompleted) active.push("Ход завершён");
      return active.length > 0 ? active.join(", ") : "Ничего";
    }
    case "snoozeMorningHour":
      return formatHourLabel(parseSnoozeMorningHour(value));
    case "snoozeEveningHour":
      return formatHourLabel(parseSnoozeEveningHour(value));
    case "permissionRules": {
      const parsed = parsePermissionRules(value);
      const total = Object.values(parsed).reduce(
        (sum, entry) => sum + entry.allow.length + entry.deny.length,
        0,
      );
      return total === 0 ? "Нет правил" : `Правил: ${total}`;
    }
    case "harnessDefaultModes": {
      const parsed = parseStringRecord(value);
      const entries = Object.entries(parsed).sort(([a], [b]) => a.localeCompare(b));
      if (entries.length === 0) return "По умолчанию";
      return entries.map(([harness, mode]) => `${harness}: ${mode}`).join(", ");
    }
    case "actionGroupDefault":
      return value === "expanded" ? "Развёрнуты" : "Свёрнуты";
  }
}

/**
 * Coordinates strictly separated browser-local preferences (persisted solely in
 * localStorage with cross-tab sync and undo) and local-node server settings
 * (persisted via versioned CAS PUT on the owning local node).
 */
export class PreferencesStore {
  // --- Browser-local: display (Лента и чтение) ---
  readingFont = $state<ReadingFontPreference>(DEFAULT_READING_FONT_PREFERENCE);
  readingFontSize = $state<ReadingFontSizePreference>(
    DEFAULT_READING_FONT_SIZE_PREFERENCE,
  );
  feedColumnWidth = $state<FeedColumnWidthPreference>(
    DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
  );
  actionGroupDefault = $state<ActionGroupDefaultPreference>(
    DEFAULT_ACTION_GROUP_PREFERENCE,
  );
  visualizationMode = $state<VisualizationModePreference>(
    DEFAULT_VISUALIZATION_MODE_PREFERENCE,
  );
  messageTimeFormat = $state<MessageTimeFormatPreference>(
    DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE,
  );
  showQuotaRings = $state<boolean>(DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE);
  showCardPreview = $state<boolean>(DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE);
  showCardStatusAge = $state<boolean>(DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE);

  // --- Browser-local: delivery (Ввод и вложения) ---
  busySubmitMode = $state<BusySubmitPreference>(DEFAULT_BUSY_SUBMIT_PREFERENCE);
  submitShortcut = $state<SubmitShortcutPreference>(
    DEFAULT_SUBMIT_SHORTCUT_PREFERENCE,
  );
  archiveAutoAdvance = $state<boolean>(DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE);
  inboxAdvanceScope = $state<InboxAdvanceScopePreference>(
    DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE,
  );
  imageOptimizePreset = $state<ImageOptimizePresetPreference>(
    DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE,
  );

  // --- Browser-local: notifications (Уведомления и таймеры) ---
  notificationsEnabled = $state<boolean>(false);
  notificationsSound = $state<boolean>(false);
  notificationScope = $state<NotificationScopePreference>(
    DEFAULT_NOTIFICATION_SCOPE_PREFERENCE,
  );
  notificationEvents = $state<NotificationEvents>({
    ...DEFAULT_NOTIFICATION_EVENTS,
  });
  snoozeMorningHour = $state<number>(DEFAULT_SNOOZE_MORNING_HOUR);
  snoozeEveningHour = $state<number>(DEFAULT_SNOOZE_EVENING_HOUR);

  // --- Node-scoped (synced with localNodeId via NodeSettings CAS) ---
  harnessDefaultModes = $state<Record<string, string>>({});
  permissionRules = $state<Record<string, HarnessPermissionRules>>({});
  autoRename = $state<Schemas["AutoRenameSettings"] | undefined>(undefined);
  nodeDisplayName = $state<string>("");
  nodeIcon = $state<NodeIconId | "">("");
  nodeColor = $state<NodeColorId | "">("");
  newSessionDefaults = $state<Schemas["NewSessionDefaults"] | undefined>(undefined);
  triggerModel = $state<Schemas["TriggerModel"] | undefined>(undefined);
  mcp = $state<Schemas["MCPSettings"] | undefined>(undefined);
  workspace = $state<Schemas["WorkspaceSettings"] | undefined>(undefined);
  runtime = $state<Schemas["NodeRuntimeSettings"] | undefined>(undefined);
  updates = $state<Schemas["NodeUpdateSettings"] | undefined>(undefined);

  localNodeStorageStats = $state<Schemas["NodeStorageStats"] | undefined>(undefined);
  localNodeEffectiveDefaults = $state<Schemas["NodeEffectiveDefaults"] | undefined>(
    undefined,
  );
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
  private lastSyncedServerSettings: Schemas["NodeSettings"] = {};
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
  private lastSyncedMCP: Schemas["MCPSettings"] | undefined = undefined;
  private mcpEditSeq = 0;
  private lastSyncedWorkspace: Schemas["WorkspaceSettings"] | undefined = undefined;
  private workspaceEditSeq = 0;
  private lastSyncedRuntime: Schemas["NodeRuntimeSettings"] | undefined = undefined;
  private runtimeEditSeq = 0;
  private lastSyncedUpdates: Schemas["NodeUpdateSettings"] | undefined = undefined;
  private updatesEditSeq = 0;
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
    switch (event.key) {
      case BUSY_SUBMIT_PREFERENCE_STORAGE_KEY:
        this.busySubmitMode = parseBusySubmitPreference(event.newValue);
        break;
      case SUBMIT_SHORTCUT_STORAGE_KEY:
        this.submitShortcut = parseSubmitShortcut(event.newValue);
        break;
      case ARCHIVE_AUTO_ADVANCE_STORAGE_KEY:
        this.archiveAutoAdvance = parseBooleanPreference(
          event.newValue,
          DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE,
        );
        break;
      case INBOX_ADVANCE_SCOPE_STORAGE_KEY:
        this.inboxAdvanceScope = parseInboxAdvanceScope(event.newValue);
        break;
      case IMAGE_OPTIMIZE_PRESET_STORAGE_KEY:
        this.imageOptimizePreset = parseImageOptimizePreset(event.newValue);
        break;
      case ACTION_GROUP_DEFAULT_STORAGE_KEY:
        this.actionGroupDefault = parseActionGroupDefault(event.newValue);
        break;
      case READING_FONT_STORAGE_KEY:
        this.readingFont = parseReadingFont(event.newValue);
        applyReadingFontToDocument(this.readingFont);
        break;
      case READING_FONT_SIZE_STORAGE_KEY:
        this.readingFontSize = parseReadingFontSize(event.newValue);
        applyReadingFontSizeToDocument(this.readingFontSize);
        break;
      case FEED_COLUMN_WIDTH_STORAGE_KEY:
        this.feedColumnWidth = parseFeedColumnWidth(event.newValue);
        applyFeedColumnWidthToDocument(this.feedColumnWidth);
        break;
      case VISUALIZATION_MODE_STORAGE_KEY:
        this.visualizationMode = parseVisualizationMode(event.newValue);
        break;
      case MESSAGE_TIME_FORMAT_STORAGE_KEY:
        this.messageTimeFormat = parseMessageTimeFormat(event.newValue);
        break;
      case SHOW_QUOTA_RINGS_STORAGE_KEY:
        this.showQuotaRings = parseBooleanPreference(
          event.newValue,
          DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE,
        );
        break;
      case SHOW_CARD_PREVIEW_STORAGE_KEY:
        this.showCardPreview = parseBooleanPreference(
          event.newValue,
          DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE,
        );
        break;
      case SHOW_CARD_STATUS_AGE_STORAGE_KEY:
        this.showCardStatusAge = parseBooleanPreference(
          event.newValue,
          DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE,
        );
        break;
      case NOTIFICATIONS_ENABLED_STORAGE_KEY:
        this.notificationsEnabled = parseBooleanPreference(event.newValue, false);
        break;
      case NOTIFICATIONS_SOUND_STORAGE_KEY:
        this.notificationsSound = parseBooleanPreference(event.newValue, false);
        break;
      case NOTIFICATION_SCOPE_STORAGE_KEY:
        this.notificationScope = parseNotificationScope(event.newValue);
        break;
      case NOTIFICATION_EVENTS_STORAGE_KEY:
        this.notificationEvents = parseNotificationEvents(event.newValue);
        break;
      case SNOOZE_MORNING_HOUR_STORAGE_KEY:
        this.snoozeMorningHour = parseSnoozeMorningHour(event.newValue);
        break;
      case SNOOZE_EVENING_HOUR_STORAGE_KEY:
        this.snoozeEveningHour = parseSnoozeEveningHour(event.newValue);
        break;
      case DEFAULT_ACCESS_MODES_STORAGE_KEY:
        this.harnessDefaultModes = parseStringRecord(event.newValue);
        break;
      case PERMISSION_RULES_STORAGE_KEY:
        this.permissionRules = parsePermissionRules(event.newValue);
        break;
      case NODE_ALIASES_STORAGE_KEY:
        this.nodeAliases = parseStringRecord(event.newValue);
        break;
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
    const read = (key: string) => safeReadKey(this.storage, key);

    const busyRead = read(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY);
    if (busyRead.ok) this.busySubmitMode = parseBusySubmitPreference(busyRead.raw);

    const shortcutRead = read(SUBMIT_SHORTCUT_STORAGE_KEY);
    if (shortcutRead.ok) this.submitShortcut = parseSubmitShortcut(shortcutRead.raw);

    const archiveAdvanceRead = read(ARCHIVE_AUTO_ADVANCE_STORAGE_KEY);
    if (archiveAdvanceRead.ok) {
      this.archiveAutoAdvance = parseBooleanPreference(
        archiveAdvanceRead.raw,
        DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE,
      );
    }

    const inboxScopeRead = read(INBOX_ADVANCE_SCOPE_STORAGE_KEY);
    if (inboxScopeRead.ok) {
      this.inboxAdvanceScope = parseInboxAdvanceScope(inboxScopeRead.raw);
    }

    const imgPresetRead = read(IMAGE_OPTIMIZE_PRESET_STORAGE_KEY);
    if (imgPresetRead.ok) {
      this.imageOptimizePreset = parseImageOptimizePreset(imgPresetRead.raw);
    }

    const groupRead = read(ACTION_GROUP_DEFAULT_STORAGE_KEY);
    if (groupRead.ok) this.actionGroupDefault = parseActionGroupDefault(groupRead.raw);

    const fontRead = read(READING_FONT_STORAGE_KEY);
    if (fontRead.ok) this.readingFont = parseReadingFont(fontRead.raw);
    applyReadingFontToDocument(this.readingFont);

    const fontSizeRead = read(READING_FONT_SIZE_STORAGE_KEY);
    if (fontSizeRead.ok) this.readingFontSize = parseReadingFontSize(fontSizeRead.raw);
    applyReadingFontSizeToDocument(this.readingFontSize);

    const widthRead = read(FEED_COLUMN_WIDTH_STORAGE_KEY);
    if (widthRead.ok) this.feedColumnWidth = parseFeedColumnWidth(widthRead.raw);
    applyFeedColumnWidthToDocument(this.feedColumnWidth);

    const vizRead = read(VISUALIZATION_MODE_STORAGE_KEY);
    if (vizRead.ok) this.visualizationMode = parseVisualizationMode(vizRead.raw);

    const timeFmtRead = read(MESSAGE_TIME_FORMAT_STORAGE_KEY);
    if (timeFmtRead.ok) {
      this.messageTimeFormat = parseMessageTimeFormat(timeFmtRead.raw);
    }

    const quotaRingsRead = read(SHOW_QUOTA_RINGS_STORAGE_KEY);
    if (quotaRingsRead.ok) {
      this.showQuotaRings = parseBooleanPreference(
        quotaRingsRead.raw,
        DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE,
      );
    }

    const cardPreviewRead = read(SHOW_CARD_PREVIEW_STORAGE_KEY);
    if (cardPreviewRead.ok) {
      this.showCardPreview = parseBooleanPreference(
        cardPreviewRead.raw,
        DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE,
      );
    }

    const cardAgeRead = read(SHOW_CARD_STATUS_AGE_STORAGE_KEY);
    if (cardAgeRead.ok) {
      this.showCardStatusAge = parseBooleanPreference(
        cardAgeRead.raw,
        DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE,
      );
    }

    const notifEnabledRead = read(NOTIFICATIONS_ENABLED_STORAGE_KEY);
    if (notifEnabledRead.ok) {
      this.notificationsEnabled = parseBooleanPreference(notifEnabledRead.raw, false);
    }

    const notifSoundRead = read(NOTIFICATIONS_SOUND_STORAGE_KEY);
    if (notifSoundRead.ok) {
      this.notificationsSound = parseBooleanPreference(notifSoundRead.raw, false);
    }

    const notifScopeRead = read(NOTIFICATION_SCOPE_STORAGE_KEY);
    if (notifScopeRead.ok) {
      this.notificationScope = parseNotificationScope(notifScopeRead.raw);
    }

    const notifEventsRead = read(NOTIFICATION_EVENTS_STORAGE_KEY);
    if (notifEventsRead.ok) {
      this.notificationEvents = parseNotificationEvents(notifEventsRead.raw);
    }

    const morningRead = read(SNOOZE_MORNING_HOUR_STORAGE_KEY);
    if (morningRead.ok) {
      this.snoozeMorningHour = parseSnoozeMorningHour(morningRead.raw);
    }

    const eveningRead = read(SNOOZE_EVENING_HOUR_STORAGE_KEY);
    if (eveningRead.ok) {
      this.snoozeEveningHour = parseSnoozeEveningHour(eveningRead.raw);
    }

    const modesRead = read(DEFAULT_ACCESS_MODES_STORAGE_KEY);
    if (modesRead.ok) {
      this.harnessDefaultModes = parseStringRecord(modesRead.raw);
    }

    const rulesRead = read(PERMISSION_RULES_STORAGE_KEY);
    if (rulesRead.ok) {
      this.permissionRules = parsePermissionRules(rulesRead.raw);
    }

    const aliasesRead = read(NODE_ALIASES_STORAGE_KEY);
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
      this.lastSyncedServerSettings = {};
      this.localNodeStorageStats = undefined;
      this.localNodeEffectiveDefaults = undefined;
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
        this.mcpEditSeq += 1;
        this.mcp = undefined;
        this.lastSyncedMCP = undefined;
        this.workspaceEditSeq += 1;
        this.workspace = undefined;
        this.lastSyncedWorkspace = undefined;
        this.runtimeEditSeq += 1;
        this.runtime = undefined;
        this.lastSyncedRuntime = undefined;
        this.updatesEditSeq += 1;
        this.updates = undefined;
        this.lastSyncedUpdates = undefined;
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
        this.lastSyncedServerSettings = res.settings ? { ...res.settings } : {};
        this.localNodeStorageStats = res.storageStats;
        this.localNodeEffectiveDefaults = res.effectiveDefaults;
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
          // Fresh v0 node must never inherit stale cached node fields from a previous node.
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
          if (!dirtyKeys.mcp) {
            this.mcpEditSeq += 1;
            this.mcp = undefined;
            this.lastSyncedMCP = undefined;
          }
          if (!dirtyKeys.workspace) {
            this.workspaceEditSeq += 1;
            this.workspace = undefined;
            this.lastSyncedWorkspace = undefined;
          }
          if (!dirtyKeys.runtime) {
            this.runtimeEditSeq += 1;
            this.runtime = undefined;
            this.lastSyncedRuntime = undefined;
          }
          if (!dirtyKeys.updates) {
            this.updatesEditSeq += 1;
            this.updates = undefined;
            this.lastSyncedUpdates = undefined;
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

  private markDirtyIfLoading(field: string): void {
    if (!this.suppressServerSave && this.serverLoadInFlight) {
      this.dirtyDuringLoad[field] = true;
    }
  }

  /**
   * Builds the local-node CAS payload by merging ONLY node-scoped fields onto
   * `lastSyncedServerSettings` so legacy browser fields stored by older clients
   * are preserved without this browser clobbering or syncing its own local UI state.
   */
  private buildServerSettingsPayload(): Schemas["NodeSettings"] {
    const permissionRules: Record<string, { allow: string[]; deny: string[] }> = {};
    for (const [harness, entry] of Object.entries(this.permissionRules)) {
      if (entry.allow.length === 0 && entry.deny.length === 0) continue;
      permissionRules[harness] = {
        allow: [...entry.allow],
        deny: [...entry.deny],
      };
    }
    const base: Schemas["NodeSettings"] = { ...this.lastSyncedServerSettings };
    delete base.nodeDisplayName;
    delete base.nodeIcon;
    delete base.nodeColor;
    delete base.autoRename;
    delete base.newSessionDefaults;
    delete base.triggerModel;
    delete base.mcp;
    delete base.workspace;
    delete base.runtime;
    delete base.updates;

    return {
      ...base,
      ...(this.nodeDisplayName ? { nodeDisplayName: this.nodeDisplayName } : {}),
      ...(this.nodeIcon ? { nodeIcon: this.nodeIcon } : {}),
      ...(this.nodeColor ? { nodeColor: this.nodeColor } : {}),
      harnessDefaultModes: { ...this.harnessDefaultModes },
      permissionRules,
      ...(this.autoRename ? { autoRename: { ...this.autoRename } } : {}),
      ...(this.newSessionDefaults
        ? { newSessionDefaults: { ...this.newSessionDefaults } }
        : {}),
      ...(this.triggerModel ? { triggerModel: { ...this.triggerModel } } : {}),
      ...(this.mcp ? { mcp: { ...this.mcp } } : {}),
      ...(this.workspace ? { workspace: cloneWorkspace(this.workspace) } : {}),
      ...(this.runtime ? { runtime: { ...this.runtime } } : {}),
      ...(this.updates ? { updates: { ...this.updates } } : {}),
    };
  }

  /**
   * Applies ONLY node-scoped settings from a server snapshot. Browser-local
   * display/delivery/notification preferences are strictly untouched.
   */
  private applyServerSettingsSnapshot(
    settings: Schemas["NodeSettings"],
    skipFields: Readonly<Record<string, true>> = Object.create(null),
  ): void {
    this.suppressServerSave = true;
    try {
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
      const normalizedMCP = normalizeMCPSettings(settings.mcp);
      this.lastSyncedMCP = normalizedMCP;
      if (!skipFields.mcp) {
        this.mcpEditSeq += 1;
        this.mcp = cloneMCP(normalizedMCP);
      }
      const normalizedWorkspace = normalizeWorkspaceSettings(settings.workspace);
      this.lastSyncedWorkspace = normalizedWorkspace;
      if (!skipFields.workspace) {
        this.workspaceEditSeq += 1;
        this.workspace = cloneWorkspace(normalizedWorkspace);
      }
      const normalizedRuntime = normalizeRuntimeSettings(settings.runtime);
      this.lastSyncedRuntime = normalizedRuntime;
      if (!skipFields.runtime) {
        this.runtimeEditSeq += 1;
        this.runtime = cloneRuntime(normalizedRuntime);
      }
      const normalizedUpdates = normalizeUpdateSettings(settings.updates);
      this.lastSyncedUpdates = normalizedUpdates;
      if (!skipFields.updates) {
        this.updatesEditSeq += 1;
        this.updates = cloneUpdateSettings(normalizedUpdates);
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
        const persisted = res.settings ?? settings;
        this.lastSyncedServerSettings = { ...persisted };
        if (res.storageStats !== undefined) {
          this.localNodeStorageStats = res.storageStats;
        }
        if (res.effectiveDefaults !== undefined) {
          this.localNodeEffectiveDefaults = res.effectiveDefaults;
        }
        this.lastSyncedAutoRename = normalizeAutoRenameSettings(persisted.autoRename);
        this.lastSyncedNodeDisplayName =
          typeof persisted.nodeDisplayName === "string"
            ? persisted.nodeDisplayName.trim()
            : "";
        this.lastSyncedNodeIcon = normalizeNodeIconId(persisted.nodeIcon);
        this.lastSyncedNodeColor = normalizeNodeColorId(persisted.nodeColor);
        this.lastSyncedNewSessionDefaults = normalizeNewSessionDefaults(
          persisted.newSessionDefaults,
        );
        this.lastSyncedTriggerModel = normalizeTriggerModel(persisted.triggerModel);
        this.lastSyncedMCP = normalizeMCPSettings(persisted.mcp);
        this.lastSyncedWorkspace = normalizeWorkspaceSettings(persisted.workspace);
        this.lastSyncedRuntime = normalizeRuntimeSettings(persisted.runtime);
        this.lastSyncedUpdates = normalizeUpdateSettings(persisted.updates);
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
   * loop shared by all node settings, so concurrent writes never race
   * `serverSyncVersion` or wipe each other's fields.
   */
  private async saveServerEdit(
    apply: () => () => void,
    failureMessage: string,
  ): Promise<NodeSettingsSaveResult> {
    const initialNodeId = this.serverSyncNodeId;
    let lastAwaitedLoad: Promise<boolean> | null = null;
    let lastLoadOk = true;
    while (this.activeLoadPromise && this.activeLoadPromise !== lastAwaitedLoad) {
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
  ): Promise<NodeSettingsSaveResult> {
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
  ): Promise<NodeSettingsSaveResult> {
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
  }): Promise<NodeSettingsSaveResult> {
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

  setMCP(
    next: Schemas["MCPSettings"] | null | undefined,
  ): Promise<NodeSettingsSaveResult> {
    const normalized = normalizeMCPSettings(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.mcpEditSeq;
      this.mcp = cloneMCP(normalized);
      return () => {
        if (this.mcpEditSeq === editSeq) {
          this.mcp = cloneMCP(this.lastSyncedMCP);
        }
      };
    }, "Не удалось сохранить настройки Zavod MCP.");
  }

  setWorkspace(
    next: Schemas["WorkspaceSettings"] | null | undefined,
  ): Promise<NodeSettingsSaveResult> {
    const normalized = normalizeWorkspaceSettings(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.workspaceEditSeq;
      this.workspace = cloneWorkspace(normalized);
      return () => {
        if (this.workspaceEditSeq === editSeq) {
          this.workspace = cloneWorkspace(this.lastSyncedWorkspace);
        }
      };
    }, "Не удалось сохранить настройки проектов и Git.");
  }

  setRuntime(
    next: Schemas["NodeRuntimeSettings"] | null | undefined,
  ): Promise<NodeSettingsSaveResult> {
    const normalized = normalizeRuntimeSettings(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.runtimeEditSeq;
      this.runtime = cloneRuntime(normalized);
      return () => {
        if (this.runtimeEditSeq === editSeq) {
          this.runtime = cloneRuntime(this.lastSyncedRuntime);
        }
      };
    }, "Не удалось сохранить настройки ресурсов узла.");
  }

  setUpdates(
    next: Schemas["NodeUpdateSettings"] | null | undefined,
  ): Promise<NodeSettingsSaveResult> {
    const normalized = normalizeUpdateSettings(next);
    return this.saveServerEdit(() => {
      const editSeq = ++this.updatesEditSeq;
      this.updates = cloneUpdateSettings(normalized);
      return () => {
        if (this.updatesEditSeq === editSeq) {
          this.updates = cloneUpdateSettings(this.lastSyncedUpdates);
        }
      };
    }, "Не удалось сохранить политику обновлений узла.");
  }

  // --- Browser-local setters (strictly localStorage only, never trigger server CAS) ---

  setBusySubmitMode(next: BusySubmitPreference): void {
    const validated = parseBusySubmitPreference(next);
    this.busySubmitMode = validated;
    this.persistValue(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, validated);
  }

  setSubmitShortcut(next: SubmitShortcutPreference): void {
    const validated = parseSubmitShortcut(next);
    this.submitShortcut = validated;
    this.persistValue(SUBMIT_SHORTCUT_STORAGE_KEY, validated);
  }

  setArchiveAutoAdvance(next: boolean): void {
    const normalized = Boolean(next);
    this.archiveAutoAdvance = normalized;
    this.persistValue(ARCHIVE_AUTO_ADVANCE_STORAGE_KEY, normalized ? "true" : "false");
  }

  setInboxAdvanceScope(next: InboxAdvanceScopePreference): void {
    const validated = parseInboxAdvanceScope(next);
    this.inboxAdvanceScope = validated;
    this.persistValue(INBOX_ADVANCE_SCOPE_STORAGE_KEY, validated);
  }

  setImageOptimizePreset(next: ImageOptimizePresetPreference): void {
    const validated = parseImageOptimizePreset(next);
    this.imageOptimizePreset = validated;
    this.persistValue(IMAGE_OPTIMIZE_PRESET_STORAGE_KEY, validated);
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

  setReadingFontSize(next: ReadingFontSizePreference): void {
    const validated = parseReadingFontSize(next);
    this.readingFontSize = validated;
    applyReadingFontSizeToDocument(validated);
    this.persistValue(READING_FONT_SIZE_STORAGE_KEY, String(validated));
  }

  setFeedColumnWidth(next: FeedColumnWidthPreference): void {
    const validated = parseFeedColumnWidth(next);
    this.feedColumnWidth = validated;
    applyFeedColumnWidthToDocument(validated);
    this.persistValue(FEED_COLUMN_WIDTH_STORAGE_KEY, validated);
  }

  setVisualizationMode(next: VisualizationModePreference): void {
    const validated = parseVisualizationMode(next);
    this.visualizationMode = validated;
    this.persistValue(VISUALIZATION_MODE_STORAGE_KEY, validated);
  }

  setMessageTimeFormat(next: MessageTimeFormatPreference): void {
    const validated = parseMessageTimeFormat(next);
    this.messageTimeFormat = validated;
    this.persistValue(MESSAGE_TIME_FORMAT_STORAGE_KEY, validated);
  }

  setShowQuotaRings(next: boolean): void {
    const normalized = Boolean(next);
    this.showQuotaRings = normalized;
    this.persistValue(SHOW_QUOTA_RINGS_STORAGE_KEY, normalized ? "true" : "false");
  }

  setShowCardPreview(next: boolean): void {
    const normalized = Boolean(next);
    this.showCardPreview = normalized;
    this.persistValue(SHOW_CARD_PREVIEW_STORAGE_KEY, normalized ? "true" : "false");
  }

  setShowCardStatusAge(next: boolean): void {
    const normalized = Boolean(next);
    this.showCardStatusAge = normalized;
    this.persistValue(SHOW_CARD_STATUS_AGE_STORAGE_KEY, normalized ? "true" : "false");
  }

  setNotificationsEnabled(next: boolean): void {
    const normalized = Boolean(next);
    this.notificationsEnabled = normalized;
    this.persistValue(
      NOTIFICATIONS_ENABLED_STORAGE_KEY,
      normalized ? "true" : "false",
    );
  }

  setNotificationsSound(next: boolean): void {
    const normalized = Boolean(next);
    this.notificationsSound = normalized;
    this.persistValue(
      NOTIFICATIONS_SOUND_STORAGE_KEY,
      normalized ? "true" : "false",
    );
  }

  setNotificationScope(next: NotificationScopePreference): void {
    const validated = parseNotificationScope(next);
    this.notificationScope = validated;
    this.persistValue(NOTIFICATION_SCOPE_STORAGE_KEY, validated);
  }

  setNotificationEvents(next: Partial<NotificationEvents>): void {
    const normalized = normalizeNotificationEvents({
      ...this.notificationEvents,
      ...next,
    });
    this.notificationEvents = normalized;
    this.persistValue(
      NOTIFICATION_EVENTS_STORAGE_KEY,
      serializeNotificationEvents(normalized),
    );
  }

  setSnoozeMorningHour(next: number): void {
    const validated = parseSnoozeMorningHour(next);
    this.snoozeMorningHour = validated;
    this.persistValue(SNOOZE_MORNING_HOUR_STORAGE_KEY, String(validated));
  }

  setSnoozeEveningHour(next: number): void {
    const validated = parseSnoozeEveningHour(next);
    this.snoozeEveningHour = validated;
    this.persistValue(SNOOZE_EVENING_HOUR_STORAGE_KEY, String(validated));
  }

  // --- Node-scoped access modes & rules ---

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

  // --- Section reset & undo ---

  getModifiedFieldsForSection(
    sectionId: ResettableSettingsSectionId,
    fields?: readonly LocalPreferenceFieldId[],
  ): readonly LocalFieldChange[] {
    const changes: LocalFieldChange[] = [];
    if (sectionId === "delivery") {
      if (this.busySubmitMode !== DEFAULT_BUSY_SUBMIT_PREFERENCE) {
        changes.push({
          field: "busySubmitMode",
          label: "Отправка во время работы",
          previousValue: this.busySubmitMode,
          nextValue: DEFAULT_BUSY_SUBMIT_PREFERENCE,
        });
      }
      if (this.submitShortcut !== DEFAULT_SUBMIT_SHORTCUT_PREFERENCE) {
        changes.push({
          field: "submitShortcut",
          label: "Клавиша отправки",
          previousValue: this.submitShortcut,
          nextValue: DEFAULT_SUBMIT_SHORTCUT_PREFERENCE,
        });
      }
      if (this.archiveAutoAdvance !== DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE) {
        changes.push({
          field: "archiveAutoAdvance",
          label: "Автопереход после архивации или откладывания",
          previousValue: String(this.archiveAutoAdvance),
          nextValue: String(DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE),
        });
      }
      if (this.inboxAdvanceScope !== DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE) {
        changes.push({
          field: "inboxAdvanceScope",
          label: "Какие задачи открывать при переходе",
          previousValue: this.inboxAdvanceScope,
          nextValue: DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE,
        });
      }
      if (this.imageOptimizePreset !== DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE) {
        changes.push({
          field: "imageOptimizePreset",
          label: "Сжатие изображений при загрузке",
          previousValue: this.imageOptimizePreset,
          nextValue: DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE,
        });
      }
    } else if (sectionId === "notifications") {
      if (this.notificationsEnabled) {
        changes.push({
          field: "notificationsEnabled",
          label: "Системные уведомления",
          previousValue: "true",
          nextValue: "false",
        });
      }
      if (this.notificationScope !== DEFAULT_NOTIFICATION_SCOPE_PREFERENCE) {
        changes.push({
          field: "notificationScope",
          label: "Когда показывать уведомления",
          previousValue: this.notificationScope,
          nextValue: DEFAULT_NOTIFICATION_SCOPE_PREFERENCE,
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
          label: "Тихий звуковой сигнал",
          previousValue: "true",
          nextValue: "false",
        });
      }
      if (this.snoozeMorningHour !== DEFAULT_SNOOZE_MORNING_HOUR) {
        changes.push({
          field: "snoozeMorningHour",
          label: "Утро для откладывания",
          previousValue: String(this.snoozeMorningHour),
          nextValue: String(DEFAULT_SNOOZE_MORNING_HOUR),
        });
      }
      if (this.snoozeEveningHour !== DEFAULT_SNOOZE_EVENING_HOUR) {
        changes.push({
          field: "snoozeEveningHour",
          label: "Вечер для откладывания",
          previousValue: String(this.snoozeEveningHour),
          nextValue: String(DEFAULT_SNOOZE_EVENING_HOUR),
        });
      }
    } else if (sectionId === "session") {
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
          label: "Шаги агента в ленте",
          previousValue: this.actionGroupDefault,
          nextValue: DEFAULT_ACTION_GROUP_PREFERENCE,
        });
      }
      if (this.visualizationMode !== DEFAULT_VISUALIZATION_MODE_PREFERENCE) {
        changes.push({
          field: "visualizationMode",
          label: "Визуализации в ленте",
          previousValue: this.visualizationMode,
          nextValue: DEFAULT_VISUALIZATION_MODE_PREFERENCE,
        });
      }
      if (this.messageTimeFormat !== DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE) {
        changes.push({
          field: "messageTimeFormat",
          label: "Время сообщений",
          previousValue: this.messageTimeFormat,
          nextValue: DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE,
        });
      }
      if (this.showQuotaRings !== DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE) {
        changes.push({
          field: "showQuotaRings",
          label: "Индикатор квот в списке задач",
          previousValue: String(this.showQuotaRings),
          nextValue: String(DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE),
        });
      }
      if (this.showCardPreview !== DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE) {
        changes.push({
          field: "showCardPreview",
          label: "Превью последнего ответа на карточках",
          previousValue: String(this.showCardPreview),
          nextValue: String(DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE),
        });
      }
      if (this.showCardStatusAge !== DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE) {
        changes.push({
          field: "showCardStatusAge",
          label: "Время статуса на карточках",
          previousValue: String(this.showCardStatusAge),
          nextValue: String(DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE),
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
      switch (change.field) {
        case "busySubmitMode":
          this.setBusySubmitMode(DEFAULT_BUSY_SUBMIT_PREFERENCE);
          break;
        case "submitShortcut":
          this.setSubmitShortcut(DEFAULT_SUBMIT_SHORTCUT_PREFERENCE);
          break;
        case "archiveAutoAdvance":
          this.setArchiveAutoAdvance(DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE);
          break;
        case "inboxAdvanceScope":
          this.setInboxAdvanceScope(DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE);
          break;
        case "imageOptimizePreset":
          this.setImageOptimizePreset(DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE);
          break;
        case "actionGroupDefault":
          this.setActionGroupDefault(DEFAULT_ACTION_GROUP_PREFERENCE);
          break;
        case "readingFont":
          this.setReadingFont(DEFAULT_READING_FONT_PREFERENCE);
          break;
        case "readingFontSize":
          this.setReadingFontSize(DEFAULT_READING_FONT_SIZE_PREFERENCE);
          break;
        case "feedColumnWidth":
          this.setFeedColumnWidth(DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE);
          break;
        case "visualizationMode":
          this.setVisualizationMode(DEFAULT_VISUALIZATION_MODE_PREFERENCE);
          break;
        case "messageTimeFormat":
          this.setMessageTimeFormat(DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE);
          break;
        case "showQuotaRings":
          this.setShowQuotaRings(DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE);
          break;
        case "showCardPreview":
          this.setShowCardPreview(DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE);
          break;
        case "showCardStatusAge":
          this.setShowCardStatusAge(DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE);
          break;
        case "notificationsEnabled":
          this.setNotificationsEnabled(false);
          break;
        case "notificationScope":
          this.setNotificationScope(DEFAULT_NOTIFICATION_SCOPE_PREFERENCE);
          break;
        case "notificationEvents":
          this.setNotificationEvents({ ...DEFAULT_NOTIFICATION_EVENTS });
          break;
        case "notificationsSound":
          this.setNotificationsSound(false);
          break;
        case "snoozeMorningHour":
          this.setSnoozeMorningHour(DEFAULT_SNOOZE_MORNING_HOUR);
          break;
        case "snoozeEveningHour":
          this.setSnoozeEveningHour(DEFAULT_SNOOZE_EVENING_HOUR);
          break;
        case "harnessDefaultModes":
          this.setHarnessDefaultModes({});
          break;
        case "permissionRules":
          this.setPermissionRules({});
          break;
      }
    }
    return { sectionId, changes };
  }

  private tryRestoreScalar<T>(
    key: string,
    parse: (raw: string | null | undefined) => T,
    getCurrent: () => T,
    applyMemoryOnly: (next: T) => void,
    applyValue: (next: T) => void,
    expectedValue: T,
    previousValue: T,
  ): boolean {
    const persisted = safeReadKey(this.storage, key);
    const current = getCurrent();
    const livePersisted = persisted.ok ? parse(persisted.raw) : current;
    if (current !== expectedValue || livePersisted !== expectedValue) {
      if (persisted.ok && livePersisted !== current) {
        applyMemoryOnly(livePersisted);
      }
      return false;
    }
    applyValue(previousValue);
    return true;
  }

  private tryRestoreNotificationEvents(
    expectedValue: NotificationEvents,
    previousValue: NotificationEvents,
  ): boolean {
    const persisted = safeReadKey(this.storage, NOTIFICATION_EVENTS_STORAGE_KEY);
    const livePersisted = persisted.ok
      ? parseNotificationEvents(persisted.raw)
      : this.notificationEvents;
    if (
      !notificationEventsEqual(this.notificationEvents, expectedValue) ||
      !notificationEventsEqual(livePersisted, expectedValue)
    ) {
      if (
        persisted.ok &&
        !notificationEventsEqual(livePersisted, this.notificationEvents)
      ) {
        this.notificationEvents = livePersisted;
      }
      return false;
    }
    this.setNotificationEvents(previousValue);
    return true;
  }

  private restoreFieldChange(
    field: LocalPreferenceFieldId,
    expectedRaw: string,
    previousRaw: string,
  ): boolean {
    switch (field) {
      case "busySubmitMode":
        return this.tryRestoreScalar(
          BUSY_SUBMIT_PREFERENCE_STORAGE_KEY,
          parseBusySubmitPreference,
          () => this.busySubmitMode,
          (v) => (this.busySubmitMode = v),
          (v) => this.setBusySubmitMode(v),
          parseBusySubmitPreference(expectedRaw),
          parseBusySubmitPreference(previousRaw),
        );
      case "submitShortcut":
        return this.tryRestoreScalar(
          SUBMIT_SHORTCUT_STORAGE_KEY,
          parseSubmitShortcut,
          () => this.submitShortcut,
          (v) => (this.submitShortcut = v),
          (v) => this.setSubmitShortcut(v),
          parseSubmitShortcut(expectedRaw),
          parseSubmitShortcut(previousRaw),
        );
      case "archiveAutoAdvance":
        return this.tryRestoreScalar(
          ARCHIVE_AUTO_ADVANCE_STORAGE_KEY,
          (raw) =>
            parseBooleanPreference(raw, DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE),
          () => this.archiveAutoAdvance,
          (v) => (this.archiveAutoAdvance = v),
          (v) => this.setArchiveAutoAdvance(v),
          parseBooleanPreference(expectedRaw, DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE),
          parseBooleanPreference(previousRaw, DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE),
        );
      case "inboxAdvanceScope":
        return this.tryRestoreScalar(
          INBOX_ADVANCE_SCOPE_STORAGE_KEY,
          parseInboxAdvanceScope,
          () => this.inboxAdvanceScope,
          (v) => (this.inboxAdvanceScope = v),
          (v) => this.setInboxAdvanceScope(v),
          parseInboxAdvanceScope(expectedRaw),
          parseInboxAdvanceScope(previousRaw),
        );
      case "imageOptimizePreset":
        return this.tryRestoreScalar(
          IMAGE_OPTIMIZE_PRESET_STORAGE_KEY,
          parseImageOptimizePreset,
          () => this.imageOptimizePreset,
          (v) => (this.imageOptimizePreset = v),
          (v) => this.setImageOptimizePreset(v),
          parseImageOptimizePreset(expectedRaw),
          parseImageOptimizePreset(previousRaw),
        );
      case "actionGroupDefault":
        return this.tryRestoreScalar(
          ACTION_GROUP_DEFAULT_STORAGE_KEY,
          parseActionGroupDefault,
          () => this.actionGroupDefault,
          (v) => (this.actionGroupDefault = v),
          (v) => this.setActionGroupDefault(v),
          parseActionGroupDefault(expectedRaw),
          parseActionGroupDefault(previousRaw),
        );
      case "readingFont":
        return this.tryRestoreScalar(
          READING_FONT_STORAGE_KEY,
          parseReadingFont,
          () => this.readingFont,
          (v) => {
            this.readingFont = v;
            applyReadingFontToDocument(v);
          },
          (v) => this.setReadingFont(v),
          parseReadingFont(expectedRaw),
          parseReadingFont(previousRaw),
        );
      case "readingFontSize":
        return this.tryRestoreScalar(
          READING_FONT_SIZE_STORAGE_KEY,
          parseReadingFontSize,
          () => this.readingFontSize,
          (v) => {
            this.readingFontSize = v;
            applyReadingFontSizeToDocument(v);
          },
          (v) => this.setReadingFontSize(v),
          parseReadingFontSize(expectedRaw),
          parseReadingFontSize(previousRaw),
        );
      case "feedColumnWidth":
        return this.tryRestoreScalar(
          FEED_COLUMN_WIDTH_STORAGE_KEY,
          parseFeedColumnWidth,
          () => this.feedColumnWidth,
          (v) => {
            this.feedColumnWidth = v;
            applyFeedColumnWidthToDocument(v);
          },
          (v) => this.setFeedColumnWidth(v),
          parseFeedColumnWidth(expectedRaw),
          parseFeedColumnWidth(previousRaw),
        );
      case "visualizationMode":
        return this.tryRestoreScalar(
          VISUALIZATION_MODE_STORAGE_KEY,
          parseVisualizationMode,
          () => this.visualizationMode,
          (v) => (this.visualizationMode = v),
          (v) => this.setVisualizationMode(v),
          parseVisualizationMode(expectedRaw),
          parseVisualizationMode(previousRaw),
        );
      case "messageTimeFormat":
        return this.tryRestoreScalar(
          MESSAGE_TIME_FORMAT_STORAGE_KEY,
          parseMessageTimeFormat,
          () => this.messageTimeFormat,
          (v) => (this.messageTimeFormat = v),
          (v) => this.setMessageTimeFormat(v),
          parseMessageTimeFormat(expectedRaw),
          parseMessageTimeFormat(previousRaw),
        );
      case "showQuotaRings":
        return this.tryRestoreScalar(
          SHOW_QUOTA_RINGS_STORAGE_KEY,
          (raw) => parseBooleanPreference(raw, DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE),
          () => this.showQuotaRings,
          (v) => (this.showQuotaRings = v),
          (v) => this.setShowQuotaRings(v),
          parseBooleanPreference(expectedRaw, DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE),
          parseBooleanPreference(previousRaw, DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE),
        );
      case "showCardPreview":
        return this.tryRestoreScalar(
          SHOW_CARD_PREVIEW_STORAGE_KEY,
          (raw) => parseBooleanPreference(raw, DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE),
          () => this.showCardPreview,
          (v) => (this.showCardPreview = v),
          (v) => this.setShowCardPreview(v),
          parseBooleanPreference(expectedRaw, DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE),
          parseBooleanPreference(previousRaw, DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE),
        );
      case "showCardStatusAge":
        return this.tryRestoreScalar(
          SHOW_CARD_STATUS_AGE_STORAGE_KEY,
          (raw) => parseBooleanPreference(raw, DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE),
          () => this.showCardStatusAge,
          (v) => (this.showCardStatusAge = v),
          (v) => this.setShowCardStatusAge(v),
          parseBooleanPreference(expectedRaw, DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE),
          parseBooleanPreference(previousRaw, DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE),
        );
      case "notificationsEnabled":
        return this.tryRestoreScalar(
          NOTIFICATIONS_ENABLED_STORAGE_KEY,
          (raw) => parseBooleanPreference(raw, false),
          () => this.notificationsEnabled,
          (v) => (this.notificationsEnabled = v),
          (v) => this.setNotificationsEnabled(v),
          parseBooleanPreference(expectedRaw, false),
          parseBooleanPreference(previousRaw, false),
        );
      case "notificationScope":
        return this.tryRestoreScalar(
          NOTIFICATION_SCOPE_STORAGE_KEY,
          parseNotificationScope,
          () => this.notificationScope,
          (v) => (this.notificationScope = v),
          (v) => this.setNotificationScope(v),
          parseNotificationScope(expectedRaw),
          parseNotificationScope(previousRaw),
        );
      case "notificationEvents":
        return this.tryRestoreNotificationEvents(
          parseNotificationEvents(expectedRaw),
          parseNotificationEvents(previousRaw),
        );
      case "notificationsSound":
        return this.tryRestoreScalar(
          NOTIFICATIONS_SOUND_STORAGE_KEY,
          (raw) => parseBooleanPreference(raw, false),
          () => this.notificationsSound,
          (v) => (this.notificationsSound = v),
          (v) => this.setNotificationsSound(v),
          parseBooleanPreference(expectedRaw, false),
          parseBooleanPreference(previousRaw, false),
        );
      case "snoozeMorningHour":
        return this.tryRestoreScalar(
          SNOOZE_MORNING_HOUR_STORAGE_KEY,
          parseSnoozeMorningHour,
          () => this.snoozeMorningHour,
          (v) => (this.snoozeMorningHour = v),
          (v) => this.setSnoozeMorningHour(v),
          parseSnoozeMorningHour(expectedRaw),
          parseSnoozeMorningHour(previousRaw),
        );
      case "snoozeEveningHour":
        return this.tryRestoreScalar(
          SNOOZE_EVENING_HOUR_STORAGE_KEY,
          parseSnoozeEveningHour,
          () => this.snoozeEveningHour,
          (v) => (this.snoozeEveningHour = v),
          (v) => this.setSnoozeEveningHour(v),
          parseSnoozeEveningHour(expectedRaw),
          parseSnoozeEveningHour(previousRaw),
        );
      case "permissionRules": {
        const persisted = safeReadKey(this.storage, PERMISSION_RULES_STORAGE_KEY);
        const livePersisted = persisted.ok
          ? parsePermissionRules(persisted.raw)
          : this.permissionRules;
        const liveMemorySerialized = serializePermissionRules(this.permissionRules);
        const livePersistedSerialized = serializePermissionRules(livePersisted);
        const expectedSerialized = serializePermissionRules(
          parsePermissionRules(expectedRaw),
        );
        if (
          liveMemorySerialized !== expectedSerialized ||
          livePersistedSerialized !== expectedSerialized
        ) {
          if (persisted.ok && livePersistedSerialized !== liveMemorySerialized) {
            this.permissionRules = livePersisted;
          }
          return false;
        }
        this.setPermissionRules(parsePermissionRules(previousRaw));
        return true;
      }
      case "harnessDefaultModes": {
        const persisted = safeReadKey(this.storage, DEFAULT_ACCESS_MODES_STORAGE_KEY);
        const livePersisted = persisted.ok
          ? parseStringRecord(persisted.raw)
          : this.harnessDefaultModes;
        const liveMemorySerialized = serializeStringRecord(this.harnessDefaultModes);
        const livePersistedSerialized = serializeStringRecord(livePersisted);
        const expectedSerialized = serializeStringRecord(
          parseStringRecord(expectedRaw),
        );
        if (
          liveMemorySerialized !== expectedSerialized ||
          livePersistedSerialized !== expectedSerialized
        ) {
          if (persisted.ok && livePersistedSerialized !== liveMemorySerialized) {
            this.harnessDefaultModes = livePersisted;
          }
          return false;
        }
        this.setHarnessDefaultModes(parseStringRecord(previousRaw));
        return true;
      }
    }
  }

  /**
   * Reverts a single local preference save only when live memory AND
   * localStorage (when readable) still match the value written by that save.
   */
  undoFieldChange(spec: SinglePreferenceUndoSpec): SingleFieldUndoResult {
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
    if (spec.field === "nodeAlias") {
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
    if (spec.field === "notificationEvents") {
      const ok = this.tryRestoreNotificationEvents(
        spec.expectedValue,
        spec.previousValue,
      );
      return { restored: ok, conflict: !ok };
    }
    const ok = this.restoreFieldChange(
      spec.field,
      String(spec.expectedValue),
      String(spec.previousValue),
    );
    return { restored: ok, conflict: !ok };
  }

  undoSectionReset(batch: SectionResetBatch): SectionResetUndoResult {
    const restored: LocalPreferenceFieldId[] = [];
    const skippedConcurrent: LocalPreferenceFieldId[] = [];

    for (const change of batch.changes) {
      if (
        this.restoreFieldChange(change.field, change.nextValue, change.previousValue)
      ) {
        restored.push(change.field);
      } else {
        skippedConcurrent.push(change.field);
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
