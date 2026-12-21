import type { NodeInfo, ProjectRef, Schemas, SessionSummary } from "../gen/client.js";
import { scheduleCardText } from "./schedulePresentation.js";
import type { SnoozeEntry } from "../stores/snooze.svelte.js";
import { isArchivedGroupItem } from "./archivePolicy.js";
import type { DiffFile } from "./diffFiles.js";
import type { IconName } from "./icons.js";
import {
  isLocalNode as checkIsLocalNode,
  normalizeNodeColorId,
  resolveLocalNodeId,
  resolveNodeIcon,
  type NodeColorId,
  type NodeIconId,
} from "./nodeIcons.js";
import { searchSessionTurns, type SessionSearchArea } from "./sessionSearch.js";
import {
  findSettingsMatches,
  type SettingsSectionId,
} from "./settingsCatalog.js";
import {
  classifySessionTone,
  computeActivityBars,
  sessionAddressKey,
  type ActivityBarsView,
  type SessionTone,
} from "./sessionList.js";
import type { XRayTurn } from "./xray.js";

export interface HighlightSegment {
  readonly text: string;
  readonly match: boolean;
}

/**
 * Splits `text` into literal case-insensitive match segments for safe rendering
 * without HTML injection or regex metacharacter hazards.
 */
export function splitHighlightSegments(
  text: string,
  query: string,
): readonly HighlightSegment[] {
  const trimmed = query.trim();
  if (!trimmed || !text) {
    return [{ text, match: false }];
  }
  const needle = trimmed.toLowerCase();
  const hay = text.toLowerCase();
  const segments: HighlightSegment[] = [];
  let cursor = 0;

  while (cursor < text.length) {
    const found = hay.indexOf(needle, cursor);
    if (found < 0) {
      segments.push({ text: text.slice(cursor), match: false });
      break;
    }
    if (found > cursor) {
      segments.push({ text: text.slice(cursor, found), match: false });
    }
    const end = found + needle.length;
    segments.push({ text: text.slice(found, end), match: true });
    cursor = end;
  }

  return segments.length > 0 ? segments : [{ text, match: false }];
}

export interface PaletteActiveSessionContext {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly rootStreamId: string | null;
  readonly rootTurns: readonly XRayTurn[];
  readonly projects: readonly ProjectRef[];
  readonly diffFiles: readonly DiffFile[];
  readonly canLinkChangeRequest?: boolean;
}

export type PaletteSnoozeInfo =
  | { readonly mode: "forever" }
  | { readonly mode: "until"; readonly untilMs: number };

export interface SearchPaletteInput {
  readonly query: string;
  readonly nodeFilter: string;
  readonly nodes: readonly NodeInfo[];
  readonly localNodeId?: string | null;
  readonly sessionsByNode: Readonly<Record<string, readonly SessionSummary[]>>;
  readonly wsConnected: boolean;
  readonly nodeSummarySynced: Readonly<Record<string, boolean>>;
  readonly recentSessionKeys: readonly string[];
  readonly activeSession?: PaletteActiveSessionContext | null;
  readonly getSnooze?: (nodeId: string, sessionId: string) => SnoozeEntry | null;
  readonly serverHits?: readonly Schemas["SessionSearchHit"][];
  readonly serverSearchLoading?: boolean;
}

export interface PalettePhraseJump {
  readonly query: string;
  readonly matchKey: string;
  readonly includeTools: boolean;
  readonly snippet: string;
  readonly area: SessionSearchArea;
  readonly targetTurnId?: string | null;
  readonly targetSeq?: number | null;
}

