import type {
  Capabilities,
  NodeCursor,
  NodeInfo,
  SessionSummary,
  WSClientFrame,
  WSServerFrame,
} from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";

export interface ShellTransport {
  send(frame: WSClientFrame): boolean;
}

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
  loadingNodes = $state(false);
  error = $state<string | null>(null);

  private readonly transport: ShellTransport;
  private readonly api?: ZavodApi;

  constructor(transport: ShellTransport, api?: ZavodApi) {
    this.transport = transport;
    this.api = api;
  }

  nodeList = $derived.by<NodeInfo[]>(() => {
    return Object.values(this.nodes).sort((a, b) => {
      if (a.nodeId === this.localNodeId) return -1;
      if (b.nodeId === this.localNodeId) return 1;
      if (a.state !== b.state) return a.state === "online" ? -1 : 1;
      return a.name.localeCompare(b.name);
    });
  });

  async loadNodes(): Promise<void> {
    if (!this.api) {
      return;
    }
    this.loadingNodes = true;
    this.error = null;
    try {
      const res = await this.api.listNodes();
      this.localNodeId = res.localNodeId;
      const nextNodes: Record<string, NodeInfo> = {};
      for (const node of res.nodes) {
        nextNodes[node.nodeId] = node;
      }
      this.nodes = nextNodes;
    } catch (err) {
      this.error = err instanceof Error ? err.message : "Failed to load nodes";
    } finally {
      this.loadingNodes = false;
    }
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
        this.sessionsByNode[frame.nodeId] = sortSessions(frame.items);
        this.shellCursor[frame.nodeId] = {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        };
        const existingNode = this.nodes[frame.nodeId];
        if (existingNode) {
          this.nodes[frame.nodeId] = {
            ...existingNode,
            nodeEpoch: frame.nodeEpoch,
          };
        }
        return;
      }

      case "shell.delta": {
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
        }
        for (const upsert of frame.upserts) {
          byId[upsert.id] = upsert;
        }
        this.sessionsByNode[frame.nodeId] = sortSessions(Object.values(byId));
        this.shellCursor[frame.nodeId] = {
          nodeEpoch: frame.nodeEpoch,
          seq: frame.seq,
        };
        return;
      }

      case "node.status": {
        const existing = this.nodes[frame.nodeId];
        if (existing) {
          this.nodes[frame.nodeId] = {
            ...existing,
            state: frame.state,
            nodeEpoch: frame.nodeEpoch ?? existing.nodeEpoch,
          };
        } else {
          this.nodes[frame.nodeId] = {
            nodeId: frame.nodeId,
            name: frame.nodeId,
            role: "node",
            state: frame.state,
            nodeEpoch: frame.nodeEpoch,
            capabilities: [],
          };
          void this.loadNodes();
        }
        return;
      }

      case "session.snapshot":
      case "session.events":
      case "session.resync_required":
        // Session frames are strictly owned by SessionStore.
        return;
    }
  }

  getNode(nodeId: string): NodeInfo | undefined {
    return this.nodes[nodeId];
  }

  isNodeOnline(nodeId: string): boolean {
    const node = this.nodes[nodeId];
    return node ? node.state === "online" : false;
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
