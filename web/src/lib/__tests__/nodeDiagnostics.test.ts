import { describe, expect, it } from "vitest";
import type { NodeInfo } from "../../gen/client.js";
import {
  formatNodeOptionDetail,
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
  it("never fabricates missing nodeEpoch or seq values", () => {
    const unknownNode = makeNode({
      nodeId: "node-offline",
      name: "build-box",
      role: "node",
      state: "offline",
      nodeEpoch: undefined,
    });

    const offlineDetail = formatNodeOptionDetail(unknownNode, undefined, "node-local");
    expect(offlineDetail).toBe("нет связи");
    expect(offlineDetail).not.toContain("nodeEpoch:");
    expect(offlineDetail).not.toContain("seq:");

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
