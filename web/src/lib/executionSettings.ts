import type {
  Capabilities,
  ExecutionSettings,
  RuntimeSettings,
  RuntimeSettingsScope,
  Schemas,
} from "../gen/client.js";

export type { ExecutionSettings, RuntimeSettings, RuntimeSettingsScope };
export type HandoffEventPayload = Schemas["HandoffEventPayload"];

export interface TurnRuntimeSettingsSnapshot {
  readonly settings: RuntimeSettings;
  readonly final: boolean;
  readonly seq: number;
}

export interface ProvenResponseSettings {
  readonly harness: string;
  readonly provider?: string;
  readonly modelId: string;
  readonly thinkingLevel: string;
  readonly serviceTier?: string;
  readonly permissionMode?: string;
}

export interface EffectiveTurnSettings {
  readonly harness: string;
  readonly provider?: string;
  readonly modelId?: string;
  readonly thinkingLevel?: string;
  readonly serviceTier?: string;
  readonly permissionMode?: string;
}

export interface TurnSettingsTransition {
  readonly from: EffectiveTurnSettings;
  readonly to: EffectiveTurnSettings;
}

const EXECUTOR_LABELS: Readonly<Record<string, string>> = {
  codex: "Codex",
  agy: "agy",
  pi: "Pi",
  claude: "Claude",
};

export function formatExecutorLabel(harness: string): string {
  const trimmed = harness.trim();
  const key = trimmed.toLowerCase();
  return Object.prototype.hasOwnProperty.call(EXECUTOR_LABELS, key)
    ? EXECUTOR_LABELS[key]
    : trimmed;
}

export function presentString(value?: string): string | undefined {
  if (typeof value !== "string" || value.trim().length === 0) return undefined;
  return value;
}

export function isRuntimeSettingsScope(
  value: unknown,
): value is RuntimeSettingsScope {
  return value === "thread" || value === "session" || value === "response";
}

export function hasExecutionSettings(
  raw?: ExecutionSettings | null,
): raw is ExecutionSettings {
  if (!raw) return false;
  return Boolean(
    presentString(raw.harness) ||
      presentString(raw.provider) ||
      presentString(raw.modelId) ||
      presentString(raw.thinkingLevel) ||
      presentString(raw.serviceTier) ||
      presentString(raw.permissionMode),
  );
}

export function hasRuntimeSettings(
  raw?: RuntimeSettings | null,
): raw is RuntimeSettings {
  if (!raw) return false;
  return (
    hasExecutionSettings(raw.launch) ||
    hasExecutionSettings(raw.sent) ||
    (isRuntimeSettingsScope(raw.scope) && hasExecutionSettings(raw.observed))
  );
}

/**
 * Selects one latest authoritative runtimeSettings snapshot for a turn without
 * merging fields across snapshots. A final snapshot always replaces a start
 * snapshot (even if less complete), and a start/receipt snapshot never rolls
 * back an already-recorded final snapshot.
 */
export function selectTurnRuntimeSettings(
  current: TurnRuntimeSettingsSnapshot | undefined,
  incoming: RuntimeSettings | undefined,
  final: boolean,
  seq: number,
): TurnRuntimeSettingsSnapshot | undefined {
  if (!incoming) return current;
  if (current) {
    if (current.final && !final) return current;
    if (current.final === final && seq < current.seq) return current;
  }
  return { settings: incoming, final, seq };
}

export function formatExecutionModel(
  settings: Pick<ExecutionSettings, "provider" | "modelId">,
): string | null {
  const modelId = presentString(settings.modelId);
  if (!modelId) return null;
  const provider = presentString(settings.provider);
  return provider ? `${provider}/${modelId}` : modelId;
}

export function formatTransitionModel(
  side: Pick<EffectiveTurnSettings, "harness" | "provider" | "modelId">,
  capabilities?: readonly Capabilities[],
  forceIncludeProvider = false,
): string | null {
  const raw = formatExecutionModel(side);
  if (!raw) return null;
  if (forceIncludeProvider) return raw;
  const cap = capabilities?.find((c) => c.harness === side.harness);
  if (!cap) return raw;
  const modelId = presentString(side.modelId);
  const found =
    cap.models.find((m) => m.id === raw) ??
    (modelId && modelId !== raw ? cap.models.find((m) => m.id === modelId) : undefined);
  return presentString(found?.displayName) ?? raw;
}

