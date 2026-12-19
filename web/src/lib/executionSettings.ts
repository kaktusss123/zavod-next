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
  /**
   * Session-scoped observation recorded on an earlier event of the same turn
   * (e.g. Pi `agent_start`), preserved across a final `scope: "response"`
   * snapshot so thinking-level transitions stay stable when provider
   * `message_end` frames omit `thinkingLevel`.
   */
  readonly sessionObserved?: ExecutionSettings;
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
 *
 * When a turn transitions from a `scope: "session"` start snapshot to a final
 * `scope: "response"` snapshot, the turn's start-time `sessionObserved` is
 * retained as a separate metadata field for divider stability (without mutating
 * `settings.observed`). Any non-response final snapshot clears it.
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

  let sessionObserved: ExecutionSettings | undefined;
  if (incoming.scope === "session" && incoming.observed) {
    sessionObserved = incoming.observed;
  } else if (final && incoming.scope === "response" && incoming.observed) {
    sessionObserved =
      current?.sessionObserved ??
      (current?.settings.scope === "session" ? current.settings.observed : undefined);
  }

  return {
    settings: incoming,
    final,
    seq,
    ...(sessionObserved ? { sessionObserved } : {}),
  };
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

function normalizeModelIdentity(
  harness: string,
  provider?: string,
  modelId?: string,
): { readonly provider?: string; readonly modelId?: string } {
  const cleanProvider = presentString(provider);
  const cleanModel = presentString(modelId);
  if (!cleanModel) {
    return cleanProvider ? { provider: cleanProvider } : {};
  }
  // Pi LaunchSpec/TurnSettings/handoff carry composite "provider/model" IDs
  // (split on the first slash), while Pi observations split provider and modelId.
  if (!cleanProvider && harness === "pi") {
    const slash = cleanModel.indexOf("/");
    if (slash > 0 && slash < cleanModel.length - 1) {
      return {
        provider: cleanModel.slice(0, slash),
        modelId: cleanModel.slice(slash + 1),
      };
    }
  }
  return {
    ...(cleanProvider ? { provider: cleanProvider } : {}),
    modelId: cleanModel,
  };
}

function sameModelIdentity(
  a: Pick<EffectiveTurnSettings, "provider" | "modelId">,
  b: Pick<EffectiveTurnSettings, "provider" | "modelId">,
): boolean {
  if (a.modelId !== b.modelId) return false;
  if (a.provider !== undefined && b.provider !== undefined && a.provider !== b.provider) {
    return false;
  }
  return true;
}

function makeEffectiveSettings(
  harness: string,
  provider: string | undefined,
  modelId: string | undefined,
  thinkingLevel: string | undefined,
): EffectiveTurnSettings | undefined {
  const normalized = normalizeModelIdentity(harness, provider, modelId);
  if (!normalized.modelId) return undefined;
  const thinking = presentString(thinkingLevel);
  return {
    harness,
    ...(normalized.provider ? { provider: normalized.provider } : {}),
    modelId: normalized.modelId,
    ...(thinking ? { thinkingLevel: thinking } : {}),
  };
}

function matchingThinkingFrom(
  harness: string,
  target: { readonly provider?: string; readonly modelId: string },
  fallback?: ExecutionSettings,
): string | undefined {
  if (!fallback) return undefined;
  const fallbackThinking = presentString(fallback.thinkingLevel);
  if (!fallbackThinking) return undefined;
  const fallbackModel = normalizeModelIdentity(harness, fallback.provider, fallback.modelId);
  if (fallbackModel.modelId && !sameModelIdentity(target, fallbackModel)) {
    return undefined;
  }
  return fallbackThinking;
}

/**
 * Resolves the effective settings a turn actually ran (or started) with across
 * all harnesses:
 *   1. response-scoped observed settings (Pi terminal confirmation)
 *   2. session-scoped observed settings (agy configOptions, Pi active session)
 *   3. per-turn wire settings (`sent`, e.g. Codex `turn/start`)
 *   4. thread-scoped observed settings (Codex default thread model/effort)
 *
 * Immutable process `launch` settings are intentionally never used as a model
 * fallback because a reused process keeps its initial `launch` across live
 * switches; only `launch.harness` supplies the process's invariant harness name.
 */
