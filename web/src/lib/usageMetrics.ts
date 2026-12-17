import type { Stream, StreamEvent } from "../gen/client.js";
import { normalizeScopedEvents } from "./deliveryProjection.js";
import type { TokenUsage } from "./xray.js";

export type ContextBand = "normal" | "warning" | "danger";

export interface ContextOccupancy {
  readonly used: number;
  readonly limit: number;
  /** Exact unrounded percentage (`(used / limit) * 100`) used for threshold checks. */
  readonly rawPercent: number;
  /** Display percentage rounded to 1 decimal place (trimmed if whole). */
  readonly percentLabel: string;
  /** Clamped visual bar width percentage in `[0, 100]`. */
  readonly barPercent: number;
  readonly band: ContextBand;
  readonly seq?: number;
  readonly turnId?: string;
  readonly isStale: boolean;
  readonly isEstimated?: boolean;
  readonly isCompacting?: boolean;
}

export interface StreamUsageTotals {
  readonly streamId: string;
  readonly title: string;
  readonly role: Stream["role"];
  readonly inputTokens: number | null;
  readonly outputTokens: number | null;
  readonly cacheReadTokens: number | null;
  readonly cacheWriteTokens: number | null;
  readonly totalTokens: number | null;
  readonly costUsd: number | null;
  readonly costEstimated: boolean;
  readonly costPartial: boolean;
  readonly scope: "request" | "turn" | "session" | "partial" | "unknown";
  readonly scopeLabel: string;
  readonly turnCountWithUsage: number;
  readonly totalTurnCount: number;
  readonly isPartial: boolean;
}

export interface SessionUsageProjection {
  readonly root: StreamUsageTotals | null;
  readonly children: readonly StreamUsageTotals[];
  /**
   * True when root reports `session`-scoped totals, so child breakdowns are
   * shown separately and NEVER re-added into the session total.
   */
  readonly rootIncludesSessionScope: boolean;
  readonly context: ContextOccupancy | null;
  readonly hasAnyData: boolean;
}

function isNonNegFinite(v: unknown): v is number {
  return typeof v === "number" && Number.isFinite(v) && v >= 0;
}

/**
 * Computes context window occupancy strictly from a single `(contextUsed, contextLimit)`
 * measurement with a positive limit. Thresholds are compared BEFORE rounding:
 * - `<= 70%`: normal (Work light `#b4b2aa`, Usage green)
 * - `> 70% && <= 90%`: warning (yellow `#ffc658`)
 * - `> 90%`: danger (red `#ff766e`)
 */
export function computeContextOccupancy(
  usage?: TokenUsage | null,
  meta?: {
    readonly seq?: number;
    readonly turnId?: string;
    readonly isStale?: boolean;
    readonly isEstimated?: boolean;
  },
): ContextOccupancy | null {
  if (!usage) return null;
  const used = usage.contextUsed;
  const limit = usage.contextLimit;
  if (!isNonNegFinite(used) || typeof limit !== "number" || !Number.isFinite(limit) || limit <= 0) {
    return null;
  }

  const rawPercent = (used / limit) * 100;
  let band: ContextBand;
  if (rawPercent <= 70) {
    band = "normal";
  } else if (rawPercent <= 90) {
    band = "warning";
  } else {
    band = "danger";
  }

  const roundedOneDecimal = Math.round(rawPercent * 10) / 10;
  const percentLabel = Number.isInteger(roundedOneDecimal)
    ? `${roundedOneDecimal}%`
    : `${roundedOneDecimal.toFixed(1)}%`;

  return {
    used,
    limit,
    rawPercent,
    percentLabel,
    barPercent: Math.min(100, Math.max(0, rawPercent)),
    band,
    ...(meta?.seq !== undefined ? { seq: meta.seq } : {}),
    ...(meta?.turnId !== undefined ? { turnId: meta.turnId } : {}),
    isStale: Boolean(meta?.isStale),
    ...(meta?.isEstimated ? { isEstimated: true } : {}),
  };
}

interface TurnUsageEntry {
  readonly key: string;
  readonly seq: number;
  readonly epoch: number;
  readonly turnId?: string;
  readonly usage: TokenUsage;
}

function isDeliveryReceiptTurn(
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
): boolean {
  return (
    payload.deliveryAttemptId !== undefined ||
    payload.deliveryState !== undefined ||
    payload.deliveryEvidence !== undefined
  );
}

function formatScopeLabel(scope: StreamUsageTotals["scope"]): string {
  switch (scope) {
    case "session":
      return "Охват: вся сессия";
    case "turn":
      return "Охват: по ходам";
    case "request":
      return "Частичный охват: только последний запрос";
    case "partial":
      return "Частичный охват";
    case "unknown":
      return "Охват не указан";
  }
}