export type PaletteItem =
  | {
      readonly id: string;
      readonly kind: "session";
      readonly nodeId: string;
      readonly sessionId: string;
      readonly title: string;
      readonly harness: string;
      readonly tone: SessionTone;
      readonly isLocalNode: boolean;
      readonly nodeIcon?: NodeIconId;
      readonly nodeColor?: NodeColorId | "";
      readonly nodeLabel: string;
      readonly projectLabel: string | null;
      readonly matchReason: string | null;
      readonly archived: boolean;
      readonly offline: boolean;
      readonly snooze?: PaletteSnoozeInfo | null;
      readonly waitLabel?: string;
      readonly disambiguator: string | null;
      readonly activityBars: ActivityBarsView;
      readonly phraseJump: PalettePhraseJump | null;
    }
  | {
      readonly id: string;
      readonly kind: "file";
      readonly nodeId: string;
      readonly sessionId: string;
      readonly projectName: string;
      readonly bindingId: string | null;
      readonly canonicalPath: string;
      readonly addedAt: string | null;
      readonly relativePath: string;
      readonly fullPath: string;
      readonly oldPath: string | null;
      readonly status: DiffFile["status"] | null;
    }
  | {
      readonly id: string;
      readonly kind: "command";
      readonly commandId: "check_updates" | "link_change_request";
      readonly icon: IconName;
      readonly label: string;
      readonly description: string;
    }
  | {
      readonly id: string;
      readonly kind: "setting";
      readonly sectionId: SettingsSectionId;
      readonly fieldId: string;
      readonly icon: IconName;
      readonly nodeIcon?: NodeIconId;
      readonly nodeColor?: NodeColorId | "";
      readonly nodeOffline?: boolean;
      readonly label: string;
      readonly description: string;
      readonly scopeLabel: string;
    };

export interface SearchPaletteResult {
  readonly items: readonly PaletteItem[];
  readonly offlineNodes: readonly NodeInfo[];
  readonly awaitingSyncNodes: readonly NodeInfo[];
  readonly activeNodeFilterName: string | null;
  readonly wsDisconnected?: boolean;
  readonly serverSearchLoading?: boolean;
  readonly scopeNotice: string;
  readonly isEmptyQuery: boolean;
}

const MAX_RECENT_SESSIONS = 10;
const MAX_SESSION_RESULTS = 24;
const MAX_FILE_RESULTS = 12;

function shortId(id: string): string {
  return id.length > 8 ? id.slice(-8) : id;
}

function projectDisplayName(path: string | undefined): string | null {
  if (!path) return null;
  const trimmed = path.replace(/\/+$/, "");
  const slash = trimmed.lastIndexOf("/");
  return slash >= 0 ? trimmed.slice(slash + 1) || trimmed : trimmed;
}

function countDuplicateNodeNames(nodes: readonly NodeInfo[]): Set<string> {
  const counts = new Map<string, number>();
  for (const node of nodes) {
    const key = node.name.trim().toLowerCase();
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  const dupes = new Set<string>();
  for (const [key, count] of counts) {
    if (count > 1) dupes.add(key);
  }
  return dupes;
}

/**
 * Builds the global Cmd/Ctrl+K palette result list strictly from currently
 * authorized in-memory data: session summaries (active + archived), loaded
 * messages/tool outputs of the active session, known diff paths for currently
 * attached projects, and real supported settings from SETTINGS_CATALOG.
 */
function resolveLocalJumpQuery(rawQuery: string, snippet: string): string {
  const trimmed = rawQuery.trim();
  if (!trimmed || !snippet) return trimmed;
  const snippetLower = snippet.toLowerCase();
  if (snippetLower.includes(trimmed.toLowerCase())) {
    return trimmed;
  }
  const tokens = trimmed
    .split(/\s+/)
    .map((tok) => tok.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, ""))
    .filter((tok) => tok.length >= 2)
    .sort((a, b) => b.length - a.length);
  for (const tok of tokens) {
    if (snippetLower.includes(tok.toLowerCase())) {
      return tok;
    }
  }
  return tokens[0] ?? trimmed;
}

