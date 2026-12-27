import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type {
  Capabilities,
  NodeCursor,
  NodeInfo,
  SessionSummary,
  WSClientFrame,
  WSServerFrame,
} from "../gen/client.js";
import { ApiError, type ZavodApi } from "../lib/api.js";
import { isLocalNode } from "../lib/nodeIcons.js";
import { findRemovedSessionIds } from "../lib/removedSessions.js";

const PEER_STATUS_QUIET_MS = 16;
const PEER_STATUS_MAX_WAIT_MS = 125;

export interface ShellTransport {
  send(frame: WSClientFrame): boolean;
}

export type SessionsRemovedHandler = (
  nodeId: string,
  removedIds: readonly string[],
) => void;

function compareSessions(a: SessionSummary, b: SessionSummary): number {
  const tDiff = Date.parse(b.updatedAt) - Date.parse(a.updatedAt);
  return tDiff || a.id.localeCompare(b.id);
}

function applySessionDelta(
  current: readonly SessionSummary[],
  upserts: readonly SessionSummary[],
  removedIds: readonly string[],
): { items: SessionSummary[]; removed: readonly string[] } {
  // The common single-session update leaves every other pair in sorted order.
  if (upserts.length === 1 && removedIds.length === 0) {
    const item = upserts[0];
    const next = current.filter((entry) => entry.id !== item.id);
    let low = 0;
    let high = next.length;
    while (low < high) {
      const mid = Math.floor((low + high) / 2);
      if (compareSessions(next[mid], item) < 0) low = mid + 1;
      else high = mid;
    }
    next.splice(low, 0, item);
    return { items: next, removed: [] };
  }

  const byId: Record<string, SessionSummary> = Object.create(null);
  for (const item of current) byId[item.id] = item;
  for (const id of removedIds) delete byId[id];
  for (const item of upserts) byId[item.id] = item;
  return {
    items: Object.values(byId).sort(compareSessions),
    removed: removedIds.filter((id) => !(id in byId)),
  };
}

/**
 * Per-node shell store (`nodes`, `sessionsByNode`, independent `shellCursor[nodeId]`).
 * Strictly isolated from `SessionStore`: shell frames never touch any session cursor,
 * and a `shell.snapshot` for one node never mutates another node's slice.
 */
export class ShellStore {
  localNodeId = $state<string | null>(null);
  nodes = $state<Record<string, NodeInfo>>({});
  // Frames replace whole summaries. Publish a new record without proxying every field.
  sessionsByNode = $state.raw<Record<string, SessionSummary[]>>({});
  shellCursor = $state<Record<string, NodeCursor>>({});
  nodeSnapshotSeq = $state<Record<string, number>>({});
  nodeLastSyncedAt = $state<Record<string, number>>({});
  nodeSummarySynced = $state<Record<string, boolean>>({});
  loadingNodes = $state(false);
  authRequired = $state(false);
  error = $state<string | null>(null);

  private readonly transport: ShellTransport;
  private readonly api?: ZavodApi;
  private readonly onSessionsRemoved?: SessionsRemovedHandler;
  private readonly onNodesLoaded?: () => void;
  private catalogRequest = 0;
  private appliedCatalogRequest = 0;
  private catalogTimer: ReturnType<typeof setTimeout> | null = null;
  private catalogDeadline = 0;
  private liveRevision = 0;
  private nextSnapshotSeq = 0;
  private readonly nodeRevisions = new SvelteMap<string, number>();
  private readonly capabilitiesRevisions = new SvelteMap<string, number>();
  private readonly catalogNodes = new SvelteSet<string>();

  constructor(
    transport: ShellTransport,
    api?: ZavodApi,
    onSessionsRemoved?: SessionsRemovedHandler,
    onNodesLoaded?: () => void,
  ) {
    this.transport = transport;
    this.api = api;
    this.onSessionsRemoved = onSessionsRemoved;
    this.onNodesLoaded = onNodesLoaded;
  }

  nodeList = $derived.by<NodeInfo[]>(() => {
    return Object.values(this.nodes).sort((a, b) => {
      if (a.nodeId === this.localNodeId) return -1;
      if (b.nodeId === this.localNodeId) return 1;
      if (a.state !== b.state) return a.state === "online" ? -1 : 1;
      const nameCmp = a.name.localeCompare(b.name, undefined, { numeric: true });
      if (nameCmp !== 0) return nameCmp;
      return a.nodeId.localeCompare(b.nodeId, undefined, { numeric: true });
    });
  });

