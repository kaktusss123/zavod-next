import type { NodeInfo } from "../../gen/client.js";
import {
  isLocalNode,
  nodeColorCssVar,
  normalizeNodeColorId,
  resolveLocalNodeId,
  resolveNodeIcon,
  type NodeColorId,
  type NodeIconId,
} from "../../lib/nodeIcons.js";
import {
  getPermissionModeKind,
  pickDefaultPermissionMode,
  type PermissionModeKind,
  type PermissionModeKindsMap,
} from "../../lib/permissionModes.js";
import type { SettingsPageId, SettingsSectionId } from "../../lib/settingsCatalog.js";
import type {
  NodeRemoteSettingsCacheEntry,
  ResolvedSettingsTarget,
  SettingsRoute,
} from "./types.js";

export interface ResolveSettingsEntryInput {
  readonly sectionId?: SettingsSectionId | null;
  readonly fieldId?: string | null;
  readonly jiraLoginNodeId?: string | null;
  readonly explicitNodeId?: string | null;
  readonly nodes: readonly NodeInfo[];
  readonly activeNodeId?: string | null;
  readonly localNodeId?: string | null;
  readonly hasOpenUpdatesHandler?: boolean;
}

export function orderSettingsNodes(
  nodes: readonly NodeInfo[],
  localNodeId: string | null | undefined,
  getNodeDisplayName: (node: NodeInfo) => string,
): readonly NodeInfo[] {
  const effectiveLocal = resolveLocalNodeId(nodes, localNodeId);
  return [...nodes].sort((a, b) => {
    const al = isLocalNode(a, effectiveLocal);
    const bl = isLocalNode(b, effectiveLocal);
    if (al !== bl) return al ? -1 : 1;
    const ao = a.state === "online";
    const bo = b.state === "online";
    if (ao !== bo) return ao ? -1 : 1;
    return getNodeDisplayName(a).localeCompare(getNodeDisplayName(b), "ru");
  });
}

export function resolveDefaultScopeNodeId(
  nodes: readonly NodeInfo[],
  activeNodeId?: string | null,
  localNodeId?: string | null,
): string | null {
  if (activeNodeId && nodes.some((n) => n.nodeId === activeNodeId)) {
    return activeNodeId;
  }
  const effectiveLocal = resolveLocalNodeId(nodes, localNodeId);
  if (effectiveLocal && nodes.some((n) => n.nodeId === effectiveLocal)) {
    return effectiveLocal;
  }
  return nodes[0]?.nodeId ?? null;
}

const AGENTS_FIELDS = new Set<string>([
  "harnessDefaultModes",
  "permissionRules",
  "nodes.harnessLaunch",
  "nodes.shareCodexAppServer",
  "nodes.newSessionDefaults",
  "nodes.autoRename",
  "nodes.triggerModel",
  "nodes.mcp",
]);

const WORKSPACE_FIELDS = new Set<string>([
  "nodes.projectRoots",
  "nodes.cloneTargetDir",
  "nodes.gitDefaults",
]);

const INTEGRATIONS_FIELDS = new Set<string>([
  "nodes.atlassian",
  "nodes.forgeIntegrations",
]);

const NODE_DETAIL_FIELDS = new Set<string>([
  "nodes.identity",
  "nodes.updates",
  "nodes.runtime",
]);

const DISPLAY_FIELDS = new Set<string>([
  "readingFont",
  "readingFontSize",
  "feedColumnWidth",
  "actionGroupDefault",
  "visualizationMode",
  "messageTimeFormat",
  "showQuotaRings",
  "showCardPreview",
  "showCardStatusAge",
]);

const DELIVERY_FIELDS = new Set<string>([
  "busySubmitMode",
  "submitShortcut",
  "archiveAutoAdvance",
  "inboxAdvanceScope",
  "imageOptimizePreset",
]);

const NOTIFICATIONS_FIELDS = new Set<string>([
  "notificationsEnabled",
  "notificationScope",
  "notificationEvents",
  "notificationsSound",
  "snoozeMorningHour",
  "snoozeEveningHour",
]);

/**
 * Pure entry/deep-link resolver for SettingsModal.
 * Maps both the 8-page routes and legacy section/field deep links
 * (`session`, `updates`, `peers`, `nodes` + `nodes.atlassian`, `node:<id>`).
 */
