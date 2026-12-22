import { sessionAddressKey } from "../lib/sessionList.js";
import {
  UNDO_DURATION_MS,
  VisibleUndoTimer,
} from "./undoTimer.svelte.js";

const STORAGE_KEY = "zavod:snoozed:v1";
const WOKEN_STORAGE_KEY = "zavod:snooze-woken:v1";
const MAX_VALID_DATE_MS = 8_640_000_000_000_000;
const MAX_CUSTOM_SNOOZE_MS = 10 * 365 * 24 * 60 * 60 * 1000;
const MAX_TIMEOUT_MS = 2_147_483_647;

export function isValidSnoozeTimestamp(ms: number): boolean {
  return Number.isFinite(ms) && Math.abs(ms) <= MAX_VALID_DATE_MS;
}

export type SnoozeEntry =
  | { readonly kind: "timed"; readonly untilMs: number }
  | { readonly kind: "forever" };

export interface SnoozePreset {
  readonly id: string;
  readonly label: string;
  readonly hint: string;
  readonly resolveUntilMs: (nowMs: number) => number;
}

export interface SnoozeUndoToastState {
  readonly id: number;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly message: string;
  readonly previous: SnoozeEntry | null;
  readonly remainingMs: number;
  readonly durationMs: number;
  readonly paused: boolean;
}

export interface SnoozePatchPayload {
  readonly mode: "ack" | "none" | "timed" | "forever";
  readonly until?: string;
}

export interface SnoozePersistReceipt {
  readonly seq?: number;
  readonly nodeEpoch?: string;
}

export interface SnoozeStoreOptions {
  readonly persistSnooze?: (
    nodeId: string,
    sessionId: string,
    patch: SnoozePatchPayload,
  ) => Promise<SnoozePersistReceipt | void>;
  /**
   * Tri-state server snooze capability lookup:
   * - `true`: confirmed server-backed node
   * - `false`: confirmed legacy/local-only node
   * - `undefined`: node catalog not yet loaded (preserve localStorage, await confirmation)
   */
  readonly supportsServerSnooze?: (nodeId: string) => boolean | undefined;
}

export interface AutoWakeSessionSnapshot {
  readonly nodeId: string;
  readonly id: string;
  readonly status: string;
  readonly archivedAt?: string | null;
  readonly snoozeWakeSupported?: boolean;
  readonly snoozeWokenAt?: string | null;
  readonly snoozedUntil?: string | null;
  readonly snoozeIndefinite?: boolean | null;
  readonly pendingDialogsCount?: number;
  readonly result?: { readonly status?: string } | null;
}

interface SnoozeUndoPayload {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly message: string;
  readonly previous: SnoozeEntry | null;
  readonly previousWokenAt: number | null;
}

const WEEKDAY_MAP: Readonly<Record<string, number>> = {
  sun: 0,
  sunday: 0,
  вс: 0,
  воскресенье: 0,
  mon: 1,
  monday: 1,
  пн: 1,
  понедельник: 1,
  tue: 2,
  tues: 2,
  tuesday: 2,
  вт: 2,
  вторник: 2,
  wed: 3,
  wednesday: 3,
  ср: 3,
  среда: 3,
  thu: 4,
  thur: 4,
  thurs: 4,
  thursday: 4,
  чт: 4,
  четверг: 4,
  fri: 5,
  friday: 5,
  пт: 5,
  пятница: 5,
  sat: 6,
  saturday: 6,
  сб: 6,
  суббота: 6,
};

function parseClockParts(raw: string): { hour: number; minute: number } | null {
  const m = /^(\d{1,2}):(\d{2})$/.exec(raw);
  if (!m) return null;
  const hour = Number.parseInt(m[1]!, 10);
  const minute = Number.parseInt(m[2]!, 10);
  if (hour < 0 || hour > 23 || minute < 0 || minute > 59) return null;
  return { hour, minute };
}

function finalizeCustomUntilMs(untilMs: number, nowMs: number): number | null {
  if (!isValidSnoozeTimestamp(untilMs)) return null;
  const delta = untilMs - nowMs;
  if (!Number.isFinite(delta) || delta <= 0 || delta > MAX_CUSTOM_SNOOZE_MS) {
    return null;
  }
  return untilMs;
}

function localDateParts(ms: number): {
  year: number;
  month: number;
  day: number;
  weekday: number;
} {
  const d = new Date(ms);
  return {
    year: d.getFullYear(),
    month: d.getMonth(),
    day: d.getDate(),
    weekday: d.getDay(),
  };
}

function localTimestampMs(
  year: number,
  month: number,
  day: number,
  hour: number,
  minute: number,
): number {
  return new Date(year, month, day, hour, minute, 0, 0).getTime();
}

function exactCalendarTimestampMs(
  year: number,
  monthOneBased: number,
  day: number,
  hour: number,
  minute: number,
): number | null {
  const candidate = new Date(year, monthOneBased - 1, day, hour, minute, 0, 0);
  if (
    candidate.getFullYear() !== year ||
    candidate.getMonth() !== monthOneBased - 1 ||
    candidate.getDate() !== day
  ) {
    return null;
  }
  return candidate.getTime();
}

function isWakeStatus(session: AutoWakeSessionSnapshot): boolean {
  return (
    session.status === "waiting_input" ||
    session.status === "error" ||
    session.status === "failed" ||
    (session.pendingDialogsCount ?? 0) > 0 ||
    session.result?.status === "failed"
  );
}

function formatClockMs(ms: number): string {
  if (!isValidSnoozeTimestamp(ms)) return "—";
  return new Intl.DateTimeFormat("ru-RU", {
    hour: "2-digit",
    minute: "2-digit",
  }).format(ms);
}

export interface SnoozePresetHours {
  readonly morningHour?: number;
  readonly eveningHour?: number;
}

function clampSnoozeHour(raw: number | undefined, min: number, max: number, fallback: number): number {
  if (typeof raw === "number" && Number.isInteger(raw) && raw >= min && raw <= max) {
    return raw;
  }
  return fallback;
}

function formatHourClock(hour: number): string {
  return `${String(hour).padStart(2, "0")}:00`;
}

function nextMorningHourMs(nowMs: number, morningHour: number): number {
  const base = new Date(nowMs);
  return new Date(
    base.getFullYear(),
    base.getMonth(),
    base.getDate() + 1,
    morningHour,
    0,
    0,
    0,
  ).getTime();
}

function nextMondayHourMs(nowMs: number, morningHour: number): number {
  const base = new Date(nowMs);
  const day = base.getDay();
  const delta = day === 1 ? 7 : (8 - day) % 7;
  return new Date(
    base.getFullYear(),
    base.getMonth(),
    base.getDate() + delta,
    morningHour,
    0,
    0,
    0,
  ).getTime();
}

function formatWeekdayClockMs(ms: number): string {
  const wd = new Intl.DateTimeFormat("ru-RU", { weekday: "short" })
    .format(ms)
    .replace(/\.$/, "");
  return `${wd} ${formatClockMs(ms)}`;
}

function todayEveningHourMs(nowMs: number, eveningHour: number): number | null {
  const base = new Date(nowMs);
  if (base.getHours() >= eveningHour) return null;
  const evening = new Date(
    base.getFullYear(),
    base.getMonth(),
    base.getDate(),
    eveningHour,
    0,
    0,
    0,
  ).getTime();
  return evening > nowMs ? evening : null;
}

