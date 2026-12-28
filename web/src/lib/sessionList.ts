import type {
  NodeInfo,
  ProjectRef,
  Schemas,
  SessionSummary,
  Stream,
} from "../gen/client.js";
import type { WSConnectionStatus } from "../stores/ws.svelte.js";
import { isArchivedGroupItem } from "./archivePolicy.js";
import {
  isScheduleFailure,
  isScheduleWarning,
  matchesScheduleText,
  scheduleCardText,
  scheduleLabel,
  scheduleSignal,
} from "./schedulePresentation.js";

export type SessionStatusFilter = "all" | Schemas["SessionStatus"] | "uncertain";

export type SessionTone = "attention" | "error" | "running" | "result" | "calm";

export type NodeSummaryFreshness = "fresh" | "awaiting_sync" | "offline";

export function getNodeSummaryFreshness(opts: {
  readonly wsConnected: boolean;
  readonly nodeOnline: boolean;
  readonly summarySynced: boolean;
}): NodeSummaryFreshness {
  if (!opts.wsConnected || !opts.nodeOnline) {
    return "offline";
  }
  return opts.summarySynced ? "fresh" : "awaiting_sync";
}

export interface ProjectSummaryView {
  readonly text: string | null;
  readonly known: boolean;
}

export interface TooltipProjectsView {
  readonly label: string;
  readonly text: string | null;
  readonly known: boolean;
  readonly fromOpenSession: boolean;
}

export type ActivityBarsView =
  | { readonly kind: "none" }
  | { readonly kind: "error"; readonly count: number; readonly label: string }
  | {
      readonly kind: "active";
      readonly count: number;
      readonly total: number;
      readonly runningSubagents: number | null;
      readonly knownTotal: boolean;
      readonly animated: boolean;
      readonly label: string;
    };

export interface NodeSignalCounts {
  readonly waiting: number;
  readonly running: number;
  readonly result: number;
  readonly error: number;
  readonly uncertain: number;
  readonly active: number;
  readonly archived: number;
}

export interface SidebarSignalSummary extends NodeSignalCounts {
  readonly schedules?: readonly SessionSummary[];
  readonly scheduleFailure?: boolean;
  readonly scheduleIssue?: string;
  readonly byNode: Readonly<Record<string, NodeSignalCounts>>;
  readonly offlineNodeCount: number;
  readonly awaitingSyncNodeCount: number;
  readonly wsDisconnected: boolean;
}

export const PENDING_LAUNCH_ID_PREFIX = "__zavod_pending_launch__:";

export function buildPendingLaunchSessionId(createCommandId: string): string {
  return `${PENDING_LAUNCH_ID_PREFIX}${createCommandId}`;
}

export function isPendingLaunchSessionId(sessionId: string): boolean {
  return sessionId.startsWith(PENDING_LAUNCH_ID_PREFIX);
}

export function parsePendingLaunchCommandId(sessionId: string): string | null {
  return isPendingLaunchSessionId(sessionId)
    ? sessionId.slice(PENDING_LAUNCH_ID_PREFIX.length)
    : null;
}

export function sessionAddressKey(nodeId: string, sessionId: string): string {
  return `${nodeId}\u0000${sessionId}`;
}

export function hasRunningSubagents(item: SessionSummary): boolean {
  return (
    typeof item.runningSubagentCount === "number" &&
    Number.isFinite(item.runningSubagentCount) &&
    item.runningSubagentCount > 0
  );
}

/**
 * Classifies card visual/semantic tone strictly from confirmed summary facts.
 * Priority: waiting/dialog > execution error > running (including active subagents) > confirmed result > calm.
 * Never infers a completed result from `idle` alone.
 */
export function classifySessionTone(item: SessionSummary): SessionTone {
  if (item.status === "waiting_input" || item.pendingDialogsCount > 0) {
    return "attention";
  }
  if (item.status === "error") {
    return "error";
  }
  if (
    item.status === "running" ||
    item.status === "stopping" ||
    item.archive?.blockedBy === "delivery" ||
    hasRunningSubagents(item)
  ) {
    return "running";
  }
  if (item.result?.turnId) {
    return item.result.status === "failed" ? "error" : "result";
  }
  return "calm";
}