function aggregateStreamUsage(
  streamId: string,
  title: string,
  role: Stream["role"],
  entries: readonly TurnUsageEntry[],
  totalTurnCount: number,
  turnsByEpoch?: ReadonlyMap<number, ReadonlySet<string>>,
): { readonly totals: StreamUsageTotals; readonly includesSessionScope: boolean } | null {
  if (entries.length === 0) return null;

  // Partition measurements by handoff epoch so a cumulative `session`-scoped
  // harness (e.g. Codex) collapses to its latest snapshot within its own epoch
  // without either collapsing or double-counting turns from another harness epoch.
  const entriesByEpoch = new Map<number, TurnUsageEntry[]>();
  for (const entry of entries) {
    let bucket = entriesByEpoch.get(entry.epoch);
    if (!bucket) {
      bucket = [];
      entriesByEpoch.set(entry.epoch, bucket);
    }
    bucket.push(entry);
  }

  const effectiveEntries: TurnUsageEntry[] = [];
  let hasAnySessionScopeEpoch = false;
  let allEpochsSessionScope = true;
  let missingTurnUsage = false;

  for (const [epoch, epochEntries] of entriesByEpoch.entries()) {
    const epochLatest = epochEntries[epochEntries.length - 1];
    if (epochLatest.usage.usageScope === "session") {
      hasAnySessionScopeEpoch = true;
      effectiveEntries.push(epochLatest);
    } else {
      allEpochsSessionScope = false;
      effectiveEntries.push(...epochEntries);
      const epochHasSession = epochEntries.some(
        (e) => e.usage.usageScope === "session",
      );
      if (epochHasSession) {
        hasAnySessionScopeEpoch = true;
      }
      const epochTurnCount = turnsByEpoch?.get(epoch)?.size ?? epochEntries.length;
      if (!epochHasSession && epochTurnCount > epochEntries.length) {
        missingTurnUsage = true;
      }
    }
  }

  let inputSum = 0;
  let hasInput = false;
  let outputSum = 0;
  let hasOutput = false;

  let cacheReadSum = 0;
  let cacheReadKnownCount = 0;
  let cacheWriteSum = 0;
  let cacheWriteKnownCount = 0;
  let totalSum = 0;
  let totalKnownCount = 0;

  let costSum = 0;
  let costKnownCount = 0;
  let costEstimated = false;

  const scopes = new Set<string>();
  for (const entry of effectiveEntries) {
    const u = entry.usage;
    if (u.usageScope) scopes.add(u.usageScope);
    if (isNonNegFinite(u.inputTokens)) {
      inputSum += u.inputTokens;
      hasInput = true;
    }
    if (isNonNegFinite(u.outputTokens)) {
      outputSum += u.outputTokens;
      hasOutput = true;
    }
    if (isNonNegFinite(u.cacheReadTokens)) {
      cacheReadSum += u.cacheReadTokens;
      cacheReadKnownCount += 1;
    }
    if (isNonNegFinite(u.cacheWriteTokens)) {
      cacheWriteSum += u.cacheWriteTokens;
      cacheWriteKnownCount += 1;
    }
    if (isNonNegFinite(u.totalTokens)) {
      totalSum += u.totalTokens;
      totalKnownCount += 1;
    }
    if (isNonNegFinite(u.costUsd)) {
      costSum += u.costUsd;
      costKnownCount += 1;
      if (u.costEstimated) costEstimated = true;
    }
  }

  const count = effectiveEntries.length;
  if (!turnsByEpoch) {
    missingTurnUsage = !hasAnySessionScopeEpoch && totalTurnCount > entries.length;
  }
  const hasRequestScope = scopes.has("request");
  const mixedScopes = scopes.size > 1;
  const costPartial =
    costKnownCount > 0 && (costKnownCount < count || missingTurnUsage);

  let scope: StreamUsageTotals["scope"];
  if (allEpochsSessionScope && !mixedScopes) {
    scope = "session";
  } else if (hasRequestScope && !mixedScopes) {
    scope = "request";
  } else if (mixedScopes || missingTurnUsage) {
    scope = "partial";
  } else if (scopes.has("turn")) {
    scope = "turn";
  } else {
    scope = "unknown";
  }

  const isPartial =
    scope === "request" ||
    scope === "partial" ||
    costPartial ||
    (cacheReadKnownCount > 0 && cacheReadKnownCount < count) ||
    (cacheWriteKnownCount > 0 && cacheWriteKnownCount < count);

  return {
    totals: {
      streamId,
      title,
      role,
      inputTokens: hasInput ? inputSum : null,
      outputTokens: hasOutput ? outputSum : null,
      cacheReadTokens: cacheReadKnownCount > 0 ? cacheReadSum : null,
      cacheWriteTokens: cacheWriteKnownCount > 0 ? cacheWriteSum : null,
      totalTokens: totalKnownCount === count ? totalSum : null,
      costUsd: costKnownCount > 0 ? costSum : null,
      costEstimated,
      costPartial,
      scope,
      scopeLabel: formatScopeLabel(scope),
      turnCountWithUsage: entries.length,
      totalTurnCount: Math.max(totalTurnCount, entries.length),
      isPartial,
    },
    includesSessionScope: hasAnySessionScopeEpoch,
  };
}

