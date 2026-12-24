import { describe, expect, it, vi } from "vitest";
import {
  createMockApi,
  makeSession,
} from "../../components/__tests__/shellFixtures.js";
import type {
  FileContent,
  ProjectRef,
  Schemas,
  SessionSnapshotState,
  WorkspaceDiff,
  WSClientFrame,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { FileLinkCandidate } from "../../lib/markdown.js";
import {
  buildProjectRootIdentity,
  diffFileKey,
  InspectorStore,
  type ChangesScope,
} from "../inspector.svelte.js";
import { SessionStore } from "../session.svelte.js";

function makeProject(name: string, canonicalPath: string): ProjectRef {
  return {
    name,
    canonicalPath,
    kind: "repo",
    addedAt: "2026-01-01T00:00:00Z",
  };
}

function makeSnapshotState(
  sessionId: string,
  projects: ProjectRef[] = [],
): SessionSnapshotState {
  return {
    session: makeSession({ id: sessionId, title: `Task ${sessionId}` }),
    streams: [],
    events: [],
    queue: [],
    dialogs: [],
    projects,
    sandboxRestartRequired: false,
  };
}

function createFakeTransport() {
  const sent: WSClientFrame[] = [];
  return {
    sent,
    send(frame: WSClientFrame): boolean {
      sent.push(frame);
      return true;
    },
  };
}

function openWithSnapshot(
  session: SessionStore,
  nodeId: string,
  sessionId: string,
  projects: ProjectRef[] = [],
  seq = 1,
): string {
  const subId = session.open(nodeId, sessionId);
  session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId,
    nodeEpoch: "epoch-1",
    seq,
    state: makeSnapshotState(sessionId, projects),
  });
  return subId;
}

