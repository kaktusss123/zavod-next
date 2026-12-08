import { describe, expect, it } from "vitest";
import type { NodeCursor, NodeInfo } from "../../gen/client.js";
import {
  formatNodeDiagnosticDetail,
  formatNodeOptionDetail,
  formatNodesConnectionDetail,
  formatOfflineSummaryDetail,
} from "../nodeDiagnostics.js";

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "work-mac",
    role: "local",
    state: "online",
    nodeEpoch: "epoch-local-0194f0ab-7c1d-7a99-9a00-1234567890ab",
    capabilities: [],
    ...overrides,
  };
}

describe("nodeDiagnostics", () => {
  it("formats full nodeEpoch and seq for a single local node without truncating", () => {
    const localNode = makeNode();
    const cursors: Record<string, NodeCursor> = {
      "node-local": {
        nodeEpoch: "epoch-local-0194f0ab-7c1d-7a99-9a00-1234567890ab",
        seq: 42,
      },
    };

    const detail = formatNodesConnectionDetail({
      wsStatus: "connected",
      nodes: [localNode],
      localNodeId: "node-local",
      shellCursor: cursors,
      offlineNodeCount: 0,
    });

    expect(detail).toContain("WebSocket: connected · Узлов: 1");
    expect(detail).toContain("work-mac (локальный)");
    expect(detail).toContain(
      "nodeEpoch: epoch-local-0194f0ab-7c1d-7a99-9a00-1234567890ab",
    );
    expect(detail).toContain("seq: 42");
  });

  it("includes connection summary and every node's epoch and seq for multi-node setups", () => {
    const localNode = makeNode();
    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "home-vm",
      role: "node",
      state: "offline",
      nodeEpoch: "epoch-remote-abcdef1234567890",
    });
    const cursors: Record<string, NodeCursor> = {
      "node-local": {
        nodeEpoch: "epoch-local-0194f0ab-7c1d-7a99-9a00-1234567890ab",
        seq: 17,
      },
      "node-remote": {
        nodeEpoch: "epoch-remote-abcdef1234567890",
        seq: 88,
      },
    };

    const detail = formatNodesConnectionDetail({
      wsStatus: "connected",
      nodes: [localNode, remoteNode],
      localNodeId: "node-local",
      shellCursor: cursors,
      offlineNodeCount: 1,
    });

    const lines = detail.split("\n");
    expect(lines[0]).toBe("WebSocket: connected · Узлов: 2 · Без связи: 1");
    expect(lines[1]).toContain("work-mac (локальный)");
    expect(lines[1]).toContain("seq: 17");
    expect(lines[2]).toContain("home-vm · нет связи");
    expect(lines[2]).toContain("nodeEpoch: epoch-remote-abcdef1234567890");
    expect(lines[2]).toContain("seq: 88");
  });

  it("never fabricates missing nodeEpoch or seq values", () => {
    const unknownNode = makeNode({
      nodeId: "node-offline",
      name: "build-box",
      role: "node",
      state: "offline",
      nodeEpoch: undefined,
    });

    const line = formatNodeDiagnosticDetail(unknownNode, undefined, "node-local");
    expect(line).toBe("build-box · нет связи");
    expect(line).not.toContain("nodeEpoch:");
    expect(line).not.toContain("seq:");

    const optionDetail = formatNodeOptionDetail(
      makeNode({ nodeId: "node-2", name: "edge-box", role: "node", nodeEpoch: "ep-2" }),
      undefined,
      "node-local",
    );
    expect(optionDetail).toBe("в сети · nodeEpoch: ep-2");
    expect(optionDetail).not.toContain("seq:");
  });

  it("falls back to cursor nodeEpoch when node metadata omits it", () => {
    const node = makeNode({
      nodeId: "node-2",
      name: "edge-box",
      role: "node",
      nodeEpoch: undefined,
    });
    const detail = formatNodeOptionDetail(
      node,
      { nodeEpoch: "cursor-epoch-99", seq: 0 },
      "node-local",
    );
    expect(detail).toBe("в сети · nodeEpoch: cursor-epoch-99 · seq: 0");
  });

  it("formats offline summary details with sync age only when known", () => {
    const nowMs = 1_700_000_120_000;
    const nodes = [
      makeNode({ nodeId: "off-1", name: "node-a", role: "node", state: "offline" }),
      makeNode({ nodeId: "off-2", name: "node-b", role: "node", state: "offline" }),
    ];
    const summary = formatOfflineSummaryDetail(
      nodes,
      { "off-1": nowMs - 120_000 },
      nowMs,
    );
    const lines = summary.split("\n");
    expect(lines).toEqual([
      "node-a · нет связи · сверка 2 мин назад",
      "node-b · нет связи",
    ]);
  });
});