export function formatTokenCount(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return "неизвестно";
  }
  return Math.round(value).toLocaleString();
}

export function formatCostUsd(
  costUsd: number | null | undefined,
): string | null {
  if (costUsd === null || costUsd === undefined || !Number.isFinite(costUsd)) {
    return null;
  }
  if (costUsd === 0) return "$0.00";
  if (costUsd < 0.01) return `$${costUsd.toFixed(4)}`;
  return `$${costUsd.toFixed(2)}`;
}

/**
 * Projects honest token usage and context occupancy for the session.
 * - Deduplicates repeated usage snapshots for the same `(streamId, turnId)`.
 * - Distinguishes confirmed `0` from unknown (`null`).
 * - Never sums child streams into a root stream whose usage is `session`-scoped.
 * - Computes context occupancy strictly from the latest valid `(contextUsed, contextLimit)`
 *   pair on the active stream (never from cumulative token sums).
 */
export function projectSessionUsage(
  events: readonly StreamEvent[],
  streams: readonly Stream[],
  activeStreamId: string | null,
  options?: {
    readonly sessionId?: string;
    readonly isStale?: boolean;
  },
): SessionUsageProjection {
  const scoped = normalizeScopedEvents(events, options?.sessionId);
  const streamById = new Map<string, Stream>();
  for (const s of streams) {
    streamById.set(s.id, s);
  }
  const rootStream = streams.find((s) => s.role === "root") ?? null;
  const targetContextStreamId = activeStreamId ?? rootStream?.id ?? null;

  const usageByStream = new Map<string, Map<string, TurnUsageEntry>>();
  const turnsSeenByStream = new Map<string, Set<string>>();
  const turnsSeenByStreamEpoch = new Map<string, Map<number, Set<string>>>();
  let handoffEpoch = 0;
  let latestContextStreamTurnId: string | undefined;
  let latestContext: ContextOccupancy | null = null;
  let isCompacting = false;
  let compactionStartSeq: number | null = null;
  const completedCompactionIds = new Set<string>();

  for (const ev of scoped) {
    if (ev.payload.kind === "handoff") {
      handoffEpoch += 1;
      if (
        !ev.streamId ||
        ev.streamId === targetContextStreamId ||
        ev.streamId === rootStream?.id
      ) {
        latestContext = null;
        latestContextStreamTurnId = undefined;
        isCompacting = false;
        compactionStartSeq = null;
      }
      continue;
    }

    if (ev.payload.kind === "context") {
      if (ev.streamId === targetContextStreamId) {
        const turnId = ev.turnId?.trim() || undefined;
        if (turnId) {
          latestContextStreamTurnId = turnId;
        }
        const candidate = computeContextOccupancy(
          {
            inputTokens: 0,
            outputTokens: 0,
            contextUsed: ev.payload.contextUsed,
            contextLimit: ev.payload.contextLimit,
          },
          {
            seq: ev.seq,
            turnId,
            isStale: options?.isStale,
          },
        );
        if (candidate) {
          latestContext = candidate;
        }
      }
      continue;
    }

    if (ev.payload.kind === "compaction") {
      if (ev.streamId !== targetContextStreamId) continue;
      const phase = ev.payload.phase;
      const turnId = ev.turnId?.trim() || undefined;
      if (turnId) {
        latestContextStreamTurnId = turnId;
      }
      if (phase === "started") {
        isCompacting = true;
        compactionStartSeq = ev.seq;
        continue;
      }
      const startSeq = compactionStartSeq;
      isCompacting = false;
      compactionStartSeq = null;
      if (phase === "cancelled") {
        continue;
      }
      const compactionId = ev.payload.compactionId?.trim() || undefined;
      const alreadyCompleted =
        compactionId !== undefined && completedCompactionIds.has(compactionId);
      if (compactionId !== undefined) {
        completedCompactionIds.add(compactionId);
      }
      if (latestContext) {
        const after = ev.payload.tokensAfter;
        const estimatedAfter = ev.payload.estimatedTokensAfter;
        if (isNonNegFinite(after)) {
          const candidate = computeContextOccupancy(
            {
              inputTokens: 0,
              outputTokens: 0,
              contextUsed: after,
              contextLimit: latestContext.limit,
            },
            {
              seq: ev.seq,
              turnId: turnId ?? latestContext.turnId,
              isStale: options?.isStale,
            },
          );
          if (candidate) {
            latestContext = candidate;
          }
        } else if (isNonNegFinite(estimatedAfter)) {
          const candidate = computeContextOccupancy(
            {
              inputTokens: 0,
              outputTokens: 0,
              contextUsed: estimatedAfter,
              contextLimit: latestContext.limit,
            },
            {
              seq: ev.seq,
              turnId: turnId ?? latestContext.turnId,
              isStale: options?.isStale,
              isEstimated: true,
            },
          );
          if (candidate) {
            latestContext = candidate;
          }
        } else if (
          !alreadyCompleted &&
          (startSeq === null || (latestContext.seq ?? -Infinity) < startSeq)
        ) {
          latestContext = { ...latestContext, isStale: true };
        }
      }
      continue;
    }

    if (ev.payload.kind !== "turn" || isDeliveryReceiptTurn(ev.payload)) {
      continue;
    }

    const turnKey = ev.turnId?.trim() || `seq:${ev.seq}`;
    const epochTurnKey = `${handoffEpoch}:${turnKey}`;
    let turnSet = turnsSeenByStream.get(ev.streamId);
    if (!turnSet) {
      turnSet = new Set<string>();
      turnsSeenByStream.set(ev.streamId, turnSet);
    }
    let epochMap = turnsSeenByStreamEpoch.get(ev.streamId);
    if (!epochMap) {
      epochMap = new Map<number, Set<string>>();
      turnsSeenByStreamEpoch.set(ev.streamId, epochMap);
    }
    let epochTurnSet = epochMap.get(handoffEpoch);
    if (!epochTurnSet) {
      epochTurnSet = new Set<string>();
      epochMap.set(handoffEpoch, epochTurnSet);
    }
    if (ev.payload.status !== "started") {
      turnSet.add(epochTurnKey);
      epochTurnSet.add(turnKey);
      if (ev.streamId === targetContextStreamId) {
        isCompacting = false;
        compactionStartSeq = null;
      }
    }

    if (ev.streamId === targetContextStreamId && ev.turnId?.trim()) {
      latestContextStreamTurnId = ev.turnId.trim();
    }

    const usage = ev.payload.usage;
    if (!usage) continue;

    let streamMap = usageByStream.get(ev.streamId);
    if (!streamMap) {
      streamMap = new Map<string, TurnUsageEntry>();
      usageByStream.set(ev.streamId, streamMap);
    }
    streamMap.set(epochTurnKey, {
      key: epochTurnKey,
      seq: ev.seq,
      epoch: handoffEpoch,
      turnId: ev.turnId?.trim() || undefined,
      usage,
    });

    if (ev.streamId === targetContextStreamId) {
      const candidate = computeContextOccupancy(usage, {
        seq: ev.seq,
        turnId: ev.turnId?.trim() || undefined,
        isStale: options?.isStale,
      });
      if (candidate) {
        latestContext = candidate;
      }
    }
  }

  // Mark context as stale if the stream moved to a newer turn without a new
  // context measurement.
  if (
    latestContext &&
    !latestContext.isStale &&
    latestContext.turnId &&
    latestContextStreamTurnId &&
    latestContext.turnId !== latestContextStreamTurnId
  ) {
    latestContext = { ...latestContext, isStale: true };
  }

  if (latestContext && isCompacting) {
    latestContext = { ...latestContext, isCompacting: true };
  }

  let rootTotals: StreamUsageTotals | null = null;
  let rootIncludesSessionScope = false;
  const childTotals: StreamUsageTotals[] = [];

  for (const [streamId, entryMap] of usageByStream.entries()) {
    const stream = streamById.get(streamId);
    const role: Stream["role"] =
      stream?.role ?? (rootStream?.id === streamId ? "root" : "subagent");
    const title =
      role === "root"
        ? "Основной поток"
        : stream?.title || streamId;
    const entries = Array.from(entryMap.values()).sort((a, b) => a.seq - b.seq);
    const totalTurns = turnsSeenByStream.get(streamId)?.size ?? entries.length;
    const aggregated = aggregateStreamUsage(
      streamId,
      title,
      role,
      entries,
      totalTurns,
      turnsSeenByStreamEpoch.get(streamId),
    );
    if (!aggregated) continue;
    if (role === "root" && !rootTotals) {
      rootTotals = aggregated.totals;
      rootIncludesSessionScope = aggregated.includesSessionScope;
    } else {
      childTotals.push(aggregated.totals);
    }
  }

  const hasAnyData =
    rootTotals !== null || childTotals.length > 0 || latestContext !== null;

  return {
    root: rootTotals,
    children: childTotals,
    rootIncludesSessionScope,
    context: latestContext,
    hasAnyData,
  };
}