export function describeSessionState(
  item: SessionSummary,
  freshness: NodeSummaryFreshness,
): string {
  const parts: string[] = [];
  if (freshness === "offline") {
    parts.push("Нет связи");
  } else if (freshness === "awaiting_sync") {
    parts.push("Ожидание сверки");
  }
  const stale = freshness !== "fresh";
  const tone = classifySessionTone(item);
  switch (tone) {
    case "attention":
      parts.push(
        item.pendingDialogsCount > 0
          ? `Ждёт ответа (${item.pendingDialogsCount})`
          : "Ждёт ответа",
      );
      break;
    case "error":
      parts.push("Ошибка исполнения");
      break;
    case "running":
      if (stale) {
        parts.push(
          item.status === "stopping"
            ? "Последнее состояние: останавливается"
            : "Последнее состояние: выполнялось",
        );
      } else {
        parts.push(
          item.status === "stopping" ? "Останавливается" : "Выполняется",
        );
      }
      break;
    case "result":
      parts.push("Есть результат");
      break;
    case "calm":
      parts.push(item.status === "interrupted" ? "Прервано" : "Спокойно");
      break;
  }
  if (!stale && typeof item.runningSubagentCount === "number" && item.runningSubagentCount > 0) {
    parts.push(`Активных дочерних потоков: ${Math.floor(item.runningSubagentCount)}`);
  }
  if (item.hasUncertain) {
    parts.push("Неопределённая доставка");
  }
  if (item.queuedCount > 0) {
    parts.push(
      item.queuePaused
        ? `Очередь на паузе (${item.queuedCount})`
        : `В очереди (${item.queuedCount})`,
    );
  }
  if (item.archivedAt) {
    parts.push("В архиве");
  }
  return parts.join(" · ");
}

export function formatProjectSummary(item: SessionSummary): ProjectSummaryView {
  if (item.projectCount === undefined) {
    if (item.firstProjectName) {
      return { text: item.firstProjectName, known: true };
    }
    return { text: null, known: false };
  }
  if (item.projectCount <= 0) {
    return { text: "Без проекта", known: true };
  }
  if (item.projectCount === 1) {
    return {
      text: item.firstProjectName || "1 проект",
      known: true,
    };
  }
  return {
    text: item.firstProjectName
      ? `${item.firstProjectName} +${item.projectCount - 1}`
      : `${item.projectCount} проектов`,
    known: true,
  };
}

/**
 * Formats project details for the hover summary tooltip.
 * Uses all confirmed attached project names from the currently open session
 * when its address matches, and falls back to the compact summary for
 * background sessions without opening extra subscriptions.
 */
export function formatTooltipProjects(
  item: SessionSummary,
  openSessionProjects: readonly ProjectRef[] | null,
): TooltipProjectsView {
  if (openSessionProjects !== null) {
    if (openSessionProjects.length === 0) {
      return {
        label: "Проект",
        text: "Без проекта",
        known: true,
        fromOpenSession: true,
      };
    }
    const names = openSessionProjects.map((project) => project.name);
    return {
      label: names.length > 1 ? "Проекты" : "Проект",
      text: names.join(", "),
      known: true,
      fromOpenSession: true,
    };
  }
  const summary = formatProjectSummary(item);
  return {
    label: (item.projectCount ?? 0) > 1 ? "Проекты" : "Проект",
    text: summary.text,
    known: summary.known,
    fromOpenSession: false,
  };
}

/**
 * Formats the honest age since the last confirmed summary snapshot/delta for a node.
 * Returns null when no sync timestamp is known (never substitutes `updatedAt`).
 */