export function resolveSettingsEntry(
  input: ResolveSettingsEntryInput,
): ResolvedSettingsTarget {
  const {
    sectionId,
    fieldId = null,
    jiraLoginNodeId = null,
    explicitNodeId = null,
    nodes,
    activeNodeId = null,
    localNodeId = null,
    hasOpenUpdatesHandler = false,
  } = input;

  const fallbackScope = resolveDefaultScopeNodeId(nodes, activeNodeId, localNodeId);
  const explicitValid =
    explicitNodeId && nodes.some((n) => n.nodeId === explicitNodeId)
      ? explicitNodeId
      : null;
  const scopeNodeId = explicitValid ?? fallbackScope;
  const singleNodeId = nodes.length === 1 ? (nodes[0]?.nodeId ?? null) : null;

  if (jiraLoginNodeId) {
    return {
      kind: "route",
      route: { page: "integrations", nodeId: jiraLoginNodeId },
      scopeNodeId: nodes.some((n) => n.nodeId === jiraLoginNodeId)
        ? jiraLoginNodeId
        : scopeNodeId,
      highlightField: "nodes.atlassian",
    };
  }

  if (sectionId === "updates") {
    if (hasOpenUpdatesHandler) {
      return { kind: "open_updates" };
    }
    return {
      kind: "route",
      route: { page: "nodes", detailNodeId: singleNodeId },
      scopeNodeId,
      highlightField: null,
    };
  }

  if (fieldId?.startsWith("node:")) {
    const targetNodeId = fieldId.slice(5);
    if (nodes.some((n) => n.nodeId === targetNodeId)) {
      return {
        kind: "route",
        route: { page: "nodes", detailNodeId: targetNodeId },
        scopeNodeId: targetNodeId,
        highlightField: null,
      };
    }
    return {
      kind: "route",
      route: { page: "nodes", detailNodeId: singleNodeId },
      scopeNodeId,
      highlightField: null,
    };
  }

  if (fieldId) {
    if (INTEGRATIONS_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "integrations", nodeId: scopeNodeId },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (WORKSPACE_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "workspace", nodeId: scopeNodeId },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (AGENTS_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "agents", nodeId: scopeNodeId },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (fieldId === "nodes.devices") {
      return {
        kind: "route",
        route: { page: "devices", nodeId: scopeNodeId },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (NODE_DETAIL_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "nodes", detailNodeId: scopeNodeId },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (fieldId === "nodes.connections") {
      return {
        kind: "route",
        route: { page: "nodes", detailNodeId: singleNodeId },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (DISPLAY_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "display" },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (DELIVERY_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "delivery" },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
    if (NOTIFICATIONS_FIELDS.has(fieldId)) {
      return {
        kind: "route",
        route: { page: "notifications" },
        scopeNodeId,
        highlightField: fieldId,
      };
    }
  }

  if (sectionId === "delivery") {
    return {
      kind: "route",
      route: { page: "delivery" },
      scopeNodeId,
      highlightField: fieldId,
    };
  }
  if (sectionId === "notifications") {
    return {
      kind: "route",
      route: { page: "notifications" },
      scopeNodeId,
      highlightField: fieldId,
    };
  }
  if (sectionId === "display") {
    return {
      kind: "route",
      route: { page: "display" },
      scopeNodeId,
      highlightField: fieldId,
    };
  }
  if (sectionId === "workspace") {
    return {
      kind: "route",
      route: { page: "workspace", nodeId: scopeNodeId },
      scopeNodeId,
      highlightField: fieldId,
    };
  }
  if (sectionId === "integrations") {
    return {
      kind: "route",
      route: { page: "integrations", nodeId: scopeNodeId },
      scopeNodeId,
      highlightField: fieldId,
    };
  }
  if (sectionId === "devices") {
    return {
      kind: "route",
      route: { page: "devices", nodeId: scopeNodeId },
      scopeNodeId,
      highlightField: fieldId,
    };
  }
  if (sectionId === "nodes" || sectionId === "peers") {
    return {
      kind: "route",
      route: { page: "nodes", detailNodeId: singleNodeId },
      scopeNodeId,
      highlightField: fieldId,
    };
  }

  // Default route (omitted sectionId, "agents", or legacy "session"): Агенты on active/local node.
  return {
    kind: "route",
    route: { page: "agents", nodeId: scopeNodeId },
    scopeNodeId,
    highlightField: fieldId,
  };
}

export function switchSettingsPage(
  targetPage: SettingsPageId,
  scopeNodeId: string | null,
  nodes: readonly NodeInfo[],
): SettingsRoute {
  const effectiveNodeId =
    scopeNodeId && nodes.some((n) => n.nodeId === scopeNodeId)
      ? scopeNodeId
      : (nodes[0]?.nodeId ?? null);
  if (targetPage === "display") return { page: "display" };
  if (targetPage === "delivery") return { page: "delivery" };
  if (targetPage === "notifications") return { page: "notifications" };
  if (targetPage === "nodes") {
    return {
      page: "nodes",
      detailNodeId: nodes.length === 1 ? (nodes[0]?.nodeId ?? null) : null,
    };
  }
  return { page: targetPage, nodeId: effectiveNodeId };
}

export function switchScopeNode(
  route: SettingsRoute,
  nextNodeId: string,
): SettingsRoute {
  if (
    route.page === "agents" ||
    route.page === "workspace" ||
    route.page === "integrations" ||
    route.page === "devices"
  ) {
    return { page: route.page, nodeId: nextNodeId };
  }
  return route;
}

export interface DenyOnlyModeInfo {
  readonly denyOnly: boolean;
  readonly kind: PermissionModeKind | null;
  readonly note: string | null;
}

/**
 * Modes without confirmation prompts only enforce deny rules; allow/ask lists
 * are hidden in the UI without deleting persisted rules.
 */
export function getDenyOnlyModeInfo(
  mode: string | null | undefined,
  kinds?: PermissionModeKindsMap,
): DenyOnlyModeInfo {
  const kind = getPermissionModeKind(kinds, mode);
  if (kind === "unrestricted") {
    return {
      denyOnly: true,
      kind,
      note: "Режим без подтверждений: используются только запреты.",
    };
  }
  if (kind === "zavod_auto_approve") {
    return {
      denyOnly: true,
      kind,
      note: "Завод сам разрешает всё, что агент спрашивает: используются только запреты.",
    };
  }
  return { denyOnly: false, kind, note: null };
}

/**
 * Counts harnesses (excluding `pi`, which has no permission controls) whose
 * active default permission mode on any node skips confirmations
 * (`unrestricted` or `zavod_auto_approve`).
 */
export function countElevatedHarnesses(
  nodes: readonly NodeInfo[],
  localNodeId: string | null | undefined,
  localModes: Readonly<Record<string, string>>,
  remoteCache: Readonly<Record<string, NodeRemoteSettingsCacheEntry>>,
): number {
  const effectiveLocal = resolveLocalNodeId(nodes, localNodeId);
  let count = 0;
  for (const node of nodes) {
    const isLoc = isLocalNode(node, effectiveLocal);
    const modes = isLoc
      ? localModes
      : (remoteCache[node.nodeId]?.state?.settings.harnessDefaultModes ?? {});
    for (const cap of node.capabilities ?? []) {
      const harness = cap.harness.toLowerCase();
      if (harness === "pi") continue;
      if (!cap.permissionModes || cap.permissionModes.length === 0) continue;
      const defaultPick = pickDefaultPermissionMode(cap, undefined);
      const effectiveMode = modes[harness] ?? defaultPick?.mode ?? cap.permissionModes[0];
      if (getDenyOnlyModeInfo(effectiveMode, cap.permissionModeKinds).denyOnly) {
        count += 1;
      }
    }
  }
  return count;
}

export function findDuplicateNodeIdentities(
  nodeId: string,
  resolvedIcon: NodeIconId,
  color: NodeColorId | "",
  allNodes: readonly NodeInfo[],
  localNodeId: string | null | undefined,
): readonly NodeInfo[] {
  const effectiveLocal = resolveLocalNodeId(allNodes, localNodeId);
  const normalizedColor = normalizeNodeColorId(color);
  return allNodes.filter((other) => {
    if (other.nodeId === nodeId) return false;
    const otherIcon = resolveNodeIcon(other, effectiveLocal);
    const otherColor = normalizeNodeColorId(other.color);
    return otherIcon === resolvedIcon && otherColor === normalizedColor;
  });
}

/**
 * Inline style for a colored NodeIcon badge/tile using palette CSS tokens.
 * Returns undefined for the neutral palette entry so the element keeps surface defaults.
 */
export function nodeTileStyle(color: string | null | undefined): string | undefined {
  const cssVar = nodeColorCssVar(normalizeNodeColorId(color));
  if (!cssVar) return undefined;
  return `background-color: color-mix(in oklab, ${cssVar} 16%, transparent); box-shadow: inset 0 0 0 1px color-mix(in oklab, ${cssVar} 36%, transparent);`;
}

export function getActiveRouteNodeId(
  route: SettingsRoute,
  orderedNodes: readonly NodeInfo[],
): string | null {
  if (
    route.page === "agents" ||
    route.page === "workspace" ||
    route.page === "integrations" ||
    route.page === "devices"
  ) {
    return route.nodeId;
  }
  if (route.page === "nodes") {
    return orderedNodes.length === 1
      ? (orderedNodes[0]?.nodeId ?? null)
      : route.detailNodeId;
  }
  return null;
}

export function formatSettingsBreadcrumb(
  route: SettingsRoute,
  nodeCount: number,
  currentNodeName: string,
): string {
  if (route.page === "agents") {
    return currentNodeName ? `Агенты / ${currentNodeName}` : "Агенты";
  }
  if (route.page === "workspace") {
    return currentNodeName ? `Проекты и Git / ${currentNodeName}` : "Проекты и Git";
  }
  if (route.page === "integrations") {
    return currentNodeName ? `Интеграции / ${currentNodeName}` : "Интеграции";
  }
  if (route.page === "devices") {
    return currentNodeName ? `Вход с устройств / ${currentNodeName}` : "Вход с устройств";
  }
  if (route.page === "nodes") {
    if (nodeCount === 1) return currentNodeName || "Узел";
    return currentNodeName ? `Узлы / ${currentNodeName}` : "Узлы";
  }
  if (route.page === "display") return "Лента и чтение";
  if (route.page === "notifications") return "Уведомления и таймеры";
  return "Ввод и вложения";
}
