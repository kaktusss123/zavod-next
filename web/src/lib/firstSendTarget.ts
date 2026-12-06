import type { Capabilities, NodeInfo } from "../gen/client.js";
import {
  isElevatedPermissionMode,
  type FirstSendDraft,
} from "./firstSendState.js";

/**
 * Returns true only when the REST node catalog has been loaded with a confirmed
 * localNodeId and its corresponding node record is present.
 */
export function hasConfirmedNodeCatalog(
  nodes: readonly NodeInfo[],
  localNodeId: string | null,
  catalogLoaded = true,
): boolean {
  return (
    catalogLoaded &&
    Boolean(localNodeId) &&
    nodes.some((n) => n.nodeId === localNodeId)
  );
}

/**
 * Picks an initial target node ID only when no node has been selected yet and
 * the REST node catalog is confirmed. Never picks from a partial WS-only
 * catalog and never switches away from an existing user selection or attempt.
 */
export function pickInitialDraftNodeId(
  nodes: readonly NodeInfo[],
  localNodeId: string | null,
  catalogLoaded = true,
): string | null {
  if (!hasConfirmedNodeCatalog(nodes, localNodeId, catalogLoaded)) return null;
  const localOnline = nodes.find(
    (n) => n.nodeId === localNodeId && n.state === "online",
  );
  if (localOnline) return localOnline.nodeId;
  const firstOnline = nodes.find((n) => n.state === "online");
  if (firstOnline) return firstOnline.nodeId;
  if (nodes.length === 1) return nodes[0].nodeId;
  return localNodeId;
}

/**
 * Hides the node picker only when the REST catalog is confirmed and there is a
 * single online node matching the confirmed draft or active attempt target.
 */
export function shouldShowNodePicker(
  nodes: readonly NodeInfo[],
  selectedNodeId: string | null,
  attemptNodeId: string | null,
  catalogLoaded = true,
): boolean {
  if (!catalogLoaded || nodes.length !== 1) return true;
  const sole = nodes[0];
  if (sole.state !== "online") return true;
  const effectiveNodeId = attemptNodeId ?? selectedNodeId;
  if (effectiveNodeId === null || effectiveNodeId !== sole.nodeId) return true;
  if (selectedNodeId !== null && selectedNodeId !== sole.nodeId) return true;
  return false;
}

/**
 * Returns true when two or more known nodes share the same human-readable name.
 */
export function hasDuplicateNodeName(
  node: NodeInfo,
  allNodes: readonly NodeInfo[],
): boolean {
  const normalized = node.name.trim().toLowerCase();
  return allNodes.some(
    (other) =>
      other.nodeId !== node.nodeId &&
      other.name.trim().toLowerCase() === normalized,
  );
}

function pickDistinctNodeIdLabel(
  nodeId: string,
  peerIds: readonly string[],
): string {
  if (nodeId.length <= 16) return nodeId;
  for (const tailLen of [8, 12, 16]) {
    if (tailLen >= nodeId.length) break;
    const suffix = nodeId.slice(-tailLen);
    if (peerIds.every((other) => other.slice(-tailLen) !== suffix)) {
      return `…${suffix}`;
    }
  }
  return nodeId;
}

/**
 * Formats a node label and appends a guaranteed-distinct node ID disambiguator
 * whenever two or more known nodes share the same human-readable name.
 * Uses trailing characters for long IDs (e.g. UUIDv7) so nodes created in the
 * same timestamp window never collide on their shared prefix.
 */