export function buildSnoozePresets(
  nowMs = Date.now(),
  hours?: SnoozePresetHours,
): readonly SnoozePreset[] {
  const morningHour = clampSnoozeHour(hours?.morningHour, 5, 12, 9);
  const eveningHour = clampSnoozeHour(hours?.eveningHour, 15, 23, 18);
  const presets: SnoozePreset[] = [
    {
      id: "1h",
      label: "Через 1 ч",
      hint: formatClockMs(nowMs + 1 * 60 * 60 * 1000),
      resolveUntilMs: (now) => now + 1 * 60 * 60 * 1000,
    },
    {
      id: "3h",
      label: "Через 3 ч",
      hint: formatClockMs(nowMs + 3 * 60 * 60 * 1000),
      resolveUntilMs: (now) => now + 3 * 60 * 60 * 1000,
    },
  ];
  const eveningMs = todayEveningHourMs(nowMs, eveningHour);
  if (eveningMs !== null) {
    presets.push({
      id: "evening",
      label: "Сегодня вечером",
      hint: formatHourClock(eveningHour),
      resolveUntilMs: (now) =>
        todayEveningHourMs(now, eveningHour) ?? nextMorningHourMs(now, morningHour),
    });
  }
  presets.push(
    {
      id: "tomorrow",
      label: "Завтра",
      hint: formatHourClock(morningHour),
      resolveUntilMs: (now) => nextMorningHourMs(now, morningHour),
    },
    {
      id: "monday",
      label: "В понедельник",
      hint: formatWeekdayClockMs(nextMondayHourMs(nowMs, morningHour)),
      resolveUntilMs: (now) => nextMondayHourMs(now, morningHour),
    },
  );
  return presets;
}

export function parseCustomSnoozeDuration(
  raw: string,
  nowMs = Date.now(),
  hours?: Pick<SnoozePresetHours, "morningHour">,
): number | null {
  if (!isValidSnoozeTimestamp(nowMs)) return null;
  const trimmed = raw.trim().toLowerCase().replace(/\s+/g, " ");
  if (!trimmed) return null;
  const defaultMorningHour = clampSnoozeHour(hours?.morningHour, 5, 12, 9);

  // 1. Relative duration: 45м, 2ч, 3д, 1w, 30m, 1.5h, 1,5ч
  const relMatch = /^(\d+(?:[.,]\d+)?)\s*(m|м|мин|min|h|ч|d|д|w|н)$/i.exec(trimmed);
  if (relMatch) {
    const amount = Number.parseFloat((relMatch[1] ?? "").replace(",", "."));
    if (!Number.isFinite(amount) || amount <= 0) return null;
    const unit = (relMatch[2] ?? "").toLowerCase();
    let unitMs = 0;
    if (unit === "m" || unit === "м" || unit === "мин" || unit === "min") {
      unitMs = 60 * 1000;
    } else if (unit === "h" || unit === "ч") {
      unitMs = 60 * 60 * 1000;
    } else if (unit === "d" || unit === "д") {
      unitMs = 24 * 60 * 60 * 1000;
    } else if (unit === "w" || unit === "н") {
      unitMs = 7 * 24 * 60 * 60 * 1000;
    } else {
      return null;
    }
    const deltaMs = Math.round(amount * unitMs);
    if (!Number.isFinite(deltaMs) || deltaMs <= 0 || deltaMs > MAX_CUSTOM_SNOOZE_MS) {
      return null;
    }
    return finalizeCustomUntilMs(nowMs + deltaMs, nowMs);
  }

  const base = localDateParts(nowMs);

  // 2. Bare HH:MM (today if in future, else tomorrow)
  const bareClock = parseClockParts(trimmed);
  if (bareClock) {
    const todayTs = localTimestampMs(
      base.year,
      base.month,
      base.day,
      bareClock.hour,
      bareClock.minute,
    );
    if (todayTs > nowMs) {
      return finalizeCustomUntilMs(todayTs, nowMs);
    }
    const tomorrowTs = localTimestampMs(
      base.year,
      base.month,
      base.day + 1,
      bareClock.hour,
      bareClock.minute,
    );
    return finalizeCustomUntilMs(tomorrowTs, nowMs);
  }

  // 3. tomorrow / tmr / завтра [HH:MM]
  const tomorrowMatch = /^(?:tomorrow|tmr|завтра)(?:\s+(?:в\s+|at\s+)?(\d{1,2}:\d{2}))?$/i.exec(
    trimmed,
  );
  if (tomorrowMatch) {
    const clock = tomorrowMatch[1]
      ? parseClockParts(tomorrowMatch[1])
      : { hour: defaultMorningHour, minute: 0 };
    if (!clock) return null;
    const untilMs = localTimestampMs(
      base.year,
      base.month,
      base.day + 1,
      clock.hour,
      clock.minute,
    );
    return finalizeCustomUntilMs(untilMs, nowMs);
  }

  // 4. Weekday EN/RU [HH:MM] (always next future occurrence, at least +1 day)
  const weekdayMatch = /^([a-zа-яё]+)(?:\s+(?:в\s+|at\s+)?(\d{1,2}:\d{2}))?$/i.exec(trimmed);
  if (weekdayMatch) {
    const targetDay = WEEKDAY_MAP[weekdayMatch[1]!];
    if (targetDay !== undefined) {
      const clock = weekdayMatch[2]
        ? parseClockParts(weekdayMatch[2])
        : { hour: defaultMorningHour, minute: 0 };
      if (!clock) return null;
      let deltaDays = (targetDay - base.weekday + 7) % 7;
      if (deltaDays === 0) deltaDays = 7;
      const untilMs = localTimestampMs(
        base.year,
        base.month,
        base.day + deltaDays,
        clock.hour,
        clock.minute,
      );
      return finalizeCustomUntilMs(untilMs, nowMs);
    }
  }

  // 5. DD.MM [HH:MM] (next future valid calendar occurrence)
  const dateMatch = /^(\d{1,2})\.(\d{1,2})(?:\s+(?:в\s+|at\s+)?(\d{1,2}:\d{2}))?$/.exec(
    trimmed,
  );
  if (dateMatch) {
    const day = Number.parseInt(dateMatch[1]!, 10);
    const month = Number.parseInt(dateMatch[2]!, 10);
    if (month < 1 || month > 12 || day < 1 || day > 31) return null;
    const maxDays =
      month === 2 ? 29 : month === 4 || month === 6 || month === 9 || month === 11 ? 30 : 31;
    if (day > maxDays) return null;
    const clock = dateMatch[3]
      ? parseClockParts(dateMatch[3])
      : { hour: defaultMorningHour, minute: 0 };
    if (!clock) return null;

    for (let yearOffset = 0; yearOffset <= 8; yearOffset += 1) {
      const year = base.year + yearOffset;
      const ts = exactCalendarTimestampMs(year, month, day, clock.hour, clock.minute);
      if (ts !== null && ts > nowMs) {
        return finalizeCustomUntilMs(ts, nowMs);
      }
    }
    return null;
  }

  return null;
}

