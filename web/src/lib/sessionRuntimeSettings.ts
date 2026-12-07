import type { Capabilities, Session } from "../gen/client.js";
import {
  hasExecutionSettings,
  presentString,
  type ExecutionSettings,
} from "./executionSettings.js";
import { getPermissionModeMeta } from "./permissionModes.js";
import type { XRayTurn } from "./xray.js";

export interface SessionLaunchFieldDiff {
  readonly field: "modelId" | "thinkingLevel" | "permissionMode";
  readonly label: string;
  readonly savedValue: string;
  readonly launchValue: string;
}

export interface SessionLaunchComparison {
  readonly hasLaunch: boolean;
  readonly comparedCount: number;
  readonly differences: readonly SessionLaunchFieldDiff[];
}

export interface SavedSessionSettingsSnapshot {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly harness: string;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly permissionMode: string | null;
}

export interface SavedSettingsRow {
  readonly field: "harness" | "modelId" | "thinkingLevel" | "permissionMode";
  readonly label: string;
  readonly value: string;
}

/**
 * Reuses already-projected root turns to locate launch settings from the latest
 * turn that recorded them, without inspecting sent/observed history fields.
 */
export function findLastTurnLaunchSettings(
  turns: readonly XRayTurn[],
): ExecutionSettings | null {
  for (let i = turns.length - 1; i >= 0; i -= 1) {
    const launch = turns[i].runtimeSettings?.settings.launch;
    if (hasExecutionSettings(launch)) return launch;
  }
  return null;
}

function formatPermissionDisplay(
  mode: string,
  capabilities?: Capabilities,
): string {
  const meta = getPermissionModeMeta(mode, capabilities?.permissionModeKinds);
  return meta.label !== mode ? `${meta.label} (${mode})` : mode;
}

function formatSavedModelDisplay(
  modelId: string,
  capabilities?: Capabilities,
): string {
  const found = capabilities?.models.find((m) => m.id === modelId);
  return found && found.displayName !== modelId
    ? `${found.displayName} (${modelId})`
    : modelId;
}

/**
 * Compares the session's saved settings directly against the last known root
 * turn's launch settings. Both sides use the same server contract strings;
 * missing fields on either side are omitted rather than guessed.
 */
export function compareSavedWithLaunch(
  session: Pick<Session, "modelId" | "thinkingLevel" | "permissionMode">,
  launch: ExecutionSettings | null,
  capabilities?: Capabilities,
): SessionLaunchComparison {
  if (!launch) {
    return { hasLaunch: false, comparedCount: 0, differences: [] };
  }

  let comparedCount = 0;
  const differences: SessionLaunchFieldDiff[] = [];

  const savedModel = presentString(session.modelId);
  const launchModel = presentString(launch.modelId);
  if (savedModel && launchModel) {
    comparedCount += 1;
    if (savedModel !== launchModel) {
      differences.push({
        field: "modelId",
        label: "Модель",
        savedValue: savedModel,
        launchValue: launchModel,
      });
    }
  }

  const savedThinking = presentString(session.thinkingLevel);
  const launchThinking = presentString(launch.thinkingLevel);
  if (savedThinking && launchThinking) {
    comparedCount += 1;
    if (savedThinking !== launchThinking) {
      differences.push({
        field: "thinkingLevel",
        label: "Глубина",
        savedValue: savedThinking,
        launchValue: launchThinking,
      });
    }
  }

  const savedPermission = presentString(session.permissionMode);
  const launchPermission = presentString(launch.permissionMode);
  if (savedPermission && launchPermission) {
    comparedCount += 1;
    if (savedPermission !== launchPermission) {
      differences.push({
        field: "permissionMode",
        label: "Доступ",
        savedValue: formatPermissionDisplay(savedPermission, capabilities),
        launchValue: formatPermissionDisplay(launchPermission, capabilities),
      });
    }
  }

  return { hasLaunch: true, comparedCount, differences };
}

export function captureSavedSessionSettings(
  nodeId: string,
  session: Pick<
    Session,
    "id" | "harness" | "modelId" | "thinkingLevel" | "permissionMode"
  >,
): SavedSessionSettingsSnapshot {
  return {
    nodeId,
    sessionId: session.id,
    harness: session.harness,
    modelId: presentString(session.modelId) ?? null,
    thinkingLevel: presentString(session.thinkingLevel) ?? null,
    permissionMode: presentString(session.permissionMode) ?? null,
  };
}

export function sameSavedSessionSettings(
  a: SavedSessionSettingsSnapshot,
  b: SavedSessionSettingsSnapshot,
): boolean {
  return (
    a.nodeId === b.nodeId &&
    a.sessionId === b.sessionId &&
    a.harness === b.harness &&
    a.modelId === b.modelId &&
    a.thinkingLevel === b.thinkingLevel &&
    a.permissionMode === b.permissionMode
  );
}

export function formatSavedSettingsRows(
  snapshot: SavedSessionSettingsSnapshot,
  capabilities?: Capabilities,
): SavedSettingsRow[] {
  return [
    { field: "harness", label: "Исполнитель", value: snapshot.harness },
    {
      field: "modelId",
      label: "Модель",
      value: snapshot.modelId
        ? formatSavedModelDisplay(snapshot.modelId, capabilities)
        : "по умолчанию среды",
    },
    {
      field: "thinkingLevel",
      label: "Глубина",
      value: snapshot.thinkingLevel ?? "не задано",
    },
    {
      field: "permissionMode",
      label: "Доступ",
      value: snapshot.permissionMode
        ? formatPermissionDisplay(snapshot.permissionMode, capabilities)
        : "по умолчанию среды",
    },
  ];
}
