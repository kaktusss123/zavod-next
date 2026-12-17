import type {
  ExecutionSettings,
  RuntimeSettings,
  RuntimeSettingsScope,
} from "../gen/client.js";

export type { ExecutionSettings, RuntimeSettings, RuntimeSettingsScope };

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

export interface TurnSettingsTransition {
  readonly from: ProvenResponseSettings;
  readonly to: ProvenResponseSettings;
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

export function computeTurnSettingsTransition(
  prev?: TurnRuntimeSettingsSnapshot,
  next?: TurnRuntimeSettingsSnapshot,
): TurnSettingsTransition | undefined {
  const from = extractProvenResponseSettings(prev);
  const to = extractProvenResponseSettings(next);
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
