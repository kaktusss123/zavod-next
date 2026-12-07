import type { NodeInfo } from "../gen/client.js";

/**
 * Returns true only when the REST node catalog has been loaded with a confirmed
 * localNodeId and its corresponding node record is present.
 */
export function hasConfirmedNodeCatalog(
  nodes: readonly NodeInfo[],
  localNodeId: string | null,
): boolean {
  return Boolean(localNodeId && nodes.some((n) => n.nodeId === localNodeId));
}

/**
 * Picks an initial target node ID only when no node has been selected yet and
 * the REST node catalog is confirmed. Never picks from a partial WS-only
 * catalog and never switches away from an existing user selection or attempt.
 */
export function pickInitialDraftNodeId(
  nodes: readonly NodeInfo[],
  localNodeId: string | null,
): string | null {
  if (!hasConfirmedNodeCatalog(nodes, localNodeId)) return null;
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