  // A reconnect repeats online status once per peer. Keep a trailing request
  // for metadata that changed during the burst, even if the opening GET stalls.
  private refreshAfterPeerStatus(): void {
    const now = performance.now();
    // The catalog includes the local node. A lone peer cannot form a burst.
    if (!this.loadingNodes || this.catalogNodes.size <= 2 ||
        (this.catalogTimer !== null && now >= this.catalogDeadline)) {
      void this.loadNodes();
      return;
    }
    if (this.catalogTimer === null) {
      this.catalogDeadline = now + PEER_STATUS_MAX_WAIT_MS;
    } else {
      clearTimeout(this.catalogTimer);
    }
    // Protect capability pushes received between this status and the actual GET.
    const revision = this.liveRevision;
    const delay = Math.min(PEER_STATUS_QUIET_MS, this.catalogDeadline - now);
    this.catalogTimer = setTimeout(() => void this.requestNodes(revision), delay);
  }

  private cancelScheduledCatalogRefresh(): void {
    if (this.catalogTimer !== null) clearTimeout(this.catalogTimer);
    this.catalogTimer = null;
  }

  destroy(): void {
    this.cancelScheduledCatalogRefresh();
    // Late responses must not restart quota and update checks after teardown.
    this.appliedCatalogRequest = ++this.catalogRequest;
    this.loadingNodes = false;
  }

  loadNodes(options?: { readonly refresh?: boolean }): Promise<void> {
    return this.requestNodes(this.liveRevision, options?.refresh);
  }

  private async requestNodes(revision: number, refresh = false): Promise<void> {
    if (!this.api) {
      return;
    }
    this.cancelScheduledCatalogRefresh();
    const request = ++this.catalogRequest;
    this.loadingNodes = true;
    this.error = null;
    try {
      const res = refresh
        ? await this.api.listNodes({ refresh: true })
        : await this.api.listNodes();
      if (request < this.appliedCatalogRequest) return;
      this.appliedCatalogRequest = request;
      this.authRequired = false;
      this.error = null;
      this.localNodeId = res.localNodeId;
      const nextNodes: Record<string, NodeInfo> = {};
      const nextCatalogNodes: Record<string, true> = {};
      for (const node of res.nodes) {
        nextNodes[node.nodeId] = {
          ...node,
          capabilities: node.capabilities.filter((cap) => cap.availability !== "missing"),
        };
        nextCatalogNodes[node.nodeId] = true;
      }
      // REST supplies catalog metadata, while observed WS frames own liveness, epoch, and live capability pushes.
      for (const [nodeId, current] of Object.entries(this.nodes)) {
        const listed = nextNodes[nodeId];
        const nodeRev = this.nodeRevisions.get(nodeId) ?? 0;
        const capRev = this.capabilitiesRevisions.get(nodeId) ?? 0;
        if (!listed) {
          if (nodeRev > revision || capRev > revision) {
            nextNodes[nodeId] = current;
          } else {
            const remaining = { ...this.sessionsByNode };
            delete remaining[nodeId];
            this.sessionsByNode = remaining;
            delete this.shellCursor[nodeId];
            delete this.nodeSnapshotSeq[nodeId];
            delete this.nodeLastSyncedAt[nodeId];
            delete this.nodeSummarySynced[nodeId];
            this.nodeRevisions.delete(nodeId);
            this.capabilitiesRevisions.delete(nodeId);
          }
        } else if (nodeRev > 0) {
          nextNodes[nodeId] = {
            ...listed,
            state: current.state,
            nodeEpoch: current.nodeEpoch ?? listed.nodeEpoch,
            capabilities: capRev > revision ? current.capabilities : listed.capabilities,
          };
          const epochDiverged =
            (listed.nodeEpoch !== undefined &&
              current.nodeEpoch !== undefined &&
              listed.nodeEpoch !== current.nodeEpoch) ||
            (current.state === "online" && listed.state !== "online");
          if (epochDiverged) {
            delete nextCatalogNodes[nodeId];
          }
        } else {
          if (capRev > revision) {
            nextNodes[nodeId] = {
              ...listed,
              capabilities: current.capabilities,
            };
          }
          const prevEpoch =
            current.nodeEpoch ?? this.shellCursor[nodeId]?.nodeEpoch;
          const epochChanged =
            listed.nodeEpoch !== undefined &&
            prevEpoch !== undefined &&
            listed.nodeEpoch !== prevEpoch;
          if (listed.state !== "online" || epochChanged) {
            this.nodeSummarySynced[nodeId] = false;
          }
        }
      }
      this.nodes = nextNodes;
      this.catalogNodes.clear();
      for (const nodeId of Object.keys(nextCatalogNodes)) {
        this.catalogNodes.add(nodeId);
      }
      this.onNodesLoaded?.();
    } catch (err) {
      if (request === this.catalogRequest && this.catalogTimer === null) {
        this.appliedCatalogRequest = Math.max(this.appliedCatalogRequest, request);
        this.authRequired = err instanceof ApiError && err.status === 401;
        this.error = err instanceof Error ? err.message : "Failed to load nodes";
      }
    } finally {
      if (request === this.catalogRequest && this.catalogTimer === null) this.loadingNodes = false;
    }
  }

