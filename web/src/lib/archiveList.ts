import type { NodeInfo, SessionSummary } from "../gen/client.js";
import { matchesSessionFilter } from "./sessionList.js";

export interface ArchiveDayGroup {
  readonly key: string;
  readonly label: string;
  readonly items: readonly SessionSummary[];
}

export function filterArchiveItems(
  items: readonly SessionSummary[],
  nodesById: Readonly<Record<string, NodeInfo>>,
  archiveQuery: string,
): readonly SessionSummary[] {
  const q = archiveQuery.trim();
  if (!q) return items;
  return items.filter((item) =>
    matchesSessionFilter(
      item,
      nodesById[item.nodeId]?.name ?? item.nodeId,
      q,
      "all",
    ),
  );
}

function localDayKey(date: Date): string {
  const y = date.getFullYear();
  const m = String(date.getMonth() + 1).padStart(2, "0");
  const d = String(date.getDate()).padStart(2, "0");
  return `${y}-${m}-${d}`;
}

export function localDayStartMs(nowMs: number = Date.now()): number {
  return new Date(nowMs).setHours(0, 0, 0, 0);
}

/**
 * Computes milliseconds until just after the next local calendar midnight.
 * Uses local setHours(24, 0, 0, 0) so 23-hour and 25-hour DST days stay exact.
 */
export function msUntilNextLocalMidnight(nowMs: number): number {
  const nextMidnightMs = new Date(nowMs).setHours(24, 0, 0, 0);
  return Math.max(50, nextMidnightMs - nowMs + 50);
}

function formatArchiveDayLabel(date: Date, now: Date): string {
  const todayKey = localDayKey(now);
  const key = localDayKey(date);
  if (key === todayKey) return "Сегодня";

  const yesterday = new Date(
    now.getFullYear(),
    now.getMonth(),
    now.getDate() - 1,
  );
  if (key === localDayKey(yesterday)) return "Вчера";

  const sameYear = date.getFullYear() === now.getFullYear();
  try {
    return new Intl.DateTimeFormat("ru-RU", {
      day: "numeric",
      month: "short",
      ...(sameYear ? {} : { year: "numeric" }),
    }).format(date);
  } catch {
    return key;
  }
}

export function sortArchivedNewestFirst(
  items: readonly SessionSummary[],
): SessionSummary[] {
  return [...items].sort((a, b) => {
    const aTime = Date.parse(a.archivedAt ?? a.updatedAt);
    const bTime = Date.parse(b.archivedAt ?? b.updatedAt);
    const aValid = !Number.isNaN(aTime);
    const bValid = !Number.isNaN(bTime);
    if (aValid && bValid && aTime !== bTime) {
      return bTime - aTime;
    }
    const nodeCmp = a.nodeId.localeCompare(b.nodeId);
    if (nodeCmp !== 0) return nodeCmp;
    return a.id.localeCompare(b.id);
  });
}

export function groupArchiveByDay(
  items: readonly SessionSummary[],
  now: Date = new Date(),
): ArchiveDayGroup[] {
  const sorted = sortArchivedNewestFirst(items);
  const groups: ArchiveDayGroup[] = [];
  const byKey = new Map<string, SessionSummary[]>();

  for (const item of sorted) {
    const raw = item.archivedAt ?? item.updatedAt;
    const parsed = new Date(raw);
    const valid = !Number.isNaN(parsed.getTime());
    const key = valid ? localDayKey(parsed) : "unknown";
    let list = byKey.get(key);
    if (!list) {
      list = [];
      byKey.set(key, list);
      groups.push({
        key,
        label: valid ? formatArchiveDayLabel(parsed, now) : "Без даты",
        items: list,
      });
    }
    list.push(item);
  }

  return groups;
}
