import type { NodeCursor, NodeInfo } from "../gen/client.js";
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
