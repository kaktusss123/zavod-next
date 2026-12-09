import { sessionAddressKey } from "../lib/sessionList.js";

const STORAGE_KEY = "zavod:snoozed:v1";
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
  const trimmed = raw.trim().toLowerCase();
  const m = /^(\d+)\s*(m|м|мин|h|ч|d|д|w|н)$/i.exec(trimmed);
  if (!m) return null;
  const amount = Number.parseInt(m[1] ?? "0", 10);
  if (!Number.isSafeInteger(amount) || amount <= 0) return null;
  const unit = (m[2] ?? "").toLowerCase();
  let unitMs = 0;
  if (unit === "m" || unit === "м" || unit === "мин") unitMs = 60 * 1000;
  else if (unit === "h" || unit === "ч") unitMs = 60 * 60 * 1000;
  else if (unit === "d" || unit === "д") unitMs = 24 * 60 * 60 * 1000;
  else if (unit === "w" || unit === "н") unitMs = 7 * 24 * 60 * 60 * 1000;
  else return null;
  const deltaMs = amount * unitMs;
  if (!Number.isFinite(deltaMs) || deltaMs <= 0 || deltaMs > MAX_CUSTOM_SNOOZE_MS) {
    return null;
  }
  const untilMs = nowMs + deltaMs;
  return isValidSnoozeTimestamp(untilMs) ? untilMs : null;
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

export class SnoozeStore {
  entries = $state<Record<string, SnoozeEntry>>(loadEntries());
  timedOpen = $state(false);
  foreverOpen = $state(false);
  private expiryTick = $state(0);
  private expiryTimer: ReturnType<typeof setTimeout> | null = null;

  constructor() {
    this.scheduleNextExpiry();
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

  snoozeTimed(nodeId: string, sessionId: string, untilMs: number): void {
    if (!isValidSnoozeTimestamp(untilMs)) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const next: Record<string, SnoozeEntry> = { ...this.entries, [key]: { kind: "timed", untilMs } };
    this.entries = next;
    saveEntries(next);
    this.scheduleNextExpiry();
  }

  snoozeForever(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const next: Record<string, SnoozeEntry> = { ...this.entries, [key]: { kind: "forever" } };
    this.entries = next;
    saveEntries(next);
    this.scheduleNextExpiry();
  }

  unsnooze(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    if (!Object.hasOwn(this.entries, key)) return;
    const next: Record<string, SnoozeEntry> = { ...this.entries };
    delete next[key];
    this.entries = next;
    saveEntries(next);
    this.scheduleNextExpiry();
  }

  clearForNodeSessions(nodeId: string, sessionIds: readonly string[]): void {
    let changed = false;
    const next: Record<string, SnoozeEntry> = { ...this.entries };
    for (const id of sessionIds) {
      const key = sessionAddressKey(nodeId, id);
      if (Object.hasOwn(next, key)) {
        delete next[key];
        changed = true;
      }
    }
    if (changed) {
      this.entries = next;
      saveEntries(next);
      this.scheduleNextExpiry();
    }
  }

  destroy(): void {
    if (this.expiryTimer !== null) {
      clearTimeout(this.expiryTimer);
      this.expiryTimer = null;
    }
  }

  private pruneExpired(now: number): void {
    let changed = false;
    const next: Record<string, SnoozeEntry> = Object.create(null);
    for (const [key, entry] of Object.entries(this.entries)) {
      if (
        entry.kind === "timed" &&
        (!isValidSnoozeTimestamp(entry.untilMs) || entry.untilMs <= now)
      ) {
        changed = true;
        continue;
      }
      next[key] = entry;
    }
    if (changed) {
      this.entries = next;
      saveEntries(next);
    }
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
        entry.untilMs > now &&
        entry.untilMs < earliest
      ) {
        earliest = entry.untilMs;
      }
    }
    if (!Number.isFinite(earliest)) return;
    const delay = Math.min(MAX_TIMEOUT_MS, Math.max(50, earliest - now + 50));
    this.expiryTimer = setTimeout(() => {
      this.expiryTimer = null;
      this.pruneExpired(Date.now());
      this.expiryTick += 1;
      this.scheduleNextExpiry();
    }, delay);
  }
}