export function extractProvenResponseSettings(
  snapshot?: TurnRuntimeSettingsSnapshot,
): ProvenResponseSettings | undefined {
  if (!snapshot || !snapshot.final) return undefined;
  const { settings } = snapshot;
  if (settings.scope !== "response" || !settings.observed) return undefined;

  const harness = presentString(settings.observed.harness);
  const modelId = presentString(settings.observed.modelId);
  const thinkingLevel = presentString(settings.observed.thinkingLevel);
  if (!harness || !modelId || !thinkingLevel) return undefined;

  const provider = presentString(settings.observed.provider);
  const serviceTier = presentString(settings.observed.serviceTier);
  const permissionMode = presentString(settings.observed.permissionMode);
  return {
    harness,
    ...(provider ? { provider } : {}),
    modelId,
    thinkingLevel,
    ...(serviceTier ? { serviceTier } : {}),
    ...(permissionMode ? { permissionMode } : {}),
  };
}

/**
 * Resolves the effective settings a turn actually ran (or started) with across
 * all harnesses:
 *   1. response-scoped observed settings (Pi terminal confirmation)
 *   2. session-scoped observed settings (agy configOptions, Pi active session)
 *   3. per-turn wire settings (`sent`, e.g. Codex `turn/start`)
 *   4. thread-scoped observed settings (Codex default thread model/effort)
 *   5. process launch settings only when no fresher layer recorded a model
 */
export function extractEffectiveTurnSettings(
  snapshot?: TurnRuntimeSettingsSnapshot,
): EffectiveTurnSettings | undefined {
  if (!snapshot) return undefined;
  const { settings } = snapshot;
  const observed = isRuntimeSettingsScope(settings.scope) ? settings.observed : undefined;
  const scope = observed ? settings.scope : undefined;
  const sent = settings.sent;
  const launch = settings.launch;

  const harness =
    presentString(observed?.harness) ??
    presentString(sent?.harness) ??
    presentString(launch?.harness);
  if (!harness) return undefined;

  if (scope === "response" && observed) {
    const modelId = presentString(observed.modelId);
    if (!modelId) return undefined;
    const provider = presentString(observed.provider);
    const thinkingLevel = presentString(observed.thinkingLevel);
    const serviceTier = presentString(observed.serviceTier);
    const permissionMode = presentString(observed.permissionMode);
    return {
      harness,
      ...(provider ? { provider } : {}),
      modelId,
      ...(thinkingLevel ? { thinkingLevel } : {}),
      ...(serviceTier ? { serviceTier } : {}),
      ...(permissionMode ? { permissionMode } : {}),
    };
  }

  if (scope === "session" && observed) {
    const observedModel = presentString(observed.modelId);
    const modelId = observedModel ?? presentString(sent?.modelId);
    if (modelId) {
      const provider = observedModel
        ? presentString(observed.provider)
        : presentString(sent?.provider);
      const thinkingLevel =
        presentString(observed.thinkingLevel) ?? presentString(sent?.thinkingLevel);
      const serviceTier =
        presentString(observed.serviceTier) ?? presentString(sent?.serviceTier);
      const permissionMode =
        presentString(observed.permissionMode) ?? presentString(sent?.permissionMode);
      return {
        harness,
        ...(provider ? { provider } : {}),
        modelId,
        ...(thinkingLevel ? { thinkingLevel } : {}),
        ...(serviceTier ? { serviceTier } : {}),
        ...(permissionMode ? { permissionMode } : {}),
      };
    }
  }

  const sentModel = presentString(sent?.modelId);
  if (sentModel) {
    const provider = presentString(sent?.provider);
    const threadObs = scope === "thread" ? observed : undefined;
    const threadObsModel = presentString(threadObs?.modelId);
    const threadMatchesSent =
      threadObs !== undefined && (!threadObsModel || threadObsModel === sentModel);
    const thinkingLevel =
      presentString(sent?.thinkingLevel) ??
      (threadMatchesSent ? presentString(threadObs?.thinkingLevel) : undefined);
    const serviceTier =
      presentString(sent?.serviceTier) ??
      (threadMatchesSent ? presentString(threadObs?.serviceTier) : undefined);
    const permissionMode =
      presentString(sent?.permissionMode) ??
      (threadMatchesSent ? presentString(threadObs?.permissionMode) : undefined);
    return {
      harness,
      ...(provider ? { provider } : {}),
      modelId: sentModel,
      ...(thinkingLevel ? { thinkingLevel } : {}),
      ...(serviceTier ? { serviceTier } : {}),
      ...(permissionMode ? { permissionMode } : {}),
    };
  }

  if (scope === "thread" && observed) {
    const modelId = presentString(observed.modelId);
    if (modelId) {
      const provider = presentString(observed.provider);
      const thinkingLevel =
        presentString(sent?.thinkingLevel) ?? presentString(observed.thinkingLevel);
      const serviceTier =
        presentString(sent?.serviceTier) ?? presentString(observed.serviceTier);
      const permissionMode =
        presentString(sent?.permissionMode) ?? presentString(observed.permissionMode);
      return {
        harness,
        ...(provider ? { provider } : {}),
        modelId,
        ...(thinkingLevel ? { thinkingLevel } : {}),
        ...(serviceTier ? { serviceTier } : {}),
        ...(permissionMode ? { permissionMode } : {}),
      };
    }
  }

  const launchModel = presentString(launch?.modelId);
  if (!launchModel) return undefined;
  const provider = presentString(launch?.provider);
  const thinkingLevel =
    presentString(sent?.thinkingLevel) ?? presentString(launch?.thinkingLevel);
  const serviceTier =
    presentString(sent?.serviceTier) ?? presentString(launch?.serviceTier);
  const permissionMode =
    presentString(sent?.permissionMode) ?? presentString(launch?.permissionMode);
  return {
    harness,
    ...(provider ? { provider } : {}),
    modelId: launchModel,
    ...(thinkingLevel ? { thinkingLevel } : {}),
    ...(serviceTier ? { serviceTier } : {}),
    ...(permissionMode ? { permissionMode } : {}),
  };
}

