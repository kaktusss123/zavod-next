import { describe, expect, it, vi } from "vitest";
import {
  createMockApi,
  makeSession,
} from "../../components/__tests__/shellFixtures.js";
import type { FileContent, Schemas, SessionSummary, WorkspaceDiff } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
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

  it("prunes InspectorStore and ChangesDiffStore metadata on confirmed deletion of open and background sessions, drops late responses, and preserves sibling nodes and disconnected state", async () => {
    let rejectAttachBg!: (err: Error) => void;
    let resolveOpenDiff!: (diff: WorkspaceDiff) => void;
    let resolveOpenFile!: (file: FileContent) => void;

    const attachProject = vi.fn<ZavodApi["attachProject"]>().mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectAttachBg = reject;
        }),
    );
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveOpenDiff = resolve;
        }),
    );
    const readSessionFile = vi.fn<ZavodApi["readSessionFile"]>().mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveOpenFile = resolve;
        }),
    );
    const api = createMockApi({ attachProject, getLocalDiff, readSessionFile });
    const app = createAppStores({ api });
    const { shell, session, inspector } = app;

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "e-a1",
      seq: 10,
      items: [makeSummary("node-a", "shared-id"), makeSummary("node-a", "bg-id")],
    });
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-b",
      nodeEpoch: "e-b1",
      seq: 5,
      items: [makeSummary("node-b", "shared-id")],
    });

    // Populate metadata for open node-a/shared-id, background node-a/bg-id, and sibling node-b/shared-id.
    const subId = session.open("node-a", "shared-id");
    session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-a",
      sessionId: "shared-id",
      nodeEpoch: "e-a1",
      seq: 1,
      state: {
        session: makeSession({ id: "shared-id" }),
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    const scopeKey = JSON.stringify(["node-a", "shared-id", "", "[]"]);
    const openScope = {
      nodeId: "node-a",
      sessionId: "shared-id",
      openGeneration: session.openGeneration,
      scopeKey,
      project: "",
      revision: session.workspaceRevision,
    };

    inspector.setAttachPath("node-a", "shared-id", "/repo/open");
    inspector.changes.setProjectFilter("node-a", "shared-id", "repo-a");
    inspector.changes.toggleExpandedPath("node-a", "shared-id", "file-open");
    inspector.changes.setScrollTop("node-a", "shared-id", scopeKey, 240);

    inspector.setAttachPath("node-a", "bg-id", "/repo/bg");
    inspector.changes.setProjectFilter("node-a", "bg-id", "repo-bg");
    inspector.changes.toggleExpandedPath("node-a", "bg-id", "file-bg");
    const pendingBgAttach = inspector.attachProject("node-a", "bg-id");

    inspector.setAttachPath("node-b", "shared-id", "/repo/node-b");
    inspector.changes.setProjectFilter("node-b", "shared-id", "repo-b");
    inspector.changes.toggleExpandedPath("node-b", "shared-id", "file-b");

    const pendingDiff = inspector.changes.refresh(openScope);
    const pendingFile = inspector.openFile("node-a", "shared-id", "file-open", "/repo/open/a.ts");

    // Offline, reconnect, and stale snapshot must NOT prune any inspector metadata.
    shell.handleFrame({ type: "node.status", nodeId: "node-b", state: "offline", nodeEpoch: "e-b1" });
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "e-a1",
      seq: 9,
      items: [],
    });
    expect(inspector.getWorkspaceState("node-a", "shared-id").attachPath).toBe("/repo/open");
    expect(inspector.getWorkspaceState("node-b", "shared-id").attachPath).toBe("/repo/node-b");

    // Confirmed deletion of open shared-id and background bg-id on node-a clears both and closes active viewer/diff.
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "node-a",
      nodeEpoch: "e-a1",
      seq: 11,
      removedIds: ["shared-id", "bg-id"],
      upserts: [],
    });

    expect(inspector.getWorkspaceState("node-a", "shared-id")).toEqual({
      attachPath: "",
      mutating: false,
      mutationError: null,
    });
    expect(inspector.getWorkspaceState("node-a", "bg-id")).toEqual({
      attachPath: "",
      mutating: false,
      mutationError: null,
    });
    expect(inspector.changes.getSessionState("node-a", "shared-id")).toEqual({
      projectFilter: "",
      expandedPaths: {},
      scrollTop: 0,
      scrollScopeKey: null,
    });
    expect(inspector.changes.getSessionState("node-a", "bg-id")).toEqual({
      projectFilter: "",
      expandedPaths: {},
      scrollTop: 0,
      scrollScopeKey: null,
    });
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.changes.getView(openScope).data).toBeNull();

    // Sibling node-b/shared-id is completely untouched.
    expect(inspector.getWorkspaceState("node-b", "shared-id").attachPath).toBe("/repo/node-b");
    expect(inspector.changes.getSessionState("node-b", "shared-id").projectFilter).toBe("repo-b");
    expect(inspector.changes.getSessionState("node-b", "shared-id").expandedPaths).toHaveProperty("file-b");

    // Late HTTP responses/rejections for deleted sessions must NOT resurrect metadata, diff, or viewer.
    rejectAttachBg(new Error("Session deleted"));
    expect(await pendingBgAttach).toBe(false);
    resolveOpenDiff({ files: [] as Schemas["DiffFile"][], truncated: false });
    await pendingDiff;
    resolveOpenFile({
      path: "/repo/open/a.ts",
      content: "stale",
      sizeBytes: 5,
      truncated: false,
      binary: false,
    });
    await pendingFile;

    expect(inspector.getWorkspaceState("node-a", "bg-id")).toEqual({
      attachPath: "",
      mutating: false,
      mutationError: null,
    });
    expect(inspector.changes.getView(openScope).data).toBeNull();
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();

    app.destroy();
  });
});