export function formatNodeDisplayName(
  node: NodeInfo,
  allNodes: readonly NodeInfo[],
): string {
  const normalized = node.name.trim().toLowerCase();
  const peers = allNodes.filter(
    (other) =>
      other.nodeId !== node.nodeId &&
      other.name.trim().toLowerCase() === normalized,
  );
  if (peers.length === 0) return node.name;
  const distinctId = pickDistinctNodeIdLabel(
    node.nodeId,
    peers.map((peer) => peer.nodeId),
  );
  return `${node.name} (${distinctId})`;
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

export type PermissionModeIconName =
  | "shield-off"
  | "shield-check"
  | "shield"
  | "pencil-line"
  | "lock-keyhole"
  | "list-checks"
  | "zap";

export interface PermissionModeMeta {
  readonly label: string;
  readonly description: string;
  readonly icon: PermissionModeIconName;
  readonly elevated: boolean;
}

function titleCaseMode(mode: string): string {
  return mode
    .split(/[-_]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");
}

/**
 * Resolves honest Russian display metadata for a permission mode purely from
 * its advertised value (never by branching on executor names).
 */
export function getPermissionModeMeta(mode: string): PermissionModeMeta {
  const trimmed = mode.trim();
  const lower = trimmed.toLowerCase();

  if (isElevatedPermissionMode(lower)) {
    return {
      label:
        lower === "never" ||
        lower === "full-access" ||
        lower === "danger-full-access"
          ? "Полный доступ"
          : titleCaseMode(trimmed),
      description:
        lower === "never"
          ? "Полный доступ без подтверждений и ограничений песочницы (never)."
          : `Полный доступ без ограничений песочницы (${trimmed}).`,
      icon: "shield-off",
      elevated: true,
    };
  }

  switch (lower) {
    case "on-request":
      return {
        label: "По запросу",
        description:
          "Запрашивает подтверждение перед действиями по политике среды (on-request).",
        icon: "shield-check",
        elevated: false,
      };
    case "untrusted":
      return {
        label: "С проверкой",
        description:
          "Запрашивает подтверждение для ненадёжных действий по правилам среды (untrusted).",
        icon: "shield",
        elevated: false,
      };
    case "workspace-write":
      return {
        label: "Запись в проект",
        description:
          "Изменение файлов в пределах выбранных каталогов (workspace-write).",
        icon: "pencil-line",
        elevated: false,
      };
    case "read-only":
    case "readonly":
      return {
        label: "Только чтение",
        description: "Чтение без изменения файлов проекта.",
        icon: "lock-keyhole",
        elevated: false,
      };
    case "default":
      return {
        label: "По умолчанию",
        description: "Стандартный режим доступа среды (default).",
        icon: "shield",
        elevated: false,
      };
    case "accept-edits":
      return {
        label: "Правки файлов",
        description:
          "Автоматическое принятие правок файлов по правилам среды (accept-edits).",
        icon: "pencil-line",
        elevated: false,
      };
    case "auto":
      return {
        label: "Авто",
        description: "Автоматический режим среды (auto).",
        icon: "zap",
        elevated: false,
      };
    case "plan":
      return {
        label: "План",
        description: "Режим планирования среды (plan).",
        icon: "list-checks",
        elevated: false,
      };
    default:
      return {
        label: titleCaseMode(trimmed),
        description: `Режим доступа среды (${trimmed}).`,
        icon: "shield",
        elevated: false,
      };
  }
}

/**
 * Human-readable display label for a permission mode identifier.
 */
export function formatPermissionModeLabel(mode: string): string {
  return getPermissionModeMeta(mode).label;
}

/**
 * Brief Russian description for a permission mode based on its advertised value
 * (no executor-name branching).
 */
export function describePermissionMode(mode: string): string {
  return getPermissionModeMeta(mode).description;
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
 * Extracts the trailing directory segment of a Unix project path for compact pills
 * without trimming spaces or altering case.
 */
export function projectBasename(path: string): string {
  if (path === "/") return "/";
  const idx = path.lastIndexOf("/");
  return idx >= 0 ? path.slice(idx + 1) || path : path;
}

/**
 * Formats a basename for compact display, making trailing spaces visible so
 * `/a ` cannot be confused with `/a`.
 */
export function formatProjectBasenameDisplay(path: string): string {
  const base = projectBasename(path);
  return base.replace(/\s+$/, (spaces) => "␣".repeat(spaces.length));
}

/**
 * Formats a compact project button label from the selected project paths.
 */
export function formatProjectsSummary(paths: readonly string[]): string {
  if (paths.length === 0) return "Выбрать проект";
  const first = formatProjectBasenameDisplay(paths[0]);
  if (paths.length === 1) return first;
  return `${first} +${paths.length - 1}`;
}

/**
 * Returns true when two or more paths share the same visually trimmed basename
 * and should highlight their full path for disambiguation.
 */
export function hasDuplicateProjectBasename(
  path: string,
  allPaths: readonly string[],
): boolean {
  const base = projectBasename(path).trim().toLowerCase();
  let count = 0;
  for (const candidate of allPaths) {
    if (projectBasename(candidate).trim().toLowerCase() === base) {
      count += 1;
      if (count > 1) return true;
    }
  }
  return false;
}