export function buildSearchPaletteResults(
  input: SearchPaletteInput,
): SearchPaletteResult {
  const trimmed = input.query.trim();
  const needle = trimmed.toLowerCase();
  const isEmptyQuery = needle.length === 0;
  const nodeById = new Map<string, NodeInfo>();
  for (const node of input.nodes) {
    nodeById.set(node.nodeId, node);
  }
  const effectiveLocalNodeId = resolveLocalNodeId(input.nodes, input.localNodeId);
  const duplicateNodeNames = countDuplicateNodeNames(input.nodes);

  const offlineNodes = input.nodes.filter((n) => n.state === "offline");
  const awaitingSyncNodes = input.wsConnected
    ? input.nodes.filter(
        (n) => n.state === "online" && !input.nodeSummarySynced[n.nodeId],
      )
    : [];

  const activeFilterNode =
    input.nodeFilter !== "all" ? nodeById.get(input.nodeFilter) : undefined;
  const activeNodeFilterName = activeFilterNode
    ? duplicateNodeNames.has(activeFilterNode.name.trim().toLowerCase())
      ? `${activeFilterNode.name} (${shortId(activeFilterNode.nodeId)})`
      : activeFilterNode.name
    : null;

  // Gather candidate sessions (one row per (nodeId, sessionId)).
  const seenAddresses = new Set<string>();
  const allSessions: SessionSummary[] = [];
  for (const [nodeId, list] of Object.entries(input.sessionsByNode)) {
    if (input.nodeFilter !== "all" && nodeId !== input.nodeFilter) continue;
    for (const summary of list) {
      const addr = sessionAddressKey(summary.nodeId, summary.id);
      if (seenAddresses.has(addr)) continue;
      seenAddresses.add(addr);
      allSessions.push(summary);
    }
  }

  // Count duplicate titles to surface disambiguators when needed.
  const titleCounts = new Map<string, number>();
  for (const s of allSessions) {
    const t = (s.title?.trim() || s.id).toLowerCase();
    titleCounts.set(t, (titleCounts.get(t) ?? 0) + 1);
  }

  const recentRank = new Map<string, number>();
  input.recentSessionKeys.forEach((key, idx) => {
    if (!recentRank.has(key)) recentRank.set(key, idx);
  });

  // Pre-search open session turns if active session matches nodeFilter.
  let activeMessageMatch: {
    readonly matchKey: string;
    readonly includeTools: boolean;
    readonly snippet: string;
    readonly area: SessionSearchArea;
  } | null = null;
  if (
    !isEmptyQuery &&
    input.activeSession &&
    (input.nodeFilter === "all" || input.activeSession.nodeId === input.nodeFilter)
  ) {
    const messageMatches = searchSessionTurns(input.activeSession.rootTurns, trimmed, {
      includeTools: false,
    });
    if (messageMatches.length > 0) {
      const first = messageMatches[0]!;
      activeMessageMatch = {
        matchKey: first.key,
        includeTools: false,
        snippet: first.snippet,
        area: first.area,
      };
    } else {
      const toolMatches = searchSessionTurns(input.activeSession.rootTurns, trimmed, {
        includeTools: true,
      });
      if (toolMatches.length > 0) {
        const first = toolMatches[0]!;
        activeMessageMatch = {
          matchKey: first.key,
          includeTools: true,
          snippet: first.snippet,
          area: first.area,
        };
      }
    }
  }

  interface RankedSession {
    readonly tier: number;
    readonly recentOrder: number;
    readonly updatedAtMs: number;
    readonly item: Extract<PaletteItem, { kind: "session" }>;
  }

  const rankedSessions: RankedSession[] = [];
  const serverHitByAddr = new Map<string, Schemas["SessionSearchHit"]>();
  if (!isEmptyQuery && input.serverHits) {
    for (const hit of input.serverHits) {
      if (input.nodeFilter !== "all" && hit.nodeId !== input.nodeFilter) continue;
      const addr = sessionAddressKey(hit.nodeId, hit.sessionId);
      if (!serverHitByAddr.has(addr)) {
        serverHitByAddr.set(addr, hit);
      }
    }
  }
  const seenSessionAddrs = new Set<string>();

  for (const summary of allSessions) {
    const addr = sessionAddressKey(summary.nodeId, summary.id);
    const node = nodeById.get(summary.nodeId);
    const rawNodeName = node?.name ?? summary.nodeId;
    const nodeLabel = duplicateNodeNames.has(rawNodeName.trim().toLowerCase())
      ? `${rawNodeName} · ${shortId(summary.nodeId)}`
      : rawNodeName;
    const isLocalNode = checkIsLocalNode(node, effectiveLocalNodeId);
    const title = summary.title?.trim() || summary.id;
    const projectName = projectDisplayName(summary.firstProjectName);
    const extraProjects = Math.max(0, (summary.projectCount ?? 0) - 1);
    const projectLabel = projectName
      ? extraProjects > 0
        ? `${projectName} +${extraProjects}`
        : projectName
      : null;
    const archived = isArchivedGroupItem(summary);
    const scheduleLabel = !archived && summary.schedule ? scheduleCardText(summary.schedule) : undefined;
    const waitLabel = summary.schedule?.waiting ? scheduleLabel : undefined;
    const rawSnooze =
      !archived && input.getSnooze
        ? input.getSnooze(summary.nodeId, summary.id)
        : null;
    const snoozeInfo: PaletteSnoozeInfo | null = rawSnooze
      ? rawSnooze.kind === "forever"
        ? { mode: "forever" }
        : { mode: "until", untilMs: rawSnooze.untilMs }
      : null;
    const offline = !input.wsConnected || node?.state === "offline";
    const summarySynced = Boolean(input.nodeSummarySynced[summary.nodeId]);
    const stale = offline || !summarySynced;
    const tone = classifySessionTone(summary);
    const activityBars = computeActivityBars(summary, null, stale);
    const isActive = Boolean(
      input.activeSession &&
        input.activeSession.nodeId === summary.nodeId &&
        input.activeSession.sessionId === summary.id,
    );
    const duplicateTitle = (titleCounts.get(title.toLowerCase()) ?? 0) > 1;
    const disambiguator = duplicateTitle ? shortId(summary.id) : null;
    const updatedAtMs = Date.parse(summary.updatedAt) || 0;
    const recentOrder = recentRank.get(addr) ?? Number.MAX_SAFE_INTEGER;

    if (isEmptyQuery) {
      rankedSessions.push({
        tier: recentOrder < Number.MAX_SAFE_INTEGER ? 0 : 1,
        recentOrder,
        updatedAtMs,
        item: {
          id: `session:${addr}`,
          kind: "session",
          nodeId: summary.nodeId,
          sessionId: summary.id,
          title,
          harness: summary.harness,
          tone,
          isLocalNode,
          nodeIcon: node
            ? resolveNodeIcon(node, effectiveLocalNodeId)
            : isLocalNode
              ? "laptop"
              : "server",
          nodeColor: normalizeNodeColorId(node?.color),
          nodeLabel,
          projectLabel,
          matchReason: recentOrder < Number.MAX_SAFE_INTEGER ? "Недавняя" : null,
          archived,
          offline,
          snooze: snoozeInfo,
          waitLabel,
          disambiguator,
          activityBars,
          phraseJump: null,
        },
      });
      continue;
    }

    let tier = -1;
    let matchReason: string | null = null;
    let phraseJump: PalettePhraseJump | null = null;

    if (title.toLowerCase().includes(needle)) {
      tier = 0;
      matchReason = "Название";
    }
    if (isActive && activeMessageMatch) {
      phraseJump = {
        query: trimmed,
        matchKey: activeMessageMatch.matchKey,
        includeTools: activeMessageMatch.includeTools,
        snippet: activeMessageMatch.snippet,
        area: activeMessageMatch.area,
      };
      if (tier < 0) {
        tier = 1;
        matchReason = activeMessageMatch.includeTools
          ? `Вывод: ${activeMessageMatch.snippet}`
          : `Сообщение: ${activeMessageMatch.snippet}`;
      }
    }
    const serverHit = serverHitByAddr.get(addr);
    if (serverHit) {
      if (!phraseJump && serverHit.role !== "title" && serverHit.snippet) {
        phraseJump = {
          query: resolveLocalJumpQuery(trimmed, serverHit.snippet),
          matchKey: "",
          includeTools: false,
          snippet: serverHit.snippet,
          area: serverHit.role === "user" ? "user" : "assistant",
          targetTurnId: serverHit.turnId || null,
          targetSeq: serverHit.seq || null,
        };
      }
      if (tier < 0) {
        tier = serverHit.role === "title" ? 0 : 1;
        matchReason =
          serverHit.role === "title"
            ? "Название"
            : `Сообщение: ${serverHit.snippet}`;
      }
    }
    if (tier < 0 && scheduleLabel?.toLowerCase().includes(needle)) {
      tier = 2;
      matchReason = scheduleLabel;
    }
    if (tier < 0 && summary.firstProjectName?.toLowerCase().includes(needle)) {
      tier = 2;
      matchReason = `Проект: ${projectName ?? summary.firstProjectName}`;
    }
    if (
      tier < 0 &&
      isActive &&
      input.activeSession?.projects.some(
        (p) =>
          p.name.toLowerCase().includes(needle) ||
          p.canonicalPath.toLowerCase().includes(needle),
      )
    ) {
      tier = 2;
      matchReason = "Подключённый проект";
    }
    if (tier < 0 && summary.result?.text?.toLowerCase().includes(needle)) {
      tier = 2;
      matchReason = "Итог задачи";
    }
    if (
      tier < 0 &&
      (summary.id.toLowerCase().includes(needle) ||
        summary.harness.toLowerCase().includes(needle) ||
        rawNodeName.toLowerCase().includes(needle))
    ) {
      tier = 3;
      matchReason = summary.id.toLowerCase().includes(needle)
        ? `ID: ${shortId(summary.id)}`
        : rawNodeName.toLowerCase().includes(needle)
          ? `Узел: ${rawNodeName}`
          : `Среда: ${summary.harness}`;
    }

    if (tier >= 0) {
      seenSessionAddrs.add(addr);
      rankedSessions.push({
        tier,
        recentOrder,
        updatedAtMs,
        item: {
          id: `session:${addr}`,
          kind: "session",
          nodeId: summary.nodeId,
          sessionId: summary.id,
          title,
          harness: summary.harness,
          tone,
          isLocalNode,
          nodeIcon: node
            ? resolveNodeIcon(node, effectiveLocalNodeId)
            : isLocalNode
              ? "laptop"
              : "server",
          nodeColor: normalizeNodeColorId(node?.color),
          nodeLabel,
          projectLabel,
          matchReason,
          archived,
          offline,
          snooze: snoozeInfo,
          waitLabel,
          disambiguator,
          activityBars,
          phraseJump,
        },
      });
    }
  }

  // Include server FTS5 hits for sessions not yet present in loaded shell summaries.
  if (!isEmptyQuery && serverHitByAddr.size > 0) {
    for (const [addr, hit] of serverHitByAddr) {
      if (seenSessionAddrs.has(addr)) continue;
      const node = nodeById.get(hit.nodeId);
      const rawNodeName = node?.name ?? hit.nodeId;
      const nodeLabel = duplicateNodeNames.has(rawNodeName.trim().toLowerCase())
        ? `${rawNodeName} · ${shortId(hit.nodeId)}`
        : rawNodeName;
      const isLocalNode = checkIsLocalNode(node, effectiveLocalNodeId);
      const title = hit.title?.trim() || hit.sessionId;
      const updatedAtMs = Date.parse(hit.updatedAt) || 0;
      const phraseJump: PalettePhraseJump | null =
        hit.role !== "title" && hit.snippet
          ? {
              query: resolveLocalJumpQuery(trimmed, hit.snippet),
              matchKey: "",
              includeTools: false,
              snippet: hit.snippet,
              area: hit.role === "user" ? "user" : "assistant",
              targetTurnId: hit.turnId || null,
              targetSeq: hit.seq || null,
            }
          : null;
      rankedSessions.push({
        tier: hit.role === "title" ? 0 : 1,
        recentOrder: recentRank.get(addr) ?? Number.MAX_SAFE_INTEGER,
        updatedAtMs,
        item: {
          id: `session:${addr}`,
          kind: "session",
          nodeId: hit.nodeId,
          sessionId: hit.sessionId,
          title,
          harness: hit.harness,
          tone: "calm",
          isLocalNode,
          nodeIcon: node
            ? resolveNodeIcon(node, effectiveLocalNodeId)
            : isLocalNode
              ? "laptop"
              : "server",
          nodeColor: normalizeNodeColorId(node?.color),
          nodeLabel,
          projectLabel: null,
          matchReason:
            hit.role === "title" ? "Название" : `Сообщение: ${hit.snippet}`,
          archived: hit.archived,
          offline: !input.wsConnected || node?.state === "offline",
          snooze: null,
          disambiguator: null,
          activityBars: { kind: "none" },
          phraseJump,
        },
      });
    }
  }

  rankedSessions.sort((a, b) => {
    if (a.tier !== b.tier) return a.tier - b.tier;
    if (a.recentOrder !== b.recentOrder) return a.recentOrder - b.recentOrder;
    return b.updatedAtMs - a.updatedAtMs;
  });

  const sessionLimit = isEmptyQuery ? MAX_RECENT_SESSIONS : MAX_SESSION_RESULTS;
  const items: PaletteItem[] = rankedSessions
    .slice(0, sessionLimit)
    .map((entry) => entry.item);

  // Known diff/project file paths for the active session (strictly attached projects only).
  if (
    !isEmptyQuery &&
    input.activeSession &&
    (input.nodeFilter === "all" || input.activeSession.nodeId === input.nodeFilter)
  ) {
    const projectByName = new Map<string, ProjectRef>();
    for (const proj of input.activeSession.projects) {
      projectByName.set(proj.name, proj);
    }
    const seenFiles = new Set<string>();
    let addedFiles = 0;
    for (const file of input.activeSession.diffFiles) {
      if (addedFiles >= MAX_FILE_RESULTS) break;
      if (file.status === "deleted") continue;
      const proj = projectByName.get(file.projectName);
      if (!proj) continue;
      const matches =
        file.path.toLowerCase().includes(needle) ||
        (file.oldPath?.toLowerCase().includes(needle) ?? false) ||
        file.projectName.toLowerCase().includes(needle);
      if (!matches) continue;
      const cleanRoot = proj.canonicalPath.replace(/\/+$/, "");
      const fullPath = `${cleanRoot}/${file.path}`;
      const dedupeKey = `${proj.bindingId ?? cleanRoot}\u0000${file.path}`;
      if (seenFiles.has(dedupeKey)) continue;
      seenFiles.add(dedupeKey);
      items.push({
        id: `file:${dedupeKey}`,
        kind: "file",
        nodeId: input.activeSession.nodeId,
        sessionId: input.activeSession.sessionId,
        projectName: proj.name,
        bindingId: proj.bindingId ?? null,
        canonicalPath: cleanRoot,
        addedAt: proj.addedAt ?? null,
        relativePath: file.path,
        fullPath,
        oldPath: file.oldPath ?? null,
        status: file.status,
      });
      addedFiles += 1;
    }
  }

  // Global commands appear after sessions/files and before settings so typing
  // an explicit action query (e.g. "обновления", "связать", "pr", "update") ranks it clearly.
  const PALETTE_COMMANDS: {
    readonly commandId: "check_updates" | "link_change_request";
    readonly icon: IconName;
    readonly label: string;
    readonly description: string;
    readonly keywords: readonly string[];
  }[] = [];

  if (input.activeSession?.canLinkChangeRequest) {
    PALETTE_COMMANDS.push({
      commandId: "link_change_request",
      icon: "git-pull-request",
      label: "Связать PR или MR с сессией",
      description: "Добавить ссылку на GitHub PR или GitLab MR для открытой сессии",
      keywords: [
        "pr",
        "mr",
        "crq",
        "pull",
        "merge",
        "request",
        "github",
        "gitlab",
        "связать",
        "ссылка",
        "запрос",
        "изменений",
        "link",
      ],
    });
  }

  PALETTE_COMMANDS.push({
    commandId: "check_updates",
    icon: "refresh-cw",
    label: "Проверить обновления",
    description: "Проверить наличие новых версий Завода на всех узлах",
    keywords: [
      "обновления",
      "обновление",
      "обновить",
      "проверить",
      "версия",
      "релиз",
      "update",
      "updates",
      "check",
      "upgrade",
      "edge",
      "stable",
    ],
  });

  for (const cmd of PALETTE_COMMANDS) {
    const haystack = [cmd.label, cmd.description, ...cmd.keywords]
      .join(" ")
      .toLowerCase();
    if (!isEmptyQuery && !haystack.includes(needle)) continue;
    items.push({
      id: `command:${cmd.commandId}`,
      kind: "command",
      commandId: cmd.commandId,
      icon: cmd.icon,
      label: cmd.label,
      description: cmd.description,
    });
  }

  // Settings catalog entries always appear below sessions, files, and commands.
  const hasNodes = input.nodes.length > 0;
  const settingMatches = findSettingsMatches(trimmed, Boolean(input.activeSession));
  for (const field of settingMatches) {
    if (hasNodes && field.id === "nodes.connections") continue;
    items.push({
      id: `setting:${field.id}`,
      kind: "setting",
      sectionId: field.sectionId,
      fieldId: field.id,
      icon: field.icon,
      label: field.label,
      description: field.description,
      scopeLabel: field.scopeLabel,
    });
  }

  if (hasNodes) {
    for (const node of input.nodes) {
      const nodeLabel = duplicateNodeNames.has(node.name.trim().toLowerCase())
        ? `${node.name} (${shortId(node.nodeId)})`
        : node.name;
      const label = `Подключение · ${nodeLabel}`;
      const haystack = [
        label,
        node.nodeId,
        node.role,
        "подключение подключения узлы узел машины peers nodes",
      ]
        .join(" ")
        .toLowerCase();
      if (!isEmptyQuery && !haystack.includes(needle)) continue;
      items.push({
        id: `setting:node:${node.nodeId}`,
        kind: "setting",
        sectionId: "nodes",
        fieldId: `node:${node.nodeId}`,
        icon: checkIsLocalNode(node, effectiveLocalNodeId) ? "laptop" : "server",
        nodeIcon: resolveNodeIcon(node, effectiveLocalNodeId),
        nodeColor: normalizeNodeColorId(node.color),
        nodeOffline: node.state !== "online",
        label,
        description: node.state === "online" ? "Узел в сети" : "Узел недоступен",
        scopeLabel: "Узел",
      });
    }
  }

  const hasServerSearchNode = input.nodes.some(
    (n) =>
      n.state === "online" &&
      n.supportsServerSearch === true &&
      (input.nodeFilter === "all" || n.nodeId === input.nodeFilter),
  );
  const scopeParts: string[] = [
    hasServerSearchNode
      ? input.serverSearchLoading
        ? "Поиск по сообщениям всех сессий (FTS5)…"
        : "Охват: полнотекстовый поиск (FTS5) по сообщениям и заголовкам (включая архив), файлы и настройки."
      : "Охват: загруженные сводки (включая архив), открытая история, известные пути изменений и настройки.",
  ];
  if (!input.wsConnected) {
    scopeParts.push("Нет связи с сервером — показаны локально известные данные.");
  } else if (offlineNodes.length > 0) {
    scopeParts.push(`Недоступно узлов: ${offlineNodes.length}.`);
  } else if (awaitingSyncNodes.length > 0) {
    scopeParts.push(`Ожидают сверки узлов: ${awaitingSyncNodes.length}.`);
  }

  return {
    items,
    offlineNodes,
    awaitingSyncNodes,
    activeNodeFilterName,
    wsDisconnected: !input.wsConnected,
    serverSearchLoading: Boolean(input.serverSearchLoading),
    scopeNotice: scopeParts.join(" "),
    isEmptyQuery,
  };
}