export function formatSyncAge(
  lastSyncedAt: number | undefined,
  nowMs: number = Date.now(),
): string | null {
  if (lastSyncedAt === undefined || !Number.isFinite(lastSyncedAt)) {
    return null;
  }
  const diffMs = Math.max(0, nowMs - lastSyncedAt);
  if (diffMs < 15_000) {
    return "только что";
  }
  if (diffMs < 60_000) {
    return "меньше минуты назад";
  }
  const minutes = Math.floor(diffMs / 60_000);
  if (minutes < 60) {
    return `${minutes} мин назад`;
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return `${hours} ч назад`;
  }
  const days = Math.floor(hours / 24);
  return `${days} дн назад`;
}

type ElapsedAgeBucket =
  | { readonly unit: "lt_minute" }
  | { readonly unit: "minute"; readonly value: number }
  | { readonly unit: "hour"; readonly value: number }
  | { readonly unit: "day"; readonly value: number }
  | { readonly unit: "month"; readonly value: number }
  | { readonly unit: "year"; readonly value: number };

function decomposeElapsedAge(
  isoTimestamp: string | undefined,
  nowMs: number,
): ElapsedAgeBucket | null {
  if (!isoTimestamp || !Number.isFinite(nowMs)) {
    return null;
  }
  const tsMs = Date.parse(isoTimestamp);
  if (!Number.isFinite(tsMs)) {
    return null;
  }
  const diffMs = Math.max(0, nowMs - tsMs);
  if (diffMs < 60_000) {
    return { unit: "lt_minute" };
  }
  const minutes = Math.floor(diffMs / 60_000);
  if (minutes < 60) {
    return { unit: "minute", value: minutes };
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return { unit: "hour", value: hours };
  }
  const days = Math.floor(hours / 24);
  if (days < 30) {
    return { unit: "day", value: days };
  }
  if (days < 365) {
    return { unit: "month", value: Math.min(11, Math.floor(days / 30)) };
  }
  return { unit: "year", value: Math.floor(days / 365) };
}

/**
 * Resolves the timestamp of the latest status change for a session summary,
 * falling back to `updatedAt` for older nodes that omit `statusChangedAt`.
 */
export function getSessionStatusChangedAt(
  item: SessionSummary,
): string | undefined {
  return item.statusChangedAt || item.updatedAt;
}

/**
 * Formats an elapsed timestamp into a compact card age token (`<1m`, `3m`, `9h`, `1d`, `2mo`, `1y`).
 */
export function formatCompactAge(
  isoTimestamp: string | undefined,
  nowMs: number = Date.now(),
): string | null {
  const bucket = decomposeElapsedAge(isoTimestamp, nowMs);
  if (!bucket) return null;
  switch (bucket.unit) {
    case "lt_minute":
      return "<1m";
    case "minute":
      return `${bucket.value}m`;
    case "hour":
      return `${bucket.value}h`;
    case "day":
      return `${bucket.value}d`;
    case "month":
      return `${bucket.value}mo`;
    case "year":
      return `${bucket.value}y`;
  }
}

function formatRussianElapsedDuration(bucket: ElapsedAgeBucket): string {
  switch (bucket.unit) {
    case "lt_minute":
      return "меньше минуты";
    case "minute":
      return `${bucket.value} мин`;
    case "hour":
      return `${bucket.value} ч`;
    case "day":
      return `${bucket.value} дн`;
    case "month":
      return `${bucket.value} мес`;
    case "year":
      return `${bucket.value} г`;
  }
}

/**
 * Formats a human-readable Russian completion age label for hover tooltips and screen readers.
 */
export function formatCompletedAgeLabel(
  isoTimestamp: string | undefined,
  nowMs: number = Date.now(),
): string | null {
  const bucket = decomposeElapsedAge(isoTimestamp, nowMs);
  if (!bucket) return null;
  return `Завершена ${formatRussianElapsedDuration(bucket)} назад`;
}

/**
 * Formats a human-readable Russian elapsed running duration label for hover tooltips and screen readers.
 */
export function formatRunningAgeLabel(
  isoTimestamp: string | undefined,
  nowMs: number = Date.now(),
): string | null {
  const bucket = decomposeElapsedAge(isoTimestamp, nowMs);
  if (!bucket) return null;
  return `Выполняется ${formatRussianElapsedDuration(bucket)}`;
}

