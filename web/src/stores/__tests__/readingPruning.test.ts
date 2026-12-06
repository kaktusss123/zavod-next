import { describe, expect, it, vi } from "vitest";
import type { SessionSummary } from "../../gen/client.js";
import { computeTextFingerprint } from "../../lib/feedReadingAnchor.js";
import { createAppStores } from "../app.svelte.js";
import type { ReadingSnapshot } from "../readingState.svelte.js";

function makeSummary(
  nodeId: string,
  id: string,
  overrides: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    nodeId,
    title: `Task ${id}`,
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeSnapshot(nodeEpoch = "epoch-1"): ReadingSnapshot {
  return {
    followBottom: false,
    anchor: {
      turnId: "turn-4",
      segmentId: "msg-8",
      blockIndex: 1,
      blockTag: "P",
      blockFingerprint: computeTextFingerprint("Anchored paragraph"),
      offsetPx: 120,
      withinBlockRatio: 0,
    },
    selection: null,
    focus: null,
    nodeEpoch,
    capturedAt: 1000,
  };
}

describe("ShellStore stale-snapshot protection and reading-state pruning", () => {
  it("ignores a stale same-epoch shell.snapshot with smaller seq without losing cards or reading state, while allowing equal-seq reconciliation and epoch change", () => {
    const app = createAppStores();
    const { shell, readingState } = app;
    const addr1 = { nodeId: "node-a", sessionId: "sess-1", streamId: "root" };
    const addr2 = { nodeId: "node-a", sessionId: "sess-2", streamId: "root" };

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: 20,
      items: [makeSummary("node-a", "sess-1"), makeSummary("node-a", "sess-2")],
    });
    readingState.saveSnapshot(addr1, makeSnapshot("epoch-1"));
    readingState.toggleGroup(addr1, "grp-1");
    readingState.saveSnapshot(addr2, makeSnapshot("epoch-1"));
    const seqBeforeStale = shell.nodeSnapshotSeq["node-a"];

    // Stale snapshot in same epoch with smaller seq omits sess-2 -> MUST be ignored completely
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: 19,
      items: [makeSummary("node-a", "sess-1")],
    });

    expect(shell.sessionsByNode["node-a"].map((s) => s.id)).toEqual([
      "sess-1",
      "sess-2",
    ]);
    expect(shell.shellCursor["node-a"]).toEqual({ nodeEpoch: "epoch-1", seq: 20 });
    expect(shell.nodeSnapshotSeq["node-a"]).toBe(seqBeforeStale);
    expect(readingState.getSnapshot(addr2)).toBeDefined();
    expect(readingState.isGroupExpanded(addr1, "grp-1")).toBe(true);

    // After disconnect, equal-seq snapshot reconciles nodeSummarySynced and prunes truly absent sessions
    shell.handleConnectionOpen();
    expect(shell.isNodeSummarySynced("node-a")).toBe(false);

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: 20,
      items: [makeSummary("node-a", "sess-1")],
    });

    expect(shell.isNodeSummarySynced("node-a")).toBe(true);
    expect(shell.nodeSnapshotSeq["node-a"]).toBeGreaterThan(seqBeforeStale);
    expect(shell.sessionsByNode["node-a"].map((s) => s.id)).toEqual(["sess-1"]);
    expect(readingState.getSnapshot(addr1)).toBeDefined();
    expect(readingState.getSnapshot(addr2)).toBeUndefined();

    // New epoch with smaller seq (e.g. seq: 1) is accepted and reconciles cleanly
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-2",
      seq: 1,
      items: [],
    });

    expect(shell.shellCursor["node-a"]).toEqual({ nodeEpoch: "epoch-2", seq: 1 });
    expect(readingState.getSnapshot(addr1)).toBeUndefined();
    expect(readingState.isGroupExpanded(addr1, "grp-1")).toBe(false);
    expect(readingState.snapshotCount).toBe(0);
    expect(readingState.disclosureStreamCount).toBe(0);

    app.destroy();
  });

  it("prunes only confirmed owner deletions while preserving same-ID sibling nodes, archived items, offline nodes, stale deltas, and upsert-wins deltas", () => {
    const app = createAppStores();
    const { shell, readingState } = app;

    const aShared = { nodeId: "node-a", sessionId: "shared-id", streamId: "root" };
    const bShared = { nodeId: "node-b", sessionId: "shared-id", streamId: "root" };
    const aArchived = { nodeId: "node-a", sessionId: "arch-1", streamId: "root" };
    const aKept = { nodeId: "node-a", sessionId: "upsert-wins", streamId: "root" };

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "e-a1",
      seq: 10,
      items: [
        makeSummary("node-a", "shared-id"),
        makeSummary("node-a", "arch-1", { archivedAt: "2026-12-06T01:00:00Z" }),
        makeSummary("node-a", "upsert-wins"),
      ],
    });
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-b",
      nodeEpoch: "e-b1",
      seq: 5,
      items: [makeSummary("node-b", "shared-id")],
    });

    for (const addr of [aShared, bShared, aArchived, aKept]) {
      readingState.saveSnapshot(addr, makeSnapshot());
      readingState.toggleGroup(addr, "grp-1");
    }

    // Offline node never loses reading state
    shell.handleFrame({
      type: "node.status",
      nodeId: "node-b",
      state: "offline",
      nodeEpoch: "e-b1",
    });
    expect(readingState.getSnapshot(bShared)).toBeDefined();

    // Stale delta (seq <= cursor) and wrong-epoch delta do not clear anything
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "node-a",
      nodeEpoch: "e-a1",
      seq: 10,
      upserts: [],
      removedIds: ["shared-id"],
    });
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "node-a",
      nodeEpoch: "e-a-old",
      seq: 99,
      upserts: [],
      removedIds: ["shared-id"],
    });
    expect(readingState.getSnapshot(aShared)).toBeDefined();

    // Delta where upsert-wins appears in both removedIds and upserts: upsert wins,
    // while truly removed shared-id on node-a is cleared without touching node-b/shared-id or archived item.
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "node-a",
      nodeEpoch: "e-a1",
      seq: 11,
      removedIds: ["shared-id", "upsert-wins"],
      upserts: [makeSummary("node-a", "upsert-wins", { title: "Still alive" })],
    });

    expect(readingState.getSnapshot(aShared)).toBeUndefined();
    expect(readingState.isGroupExpanded(aShared, "grp-1")).toBe(false);
    expect(readingState.getSnapshot(bShared)).toBeDefined();
    expect(readingState.isGroupExpanded(bShared, "grp-1")).toBe(true);
    expect(readingState.getSnapshot(aArchived)).toBeDefined();
    expect(readingState.getSnapshot(aKept)).toBeDefined();

    app.destroy();
  });

  it("invalidates active capture handlers on confirmed deletion so leaving the view does not re-save deleted state", () => {
    const app = createAppStores();
    const { shell, readingState } = app;
    const addr = { nodeId: "node-a", sessionId: "sess-live", streamId: "root" };

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "e-1",
      seq: 1,
      items: [makeSummary("node-a", "sess-live")],
    });

    const captureSpy = vi.fn(() => {
      readingState.saveSnapshot(addr, makeSnapshot("e-1"));
    });
    const unregister = readingState.registerCapture(captureSpy, addr);

    // Owner confirms deletion while the feed is still mounted
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "node-a",
      nodeEpoch: "e-1",
      seq: 2,
      removedIds: ["sess-live"],
      upserts: [],
    });

    // Leaving the session invokes captureActive() -> must NOT re-save deleted session
    readingState.captureActive();
    expect(captureSpy).not.toHaveBeenCalled();
    expect(readingState.getSnapshot(addr)).toBeUndefined();
    expect(readingState.snapshotCount).toBe(0);

    unregister();
    app.destroy();
  });
});