function makeDiffFile(
  path: string,
  overrides: Partial<Schemas["DiffFile"]> = {},
): Schemas["DiffFile"] {
  return {
    projectName: "repo-a",
    path,
    status: "modified",
    staged: false,
    additions: 1,
    deletions: 0,
    binary: false,
    truncated: false,
    patch: "@@ -1 +1 @@\n+x",
    ...overrides,
  };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<T>((r, rej) => {
    resolve = r;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeScope(
  session: SessionStore,
  overrides: Partial<ChangesScope> = {},
): ChangesScope {
  const nodeId = overrides.nodeId ?? session.activeNodeId ?? "node-A";
  const sessionId = overrides.sessionId ?? session.activeSessionId ?? "sess-A";
  const project = overrides.project ?? "";
  return {
    nodeId,
    sessionId,
    openGeneration: overrides.openGeneration ?? session.openGeneration,
    scopeKey: overrides.scopeKey ?? JSON.stringify([nodeId, sessionId, project, "[]"]),
    project,
    revision: overrides.revision ?? session.workspaceRevision,
  };
}

describe("InspectorStore addressing, WS authority, bounded cache, and viewer lifecycle", () => {
  it("isolates attach drafts, pending pause, return to original address, and late rejections by (nodeId, sessionId)", async () => {
    let rejectAttach!: (error: Error) => void;
    const attachProject = vi.fn<ZavodApi["attachProject"]>().mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectAttach = reject;
        }),
    );
    const api = createMockApi({ attachProject });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    openWithSnapshot(session, "node-A", "shared-id");
    inspector.setAttachPath("node-A", "shared-id", "/repo/node-a");

    const firstAttach = inspector.attachProject("node-A", "shared-id");
    expect(inspector.getWorkspaceState("node-A", "shared-id").mutating).toBe(true);

    // Duplicate submit while pending is paused/ignored.
    expect(await inspector.attachProject("node-A", "shared-id")).toBe(false);
    expect(attachProject).toHaveBeenCalledTimes(1);

    // Same sessionId on another node is completely isolated.
    openWithSnapshot(session, "node-B", "shared-id");
    expect(inspector.getWorkspaceState("node-B", "shared-id")).toEqual({
      attachPath: "",
      mutating: false,
      mutationError: null,
    });

    // Returning to node-A/shared-id while still pending preserves lock and draft.
    openWithSnapshot(session, "node-A", "shared-id");
    expect(inspector.getWorkspaceState("node-A", "shared-id")).toEqual({
      attachPath: "/repo/node-a",
      mutating: true,
      mutationError: null,
    });
    expect(await inspector.attachProject("node-A", "shared-id")).toBe(false);
    expect(attachProject).toHaveBeenCalledTimes(1);

    // Leave to another session on node-A before the late rejection arrives.
    openWithSnapshot(session, "node-A", "sess-B");
    rejectAttach(new Error("Path outside allowed roots"));
    expect(await firstAttach).toBe(false);

    // sess-B must not receive node-A/shared-id's late error or draft.
    expect(inspector.getWorkspaceState("node-A", "sess-B")).toEqual({
      attachPath: "",
      mutating: false,
      mutationError: null,
    });

    // node-A/shared-id retains the late error and original path for retry.
    expect(inspector.getWorkspaceState("node-A", "shared-id")).toEqual({
      attachPath: "/repo/node-a",
      mutating: false,
      mutationError: "Path outside allowed roots",
    });
  });

  it("keeps authoritative WS and history project list when attach/detach HTTP responses arrive in reverse order or after navigation", async () => {
    let resolveAttach!: (res: Schemas["ProjectMutationResponse"]) => void;
    let resolveDetach!: (res: Schemas["DetachProjectResponse"]) => void;
    const existingProject = makeProject("repo-old", "/repo/old");
    const attachedProject = makeProject("repo-a", "/repo/a");
    const otherSessionProject = makeProject("repo-b", "/repo/b");

    const attachProject = vi.fn<ZavodApi["attachProject"]>().mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveAttach = resolve;
        }),
    );
    const detachProject = vi.fn<ZavodApi["detachProject"]>().mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveDetach = resolve;
        }),
    );
    const api = createMockApi({ attachProject, detachProject });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const subA = openWithSnapshot(session, "node-A", "sess-A", [existingProject], 1);
    inspector.setAttachPath("node-A", "sess-A", "/repo/a");
    const pendingAttach = inspector.attachProject("node-A", "sess-A");

    // WS delivers ordered attach (seq 2) followed by detach (seq 3) before HTTP resolves.
    session.handleFrame({
      type: "session.events",
      subId: subA,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:01:00Z",
          payload: {
            kind: "session",
            action: "project_attached",
            project: attachedProject,
          },
        },
        {
          seq: 3,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:02:00Z",
          payload: {
            kind: "session",
            action: "project_detached",
            projectName: "repo-a",
          },
        },
      ],
    });
    expect(session.projects.map((p) => p.name)).toEqual(["repo-old"]);

    // Late attach HTTP response must NOT re-add repo-a after newer WS detach.
    resolveAttach({ project: attachedProject, sandboxRestartRequired: false });
    expect(await pendingAttach).toBe(true);
    expect(session.projects.map((p) => p.name)).toEqual(["repo-old"]);
    expect(inspector.getWorkspaceState("node-A", "sess-A")).toEqual({
      attachPath: "",
      mutating: false,
      mutationError: null,
    });

    // Enter a new attach draft, start detach, switch away before HTTP resolves.
    inspector.setAttachPath("node-A", "sess-A", "/repo/unsent");
    const pendingDetach = inspector.detachProject("node-A", "sess-A", "repo-old");
    expect(await inspector.detachProject("node-A", "sess-A", "repo-old")).toBe(false);
    expect(detachProject).toHaveBeenCalledTimes(1);

    openWithSnapshot(session, "node-A", "sess-B", [otherSessionProject], 1);
    resolveDetach({ projectName: "repo-old", sandboxRestartRequired: false });
    expect(await pendingDetach).toBe(true);
    expect(session.projects.map((p) => p.name)).toEqual(["repo-b"]);
    expect(inspector.getWorkspaceState("node-A", "sess-A")).toEqual({
      attachPath: "/repo/unsent",
      mutating: false,
      mutationError: null,
    });

    // Return to sess-A via paged session.history; projects come solely from ordered history.
    const subReturn = session.open("node-A", "sess-A");
    session.handleFrame({
      type: "session.history",
      subId: subReturn,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 4,
      index: 0,
      done: false,
      session: makeSession({ id: "sess-A" }),
    });
    session.handleFrame({
      type: "session.history",
      subId: subReturn,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 4,
      index: 1,
      done: true,
      projects: [],
    });
    expect(session.projects).toEqual([]);
    expect(inspector.getWorkspaceState("node-A", "sess-A").attachPath).toBe("/repo/unsent");
  });

  it("keeps heavy diff only for the active address/generation/revision, drops late responses, and clears file text on close or session switch", async () => {
    const firstFile: FileContent = {
      path: "/repo/a/src/main.ts",
      content: "export const ok = true;",
      sizeBytes: 23,
      truncated: false,
      binary: false,
    };
    const lateOldGenDiff = deferred<WorkspaceDiff>();
    const diffRev0: WorkspaceDiff = { files: [makeDiffFile("src/rev0.ts")], truncated: false };
    const diffRev1: WorkspaceDiff = {
      files: [makeDiffFile("src/main.ts", { patch: "@@ -1 +1 @@\n+new" })],
      truncated: false,
    };
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce(diffRev0)
      .mockResolvedValueOnce(diffRev1)
      .mockReturnValueOnce(lateOldGenDiff.promise);

    let resolveLateFile!: (file: FileContent) => void;
    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockResolvedValueOnce(firstFile)
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveLateFile = resolve;
          }),
      );
    const api = createMockApi({ readSessionFile, getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const subA = openWithSnapshot(session, "node-A", "sess-A");
    const genA = session.openGeneration;
    const scopeRev0 = makeScope(session, { openGeneration: genA, revision: 0 });

    await inspector.changes.refresh(scopeRev0);
    expect(inspector.changes.getView(scopeRev0)).toMatchObject({
      data: diffRev0,
      dataRevision: 0,
      stale: false,
    });

    // Terminal tool call bumps workspaceRevision to 1: rev 0 diff stays visible as stale until refreshed.
    session.handleFrame({
      type: "session.events",
      subId: subA,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:01:00Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-1",
            name: "edit_file",
            category: "edit",
            status: "completed",
          },
        },
      ],
    });
    expect(session.workspaceRevision).toBe(1);
    const scopeRev1 = makeScope(session, { openGeneration: genA, revision: 1 });
    expect(inspector.changes.getView(scopeRev1)).toMatchObject({
      data: diffRev0,
      dataRevision: 0,
      stale: true,
    });

    await inspector.changes.refresh(scopeRev1);
    expect(inspector.changes.getView(scopeRev1)).toMatchObject({
      data: diffRev1,
      dataRevision: 1,
      stale: false,
    });

    // Closing the file viewer releases file content immediately.
    await inspector.openFile(
      "node-A",
      "sess-A",
      diffFileKey(diffRev1.files[0]),
      "/repo/a/src/main.ts",
    );
    expect(inspector.viewer.file).toEqual(firstFile);
    inspector.closeFile();
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();

    // Pending diff + pending read on old generation -> session switch drops both and ignores late responses.
    const pendingOldGenDiff = inspector.changes.refresh(scopeRev1);
    const pendingRead = inspector.openFile(
      "node-A",
      "sess-A",
      diffFileKey(diffRev1.files[0]),
      "/repo/a/src/main.ts",
    );
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(true);

    openWithSnapshot(session, "node-A", "sess-B");
    expect(inspector.changes.getView(scopeRev1).data).toBeNull();
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      session.session !== null,
    );
    expect(inspector.changes.getView(scopeRev1).data).toBeNull();
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.consumeViewerFocusTarget()).toEqual({
      triggerEl: null,
      fileKey: null,
      filePath: null,
    });

    lateOldGenDiff.resolve({ files: [makeDiffFile("src/late.ts")], truncated: false });
    await pendingOldGenDiff;
    resolveLateFile(firstFile);
    await pendingRead;

    expect(inspector.changes.getView(makeScope(session)).data).toBeNull();
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();
    inspector.destroy();
  });

  it("retains previous diff as stale across workspaceRevision advances, prevents cross-revision pagination, and isolates scroll per session and scope", async () => {
    const page1Rev0: WorkspaceDiff = {
      files: [makeDiffFile("src/a.ts", { patch: "@@ -1 +1 @@\n+a" })],
      nextCursor: "50",
      truncated: false,
    };
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockResolvedValue(page1Rev0);
    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const subA = openWithSnapshot(session, "node-A", "sess-A");
    const scopeRev0 = makeScope(session);

    await inspector.changes.refresh(scopeRev0);
    expect(inspector.changes.getView(scopeRev0)).toMatchObject({
      data: page1Rev0,
      dataRevision: 0,
      stale: false,
      staleReason: null,
    });

    // Advance workspaceRevision: previous diff stays visible as stale and pagination is blocked.
    session.handleFrame({
      type: "session.events",
      subId: subA,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:01:00Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-1",
            name: "edit_file",
            category: "edit",
            status: "completed",
          },
        },
      ],
    });
    expect(session.workspaceRevision).toBe(1);
    const scopeRev1 = makeScope(session);
    expect(inspector.changes.getView(scopeRev1)).toMatchObject({
      data: page1Rev0,
      dataRevision: 0,
      stale: true,
    });

    await inspector.changes.loadMore(scopeRev1);
    expect(getLocalDiff).toHaveBeenCalledTimes(1);

    // Scroll position is scoped to (nodeId, sessionId, scopeKey) and resets on filter change.
    inspector.changes.setScrollTop("node-A", "sess-A", scopeRev0.scopeKey, 740);
    expect(inspector.changes.getScrollTop("node-A", "sess-A", scopeRev0.scopeKey)).toBe(740);
    expect(inspector.changes.getScrollTop("node-A", "sess-A", "other-scope")).toBe(0);
    expect(inspector.changes.getScrollTop("node-B", "sess-A", scopeRev0.scopeKey)).toBe(0);
    inspector.changes.setProjectFilter("node-A", "sess-A", "repo-a");
    expect(inspector.changes.getScrollTop("node-A", "sess-A", scopeRev0.scopeKey)).toBe(0);

    inspector.destroy();
  });

  it("refreshes multi-page diffs atomically using fresh cursors, retains both pages on page-2 failure, and drops responses after scope switch", async () => {
    const p2RefreshDeferred = deferred<WorkspaceDiff>();
    const scopeADeferred = deferred<WorkspaceDiff>();

    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      // Initial page 1 + loadMore page 2
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/p1-v1.ts")],
        nextCursor: "50-v1",
        truncated: false,
      })
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/p2-v1.ts")],
        truncated: false,
      })
      // Atomic multi-page refresh (page 1 returns fresh cursor, page 2 is deferred)
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/p1-v2.ts")],
        nextCursor: "50-v2",
        truncated: false,
      })
      .mockReturnValueOnce(p2RefreshDeferred.promise)
      // Refresh with 503 on page 2
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/p1-v3.ts")],
        nextCursor: "50-v3",
        truncated: false,
      })
      .mockRejectedValueOnce(new Error("503 Service Unavailable"))
      // Scope change mid-load: scopeA pending, scopeB resolves
      .mockReturnValueOnce(scopeADeferred.promise)
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/only-b.ts", { projectName: "repo-b" })],
        truncated: false,
      });

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    openWithSnapshot(session, "node-A", "sess-A", [
      makeProject("repo-a", "/repo/a"),
      makeProject("repo-b", "/repo/b"),
    ]);
    const scopeAll = makeScope(session);

    await inspector.changes.refresh(scopeAll);
    await inspector.changes.loadMore(scopeAll);
    expect(inspector.changes.getView(scopeAll).data?.files.map((f) => f.path)).toEqual([
      "src/p1-v1.ts",
      "src/p2-v1.ts",
    ]);

    // Multi-page refresh keeps v1 visible until page 2 resolves, then publishes v2 atomically.
    const refreshPromise = inspector.changes.refresh(scopeAll);
    await vi.waitFor(() => {
      expect(getLocalDiff).toHaveBeenLastCalledWith("node-A", "sess-A", {
        cursor: "50-v2",
        limit: 200,
      });
    });
    expect(inspector.changes.getView(scopeAll).data?.files.map((f) => f.path)).toEqual([
      "src/p1-v1.ts",
      "src/p2-v1.ts",
    ]);

    p2RefreshDeferred.resolve({
      files: [makeDiffFile("src/p2-v2.ts")],
      truncated: false,
    });
    await refreshPromise;
    expect(inspector.changes.getView(scopeAll).data?.files.map((f) => f.path)).toEqual([
      "src/p1-v2.ts",
      "src/p2-v2.ts",
    ]);

    // 503 on page 2 keeps both previous pages intact, marks freshness unconfirmed, and surfaces the error.
    await inspector.changes.refresh(scopeAll);
    expect(inspector.changes.getView(scopeAll)).toMatchObject({
      error: "503 Service Unavailable",
      loading: false,
      stale: true,
      staleReason: "refresh_failed",
    });
    expect(inspector.changes.getView(scopeAll).data?.files.map((f) => f.path)).toEqual([
      "src/p1-v2.ts",
      "src/p2-v2.ts",
    ]);

    // Changing scope mid-load discards the previous scope's late response.
    const pendingScopeA = inspector.changes.refresh(scopeAll);
    const scopeB = makeScope(session, { project: "repo-b" });
    await inspector.changes.refresh(scopeB);
    scopeADeferred.resolve({
      files: [makeDiffFile("src/late-from-a.ts")],
      truncated: false,
    });
    await pendingScopeA;

    expect(inspector.changes.getView(scopeB).data?.files.map((f) => f.path)).toEqual([
      "src/only-b.ts",
    ]);
    // Scope A remains cached in LRU with its previous v2 data, never overwritten by the dropped late response.
    expect(inspector.changes.getView(scopeAll).data?.files.map((f) => f.path)).toEqual([
      "src/p1-v2.ts",
      "src/p2-v2.ts",
    ]);
    inspector.destroy();
  });

  it("rejects duplicate keys on cursor shift without publishing duplicates, preserves in-flight loadMore on activate, and distinguishes project/path/staged keys", async () => {
    expect(
      new Set([
        diffFileKey(makeDiffFile("src/a.ts", { projectName: "repo-a", staged: false })),
        diffFileKey(makeDiffFile("src/a.ts", { projectName: "repo-a", staged: true })),
        diffFileKey(makeDiffFile("src/a.ts", { projectName: "repo-b", staged: false })),
        diffFileKey(makeDiffFile("src/b.ts", { projectName: "repo-a", staged: false })),
      ]).size,
    ).toBe(4);

    const loadMoreDeferred = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/f1.ts"), makeDiffFile("src/f50.ts")],
        nextCursor: "50",
        truncated: false,
      })
      .mockReturnValueOnce(loadMoreDeferred.promise)
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/f0.ts"), makeDiffFile("src/f1.ts")],
        nextCursor: "50",
        truncated: false,
      });

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    openWithSnapshot(session, "node-A", "sess-A");
    const scope = makeScope(session);

    await inspector.changes.refresh(scope);

    // Start loadMore, then simulate remount via activate(): in-flight loadMore must not be cancelled.
    const pendingMore = inspector.changes.loadMore(scope);
    inspector.changes.activate(scope);
    expect(getLocalDiff).toHaveBeenCalledTimes(2);

    // Cursor shifted externally -> page 2 repeats src/f50.ts -> refuse duplicate merge.
    loadMoreDeferred.resolve({
      files: [makeDiffFile("src/f50.ts"), makeDiffFile("src/f51.ts")],
      truncated: false,
    });
    await pendingMore;

    const shiftedView = inspector.changes.getView(scope);
    expect(shiftedView.cursorShifted).toBe(true);
    expect(shiftedView.error).toContain("сместились");
    expect(shiftedView.data?.files.map((f) => f.path)).toEqual(["src/f1.ts", "src/f50.ts"]);

    // Reloading from start clears cursorShifted and publishes the fresh list.
    await inspector.changes.refresh(scope);
    const reloadedView = inspector.changes.getView(scope);
    expect(reloadedView.cursorShifted).toBe(false);
    expect(reloadedView.error).toBeNull();
    expect(reloadedView.data?.files.map((f) => f.path)).toEqual(["src/f0.ts", "src/f1.ts"]);
    inspector.destroy();
  });

  it("preserves project filter while session snapshot is loading, resets it on confirmed detach, and drops late detached-project responses", async () => {
    const repoA = makeProject("repo-a", "/repo/a");
    const repoB = makeProject("repo-b", "/repo/b");
    const lateDetachedDiff = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/b.ts", { projectName: "repo-b" })],
        truncated: false,
      })
      .mockReturnValueOnce(lateDetachedDiff.promise);

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const subA = openWithSnapshot(session, "node-A", "sess-A", [repoA, repoB]);
    inspector.changes.setProjectFilter("node-A", "sess-A", "repo-b");
    expect(inspector.changes.getEffectiveProjectFilter("node-A", "sess-A")).toBe("repo-b");

    // Switch away and reopen sess-A before its snapshot arrives: projects is temporarily empty,
    // so the saved filter must NOT be lost.
    openWithSnapshot(session, "node-A", "sess-B", [repoA]);
    const subReturn = session.open("node-A", "sess-A");
    expect(session.session).toBeNull();
    expect(session.loading).toBe(true);
    expect(session.projects).toEqual([]);
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      false,
    );
    inspector.changes.reconcileProjectFilter("node-A", "sess-A");
    expect(inspector.changes.getSessionState("node-A", "sess-A").projectFilter).toBe("repo-b");
    expect(inspector.changes.getEffectiveProjectFilter("node-A", "sess-A")).toBe("repo-b");

    // Snapshot arrives with both projects still attached: filter remains intact.
    session.handleFrame({
      type: "session.snapshot",
      subId: subReturn,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 2,
      state: makeSnapshotState("sess-A", [repoA, repoB]),
    });
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      true,
    );
    expect(inspector.changes.getEffectiveProjectFilter("node-A", "sess-A")).toBe("repo-b");

    const scopeB = makeScope(session, { project: "repo-b" });
    await inspector.changes.refresh(scopeB);
    expect(inspector.changes.getView(scopeB).data?.files.map((f) => f.path)).toEqual(["src/b.ts"]);

    // Start an in-flight refresh for repo-b, then detach repo-b from another machine.
    const pendingDetached = inspector.changes.refresh(scopeB);
    expect(subA).not.toBe(subReturn);
    session.handleFrame({
      type: "session.events",
      subId: subReturn,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 3,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:03:00Z",
          payload: {
            kind: "session",
            action: "project_detached",
            projectName: "repo-b",
          },
        },
      ],
    });

    // Effective filter immediately falls back to "" and reconcile resets persisted state.
    expect(inspector.changes.getEffectiveProjectFilter("node-A", "sess-A")).toBe("");
    expect(inspector.changes.getView(scopeB).data).toBeNull();
    inspector.changes.reconcileProjectFilter("node-A", "sess-A");
    expect(inspector.changes.getSessionState("node-A", "sess-A").projectFilter).toBe("");

    // Late response for detached repo-b must be ignored.
    lateDetachedDiff.resolve({
      files: [makeDiffFile("src/late-b.ts", { projectName: "repo-b" })],
      truncated: false,
    });
    await pendingDetached;
    expect(inspector.changes.getView(scopeB).data).toBeNull();
    expect(inspector.changes.getView(makeScope(session, { project: "" })).data).toBeNull();
    inspector.destroy();
  });

  it("marks unconfirmed freshness on same-revision refresh failure, clears error on retry, scopes notice, and prevents destroy resurrection", async () => {
    const retryDeferred = deferred<WorkspaceDiff>();
    const afterDestroyDeferred = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/v1.ts")],
        truncated: false,
      })
      .mockRejectedValueOnce(new Error("git lock busy"))
      .mockReturnValueOnce(retryDeferred.promise)
      .mockReturnValueOnce(afterDestroyDeferred.promise);

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    openWithSnapshot(session, "node-A", "sess-A", [makeProject("repo-a", "/repo/a")]);
    const scope = makeScope(session);

    await inspector.changes.refresh(scope);
    expect(inspector.changes.getView(scope)).toMatchObject({
      stale: false,
      staleReason: null,
      error: null,
    });

    // Explicit refresh failure at the same workspaceRevision marks freshness unconfirmed and keeps data.
    await inspector.changes.refresh(scope);
    expect(inspector.changes.getView(scope)).toMatchObject({
      stale: true,
      staleReason: "refresh_failed",
      error: "git lock busy",
    });
    expect(inspector.changes.getView(scope).data?.files.map((f) => f.path)).toEqual(["src/v1.ts"]);

    // Starting a retry clears the previous error while keeping previous data visible as refreshing.
    const retryPromise = inspector.changes.refresh(scope);
    expect(inspector.changes.getView(scope)).toMatchObject({
      stale: true,
      staleReason: "refreshing",
      error: null,
    });
    expect(inspector.changes.getView(scope).data?.files.map((f) => f.path)).toEqual(["src/v1.ts"]);

    retryDeferred.resolve({
      files: [makeDiffFile("src/v2.ts")],
      truncated: false,
    });
    await retryPromise;
    expect(inspector.changes.getView(scope)).toMatchObject({
      stale: false,
      staleReason: null,
      error: null,
    });
    expect(inspector.changes.getView(scope).data?.files.map((f) => f.path)).toEqual(["src/v2.ts"]);

    // Notice is scoped to the active diff and never leaks across filter changes.
    inspector.changes.setNotice("File src/old.ts is no longer in the changes list.");
    expect(inspector.changes.getView(scope).notice).toContain("src/old.ts");
    inspector.changes.setProjectFilter("node-A", "sess-A", "repo-a");
    expect(inspector.changes.getView(makeScope(session, { project: "repo-a" })).notice).toBeNull();

    // Destroying the owner while a request is in flight prevents late responses from resurrecting data.
    const scopeA = makeScope(session, { project: "repo-a" });
    const pendingBeforeDestroy = inspector.changes.refresh(scopeA);
    inspector.destroy();
    afterDestroyDeferred.resolve({
      files: [makeDiffFile("src/resurrected.ts")],
      truncated: false,
    });
    await pendingBeforeDestroy;
    expect(inspector.changes.getView(scopeA).data).toBeNull();
  });

  it("tracks expanded patch scroll offsets per (nodeId, sessionId, fileKey), ignores closed blocks, and drops offsets on collapse", () => {
    const api = createMockApi();
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const fileA = diffFileKey(
      makeDiffFile("src/long.ts", { projectName: "repo-a", staged: false }),
    );
    const fileAStaged = diffFileKey(
      makeDiffFile("src/long.ts", { projectName: "repo-a", staged: true }),
    );
    const fileB = diffFileKey(
      makeDiffFile("src/other.ts", { projectName: "repo-a", staged: false }),
    );

    // Closed blocks return [0, 0] and ignore scroll writes without retaining entries.
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });
    inspector.changes.setPatchScroll("node-A", "sess-1", fileA, 1100, 210);
    expect(inspector.changes.getSessionState("node-A", "sess-1").expandedPaths).toEqual({});
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });

    // Expanding stores offsets for both axes and isolates across node, session, and file key.
    inspector.changes.toggleExpandedPath("node-A", "sess-1", fileA);
    inspector.changes.setPatchScroll("node-A", "sess-1", fileA, 1100, 210);
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileA)).toEqual({
      scrollTop: 1100,
      scrollLeft: 210,
    });
    expect(inspector.changes.getPatchScroll("node-B", "sess-1", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });
    expect(inspector.changes.getPatchScroll("node-A", "sess-2", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileAStaged)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileB)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });

    // Negative scroll values clamp to 0.
    inspector.changes.setPatchScroll("node-A", "sess-1", fileA, -12, -5);
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });

    // Collapsing deletes the entry so closed blocks are never retained, and re-expanding starts at [0, 0].
    inspector.changes.setPatchScroll("node-A", "sess-1", fileA, 640, 140);
    inspector.changes.toggleExpandedPath("node-A", "sess-1", fileA);
    expect(
      Object.keys(inspector.changes.getSessionState("node-A", "sess-1").expandedPaths),
    ).toEqual([]);
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });
    inspector.changes.toggleExpandedPath("node-A", "sess-1", fileA);
    expect(inspector.changes.getPatchScroll("node-A", "sess-1", fileA)).toEqual({
      scrollTop: 0,
      scrollLeft: 0,
    });

    inspector.destroy();
  });

  it("reconciles loaded pages on activate during in-flight append or refresh", async () => {
    const diff = (path: string, nextCursor?: string): WorkspaceDiff => ({
      files: [makeDiffFile(path)],
      ...(nextCursor ? { nextCursor } : {}),
      truncated: false,
    });
    const loadMoreD = deferred<WorkspaceDiff>();
    const recP1 = deferred<WorkspaceDiff>();
    const recP2 = deferred<WorkspaceDiff>();
    const staleRefresh = deferred<WorkspaceDiff>();
    const reopenP1 = deferred<WorkspaceDiff>();
    const reopenP2 = deferred<WorkspaceDiff>();

    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce(diff("src/p1-v1.ts", "50-v1"))
      .mockReturnValueOnce(loadMoreD.promise)
      .mockReturnValueOnce(recP1.promise)
      .mockReturnValueOnce(recP2.promise)
      .mockReturnValueOnce(staleRefresh.promise)
      .mockReturnValueOnce(reopenP1.promise)
      .mockReturnValueOnce(reopenP2.promise);

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A");
    const scope = makeScope(session);
    const paths = () => inspector.changes.getView(scope).data?.files.map((f) => f.path);

    await inspector.changes.refresh(scope);
    const pendingMore = inspector.changes.loadMore(scope);

    // Repeated activate during in-flight append marks refreshing once without extra requests.
    inspector.changes.activate(scope);
    inspector.changes.activate(scope);
    expect(getLocalDiff).toHaveBeenCalledTimes(2);
    expect(inspector.changes.getView(scope)).toMatchObject({
      loadingMore: true,
      stale: true,
      staleReason: "refreshing",
    });

    loadMoreD.resolve(diff("src/p2-v1.ts"));
    await pendingMore;
    expect(getLocalDiff).toHaveBeenCalledTimes(3);
    expect(inspector.changes.getView(scope)).toMatchObject({
      pages: 2,
      loading: true,
      stale: true,
      staleReason: "refreshing",
    });
    expect(paths()).toEqual(["src/p1-v1.ts", "src/p2-v1.ts"]);

    // 503 on reconcile page 2 preserves both pages without publishing partial page 1.
    recP1.resolve(diff("src/p1-partial.ts", "50-v2"));
    await vi.waitFor(() => expect(getLocalDiff).toHaveBeenCalledTimes(4));
    recP2.reject(new Error("503 Service Unavailable"));
    await vi.waitFor(() => expect(inspector.changes.getView(scope).loading).toBe(false));
    expect(inspector.changes.getView(scope)).toMatchObject({
      pages: 2,
      stale: true,
      staleReason: "refresh_failed",
      error: "503 Service Unavailable",
    });
    expect(paths()).toEqual(["src/p1-v1.ts", "src/p2-v1.ts"]);

    // activate() supersedes in-flight refresh, drops its late response, and reloads both pages.
    const superseded = inspector.changes.refresh(scope);
    inspector.changes.activate(scope);
    expect(getLocalDiff).toHaveBeenCalledTimes(6);

    staleRefresh.resolve(diff("src/stale-superseded.ts"));
    await superseded;
    expect(paths()).toEqual(["src/p1-v1.ts", "src/p2-v1.ts"]);

    reopenP1.resolve(diff("src/p1-v3.ts", "50-v3"));
    await vi.waitFor(() => expect(getLocalDiff).toHaveBeenCalledTimes(7));
    reopenP2.resolve(diff("src/p2-v3.ts"));
    await vi.waitFor(() => expect(inspector.changes.getView(scope).stale).toBe(false));
    expect(paths()).toEqual(["src/p1-v3.ts", "src/p2-v3.ts"]);

    inspector.destroy();
  });

  it("handles append failure after activate and late append across scopes", async () => {
    const failedAppend = deferred<WorkspaceDiff>();
    const lateAppend = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce({ files: [makeDiffFile("src/p1.ts")], nextCursor: "50", truncated: false })
      .mockReturnValueOnce(failedAppend.promise)
      .mockResolvedValueOnce({ files: [makeDiffFile("src/p1-v2.ts")], nextCursor: "50-v2", truncated: false })
      .mockReturnValueOnce(lateAppend.promise)
      .mockRejectedValueOnce(new Error("Scope B failure"));

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A", [
      makeProject("repo-a", "/repo/a"),
      makeProject("repo-b", "/repo/b"),
    ]);
    const scopeAll = makeScope(session);

    await inspector.changes.refresh(scopeAll);
    const pendingFailed = inspector.changes.loadMore(scopeAll);
    inspector.changes.activate(scopeAll);
    failedAppend.reject(new Error("502 Bad Gateway"));
    await pendingFailed;

    expect(getLocalDiff).toHaveBeenCalledTimes(2);
    expect(inspector.changes.getView(scopeAll)).toMatchObject({
      stale: true,
      staleReason: "refresh_failed",
      error: "502 Bad Gateway",
      loading: false,
      loadingMore: false,
    });
    expect(inspector.changes.getView(scopeAll).data?.files.map((f) => f.path)).toEqual(["src/p1.ts"]);

    await inspector.changes.refresh(scopeAll);
    expect(inspector.changes.getView(scopeAll)).toMatchObject({ stale: false, error: null });

    // Late append from scopeAll must not clear an error on newly selected scopeB.
    const pendingLate = inspector.changes.loadMore(scopeAll);
    const scopeB = makeScope(session, { project: "repo-b" });
    await inspector.changes.refresh(scopeB);
    expect(inspector.changes.getView(scopeB).error).toBe("Scope B failure");
    lateAppend.resolve({ files: [makeDiffFile("src/late-p2.ts")], truncated: false });
    await pendingLate;
    expect(inspector.changes.getView(scopeB).error).toBe("Scope B failure");

    inspector.destroy();
  });

  it("drops in-flight workspace mutation after clearSessions on recreated address", async () => {
    const lateAttach = deferred<Schemas["ProjectMutationResponse"]>();
    const attachProject = vi.fn<ZavodApi["attachProject"]>().mockReturnValueOnce(lateAttach.promise);
    const api = createMockApi({ attachProject });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    openWithSnapshot(session, "node-A", "sess-A");
    inspector.setAttachPath("node-A", "sess-A", "/repo/old");
    const pendingAttach = inspector.attachProject("node-A", "sess-A");

    inspector.clearSessions("node-A", ["sess-A"]);
    inspector.setAttachPath("node-A", "sess-A", "/repo/recreated");
    lateAttach.reject(new Error("Late failure from deleted session"));

    expect(await pendingAttach).toBe(false);
    expect(inspector.getWorkspaceState("node-A", "sess-A")).toEqual({
      attachPath: "/repo/recreated",
      mutating: false,
      mutationError: null,
    });

    inspector.destroy();
  });

  it("isolates workspace scrollTop by (nodeId, sessionId), clamps invalid values, and cleans up on clearSessions and destroy", () => {
    const api = createMockApi();
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    inspector.setWorkspaceScrollTop("node-A", "shared-id", 480);
    expect(inspector.getWorkspaceScrollTop("node-A", "shared-id")).toBe(480);
    expect(inspector.getWorkspaceScrollTop("node-B", "shared-id")).toBe(0);
    expect(inspector.getWorkspaceScrollTop("node-A", "other")).toBe(0);
    expect(inspector.getWorkspaceScrollTop(null, "shared-id")).toBe(0);

    inspector.setWorkspaceScrollTop("node-B", "shared-id", -25);
    expect(inspector.getWorkspaceScrollTop("node-B", "shared-id")).toBe(0);
    inspector.setWorkspaceScrollTop("node-B", "shared-id", Number.NaN);
    expect(inspector.getWorkspaceScrollTop("node-B", "shared-id")).toBe(0);

    inspector.clearSessions("node-A", ["shared-id"]);
    expect(inspector.getWorkspaceScrollTop("node-A", "shared-id")).toBe(0);

    inspector.setWorkspaceScrollTop("node-A", "sess-B", 310);
    inspector.destroy();
    expect(inspector.getWorkspaceScrollTop("node-A", "sess-B")).toBe(0);
  });

  it("invalidates open file viewer, in-flight reads, and active diff on project detach, same-name rebind, and nodeEpoch change", async () => {
    const lateFile = deferred<FileContent>();
    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockResolvedValueOnce({
        path: "/repo/a/src/app.ts",
        content: "secret-repo-a-content",
        sizeBytes: 21,
        binary: false,
        truncated: false,
      })
      .mockReturnValueOnce(lateFile.promise);

    const api = createMockApi({
      readSessionFile,
      getLocalDiff: vi.fn<ZavodApi["getLocalDiff"]>().mockResolvedValue({
        files: [makeDiffFile("src/app.ts", { projectName: "repo-a" })],
        truncated: false,
      }),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    const onRootRevoked = vi.fn();

    const projA: ProjectRef = {
      name: "repo-a",
      canonicalPath: "/repo/a",
      kind: "repo",
      bindingId: "bind-1",
      addedAt: "2026-01-01T00:00:00Z",
    };
    const subId = openWithSnapshot(session, "node-A", "sess-A", [projA]);

    const scope = makeScope(session);
    await inspector.changes.refresh(scope);
    expect(inspector.changes.getView(scope).data?.files).toHaveLength(1);

    await inspector.openFile(
      "node-A",
      "sess-A",
      "k1",
      "/repo/a/src/app.ts",
      null,
      "src/app.ts",
    );
    inspector.setViewerInFileSearch("secret", 0);
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.file?.content).toBe("secret-repo-a-content");

    // Detach repo-a via WS -> open file, in-file search, and cached diff are cleared immediately.
    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:01:00Z",
          payload: {
            kind: "session",
            action: "project_detached",
            projectName: "repo-a",
          },
        },
      ],
    });
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      session.session !== null,
      { nodeEpoch: "epoch-1", projects: session.projects, onRootRevoked },
    );

    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();
    expect(inspector.viewer.inFileQuery).toBe("");
    expect(inspector.changes.getView(scope).data).toBeNull();
    expect(onRootRevoked).toHaveBeenCalledTimes(1);

    // Re-attach a DIFFERENT directory under the same project name "repo-a".
    const projARebound: ProjectRef = {
      name: "repo-a",
      canonicalPath: "/repo/a-new",
      kind: "repo",
      bindingId: "bind-2",
      addedAt: "2026-01-01T00:02:00Z",
    };
    session.projects = [projARebound];
    const pendingRebound = inspector.openFile(
      "node-A",
      "sess-A",
      "k2",
      "/repo/a-new/src/app.ts",
      null,
      "src/app.ts",
    );

    // Change nodeEpoch while read is in flight -> late response must be dropped!
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      session.session !== null,
      { nodeEpoch: "epoch-2", projects: session.projects, onRootRevoked },
    );
    expect(inspector.viewer.open).toBe(false);

    lateFile.resolve({
      path: "/repo/a-new/src/app.ts",
      content: "late-response-must-be-dropped",
      sizeBytes: 29,
      binary: false,
      truncated: false,
    });
    await pendingRebound;
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();

    inspector.destroy();
  });

  it("aggregates truncation flags across multi-page diffs so earlier page truncation is never overwritten", async () => {
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/p1.ts", { truncated: true })],
        nextCursor: "50",
        truncated: true,
      })
      .mockResolvedValueOnce({
        files: [makeDiffFile("src/p2.ts", { truncated: false })],
        truncated: false,
      });

    const api = createMockApi({ getLocalDiff });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    openWithSnapshot(session, "node-A", "sess-A", [makeProject("repo-a", "/repo/a")]);
    const scope = makeScope(session);

    await inspector.changes.refresh(scope);
    expect(inspector.changes.getView(scope).data?.truncated).toBe(true);

    await inspector.changes.loadMore(scope);
    const view = inspector.changes.getView(scope);
    expect(view.data?.files.map((f) => f.path)).toEqual(["src/p1.ts", "src/p2.ts"]);
    expect(view.data?.truncated).toBe(true);
    expect(view.hasTruncatedPatches).toBe(true);
    expect(view.incomplete).toBe(true);

    inspector.destroy();
  });

  it("closes open file viewer on normal session switch WITHOUT calling onRootRevoked", async () => {
    const api = createMockApi({
      readSessionFile: vi.fn<ZavodApi["readSessionFile"]>().mockResolvedValue({
        path: "/repo/a/src/app.ts",
        content: "hello",
        sizeBytes: 5,
        binary: false,
        truncated: false,
      }),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    const onRootRevoked = vi.fn();

    openWithSnapshot(session, "node-A", "sess-A", [makeProject("repo-a", "/repo/a")]);
    await inspector.openFile(
      "node-A",
      "sess-A",
      "k1",
      "/repo/a/src/app.ts",
      null,
      "src/app.ts",
    );
    expect(inspector.viewer.open).toBe(true);

    // Switch normally to sess-B -> viewer closes, but sess-A's root is NOT revoked.
    openWithSnapshot(session, "node-A", "sess-B", []);
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      session.session !== null,
      { nodeEpoch: "epoch-1", projects: session.projects, onRootRevoked },
    );

    expect(inspector.viewer.open).toBe(false);
    expect(onRootRevoked).not.toHaveBeenCalled();

    inspector.destroy();
  });

  it("flags cursorShifted when paginated diff pages come from different git revisions (F5)", async () => {
    let call = 0;
    const api = createMockApi({
      getLocalDiff: vi.fn<ZavodApi["getLocalDiff"]>(async () => {
        call += 1;
        if (call === 1) {
          return {
            files: [makeDiffFile("a.ts", { projectName: "repo-a" })],
            truncated: false,
            nextCursor: "1",
            headSha: "sha-rev-A",
            mergeBaseSha: "sha-base-1",
          };
        }
        return {
          files: [makeDiffFile("b.ts", { projectName: "repo-a" })],
          truncated: false,
          headSha: "sha-rev-B",
          mergeBaseSha: "sha-base-1",
        };
      }),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A", [makeProject("repo-a", "/repo/a")]);

    const scope = makeScope(session);
    await inspector.changes.refresh(scope);
    await inspector.changes.loadMore(scope);

    const view = inspector.changes.getView(scope);
    expect(view.cursorShifted).toBe(true);
    expect(view.data?.files.map((f) => f.path)).toEqual(["a.ts"]);
    inspector.destroy();
  });

  it("flags cursorShifted across multi-repo pages when per-project leftRef changes despite empty top-level headSha (F5)", async () => {
    let call = 0;
    const api = createMockApi({
      getLocalDiff: vi.fn<ZavodApi["getLocalDiff"]>(async () => {
        call += 1;
        if (call === 1) {
          return {
            files: [
              makeDiffFile("a1.ts", { projectName: "repo-a", leftRef: "aaaa1111" }),
              makeDiffFile("new.ts", { projectName: "repo-a", status: "added", leftRef: "" }),
            ],
            truncated: false,
            nextCursor: "2",
          };
        }
        return {
          files: [
            makeDiffFile("a2.ts", { projectName: "repo-a", leftRef: "bbbb2222" }),
          ],
          truncated: false,
        };
      }),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A", [
      makeProject("repo-a", "/repo/a"),
      makeProject("repo-b", "/repo/b"),
    ]);

    const scope = makeScope(session);
    await inspector.changes.refresh(scope);
    await inspector.changes.loadMore(scope);

    const view = inspector.changes.getView(scope);
    expect(view.cursorShifted).toBe(true);
    expect(view.data?.files.map((f) => f.path)).toEqual(["a1.ts", "new.ts"]);
    inspector.destroy();
  });

  it("flags cursorShifted when server rejects a stale multi-repo cursor with 409 Conflict (F5)", async () => {
    let call = 0;
    const api = createMockApi({
      getLocalDiff: vi.fn<ZavodApi["getLocalDiff"]>(async () => {
        call += 1;
        if (call === 1) {
          return {
            files: [makeDiffFile("a50.ts", { projectName: "repo-a", leftRef: "aaaa1111" })],
            truncated: false,
            nextCursor: "50.0123456789abcdef",
          };
        }
        throw new ApiError(409, "conflict", "conflict: diff cursor shifted");
      }),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A", [
      makeProject("repo-a", "/repo/a"),
      makeProject("repo-b", "/repo/b"),
    ]);

    const scope = makeScope(session);
    await inspector.changes.refresh(scope);
    await inspector.changes.loadMore(scope);

    const view = inspector.changes.getView(scope);
    expect(view.cursorShifted).toBe(true);
    expect(view.data?.files.map((f) => f.path)).toEqual(["a50.ts"]);
    inspector.destroy();
  });

  it("resets commit mode on project switch and tracks explicit user mode selection", () => {
    const api = createMockApi();
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    inspector.changes.setProjectFilter("node-A", "sess-A", "repo-a");
    inspector.changes.setDiffMode("node-A", "sess-A", "commit", {
      commit: "deadbeef",
      userInitiated: false,
    });
    expect(inspector.changes.getDiffMode("node-A", "sess-A")).toBe("commit");
    expect(inspector.changes.getSelectedCommit("node-A", "sess-A")).toBe("deadbeef");
    expect(inspector.changes.hasUserChosenDiffMode("node-A", "sess-A")).toBe(false);

    // Switching project filter must drop repo-a's commit SHA and return to working mode.
    inspector.changes.setProjectFilter("node-A", "sess-A", "repo-b");
    expect(inspector.changes.getDiffMode("node-A", "sess-A")).toBe("working");
    expect(inspector.changes.getSelectedCommit("node-A", "sess-A")).toBe("");

    inspector.changes.setDiffMode("node-A", "sess-A", "branch", { userInitiated: true });
    expect(inspector.changes.hasUserChosenDiffMode("node-A", "sess-A")).toBe(true);
    inspector.destroy();
  });

  it("tracks viewer scrollTop without replacing the reactive viewer snapshot", async () => {
    const api = createMockApi({
      readSessionFile: vi.fn<ZavodApi["readSessionFile"]>(async (_n, _s, path) => ({
        path,
        content: "a\nb\nc",
        binary: false,
        sizeBytes: 5,
        truncated: false,
      })),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A", [makeProject("repo-a", "/repo/a")]);

    // Closed viewer ignores scroll updates and reports 0.
    inspector.setViewerScrollTop(400);
    expect(inspector.getViewerScrollTop()).toBe(0);

    await inspector.openFile("node-A", "sess-A", "k1", "/repo/a/src/a.ts", null, undefined, {
      scrollTop: 120,
    });
    expect(inspector.getViewerScrollTop()).toBe(120);

    const viewerBeforeScroll = inspector.viewer;
    inspector.setViewerScrollTop(680);
    expect(inspector.getViewerScrollTop()).toBe(680);
    // Must not allocate a new viewer snapshot, otherwise Svelte $state.raw invalidates FileViewerModal effects.
    expect(inspector.viewer).toBe(viewerBeforeScroll);

    inspector.setViewerScrollTop(-15);
    expect(inspector.getViewerScrollTop()).toBe(0);
    inspector.setViewerScrollTop(Number.NaN);
    expect(inspector.getViewerScrollTop()).toBe(0);

    inspector.setViewerScrollTop(540);
    await inspector.refreshOpenFile();
    expect(inspector.getViewerScrollTop()).toBe(540);

    inspector.closeFile();
    expect(inspector.getViewerScrollTop()).toBe(0);
    inspector.destroy();
  });

  it("opens outside absolute paths with host root, survives project detach, and closes on epoch/session change", async () => {
    const api = createMockApi({
      readSessionFile: vi.fn<ZavodApi["readSessionFile"]>(async (_n, _s, path) => ({
        path,
        content: "# Worktree README\n",
        binary: false,
        sizeBytes: 18,
        truncated: false,
      })),
    });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    const proj = makeProject("repo-a", "/repo/a");
    openWithSnapshot(session, "node-A", "sess-A", [proj]);

    const wtFile = "/Users/dev/.agent-kit/tasks/docs/repo-a/README.md";
    await inspector.openFile("node-A", "sess-A", wtFile, wtFile);

    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.root?.rootKind).toBe("host");
    expect(inspector.viewer.file?.content).toBe("# Worktree README\n");

    // Detaching an unrelated project must keep the host file open.
    session.projects = [];
    inspector.syncActiveSession("node-A", "sess-A", session.openGeneration, true, {
      nodeEpoch: "epoch-1",
      projects: [],
    });
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.requestedPath).toBe(wtFile);

    // Changing nodeEpoch invalidates and closes the host file.
    inspector.syncActiveSession("node-A", "sess-A", session.openGeneration, true, {
      nodeEpoch: "epoch-2",
      projects: [],
    });
    expect(inspector.viewer.open).toBe(false);
    inspector.destroy();
  });

  it("uses synced nodeEpoch consistently in openFile and refreshOpenFile and never strands loading when root authorization drops in flight", async () => {
    const firstFile: FileContent = {
      path: "/repo/a/AGENTS.md",
      content: "# AGENTS",
      sizeBytes: 8,
      binary: false,
      truncated: false,
    };
    const inFlightResolve = deferred<FileContent>();
    const inFlightReject = deferred<FileContent>();
    const superseded = deferred<FileContent>();
    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockResolvedValueOnce(firstFile)
      .mockResolvedValueOnce(firstFile)
      .mockReturnValueOnce(inFlightResolve.promise)
      .mockReturnValueOnce(inFlightReject.promise)
      .mockReturnValueOnce(superseded.promise)
      .mockResolvedValueOnce(firstFile);

    const api = createMockApi({ readSessionFile });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const projA: ProjectRef = {
      name: "repo-a",
      canonicalPath: "/repo/a",
      kind: "repo",
      bindingId: "bind-1",
      addedAt: "2026-01-01T00:00:00Z",
    };
    openWithSnapshot(session, "node-A", "sess-A", [projA]);

    // Sync active session with a newer live nodeEpoch ("epoch-2") while session cursor still holds "epoch-1".
    const onRootRevoked = vi.fn();
    inspector.syncActiveSession("node-A", "sess-A", session.openGeneration, true, {
      nodeEpoch: "epoch-2",
      projects: session.projects,
      onRootRevoked,
    });

    // Opening with a stale epoch-1 root must be rejected immediately without calling readSessionFile.
    const staleRoot = buildProjectRootIdentity("node-A", "epoch-1", "sess-A", projA);
    await inspector.openFile("node-A", "sess-A", "k-stale", "/repo/a/AGENTS.md", null, "AGENTS.md", {
      root: staleRoot,
    });
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.loading).toBe(false);
    expect(readSessionFile).not.toHaveBeenCalled();

    // Opening with an epoch-2 root matching syncedActiveSession succeeds and refreshOpenFile agrees.
    const liveRoot = buildProjectRootIdentity("node-A", "epoch-2", "sess-A", projA);
    await inspector.openFile("node-A", "sess-A", "k-live", "/repo/a/AGENTS.md", null, "AGENTS.md", {
      root: liveRoot,
    });
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.file?.content).toBe("# AGENTS");

    await inspector.refreshOpenFile();
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(false);
    expect(readSessionFile).toHaveBeenCalledTimes(2);

    // If root authorization drops in flight BEFORE syncActiveSession runs (resolve path),
    // openFile must close the viewer and notify onRootRevoked once without double-firing on later sync.
    const pendingResolve = inspector.openFile(
      "node-A",
      "sess-A",
      "k-resolve",
      "/repo/a/AGENTS.md",
      null,
      "AGENTS.md",
      { root: liveRoot },
    );
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(true);
    session.projects = [];
    inFlightResolve.resolve(firstFile);
    await pendingResolve;
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.file).toBeNull();
    expect(onRootRevoked).toHaveBeenCalledTimes(1);
    expect(onRootRevoked).toHaveBeenLastCalledWith(liveRoot);
    inspector.syncActiveSession("node-A", "sess-A", session.openGeneration, true, {
      nodeEpoch: "epoch-2",
      projects: session.projects,
      onRootRevoked,
    });
    expect(onRootRevoked).toHaveBeenCalledTimes(1);

    // Same guarantee on the reject path when root authorization drops in flight.
    session.projects = [projA];
    const pendingReject = inspector.openFile(
      "node-A",
      "sess-A",
      "k-reject",
      "/repo/a/AGENTS.md",
      null,
      "AGENTS.md",
      { root: liveRoot },
    );
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(true);
    session.projects = [];
    inFlightReject.reject(new Error("403 forbidden"));
    await pendingReject;
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.error).toBeNull();
    expect(onRootRevoked).toHaveBeenCalledTimes(2);
    expect(onRootRevoked).toHaveBeenLastCalledWith(liveRoot);
    inspector.syncActiveSession("node-A", "sess-A", session.openGeneration, true, {
      nodeEpoch: "epoch-2",
      projects: session.projects,
      onRootRevoked,
    });
    expect(onRootRevoked).toHaveBeenCalledTimes(2);

    // Negative control: a superseded request settling after a newer openFile must not close the newer viewer.
    session.projects = [projA];
    const pendingOld = inspector.openFile(
      "node-A",
      "sess-A",
      "k-old",
      "/repo/a/OLD.md",
      null,
      "OLD.md",
      { root: liveRoot },
    );
    await inspector.openFile(
      "node-A",
      "sess-A",
      "k-new",
      "/repo/a/AGENTS.md",
      null,
      "AGENTS.md",
      { root: liveRoot },
    );
    superseded.resolve(firstFile);
    await pendingOld;
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.fileKey).toBe("k-new");
    expect(onRootRevoked).toHaveBeenCalledTimes(2);

    inspector.destroy();
  });

  it("drops stale synced epoch when session.history clears sessionCursor before syncActiveSession runs", async () => {
    const fileContent: FileContent = {
      path: "/repo/a/AGENTS.md",
      content: "# AGENTS after reconnect",
      sizeBytes: 24,
      binary: false,
      truncated: false,
    };
    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockResolvedValue(fileContent);
    const api = createMockApi({ readSessionFile });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const projA: ProjectRef = {
      name: "repo-a",
      canonicalPath: "/repo/a",
      kind: "repo",
      bindingId: "bind-1",
      addedAt: "2026-01-01T00:00:00Z",
    };
    openWithSnapshot(session, "node-A", "sess-A", [projA]);
    inspector.syncActiveSession("node-A", "sess-A", session.openGeneration, true, {
      nodeEpoch: "epoch-1",
      projects: session.projects,
    });

    // Reconnect starts full paged history on epoch-2, clearing sessionCursor ("epoch-1" -> undefined)
    // before Svelte $effect runs syncActiveSession.
    const nextSubId = session.resubscribe(true)!;
    session.handleFrame({
      type: "session.history",
      subId: nextSubId,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-2",
      baseSeq: 0,
      seq: 5,
      index: 0,
      done: false,
      session: makeSession({ id: "sess-A" }),
    });
    expect(session.getCursor("node-A", "sess-A")).toBeUndefined();

    // Opening a file with the new epoch-2 root must succeed instead of being rejected by stale epoch-1.
    const epoch2Root = buildProjectRootIdentity("node-A", "epoch-2", "sess-A", projA);
    await inspector.openFile("node-A", "sess-A", "k-e2", "/repo/a/AGENTS.md", null, "AGENTS.md", {
      root: epoch2Root,
    });
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.file?.content).toBe("# AGENTS after reconnect");
    expect(readSessionFile).toHaveBeenCalledTimes(1);

    inspector.destroy();
  });

  it("resolves relative files on the server: auto-opens single match, shows only existing matches on ambiguity, reports missing, falls back on 501, and ignores stale responses", async () => {
    const projA: ProjectRef = {
      name: "trino-instance",
      canonicalPath: "/repos/trino-instance",
      kind: "repo",
      bindingId: "bind-a",
      addedAt: "2026-01-01T00:00:00Z",
    };
    const projB: ProjectRef = {
      name: "trino-lib",
      canonicalPath: "/repos/trino-lib",
      kind: "repo",
      bindingId: "bind-b",
      addedAt: "2026-01-01T00:00:00Z",
    };

    const resolveSessionFile = vi.fn<NonNullable<ZavodApi["resolveSessionFile"]>>();
    const api = createMockApi({ resolveSessionFile });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);
    openWithSnapshot(session, "node-A", "sess-A", [projA, projB]);

    // 1. Single match -> calls onSelectCandidate directly with preserved line and no picker.
    resolveSessionFile.mockResolvedValueOnce({
      path: "tfvalidator-531.md",
      candidates: [
        {
          rootKind: "session",
          canonicalPath: "/tmp/session",
          fullPath: "/tmp/session/tfvalidator-531.md",
          relativePath: "tfvalidator-531.md",
        },
      ],
    });
    const selected: FileLinkCandidate[] = [];
    await inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "tfvalidator-531.md",
      42,
      (cand) => selected.push(cand),
    );
    expect(selected).toHaveLength(1);
    expect(selected[0]).toMatchObject({
      rootKind: "session",
      fullPath: "/tmp/session/tfvalidator-531.md",
      line: 42,
    });
    expect(inspector.viewer.ambiguousCandidates).toBeNull();

    // 2. Multiple existing matches -> shows only returned candidates with ambiguousFallback = false.
    resolveSessionFile.mockResolvedValueOnce({
      path: "README.md",
      candidates: [
        {
          rootKind: "project",
          projectName: "trino-instance",
          bindingId: "bind-a",
          canonicalPath: "/repos/trino-instance",
          fullPath: "/repos/trino-instance/README.md",
          relativePath: "README.md",
        },
        {
          rootKind: "session",
          canonicalPath: "/tmp/session",
          fullPath: "/tmp/session/README.md",
          relativePath: "README.md",
        },
      ],
    });
    await inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "README.md",
      null,
      (cand) => selected.push(cand),
    );
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.root).toBeNull();
    expect(inspector.viewer.ambiguousFallback).toBe(false);
    expect(inspector.viewer.ambiguousCandidates?.map((c) => c.fullPath)).toEqual([
      "/repos/trino-instance/README.md",
      "/tmp/session/README.md",
    ]);

    // 3. Zero matches -> shows honest not-found error instead of ambiguous picker.
    resolveSessionFile.mockResolvedValueOnce({
      path: "missing.md",
      candidates: [],
    });
    await inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "missing.md",
      null,
      (cand) => selected.push(cand),
    );
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.ambiguousCandidates).toBeNull();
    expect(inspector.viewer.error).toContain("missing.md");

    // 4. Legacy remote peer returning 501 -> falls back using fresh session roots (reflecting mid-flight detach).
    let rejectLegacy!: (err: unknown) => void;
    resolveSessionFile.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectLegacy = reject;
        }),
    );
    const legacyPending = inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "legacy.md",
      null,
      (cand) => selected.push(cand),
    );
    // Detach projB while 501 is in flight -> fallback must NOT include detached projB.
    session.projects = [projA];
    rejectLegacy(new ApiError(501, "bad_request", "unsupported capability: legacy peer"));
    await legacyPending;
    expect(selected).toHaveLength(2);
    expect(selected[1]).toMatchObject({
      rootKind: "project",
      projectName: "trino-instance",
      fullPath: "/repos/trino-instance/legacy.md",
    });

    // Restore both projects and verify 501 ambiguous picker lists current roots.
    session.projects = [projA, projB];
    resolveSessionFile.mockRejectedValueOnce(
      new ApiError(501, "bad_request", "unsupported capability: legacy peer"),
    );
    await inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "legacy.md",
      null,
      (cand) => selected.push(cand),
    );
    expect(inspector.viewer.loading).toBe(false);
    expect(inspector.viewer.error).toBeNull();
    expect(inspector.viewer.ambiguousFallback).toBe(true);
    expect(inspector.viewer.ambiguousCandidates?.map((c) => c.fullPath)).toEqual([
      "/repos/trino-instance/legacy.md",
      "/repos/trino-lib/legacy.md",
      "/tmp/session/legacy.md",
    ]);

    // 5. Real transport error (503) -> surfaces error without falling back to picker.
    resolveSessionFile.mockRejectedValueOnce(
      new ApiError(503, "node_offline", "node offline"),
    );
    await inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "offline.md",
      null,
      (cand) => selected.push(cand),
    );
    expect(inspector.viewer.ambiguousCandidates).toBeNull();
    expect(inspector.viewer.error).toBe("node offline");

    // 6. Superseded click aborts previous request and applies only the latest response.
    let resolveFirst!: (value: Schemas["ResolveSessionFileResponse"]) => void;
    let firstSignal: AbortSignal | undefined;
    resolveSessionFile.mockImplementationOnce((_n, _s, _p, signal) => {
      firstSignal = signal;
      return new Promise((resolve) => {
        resolveFirst = resolve;
      });
    });
    resolveSessionFile.mockResolvedValueOnce({
      path: "second.md",
      candidates: [
        {
          rootKind: "session",
          canonicalPath: "/tmp/session",
          fullPath: "/tmp/session/second.md",
          relativePath: "second.md",
        },
      ],
    });
    const firstPending = inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "first.md",
      null,
      (cand) => selected.push(cand),
    );
    await inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "second.md",
      null,
      (cand) => selected.push(cand),
    );
    expect(firstSignal?.aborted).toBe(true);
    resolveFirst({
      path: "first.md",
      candidates: [
        {
          rootKind: "session",
          canonicalPath: "/tmp/session",
          fullPath: "/tmp/session/first.md",
          relativePath: "first.md",
        },
      ],
    });
    await firstPending;
    expect(selected.at(-1)?.fullPath).toBe("/tmp/session/second.md");

    // 7. destroy() aborts in-flight resolve request and invalidates late responses.
    let resolveTeardown!: (value: Schemas["ResolveSessionFileResponse"]) => void;
    let teardownSignal: AbortSignal | undefined;
    resolveSessionFile.mockImplementationOnce((_n, _s, _p, signal) => {
      teardownSignal = signal;
      return new Promise((resolve) => {
        resolveTeardown = resolve;
      });
    });
    const teardownPending = inspector.resolveRelativeFile(
      "node-A",
      "sess-A",
      "teardown.md",
      null,
      (cand) => selected.push(cand),
    );
    const countBeforeDestroy = selected.length;
    inspector.destroy();
    expect(teardownSignal?.aborted).toBe(true);
    resolveTeardown({
      path: "teardown.md",
      candidates: [
        {
          rootKind: "session",
          canonicalPath: "/tmp/session",
          fullPath: "/tmp/session/teardown.md",
          relativePath: "teardown.md",
        },
      ],
    });
    await teardownPending;
    expect(selected).toHaveLength(countBeforeDestroy);
  });
});