  /**
   * Marks all nodes as awaiting a fresh `shell.snapshot` for the newly opened
   * WebSocket connection while preserving last known cached summaries.
   * Voluntary `subscribe()` calls on an already-live socket must not call this.
   */
  handleConnectionOpen(): void {
    this.nodeSummarySynced = {};
    this.nodeRevisions.clear();
    this.capabilitiesRevisions.clear();
  }

  subscribe(): boolean {
    const cursors: Record<string, NodeCursor> = {};
    for (const [nodeId, cursor] of Object.entries(this.shellCursor)) {
      cursors[nodeId] = { nodeEpoch: cursor.nodeEpoch, seq: cursor.seq };
    }
    return this.transport.send({
      type: "subscribe.shell",
      cursors,
    });
  }

  handleFrame(frame: WSServerFrame): void {
    switch (frame.type) {
      case "shell.snapshot": {
        const cursor = this.shellCursor[frame.nodeId];
        if (
          cursor &&
          cursor.nodeEpoch === frame.nodeEpoch &&
          frame.seq < cursor.seq
        ) {
          return;
        }
        const existing = this.nodes[frame.nodeId];
        const prevEpoch = this.getNodeEpoch(frame.nodeId);
        const epochChanged =
          prevEpoch !== undefined && frame.nodeEpoch !== prevEpoch;
        const becameOnline = existing !== undefined && existing.state !== "online";
        const invalidateCatalog = epochChanged || becameOnline;
        const previous = cursor ? this.sessionsByNode[frame.nodeId] : undefined;
        const removedIds = previous
          ? findRemovedSessionIds(previous, frame.items)
          : [];
        this.sessionsByNode = {
          ...this.sessionsByNode,
          [frame.nodeId]: [...frame.items].sort(compareSessions),
        };
        this.shellCursor[frame.nodeId] = {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        };
        this.nodeSnapshotSeq[frame.nodeId] = ++this.nextSnapshotSeq;
        this.nodeLastSyncedAt[frame.nodeId] = Date.now();
        this.nodeSummarySynced[frame.nodeId] = true;
        this.updateLiveNode(frame.nodeId, "online", frame.nodeEpoch, invalidateCatalog);
        if (invalidateCatalog) {
          void this.loadNodes();
        }
        if (removedIds.length > 0) {
          this.onSessionsRemoved?.(frame.nodeId, removedIds);
        }
        return;
      }

      case "shell.delta": {
        if (!this.nodeSummarySynced[frame.nodeId]) {
          return;
        }
        const cursor = this.shellCursor[frame.nodeId];
        if (!cursor) {
          return;
        }
        if (cursor.nodeEpoch !== frame.nodeEpoch || frame.seq <= cursor.seq) {
          return;
        }
        const current = this.sessionsByNode[frame.nodeId] ?? [];
        const { items, removed } = applySessionDelta(current, frame.upserts, frame.removedIds);
        this.sessionsByNode = { ...this.sessionsByNode, [frame.nodeId]: items };
        this.shellCursor[frame.nodeId] = {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        };
        this.nodeLastSyncedAt[frame.nodeId] = Date.now();
        if (removed.length > 0) {
          this.onSessionsRemoved?.(frame.nodeId, removed);
        }
        return;
      }

      case "node.status": {
        const existing = this.nodes[frame.nodeId];
        const prevEpoch = this.getNodeEpoch(frame.nodeId);
        const epochChanged =
          frame.nodeEpoch !== undefined &&
          prevEpoch !== undefined &&
          frame.nodeEpoch !== prevEpoch;
        const becameOnline =
          frame.state === "online" && existing?.state !== "online";
        const epochAppeared =
          frame.nodeEpoch !== undefined && prevEpoch === undefined;
        const isRemoteNode =
          this.localNodeId !== null
            ? frame.nodeId !== this.localNodeId
            : !isLocalNode(existing, null);
        if (frame.state !== "online" || epochChanged) {
          this.nodeSummarySynced[frame.nodeId] = false;
        }
        this.updateLiveNode(
          frame.nodeId,
          frame.state,
          frame.nodeEpoch,
          epochChanged || becameOnline || epochAppeared,
        );
        if (!existing || epochChanged || epochAppeared || becameOnline) {
          void this.loadNodes();
        } else if (frame.state === "online" && isRemoteNode) {
          this.refreshAfterPeerStatus();
        }
        return;
      }

      case "node.capabilities": {
        const existing = this.nodes[frame.nodeId];
        if (!existing) {
          void this.loadNodes();
          return;
        }
        this.capabilitiesRevisions.set(frame.nodeId, ++this.liveRevision);
        this.nodes[frame.nodeId] = {
          ...existing,
          capabilities: frame.capabilities.filter(
            (cap) => cap.availability !== "missing",
          ),
        };
        this.onNodesLoaded?.();
        return;
      }

      case "node.update":
      case "node.project_clones":
      case "session.title_state":
      case "session.history":
      case "session.snapshot":
      case "session.events":
      case "session.resync_required":
      case "session.subscription_error":
        // Update frames belong to UpdatesStore; session frames belong to SessionStore.
        return;
    }
  }

