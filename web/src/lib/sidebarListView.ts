import type { NodeInfo, SessionSummary } from "../gen/client.js";
import type { SnoozeStore } from "../stores/snooze.svelte.js";
import type { ScopedArchiveError } from "../stores/archive.svelte.js";
import { filterArchiveItems, sortArchivedNewestFirst } from "./archiveList.js";
import { isArchivedGroupItem } from "./archivePolicy.js";
import {
  classifySessionTone,
  matchesSessionFilter,
  sessionAddressKey,
  type SessionStatusFilter,
  type SessionTone,
} from "./sessionList.js";

const ACTIVE_TONE_RANK: Readonly<Record<SessionTone, number>> = {
  error: 0,
  attention: 1,
  result: 2,
  running: 3,
  calm: 4,
};

export function activeSessionStatusRank(item: SessionSummary): number {
  return ACTIVE_TONE_RANK[classifySessionTone(item)];
}

export interface SidebarSessionLists {
  readonly activeSessions: readonly SessionSummary[];
  readonly archivedSessions: readonly SessionSummary[];
}

export interface FilteredSidebarSessions {
  readonly filteredActiveSessions: readonly SessionSummary[];
  readonly filteredArchivedSessions: readonly SessionSummary[];
}

export interface DetachedArchiveErrorsInput {
  readonly archiveErrors: readonly ScopedArchiveError[];
  readonly isGlobalFiltering: boolean;
  readonly activeSessions: readonly SessionSummary[];
  readonly archivedSessions: readonly SessionSummary[];
  readonly filteredActiveSessions: readonly SessionSummary[];
  readonly filteredArchivedSessions: readonly SessionSummary[];
  readonly nodesById: Readonly<Record<string, NodeInfo>>;
  readonly archiveOpen: boolean;
  readonly archiveExpanded: boolean;
  readonly archiveQuery: string;
  readonly archiveVisibleLimit: number;
  readonly archiveFilterVisibleLimit: number;
}

/**
 * Projects shell sessions for the selected node filter into sorted active and
 * archived lists without coupling sorting to search, pagination, or errors.
 */
export function buildSidebarSessionLists(
  nodeList: readonly NodeInfo[],
  sessionsByNode: Readonly<Record<string, readonly SessionSummary[]>>,
  selectedNodeFilter: string,
): SidebarSessionLists {
  const visibleNodes =
    selectedNodeFilter === "all"
      ? nodeList
      : nodeList.filter((n) => n.nodeId === selectedNodeFilter);

  const activeSessions: SessionSummary[] = [];
  const rawArchived: SessionSummary[] = [];
  for (const node of visibleNodes) {
    for (const item of sessionsByNode[node.nodeId] ?? []) {
      if (isArchivedGroupItem(item)) {
        rawArchived.push(item);
      } else if (!item.background) {
        activeSessions.push(item);
      }
    }
  }

  activeSessions.sort((a, b) => {
    const rank = activeSessionStatusRank(a);
    const rankDiff = rank - activeSessionStatusRank(b);
    if (rankDiff !== 0) return rankDiff;
    const timeKey = rank === ACTIVE_TONE_RANK.running ? "createdAt" : "updatedAt";
    const tDiff = Date.parse(b[timeKey]) - Date.parse(a[timeKey]);
    if (!Number.isNaN(tDiff) && tDiff !== 0) return tDiff;
    const nodeCmp = a.nodeId.localeCompare(b.nodeId);
    if (nodeCmp !== 0) return nodeCmp;
    return a.id.localeCompare(b.id);
  });

  return {
    activeSessions,
    archivedSessions: sortArchivedNewestFirst(rawArchived),
  };
}

// Membership always comes from snooze. An active subscription alone never
// moves a session out of the main list, even after a quiet source poll.
export function groupByWait(items: readonly SessionSummary[], snooze?: SnoozeStore) {
  const active: SessionSummary[] = [];
  const timed: { item: SessionSummary; at: number }[] = [];
  const events: SessionSummary[] = [];
  const forever: SessionSummary[] = [];
  for (const item of items) {
    const entry = snooze?.get(item.nodeId, item.id);
    const rule = item.schedule;
    if (!entry) active.push(item);
    else if (entry.kind === "timed") timed.push({ item, at: entry.untilMs });
    else if (!rule?.waiting) forever.push(item);
    else if (rule.kind === "review" || rule.kind === "git") events.push(item);
    else timed.push({ item, at: rule.nextAt ? Date.parse(rule.nextAt) : Infinity });
  }
  timed.sort((a, b) => a.at - b.at);
  const groups = [
    { key: "timed", label: "По времени", items: timed.map(t => t.item) },
    { key: "events", label: "Ждут события", items: events },
    { key: "forever", label: "Без срока", items: forever },
  ] as const;
  return { active, groups: groups.filter(g => g.items.length > 0) };
}

/**
 * Filters pre-sorted active and archived sidebar lists by search query and status.
 */
export function filterSidebarSessions(
  activeSessions: readonly SessionSummary[],
  archivedSessions: readonly SessionSummary[],
  nodesById: Readonly<Record<string, NodeInfo>>,
  searchQuery: string,
  statusFilter: SessionStatusFilter,
): FilteredSidebarSessions {
  const isGlobalFiltering =
    searchQuery.trim().length > 0 || statusFilter !== "all";
  if (!isGlobalFiltering) {
    return {
      filteredActiveSessions: activeSessions,
      filteredArchivedSessions: archivedSessions,
    };
  }

  const matches = (item: SessionSummary): boolean =>
    matchesSessionFilter(
      item,
      nodesById[item.nodeId]?.name ?? item.nodeId,
      searchQuery,
      statusFilter,
    );

  return {
    filteredActiveSessions: activeSessions.filter(matches),
    filteredArchivedSessions: archivedSessions.filter(matches),
  };
}

/**
 * Returns archive errors whose target session cards are not currently rendered
 * in the sidebar (e.g. collapsed archive, beyond pagination limit, or filtered out).
 */
export function findDetachedArchiveErrors(
  input: DetachedArchiveErrorsInput,
): readonly ScopedArchiveError[] {
  if (input.archiveErrors.length === 0) {
    return [];
  }

  const renderedCardKeys = new Set<string>();
  if (input.isGlobalFiltering) {
    for (const item of input.filteredActiveSessions) {
      renderedCardKeys.add(sessionAddressKey(item.nodeId, item.id));
    }
    for (const item of input.filteredArchivedSessions) {
      renderedCardKeys.add(sessionAddressKey(item.nodeId, item.id));
    }
  } else {
    const isArchiveFullscreen =
      input.archiveOpen &&
      input.archiveExpanded &&
      input.archivedSessions.length > 0;
    if (!isArchiveFullscreen) {
      for (const item of input.activeSessions) {
        renderedCardKeys.add(sessionAddressKey(item.nodeId, item.id));
      }
    }
    if (input.archiveOpen && input.archivedSessions.length > 0) {
      const hasArchiveQuery = input.archiveQuery.trim().length > 0;
      const limit = hasArchiveQuery
        ? input.archiveFilterVisibleLimit
        : input.archiveVisibleLimit;
      const visibleArchive = filterArchiveItems(
        input.archivedSessions,
        input.nodesById,
        input.archiveQuery,
      ).slice(0, limit);
      for (const item of visibleArchive) {
        renderedCardKeys.add(sessionAddressKey(item.nodeId, item.id));
      }
    }
  }

  return input.archiveErrors.filter(
    (err) => !renderedCardKeys.has(sessionAddressKey(err.nodeId, err.sessionId)),
  );
}
