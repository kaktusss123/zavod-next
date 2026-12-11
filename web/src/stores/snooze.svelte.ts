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

export interface AutoWakeSessionSnapshot {
  readonly nodeId: string;
  readonly id: string;
  readonly status: string;
  readonly archivedAt?: string | null;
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

function nextMorningNineMs(nowMs: number): number {
  const base = new Date(nowMs);
  return new Date(
    base.getFullYear(),
    base.getMonth(),
    base.getDate() + 1,
    9,
    0,
    0,
    0,
  ).getTime();
}

function nextMondayNineMs(nowMs: number): number {
  const base = new Date(nowMs);
  const day = base.getDay();
  const delta = day === 1 ? 7 : (8 - day) % 7;
  return new Date(
    base.getFullYear(),
    base.getMonth(),
    base.getDate() + delta,
    9,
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

function todayEveningEighteenMs(nowMs: number): number | null {
  const base = new Date(nowMs);
  if (base.getHours() >= 18) return null;
  const evening = new Date(
    base.getFullYear(),
    base.getMonth(),
    base.getDate(),
    18,
    0,
    0,
    0,
  ).getTime();
  return evening > nowMs ? evening : null;
}

export function buildSnoozePresets(nowMs = Date.now()): readonly SnoozePreset[] {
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
  const eveningMs = todayEveningEighteenMs(nowMs);
  if (eveningMs !== null) {
    presets.push({
      id: "evening",
      label: "Сегодня вечером",
      hint: "18:00",
      resolveUntilMs: (now) => todayEveningEighteenMs(now) ?? nextMorningNineMs(now),
    });
  }
  presets.push(
    {
      id: "tomorrow",
      label: "Завтра",
      hint: "09:00",
      resolveUntilMs: (now) => nextMorningNineMs(now),
    },
    {
      id: "monday",
      label: "В понедельник",
      hint: formatWeekdayClockMs(nextMondayNineMs(nowMs)),
      resolveUntilMs: (now) => nextMondayNineMs(now),
    },
  );
  return presets;
}

export function parseCustomSnoozeDuration(raw: string, nowMs = Date.now()): number | null {
  if (!isValidSnoozeTimestamp(nowMs)) return null;
  const trimmed = raw.trim().toLowerCase().replace(/\s+/g, " ");
  if (!trimmed) return null;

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
    const clock = tomorrowMatch[1] ? parseClockParts(tomorrowMatch[1]) : { hour: 9, minute: 0 };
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
        : { hour: 9, minute: 0 };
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
    const clock = dateMatch[3] ? parseClockParts(dateMatch[3]) : { hour: 9, minute: 0 };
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
  entries = $state<Record<string, SnoozeEntry>>(loadEntries());
  wokenEntries = $state<Record<string, number>>(loadWokenEntries());
  timedOpen = $state(false);
  foreverOpen = $state(false);
  private expiryTick = $state(0);
  private expiryTimer: ReturnType<typeof setTimeout> | null = null;
  private readonly undoTimer = new VisibleUndoTimer<SnoozeUndoPayload>();
  private lastKnownWakeState: Record<string, boolean> = Object.create(null);
  private readonly handleWindowResume = (): void => {
    if (typeof document !== "undefined" && document.visibilityState === "hidden") {
      return;
    }
    this.refreshExpired();
  };

  constructor() {
    this.promoteExpired(Date.now());
    this.scheduleNextExpiry();
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", this.handleWindowResume);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("focus", this.handleWindowResume);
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

  clearWoken(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    let entriesChanged = false;
    const activeEntry = this.entries[key];
    if (
      activeEntry?.kind === "timed" &&
      (!isValidSnoozeTimestamp(activeEntry.untilMs) || activeEntry.untilMs <= Date.now())
    ) {
      const nextEntries: Record<string, SnoozeEntry> = { ...this.entries };
      delete nextEntries[key];
      this.entries = nextEntries;
      saveEntries(nextEntries);
      entriesChanged = true;
    }
    if (Object.hasOwn(this.wokenEntries, key)) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      saveWokenEntries(nextWoken);
    }
    if (entriesChanged) {
      this.scheduleNextExpiry();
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
    const previous = this.get(nodeId, sessionId);
    const previousWokenAt = this.getWokenAt(nodeId, sessionId);
    const next: Record<string, SnoozeEntry> = { ...this.entries, [key]: { kind: "timed", untilMs } };
    this.entries = next;
    saveEntries(next);
    if (Object.hasOwn(this.wokenEntries, key)) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      saveWokenEntries(nextWoken);
    }
    this.scheduleNextExpiry();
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
    }
  }

  snoozeForever(
    nodeId: string,
    sessionId: string,
    options?: { readonly silent?: boolean },
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const previous = this.get(nodeId, sessionId);
    const previousWokenAt = this.getWokenAt(nodeId, sessionId);
    const next: Record<string, SnoozeEntry> = { ...this.entries, [key]: { kind: "forever" } };
    this.entries = next;
    saveEntries(next);
    if (Object.hasOwn(this.wokenEntries, key)) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      saveWokenEntries(nextWoken);
    }
    this.scheduleNextExpiry();
    if (!options?.silent) {
      this.undoTimer.open(
        {
          nodeId,
          sessionId,
          previous,
          previousWokenAt,
          message: "Отложена без срока",
        },
        UNDO_DURATION_MS,
      );
    }
  }

  unsnooze(
    nodeId: string,
    sessionId: string,
    options?: { readonly silent?: boolean },
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const hadEntry = Object.hasOwn(this.entries, key);
    const hadWoken = Object.hasOwn(this.wokenEntries, key);
    if (!hadEntry && !hadWoken) return;
    const previous = this.get(nodeId, sessionId);
    const previousWokenAt = this.getWokenAt(nodeId, sessionId);
    if (hadEntry) {
      const next: Record<string, SnoozeEntry> = { ...this.entries };
      delete next[key];
      this.entries = next;
      saveEntries(next);
      this.scheduleNextExpiry();
    }
    if (hadWoken) {
      const nextWoken: Record<string, number> = { ...this.wokenEntries };
      delete nextWoken[key];
      this.wokenEntries = nextWoken;
      saveWokenEntries(nextWoken);
    }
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
    }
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
        saveWokenEntries(nextWoken);
      }
    } else if (previous.kind === "forever") {
      this.snoozeForever(nodeId, sessionId, { silent: true });
    } else {
      this.snoozeTimed(nodeId, sessionId, previous.untilMs, { silent: true });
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
        this.clearWoken(session.nodeId, session.id);
      }
      if (
        prevWake === false &&
        wakeNow &&
        !session.archivedAt &&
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
        entriesChanged = true;
      }
      if (Object.hasOwn(nextWoken, key)) {
        delete nextWoken[key];
        wokenChanged = true;
      }
    }
    if (entriesChanged) {
      this.entries = next;
      saveEntries(next);
      this.scheduleNextExpiry();
    }
    if (wokenChanged) {
      this.wokenEntries = nextWoken;
      saveWokenEntries(nextWoken);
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
          entriesChanged = true;
          continue;
        }
        if (entry.untilMs <= now) {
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
      saveEntries(next);
    }
    if (wokenChanged) {
      this.wokenEntries = nextWoken;
      saveWokenEntries(nextWoken);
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
