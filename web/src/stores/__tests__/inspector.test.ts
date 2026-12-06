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
import type { ZavodApi } from "../../lib/api.js";
import { InspectorStore } from "../inspector.svelte.js";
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

  it("keeps heavy diff only for the active address/revision and clears file text on close or session switch", async () => {
    const firstFile: FileContent = {
      path: "/repo/a/src/main.ts",
      content: "export const ok = true;",
      sizeBytes: 23,
      truncated: false,
      binary: false,
    };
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
    const api = createMockApi({ readSessionFile });
    const session = new SessionStore(createFakeTransport(), api);
    const inspector = new InspectorStore(session, api);

    const subA = openWithSnapshot(session, "node-A", "sess-A");
    const genA = session.openGeneration;
    const diffRev0: WorkspaceDiff = { files: [], truncated: false };
    const diffRev1: WorkspaceDiff = {
      files: [
        {
          projectName: "repo-a",
          path: "src/main.ts",
          status: "modified",
          staged: false,
          additions: 1,
          deletions: 0,
          binary: false,
          truncated: false,
          patch: "@@ -1 +1 @@\n+new",
        },
      ],
      truncated: false,
    };

    inspector.setActiveDiff("node-A", "sess-A", genA, "scope-1", 0, diffRev0);
    expect(inspector.getActiveDiff("node-A", "sess-A", genA, "scope-1", 0)).toBe(diffRev0);

    // Terminal tool call bumps workspaceRevision to 1: rev 0 diff is stale and late writes drop.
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
    expect(inspector.getActiveDiff("node-A", "sess-A", genA, "scope-1", 1)).toBeNull();
    inspector.setActiveDiff("node-A", "sess-A", genA, "scope-1", 0, diffRev0);
    expect(inspector.getActiveDiff("node-A", "sess-A", genA, "scope-1", 0)).toBeNull();

    inspector.setActiveDiff("node-A", "sess-A", genA, "scope-1", 1, diffRev1);
    expect(inspector.getActiveDiff("node-A", "sess-A", genA, "scope-1", 1)).toBe(diffRev1);

    // Closing the file viewer releases file content immediately.
    await inspector.openFile(
      "node-A",
      "sess-A",
      "repo-a:src/main.ts:u",
      "/repo/a/src/main.ts",
    );
    expect(inspector.viewer.file).toEqual(firstFile);
    inspector.closeFile();
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();

    // Pending read + session switch drops both active diff and late file response.
    const pendingRead = inspector.openFile(
      "node-A",
      "sess-A",
      "repo-a:src/main.ts:u",
      "/repo/a/src/main.ts",
    );
    expect(inspector.viewer.open).toBe(true);
    expect(inspector.viewer.loading).toBe(true);

    openWithSnapshot(session, "node-A", "sess-B");
    expect(inspector.getActiveDiff("node-A", "sess-A", genA, "scope-1", 1)).toBeNull();
    inspector.syncActiveSession(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      session.session !== null,
    );
    expect(inspector.getActiveDiff("node-A", "sess-A", genA, "scope-1", 1)).toBeNull();
    expect(inspector.viewer.open).toBe(false);
    expect(inspector.consumeViewerFocusTarget()).toEqual({
      triggerEl: null,
      fileKey: null,
    });

    resolveLateFile(firstFile);
    await pendingRead;

    expect(inspector.viewer.open).toBe(false);
    expect(inspector.viewer.file).toBeNull();
  });
});
