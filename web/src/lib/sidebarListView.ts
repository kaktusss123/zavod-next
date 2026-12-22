import type { NodeInfo, SessionSummary } from "../gen/client.js";
import type { SnoozeStore } from "../stores/snooze.svelte.js";
import type { ScopedArchiveError } from "../stores/archive.svelte.js";
import type { ArchiveAction } from "./archiveDecision.js";
import { filterArchiveItems, sortArchivedNewestFirst } from "./archiveList.js";
import { isArchivedGroupItem } from "./archivePolicy.js";
import type { SessionDraft } from "./composerSubmissionActions.js";
import type { SidebarPendingLaunch } from "./firstSendState.js";
import {
  buildPendingLaunchSessionId,
  classifySessionTone,
  isPendingLaunchSessionId,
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

export type InboxAdvanceScope = "all" | "attention_only";

export function isInboxSessionTone(
  tone: SessionTone,
  scope: InboxAdvanceScope = "all",
): boolean {
  if (scope === "attention_only") {
    return tone === "error" || tone === "attention";
  }
  return tone === "error" || tone === "attention" || tone === "result";
}

export interface OptimisticDispatchedEntry {
  readonly baselineStatus: SessionSummary["status"] | null;
  readonly baselineResultTurnId: string | null;
  readonly baselineUpdatedAt: string | null;
  readonly wasArchived: boolean;
  readonly directSend: boolean;
}

export interface SidebarOptimisticProjectionInput {
  readonly sessionsByNode: Readonly<Record<string, readonly SessionSummary[]>>;
  readonly drafts?: Readonly<Record<string, SessionDraft>>;
  readonly pendingArchiveActions?: Readonly<Record<string, ArchiveAction>>;
  readonly pendingLaunches?: readonly SidebarPendingLaunch[];
  readonly recentlyDispatchedKeys?: Readonly<Record<string, true>>;
  readonly optimisticDispatchedByKey?: Readonly<
    Record<string, OptimisticDispatchedEntry>
  >;
}

const OPTIMISTIC_ARCHIVED_AT = "9999-12-31T23:59:59.999Z";

function isDirectDraftSubmitting(draft: SessionDraft): boolean {
  return (
    draft.submitting &&
    (!draft.pendingSubmission || draft.pendingSubmission.mode === "send")
  );
}

function isAnyDraftSubmitting(draft: SessionDraft): boolean {
  return draft.submitting;
}

export function hasDraftFailure(draft: SessionDraft): boolean {
  return draft.error !== null || draft.notSent || draft.ownerUncertain;
}

export function hasShellAdvancedSinceSend(
  item: SessionSummary,
  entry: OptimisticDispatchedEntry,
): boolean {
  if (
    item.status === "running" ||
    item.status === "stopping" ||
    item.status === "waiting_input"
  ) {
    return true;
  }
  if (entry.baselineStatus !== null && item.status !== entry.baselineStatus) {
    return true;
  }
  if (item.archive?.blockedBy === "delivery") return true;
  if ((item.result?.turnId ?? null) !== entry.baselineResultTurnId) return true;
  if (
    entry.baselineUpdatedAt !== null &&
    item.updatedAt !== entry.baselineUpdatedAt
  ) {
    return true;
  }
  if (entry.wasArchived && !item.archivedAt) return true;
  return false;
}

/**
 * Pure projection layering optimistic client-local transitions (in-flight sends,
 * send errors, pending archive/restore ops, and newly submitted draft launches)
 * over authoritative ShellStore summaries without ever mutating ShellStore.
 */
export function projectSessionsByNode(
  input: SidebarOptimisticProjectionInput,
): Readonly<Record<string, readonly SessionSummary[]>> {
  const drafts = input.drafts;
  const pendingArchiveActions = input.pendingArchiveActions;
  const pendingLaunches = input.pendingLaunches ?? [];
  const recentlyDispatched = input.recentlyDispatchedKeys;
  const optimisticDispatched = input.optimisticDispatchedByKey;

  const hasDrafts = drafts !== undefined && Object.keys(drafts).length > 0;
  const hasArchiveOps =
    pendingArchiveActions !== undefined && Object.keys(pendingArchiveActions).length > 0;
  const hasLaunches = pendingLaunches.length > 0;
  const hasRecentlyDispatched =
    recentlyDispatched !== undefined && Object.keys(recentlyDispatched).length > 0;
  const hasOptimisticDispatched =
    optimisticDispatched !== undefined && Object.keys(optimisticDispatched).length > 0;

  if (
    !hasDrafts &&
    !hasArchiveOps &&
    !hasLaunches &&
    !hasRecentlyDispatched &&
    !hasOptimisticDispatched
  ) {
    return input.sessionsByNode;
  }

  const launchBySessionKey = new Map<string, SidebarPendingLaunch>();
  const launchesByNode = new Map<string, SidebarPendingLaunch[]>();
  for (const launch of pendingLaunches) {
    if (launch.sessionId) {
      launchBySessionKey.set(sessionAddressKey(launch.nodeId, launch.sessionId), launch);
    }
    const arr = launchesByNode.get(launch.nodeId);
    if (arr) arr.push(launch);
    else launchesByNode.set(launch.nodeId, [launch]);
  }

  const out: Record<string, readonly SessionSummary[]> = {};
  const nodeIds = new Set<string>(Object.keys(input.sessionsByNode));
  for (const nodeId of launchesByNode.keys()) {
    nodeIds.add(nodeId);
  }

  for (const nodeId of nodeIds) {
    const rawItems = input.sessionsByNode[nodeId] ?? [];
    const seenSessionIds = new Set<string>();
    let changed = false;

    const projected = rawItems.map((item) => {
      seenSessionIds.add(item.id);
      const key = sessionAddressKey(item.nodeId, item.id);
      let next = item;

      const archiveOp = pendingArchiveActions?.[key];
      if (archiveOp === "hide" && !next.archivedAt) {
        next = { ...next, archivedAt: OPTIMISTIC_ARCHIVED_AT };
      } else if (archiveOp === "restore" && next.archivedAt) {
        next = { ...next, archivedAt: undefined };
      }

      const draft = drafts?.[key];
      const draftFailed = Boolean(draft && !draft.submitting && hasDraftFailure(draft));
      if (draft) {
        if (isDirectDraftSubmitting(draft)) {
          if (
            next.status !== "running" ||
            next.result !== undefined ||
            next.archivedAt !== undefined
          ) {
            next = {
              ...next,
              status: "running",
              result: undefined,
              archivedAt: undefined,
            };
          }
        } else if (isAnyDraftSubmitting(draft)) {
          if (next.archivedAt !== undefined) {
            next = { ...next, archivedAt: undefined };
          }
        } else if (draftFailed) {
          if (next.status === "idle" || next.status === "interrupted") {
            next = { ...next, status: "error" };
          }
        }
      }

      const dispatchedEntry = !draftFailed ? optimisticDispatched?.[key] : undefined;
      if (
        dispatchedEntry &&
        !draft?.submitting &&
        !hasShellAdvancedSinceSend(item, dispatchedEntry)
      ) {
        if (dispatchedEntry.directSend) {
          next = {
            ...next,
            status: "running",
            result: undefined,
            archivedAt: undefined,
          };
        } else if (next.archivedAt !== undefined) {
          next = { ...next, archivedAt: undefined };
        }
      }

      const launch = launchBySessionKey.get(key);
      const canOverlayFreshLaunch =
        next.status === "idle" &&
        !next.result &&
        next.archive?.blockedBy !== "delivery";
      if (launch) {
        if (launch.phase === "error" && canOverlayFreshLaunch) {
          next = { ...next, status: "error" };
        } else if (launch.phase === "dispatching" && canOverlayFreshLaunch) {
          next = { ...next, status: "running", result: undefined };
        }
      } else if (recentlyDispatched?.[key] && canOverlayFreshLaunch) {
        next = { ...next, status: "running", result: undefined };
      }

      if (next !== item) {
        changed = true;
      }
      return next;
    });

    const nodeLaunches = launchesByNode.get(nodeId) ?? [];
    for (const launch of nodeLaunches) {
      if (launch.sessionId && seenSessionIds.has(launch.sessionId)) {
        continue;
      }
      changed = true;
      projected.push({
        id: launch.sessionId ?? buildPendingLaunchSessionId(launch.createCommandId),
        nodeId: launch.nodeId,
        title: launch.title,
        kind: "user",
        harness: launch.harness,
        status:
          launch.phase === "error"
            ? "error"
            : launch.phase === "dispatching"
              ? "running"
              : "idle",
        queuePaused: false,
        hasUncertain: false,
        pendingDialogsCount: 0,
        queuedCount: 0,
        projectCount: launch.projectCount,
        ...(launch.firstProjectName ? { firstProjectName: launch.firstProjectName } : {}),
        createdAt: launch.createdAt,
        updatedAt: launch.createdAt,
      });
    }

    out[nodeId] = changed ? projected : rawItems;
  }

  return out;
}

/**
 * Picks the next inbox session (`error`, `attention`, or `result`) in sidebar
 * order after `currentKey` (wrapping around to the top), or the first inbox
 * session when `currentKey` is not in the inbox list. Returns `null` when no
 * actionable inbox session remains.
 */
export function pickNextInboxSession(
  orderedVisibleActiveSessions: readonly SessionSummary[],
  currentKey: string | null,
  isFreshNode: (nodeId: string) => boolean,
  excludeKeys?: ReadonlySet<string>,
  scope: InboxAdvanceScope = "all",
): SessionSummary | null {
  const isCandidate = (item: SessionSummary): boolean => {
    if (isPendingLaunchSessionId(item.id)) return false;
    const key = sessionAddressKey(item.nodeId, item.id);
    if (excludeKeys?.has(key)) return false;
    if (currentKey !== null && key === currentKey) return false;
    if (!isFreshNode(item.nodeId)) return false;
    return isInboxSessionTone(classifySessionTone(item), scope);
  };

  if (currentKey !== null) {
    const currentIdx = orderedVisibleActiveSessions.findIndex(
      (item) => sessionAddressKey(item.nodeId, item.id) === currentKey,
    );
    if (currentIdx >= 0) {
      const currentItem = orderedVisibleActiveSessions[currentIdx]!;
      if (isInboxSessionTone(classifySessionTone(currentItem), scope)) {
        for (let i = currentIdx + 1; i < orderedVisibleActiveSessions.length; i++) {
          const candidate = orderedVisibleActiveSessions[i]!;
          if (isCandidate(candidate)) return candidate;
        }
        for (let i = 0; i < currentIdx; i++) {
          const candidate = orderedVisibleActiveSessions[i]!;
          if (isCandidate(candidate)) return candidate;
        }
        return null;
      }
    }
  }

  for (const item of orderedVisibleActiveSessions) {
    if (isCandidate(item)) return item;
  }
  return null;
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
      } else {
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
    else if (rule.kind === "review") events.push(item);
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