/**
 * Formats a human-readable Russian waiting-for-input duration label for hover tooltips and screen readers.
 */
export function formatWaitingAgeLabel(
  isoTimestamp: string | undefined,
  nowMs: number = Date.now(),
): string | null {
  const bucket = decomposeElapsedAge(isoTimestamp, nowMs);
  if (!bucket) return null;
  return `Ждёт ответа ${formatRussianElapsedDuration(bucket)}`;
}

/**
 * Computes right-side activity bars strictly from proven live subagent activity.
 * - Main agent execution is already shown by the status-tinted executor icon,
 *   so these pips represent running subagents only.
 * - When `stale` is true (WS disconnected or node offline), live activity is
 *   never claimed.
 */
export function formatRussianWorkingAgents(count: number): string {
  const n = Math.max(0, Math.floor(count));
  const mod100 = n % 100;
  const mod10 = mod100 % 10;
  if (mod100 >= 11 && mod100 <= 14) return `${n} субагентов работают`;
  if (mod10 === 1) return `${n} субагент работает`;
  if (mod10 >= 2 && mod10 <= 4) return `${n} субагента работают`;
  return `${n} субагентов работают`;
}

export function computeActivityBars(
  item: SessionSummary,
  openSessionStreams: readonly Stream[] | null,
  stale: boolean,
): ActivityBarsView {
  if (stale) {
    return { kind: "none" };
  }

  if (item.status === "error") {
    return {
      kind: "error",
      count: 1,
      label: "Ошибка исполнения",
    };
  }

  let runningChildren: number | null = null;
  if (openSessionStreams !== null) {
    runningChildren = openSessionStreams.filter(
      (s) => s.role === "subagent" && s.status === "running",
    ).length;
  } else if (
    typeof item.runningSubagentCount === "number" &&
    Number.isFinite(item.runningSubagentCount) &&
    item.runningSubagentCount >= 0
  ) {
    runningChildren = Math.floor(item.runningSubagentCount);
  }

  if (runningChildren === null || runningChildren <= 0) {
    return { kind: "none" };
  }

  const label = formatRussianWorkingAgents(runningChildren);
  return {
    kind: "active",
    count: Math.min(runningChildren, 6),
    total: runningChildren,
    runningSubagents: runningChildren,
    knownTotal: true,
    animated: true,
    label,
  };
}

export function matchesSessionFilter(
  item: SessionSummary,
  nodeName: string,
  query: string,
  statusFilter: SessionStatusFilter,
): boolean {
  if (statusFilter === "uncertain") {
    if (!item.hasUncertain) return false;
  } else if (statusFilter === "waiting_input") {
    if (classifySessionTone(item) !== "attention") {
      return false;
    }
  } else if (statusFilter === "running") {
    if (
      item.status !== "running" &&
      !(classifySessionTone(item) === "running" && item.status !== "stopping")
    ) {
      return false;
    }
  } else if (statusFilter !== "all" && item.status !== statusFilter) {
    return false;
  }
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return (
    item.title.toLowerCase().includes(q) ||
    item.harness.toLowerCase().includes(q) ||
    item.id.toLowerCase().includes(q) ||
    nodeName.toLowerCase().includes(q) ||
    (item.firstProjectName?.toLowerCase().includes(q) ?? false) ||
    (!!item.schedule && matchesScheduleText(scheduleCardText(item.schedule), q)) ||
    (item.result?.text.toLowerCase().includes(q) ?? false)
  );
}

function isServerSnoozedSummary(
  item: SessionSummary,
  nowMs: number = Date.now(),
): boolean {
  if (item.snoozeIndefinite === true) {
    return true;
  }
  if (item.snoozedUntil) {
    const parsed = Date.parse(item.snoozedUntil);
    if (Number.isFinite(parsed) && parsed > nowMs) {
      return true;
    }
  }
  return false;
}

