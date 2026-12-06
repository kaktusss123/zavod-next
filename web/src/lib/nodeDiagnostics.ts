import type { NodeCursor, NodeInfo } from "../gen/client.js";
import type { WSConnectionStatus } from "../stores/ws.svelte.js";
import { formatSyncAge } from "./sessionList.js";

function resolveNodeEpoch(
  node: NodeInfo,
  cursor: NodeCursor | undefined,
): string | null {
  const raw = node.nodeEpoch ?? cursor?.nodeEpoch;
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  return trimmed.length > 0 ? trimmed : null;
}

function resolveNodeSeq(cursor: NodeCursor | undefined): number | null {
  if (!cursor || typeof cursor.seq !== "number" || !Number.isFinite(cursor.seq)) {
    return null;
  }
  return cursor.seq;
}

function isLocalNode(node: NodeInfo, localNodeId: string | null): boolean {
  return node.nodeId === localNodeId || node.role === "local";
}

/**
 * Formats honest diagnostic metadata for a single node without fabricating
 * missing `nodeEpoch` or `seq` values.
 */
export function formatNodeDiagnosticDetail(
  node: NodeInfo,
  cursor: NodeCursor | undefined,
  localNodeId: string | null,
): string {
  const nameLabel = isLocalNode(node, localNodeId)
    ? `${node.name} (локальный)`
    : node.name;
  const parts: string[] = [
    nameLabel,
    node.state === "online" ? "в сети" : "нет связи",
  ];
  const epoch = resolveNodeEpoch(node, cursor);
  if (epoch !== null) {
    parts.push(`nodeEpoch: ${epoch}`);
  }
  const seq = resolveNodeSeq(cursor);
  if (seq !== null) {
    parts.push(`seq: ${seq}`);
  }
  return parts.join(" · ");
}

/**
 * Formats per-node tooltip detail inside the node switcher where the tooltip
 * title already displays the node name.
 */
export function formatNodeOptionDetail(
  node: NodeInfo,
  cursor: NodeCursor | undefined,
  localNodeId: string | null,
): string {
  const parts: string[] = [];
  if (isLocalNode(node, localNodeId)) {
    parts.push("локальный");
  }
  parts.push(node.state === "online" ? "в сети" : "нет связи");
  const epoch = resolveNodeEpoch(node, cursor);
  if (epoch !== null) {
    parts.push(`nodeEpoch: ${epoch}`);
  }
  const seq = resolveNodeSeq(cursor);
  if (seq !== null) {
    parts.push(`seq: ${seq}`);
  }
  return parts.join(" · ");
}

/**
 * Formats the connection + per-node diagnostic tooltip detail for the sidebar
 * Nodes footer so keyboard users can inspect connection status and each node's
 * full `nodeEpoch` and `seq` without adding a permanent extra row.
 */
export function formatNodesConnectionDetail(params: {
  readonly wsStatus: WSConnectionStatus;
  readonly nodes: readonly NodeInfo[];
  readonly localNodeId: string | null;
  readonly shellCursor: Readonly<Record<string, NodeCursor>>;
  readonly offlineNodeCount: number;
}): string {
  const { wsStatus, nodes, localNodeId, shellCursor, offlineNodeCount } = params;
  const headerParts = [`WebSocket: ${wsStatus}`];
  if (nodes.length > 0) {
    headerParts.push(`Узлов: ${nodes.length}`);
  }
  if (offlineNodeCount > 0) {
    headerParts.push(`Без связи: ${offlineNodeCount}`);
  }
  const lines = [headerParts.join(" · ")];
  for (const node of nodes) {
    lines.push(
      formatNodeDiagnosticDetail(node, shellCursor[node.nodeId], localNodeId),
    );
  }
  return lines.join("\n");
}

/**
 * Formats a concise multi-line breakdown of offline nodes for the collapsed
 * offline summary banner tooltip.
 */
export function formatOfflineSummaryDetail(
  offlineNodes: readonly NodeInfo[],
  nodeLastSyncedAt: Readonly<Record<string, number>>,
  nowMs: number,
): string {
  return offlineNodes
    .map((node) => {
      const syncAge = formatSyncAge(nodeLastSyncedAt[node.nodeId], nowMs);
      return syncAge
        ? `${node.name} · нет связи · сверка ${syncAge}`
        : `${node.name} · нет связи`;
    })
    .join("\n");
}
