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
import { findRemovedSessionIds } from "../lib/removedSessions.js";
import { sessionAddressKey } from "../lib/sessionList.js";

export interface ShellTransport {
  send(frame: WSClientFrame): boolean;
}

export type SessionsRemovedHandler = (
  nodeId: string,
  removedIds: readonly string[],
) => void;

function sortSessions(items: SessionSummary[]): SessionSummary[] {
  return [...items].sort((a, b) => {
    const tDiff = Date.parse(b.updatedAt) - Date.parse(a.updatedAt);
    if (!Number.isNaN(tDiff) && tDiff !== 0) {
      return tDiff;
    }
    return a.id.localeCompare(b.id);
  });
}

/**
 * Per-node shell store (`nodes`, `sessionsByNode`, independent `shellCursor[nodeId]`).
 * Strictly isolated from `SessionStore`: shell frames never touch any session cursor,
 * and a `shell.snapshot` for one node never mutates another node's slice.
 */
export class ShellStore {
  localNodeId = $state<string | null>(null);
  nodes = $state<Record<string, NodeInfo>>({});
  sessionsByNode = $state<Record<string, SessionSummary[]>>({});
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
  private liveRevision = 0;
  private nextSnapshotSeq = 0;
  private readonly nodeRevisions = new SvelteMap<string, number>();
  private readonly capabilitiesRevisions = new SvelteMap<string, number>();
  private readonly catalogNodes = new SvelteSet<string>();
  private readonly localTitleGenerating = new SvelteSet<string>();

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

  async loadNodes(options?: { readonly refresh?: boolean }): Promise<void> {
    if (!this.api) {
      return;
    }
    const request = ++this.catalogRequest;
    const revision = this.liveRevision;
    this.loadingNodes = true;
    this.error = null;
    try {
      const res = options?.refresh
        ? await this.api.listNodes({ refresh: true })
        : await this.api.listNodes();
      if (request !== this.catalogRequest) return;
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
            delete this.sessionsByNode[nodeId];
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
      if (request === this.catalogRequest) {
        this.authRequired = err instanceof ApiError && err.status === 401;
        this.error = err instanceof Error ? err.message : "Failed to load nodes";
      }
    } finally {
      if (request === this.catalogRequest) this.loadingNodes = false;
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
        const prevEpoch = this.getNodeEpoch(frame.nodeId);
        const epochChanged =
          prevEpoch !== undefined && frame.nodeEpoch !== prevEpoch;
        const previous = cursor ? this.sessionsByNode[frame.nodeId] : undefined;
        const removedIds = previous
          ? findRemovedSessionIds(previous, frame.items)
          : [];
        this.sessionsByNode[frame.nodeId] = sortSessions(frame.items);
        this.shellCursor[frame.nodeId] = {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        };
        this.nodeSnapshotSeq[frame.nodeId] = ++this.nextSnapshotSeq;
        this.nodeLastSyncedAt[frame.nodeId] = Date.now();
        this.nodeSummarySynced[frame.nodeId] = true;
        this.updateLiveNode(frame.nodeId, "online", frame.nodeEpoch, epochChanged);
        if (epochChanged) {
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
        const byId: Record<string, SessionSummary> = {};
        for (const item of current) {
          byId[item.id] = item;
        }
        for (const removedId of frame.removedIds) {
          delete byId[removedId];
          this.localTitleGenerating.delete(sessionAddressKey(frame.nodeId, removedId));
        }
        for (const upsert of frame.upserts) {
          const prev = byId[upsert.id];
          if (
            prev &&
            upsert.title !== prev.title &&
            upsert.titleGenerating !== true
          ) {
            this.localTitleGenerating.delete(sessionAddressKey(frame.nodeId, upsert.id));
            byId[upsert.id] = upsert;
          } else if (
            prev?.titleGenerating &&
            upsert.title === prev.title &&
            upsert.titleGenerating !== true
          ) {
            // Preserve live ephemeral title-generating state across concurrent same-title
            // shell deltas (e.g. SubmitInput/TurnStarted) until session.title_state(false)
            // or a title-changing delta confirms completion.
            byId[upsert.id] = { ...upsert, titleGenerating: true };
          } else {
            byId[upsert.id] = upsert;
          }
        }
        const actuallyRemoved =
          frame.removedIds.length > 0
            ? frame.removedIds.filter((id) => !(id in byId))
            : [];
        this.sessionsByNode[frame.nodeId] = sortSessions(Object.values(byId));
        this.shellCursor[frame.nodeId] = {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        };
        this.nodeLastSyncedAt[frame.nodeId] = Date.now();
        if (actuallyRemoved.length > 0) {
          this.onSessionsRemoved?.(frame.nodeId, actuallyRemoved);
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
            : existing?.role !== "local";
        if (frame.state !== "online" || epochChanged) {
          this.nodeSummarySynced[frame.nodeId] = false;
        }
        this.updateLiveNode(
          frame.nodeId,
          frame.state,
          frame.nodeEpoch,
          epochChanged || becameOnline || epochAppeared,
        );
        if (
          !existing ||
          epochChanged ||
          epochAppeared ||
          becameOnline ||
          (frame.state === "online" && isRemoteNode)
        ) {
          void this.loadNodes();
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

      case "session.title_state": {
        const key = sessionAddressKey(frame.nodeId, frame.sessionId);
        if (!frame.generating) {
          this.localTitleGenerating.delete(key);
        }
        const current = this.sessionsByNode[frame.nodeId];
        if (current) {
          const idx = current.findIndex((item) => item.id === frame.sessionId);
          if (idx >= 0) {
            const existing = current[idx];
            if (Boolean(existing.titleGenerating) !== frame.generating) {
              const next = [...current];
              if (frame.generating) {
                next[idx] = { ...existing, titleGenerating: true };
              } else {
                const { titleGenerating: _ignored, ...rest } = existing;
                next[idx] = rest;
              }
              this.sessionsByNode[frame.nodeId] = next;
            }
          }
        }
        return;
      }

      case "node.update":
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

  getSessionSummary(
    nodeId: string,
    sessionId: string,
  ): SessionSummary | undefined {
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

  setLocalTitleGenerating(
    nodeId: string,
    sessionId: string,
    generating: boolean,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    if (generating) {
      this.localTitleGenerating.add(key);
    } else {
      this.localTitleGenerating.delete(key);
    }
  }

  isTitleGenerating(nodeId: string, sessionId: string): boolean {
    if (this.localTitleGenerating.has(sessionAddressKey(nodeId, sessionId))) {
      return true;
    }
    return Boolean(this.getSessionSummary(nodeId, sessionId)?.titleGenerating);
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