export function formatSnoozeRemaining(untilMs: number, nowMs = Date.now()): string {
  if (!isValidSnoozeTimestamp(untilMs) || !isValidSnoozeTimestamp(nowMs)) {
    return "<1 мин";
  }
  const remainingMs = untilMs - nowMs;
  if (remainingMs < 60_000) {
    return "<1 мин";
  }
  const totalMinutes = Math.floor(remainingMs / 60_000);
  if (totalMinutes < 60) {
    return `${totalMinutes} мин`;
  }
  if (totalMinutes < 120) {
    const hours = Math.floor(totalMinutes / 60);
    const minutes = totalMinutes % 60;
    return minutes > 0 ? `${hours} ч ${minutes} мин` : `${hours} ч`;
  }
  const totalHours = Math.floor(totalMinutes / 60);
  if (totalHours < 24) {
    return `${totalHours} ч`;
  }
  const totalDays = Math.floor(totalHours / 24);
  return `${totalDays} дн`;
}

function localDayStartMs(ms: number): number {
  const d = new Date(ms);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

export function formatSnoozeUntil(untilMs: number, nowMs = Date.now()): string {
  if (!isValidSnoozeTimestamp(untilMs) || !isValidSnoozeTimestamp(nowMs)) {
    return "Отложено";
  }
  const dayDiff = Math.round(
    (localDayStartMs(untilMs) - localDayStartMs(nowMs)) / 86_400_000,
  );
  const time = formatClockMs(untilMs);
  if (dayDiff === 0) {
    return `До ${time}`;
  }
  if (dayDiff === 1) {
    return `До завтра, ${time}`;
  }
  const datePart = new Intl.DateTimeFormat("ru-RU", {
    day: "numeric",
    month: "short",
  }).format(untilMs);
  return `До ${datePart}, ${time}`;
}

export function formatSnoozeWoken(wokenAtMs: number, nowMs = Date.now()): string {
  if (!isValidSnoozeTimestamp(wokenAtMs) || !isValidSnoozeTimestamp(nowMs)) {
    return "Напоминание сработало";
  }
  const dayDiff = Math.round(
    (localDayStartMs(wokenAtMs) - localDayStartMs(nowMs)) / 86_400_000,
  );
  const time = formatClockMs(wokenAtMs);
  if (dayDiff === 0) {
    return `Напоминание сработало в ${time}`;
  }
  if (dayDiff === -1) {
    return `Напоминание сработало вчера в ${time}`;
  }
  const datePart = new Intl.DateTimeFormat("ru-RU", {
    day: "numeric",
    month: "short",
  }).format(wokenAtMs);
  return `Напоминание сработало ${datePart} в ${time}`;
}

function loadEntries(): Record<string, SnoozeEntry> {
  if (typeof window === "undefined" || !window.localStorage) {
    return Object.create(null);
  }
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return Object.create(null);
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    const out: Record<string, SnoozeEntry> = Object.create(null);
    if (!parsed || typeof parsed !== "object") return out;
    for (const [key, val] of Object.entries(parsed)) {
      if (!val || typeof val !== "object") continue;
      const obj = val as Record<string, unknown>;
      if (obj.kind === "forever") {
        out[key] = { kind: "forever" };
      } else if (
        obj.kind === "timed" &&
        typeof obj.untilMs === "number" &&
        isValidSnoozeTimestamp(obj.untilMs)
      ) {
        out[key] = { kind: "timed", untilMs: obj.untilMs };
      }
    }
    return out;
  } catch {
    return Object.create(null);
  }
}

function saveEntries(entries: Record<string, SnoozeEntry>): void {
  if (typeof window === "undefined" || !window.localStorage) return;
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(entries));
  } catch {
    // Ignore storage quota or privacy-mode errors.
  }
}

function formatIsoMs(ms: number): string {
  return new Date(ms).toISOString();
}

function sameSnoozeEntry(a: SnoozeEntry | undefined | null, b: SnoozeEntry | undefined | null): boolean {
  if (!a && !b) return true;
  if (!a || !b) return false;
  if (a.kind !== b.kind) return false;
  if (a.kind === "timed" && b.kind === "timed") {
    return a.untilMs === b.untilMs;
  }
  return true;
}

function expiredTimedSnoozeTransitionMs(
  prevEntry: SnoozeEntry | undefined,
  session: AutoWakeSessionSnapshot,
  nowMs: number,
): number | null {
  if (session.archivedAt || session.snoozeWakeSupported) return null;
  if (
    prevEntry?.kind === "timed" &&
    isValidSnoozeTimestamp(prevEntry.untilMs) &&
    prevEntry.untilMs <= nowMs
  ) {
    return prevEntry.untilMs;
  }
  return null;
}

function parseServerSnoozeEntry(
  session: AutoWakeSessionSnapshot,
  nowMs: number,
): SnoozeEntry | null {
  if (session.archivedAt) return null;
  if (session.snoozeIndefinite === true) {
    return { kind: "forever" };
  }
  if (session.snoozedUntil) {
    const parsed = Date.parse(session.snoozedUntil);
    if (isValidSnoozeTimestamp(parsed) && parsed > nowMs) {
      return { kind: "timed", untilMs: parsed };
    }
  }
  return null;
}

interface ServerSnoozeRecord {
  readonly wokenAt: number | null;
  readonly deadline: number | null;
  dismissedAt?: number;
  readonly nodeEpoch: string;
  readonly seq: number;
  readonly entry: SnoozeEntry | null;
}

interface QueuedSnoozeMutation {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly patch: SnoozePatchPayload;
  readonly toastId: number | null;
}

function loadWokenEntries(): Record<string, number> {
  if (typeof window === "undefined" || !window.localStorage) {
    return Object.create(null);
  }
  try {
    const raw = window.localStorage.getItem(WOKEN_STORAGE_KEY);
    if (!raw) return Object.create(null);
    const parsed = JSON.parse(raw) as unknown;
    const out: Record<string, number> = Object.create(null);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return out;
    for (const [key, val] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof val === "number" && isValidSnoozeTimestamp(val)) {
        out[key] = val;
      }
    }
    return out;
  } catch {
    return Object.create(null);
  }
}

function saveWokenEntries(entries: Record<string, number>): void {
  if (typeof window === "undefined" || !window.localStorage) return;
  try {
    window.localStorage.setItem(WOKEN_STORAGE_KEY, JSON.stringify(entries));
  } catch {
    // Ignore storage quota or privacy-mode errors.
  }
}

export class SnoozeStore {
  entries = $state<Record<string, SnoozeEntry>>(Object.create(null));
  wokenEntries = $state<Record<string, number>>(loadWokenEntries());
  openGroup = $state<"" | "timed" | "events" | "forever">("");
  errorNotice = $state<string | null>(null);
  private expiryTick = $state(0);
  private expiryTimer: ReturnType<typeof setTimeout> | null = null;
  private errorTimer: ReturnType<typeof setTimeout> | null = null;
  private readonly undoTimer = new VisibleUndoTimer<SnoozeUndoPayload>();
  private lastKnownWakeState: Record<string, boolean> = Object.create(null);
  private readonly persistSnooze: SnoozeStoreOptions["persistSnooze"];
  private readonly supportsServerSnoozeFn: SnoozeStoreOptions["supportsServerSnooze"];
  private desiredMutationByKey: Record<string, QueuedSnoozeMutation> = Object.create(null);
  private activeWorkerByKey: Record<string, true> = Object.create(null);
  private committedBarrierByKey: Record<string, { readonly nodeEpoch: string; readonly seq: number }> =
    Object.create(null);
  private lastServerStateByKey: Record<string, ServerSnoozeRecord> = Object.create(null);
  private cursorByNode: Record<string, { readonly nodeEpoch: string; readonly seq: number }> =
    Object.create(null);
  private deletedWhileInFlight: Record<string, true> = Object.create(null);
  private localBootstrapEntries: Record<string, SnoozeEntry> = Object.create(null);
  private serverSourcedKeys: Record<string, true> = Object.create(null);
  private readonly handleWindowResume = (): void => {
    if (typeof document !== "undefined" && document.visibilityState === "hidden") {
      return;
    }
    this.refreshExpired();
  };