  private updateLiveNode(
    nodeId: string,
    state: NodeInfo["state"],
    epoch?: string,
    epochChanged = false,
  ): void {
    this.nodeRevisions.set(nodeId, ++this.liveRevision);
    if (epochChanged) {
      this.catalogNodes.delete(nodeId);
    }
    const existing = this.nodes[nodeId];
    this.nodes[nodeId] = {
      ...(existing ?? { nodeId, name: nodeId, role: "node", capabilities: [] }),
      state,
      nodeEpoch: epoch ?? existing?.nodeEpoch,
    };
  }

  getNode(nodeId: string): NodeInfo | undefined {
    return this.nodes[nodeId];
  }

  isNodeCatalogConfirmed(nodeId: string): boolean {
    return this.catalogNodes.has(nodeId);
  }

  /**
   * True when a node's capabilities have not been confirmed by REST `listNodes()`
   * yet (either unseen or represented only by a WS live placeholder).
   */
  isNodeAwaitingCatalog(nodeId: string): boolean {
    if (this.catalogNodes.has(nodeId)) return false;
    return !(nodeId in this.nodes) || this.nodeRevisions.has(nodeId);
  }

  getNodeEpoch(nodeId: string): string | undefined {
    return this.nodes[nodeId]?.nodeEpoch ?? this.shellCursor[nodeId]?.nodeEpoch;
  }

  setChangeRequests(summary: Readonly<SessionSummary>, changeRequests: SessionSummary["changeRequests"]): void {
    const current = this.sessionsByNode[summary.nodeId];
    const index = current?.indexOf(summary) ?? -1;
    if (index < 0) return;
    const items = current.slice();
    items[index] = { ...summary, changeRequests };
    this.sessionsByNode = { ...this.sessionsByNode, [summary.nodeId]: items };
  }

  getSessionSummary(
    nodeId: string,
    sessionId: string,
  ): Readonly<SessionSummary> | undefined {
    return (this.sessionsByNode[nodeId] ?? []).find(
      (item) => item.id === sessionId,
    );
  }

  isNodeOnline(nodeId: string): boolean {
    const node = this.nodes[nodeId];
    return node ? node.state === "online" : false;
  }

  isNodeSummarySynced(nodeId: string): boolean {
    return Boolean(this.nodeSummarySynced[nodeId]);
  }

  getNodeCapabilities(nodeId: string): Capabilities[] {
    return this.nodes[nodeId]?.capabilities ?? [];
  }

  getHarnessCapabilities(
    nodeId: string,
    harness: string,
  ): Capabilities | undefined {
    return this.getNodeCapabilities(nodeId).find((cap) => cap.harness === harness);
  }
}