/**
 * Aggregates sidebar signal counters per node and across all nodes.
 * Live colored signals are counted only when WS is connected, the node is
 * online, and a fresh `shell.snapshot` has reconciled that node.
 * Archived and snoozed (timed or indefinite) sessions are excluded from active
 * and colored signal counters.
 */
export function computeSidebarSignals(
  nodes: readonly NodeInfo[],
  sessionsByNode: Readonly<Record<string, readonly SessionSummary[]>>,
  wsStatus: WSConnectionStatus,
  nodeSummarySynced: Readonly<Record<string, boolean>>,
  isSnoozed?: (nodeId: string, sessionId: string) => boolean,
): SidebarSignalSummary {
  const wsConnected = wsStatus === "connected";
  const byNode: Record<string, NodeSignalCounts> = {};
  let waiting = 0;
  let running = 0;
  let result = 0;
  let error = 0;
  let uncertain = 0;
  let active = 0;
  let archived = 0;
  const schedules: SessionSummary[] = [];
  let scheduleFailure = false;
  let scheduleIssue: string | undefined;
  let offlineNodeCount = 0;
  let awaitingSyncNodeCount = 0;

  for (const node of nodes) {
    const nodeOnline = node.state === "online";
    if (!nodeOnline) {
      offlineNodeCount += 1;
    }
    const freshness = getNodeSummaryFreshness({
      wsConnected,
      nodeOnline,
      summarySynced: Boolean(nodeSummarySynced[node.nodeId]),
    });
    if (freshness === "awaiting_sync") {
      awaitingSyncNodeCount += 1;
    }
    const liveSignals = freshness === "fresh";
    const items = sessionsByNode[node.nodeId] ?? [];
    let nWaiting = 0;
    let nRunning = 0;
    let nResult = 0;
    let nError = 0;
    let nUncertain = 0;
    let nActive = 0;
    let nArchived = 0;

    for (const item of items) {
      if (isArchivedGroupItem(item)) {
        nArchived += 1;
        continue;
      }
      // Snooze hides a manual conversation. Its explicit notification still has a deadline.
      const signal = liveSignals && scheduleSignal(item);
      if (signal) {
        schedules.push(item);
        if (!scheduleFailure && isScheduleFailure(signal)) {
          scheduleFailure = true;
          scheduleIssue = scheduleLabel(signal);
        } else if (!scheduleIssue && isScheduleWarning(signal)) {
          scheduleIssue = scheduleLabel(signal);
        }
      }
      if (isSnoozed ? isSnoozed(node.nodeId, item.id) : isServerSnoozedSummary(item)) {
        continue;
      }
      nActive += 1;
      if (!liveSignals) {
        continue;
      }
      if (item.hasUncertain) nUncertain += 1;
      const tone = classifySessionTone(item);
      if (tone === "attention") {
        nWaiting += 1;
      } else if (tone === "running") nRunning += 1;
      else if (tone === "result") nResult += 1;
      else if (tone === "error") nError += 1;
    }

    byNode[node.nodeId] = {
      waiting: nWaiting,
      running: nRunning,
      result: nResult,
      error: nError,
      uncertain: nUncertain,
      active: nActive,
      archived: nArchived,
    };
    waiting += nWaiting;
    running += nRunning;
    result += nResult;
    error += nError;
    uncertain += nUncertain;
    active += nActive;
    archived += nArchived;
  }

  return {
    byNode,
    ...(schedules.length ? { schedules, scheduleFailure, scheduleIssue } : {}),
    waiting,
    running,
    result,
    error,
    uncertain,
    active,
    archived,
    offlineNodeCount,
    awaitingSyncNodeCount,
    wsDisconnected: !wsConnected,
  };
}

function isAsciiWhitespace(ch: string): boolean {
  return ch === " " || ch === "\t" || ch === "\n" || ch === "\r";
}

/**
 * Replaces Markdown links/images (`[label](url)`, `![alt](url)`) with their visible label
 * in strict O(N) time. Also strips unclosed URL tails truncated at the end of a preview
 * (e.g. `[file.ts](file:///very/long/path...`) without backtracking.
 */
