import type { Capabilities, NodeInfo } from "../gen/client.js";
import {
  isElevatedPermissionMode,
  type FirstSendDraft,
} from "./firstSendState.js";

/**
 * Picks an initial target node ID only when no node has been selected yet.
 * Never switches away from an existing user selection or an active attempt.
 */
export function pickInitialDraftNodeId(
  nodes: readonly NodeInfo[],
  localNodeId: string | null,
): string | null {
  if (nodes.length === 0) return null;
  if (localNodeId) {
    const localOnline = nodes.find(
      (n) => n.nodeId === localNodeId && n.state === "online",
    );
    if (localOnline) return localOnline.nodeId;
  }
  const firstOnline = nodes.find((n) => n.state === "online");
  if (firstOnline) return firstOnline.nodeId;
  if (nodes.length === 1) return nodes[0].nodeId;
  if (localNodeId && nodes.some((n) => n.nodeId === localNodeId)) {
    return localNodeId;
  }
  return null;
}

/**
 * Hides the node picker only when there is a single online node that matches
 * both the current draft target and any active attempt target.
 */
export function shouldShowNodePicker(
  nodes: readonly NodeInfo[],
  selectedNodeId: string | null,
  attemptNodeId: string | null,
): boolean {
  if (nodes.length !== 1) return true;
  const sole = nodes[0];
  if (sole.state !== "online") return true;
  if (attemptNodeId !== null && attemptNodeId !== sole.nodeId) return true;
  if (selectedNodeId !== null && selectedNodeId !== sole.nodeId) return true;
  return false;
}

/**
 * Formats a node label and appends a short node ID disambiguator whenever two
 * or more known nodes share the same human-readable name.
 */
export function formatNodeDisplayName(
  node: NodeInfo,
  allNodes: readonly NodeInfo[],
): string {
  const normalized = node.name.trim().toLowerCase();
  const hasDuplicate = allNodes.some(
    (other) =>
      other.nodeId !== node.nodeId &&
      other.name.trim().toLowerCase() === normalized,
  );
  if (!hasDuplicate) return node.name;
  const shortId =
    node.nodeId.length > 12 ? `${node.nodeId.slice(0, 12)}…` : node.nodeId;
  return `${node.name} (${shortId})`;
}

/**
 * Returns true only when draft launch parameters need initial population or
 * contain a selection that is no longer valid in the node's advertised
 * capabilities. Valid user selections are never overwritten.
 */
export function needsCapabilityReconcile(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): boolean {
  if (capabilities.length === 0) {
    return (
      draft.harness !== null ||
      draft.modelId !== null ||
      draft.thinkingLevel !== null ||
      draft.permissionMode !== null
    );
  }
  if (!draft.harness) return true;
  const cap = capabilities.find((c) => c.harness === draft.harness);
  if (!cap) return true;

  if (cap.models.length > 0) {
    if (!draft.modelId) return true;
    const model = cap.models.find((m) => m.id === draft.modelId);
    if (!model) return true;
    const allowedLevels =
      cap.supportsThinking && model.thinkingLevels ? model.thinkingLevels : [];
    if (allowedLevels.length > 0) {
      if (!draft.thinkingLevel || !allowedLevels.includes(draft.thinkingLevel)) {
        return true;
      }
    } else if (draft.thinkingLevel !== null) {
      return true;
    }
  } else if (draft.modelId !== null || draft.thinkingLevel !== null) {
    return true;
  }

  if (draft.permissionMode !== null) {
    if (!cap.permissionModes.includes(draft.permissionMode)) return true;
  } else if (cap.permissionModes.some((m) => !isElevatedPermissionMode(m))) {
    return true;
  }

  return false;
}

/**
 * Human-readable display label for a permission mode identifier.
 */
export function formatPermissionModeLabel(mode: string): string {
  return mode
    .split(/[-_]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");
}

/**
 * Brief Russian description for a permission mode based on mode characteristics
 * (no executor-name branching).
 */
export function describePermissionMode(mode: string): string {
  const lower = mode.toLowerCase();
  if (isElevatedPermissionMode(lower)) {
    return "Расширенный доступ без ограничений песочницы.";
  }
  if (/read[-_]?only|plan|ask|inspect/.test(lower)) {
    return "Только чтение без изменения файлов проекта.";
  }
  if (/workspace|edit|write|default|standard|auto/.test(lower)) {
    return "Изменение файлов в пределах выбранных каталогов.";
  }
  return "Режим доступа, предоставляемый выбранной средой.";
}

/**
 * Purely visual brand tint for executor marks in the composer parameter row.
 */
export function getExecutorAccentClass(harness: string | null | undefined): string {
  switch (harness?.trim().toLowerCase()) {
    case "codex":
      return "text-[#73b7ff]";
    case "claude":
      return "text-[#e08b5f]";
    case "agy":
      return "text-[#6ee7b7]";
    case "pi":
      return "text-[#c084fc]";
    default:
      return "text-text-secondary";
  }
}

/**
 * Extracts the trailing directory segment of a project path for compact pills.
 */
export function projectBasename(path: string): string {
  const trimmed = path.replace(/[\\/]+$/, "");
  if (!trimmed) return path;
  const idx = Math.max(trimmed.lastIndexOf("/"), trimmed.lastIndexOf("\\"));
  return idx >= 0 ? trimmed.slice(idx + 1) || trimmed : trimmed;
}

/**
 * Formats a compact project button label from the selected project paths.
 */
export function formatProjectsSummary(paths: readonly string[]): string {
  if (paths.length === 0) return "Выбрать проект";
  const first = projectBasename(paths[0]);
  if (paths.length === 1) return first;
  return `${first} +${paths.length - 1}`;
}

/**
 * Returns true when two or more paths share the same basename and should show
 * their full path for disambiguation.
 */
export function hasDuplicateProjectBasename(
  path: string,
  allPaths: readonly string[],
): boolean {
  const base = projectBasename(path).toLowerCase();
  let count = 0;
  for (const candidate of allPaths) {
    if (projectBasename(candidate).toLowerCase() === base) {
      count += 1;
      if (count > 1) return true;
    }
  }
  return false;
}