export function computeEffectiveSettingsTransition(
  from?: EffectiveTurnSettings,
  to?: EffectiveTurnSettings,
): TurnSettingsTransition | undefined {
  if (!from || !to) return undefined;

  const providerChanged =
    from.provider !== undefined &&
    to.provider !== undefined &&
    from.provider !== to.provider;
  const changed =
    from.harness !== to.harness ||
    from.modelId !== to.modelId ||
    providerChanged ||
    from.thinkingLevel !== to.thinkingLevel;
  return changed ? { from, to } : undefined;
}

export function computeTurnSettingsTransition(
  prev?: TurnRuntimeSettingsSnapshot,
  next?: TurnRuntimeSettingsSnapshot,
): TurnSettingsTransition | undefined {
  return computeEffectiveSettingsTransition(
    extractEffectiveTurnSettings(prev),
    extractEffectiveTurnSettings(next),
  );
}

function sameEffectiveSettings(
  a?: EffectiveTurnSettings,
  b?: EffectiveTurnSettings,
): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return (
    a.harness === b.harness &&
    a.provider === b.provider &&
    a.modelId === b.modelId &&
    a.thinkingLevel === b.thinkingLevel
  );
}

export function sameTurnSettingsTransition(
  a?: TurnSettingsTransition,
  b?: TurnSettingsTransition,
): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return sameEffectiveSettings(a.from, b.from) && sameEffectiveSettings(a.to, b.to);
}

export function buildHandoffTransition(
  payload: HandoffEventPayload,
  prevTurnSnapshot?: TurnRuntimeSettingsSnapshot,
): TurnSettingsTransition {
  const prev = extractEffectiveTurnSettings(prevTurnSnapshot);
  const prevMatchesFrom = prev !== undefined && prev.harness === payload.fromHarness;
  const explicitFromModel = presentString(payload.fromModelId);
  const fromModelId = explicitFromModel ?? (prevMatchesFrom ? prev.modelId : undefined);
  const fromProvider = !explicitFromModel && prevMatchesFrom ? prev.provider : undefined;
  const prevModelMatchesFrom =
    prevMatchesFrom &&
    (!explicitFromModel ||
      prev.modelId === explicitFromModel ||
      formatExecutionModel(prev) === explicitFromModel);
  const fromThinkingLevel =
    presentString(payload.fromThinkingLevel) ??
    (prevModelMatchesFrom ? prev.thinkingLevel : undefined);
  const toModelId = presentString(payload.toModelId);
  const toThinkingLevel = presentString(payload.toThinkingLevel);

  return {
    from: {
      harness: payload.fromHarness,
      ...(fromProvider ? { provider: fromProvider } : {}),
      ...(fromModelId ? { modelId: fromModelId } : {}),
      ...(fromThinkingLevel ? { thinkingLevel: fromThinkingLevel } : {}),
    },
    to: {
      harness: payload.toHarness,
      ...(toModelId ? { modelId: toModelId } : {}),
      ...(toThinkingLevel ? { thinkingLevel: toThinkingLevel } : {}),
    },
  };
}

/**
 * Checks whether a turn immediately following a committed handoff event still
 * matches the handoff's target settings (accounting for composite "provider/model"
 * IDs in `HandoffEventPayload.toModelId` vs split `(provider, modelId)` in turn
 * observations), so a normal handoff renders one divider rather than two.
 */
export function matchesHandoffTarget(
  handoffTo: EffectiveTurnSettings,
  turnEffective?: EffectiveTurnSettings,
): boolean {
  if (!turnEffective) return true;
  if (handoffTo.harness !== turnEffective.harness) return false;
  if (!handoffTo.modelId) return true;
  const modelMatches =
    handoffTo.modelId === turnEffective.modelId ||
    (!handoffTo.provider && handoffTo.modelId === formatExecutionModel(turnEffective));
  if (!modelMatches) return false;
  return handoffTo.thinkingLevel === turnEffective.thinkingLevel;
}