export function stripMarkdownLinks(raw: string): string {
  const n = raw.length;
  if (n === 0 || !raw.includes("[")) return raw;

  // Precompute matching ')' indices within each whitespace-free run in a single O(N) stack pass,
  // and track the last whitespace position so truncated EOF URLs are detected in O(1).
  const closingParen = new Int32Array(n);
  closingParen.fill(-1);
  const stack: number[] = [];
  let lastWs = -1;
  for (let idx = 0; idx < n; idx += 1) {
    const c = raw[idx];
    if (isAsciiWhitespace(c)) {
      stack.length = 0;
      lastWs = idx;
    } else if (c === "(") {
      stack.push(idx);
    } else if (c === ")" && stack.length > 0) {
      closingParen[stack.pop()!] = idx;
    }
  }

  let out = "";
  let i = 0;
  while (i < n) {
    const ch = raw[i];
    const isImage = ch === "!" && i + 1 < n && raw[i + 1] === "[";
    if (ch !== "[" && !isImage) {
      const nextBracket = raw.indexOf("[", i + 1);
      if (nextBracket === -1) {
        out += raw.slice(i);
        break;
      }
      const nextStop =
        nextBracket > i && raw[nextBracket - 1] === "!" ? nextBracket - 1 : nextBracket;
      out += raw.slice(i, nextStop);
      i = nextStop;
      continue;
    }

    const openBracket = isImage ? i + 1 : i;
    const closeBracket = raw.indexOf("]", openBracket + 1);
    if (closeBracket === -1) {
      out += raw.slice(i);
      break;
    }

    if (closeBracket === openBracket + 1 || closeBracket + 1 >= n || raw[closeBracket + 1] !== "(") {
      out += raw.slice(i, closeBracket + 1);
      i = closeBracket + 1;
      continue;
    }

    const openParen = closeBracket + 1;
    const matchClose = closingParen[openParen];
    const label = raw.slice(openBracket + 1, closeBracket);
    if (matchClose !== -1) {
      out += label;
      i = matchClose + 1;
    } else if (openParen > lastWs && openParen + 1 < n) {
      // Preview truncated mid-URL before the closing ')': keep only the label.
      out += label;
      i = n;
    } else {
      out += raw.slice(i, closeBracket + 1);
      i = closeBracket + 1;
    }
  }

  return out;
}

function stripFencedCodeBlocks(raw: string): string {
  if (!raw.includes("```")) return raw;
  let out = "";
  let i = 0;
  while (i < raw.length) {
    const open = raw.indexOf("```", i);
    if (open === -1) {
      out += raw.slice(i);
      break;
    }
    const close = raw.indexOf("```", open + 3);
    if (close === -1) {
      out += raw.slice(i);
      break;
    }
    let bodyStart = open + 3;
    for (let k = open + 3; k < close; k += 1) {
      if (raw[k] === "\n") {
        bodyStart = k + 1;
        break;
      }
    }
    out += raw.slice(i, open);
    out += raw.slice(bodyStart, close);
    i = close + 3;
  }
  return out;
}

/**
 * Strips Markdown formatting from a session result preview in strict linear time.
 */
export function sanitizeSessionPreview(
  raw: string,
  options?: { readonly preserveNewlines?: boolean },
): string {
  const cleaned = stripFencedCodeBlocks(stripMarkdownLinks(raw))
    .replace(/\[([^[\]]+)\]\[[^[\]]*\]/g, "$1")
    .replace(/`([^`]+)`/g, "$1")
    .replace(/\*\*([^*\n]+)\*\*|__([^_\n]+)__|~~([^~\n]+)~~/g, (_, a, b, c) => a ?? b ?? c ?? "");

  if (options?.preserveNewlines) {
    return cleaned.replace(/[ \t]+/g, " ").trim();
  }
  return cleaned
    .replace(/^[ \t]*(?:#{1,6}[ \t]+|>[ \t]*|[-*+][ \t]+)/gm, "")
    .replace(/\s+/g, " ")
    .trim();
}