export function extractEffectiveTurnSettings(
  snapshot?: TurnRuntimeSettingsSnapshot,
): EffectiveTurnSettings | undefined {
  if (!snapshot) return undefined;
  const { settings, sessionObserved } = snapshot;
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
    const model = normalizeModelIdentity(harness, observed.provider, observed.modelId);
    if (!model.modelId) return undefined;
    const target = { provider: model.provider, modelId: model.modelId };
    const sessionModel = sessionObserved
      ? normalizeModelIdentity(harness, sessionObserved.provider, sessionObserved.modelId)
      : undefined;
    const sessionContradictsTarget =
      sessionModel?.modelId !== undefined && !sameModelIdentity(target, sessionModel);
    const thinking =
      presentString(observed.thinkingLevel) ??
      (sessionContradictsTarget
        ? undefined
        : matchingThinkingFrom(harness, target, sessionObserved) ??
          matchingThinkingFrom(harness, target, sent));
    return makeEffectiveSettings(harness, model.provider, model.modelId, thinking);
  }

  if (scope === "session" && observed) {
    const observedModel = normalizeModelIdentity(harness, observed.provider, observed.modelId);
    if (observedModel.modelId) {
      const target = { provider: observedModel.provider, modelId: observedModel.modelId };
      const thinking =
        presentString(observed.thinkingLevel) ??
        matchingThinkingFrom(harness, target, sent);
      return makeEffectiveSettings(harness, observedModel.provider, observedModel.modelId, thinking);
    }
    const sentModel = normalizeModelIdentity(harness, sent?.provider, sent?.modelId);
    if (sentModel.modelId) {
      return makeEffectiveSettings(harness, sentModel.provider, sentModel.modelId, sent?.thinkingLevel);
    }
    return undefined;
  }

  const sentModel = normalizeModelIdentity(harness, sent?.provider, sent?.modelId);
  if (sentModel.modelId) {
    const target = { provider: sentModel.provider, modelId: sentModel.modelId };
    const threadObs = scope === "thread" ? observed : undefined;
    const thinking =
      presentString(sent?.thinkingLevel) ??
      matchingThinkingFrom(harness, target, threadObs);
    return makeEffectiveSettings(harness, sentModel.provider, sentModel.modelId, thinking);
  }

  if (scope === "thread" && observed) {
    const threadModel = normalizeModelIdentity(harness, observed.provider, observed.modelId);
    if (threadModel.modelId) {
      const target = { provider: threadModel.provider, modelId: threadModel.modelId };
      const thinking =
        matchingThinkingFrom(harness, target, sent) ??
        presentString(observed.thinkingLevel);
      return makeEffectiveSettings(harness, threadModel.provider, threadModel.modelId, thinking);
    }
  }

  return undefined;
}

export function computeEffectiveSettingsTransition(
  from?: EffectiveTurnSettings,
  to?: EffectiveTurnSettings,
): TurnSettingsTransition | undefined {
  if (!from || !to) return undefined;

  const changed =
    from.harness !== to.harness ||
    !sameModelIdentity(from, to) ||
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
  prevEffective?: EffectiveTurnSettings,
): TurnSettingsTransition {
  // Prefer the previous actually executed turn on fromHarness over payload.from*
  // (which comes from SQLite sessions.* and may reflect an unexecuted PATCH before handoff).
  const prevMatchesFrom =
    prevEffective !== undefined &&
    prevEffective.harness === payload.fromHarness &&
    prevEffective.modelId !== undefined;
  const from: EffectiveTurnSettings = prevMatchesFrom
    ? prevEffective
    : (() => {
        const explicitFrom = normalizeModelIdentity(
          payload.fromHarness,
          undefined,
          payload.fromModelId,
        );
        const fromThinkingLevel = presentString(payload.fromThinkingLevel);
        return {
          harness: payload.fromHarness,
          ...(explicitFrom.provider ? { provider: explicitFrom.provider } : {}),
          ...(explicitFrom.modelId ? { modelId: explicitFrom.modelId } : {}),
          ...(fromThinkingLevel ? { thinkingLevel: fromThinkingLevel } : {}),
        };
      })();

  const normalizedTo = normalizeModelIdentity(
    payload.toHarness,
    undefined,
    payload.toModelId,
  );
  const toThinkingLevel = presentString(payload.toThinkingLevel);

  return {
    from,
    to: {
      harness: payload.toHarness,
      ...(normalizedTo.provider ? { provider: normalizedTo.provider } : {}),
      ...(normalizedTo.modelId ? { modelId: normalizedTo.modelId } : {}),
      ...(toThinkingLevel ? { thinkingLevel: toThinkingLevel } : {}),
    },
  };
}

/**
 * Checks whether a turn immediately following a committed handoff event still
 * matches the handoff's target settings, so a single handoff renders one divider.
 * Unspecified optional fields on either side (`toModelId`, `toThinkingLevel`, or
 * a target observation omitting `thinkingLevel`) do not trigger a duplicate divider.
 */
export function matchesHandoffTarget(
  handoffTo: EffectiveTurnSettings,
  turnEffective?: EffectiveTurnSettings,
): boolean {
  if (!turnEffective) return true;
  if (handoffTo.harness !== turnEffective.harness) return false;
  if (handoffTo.modelId && !sameModelIdentity(handoffTo, turnEffective)) {
    return false;
  }
  if (
    handoffTo.thinkingLevel &&
    turnEffective.thinkingLevel &&
    handoffTo.thinkingLevel !== turnEffective.thinkingLevel
  ) {
    return false;
  }
  return true;
}