  constructor(options?: SnoozeStoreOptions) {
    this.persistSnooze = options?.persistSnooze;
    this.supportsServerSnoozeFn = options?.supportsServerSnooze;
    // Load local-storage entries both for legacy fallback and for one-shot migration
    // of existing browser snoozes when upgrading a node to server-backed SQLite snooze.
    if (!this.persistSnooze || this.supportsServerSnoozeFn) {
      this.entries = loadEntries();
      if (this.persistSnooze) {
        for (const [key, entry] of Object.entries(this.entries)) {
          this.localBootstrapEntries[key] = entry;
        }
      }
    }
    this.promoteExpired(Date.now());
    this.scheduleNextExpiry();
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", this.handleWindowResume);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("focus", this.handleWindowResume);
    }
  }

  private serverSnoozeSupport(nodeId: string): boolean | undefined {
    if (!this.persistSnooze) return false;
    return this.supportsServerSnoozeFn ? this.supportsServerSnoozeFn(nodeId) : true;
  }

  private saveLocalWakes(entries: Record<string, number>): void {
    // Server reminders must disappear on reload if acknowledged on another device.
    const local = Object.entries(entries).filter(
      ([key, at]) => this.lastServerStateByKey[key]?.wokenAt !== at,
    );
    saveWokenEntries(Object.fromEntries(local));
  }

  private restoreServerWake(key: string, state: ServerSnoozeRecord | undefined): void {
    if (state?.wokenAt == null) return;
    this.wokenEntries = { ...this.wokenEntries, [key]: state.wokenAt };
    this.saveLocalWakes(this.wokenEntries);
  }

  private saveLocalOnlyEntries(): void {
    const out: Record<string, SnoozeEntry> = Object.create(null);
    for (const [key, entry] of Object.entries(this.entries)) {
      if (Object.hasOwn(this.serverSourcedKeys, key)) {
        continue;
      }
      const sepIdx = key.indexOf("\u0000");
      const nodeId = sepIdx >= 0 ? key.slice(0, sepIdx) : "";
      // Exclude confirmed server-backed nodes once migrated and entries hydrated
      // directly from shell snapshots/deltas; keep legacy (false), local edits
      // made while catalog is pending (undefined), and unconfirmed bootstrap entries intact.
      if (!nodeId || this.serverSnoozeSupport(nodeId) !== true) {
        out[key] = entry;
      }
    }
    for (const [key, entry] of Object.entries(this.localBootstrapEntries)) {
      if (!Object.hasOwn(out, key)) {
        out[key] = entry;
      }
    }
    saveEntries(out);
  }

  private setErrorNotice(message: string): void {
    this.errorNotice = message;
    if (this.errorTimer !== null) {
      clearTimeout(this.errorTimer);
    }
    if (typeof setTimeout !== "undefined") {
      this.errorTimer = setTimeout(() => {
        this.errorTimer = null;
        this.errorNotice = null;
      }, 5000);
    }
  }

  dismissError(): void {
    if (this.errorTimer !== null) {
      clearTimeout(this.errorTimer);
      this.errorTimer = null;
    }
    this.errorNotice = null;
  }

  private applyEntryLocal(
    key: string,
    entry: SnoozeEntry | null,
    serverSourced = false,
  ): void {
    const next: Record<string, SnoozeEntry> = { ...this.entries };
    if (entry === null) {
      delete next[key];
      delete this.serverSourcedKeys[key];
    } else {
      next[key] = entry;
      if (serverSourced) {
        this.serverSourcedKeys[key] = true;
      } else {
        delete this.serverSourcedKeys[key];
      }
    }
    this.entries = next;
    if (!this.persistSnooze || this.supportsServerSnoozeFn) {
      this.saveLocalOnlyEntries();
    }
    this.scheduleNextExpiry();
  }

  private dispatchServerPatch(
    nodeId: string,
    sessionId: string,
    patch: SnoozePatchPayload,
    toastId: number | null,
  ): void {
    if (!this.persistSnooze) return;
    const support = this.serverSnoozeSupport(nodeId);
    if (support === false) return;
    const key = sessionAddressKey(nodeId, sessionId);
    delete this.deletedWhileInFlight[key];
    this.desiredMutationByKey[key] = { nodeId, sessionId, patch, toastId };
    this.dismissError();
    if (support === true && !Object.hasOwn(this.activeWorkerByKey, key)) {
      void this.drainServerMutations(key);
    }
  }

  /**
   * Clears any deferred server snooze mutations queued while node capabilities
   * were still loading once the node is confirmed as a legacy peer.
   */
  dropDeferredMutationsForLegacyNode(nodeId: string): void {
    const prefix = `${nodeId}\u0000`;
    let dropped = false;
    for (const key of Object.keys(this.desiredMutationByKey)) {
      if (key.startsWith(prefix)) {
        delete this.desiredMutationByKey[key];
        dropped = true;
      }
    }
    if (dropped && this.supportsServerSnoozeFn) {
      this.saveLocalOnlyEntries();
    }
  }

  private async drainServerMutations(key: string): Promise<void> {
    if (!this.persistSnooze) return;
    this.activeWorkerByKey[key] = true;
    try {
      while (Object.hasOwn(this.desiredMutationByKey, key)) {
        const nextOp = this.desiredMutationByKey[key]!;
        delete this.desiredMutationByKey[key];
        try {
          const receipt = await this.persistSnooze(
            nextOp.nodeId,
            nextOp.sessionId,
            nextOp.patch,
          );
          if (Object.hasOwn(this.localBootstrapEntries, key)) {
            delete this.localBootstrapEntries[key];
            if (this.supportsServerSnoozeFn) {
              this.saveLocalOnlyEntries();
            }
          }
          if (Object.hasOwn(this.desiredMutationByKey, key)) {
            continue;
          }
          if (Object.hasOwn(this.deletedWhileInFlight, key)) {
            delete this.deletedWhileInFlight[key];
            this.applyEntryLocal(key, null);
            continue;
          }
          if (nextOp.patch.mode !== "none" && Object.hasOwn(this.entries, key)) {
            this.serverSourcedKeys[key] = true;
          }
          if (receipt && typeof receipt.seq === "number" && receipt.nodeEpoch) {
            const latest = this.lastServerStateByKey[key];
            if (
              latest &&
              (latest.nodeEpoch !== receipt.nodeEpoch || latest.seq >= receipt.seq)
            ) {
              delete this.committedBarrierByKey[key];
              this.restoreServerWake(key, latest);
              if (!sameSnoozeEntry(this.entries[key], latest.entry)) {
                this.applyEntryLocal(key, latest.entry, latest.entry !== null);
              }
            } else {
              this.committedBarrierByKey[key] = {
                nodeEpoch: receipt.nodeEpoch,
                seq: receipt.seq,
              };
            }
          }
        } catch {
          if (Object.hasOwn(this.desiredMutationByKey, key)) {
            continue;
          }
          const wasDeleted = Object.hasOwn(this.deletedWhileInFlight, key);
          delete this.deletedWhileInFlight[key];
          if (wasDeleted) {
            this.applyEntryLocal(key, null);
            if (nextOp.toastId !== null) {
              this.undoTimer.dismiss(nextOp.toastId);
            }
            continue;
          }
          if (Object.hasOwn(this.localBootstrapEntries, key)) {
            // Keep the unconfirmed entry in localStorage so a reload can retry migration.
            delete this.serverSourcedKeys[key];
            const nextEntries: Record<string, SnoozeEntry> = { ...this.entries };
            delete nextEntries[key];
            this.entries = nextEntries;
            this.scheduleNextExpiry();
            continue;
          }
          this.restoreServerWake(key, this.lastServerStateByKey[key]);
          const fallback = this.lastServerStateByKey[key]?.entry ?? null;
          this.applyEntryLocal(key, fallback, fallback !== null);
          if (nextOp.toastId !== null) {
            this.undoTimer.dismiss(nextOp.toastId);
          }
          this.setErrorNotice(
            nextOp.patch.mode === "ack"
              ? "Не удалось подтвердить напоминание"
              : nextOp.patch.mode === "none"
              ? "Не удалось вернуть задачу из отложенных"
              : "Не удалось сохранить откладывание задачи",
          );
        }
      }
    } finally {
      delete this.activeWorkerByKey[key];
      delete this.deletedWhileInFlight[key];
    }
  }

  private hasPendingLocalMutation(key: string): boolean {
    return Object.hasOwn(this.activeWorkerByKey, key) || Object.hasOwn(this.desiredMutationByKey, key);
  }

  private isBehindCommittedBarrier(key: string, nodeEpoch: string, seq: number): boolean {
    const barrier = this.committedBarrierByKey[key];
    if (!barrier) return false;
    if (barrier.nodeEpoch === nodeEpoch) {
      if (seq < barrier.seq) {
        return true;
      }
      delete this.committedBarrierByKey[key];
      return false;
    }
    delete this.committedBarrierByKey[key];
    return false;
  }

  private clearNodeBarriers(nodeId: string): void {
    const prefix = `${nodeId}\u0000`;
    for (const key of Object.keys(this.committedBarrierByKey)) {
      if (key.startsWith(prefix)) delete this.committedBarrierByKey[key];
    }
    // The new snapshot replaces every server record and prunes missing sessions.
    // Keep old wake timestamps until then to remove remotely acknowledged wakes.
  }

  private reconcileServerWake(
    key: string,
    session: AutoWakeSessionSnapshot,
    nodeEpoch: string,
    seq: number,
    entry: SnoozeEntry | null,
    mutableWoken: () => Record<string, number>,
  ): ServerSnoozeRecord | null {
    const previous = this.lastServerStateByKey[key];
    const at = session.snoozeWokenAt && !session.archivedAt && !entry
      ? Date.parse(session.snoozeWokenAt)
      : NaN;
    const wokenAt = isValidSnoozeTimestamp(at) ? at : null;
    // A replay can still carry the original deadline after the local timer expired.
    const deadline = session.snoozedUntil ? Date.parse(session.snoozedUntil) : null;
    const state: ServerSnoozeRecord = { nodeEpoch, seq, entry, wokenAt, deadline };
    this.lastServerStateByKey[key] = state;
    if (this.hasPendingLocalMutation(key) || this.isBehindCommittedBarrier(key, nodeEpoch, seq)) {
      return null;
    }
    if (wokenAt !== null) {
      // A local timer can fire and be dismissed before the expiry delta arrives.
      if (previous?.nodeEpoch === nodeEpoch && previous.dismissedAt === wokenAt) {
        this.dispatchServerPatch(session.nodeId, session.id, { mode: "ack", until: formatIsoMs(wokenAt) }, null);
        return null;
      }
      mutableWoken()[key] = wokenAt;
    } else if (previous?.nodeEpoch === nodeEpoch && deadline === previous.dismissedAt) {
      state.dismissedAt = deadline;
      return null;
    } else if (Object.hasOwn(this.wokenEntries, key) && (
      (session.snoozeWakeSupported && !session.snoozedUntil) ||
      previous?.wokenAt === this.wokenEntries[key]
    )) {
      delete mutableWoken()[key];
    }
    return state;
  }

  /**
   * Reconciles snooze entries for a node from an authoritative `shell.snapshot`,
   * enforcing the same `(nodeEpoch, seq)` monotonicity invariant as `ShellStore`.
   * While node capability confirmation (`GET /api/nodes`) is still pending,
   * server-emitted snooze entries are applied immediately without writing to
   * `localStorage` or disturbing unconfirmed legacy/bootstrap entries.
   */
  syncNodeSnapshot(
    nodeId: string,
    nodeEpoch: string,
    seq: number,
    items: readonly AutoWakeSessionSnapshot[],
    nowMs = Date.now(),
  ): void {
    const support = this.serverSnoozeSupport(nodeId);
    if (support === false) return;
    const confirmed = support === true;
    const prevCursor = this.cursorByNode[nodeId];
    if (prevCursor && prevCursor.nodeEpoch === nodeEpoch && seq < prevCursor.seq) {
      return;
    }
    if (prevCursor && prevCursor.nodeEpoch !== nodeEpoch) {
      this.clearNodeBarriers(nodeId);
    }
    this.cursorByNode[nodeId] = { nodeEpoch, seq };

    const seenKeys: Record<string, true> = Object.create(null);
    let next: Record<string, SnoozeEntry> | null = null;
    let nextWoken: Record<string, number> | null = null;
    let bootstrapChanged = false;
    const ensureMutable = (): Record<string, SnoozeEntry> => {
      if (next === null) {
        next = { ...this.entries };
      }
      return next;
    };
    const ensureMutableWoken = (): Record<string, number> => {
      if (nextWoken === null) {
        nextWoken = { ...this.wokenEntries };
      }
      return nextWoken;
    };

    for (const session of items) {
      const key = sessionAddressKey(nodeId, session.id);
      seenKeys[key] = true;
      const serverEntry = parseServerSnoozeEntry(session, nowMs);
      const state = this.reconcileServerWake(key, session, nodeEpoch, seq, serverEntry, ensureMutableWoken);
      if (!state) continue;
      const prevEntry = this.entries[key];
      const bootstrapEntry = this.localBootstrapEntries[key];
      if (state.wokenAt !== null) {
        if (bootstrapEntry) {
          delete this.localBootstrapEntries[key];
          bootstrapChanged = true;
        }
        delete this.serverSourcedKeys[key];
        if (prevEntry) delete ensureMutable()[key];
        continue;
      }
      if (bootstrapEntry !== undefined) {
        if (confirmed) {
          const shouldMigrate =
            serverEntry === null &&
            !session.archivedAt &&
            (bootstrapEntry.kind === "forever" ||
              (bootstrapEntry.kind === "timed" &&
                isValidSnoozeTimestamp(bootstrapEntry.untilMs) &&
                bootstrapEntry.untilMs > nowMs));
          if (shouldMigrate) {
            if (!sameSnoozeEntry(prevEntry, bootstrapEntry)) {
              ensureMutable()[key] = bootstrapEntry;
            }
            delete this.serverSourcedKeys[key];
            this.dispatchServerPatch(
              nodeId,
              session.id,
              bootstrapEntry.kind === "forever"
                ? { mode: "forever" }
                : { mode: "timed", until: formatIsoMs(bootstrapEntry.untilMs) },
              null,
            );
            continue;
          }
          delete this.localBootstrapEntries[key];
          bootstrapChanged = true;
        } else if (serverEntry === null) {
          if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
          continue;
        } else {
          delete this.localBootstrapEntries[key];
          bootstrapChanged = true;
        }
      }
      if (serverEntry === null) {
        if (!confirmed && !Object.hasOwn(this.serverSourcedKeys, key)) {
          if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
          continue;
        }
        delete this.serverSourcedKeys[key];
        if (!sameSnoozeEntry(prevEntry, null)) {
          delete ensureMutable()[key];
          const expiredAt = expiredTimedSnoozeTransitionMs(prevEntry, session, nowMs);
          if (expiredAt !== null) {
            ensureMutableWoken()[key] = expiredAt;
          } else if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
        } else if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
          delete ensureMutableWoken()[key];
        }
      } else {
        this.serverSourcedKeys[key] = true;
        if (!sameSnoozeEntry(prevEntry, serverEntry)) {
          ensureMutable()[key] = serverEntry;
          if (Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
        }
      }
    }

    const prefix = `${nodeId}\u0000`;
    for (const key of Object.keys(this.lastServerStateByKey)) {
      if (key.startsWith(prefix) && !Object.hasOwn(seenKeys, key)) {
        delete this.lastServerStateByKey[key];
      }
    }
    for (const key of Object.keys(this.entries)) {
      if (!key.startsWith(prefix) || Object.hasOwn(seenKeys, key)) {
        continue;
      }
      if (!confirmed && !Object.hasOwn(this.serverSourcedKeys, key)) {
        continue;
      }
      if (this.hasPendingLocalMutation(key)) {
        this.deletedWhileInFlight[key] = true;
        delete this.desiredMutationByKey[key];
        continue;
      }
      if (this.isBehindCommittedBarrier(key, nodeEpoch, seq)) {
        continue;
      }
      if (Object.hasOwn(this.localBootstrapEntries, key)) {
        delete this.localBootstrapEntries[key];
        bootstrapChanged = true;
      }
      delete this.serverSourcedKeys[key];
      delete ensureMutable()[key];
    }
    if (confirmed) {
      for (const key of Object.keys(this.localBootstrapEntries)) {
        if (key.startsWith(prefix) && !Object.hasOwn(seenKeys, key) && !this.hasPendingLocalMutation(key)) {
          delete this.localBootstrapEntries[key];
          bootstrapChanged = true;
        }
      }
    }
    for (const key of Object.keys(this.wokenEntries)) {
      if (key.startsWith(prefix) && !Object.hasOwn(seenKeys, key)) {
        delete ensureMutableWoken()[key];
      }
    }

    if (next !== null) {
      this.entries = next;
      if (this.supportsServerSnoozeFn && (confirmed || bootstrapChanged)) {
        this.saveLocalOnlyEntries();
      }
      this.scheduleNextExpiry();
    } else if (bootstrapChanged && this.supportsServerSnoozeFn) {
      this.saveLocalOnlyEntries();
    }
    if (nextWoken !== null) {
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
    if (confirmed) {
      let drainedDeferred = false;
      for (const key of Object.keys(this.desiredMutationByKey)) {
        if (key.startsWith(prefix) && !Object.hasOwn(this.activeWorkerByKey, key)) {
          drainedDeferred = true;
          void this.drainServerMutations(key);
        }
      }
      if (drainedDeferred && next === null && !bootstrapChanged && this.supportsServerSnoozeFn) {
        this.saveLocalOnlyEntries();
      }
    }
  }

  /**
   * Applies incremental `shell.delta` upserts and removals for a node without
   * disturbing unrelated sessions, dropping newer updates during in-flight writes,
   * or applying stale frames.
   */
  syncNodeDelta(
    nodeId: string,
    nodeEpoch: string,
    seq: number,
    upserts: readonly AutoWakeSessionSnapshot[],
    removedIds: readonly string[],
    nowMs = Date.now(),
  ): void {
    const support = this.serverSnoozeSupport(nodeId);
    if (support === false) return;
    const confirmed = support === true;
    const cursor = this.cursorByNode[nodeId];
    if (!cursor || cursor.nodeEpoch !== nodeEpoch || seq <= cursor.seq) {
      return;
    }
    this.cursorByNode[nodeId] = { nodeEpoch, seq };

    let next: Record<string, SnoozeEntry> | null = null;
    let nextWoken: Record<string, number> | null = null;
    let bootstrapChanged = false;
    const ensureMutable = (): Record<string, SnoozeEntry> => {
      if (next === null) {
        next = { ...this.entries };
      }
      return next;
    };
    const ensureMutableWoken = (): Record<string, number> => {
      if (nextWoken === null) {
        nextWoken = { ...this.wokenEntries };
      }
      return nextWoken;
    };

    for (const id of removedIds) {
      const key = sessionAddressKey(nodeId, id);
      delete this.committedBarrierByKey[key];
      delete this.lastServerStateByKey[key];
      if (!confirmed && !Object.hasOwn(this.serverSourcedKeys, key)) {
        if (Object.hasOwn(this.wokenEntries, key)) {
          delete ensureMutableWoken()[key];
        }
        continue;
      }
      if (this.hasPendingLocalMutation(key)) {
        this.deletedWhileInFlight[key] = true;
        delete this.desiredMutationByKey[key];
      }
      if (Object.hasOwn(this.localBootstrapEntries, key)) {
        delete this.localBootstrapEntries[key];
        bootstrapChanged = true;
      }
      delete this.serverSourcedKeys[key];
      if (Object.hasOwn(this.entries, key)) {
        delete ensureMutable()[key];
      }
      if (Object.hasOwn(this.wokenEntries, key)) {
        delete ensureMutableWoken()[key];
      }
    }

    for (const session of upserts) {
      const key = sessionAddressKey(nodeId, session.id);
      const serverEntry = parseServerSnoozeEntry(session, nowMs);
      const state = this.reconcileServerWake(key, session, nodeEpoch, seq, serverEntry, ensureMutableWoken);
      if (!state) continue;
      const prevEntry = this.entries[key];
      const bootstrapEntry = this.localBootstrapEntries[key];
      if (state.wokenAt !== null) {
        if (bootstrapEntry) {
          delete this.localBootstrapEntries[key];
          bootstrapChanged = true;
        }
        delete this.serverSourcedKeys[key];
        if (prevEntry) delete ensureMutable()[key];
        continue;
      }
      if (bootstrapEntry !== undefined) {
        if (confirmed) {
          // Only clear an unconfirmed bootstrap backup from a delta when the server
          // confirms a non-null snooze, the session is archived, or the timed entry expired.
          // Do NOT wipe a backup whose migration failed just because an unrelated delta arrived.
          const expiredBootstrap =
            bootstrapEntry.kind === "timed" &&
            (!isValidSnoozeTimestamp(bootstrapEntry.untilMs) || bootstrapEntry.untilMs <= nowMs);
          if (serverEntry !== null || session.archivedAt || expiredBootstrap) {
            delete this.localBootstrapEntries[key];
            bootstrapChanged = true;
          }
        } else if (serverEntry === null) {
          if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
          continue;
        } else {
          delete this.localBootstrapEntries[key];
          bootstrapChanged = true;
        }
      }
      if (serverEntry === null) {
        if (!confirmed && !Object.hasOwn(this.serverSourcedKeys, key)) {
          if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
          continue;
        }
        delete this.serverSourcedKeys[key];
        if (!sameSnoozeEntry(prevEntry, null)) {
          delete ensureMutable()[key];
          const expiredAt = expiredTimedSnoozeTransitionMs(prevEntry, session, nowMs);
          if (expiredAt !== null) {
            ensureMutableWoken()[key] = expiredAt;
          } else if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
        } else if (session.archivedAt && Object.hasOwn(this.wokenEntries, key)) {
          delete ensureMutableWoken()[key];
        }
      } else {
        this.serverSourcedKeys[key] = true;
        if (!sameSnoozeEntry(prevEntry, serverEntry)) {
          ensureMutable()[key] = serverEntry;
          if (Object.hasOwn(this.wokenEntries, key)) {
            delete ensureMutableWoken()[key];
          }
        }
      }
    }

    if (next !== null) {
      this.entries = next;
      if (bootstrapChanged && this.supportsServerSnoozeFn) {
        this.saveLocalOnlyEntries();
      }
      this.scheduleNextExpiry();
    } else if (bootstrapChanged && this.supportsServerSnoozeFn) {
      this.saveLocalOnlyEntries();
    }
    if (nextWoken !== null) {
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
  }

  get undoToast(): SnoozeUndoToastState | null {
    const current = this.undoTimer.entry;
    if (!current) return null;
    return {
      id: current.id,
      nodeId: current.payload.nodeId,
      sessionId: current.payload.sessionId,
      message: current.payload.message,
      previous: current.payload.previous,
      remainingMs: current.remainingMs,
      durationMs: current.durationMs,
      paused: current.paused,
    };
  }

  get(nodeId: string, sessionId: string, nowMs?: number): SnoozeEntry | null {
    void this.expiryTick;
    const key = sessionAddressKey(nodeId, sessionId);
    const entry = this.entries[key];
    if (!entry) return null;
    if (entry.kind === "timed") {
      if (!isValidSnoozeTimestamp(entry.untilMs)) return null;
      const effectiveNow = nowMs ?? Date.now();
      if (entry.untilMs <= effectiveNow) {
        return null;
      }
    }
    return entry;
  }

  getWokenAt(nodeId: string, sessionId: string, nowMs?: number): number | null {
    void this.expiryTick;
    const key = sessionAddressKey(nodeId, sessionId);
    const entry = this.entries[key];
    if (entry) {
      if (entry.kind === "timed" && isValidSnoozeTimestamp(entry.untilMs)) {
        const effectiveNow = nowMs ?? Date.now();
        if (entry.untilMs <= effectiveNow) {
          return entry.untilMs;
        }
      }
      return null;
    }
    const wokenAt = this.wokenEntries[key];
    return typeof wokenAt === "number" && isValidSnoozeTimestamp(wokenAt)
      ? wokenAt
      : null;
  }

  clearWoken(nodeId: string, sessionId: string, acknowledge = true): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const at = this.getWokenAt(nodeId, sessionId);
    const server = this.lastServerStateByKey[key];
    if (acknowledge && at !== null && server) {
      if (server.wokenAt === at) {
        this.dispatchServerPatch(nodeId, sessionId, { mode: "ack", until: formatIsoMs(at) }, null);
      } else if (server.deadline === at) {
        server.dismissedAt = at;
      }
    }
    const activeEntry = this.entries[key];
    if (
      activeEntry?.kind === "timed" &&
      (!isValidSnoozeTimestamp(activeEntry.untilMs) || activeEntry.untilMs <= Date.now())
    ) {
      this.applyEntryLocal(key, null);
    }
    if (Object.hasOwn(this.wokenEntries, key)) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
  }

  snoozeTimed(
    nodeId: string,
    sessionId: string,
    untilMs: number,
    options?: { readonly silent?: boolean },
  ): void {
    if (!isValidSnoozeTimestamp(untilMs)) return;
    const key = sessionAddressKey(nodeId, sessionId);
    delete this.localBootstrapEntries[key];
    const previous = this.get(nodeId, sessionId);
    const previousWokenAt = this.getWokenAt(nodeId, sessionId);
    this.applyEntryLocal(key, { kind: "timed", untilMs });
    if (Object.hasOwn(this.wokenEntries, key)) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
    let toastId: number | null = null;
    if (!options?.silent) {
      this.undoTimer.open(
        {
          nodeId,
          sessionId,
          previous,
          previousWokenAt,
          message: formatSnoozeUntil(untilMs),
        },
        UNDO_DURATION_MS,
      );
      toastId = this.undoTimer.entry?.id ?? null;
    }
    this.dispatchServerPatch(
      nodeId,
      sessionId,
      { mode: "timed", until: formatIsoMs(untilMs) },
      toastId,
    );
  }

  snoozeForever(
    nodeId: string,
    sessionId: string,
    options?: { readonly silent?: boolean },
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    delete this.localBootstrapEntries[key];
    const previous = this.get(nodeId, sessionId);
    const previousWokenAt = this.getWokenAt(nodeId, sessionId);
    this.applyEntryLocal(key, { kind: "forever" });
    if (Object.hasOwn(this.wokenEntries, key)) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
    let toastId: number | null = null;
    if (!options?.silent) {
      this.undoTimer.open(
        {
          nodeId,
          sessionId,
          previous,
          previousWokenAt,
          message: "Без срока",
        },
        UNDO_DURATION_MS,
      );
      toastId = this.undoTimer.entry?.id ?? null;
    }
    this.dispatchServerPatch(
      nodeId,
      sessionId,
      { mode: "forever" },
      toastId,
    );
  }

  /**
   * Clears local snooze state after user-initiated session activity is accepted
   * on a legacy node. Server-backed nodes clear snooze atomically in SQLite and
   * reconcile via shell deltas without a redundant PATCH.
   */
  wakeOnAcceptedActivity(nodeId: string, sessionId: string): void {
    this.clearWoken(nodeId, sessionId, false);
    if (this.serverSnoozeSupport(nodeId) !== false) return;
    this.unsnooze(nodeId, sessionId, { silent: true });
  }

  unsnooze(
    nodeId: string,
    sessionId: string,
    options?: { readonly silent?: boolean },
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    delete this.localBootstrapEntries[key];
    const hadEntry = Object.hasOwn(this.entries, key);
    const hadWoken = Object.hasOwn(this.wokenEntries, key);
    if (!hadEntry && !hadWoken) return;
    const previous = this.get(nodeId, sessionId);
    const previousWokenAt = this.getWokenAt(nodeId, sessionId);
    if (hadEntry) {
      this.applyEntryLocal(key, null);
    }
    if (hadWoken) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
    let toastId: number | null = null;
    if (!options?.silent && previous) {
      this.undoTimer.open(
        {
          nodeId,
          sessionId,
          previous,
          previousWokenAt,
          message: "Возвращена",
        },
        UNDO_DURATION_MS,
      );
      toastId = this.undoTimer.entry?.id ?? null;
    }
    this.dispatchServerPatch(
      nodeId,
      sessionId,
      { mode: "none" },
      toastId,
    );
  }

  undoLast(): void {
    const current = this.undoTimer.entry;
    if (!current) return;
    const { nodeId, sessionId, previous, previousWokenAt } = current.payload;
    this.undoTimer.dismiss(current.id);
    if (previous === null) {
      this.unsnooze(nodeId, sessionId, { silent: true });
      if (previousWokenAt !== null && isValidSnoozeTimestamp(previousWokenAt)) {
        const key = sessionAddressKey(nodeId, sessionId);
        const nextWoken: Record<string, number> = {
          ...this.wokenEntries,
          [key]: previousWokenAt,
        };
        this.wokenEntries = nextWoken;
        this.saveLocalWakes(nextWoken);
      }
    } else if (previous.kind === "forever") {
      this.snoozeForever(nodeId, sessionId, { silent: true });
    } else if (previous.untilMs > Date.now()) {
      this.snoozeTimed(nodeId, sessionId, previous.untilMs, { silent: true });
    } else if (this.serverSnoozeSupport(nodeId) === false) {
      this.snoozeTimed(nodeId, sessionId, previous.untilMs, { silent: true });
    } else {
      this.unsnooze(nodeId, sessionId, { silent: true });
      const key = sessionAddressKey(nodeId, sessionId);
      const nextWoken: Record<string, number> = {
        ...this.wokenEntries,
        [key]: previous.untilMs,
      };
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
  }

  dismissUndo(expectedId?: number): void {
    this.undoTimer.dismiss(expectedId);
  }

  setUndoHover(hovered: boolean, owner?: symbol): void {
    this.undoTimer.setHover(hovered, owner);
  }

  setUndoFocus(focused: boolean, owner?: symbol): void {
    this.undoTimer.setFocus(focused, owner);
  }

  /**
   * Automatically wakes snoozed (non-archived) sessions when they transition
   * into waiting_input or error/failed. First observation records baseline
   * without waking, so a manually snoozed already-settled session stays snoozed.
   */
  syncAutoWake(sessions: readonly AutoWakeSessionSnapshot[]): readonly string[] {
    const seen: Record<string, true> = Object.create(null);
    const woken: string[] = [];
    for (const session of sessions) {
      const key = sessionAddressKey(session.nodeId, session.id);
      seen[key] = true;
      const wakeNow = isWakeStatus(session);
      const hadPrev = Object.hasOwn(this.lastKnownWakeState, key);
      const prevWake = hadPrev ? this.lastKnownWakeState[key] : undefined;
      this.lastKnownWakeState[key] = wakeNow;
      if (session.archivedAt && this.getWokenAt(session.nodeId, session.id) !== null) {
        this.clearWoken(session.nodeId, session.id, false);
      }
      if (
        prevWake === false &&
        wakeNow &&
        !session.archivedAt &&
        this.serverSnoozeSupport(session.nodeId) === false &&
        this.get(session.nodeId, session.id) !== null
      ) {
        this.unsnooze(session.nodeId, session.id, { silent: true });
        woken.push(key);
      }
    }
    for (const key of Object.keys(this.lastKnownWakeState)) {
      if (!Object.hasOwn(seen, key)) {
        delete this.lastKnownWakeState[key];
      }
    }
    return woken;
  }

  clearForNodeSessions(nodeId: string, sessionIds: readonly string[]): void {
    let entriesChanged = false;
    let wokenChanged = false;
    const next: Record<string, SnoozeEntry> = { ...this.entries };
    const nextWoken: Record<string, number> = { ...this.wokenEntries };
    for (const id of sessionIds) {
      const key = sessionAddressKey(nodeId, id);
      if (Object.hasOwn(next, key)) {
        delete next[key];
        delete this.serverSourcedKeys[key];
        entriesChanged = true;
      }
      if (Object.hasOwn(nextWoken, key)) {
        delete nextWoken[key];
        wokenChanged = true;
      }
    }
    if (entriesChanged) {
      this.entries = next;
      if (!this.persistSnooze || this.supportsServerSnoozeFn) {
        this.saveLocalOnlyEntries();
      }
      this.scheduleNextExpiry();
    }
    if (wokenChanged) {
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
  }

  refreshExpired(now = Date.now()): void {
    const expired = this.promoteExpired(now);
    const hasWoken = Object.keys(this.wokenEntries).length > 0;
    if (expired || hasWoken) {
      this.expiryTick += 1;
    }
    this.scheduleNextExpiry();
  }

  destroy(): void {
    if (this.expiryTimer !== null) {
      clearTimeout(this.expiryTimer);
      this.expiryTimer = null;
    }
    if (this.errorTimer !== null) {
      clearTimeout(this.errorTimer);
      this.errorTimer = null;
    }
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", this.handleWindowResume);
    }
    if (typeof window !== "undefined") {
      window.removeEventListener("focus", this.handleWindowResume);
    }
    this.undoTimer.destroy();
  }

  private promoteExpired(now: number): boolean {
    let entriesChanged = false;
    let wokenChanged = false;
    const next: Record<string, SnoozeEntry> = Object.create(null);
    const nextWoken: Record<string, number> = { ...this.wokenEntries };
    for (const [key, entry] of Object.entries(this.entries)) {
      if (entry.kind === "timed") {
        if (!isValidSnoozeTimestamp(entry.untilMs)) {
          delete this.serverSourcedKeys[key];
          entriesChanged = true;
          continue;
        }
        if (entry.untilMs <= now) {
          delete this.serverSourcedKeys[key];
          entriesChanged = true;
          nextWoken[key] = entry.untilMs;
          wokenChanged = true;
          continue;
        }
      }
      next[key] = entry;
      if (Object.hasOwn(nextWoken, key)) {
        delete nextWoken[key];
        wokenChanged = true;
      }
    }
    if (entriesChanged) {
      this.entries = next;
      if (!this.persistSnooze || this.supportsServerSnoozeFn) {
        this.saveLocalOnlyEntries();
      }
    }
    if (wokenChanged) {
      this.wokenEntries = nextWoken;
      this.saveLocalWakes(nextWoken);
    }
    return entriesChanged;
  }

  private scheduleNextExpiry(): void {
    if (this.expiryTimer !== null) {
      clearTimeout(this.expiryTimer);
      this.expiryTimer = null;
    }
    if (typeof setTimeout === "undefined") return;
    const now = Date.now();
    let earliest = Number.POSITIVE_INFINITY;
    for (const entry of Object.values(this.entries)) {
      if (
        entry.kind === "timed" &&
        isValidSnoozeTimestamp(entry.untilMs) &&
        entry.untilMs < earliest
      ) {
        earliest = entry.untilMs;
      }
    }
    if (!Number.isFinite(earliest)) return;
    const delay = Math.min(MAX_TIMEOUT_MS, Math.max(50, earliest - now + 50));
    this.expiryTimer = setTimeout(() => {
      this.expiryTimer = null;
      this.promoteExpired(Date.now());
      this.expiryTick += 1;
      this.scheduleNextExpiry();
    }, delay);
  }
}
