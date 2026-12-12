import type { Stream, StreamEvent } from "../gen/client.js";
import { normalizeScopedEvents } from "./deliveryProjection.js";
import {
  estimateModelCostUsd,
  formatPricingRatesSummary,
  lookupModelPricing,
  normalizeModelIdForPricing,
  type ModelPricingEntry,
} from "./modelPricing.js";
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
  readonly pricingModelLabel?: string;
  readonly pricingRatesSummary?: string;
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
  meta?: { readonly seq?: number; readonly turnId?: string; readonly isStale?: boolean },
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
  };
}

interface TurnUsageEntry {
  readonly key: string;
  readonly seq: number;
  readonly turnId?: string;
  readonly usage: TokenUsage;
  readonly modelId?: string;
  readonly harness?: string;
}

function extractTurnModelId(
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
): string | undefined {
  const rs = payload.runtimeSettings;
  if (!rs) return undefined;
  const candidate =
    rs.observed?.modelId?.trim() ||
    rs.sent?.modelId?.trim() ||
    rs.launch?.modelId?.trim();
  return candidate || undefined;
}

function extractTurnHarness(
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
): string | undefined {
  const rs = payload.runtimeSettings;
  if (!rs) return undefined;
  const candidate =
    rs.observed?.harness?.trim() ||
    rs.sent?.harness?.trim() ||
    rs.launch?.harness?.trim();
  return candidate || undefined;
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
  streamModelId?: string,
  streamHarness?: string,
  observedStreamModels?: ReadonlySet<string>,
): StreamUsageTotals | null {
  if (entries.length === 0) return null;

  const latest = entries[entries.length - 1];
  const hasSessionScope = entries.some((e) => e.usage.usageScope === "session");

  // If the latest measurement has `usageScope === "session"`, it is already
  // cumulative for the session — never sum earlier turns on top of it.
  const effectiveEntries =
    latest.usage.usageScope === "session" ? [latest] : entries;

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
  let lastMatchedPricing: ModelPricingEntry | null = null;
  let matchedPricingIds = 0;
  let firstPricingId: string | null = null;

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
    } else {
      const effectiveModel = entry.modelId || streamModelId;
      const effectiveHarness = entry.harness || streamHarness;
      const estimated = estimateModelCostUsd(effectiveModel, u, effectiveHarness);
      if (estimated) {
        costSum += estimated.costUsd;
        costKnownCount += 1;
        costEstimated = true;
        lastMatchedPricing = estimated.pricing;
        if (firstPricingId === null) {
          firstPricingId = estimated.pricing.id;
          matchedPricingIds = 1;
        } else if (firstPricingId !== estimated.pricing.id) {
          matchedPricingIds = 2;
        }
      }
    }
  }

  const count = effectiveEntries.length;
  const missingTurnUsage =
    !hasSessionScope && totalTurnCount > entries.length;
  const hasRequestScope = scopes.has("request");
  const mixedScopes = scopes.size > 1;

  // When cumulative session-scoped usage is estimated after a mid-session model
  // switch (including switches from unknown/:free models or turns without usage),
  // earlier tokens are priced with the latest model's tariff — flag the estimate
  // as partial so the UI does not overstate its precision.
  let sessionMixedEstimatedModels = false;
  if (latest.usage.usageScope === "session" && costEstimated) {
    const distinctModels = new Set<string>();
    if (observedStreamModels) {
      for (const m of observedStreamModels) {
        distinctModels.add(m);
      }
    }
    for (const entry of entries) {
      const rawModel = entry.modelId || streamModelId;
      if (!rawModel) continue;
      const pricing = lookupModelPricing(rawModel);
      distinctModels.add(pricing ? `p:${pricing.id}` : `m:${normalizeModelIdForPricing(rawModel) || rawModel.trim().toLowerCase()}`);
    }
    if (distinctModels.size > 1) {
      sessionMixedEstimatedModels = true;
    }
  }
  const costPartial =
    (costKnownCount > 0 && (costKnownCount < count || missingTurnUsage)) ||
    sessionMixedEstimatedModels;

  let scope: StreamUsageTotals["scope"];
  if (latest.usage.usageScope === "session" && !mixedScopes) {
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

  const pricingModelLabel =
    lastMatchedPricing === null
      ? undefined
      : sessionMixedEstimatedModels || matchedPricingIds > 1
        ? "тарифы моделей"
        : lastMatchedPricing.label;
  const pricingRatesSummary =
    lastMatchedPricing === null
      ? undefined
      : sessionMixedEstimatedModels
        ? `Оценка по тарифу последней модели (${lastMatchedPricing.label}); модель менялась в сессии`
        : matchedPricingIds > 1
          ? "Оценка по тарифам моделей за каждый ход"
          : formatPricingRatesSummary(lastMatchedPricing);

  return {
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
    ...(pricingModelLabel ? { pricingModelLabel } : {}),
    ...(pricingRatesSummary ? { pricingRatesSummary } : {}),
    scope,
    scopeLabel: formatScopeLabel(scope),
    turnCountWithUsage: entries.length,
    totalTurnCount: Math.max(totalTurnCount, entries.length),
    isPartial,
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
  options?: { readonly estimated?: boolean; readonly partial?: boolean },
): string | null {
  if (costUsd === null || costUsd === undefined || !Number.isFinite(costUsd)) {
    return null;
  }
  const formatted =
    costUsd === 0
      ? "$0.00"
      : costUsd < 0.01
        ? `$${costUsd.toFixed(4)}`
        : `$${costUsd.toFixed(2)}`;
  const suffix = options?.partial ? " (частично)" : "";
  return `${formatted}${suffix}`;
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
    readonly fallbackModelId?: string | null;
    readonly fallbackHarness?: string | null;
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
  const turnModelByStreamTurn = new Map<string, string>();
  const turnHarnessByStreamTurn = new Map<string, string>();
  const observedModelsByStream = new Map<string, Set<string>>();
  let latestContextStreamTurnId: string | undefined;
  let latestContext: ContextOccupancy | null = null;

  for (const ev of scoped) {
    if (ev.payload.kind !== "turn" || isDeliveryReceiptTurn(ev.payload)) {
      continue;
    }

    const turnKey = ev.turnId?.trim() || `seq:${ev.seq}`;
    const streamTurnKey = `${ev.streamId}\u0000${turnKey}`;
    const evModel = extractTurnModelId(ev.payload);
    if (evModel) {
      turnModelByStreamTurn.set(streamTurnKey, evModel);
      let modelSet = observedModelsByStream.get(ev.streamId);
      if (!modelSet) {
        modelSet = new Set<string>();
        observedModelsByStream.set(ev.streamId, modelSet);
      }
      const p = lookupModelPricing(evModel);
      modelSet.add(p ? `p:${p.id}` : `m:${normalizeModelIdForPricing(evModel) || evModel.trim().toLowerCase()}`);
    }
    const evHarness = extractTurnHarness(ev.payload);
    if (evHarness) {
      turnHarnessByStreamTurn.set(streamTurnKey, evHarness);
    }

    let turnSet = turnsSeenByStream.get(ev.streamId);
    if (!turnSet) {
      turnSet = new Set<string>();
      turnsSeenByStream.set(ev.streamId, turnSet);
    }
    if (ev.payload.status !== "started") {
      turnSet.add(turnKey);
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
    const modelId = evModel ?? turnModelByStreamTurn.get(streamTurnKey);
    const harness = evHarness ?? turnHarnessByStreamTurn.get(streamTurnKey);
    streamMap.set(turnKey, {
      key: turnKey,
      seq: ev.seq,
      turnId: ev.turnId?.trim() || undefined,
      usage,
      ...(modelId ? { modelId } : {}),
      ...(harness ? { harness } : {}),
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

  let rootTotals: StreamUsageTotals | null = null;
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
    const streamModelId =
      stream?.modelId?.trim() ||
      (role === "root" ? options?.fallbackModelId?.trim() : undefined) ||
      undefined;
    const streamHarness =
      stream?.harness?.trim() ||
      (role === "root" ? options?.fallbackHarness?.trim() : undefined) ||
      undefined;
    const aggregated = aggregateStreamUsage(
      streamId,
      title,
      role,
      entries,
      totalTurns,
      streamModelId,
      streamHarness,
      observedModelsByStream.get(streamId),
    );
    if (!aggregated) continue;
    if (role === "root" && !rootTotals) {
      rootTotals = aggregated;
    } else {
      childTotals.push(aggregated);
    }
  }

  const rootIncludesSessionScope = rootTotals?.scope === "session";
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
