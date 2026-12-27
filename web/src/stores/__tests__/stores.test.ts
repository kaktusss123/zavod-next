import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  AttachmentRef,
  QueuedMessage,
  Schemas,
  Session,
  SessionSnapshotState,
  SessionSummary,
  Stream,
  StreamEvent,
  WorkspaceView,
  WSClientFrame,
} from "../../gen/client.js";
import { createApiClient } from "../../gen/client.js";
import { ApiError, createZavodApi, type ZavodApi } from "../../lib/api.js";
import { CommandIntake } from "../../lib/commandIntake.svelte.js";
import { getAcceptedAttachments } from "../../lib/sessionUploads.js";
import { createAppStores } from "../app.svelte.js";
import { ComposerStore } from "../composer.svelte.js";
import { DialogStore } from "../dialogs.svelte.js";
import { SessionStore } from "../session.svelte.js";
import { ShellStore } from "../shell.svelte.js";
import { createMockApi, createFakeTransport } from "./apiFixtures.js";

function makeSessionSummary(
  nodeId: string,
  id: string,
  title: string,
): SessionSummary {
  return {
    id,
    nodeId,
    title,
    harness: "pi",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

function makeSession(id: string, title = "Task"): Session {
  return {
    id,
    title,
    harness: "pi",
    workspaceDir: `/tmp/${id}`,
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

function makeRootStream(sessionId: string): Stream {
  return {
    id: `stream-${sessionId}`,
    sessionId,
    role: "root",
    title: "Main",
    harness: "pi",
    status: "running",
    startedAt: "2026-01-01T00:00:00Z",
  };
}

function makeSnapshotState(
  sessionId: string,
  events: StreamEvent[] = [],
): SessionSnapshotState {
  return {
    session: makeSession(sessionId),
    streams: [makeRootStream(sessionId)],
    events,
    queue: [],
    dialogs: [],
    projects: [],
    sandboxRestartRequired: false,
  };
}

function createTestIntake(
  nodeId = "work-mac",
  nodeEpoch = "e1",
): CommandIntake {
  return new CommandIntake(
    (id) =>
      id === nodeId
        ? {
            nodeId,
            name: nodeId,
            role: "hub",
            state: "online",
            nodeEpoch,
            supportsCommandIntake: true,
            capabilities: [],
          }
        : undefined,
    undefined,
    (id) => id === nodeId,
  );
}

describe("Session HTTP responses during navigation", () => {
  it.each([false, true])(
    "keeps the active view and input target when a PATCH finishes (reopened A: %s)",
    async (reopenA) => {
      let finishPatch!: (response: Response) => void;
      let patchCommandId = "cmd-patch";
      const patchResponse = new Promise<Response>((resolve) => {
        finishPatch = resolve;
      });
      const envelopes: Array<{ url: string; body: Record<string, unknown> }> = [];
      const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        envelopes.push({ url, body });
        const commandId = url.split("/").pop() ?? "cmd";
        if (body.operation === "patch_session") {
          patchCommandId = commandId;
          return patchResponse;
        }
        return Response.json({
          nodeId: "work-mac",
          nodeEpoch: "e1",
          commandId,
          sessionId: String(body.sessionId ?? ""),
          operation: "submit_input",
          state: "applied",
          replayed: false,
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        });
      });
      const intake = createTestIntake();
      const app = createAppStores({
        api: createZavodApi(
          createApiClient({ baseUrl: "https://hub.example", fetch: fetch as unknown as typeof globalThis.fetch }),
          "https://hub.example",
          fetch as unknown as typeof globalThis.fetch,
          intake,
        ),
      });
      const { session, composer } = app;
      const nodeId = "work-mac";
      const open = (sessionId: string, title: string, seq: number): void => {
        const subId = session.open(nodeId, sessionId);
        session.handleFrame({
          type: "session.snapshot", subId, nodeId, sessionId, nodeEpoch: "e1", seq,
          state: { ...makeSnapshotState(sessionId), session: makeSession(sessionId, title) },
        });
      };

      try {
        open("sess-A", "Original A", 10);
        composer.setDraftText(nodeId, "sess-A", "Keep draft A");
        const patch = session.patchSession({ title: "Delayed A" });
        open("sess-B", "Current B", 20);
        composer.setDraftText(nodeId, "sess-B", "Send from B");

        if (reopenA) {
          open("sess-A", "Newer A", 25);
        }
        finishPatch(
          Response.json({
            nodeId: "work-mac",
            nodeEpoch: "e1",
            commandId: patchCommandId,
            sessionId: "sess-A",
            operation: "patch_session",
            state: "applied",
            replayed: false,
          }),
        );
        await patch;

        if (reopenA) {
          expect(session.session?.title).toBe("Newer A");
          open("sess-B", "Current B", 26);
        }

        // Use the same node and session data that App supplies to Composer.
        expect(session.activeNodeId).toBe(nodeId);
        expect(session.session).not.toBeNull();
        await composer.submitInput(session.activeNodeId!, session.session!.id);

        expect(envelopes).toHaveLength(2);
        expect(envelopes[0].body).toEqual({
          operation: "patch_session",
          sessionId: "sess-A",
          body: { title: "Delayed A" },
        });
        expect(envelopes[1].body).toEqual({
          operation: "submit_input",
          sessionId: "sess-B",
          body: { mode: "send", text: "Send from B" },
        });
        expect(session.session?.title).toBe("Current B");
        expect(composer.getDraft(nodeId, "sess-A").text).toBe("Keep draft A");
        expect(composer.getDraft(nodeId, "sess-B").text).toBe("");
      } finally {
        app.destroy();
      }
    },
  );

  it("isolates pending deletion and read errors when the same session ID is open on another node", async () => {
    let finishDelete!: (result: Schemas["DeleteSessionResponse"]) => void;
    let failDiff!: (error: Error) => void;
    const readError = new Error("Cannot read diff");
    const deleted = { sessionId: "shared-id", deleted: true };
    const deleteSession = vi.fn<ZavodApi["deleteSession"]>()
      .mockImplementationOnce(() => new Promise((resolve) => {
        finishDelete = resolve;
      }))
      .mockResolvedValueOnce(deleted);
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>()
      .mockImplementationOnce(() => new Promise((_resolve, reject) => {
        failDiff = reject;
      }))
      .mockRejectedValueOnce(readError);
    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ deleteSession, getLocalDiff }),
    );

    session.open("node-A", "shared-id");
    const pendingDelete = session.deleteActiveSession();
    const pendingDiff = session.getLocalDiff();
    const pendingResults = Promise.allSettled([pendingDelete, pendingDiff]);
    session.open("node-B", "shared-id");

    finishDelete(deleted);
    failDiff(readError);
    expect(await pendingResults).toEqual([
      { status: "fulfilled", value: false },
      { status: "fulfilled", value: null },
    ]);
    expect(session.activeNodeId).toBe("node-B");
    expect(session.activeSessionId).toBe("shared-id");
    expect(deleteSession).toHaveBeenCalledWith("node-A", "shared-id");

    // Both endpoints still deliver their results for the current view.
    const currentDiff = session.getLocalDiff();
    session.resubscribe(true);
    await expect(currentDiff).rejects.toBe(readError);
    await expect(session.deleteActiveSession()).resolves.toBe(true);
    expect(session.activeNodeId).toBeNull();
    expect(deleteSession).toHaveBeenLastCalledWith("node-B", "shared-id");
  });
  it.each([null, "Restart rejected"])(
    "settles the restart after selecting the current session again (error: %s)",
    async (error) => {
      let finishRestart!: () => void;
      const restartSession = vi.fn<ZavodApi["restartSession"]>()
        .mockImplementationOnce(() => new Promise((resolve, reject) => {
          finishRestart = () => {
            if (error) reject(new ApiError(400, "bad_request", error));
            else resolve({ ok: true });
          };
        }))
        .mockResolvedValueOnce({ ok: true });
      const session = new SessionStore(createFakeTransport(), createMockApi({ restartSession }));
      const firstSubscription = session.open("node-A", "sess-A");
      const pendingRestart = session.restart();

      expect(session.open("node-A", "sess-A")).not.toBe(firstSubscription);
      expect(session.restarting).toBe(true);
      await session.restart();
      expect(restartSession).toHaveBeenCalledTimes(1);

      finishRestart();
      await pendingRestart;
      expect(session.restarting).toBe(false);
      expect(session.restartError).toBe(error);
      await session.restart();
      expect(restartSession).toHaveBeenCalledTimes(2);
      expect(session.restartError).toBeNull();
    },
  );

  it.each([
    ["node-B", "shared-id"],
    ["node-A", "sess-B"],
  ])("isolates a stale restart from another session address %s/%s", async (
    nextNodeId,
    nextSessionId,
  ) => {
    let rejectOldRestart!: (error: Error) => void;
    let finishNewRestart!: (response: Schemas["AckResponse"]) => void;
    const restartSession = vi.fn<ZavodApi["restartSession"]>()
      .mockImplementationOnce(() => new Promise((_resolve, reject) => {
        rejectOldRestart = reject;
      }))
      .mockImplementationOnce(() => new Promise((resolve) => {
        finishNewRestart = resolve;
      }));
    const session = new SessionStore(createFakeTransport(), createMockApi({ restartSession }));
    session.open("node-A", "shared-id");
    const oldRestart = session.restart();
    expect(session.restarting).toBe(true);
    await session.restart();
    expect(restartSession).toHaveBeenCalledTimes(1);

    session.open(nextNodeId, nextSessionId);
    const newRestart = session.restart();
    rejectOldRestart(new Error("old restart failed"));
    await oldRestart;
    expect(session.restarting).toBe(true);
    expect(session.restartError).toBeNull();

    finishNewRestart({ ok: true });
    await newRestart;
    expect(session.restarting).toBe(false);
    expect(restartSession.mock.calls).toEqual([
      ["node-A", "shared-id"],
      [nextNodeId, nextSessionId],
    ]);
  });

  it("keeps in-flight restart addressed across A -> B -> A without starting a duplicate restart", async () => {
    let finishRestart!: (response: Schemas["AckResponse"]) => void;
    const restartSession = vi.fn<ZavodApi["restartSession"]>(
      () => new Promise((resolve) => {
        finishRestart = resolve;
      }),
    );
    const session = new SessionStore(createFakeTransport(), createMockApi({ restartSession }));
    session.open("node-A", "shared-id");
    const pending = session.restart();
    expect(session.restarting).toBe(true);

    session.open("node-A", "sess-B");
    expect(session.restarting).toBe(false);

    session.open("node-A", "shared-id");
    expect(session.restarting).toBe(true);
    await session.restart();
    expect(restartSession).toHaveBeenCalledTimes(1);

    finishRestart({ ok: true });
    await pending;
    expect(session.restarting).toBe(false);
  });

});

describe("ShellStore & SessionStore cursor isolation and WS lifecycle", () => {
  it("shell.delta(seq=105) does NOT block session.events(seq=104) on the same node", () => {
    const transport = createFakeTransport();
    const shell = new ShellStore(transport);
    const session = new SessionStore(transport);

    // Initialize shell slice for work-mac at seq=100
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "work-mac",
      nodeEpoch: "epoch-1",
      seq: 100,
      items: [makeSessionSummary("work-mac", "sess-A", "Alpha")],
    });

    // Open session A and receive snapshot at seq=100
    const subId = session.open("work-mac", "sess-A");
    session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 100,
      state: makeSnapshotState("sess-A"),
    });

    // Shell advances to seq=105 on the SAME node
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "work-mac",
      nodeEpoch: "epoch-1",
      seq: 105,
      upserts: [makeSessionSummary("work-mac", "sess-B", "Beta")],
      removedIds: [],
    });

    expect(shell.shellCursor["work-mac"]).toEqual({
      nodeEpoch: "epoch-1",
      seq: 105,
    });
    expect(session.getCursor("work-mac", "sess-A")).toEqual({
      nodeEpoch: "epoch-1",
      seq: 100,
    });

    // Session event at seq=104 MUST still be applied!
    const ev104: StreamEvent = {
      seq: 104,
      sessionId: "sess-A",
      streamId: "stream-sess-A",
      createdAt: "2026-01-01T00:01:00Z",
      payload: {
        kind: "message",
        role: "assistant",
        text: "Applied despite shell seq 105",
      },
    };

    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [ev104],
    });

    expect(session.events).toHaveLength(1);
    expect(session.events[0].seq).toBe(104);
    expect(session.getCursor("work-mac", "sess-A")).toEqual({
      nodeEpoch: "epoch-1",
      seq: 104,
    });
  });

  it("switching from session A to B changes activeSubId and drops late frames for A", () => {
    const transport = createFakeTransport();
    let seqId = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++seqId}`);

    const subA = session.open("work-mac", "sess-A");
    expect(subA).toBe("sub-1");
    session.handleFrame({
      type: "session.snapshot",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 10,
      state: makeSnapshotState("sess-A"),
    });
    expect(session.session?.id).toBe("sess-A");

    // Switch to session B
    const subB = session.open("work-mac", "sess-B");
    expect(subB).toBe("sub-2");
    expect(session.activeSubId).toBe(subB);
    expect(subB).not.toBe(subA);

    // Must have sent unsubscribe for subA and subscribe for subB
    expect(transport.sent).toContainEqual({
      type: "unsubscribe.session",
      subId: subA,
    });
    expect(transport.sent).toContainEqual({
      type: "subscribe.session",
      subId: subB,
      nodeId: "work-mac",
      sessionId: "sess-B",
      historyPages: true,
      deferToolBodies: true,
    });

    // Receive snapshot for B
    session.handleFrame({
      type: "session.snapshot",
      subId: subB,
      nodeId: "work-mac",
      sessionId: "sess-B",
      nodeEpoch: "epoch-1",
      seq: 20,
      state: makeSnapshotState("sess-B"),
    });
    expect(session.session?.id).toBe("sess-B");
    expect(session.events).toHaveLength(0);

    // Late frames for session A (with subA or even mismatched sessionId) MUST be dropped
    session.handleFrame({
      type: "session.events",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 11,
          sessionId: "sess-A",
          streamId: "stream-sess-A",
          createdAt: "2026-01-01T00:02:00Z",
          payload: { kind: "message", role: "assistant", text: "Late frame A" },
        },
      ],
    });
    session.handleFrame({
      type: "session.snapshot",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 12,
      state: makeSnapshotState("sess-A"),
    });
    session.handleFrame({
      type: "session.resync_required",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      reason: "seq_gap",
    });

    expect(session.session?.id).toBe("sess-B");
    expect(session.activeSubId).toBe(subB);
    expect(session.events).toHaveLength(0);
    expect(session.resyncing).toBe(false);
  });

  it("keeps a completed session idle when a steer delivery finishes or becomes uncertain", () => {
    const session = new SessionStore(createFakeTransport());
    const sessionId = "sess-steer";
    const subId = session.open("work-mac", sessionId);
    session.handleFrame({
      type: "session.snapshot",
      subId, nodeId: "work-mac", sessionId, nodeEpoch: "e1", seq: 10,
      state: makeSnapshotState(sessionId),
    });

    const events = ([
      { kind: "message", role: "user", text: "Start", deliveryAttemptId: "primary" },
      { kind: "message", role: "user", text: "Steer once", deliveryAttemptId: "steer-1" },
      { kind: "message", role: "user", text: "Steer again", deliveryAttemptId: "steer-2" },
      { kind: "turn", status: "completed" },
      { kind: "turn", status: "started", deliveryAttemptId: "steer-1", deliveryState: "delivered" },
      { kind: "turn", status: "uncertain", deliveryAttemptId: "steer-2", deliveryState: "uncertain" },
    ] satisfies StreamEvent["payload"][]).map((payload, index): StreamEvent => ({
      seq: 11 + index,
      sessionId,
      streamId: `stream-${sessionId}`,
      turnId: "turn",
      createdAt: "2026-01-01T00:00:00Z",
      payload,
    }));
    session.handleFrame({
      type: "session.events",
      subId, nodeId: "work-mac", sessionId, nodeEpoch: "e1", events,
    });

    expect(session.session?.status).toBe("idle");
    expect(session.hasUncertain).toBe(true);
  });

  it("shell.snapshot(nodeId=mac) updates ONLY mac slice and leaves home-vm untouched", () => {
    const transport = createFakeTransport();
    const shell = new ShellStore(transport);

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "home-vm",
      nodeEpoch: "vm-epoch-1",
      seq: 42,
      items: [makeSessionSummary("home-vm", "vm-1", "VM Task 1")],
    });

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "mac",
      nodeEpoch: "mac-epoch-1",
      seq: 10,
      items: [makeSessionSummary("mac", "mac-1", "Mac Task 1")],
    });

    // Replace mac snapshot with new epoch and items
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "mac",
      nodeEpoch: "mac-epoch-2",
      seq: 3,
      items: [
        makeSessionSummary("mac", "mac-2", "Mac Task 2"),
        makeSessionSummary("mac", "mac-3", "Mac Task 3"),
      ],
    });

    // mac updated
    expect(shell.sessionsByNode["mac"].map((s) => s.id)).toEqual([
      "mac-2",
      "mac-3",
    ]);
    expect(shell.shellCursor["mac"]).toEqual({
      nodeEpoch: "mac-epoch-2",
      seq: 3,
    });

    // home-vm completely untouched
    expect(shell.sessionsByNode["home-vm"].map((s) => s.id)).toEqual(["vm-1"]);
    expect(shell.shellCursor["home-vm"]).toEqual({
      nodeEpoch: "vm-epoch-1",
      seq: 42,
    });
  });

  it("keeps single upserts sorted across moves, ties, inserts and a batch removal", () => {
    const removed = vi.fn();
    const shell = new ShellStore(createFakeTransport(), undefined, removed);
    const node = { nodeId: "mac", nodeEpoch: "e1" };
    const item = (id: string, day: number) => ({
      ...makeSessionSummary("mac", id, id),
      updatedAt: `2026-01-0${day}T00:00:00Z`,
    });
    shell.handleFrame({
      type: "shell.snapshot", ...node, seq: 1, items: [item("c", 2), item("a", 3)],
    });
    shell.handleFrame({
      type: "shell.snapshot", nodeId: "vm", nodeEpoch: "vm-e1", seq: 10,
      items: [makeSessionSummary("vm", "a", "Other node")],
    });
    const previous = shell.sessionsByNode;
    const ids = () => shell.sessionsByNode.mac.map((s) => s.id);
    const update = (seq: number, entry: SessionSummary) => {
      shell.handleFrame({ type: "shell.delta", ...node, seq, upserts: [entry], removedIds: [] });
    };
    update(2, item("b", 2));
    expect(ids()).toEqual(["a", "b", "c"]);
    update(3, item("a", 1));
    expect(ids()).toEqual(["b", "c", "a"]);
    update(4, item("c", 4));
    expect(ids()).toEqual(["c", "b", "a"]);
    update(5, { ...item("b", 2), title: "Renamed" });
    expect(shell.getSessionSummary("mac", "b")?.title).toBe("Renamed");
    expect(previous.mac.map((s) => s.id)).toEqual(["a", "c"]);
    expect(shell.sessionsByNode.vm).toBe(previous.vm);
    shell.handleFrame({
      type: "shell.delta", ...node, seq: 6, upserts: [item("d", 3), item("a", 4)],
      removedIds: ["a", "b"],
    });
    expect(ids()).toEqual(["a", "c", "d"]);
    expect(removed).toHaveBeenCalledExactlyOnceWith("mac", ["b"]);
    expect(shell.shellCursor.mac.seq).toBe(6);
  });

  it("hides only missing harnesses and restores them on a fresh catalog", async () => {
    const cap: Schemas["Capabilities"] = {
      harness: "pi", supportsSteer: false, supportsThinking: false, supportsNativeResume: true,
      supportsSubagents: false, dialogAnswerMode: "protocol_acked", models: [], permissionModes: [],
    };
    const catalog: Schemas["ListNodesResponse"] = {
      localNodeId: "mac",
      nodes: [{ nodeId: "mac", name: "Mac", role: "local", state: "online", capabilities: [
        { ...cap, availability: "missing" },
        { ...cap, harness: "codex", availability: "auth_required" },
        { ...cap, harness: "agy" },
      ] }],
    };
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes: async () => catalog }));
    await shell.loadNodes();
    expect(shell.getNodeCapabilities("mac").map(c => c.harness)).toEqual(["codex", "agy"]);
    catalog.nodes[0].capabilities[0].availability = "ready";
    await shell.loadNodes();
    expect(shell.getHarnessCapabilities("mac", "pi")?.availability).toBe("ready");
  });

  it("tracks per-node summary reconciliation independently across reconnect, voluntary subscribe, REST catalog, deltas, tunnel drop, and epoch change", async () => {
    const transport = createFakeTransport();
    const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue({
      localNodeId: "mac",
      nodes: [
        { nodeId: "mac", name: "Mac", role: "local", state: "online", nodeEpoch: "mac-e1", capabilities: [] },
        { nodeId: "vm", name: "VM", role: "node", state: "online", nodeEpoch: "vm-e1", capabilities: [] },
      ],
    });
    const shell = new ShellStore(transport, createMockApi({ listNodes }));

    // Initial REST catalog does not mark nodes as reconciled
    await shell.loadNodes();
    expect(shell.isNodeSummarySynced("mac")).toBe(false);
    expect(shell.isNodeSummarySynced("vm")).toBe(false);

    // Snapshots reconcile each node independently
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "mac",
      nodeEpoch: "mac-e1",
      seq: 10,
      items: [makeSessionSummary("mac", "mac-1", "Mac Task")],
    });
    expect(shell.isNodeSummarySynced("mac")).toBe(true);
    expect(shell.isNodeSummarySynced("vm")).toBe(false);

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "vm",
      nodeEpoch: "vm-e1",
      seq: 20,
      items: [makeSessionSummary("vm", "vm-1", "VM Task")],
    });
    expect(shell.isNodeSummarySynced("vm")).toBe(true);

    // Voluntary subscribe() on a live socket does NOT reset synced nodes
    expect(shell.subscribe()).toBe(true);
    expect(shell.isNodeSummarySynced("mac")).toBe(true);
    expect(shell.isNodeSummarySynced("vm")).toBe(true);

    // New WS connection resets sync flags while keeping cached items & cursors
    shell.handleConnectionOpen();
    expect(shell.isNodeSummarySynced("mac")).toBe(false);
    expect(shell.isNodeSummarySynced("vm")).toBe(false);
    expect(shell.sessionsByNode["vm"]).toHaveLength(1);
    expect(shell.shellCursor["vm"]).toEqual({ nodeEpoch: "vm-e1", seq: 20 });

    // Local snapshot reconciles only mac; REST catalog, node.status online, and stray delta do not reconcile vm
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "mac",
      nodeEpoch: "mac-e1",
      seq: 11,
      items: [makeSessionSummary("mac", "mac-1", "Mac Task")],
    });
    await shell.loadNodes();
    shell.handleFrame({
      type: "node.status",
      nodeId: "vm",
      state: "online",
      nodeEpoch: "vm-e1",
    });
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "vm",
      nodeEpoch: "vm-e1",
      seq: 21,
      upserts: [makeSessionSummary("vm", "vm-2", "Stray Delta Task")],
      removedIds: [],
    });
    expect(shell.isNodeSummarySynced("mac")).toBe(true);
    expect(shell.isNodeSummarySynced("vm")).toBe(false);
    expect(shell.sessionsByNode["vm"].map((s) => s.id)).toEqual(["vm-1"]);
    expect(shell.shellCursor["vm"].seq).toBe(20);

    // VM snapshot restores vm
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "vm",
      nodeEpoch: "vm-e1",
      seq: 22,
      items: [makeSessionSummary("vm", "vm-1", "VM Task Fresh")],
    });
    expect(shell.isNodeSummarySynced("vm")).toBe(true);

    // Tunnel drop + node.status online before snapshot invalidates ONLY vm
    shell.handleFrame({ type: "node.status", nodeId: "vm", state: "offline", nodeEpoch: "vm-e1" });
    expect(shell.isNodeSummarySynced("vm")).toBe(false);
    expect(shell.isNodeSummarySynced("mac")).toBe(true);
    shell.handleFrame({ type: "node.status", nodeId: "vm", state: "online", nodeEpoch: "vm-e1" });
    expect(shell.isNodeSummarySynced("vm")).toBe(false);
    expect(shell.isNodeSummarySynced("mac")).toBe(true);

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "vm",
      nodeEpoch: "vm-e1",
      seq: 23,
      items: [makeSessionSummary("vm", "vm-1", "VM Task Recovered")],
    });
    expect(shell.isNodeSummarySynced("vm")).toBe(true);

    // Epoch change on online node invalidates ONLY that node until new epoch snapshot
    shell.handleFrame({ type: "node.status", nodeId: "vm", state: "online", nodeEpoch: "vm-e2" });
    expect(shell.isNodeSummarySynced("vm")).toBe(false);
    expect(shell.isNodeSummarySynced("mac")).toBe(true);
  });

  it("session.resync_required(reason='node_reconnected') resubscribes active session automatically without reload", () => {
    const transport = createFakeTransport();
    let seqId = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++seqId}`);

    const firstSubId = session.open("work-mac", "sess-office");
    session.handleFrame({
      type: "session.snapshot",
      subId: firstSubId,
      nodeId: "work-mac",
      sessionId: "sess-office",
      nodeEpoch: "epoch-1",
      seq: 50,
      state: makeSnapshotState("sess-office"),
    });

    transport.sent.length = 0;

    // Hub notifies that remote node reconnected
    session.handleFrame({
      type: "session.resync_required",
      subId: firstSubId,
      nodeId: "work-mac",
      sessionId: "sess-office",
      reason: "node_reconnected",
    });

    expect(session.resyncing).toBe(true);
    expect(session.lastResyncReason).toBe("node_reconnected");
    expect(session.activeSubId).not.toBe(firstSubId);
    const secondSubId = session.activeSubId!;

    // The accepted cursor survives peer recovery on the open browser socket.
    expect(transport.sent).toEqual([
      { type: "unsubscribe.session", subId: firstSubId },
      {
        type: "subscribe.session",
        subId: secondSubId,
        nodeId: "work-mac",
        sessionId: "sess-office",
        historyPages: true,
        deferToolBodies: true,
        afterEpoch: "epoch-1",
        afterSeq: 50,
      },
    ]);

    // Fresh snapshot from reconnected node clears resyncing and populates new turns
    session.handleFrame({
      type: "session.snapshot",
      subId: secondSubId,
      nodeId: "work-mac",
      sessionId: "sess-office",
      nodeEpoch: "epoch-2",
      seq: 65,
      state: makeSnapshotState("sess-office", [
        {
          seq: 65,
          sessionId: "sess-office",
          streamId: "stream-sess-office",
          createdAt: "2026-01-01T01:00:00Z",
          payload: {
            kind: "message",
            role: "assistant",
            text: "Offline office turn synced cleanly",
          },
        },
      ]),
    });

    expect(session.resyncing).toBe(false);
    expect(session.events).toHaveLength(1);
    expect(session.getCursor("work-mac", "sess-office")).toEqual({
      nodeEpoch: "epoch-2",
      seq: 65,
    });
  });

  it("drops the previous clock correction when reconnecting to a legacy node", () => {
    let nextSub = 0;
    const now = () => Date.parse("2026-12-27T14:42:51Z");
    const session = new SessionStore(createFakeTransport(), undefined, () => String(++nextSub), undefined, undefined, now);
    const nodeId = "work-mac";
    const sessionId = "task";
    const subId = session.open(nodeId, sessionId);
    const history = {
      type: "session.history" as const, subId, nodeId, sessionId, nodeEpoch: "epoch",
      baseSeq: 0, seq: 10, serverTime: "2026-12-27T14:38:45Z",
    };
    session.handleFrame({ ...history, index: 0, done: false, session: makeSession(sessionId) });
    session.handleFrame({ ...history, index: 1, done: true });
    expect(session.serverTimeOffsetMs).toBe(-246_000);

    session.handleFrame({ type: "shell.snapshot", nodeId, nodeEpoch: "next", seq: 11, items: [] });
    expect(session.serverTimeOffsetMs).toBe(0);
  });

  it("commits an ordered history only at completion and retains the draft across peer reconnect", () => {
    const transport = createFakeTransport();
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);
    const composer = new ComposerStore(createZavodApi());
    const nodeId = "work-mac";
    const sessionId = "task";
    const nodeEpoch = "epoch";
    const subId = session.open(nodeId, sessionId);
    composer.setDraftText(nodeId, sessionId, "Draft belongs to this session");
    const opened = session.openGeneration;
    const createdAt = "2026-01-01T00:00:00Z";
    const event = (seq: number, text: string): StreamEvent => ({
      seq, sessionId, streamId: "root", createdAt, payload: { kind: "message", role: "user", text },
    });
    const queued: QueuedMessage = {
      id: "queued", sessionId, position: 1, intakeCommandId: "queue-id",
      version: 1, text: "initial value", state: "paused", createdAt, updatedAt: createdAt,
    };
    const first = { type: "session.history" as const, subId, nodeId, sessionId, nodeEpoch, baseSeq: 0, seq: 10 };
    session.handleFrame({ ...first, index: 0, done: false, session: makeSession(sessionId) });
    session.handleFrame({ ...first, index: 1, done: false, events: [event(6, "first")] });
    expect(session.getCursor(nodeId, sessionId)).toBeUndefined();
    expect(session.session).toBeNull();

    session.handleFrame({ ...first, index: 2, done: false, queue: [queued] });
    session.handleFrame({ ...first, index: 3, done: true });
    expect(session.events.map(({ seq }) => seq)).toEqual([6]);
    expect(session.queue[0]).toMatchObject(queued);
    expect(session.getCursor(nodeId, sessionId)).toEqual({ nodeEpoch, seq: 10 });

    session.handleFrame({ type: "node.status", nodeId, nodeEpoch, state: "offline" });
    session.handleFrame({ type: "session.resync_required", subId, nodeId, sessionId, reason: "node_reconnected" });
    const next = { ...first, subId: session.activeSubId!, baseSeq: 10, seq: 30 };
    session.handleFrame({ ...next, index: 0, done: false, session: makeSession(sessionId, "Changed offline") });
    session.handleFrame({ ...first, index: 4, done: false, events: [event(9, "stale")] });
    session.handleFrame({ ...next, index: 1, done: false, events: [event(11, "offline")] });
    session.handleFrame({ ...next, index: 2, done: false, queue: [{ ...queued, text: "edited offline", version: 2 }] });
    expect(session.getCursor(nodeId, sessionId)).toEqual({ nodeEpoch, seq: 10 });
    expect(session.queue[0].text).toBe("initial value");
    session.handleFrame({ ...next, index: 3, done: true });

    expect(session.events.map(({ seq }) => seq)).toEqual([6, 11]);
    expect(session.queue[0]).toMatchObject({ text: "edited offline", version: 2 });
    expect(session.getCursor(nodeId, sessionId)).toEqual({ nodeEpoch, seq: 30 });
    expect(session.openGeneration).toBe(opened);
    expect(composer.getDraft(nodeId, sessionId).text).toBe("Draft belongs to this session");
    expect(transport.sent.filter(({ type }) => type === "session.history_ack")).toHaveLength(8);

    session.handleFrame({
      type: "session.events", subId: next.subId, nodeId, sessionId, nodeEpoch,
      events: [{ ...event(31, ""), payload: { kind: "queue", action: "resumed", queuePaused: false } }],
    });
    expect(session.queue[0].state).toBe("queued");
  });

  it("keeps a preview scoped to the current subscription and rejects mixed sessions", () => {
    let nextSub = 0;
    const session = new SessionStore(createFakeTransport(), undefined, () => `sub-${++nextSub}`);
    const nodeId = "work-mac";
    const header = (sessionId: string) => ({
      type: "session.history" as const, nodeId, sessionId, nodeEpoch: "epoch", baseSeq: 0, seq: 9,
      index: 0, done: false, subId: session.open(nodeId, sessionId), session: makeSession(sessionId),
    });
    const recent: StreamEvent = {
      sessionId: "first", streamId: "root", seq: 7, createdAt: "2026-01-01T00:00:00Z",
      payload: { kind: "message", role: "assistant", text: "Recent" },
    };
    const first = { ...header("first"), previewEvents: [recent] };
    session.handleFrame(first);
    expect(session.historyPreview).toEqual([recent]);
    const second = header("second");
    expect(session.historyPreview).toBeUndefined();
    session.handleFrame(first);
    expect(session.historyPreview).toBeUndefined();
    session.handleFrame({
      ...second,
      previewEvents: [{ ...recent, sessionId: "second", seq: 6 }, recent],
    });
    expect(session.historyPreview).toBeUndefined();
    expect(session.getCursor(nodeId, "first")).toBeUndefined();
    expect(session.getCursor(nodeId, "second")).toBeUndefined();
    expect(session.subscriptionError).toBeNull();
  });

  it("discards interrupted and out-of-order pages without advancing the cursor", () => {
    const transport = createFakeTransport();
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);
    const nodeId = "work-mac";
    const sessionId = "task";
    const firstId = session.open(nodeId, sessionId);
    const page = {
      type: "session.history" as const, nodeId, sessionId, nodeEpoch: "epoch", baseSeq: 0, seq: 9,
    };
    session.handleFrame({ ...page, subId: firstId, index: 0, done: false, session: makeSession(sessionId) });
    session.handleFrame({ type: "node.status", nodeId, state: "offline" });
    session.handleFrame({ type: "session.resync_required", subId: firstId, nodeId, sessionId, reason: "node_reconnected" });
    const secondId = session.activeSubId!;
    session.handleFrame({ ...page, subId: firstId, index: 1, done: true });
    session.handleFrame({ ...page, subId: secondId, index: 0, done: false, session: makeSession(sessionId) });
    session.handleFrame({ ...page, subId: secondId, index: 2, done: true });
    expect(session.getCursor(nodeId, sessionId)).toBeUndefined();
    expect(session.subscriptionError).toBe("internal_error");
    expect(transport.sent.filter(({ type }) => type === "session.history_ack")).toEqual([
      { type: "session.history_ack", subId: firstId, index: 0 },
      { type: "session.history_ack", subId: secondId, index: 0 },
    ]);
  });

  it("clears stale events, dialogs and streams immediately on seq_gap or a baseSeq=0 baseline", () => {
    const transport = createFakeTransport();
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);
    const composer = new ComposerStore(createZavodApi());
    const nodeId = "work-mac";
    const createdAt = "2026-01-01T00:00:00Z";
    const makeEv = (sessionId: string, seq: number, text: string): StreamEvent => ({
      seq,
      sessionId,
      streamId: `stream-${sessionId}`,
      createdAt,
      payload: { kind: "message", role: "assistant", text },
    });
    const makeDlg = (sessionId: string, requestId: string) => ({
      requestId,
      sessionId,
      streamId: `stream-${sessionId}`,
      kind: "confirm",
      schemaJson: {},
      payloadJson: { command: "secret-cmd", availableDecisions: ["accept"] },
      state: "pending" as const,
      createdAt,
    });

    // Seed neighbor session cursor to verify isolation.
    const neighborSub = session.open(nodeId, "sess-neighbor");
    session.handleFrame({
      type: "session.snapshot",
      subId: neighborSub,
      nodeId,
      sessionId: "sess-neighbor",
      nodeEpoch: "epoch-1",
      seq: 7,
      state: makeSnapshotState("sess-neighbor", [makeEv("sess-neighbor", 7, "neighbor")]),
    });

    // Open target session with events, a pending dialog, and a local composer draft.
    const sub1 = session.open(nodeId, "sess-target");
    composer.setDraftText(nodeId, "sess-target", "Keep my unsent draft");
    session.handleFrame({
      type: "session.snapshot",
      subId: sub1,
      nodeId,
      sessionId: "sess-target",
      nodeEpoch: "epoch-1",
      seq: 10,
      state: {
        ...makeSnapshotState("sess-target", [makeEv("sess-target", 10, "before-mark")]),
        dialogs: [makeDlg("sess-target", "dlg-1")],
        streams: [
          makeRootStream("sess-target"),
          { ...makeRootStream("sess-target"), id: "child", role: "subagent", title: "stale child title" },
        ],
      },
    });

    // Normal backpressure keeps existing events/dialogs and reuses cursor.
    session.handleFrame({
      type: "session.resync_required",
      subId: sub1,
      nodeId,
      sessionId: "sess-target",
      reason: "backpressure",
    });
    expect(session.events).toHaveLength(1);
    expect(session.dialogs).toHaveLength(1);
    expect(session.streams).toHaveLength(2);
    expect(session.getCursor(nodeId, "sess-target")).toEqual({ nodeEpoch: "epoch-1", seq: 10 });
    const subAfterBackpressure = session.activeSubId!;

    // seq_gap clears stale events, dialogs, and cursor immediately even if the next snapshot fails or lags.
    session.handleFrame({
      type: "session.resync_required",
      subId: subAfterBackpressure,
      nodeId,
      sessionId: "sess-target",
      reason: "seq_gap",
    });
    expect(session.resyncing).toBe(true);
    expect(session.events).toEqual([]);
    expect(session.dialogs).toEqual([]);
    expect(session.streams).toEqual([]);
    expect(session.getCursor(nodeId, "sess-target")).toBeUndefined();
    expect(composer.getDraft(nodeId, "sess-target").text).toBe("Keep my unsent draft");
    expect(session.getCursor(nodeId, "sess-neighbor")).toEqual({ nodeEpoch: "epoch-1", seq: 7 });

    // Subscription error before replacement snapshot leaves stale events/dialogs cleared.
    const subAfterGap = session.activeSubId!;
    session.handleFrame({
      type: "session.subscription_error",
      subId: subAfterGap,
      nodeId,
      sessionId: "sess-target",
      code: "internal_error",
    });
    expect(session.events).toEqual([]);
    expect(session.dialogs).toEqual([]);

    // Fresh snapshot restores state, then a forced baseSeq=0 history baseline after a prior cursor also clears immediately before done.
    const subAfterRetry = session.resubscribe(true)!;
    session.handleFrame({
      type: "session.snapshot",
      subId: subAfterRetry,
      nodeId,
      sessionId: "sess-target",
      nodeEpoch: "epoch-1",
      seq: 20,
      state: {
        ...makeSnapshotState("sess-target", [makeEv("sess-target", 20, "stale-before-baseline")]),
        dialogs: [makeDlg("sess-target", "dlg-2")],
      },
    });
    session.handleFrame({
      type: "session.resync_required",
      subId: subAfterRetry,
      nodeId,
      sessionId: "sess-target",
      reason: "node_reconnected",
    });
    const subBaseline = session.activeSubId!;
    session.handleFrame({
      type: "session.history",
      subId: subBaseline,
      nodeId,
      sessionId: "sess-target",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 25,
      index: 0,
      done: false,
      session: makeSession("sess-target"),
    });
    expect(session.events).toEqual([]);
    expect(session.dialogs).toEqual([]);
    expect(session.getCursor(nodeId, "sess-target")).toBeUndefined();
    expect(composer.getDraft(nodeId, "sess-target").text).toBe("Keep my unsent draft");

    session.handleFrame({
      type: "session.history",
      subId: subBaseline,
      nodeId,
      sessionId: "sess-target",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 25,
      index: 1,
      done: true,
      events: [makeEv("sess-target", 25, "redacted-fresh")],
    });
    expect(session.events.map((e) => e.seq)).toEqual([25]);
    expect(session.getCursor(nodeId, "sess-target")).toEqual({ nodeEpoch: "epoch-1", seq: 25 });
  });

  it("purges offline snapshot and subagent selection on seq_gap without affecting neighbor sessions or normal offline viewing", () => {
    let online = true;
    const sent: WSClientFrame[] = [];
    const transport = {
      get status(): "connected" | "disconnected" {
        return online ? "connected" : "disconnected";
      },
      send(frame: WSClientFrame) {
        if (!online) return false;
        sent.push(frame);
        return true;
      },
    };
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);
    const composer = new ComposerStore(createZavodApi());
    const nodeId = "work-mac";
    const createdAt = "2026-01-01T00:00:00Z";
    const makeEv = (sessionId: string, seq: number, text: string): StreamEvent => ({
      seq,
      sessionId,
      streamId: `stream-${sessionId}`,
      createdAt,
      payload: { kind: "message", role: "assistant", text },
    });

    // Open two sessions so both have cached read-only offline snapshots.
    const sub2 = session.open(nodeId, "sess-2");
    session.handleFrame({
      type: "session.snapshot",
      subId: sub2,
      nodeId,
      sessionId: "sess-2",
      nodeEpoch: "epoch-1",
      seq: 5,
      state: makeSnapshotState("sess-2", [makeEv("sess-2", 5, "neighbor-visible")]),
    });

    const sub1 = session.open(nodeId, "sess-1");
    composer.setDraftText(nodeId, "sess-1", "unsent local draft");
    session.handleFrame({
      type: "session.snapshot",
      subId: sub1,
      nodeId,
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 10,
      state: {
        ...makeSnapshotState("sess-1", [makeEv("sess-1", 10, "pre-gap-stale-secret")]),
        streams: [
          makeRootStream("sess-1"),
          { ...makeRootStream("sess-1"), id: "subagent-1", role: "subagent", title: "child" },
        ],
      },
    });
    session.selectSubagent("subagent-1");
    expect(session.hasOfflineSnapshot(nodeId, "sess-1")).toBe(true);
    expect(session.hasOfflineSnapshot(nodeId, "sess-2")).toBe(true);
    expect(session.selectedSubagentStreamId).toBe("subagent-1");

    // Receive seq_gap on sess-1: cached snapshot, visible feed, subagent selection, and cursor clear immediately.
    session.handleFrame({
      type: "session.resync_required",
      subId: sub1,
      nodeId,
      sessionId: "sess-1",
      reason: "seq_gap",
    });
    const subAfterGap = session.activeSubId!;
    expect(subAfterGap).not.toBe(sub1);
    expect(session.hasOfflineSnapshot(nodeId, "sess-1")).toBe(false);
    expect(session.offlineSnapshot).toBeNull();
    expect(session.selectedSubagentStreamId).toBeNull();
    expect(session.events).toEqual([]);
    expect(session.streams).toEqual([]);
    expect(session.getCursor(nodeId, "sess-1")).toBeUndefined();
    expect(session.hasOfflineSnapshot(nodeId, "sess-2")).toBe(true);
    expect(composer.getDraft(nodeId, "sess-1").text).toBe("unsent local draft");

    // Node drops offline before replacement snapshot arrives: pre-gap snapshot MUST NOT reappear.
    session.handleFrame({
      type: "node.status",
      nodeId,
      state: "offline",
      nodeEpoch: "epoch-1",
    });
    expect(session.subscriptionError).toBe("node_offline");
    expect(session.offlineSnapshot).toBeNull();
    expect(session.events).toEqual([]);

    // Switch to sess-2 while disconnected: normal offline snapshot without seq_gap remains viewable.
    online = false;
    session.open(nodeId, "sess-2");
    expect(session.subscriptionError).toBe("connection_unavailable");
    expect(session.offlineSnapshot?.sessionId).toBe("sess-2");
    expect(session.offlineSnapshot?.events.map((e) => (e.payload.kind === "message" ? e.payload.text : ""))).toEqual([
      "neighbor-visible",
    ]);

    // Switch back to sess-1 while still disconnected: zero stale history ever appears.
    const subReturnOffline = session.open(nodeId, "sess-1");
    expect(session.subscriptionError).toBe("connection_unavailable");
    expect(session.offlineSnapshot).toBeNull();
    expect(session.events).toEqual([]);
    expect(session.hasOfflineSnapshot(nodeId, "sess-1")).toBe(false);
    expect(composer.getDraft(nodeId, "sess-1").text).toBe("unsent local draft");

    // Late frame from the superseded pre-gap subscription must be rejected.
    session.handleFrame({
      type: "session.snapshot",
      subId: sub1,
      nodeId,
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 10,
      state: makeSnapshotState("sess-1", [makeEv("sess-1", 10, "pre-gap-stale-secret")]),
    });
    expect(session.events).toEqual([]);
    expect(session.offlineSnapshot).toBeNull();
    expect(session.hasOfflineSnapshot(nodeId, "sess-1")).toBe(false);

    // Reconnect and deliver fresh snapshot on the current subscription.
    online = true;
    const subFresh = session.resubscribe(false)!;
    expect(subFresh).not.toBe(subReturnOffline);
    session.handleFrame({
      type: "session.snapshot",
      subId: subFresh,
      nodeId,
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 12,
      state: makeSnapshotState("sess-1", [makeEv("sess-1", 12, "corrected-history")]),
    });
    expect(session.events.map((e) => (e.payload.kind === "message" ? e.payload.text : ""))).toEqual([
      "corrected-history",
    ]);
    expect(session.hasOfflineSnapshot(nodeId, "sess-1")).toBe(true);
    expect(composer.getDraft(nodeId, "sess-1").text).toBe("unsent local draft");
  });
});

describe("ComposerStore idempotency & dialog addressing", () => {
  it("retries composer input after 502 peer_outcome_uncertain with the EXACT original intakeCommandId", async () => {
    const receivedKeys: string[] = [];
    let attempt = 0;

    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, idempotencyKey, body) => {
        receivedKeys.push(idempotencyKey);
        attempt += 1;
        if (attempt === 1) {
          throw new ApiError(
            502,
            "peer_outcome_uncertain",
            "Peer tunnel dropped after forwarding command",
          );
        }
        return {
          commandId: idempotencyKey,
          mode: body.mode,
          accepted: true,
          replayed: true,
          deliveryState: "delivered",
        };
      },
    );

    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `01960000-0000-7000-8000-00000000000${++generatedCount}`,
    );

    composer.setDraftText("work-mac", "sess-1", "Deploy migration");
    const firstResult = await composer.submitInput("work-mac", "sess-1", "send");

    expect(firstResult).toBeNull();
    const failedDraft = composer.getDraft("work-mac", "sess-1");
    expect(failedDraft.outcomeUncertain).toBe(true);
    expect(failedDraft.errorCode).toBe("peer_outcome_uncertain");
    expect(failedDraft.pendingSubmission?.commandId).toBe(
      "01960000-0000-7000-8000-000000000001",
    );

    // Retry MUST reuse the exact original intakeCommandId
    const retryResult = await composer.retryInput("work-mac", "sess-1");
    expect(retryResult).not.toBeNull();
    expect(retryResult?.replayed).toBe(true);
    expect(receivedKeys).toEqual([
      "01960000-0000-7000-8000-000000000001",
      "01960000-0000-7000-8000-000000000001",
    ]);
    expect(generatedCount).toBe(1);

    // After confirmed acceptance, draft and pendingSubmission are cleared
    const clearedDraft = composer.getDraft("work-mac", "sess-1");
    expect(clearedDraft.text).toBe("");
    expect(clearedDraft.pendingSubmission).toBeNull();
    expect(clearedDraft.outcomeUncertain).toBe(false);
  });

  it("retryInput resends EXACT original commandId, mode, text, and attachments even after editing the draft", async () => {
    const sentCalls: Array<{
      commandId: string;
      mode: string;
      text: string;
      attachmentIds: string[];
    }> = [];
    let attempt = 0;

    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, idempotencyKey, body) => {
        sentCalls.push({
          commandId: idempotencyKey,
          mode: body.mode,
          text: body.text,
          attachmentIds: (body.attachments ?? []).map((a) => a.id),
        });
        attempt += 1;
        if (attempt === 1) {
          throw new ApiError(
            502,
            "peer_outcome_uncertain",
            "Peer tunnel dropped after forwarding command",
          );
        }
        return {
          commandId: idempotencyKey,
          mode: body.mode,
          accepted: true,
          replayed: true,
          deliveryState: "delivered",
        };
      },
    );

    let generatedCount = 0;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_nodeId, _sessionId, attachmentId, file) => ({
        id: attachmentId,
        name: file.name,
        relativePath: `uploads/${file.name}`,
        mimeType: file.type || "text/plain",
        sizeBytes: file.size,
        createdAt: "2026-01-01T00:00:00Z",
      }),
    );
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock, putSessionUpload }),
      () => `01960000-0000-7000-8000-00000000000${++generatedCount}`,
    );

    const fileOriginal = new File(["plan"], "plan.md", { type: "text/markdown" });
    const fileEdited = new File(["other"], "other.txt", { type: "text/plain" });

    composer.setDraftText("work-mac", "sess-1", "Original prompt");
    await composer.uploadFiles("work-mac", "sess-1", [fileOriginal]);
    const attOriginal = getAcceptedAttachments(
      composer.getDraft("work-mac", "sess-1").uploads,
    )[0];

    const firstResult = await composer.submitInput("work-mac", "sess-1", "send");
    expect(firstResult).toBeNull();

    // User edits text and swaps attachments before clicking Retry (same ID)
    composer.setDraftText("work-mac", "sess-1", "Edited follow-up prompt");
    composer.removeUpload("work-mac", "sess-1", attOriginal.id);
    await composer.uploadFiles("work-mac", "sess-1", [fileEdited]);

    const pendingBeforeRetry = composer.getDraft("work-mac", "sess-1").pendingSubmission;
    expect(pendingBeforeRetry).toMatchObject({
      commandId: "01960000-0000-7000-8000-000000000002",
      nodeId: "work-mac",
      sessionId: "sess-1",
      mode: "send",
      text: "Original prompt",
      attachments: [attOriginal],
    });

    const retryResult = await composer.retryInput("work-mac", "sess-1");
    expect(retryResult).not.toBeNull();
    expect(generatedCount).toBe(3);
    expect(sentCalls).toEqual([
      {
        commandId: "01960000-0000-7000-8000-000000000002",
        mode: "send",
        text: "Original prompt",
        attachmentIds: [attOriginal.id],
      },
      {
        commandId: "01960000-0000-7000-8000-000000000002",
        mode: "send",
        text: "Original prompt",
        attachmentIds: [attOriginal.id],
      },
    ]);

    // Pending submission cleared, while the user's edited draft remains ready to send
    const afterRetry = composer.getDraft("work-mac", "sess-1");
    expect(afterRetry.pendingSubmission).toBeNull();
    expect(afterRetry.outcomeUncertain).toBe(false);
    expect(afterRetry.text).toBe("Edited follow-up prompt");
    expect(getAcceptedAttachments(afterRetry.uploads).map((a) => a.id)).toEqual([
      "01960000-0000-7000-8000-000000000003",
    ]);
  });

  it("holds an edited draft until A is confirmed and keeps each uncertain command ID", async () => {
    const calls: Array<{ commandId: string; mode: string; text: string }> = [];
    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, commandId, body) => {
        calls.push({ commandId, mode: body.mode, text: body.text });
        if (calls.length === 2) {
          throw new ApiError(503, "node_offline", "Target node is offline");
        }
        if (calls.length === 1 || calls.length === 4) {
          throw new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped");
        }
        return {
          commandId, mode: body.mode, accepted: true, replayed: true,
          deliveryState: "delivered",
        };
      },
    );
    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `cmd-${++generatedCount}`,
    );
    const draft = () => composer.getDraft("work-mac", "sess-3");

    composer.setDraftText("work-mac", "sess-3", "Command A");
    await composer.submitInput("work-mac", "sess-3");
    expect(draft().pendingSubmission?.commandId).toBe("cmd-1");

    composer.setDraftText("work-mac", "sess-3", "Draft B");
    expect(await composer.submitInput("work-mac", "sess-3", "queue")).toBeNull();
    expect(calls).toHaveLength(1);
    expect(generatedCount).toBe(1);

    await composer.retryInput("work-mac", "sess-3");
    expect(draft().outcomeUncertain).toBe(true);
    expect(draft().errorCode).toBe("node_offline");
    expect(draft().pendingSubmission?.commandId).toBe("cmd-1");
    expect((await composer.retryInput("work-mac", "sess-3"))?.commandId).toBe("cmd-1");
    expect(draft().text).toBe("Draft B");
    expect(draft().pendingSubmission).toBeNull();

    await composer.submitInput("work-mac", "sess-3", "queue");
    expect(draft().pendingSubmission?.commandId).toBe("cmd-2");
    expect((await composer.retryInput("work-mac", "sess-3"))?.commandId).toBe("cmd-2");
    expect(calls).toEqual([
      { commandId: "cmd-1", mode: "send", text: "Command A" },
      { commandId: "cmd-1", mode: "send", text: "Command A" },
      { commandId: "cmd-1", mode: "send", text: "Command A" },
      { commandId: "cmd-2", mode: "queue", text: "Draft B" },
      { commandId: "cmd-2", mode: "queue", text: "Draft B" },
    ]);
  });

  it("allows an edited draft to be sent with a new ID after explicit dismissal", async () => {
    const submitInput = vi.fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new Error("socket hang up"))
      .mockResolvedValueOnce({
        commandId: "cmd-2", mode: "send", accepted: true, replayed: false,
        deliveryState: "delivered",
      });
    let count = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput }),
      () => `cmd-${++count}`,
    );

    composer.setDraftText("work-mac", "sess-2", "First attempt");
    await composer.submitInput("work-mac", "sess-2");
    composer.setDraftText("work-mac", "sess-2", "Edited draft");
    composer.discardPendingSubmission("work-mac", "sess-2");

    expect(composer.getDraft("work-mac", "sess-2").outcomeUncertain).toBe(false);
    expect((await composer.submitInput("work-mac", "sess-2"))?.commandId).toBe("cmd-2");
    expect(submitInput).toHaveBeenNthCalledWith(
      2, "work-mac", "sess-2", "cmd-2", { mode: "send", text: "Edited draft" },
    );
  });

  it("shows the server's request limit and accepts the corrected draft", async () => {
    const message = "payload too large: message and attachments exceed the Codex request size limit; shorten the message or remove attachments";
    const fetch = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>()
      .mockResolvedValueOnce(Response.json(
        { code: "payload_too_large", message },
        { status: 413 },
      ))
      .mockResolvedValueOnce(Response.json({
        nodeId: "work-mac",
        nodeEpoch: "e1",
        commandId: "cmd-2",
        sessionId: "sess-1",
        operation: "submit_input",
        state: "applied",
        replayed: false,
        deliveryAttemptId: "att-2",
        deliveryState: "delivered",
      }));
    let count = 0;
    const intake = createTestIntake();
    const composer = new ComposerStore(
      createZavodApi(
        createApiClient({ baseUrl: "https://hub.example", fetch: fetch as unknown as typeof globalThis.fetch }),
        "https://hub.example",
        fetch as unknown as typeof globalThis.fetch,
        intake,
      ),
      () => `cmd-${++count}`,
    );

    composer.setDraftText("work-mac", "sess-1", "Draft with attachments");
    await composer.submitInput("work-mac", "sess-1");
    const rejected = composer.getDraft("work-mac", "sess-1");
    expect(rejected).toMatchObject({
      text: "Draft with attachments",
      errorCode: "payload_too_large",
      outcomeUncertain: false,
      pendingSubmission: null,
    });
    expect(rejected.error).toContain("10 МБ");
    expect(rejected.error).toContain("48 МБ");

    composer.setDraftText("work-mac", "sess-1", "Shorter draft");
    expect((await composer.submitInput("work-mac", "sess-1"))?.commandId).toBe("cmd-2");
    const [correctedUrl, correctedInit] = fetch.mock.calls[1];
    expect(String(correctedUrl)).toContain("/api/nodes/work-mac/commands/e1/cmd-2");
    expect(JSON.parse(String(correctedInit?.body))).toEqual({
      operation: "submit_input",
      sessionId: "sess-1",
      body: { mode: "send", text: "Shorter draft" },
    });
    expect(composer.getDraft("work-mac", "sess-1").error).toBeNull();
  });

  it("resets draft mode back to send after an auto-queued submit succeeds", async () => {
    const submitInput = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, commandId, body) => ({
        commandId,
        mode: body.mode,
        accepted: true,
        replayed: false,
      }),
    );
    const composer = new ComposerStore(createMockApi({ submitInput }));

    composer.setDraftText("work-mac", "sess-1", "Follow-up while busy");
    const res = await composer.submitInput("work-mac", "sess-1", "queue");
    expect(res?.mode).toBe("queue");
    expect(submitInput).toHaveBeenCalledWith(
      "work-mac",
      "sess-1",
      expect.any(String),
      { mode: "queue", text: "Follow-up while busy" },
    );

    const cleared = composer.getDraft("work-mac", "sess-1");
    expect(cleared.text).toBe("");
    expect(cleared.pendingSubmission).toBeNull();
  });

  it("preserves the server's image size limit on upload", async () => {
    const message = "payload too large: image attachments are limited to 3000000 bytes";
    const fetchMock = vi.fn(() => Promise.resolve(Response.json(
      { code: "payload_too_large", message },
      { status: 413 },
    )));
    const intake = createTestIntake();
    const composer = new ComposerStore(
      createZavodApi(undefined, "", fetchMock as unknown as typeof globalThis.fetch, intake),
    );
    const file = new File(["image"], "example.png", { type: "image/png" });
    await composer.uploadFiles("work-mac", "sess-1", [file]);
    const draft = composer.getDraft("work-mac", "sess-1");
    expect(draft.uploads).toHaveLength(1);
    expect(draft.uploads[0]).toMatchObject({
      status: "failed",
      ref: null,
    });
    expect(draft.uploads[0].error).toContain("Файл превышает допустимый размер");
    expect(draft.uploads[0].error).toContain(message);
    expect(getAcceptedAttachments(draft.uploads)).toEqual([]);
  });

  it("optimizes images in ComposerStore before upload and fails over-budget images before HTTP PUT", async () => {
    const uploaded: Array<{ name: string; type: string; size: number }> = [];
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, _s, attachmentId, file) => {
        uploaded.push({ name: file.name, type: file.type, size: file.size });
        return {
          id: attachmentId,
          name: file.name,
          relativePath: `uploads/${attachmentId}-${file.name}`,
          mimeType: file.type,
          sizeBytes: file.size,
          createdAt: "2026-12-18T10:00:00Z",
        };
      },
    );
    const optimizeImage = vi.fn(async (file: File) => {
      if (file.name === "shrinkable.png") {
        return new File([new Uint8Array(500 * 1024)], "shrinkable.jpg", {
          type: "image/jpeg",
        });
      }
      return file;
    });
    const composer = new ComposerStore(
      createMockApi({ putSessionUpload }),
      undefined,
      { optimizeImage },
    );

    // 1) Shrinkable 12 MiB PNG optimizes down to 500 KiB JPEG and uploads cleanly.
    await composer.uploadFiles("work-mac", "sess-1", [
      new File([new Uint8Array(12 * 1024 * 1024)], "shrinkable.png", { type: "image/png" }),
    ]);
    let draft = composer.getDraft("work-mac", "sess-1");
    expect(draft.uploads[0]).toMatchObject({
      status: "accepted",
      name: "shrinkable.jpg",
      mimeType: "image/jpeg",
      sizeBytes: 500 * 1024,
    });
    expect(uploaded).toEqual([
      { name: "shrinkable.jpg", type: "image/jpeg", size: 500 * 1024 },
    ]);

    // 2) Unshrinkable 11 MiB PNG fails client-side before putSessionUpload.
    await composer.uploadFiles("work-mac", "sess-1", [
      new File([new Uint8Array(11 * 1024 * 1024)], "too-big.png", { type: "image/png" }),
    ]);
    draft = composer.getDraft("work-mac", "sess-1");
    expect(draft.uploads[1]).toMatchObject({ status: "failed", ref: null });
    expect(draft.uploads[1].error).toContain("too-big.png");
    expect(draft.uploads[1].error).toContain("10 МБ");
    expect(putSessionUpload).toHaveBeenCalledTimes(1);

    // 3) Batch exceeding 48 MiB total uploads images that fit and skips HTTP PUT for the overflow.
    const putBatch = vi.fn(putSessionUpload);
    const composerBatch = new ComposerStore(
      createMockApi({ putSessionUpload: putBatch }),
      undefined,
      { optimizeImage: async (f) => f },
    );
    const tenMb = new Uint8Array(10 * 1024 * 1024);
    await composerBatch.uploadFiles("work-mac", "sess-2", [
      new File([tenMb], "1.png", { type: "image/png" }),
      new File([tenMb], "2.png", { type: "image/png" }),
      new File([tenMb], "3.png", { type: "image/png" }),
      new File([tenMb], "4.png", { type: "image/png" }),
      new File([tenMb], "5.png", { type: "image/png" }),
    ]);
    expect(putBatch).toHaveBeenCalledTimes(4);
    const batchDraft = composerBatch.getDraft("work-mac", "sess-2");
    expect(batchDraft.uploads.slice(0, 4).every((u) => u.status === "accepted")).toBe(true);
    expect(batchDraft.uploads[4].status).toBe("failed");
    expect(batchDraft.uploads[4].error).toContain("48 МБ");
  });

  it("enforces inline image budget as defense in depth in ComposerStore.submitInput", async () => {
    const submitInput = vi.fn<ZavodApi["submitInput"]>();
    const composer = new ComposerStore(createMockApi({ submitInput }));
    const makeAccepted = (idx: number) => ({
      localId: `att-${idx}`,
      file: null,
      name: `shot-${idx}.png`,
      sizeBytes: 10 * 1024 * 1024,
      mimeType: "image/png",
      status: "accepted" as const,
      ref: {
        id: `att-${idx}`,
        name: `shot-${idx}.png`,
        relativePath: `uploads/att-${idx}-shot-${idx}.png`,
        mimeType: "image/png",
        sizeBytes: 10 * 1024 * 1024,
        createdAt: "2026-12-18T10:00:00Z",
      },
      error: null,
      reconciling: false,
    });
    composer.sessionDrafts["work-mac\u0000sess-depth"] = {
      ...composer.getDraft("work-mac", "sess-depth"),
      text: "Five big images",
      uploads: [1, 2, 3, 4, 5].map(makeAccepted),
    };

    const res = await composer.submitInput("work-mac", "sess-depth");
    expect(res).toBeNull();
    expect(submitInput).not.toHaveBeenCalled();
    const draft = composer.getDraft("work-mac", "sess-depth");
    expect(draft.errorCode).toBe("payload_too_large");
    expect(draft.error).toContain("48 МБ");

    // Removing one image clears the stale budget error.
    composer.removeUpload("work-mac", "sess-depth", "att-5");
    expect(composer.getDraft("work-mac", "sess-depth").error).toBeNull();
    expect(composer.getDraft("work-mac", "sess-depth").errorCode).toBeNull();
  });

  it("serializes concurrent uploadFiles batches per session so rapid drops cannot exceed 48 MiB", async () => {
    let releaseFirst!: (ref: AttachmentRef) => void;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      (_n, _s, attachmentId, file) =>
        new Promise<AttachmentRef>((resolve) => {
          releaseFirst = resolve;
          // Keep the first concurrent drop in-flight while the second drop arrives.
          void attachmentId;
          void file;
        }),
    );
    const composer = new ComposerStore(
      createMockApi({ putSessionUpload }),
      undefined,
      { optimizeImage: async (file) => file },
    );

    // Seed 30 MiB of already-accepted images.
    const makeAccepted = (idx: number) => ({
      localId: `seed-${idx}`,
      file: null,
      name: `seed-${idx}.png`,
      sizeBytes: 10 * 1024 * 1024,
      mimeType: "image/png",
      status: "accepted" as const,
      ref: {
        id: `seed-${idx}`,
        name: `seed-${idx}.png`,
        relativePath: `uploads/seed-${idx}-seed-${idx}.png`,
        mimeType: "image/png",
        sizeBytes: 10 * 1024 * 1024,
        createdAt: "2026-12-18T10:00:00Z",
      },
      error: null,
      reconciling: false,
    });
    composer.sessionDrafts["work-mac\u0000sess-race"] = {
      ...composer.getDraft("work-mac", "sess-race"),
      uploads: [1, 2, 3].map(makeAccepted),
    };

    const tenMb = new Uint8Array(10 * 1024 * 1024);
    const drop1 = composer.uploadFiles("work-mac", "sess-race", [
      new File([tenMb], "drop-4.png", { type: "image/png" }),
    ]);
    const drop2 = composer.uploadFiles("work-mac", "sess-race", [
      new File([tenMb], "drop-5.png", { type: "image/png" }),
    ]);

    await vi.waitFor(() => expect(putSessionUpload).toHaveBeenCalledTimes(1));
    const firstId = putSessionUpload.mock.calls[0][2];
    releaseFirst({
      id: firstId,
      name: "drop-4.png",
      relativePath: `uploads/${firstId}-drop-4.png`,
      mimeType: "image/png",
      sizeBytes: 10 * 1024 * 1024,
      createdAt: "2026-12-18T10:00:00Z",
    });

    await Promise.all([drop1, drop2]);
    // Only drop-4 uploaded (total 40 MiB); drop-5 saw 50 MiB > 48 MiB and failed before HTTP PUT.
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    const uploads = composer.getDraft("work-mac", "sess-race").uploads;
    expect(uploads[3]).toMatchObject({ name: "drop-4.png", status: "accepted" });
    expect(uploads[4]).toMatchObject({ name: "drop-5.png", status: "failed" });
    expect(uploads[4].error).toContain("48 МБ");
  });

  it("does not fail a valid small image because an unrelated uncertain upload exceeds 10 MiB", async () => {
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, _s, attachmentId, file) => ({
        id: attachmentId,
        name: file.name,
        relativePath: `uploads/${attachmentId}-${file.name}`,
        mimeType: file.type,
        sizeBytes: file.size,
        createdAt: "2026-12-18T10:00:00Z",
      }),
    );
    const composer = new ComposerStore(
      createMockApi({ putSessionUpload }),
      undefined,
      { optimizeImage: async (file) => file },
    );

    composer.sessionDrafts["work-mac\u0000sess-uncertain"] = {
      ...composer.getDraft("work-mac", "sess-uncertain"),
      uploads: [
        {
          localId: "uncertain-huge",
          file: null,
          name: "canceled-huge.png",
          sizeBytes: 12 * 1024 * 1024,
          mimeType: "image/png",
          status: "uncertain",
          ref: null,
          error: "Загрузка отменена.",
          reconciling: false,
        },
      ],
    };

    await composer.uploadFiles("work-mac", "sess-uncertain", [
      new File([new Uint8Array(50 * 1024)], "valid-small.png", { type: "image/png" }),
    ]);

    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    const uploads = composer.getDraft("work-mac", "sess-uncertain").uploads;
    expect(uploads[1]).toMatchObject({
      name: "valid-small.png",
      status: "accepted",
      error: null,
    });
  });

  it("preserves draft across guarded steer rejection, late edits, address switch, and uncertain retry", async () => {
    type SubmitRes = Awaited<ReturnType<ZavodApi["steerSession"]>>;
    let resolveLate!: (res: SubmitRes) => void;
    const calls: Array<{
      sessionId: string;
      commandId: string;
      expectedTurnId: string;
      text: string;
    }> = [];
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockImplementationOnce(async (_n, s, commandId, body) => {
        calls.push({
          sessionId: s,
          commandId,
          expectedTurnId: body.expectedTurnId,
          text: body.text ?? "",
        });
        throw new ApiError(409, "conflict", "Steer rejected");
      })
      .mockImplementationOnce(
        (_n, s, commandId, body) =>
          new Promise<SubmitRes>((resolve) => {
            calls.push({
              sessionId: s,
              commandId,
              expectedTurnId: body.expectedTurnId,
              text: body.text ?? "",
            });
            resolveLate = resolve;
          }),
      )
      .mockImplementationOnce(async (_n, s, commandId, body) => {
        calls.push({
          sessionId: s,
          commandId,
          expectedTurnId: body.expectedTurnId,
          text: body.text ?? "",
        });
        throw new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped");
      })
      .mockImplementationOnce(async (_n, s, commandId, body) => {
        calls.push({
          sessionId: s,
          commandId,
          expectedTurnId: body.expectedTurnId,
          text: body.text ?? "",
        });
        return {
          commandId,
          mode: "steer",
          accepted: true,
          replayed: true,
          deliveryState: "delivered",
        };
      });
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, _s, id, file) => ({
        id,
        name: file.name,
        relativePath: `uploads/${file.name}`,
        mimeType: file.type || "text/plain",
        sizeBytes: file.size,
        createdAt: "2026-01-01T00:00:00Z",
      }),
    );
    let seq = 0;
    const composer = new ComposerStore(
      createMockApi({ steerSession, putSessionUpload }),
      () => `cmd-${++seq}`,
    );

    // 1. Server rejection on guarded steer keeps draft intact
    composer.setDraftText("work-mac", "sess-A", "First steer");
    expect(
      await composer.submitInput("work-mac", "sess-A", "steer", {
        expectedTurnId: "turn-1",
      }),
    ).toBeNull();
    expect(composer.getDraft("work-mac", "sess-A")).toMatchObject({
      text: "First steer",
      pendingSubmission: null,
      outcomeUncertain: false,
    });

    // 2. Late success on guarded steer preserves edits, new uploads, and other session drafts
    composer.setDraftText("work-mac", "sess-B", "Other session draft");
    const lateSubmit = composer.submitInput("work-mac", "sess-A", "steer", {
      expectedTurnId: "turn-1",
    });
    composer.setDraftText("work-mac", "sess-A", "Next message");
    await composer.uploadFiles(
      "work-mac",
      "sess-A",
      [new File(["x"], "f.txt", { type: "text/plain" })],
    );
    resolveLate({
      commandId: "cmd-2",
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    });
    await lateSubmit;
    expect(composer.getDraft("work-mac", "sess-A")).toMatchObject({
      text: "Next message",
      pendingSubmission: null,
    });
    expect(composer.getDraft("work-mac", "sess-A").uploads).toHaveLength(1);
    expect(composer.getDraft("work-mac", "sess-B").text).toBe("Other session draft");

    // 3. Uncertain guarded steer blocks queue submit and retries with original mode, turnId & ID
    expect(
      await composer.submitInput("work-mac", "sess-A", "steer", {
        expectedTurnId: "turn-2",
      }),
    ).toBeNull();
    const uncertain = composer.getDraft("work-mac", "sess-A");
    expect(uncertain.outcomeUncertain).toBe(true);
    expect(uncertain.pendingSubmission).toMatchObject({
      commandId: "cmd-4",
      mode: "steer",
      expectedTurnId: "turn-2",
      text: "Next message",
    });
    expect(await composer.submitInput("work-mac", "sess-A", "queue")).toBeNull();
    expect(calls).toHaveLength(3);

    const retried = await composer.retryInput("work-mac", "sess-A");
    expect(retried).toMatchObject({ commandId: "cmd-4", mode: "steer", replayed: true });
    expect(composer.getDraft("work-mac", "sess-A")).toMatchObject({
      text: "",
      uploads: [],
      pendingSubmission: null,
      outcomeUncertain: false,
    });
    expect(calls[3]).toEqual({
      sessionId: "sess-A",
      commandId: "cmd-4",
      expectedTurnId: "turn-2",
      text: "Next message",
    });
  });

  it("drops late upload and submit responses after session deletion and preserves new uploads on late submit confirmation", async () => {
    let resolveSubmit!: (res: Awaited<ReturnType<ZavodApi["submitInput"]>>) => void;
    let rejectUpload!: (err: unknown) => void;
    let resolveNewUpload!: (res: Schemas["AttachmentRef"]) => void;

    const submitInput = vi.fn<ZavodApi["submitInput"]>(
      () =>
        new Promise((resolve) => {
          resolveSubmit = resolve;
        }),
    );
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_resolve, reject) => {
            rejectUpload = reject;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveNewUpload = resolve;
          }),
      );

    let seq = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput, putSessionUpload }),
      () => `id-${++seq}`,
    );

    composer.setDraftText("work-mac", "sess-del", "About to be deleted");
    composer.setDraftText("work-mac", "sess-keep", "Keep me");
    const pendingSubmit = composer.submitInput("work-mac", "sess-del");
    const pendingUpload = composer.uploadFiles(
      "work-mac",
      "sess-del",
      [new File(["x"], "late.txt", { type: "text/plain" })],
    );

    composer.clearSessions("work-mac", ["sess-del"]);
    resolveSubmit({
      commandId: "id-1",
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    });
    rejectUpload(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));
    await Promise.all([pendingSubmit, pendingUpload]);

    expect("work-mac\u0000sess-del" in composer.sessionDrafts).toBe(false);
    expect(composer.getDraft("work-mac", "sess-keep").text).toBe("Keep me");

    // Late confirmation of an earlier submit must not wipe a newly started upload
    const submitKeep = composer.submitInput("work-mac", "sess-keep");
    const uploadKeep = composer.uploadFiles(
      "work-mac",
      "sess-keep",
      [new File(["new"], "next.txt", { type: "text/plain" })],
    );
    resolveSubmit({
      commandId: "id-3",
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    });
    await submitKeep;

    expect(composer.getDraft("work-mac", "sess-keep").uploads).toHaveLength(1);
    expect(composer.getDraft("work-mac", "sess-keep").uploads[0].status).toBe("uploading");

    const uploadId = composer.getDraft("work-mac", "sess-keep").uploads[0].localId;
    resolveNewUpload({
      id: uploadId,
      name: "next.txt",
      relativePath: "uploads/next.txt",
      mimeType: "text/plain",
      sizeBytes: 3,
      createdAt: "2026-01-01T00:00:00Z",
    });
    await uploadKeep;
    expect(getAcceptedAttachments(composer.getDraft("work-mac", "sess-keep").uploads)).toHaveLength(
      1,
    );
  });

  it("answering dialog requestId-A does NOT touch simultaneously open requestId-B", async () => {
    const respondDialogMock = vi.fn<ZavodApi["respondDialog"]>(
      async (_nodeId, _sessionId, requestId, idempotencyKey) => {
        return {
          commandId: idempotencyKey,
          requestId,
          replayed: false,
          state: "answered",
          deliveryState: "delivered",
        };
      },
    );

    const dialogs = new DialogStore(
      createMockApi({ respondDialog: respondDialogMock }),
    );

    // Populate drafts for two simultaneous dialogs on the same session
    dialogs.setRawDraft("work-mac", "sess-1", "requestId-A", '{"approved":true}');
    dialogs.setRawDraft(
      "work-mac",
      "sess-1",
      "requestId-B",
      '{"value":"keep-my-draft-B"}',
    );

    // Submit only requestId-A
    const resA = await dialogs.submitDialogAnswer(
      "work-mac",
      "sess-1",
      "requestId-A",
      { approved: true },
    );

    expect(resA?.requestId).toBe("requestId-A");
    expect(resA?.state).toBe("answered");
    expect(respondDialogMock).toHaveBeenCalledTimes(1);
    expect(respondDialogMock.mock.calls[0][2]).toBe("requestId-A");

    // Accepted dialog A stays tracked until authoritative WS reconciliation;
    // its draft is cleared while dialog B stays completely untouched.
    const opA = dialogs.getOperation("work-mac", "sess-1", "requestId-A");
    expect(opA?.kind).toBe("accepted");
    if (opA?.kind === "accepted") {
      expect(opA.attempt.requestId).toBe("requestId-A");
      expect(opA.attempt.commandId).toBe(resA?.commandId);
      expect(opA.attempt.answer).toEqual({ approved: true });
    }
    expect(dialogs.getEdit("work-mac", "sess-1", "requestId-A")).toEqual({});
    expect(dialogs.getOperation("work-mac", "sess-1", "requestId-B")).toBeNull();
    expect(dialogs.getEdit("work-mac", "sess-1", "requestId-B").rawText).toBe(
      '{"value":"keep-my-draft-B"}',
    );
  });
});

describe("Shell catalog refresh on reconnect", () => {
  function catalog(peers = 2): Schemas["ListNodesResponse"] {
    const nodes = Array.from({ length: peers }, (_, i): Schemas["NodeInfo"] => ({
      nodeId: String(i), name: "Old", role: "node", state: "online", nodeEpoch: "e1", capabilities: [],
    }));
    nodes.push({ nodeId: "home", name: "Home", role: "hub", state: "online", capabilities: [] });
    return { localNodeId: "home", nodes };
  }

  function online(shell: ShellStore, nodeId = "0", nodeEpoch = "e1") {
    shell.handleFrame({ type: "node.status", nodeId, state: "online", nodeEpoch });
  }

  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => { vi.useRealTimers(); });

  it("refreshes once after a reconnect burst, even if the opening request fails", async () => {
    const initial = catalog(24);
    const listNodes = vi.fn<ZavodApi["listNodes"]>()
      .mockResolvedValueOnce(initial)
      .mockImplementationOnce(() => new Promise((_, reject) => {
        setTimeout(() => reject(new Error("Connection lost")), 150);
      }))
      .mockResolvedValue({ ...initial, nodes: initial.nodes.map(node => ({ ...node, name: "New" })) });
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();
    shell.handleConnectionOpen();
    const opening = shell.loadNodes();
    const peers = initial.nodes.filter(node => node.role === "node");
    for (const { nodeId } of peers) {
      online(shell, nodeId);
      shell.handleFrame({ type: "shell.snapshot", nodeId, nodeEpoch: "e1", seq: 5, items: [] });
      await vi.advanceTimersByTimeAsync(3);
    }
    expect(listNodes).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(200);
    await opening;
    expect(listNodes).toHaveBeenCalledTimes(3);
    expect(shell.error).toBeNull();
    expect(shell.loadingNodes).toBe(false);
    for (const { nodeId } of peers) {
      expect(shell.getNode(nodeId)?.name).toBe("New");
      expect(shell.isNodeCatalogConfirmed(nodeId)).toBe(true);
      expect(shell.shellCursor[nodeId]).toEqual({ nodeEpoch: "e1", seq: 5 });
    }
  });

  it("does not delay a single remote peer behind a catalog request", async () => {
    const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue(catalog(1));
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();
    const opening = shell.loadNodes();
    online(shell);
    expect(listNodes).toHaveBeenCalledTimes(3);
    await opening;
  });

  it("keeps live capabilities and the loading state while the next catalog is queued", async () => {
    const listNodes = vi.fn<ZavodApi["listNodes"]>()
      .mockResolvedValueOnce(catalog())
      .mockRejectedValueOnce(new ApiError(401, "unauthorized", "Old request"))
      .mockResolvedValue(catalog());
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();
    const opening = shell.loadNodes();
    online(shell);
    shell.handleFrame({
      type: "node.capabilities",
      nodeId: "0",
      capabilities: [{
        harness: "codex", availability: "ready", models: [], permissionModes: [],
        supportsSteer: true, supportsThinking: true, supportsNativeResume: true,
        supportsSubagents: true, dialogAnswerMode: "protocol_acked",
      }],
    });
    await opening;
    expect(shell.loadingNodes).toBe(true);
    expect(shell.authRequired).toBe(false);
    await vi.advanceTimersByTimeAsync(200);
    expect(shell.loadingNodes).toBe(false);
    expect(shell.getNodeCapabilities("0")[0]?.harness).toBe("codex");
  });

  it("issues a request within 125 ms even during continuous status updates", async () => {
    const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue(catalog());
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();
    const opening = shell.loadNodes();
    for (let i = 0; i < 25; i++) {
      online(shell, String(i % 2));
      await vi.advanceTimersByTimeAsync(5);
    }
    await opening;
    expect(listNodes).toHaveBeenCalledTimes(3);
    expect(shell.loadingNodes).toBe(false);
  });

  it("does not restart background work from a late catalog after teardown", async () => {
    const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue(catalog());
    const onLoaded = vi.fn();
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }), undefined, onLoaded);
    await shell.loadNodes();
    const opening = shell.loadNodes();
    online(shell);
    shell.destroy();
    await opening;
    await vi.advanceTimersByTimeAsync(200);
    expect(onLoaded).toHaveBeenCalledTimes(1);
    expect(listNodes).toHaveBeenCalledTimes(2);
  });

  it.each(["refresh", "connection", "epoch", "destroy"])(
    "cancels the queued request on %s",
    async (action) => {
      const listNodes = vi.fn<ZavodApi["listNodes"]>().mockResolvedValue(catalog());
      const app = createAppStores({ api: createMockApi({ listNodes }) });
      const { shell } = app;
      await shell.loadNodes();
      const opening = shell.loadNodes();
      online(shell);
      await opening;
      expect(shell.loadingNodes).toBe(true);
      if (action === "refresh") {
        await shell.loadNodes({ refresh: true });
        expect(listNodes).toHaveBeenLastCalledWith({ refresh: true });
      } else if (action === "connection") {
        shell.handleConnectionOpen();
        await shell.loadNodes();
      } else if (action === "epoch") {
        online(shell, "0", "e2");
        expect(listNodes).toHaveBeenCalledTimes(3);
      } else {
        app.destroy();
      }
      await vi.advanceTimersByTimeAsync(200);
      expect(listNodes).toHaveBeenCalledTimes(action === "destroy" ? 2 : 3);
      expect(shell.loadingNodes).toBe(false);
      if (action === "epoch") {
        expect(shell.getNodeEpoch("0")).toBe("e2");
        expect(shell.isNodeCatalogConfirmed("0")).toBe(false);
      }
      if (action !== "destroy") app.destroy();
    },
  );
});

describe("Pilot session recovery", () => {
  it("finishes loading on an addressed failure and recovers on the original subscription", () => {
    const transport = createFakeTransport();
    const session = new SessionStore(transport);
    const first = session.open("office", "task");
    const subId = session.resubscribe(true)!;
    const failure = {
      type: "session.subscription_error",
      nodeId: "office",
      sessionId: "task",
      subId,
      code: "node_offline",
    } as const;

    session.handleFrame({ ...failure, subId: first });
    session.handleFrame({ ...failure, nodeId: "home" });
    session.handleFrame({ ...failure, sessionId: "other-task" });
    expect(session.subscriptionError).toBeNull();
    expect(session.loading).toBe(true);
    expect(session.resyncing).toBe(true);

    session.handleFrame(failure);
    expect(session.subscriptionError).toBe("node_offline");
    expect(session.loading).toBe(false);
    expect(session.resyncing).toBe(false);
    session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "office",
      sessionId: "task",
      nodeEpoch: "new-epoch",
      seq: 4,
      state: makeSnapshotState("task"),
    });
    expect(session.subscriptionError).toBeNull();
    expect(session.session?.id).toBe("task");

    const resumed = session.resubscribe()!;
    expect(session.resyncing).toBe(true);
    session.handleFrame({
      type: "session.events",
      subId: resumed,
      nodeId: "office",
      sessionId: "task",
      nodeEpoch: "new-epoch",
      events: [],
    });
    expect(session.resyncing).toBe(false);
    expect(session.getCursor("office", "task")).toEqual({ nodeEpoch: "new-epoch", seq: 4 });

    session.handleFrame({ ...failure, subId: resumed, code: "not_found" });
    expect(session.subscriptionError).toBe("not_found");
    expect(session.session).toBeNull();
    expect(session.getCursor("office", "task")).toBeUndefined();
  });

  it("keeps live node status and epoch while reconciling delayed and superseded node catalogs", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    const listNodes = vi.fn<ZavodApi["listNodes"]>();
    const pending: ((catalog: Catalog) => void)[] = [];
    listNodes.mockImplementation(() => new Promise((resolve) => pending.push(resolve)));
    const home = {
      nodeId: "home", name: "Home", role: "hub", state: "online", capabilities: [],
    } as const;
    const office: Schemas["NodeInfo"] = {
      nodeId: "office", name: "Office", role: "node", state: "online", nodeEpoch: "old-epoch", capabilities: [],
    };
    const catalog = (...nodes: Catalog["nodes"]): Catalog => ({ localNodeId: "home", nodes });
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    const startup = shell.loadNodes();
    const connected = shell.loadNodes();
    shell.handleFrame({ type: "shell.snapshot", nodeId: "office", nodeEpoch: "new-epoch", seq: 1, items: [] });
    shell.handleFrame({ type: "node.status", nodeId: "office", state: "offline" });

    pending[1](catalog({ ...home, capabilities: [] }, office));
    await connected;
    expect(shell.getNode("office")).toMatchObject({
      name: "Office", state: "offline", nodeEpoch: "new-epoch",
    });
    pending[0](catalog());
    await startup;
    expect(shell.getNode("office")?.state).toBe("offline");

    const beforeRemoval = shell.sessionsByNode;
    const reconnected = shell.loadNodes();
    pending[2](catalog({ ...home, capabilities: [] }));
    await reconnected;
    expect(shell.getNode("office")).toBeUndefined();
    expect(shell.shellCursor.office).toBeUndefined();
    expect(shell.sessionsByNode.office).toBeUndefined();
    expect(beforeRemoval.office).toEqual([]);
  });

  it("does not roll back live WS epoch or clear nodeSummarySynced when REST catalog returns a stale epoch", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    let remoteEpoch = "vm-e1";
    const listNodes = vi.fn<ZavodApi["listNodes"]>(async (): Promise<Catalog> => ({
      localNodeId: "mac",
      nodes: [
        { nodeId: "mac", name: "Mac", role: "local", state: "online", nodeEpoch: "mac-e1", capabilities: [] },
        { nodeId: "vm", name: "VM Renamed", role: "node", state: "online", nodeEpoch: remoteEpoch, supportsCommandIntake: true, capabilities: [] },
      ],
    }));
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();

    shell.handleFrame({ type: "shell.snapshot", nodeId: "vm", nodeEpoch: "vm-e1", seq: 10, items: [] });
    expect(shell.isNodeSummarySynced("vm")).toBe(true);
    expect(shell.isNodeCatalogConfirmed("vm")).toBe(true);

    // WS reports a newer epoch while REST still returns stale vm-e1.
    shell.handleFrame({ type: "node.status", nodeId: "vm", state: "online", nodeEpoch: "vm-e2" });
    await vi.waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await Promise.resolve();
    expect(shell.getNode("vm")).toMatchObject({ name: "VM Renamed", state: "online", nodeEpoch: "vm-e2", supportsCommandIntake: true });
    expect(shell.isNodeCatalogConfirmed("vm")).toBe(false);
    expect(shell.isNodeSummarySynced("vm")).toBe(false);

    // New epoch snapshot reconciles summary; another stale REST refresh must NOT clear nodeSummarySynced.
    shell.handleFrame({ type: "shell.snapshot", nodeId: "vm", nodeEpoch: "vm-e2", seq: 1, items: [] });
    expect(shell.isNodeSummarySynced("vm")).toBe(true);
    await shell.loadNodes();
    expect(shell.getNode("vm")?.nodeEpoch).toBe("vm-e2");
    expect(shell.isNodeSummarySynced("vm")).toBe(true);
    expect(shell.isNodeCatalogConfirmed("vm")).toBe(false);

    // Once REST catches up to vm-e2, catalog confirmation succeeds without disturbing sync state.
    remoteEpoch = "vm-e2";
    await shell.loadNodes();
    expect(shell.isNodeSummarySynced("vm")).toBe(true);
    expect(shell.isNodeCatalogConfirmed("vm")).toBe(true);
  });

  it("refreshes node catalog when an outbound peer (role hub/local) transitions offline -> online so supportsUpdates and capabilities update without reload", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    let peerOnline = false;
    let peerRole: Schemas["NodeInfo"]["role"] = "hub";
    const listNodes = vi.fn<ZavodApi["listNodes"]>(async (): Promise<Catalog> => ({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "sc-mac",
          role: "local",
          state: "online",
          nodeEpoch: "mac-e1",
          supportsUpdates: true,
          capabilities: [],
        },
        peerOnline
          ? {
              nodeId: "agent-dev",
              name: "agent-dev",
              role: peerRole,
              state: "online",
              nodeEpoch: "dev-e1",
              supportsUpdates: true,
              supportsNodeSettings: true,
              capabilities: [
                {
                  harness: "codex",
                  models: [{ id: "gpt-5.4", displayName: "GPT-5.4" }],
                  permissionModes: ["workspace-write"],
                  supportsSteer: true,
                  supportsThinking: true,
                  supportsNativeResume: true,
                  supportsSubagents: true,
                  dialogAnswerMode: "protocol_acked",
                },
              ],
            }
          : {
              nodeId: "agent-dev",
              name: "agent-dev",
              role: peerRole,
              state: "offline",
              capabilities: [],
            },
      ],
    }));

    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();
    expect(shell.getNode("agent-dev")).toMatchObject({
      role: "hub",
      state: "offline",
    });
    expect(shell.getNode("agent-dev")?.supportsUpdates).toBeUndefined();

    // Outbound tunnel finishes connecting after initial REST load -> WS pushes node.status(online, epoch)
    peerOnline = true;
    shell.handleFrame({
      type: "node.status",
      nodeId: "agent-dev",
      state: "online",
      nodeEpoch: "dev-e1",
    });
    expect(shell.isNodeCatalogConfirmed("agent-dev")).toBe(false);
    await vi.waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await Promise.resolve();

    expect(shell.getNode("agent-dev")).toMatchObject({
      role: "hub",
      state: "online",
      nodeEpoch: "dev-e1",
      supportsUpdates: true,
      supportsNodeSettings: true,
    });
    expect(shell.getNode("agent-dev")?.capabilities).toHaveLength(1);
    expect(shell.isNodeCatalogConfirmed("agent-dev")).toBe(true);

    // Already-online remote peer with role="local" (default zavod serve) and same epoch STILL refreshes via isRemoteNode
    peerRole = "local";
    await shell.loadNodes();
    expect(shell.getNode("agent-dev")).toMatchObject({
      role: "local",
      state: "online",
      nodeEpoch: "dev-e1",
    });
    shell.handleFrame({
      type: "node.status",
      nodeId: "agent-dev",
      state: "online",
      nodeEpoch: "dev-e1",
    });
    await vi.waitFor(() => expect(listNodes).toHaveBeenCalledTimes(4));
    await Promise.resolve();
    expect(shell.getNode("agent-dev")?.supportsUpdates).toBe(true);
    expect(shell.getNode("agent-dev")?.role).toBe("local");

    // Local node already online with unchanged epoch does NOT trigger redundant loadNodes()
    shell.handleFrame({
      type: "node.status",
      nodeId: "mac",
      state: "online",
      nodeEpoch: "mac-e1",
    });
    await Promise.resolve();
    expect(listNodes).toHaveBeenCalledTimes(4);

    // Stale offline REST response must NOT falsely confirm catalog for an already-online WS node
    peerOnline = false;
    shell.handleFrame({
      type: "node.status",
      nodeId: "agent-dev",
      state: "online",
      nodeEpoch: "dev-e2",
    });
    await vi.waitFor(() => expect(listNodes).toHaveBeenCalledTimes(5));
    await Promise.resolve();
    expect(shell.getNode("agent-dev")?.state).toBe("online");
    expect(shell.isNodeCatalogConfirmed("agent-dev")).toBe(false);
  });

  it("applies node.capabilities in place, filters missing harnesses, preserves newer push over stale loadNodes, and forwards refresh", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    const pending: ((catalog: Catalog) => void)[] = [];
    const listNodes = vi.fn<ZavodApi["listNodes"]>(
      () => new Promise((resolve) => pending.push(resolve)),
    );
    const onNodesLoaded = vi.fn();
    const shell = new ShellStore(
      createFakeTransport(),
      createMockApi({ listNodes }),
      undefined,
      onNodesLoaded,
    );

    const initial = shell.loadNodes();
    pending.shift()!({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "Mac",
          role: "local",
          state: "online",
          nodeEpoch: "mac-e1",
          capabilities: [
            {
              harness: "codex",
              availability: "unavailable",
              models: [],
              permissionModes: [],
              supportsSteer: true,
              supportsThinking: true,
              supportsNativeResume: true,
              supportsSubagents: true,
              dialogAnswerMode: "protocol_acked",
            },
          ],
        },
      ],
    });
    await initial;
    expect(onNodesLoaded).toHaveBeenCalledTimes(1);

    // Start a stale in-flight loadNodes, then receive a live node.capabilities push
    const staleLoad = shell.loadNodes();
    shell.handleFrame({
      type: "node.capabilities",
      nodeId: "mac",
      capabilities: [
        {
          harness: "codex",
          availability: "ready",
          models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["high"] }],
          permissionModes: ["read-only", "on-request", "auto", "never"],
          permissionModeKinds: {
            "read-only": "read_only",
            "on-request": "workspace_on_request",
            auto: "automatic",
            never: "unrestricted",
          },
          supportsSteer: true,
          supportsThinking: true,
          supportsNativeResume: true,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
        },
        {
          harness: "pi",
          availability: "missing",
          models: [],
          permissionModes: [],
          supportsSteer: false,
          supportsThinking: false,
          supportsNativeResume: false,
          supportsSubagents: false,
          dialogAnswerMode: "protocol_acked",
        },
      ],
    });

    expect(shell.getNode("mac")?.capabilities).toHaveLength(1);
    expect(shell.getNode("mac")?.capabilities[0]).toMatchObject({
      harness: "codex",
      availability: "ready",
      permissionModes: ["read-only", "on-request", "auto", "never"],
    });
    expect(onNodesLoaded).toHaveBeenCalledTimes(2);

    // Resolving the stale REST response must NOT clobber the fresher WS push
    pending.shift()!({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "Mac",
          role: "local",
          state: "online",
          nodeEpoch: "mac-e1",
          capabilities: [
            {
              harness: "codex",
              availability: "unavailable",
              models: [],
              permissionModes: [],
              supportsSteer: true,
              supportsThinking: true,
              supportsNativeResume: true,
              supportsSubagents: true,
              dialogAnswerMode: "protocol_acked",
            },
          ],
        },
      ],
    });
    await staleLoad;
    expect(shell.getNode("mac")?.capabilities[0].availability).toBe("ready");
    expect(shell.getNode("mac")?.capabilities[0].models).toHaveLength(1);

    // Explicit refresh passes { refresh: true } to listNodes and updates capabilities
    const forced = shell.loadNodes({ refresh: true });
    expect(listNodes).toHaveBeenLastCalledWith({ refresh: true });
    pending.shift()!({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "Mac",
          role: "local",
          state: "online",
          nodeEpoch: "mac-e1",
          capabilities: [
            {
              harness: "codex",
              availability: "ready",
              models: [{ id: "gpt-5.5", displayName: "GPT-5.5", thinkingLevels: ["high"] }],
              permissionModes: ["read-only", "on-request"],
              supportsSteer: true,
              supportsThinking: true,
              supportsNativeResume: true,
              supportsSubagents: true,
              dialogAnswerMode: "protocol_acked",
            },
          ],
        },
      ],
    });
    await forced;
    expect(shell.getNode("mac")?.capabilities[0].models[0].id).toBe("gpt-5.5");
  });

  it("tracks workspaceRevision on terminal turns, terminal tool calls, and project mutations", () => {
    const transport = createFakeTransport();
    const session = new SessionStore(transport);
    const subId = session.open("home", "sess-1");
    session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "e1",
      seq: 1,
      state: makeSnapshotState("sess-1"),
    });
    expect(session.workspaceRevision).toBe(0);

    let seq = 1;
    const emit = (payload: StreamEvent["payload"]) => {
      session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "home",
        sessionId: "sess-1",
        nodeEpoch: "e1",
        events: [
          {
            seq: ++seq,
            sessionId: "sess-1",
            streamId: "stream-sess-1",
            createdAt: "2026-01-01T00:00:00Z",
            payload,
          },
        ],
      });
    };

    emit({ kind: "turn", status: "started" });
    emit({
      kind: "tool_call",
      toolCallId: "tc-1",
      name: "edit_file",
      category: "edit",
      status: "running",
    });
    emit({ kind: "message", role: "assistant", text: "working", delta: true });
    expect(session.workspaceRevision).toBe(0);

    emit({
      kind: "tool_call",
      toolCallId: "tc-1",
      name: "edit_file",
      category: "edit",
      status: "completed",
    });
    expect(session.workspaceRevision).toBe(1);

    emit({ kind: "turn", status: "completed" });
    expect(session.workspaceRevision).toBe(2);

    emit({
      kind: "session",
      action: "project_attached",
      project: {
        name: "repo",
        canonicalPath: "/srv/repo",
        kind: "repo",
        addedAt: "2026-01-01T00:00:00Z",
      },
    });
    expect(session.workspaceRevision).toBe(3);

    session.open("home", "sess-2");
    expect(session.workspaceRevision).toBe(0);
  });

  it("bumps workspaceRevision on snapshot and history resyncs after initial open", () => {
    const transport = createFakeTransport();
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);

    // Initial snapshot open keeps workspaceRevision at 0
    const sub1 = session.open("home", "sess-1");
    session.handleFrame({
      type: "session.snapshot",
      subId: sub1,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "e1",
      seq: 5,
      state: makeSnapshotState("sess-1"),
    });
    expect(session.workspaceRevision).toBe(0);

    // node_reconnected resync resolved via session.snapshot bumps workspaceRevision
    session.handleFrame({
      type: "session.resync_required",
      subId: sub1,
      nodeId: "home",
      sessionId: "sess-1",
      reason: "node_reconnected",
    });
    const sub2 = session.activeSubId!;
    session.handleFrame({
      type: "session.snapshot",
      subId: sub2,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "e2",
      seq: 10,
      state: makeSnapshotState("sess-1"),
    });
    expect(session.workspaceRevision).toBe(1);

    // seq_gap resync resolved via completed session.history bumps workspaceRevision on done
    session.handleFrame({
      type: "session.resync_required",
      subId: sub2,
      nodeId: "home",
      sessionId: "sess-1",
      reason: "seq_gap",
    });
    const sub3 = session.activeSubId!;
    const page = {
      type: "session.history" as const,
      subId: sub3,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "e2",
      baseSeq: 0,
      seq: 12,
    };
    session.handleFrame({ ...page, index: 0, done: false, session: makeSession("sess-1") });
    expect(session.workspaceRevision).toBe(1);
    session.handleFrame({ ...page, index: 1, done: true });
    expect(session.workspaceRevision).toBe(2);
  });

  it("keeps loading without flashing connection_unavailable when opening during initial WS connecting", () => {
    const connectingTransport = {
      status: "connecting",
      send: vi.fn(() => false),
    };
    const session = new SessionStore(connectingTransport);
    session.open("home", "sess-1");

    expect(session.loading).toBe(true);
    expect(session.subscriptionError).toBeNull();

    const disconnectedTransport = {
      status: "disconnected",
      send: vi.fn(() => false),
    };
    const offlineSession = new SessionStore(disconnectedTransport);
    offlineSession.open("home", "sess-1");

    expect(offlineSession.loading).toBe(false);
    expect(offlineSession.subscriptionError).toBe("connection_unavailable");
  });

  it("resumes cached session incrementally on A -> B -> A switch while keeping session null until confirmed", () => {
    const transport = createFakeTransport();
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);

    const subA1 = session.open("home", "sess-A");
    session.handleFrame({
      type: "session.snapshot",
      subId: subA1,
      nodeId: "home",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 10,
      state: {
        ...makeSnapshotState("sess-A"),
        events: [
          {
            seq: 10,
            sessionId: "sess-A",
            streamId: "sess-A:root",
            createdAt: "2026-12-11T10:00:00Z",
            payload: { kind: "message", role: "user", text: "cached msg" },
          },
        ],
      },
    });

    const subB = session.open("home", "sess-B");
    session.handleFrame({
      type: "session.snapshot",
      subId: subB,
      nodeId: "home",
      sessionId: "sess-B",
      nodeEpoch: "epoch-1",
      seq: 11,
      state: makeSnapshotState("sess-B"),
    });

    transport.sent.length = 0;
    const subA2 = session.open("home", "sess-A");
    expect(session.session).toBeNull();
    expect(session.loading).toBe(true);
    expect(transport.sent).toContainEqual({
      type: "subscribe.session",
      subId: subA2,
      nodeId: "home",
      sessionId: "sess-A",
      historyPages: true,
      deferToolBodies: true,
      afterEpoch: "epoch-1",
      afterSeq: 10,
    });

    const delta: StreamEvent = {
      seq: 12,
      sessionId: "sess-A",
      streamId: "sess-A:root",
      createdAt: "2026-12-11T10:01:00Z",
      payload: { kind: "message", role: "assistant", text: "delta msg" },
    };
    session.handleFrame({
      type: "session.history",
      subId: subA2,
      nodeId: "home",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      baseSeq: 10,
      seq: 12,
      index: 0,
      done: false,
      session: makeSession("sess-A"),
      previewEvents: [delta],
    });
    expect(session.loadingHistory).toBe(true);
    expect(session.historyPreview).toEqual([delta]);
    expect(session.getCursor("home", "sess-A")?.seq).toBe(10);
    session.handleFrame({
      type: "session.history",
      subId: subA2,
      nodeId: "home",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      baseSeq: 10,
      seq: 12,
      index: 1,
      done: true,
      events: [delta],
    });

    expect(session.loadingHistory).toBe(false);
    expect(session.historyPreview).toBeUndefined();
    expect(session.loading).toBe(false);
    expect(session.session?.id).toBe("sess-A");
    expect(session.events.map((e) => e.seq)).toEqual([10, 12]);
  });

  it("forces a full resync if pending resume cache is purged mid-flight during paged history or session.events", () => {
    const transport = createFakeTransport();
    let nextSub = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++nextSub}`);

    const seedAndSwitchBack = () => {
      const subA1 = session.open("home", "sess-A");
      session.handleFrame({
        type: "session.snapshot",
        subId: subA1,
        nodeId: "home",
        sessionId: "sess-A",
        nodeEpoch: "epoch-1",
        seq: 10,
        state: {
          ...makeSnapshotState("sess-A"),
          events: [
            {
              seq: 10,
              sessionId: "sess-A",
              streamId: "sess-A:root",
              createdAt: "2026-12-11T10:00:00Z",
              payload: { kind: "message", role: "user", text: "base msg" },
            },
          ],
        },
      });
      const subB = session.open("home", "sess-B");
      session.handleFrame({
        type: "session.snapshot",
        subId: subB,
        nodeId: "home",
        sessionId: "sess-B",
        nodeEpoch: "epoch-1",
        seq: 11,
        state: makeSnapshotState("sess-B"),
      });
      transport.sent.length = 0;
      return session.open("home", "sess-A");
    };

    // Case 1: purge between session.history page 0 and done=true must not commit truncated delta.
    const subPaged = seedAndSwitchBack();
    session.handleFrame({
      type: "session.history",
      subId: subPaged,
      nodeId: "home",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      baseSeq: 10,
      seq: 12,
      index: 0,
      done: false,
      session: makeSession("sess-A"),
    });
    session.purgeOfflineSnapshots("home", ["sess-A"]);
    transport.sent.length = 0;
    session.handleFrame({
      type: "session.history",
      subId: subPaged,
      nodeId: "home",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      baseSeq: 10,
      seq: 12,
      index: 1,
      done: true,
      events: [
        {
          seq: 12,
          sessionId: "sess-A",
          streamId: "sess-A:root",
          createdAt: "2026-12-11T10:01:00Z",
          payload: { kind: "message", role: "assistant", text: "delta only" },
        },
      ],
    });
    expect(session.session).toBeNull();
    expect(session.events).toEqual([]);
    expect(session.loading).toBe(true);
    expect(session.hasOfflineSnapshot("home", "sess-A")).toBe(false);
    expect(transport.sent).toContainEqual(
      expect.objectContaining({
        type: "subscribe.session",
        nodeId: "home",
        sessionId: "sess-A",
        historyPages: true,
      }),
    );
    const pagedResub = transport.sent.find((f) => f.type === "subscribe.session");
    expect(pagedResub && "afterSeq" in pagedResub ? pagedResub.afterSeq : undefined).toBeUndefined();

    // Case 2: purge before session.events arrives on a non-paged peer must force full resync.
    const subEvents = seedAndSwitchBack();
    session.purgeOfflineSnapshots("home", ["sess-A"]);
    transport.sent.length = 0;
    session.handleFrame({
      type: "session.events",
      subId: subEvents,
      nodeId: "home",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [],
    });
    expect(session.session).toBeNull();
    expect(session.loading).toBe(true);
    const eventsResub = transport.sent.find((f) => f.type === "subscribe.session");
    expect(eventsResub).toBeDefined();
    expect(eventsResub && "afterSeq" in eventsResub ? eventsResub.afterSeq : undefined).toBeUndefined();
  });

  it("aborts in-flight workspace inspection requests when switching to another session", async () => {
    const signals: AbortSignal[] = [];
    const inspectWorkspaceWithSignal = vi.fn(
      (_nodeId: string, _sessionId: string, signal?: AbortSignal) =>
        new Promise<WorkspaceView>((_resolve, reject) => {
          if (signal) {
            signals.push(signal);
            signal.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")));
          }
        }),
    );
    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ inspectWorkspaceWithSignal }),
    );
    session.open("home", "sess-A");
    const pending = session.inspectWorkspace();
    expect(signals).toHaveLength(1);
    expect(signals[0]!.aborted).toBe(false);

    session.open("home", "sess-B");
    expect(signals[0]!.aborted).toBe(true);
    await expect(pending).resolves.toBeNull();
  });

  it("applies an earlier loadNodes response while a newer request is still in flight without clobbering live peer status", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    const pending: ((catalog: Catalog) => void)[] = [];
    const listNodes = vi.fn<ZavodApi["listNodes"]>(
      () => new Promise((resolve) => pending.push(resolve)),
    );
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));

    const startup = shell.loadNodes();
    // Peer comes online over WS before startup GET /api/nodes resolves -> starts a second loadNodes.
    shell.handleFrame({
      type: "node.status",
      nodeId: "peer-1",
      state: "online",
      nodeEpoch: "peer-e1",
    });
    expect(pending).toHaveLength(2);

    // Startup response returns first (with local metadata ready, peer-1 still offline in that older snapshot).
    pending[0]!({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "Mac",
          platform: "darwin/arm64",
          role: "hub",
          state: "online",
          nodeEpoch: "mac-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
        {
          nodeId: "peer-1",
          name: "Peer 1",
          role: "node",
          state: "offline",
          capabilities: [],
        },
      ],
    });
    await startup;

    // Earlier response must apply immediately for local node while keeping peer-1 online & unconfirmed.
    expect(shell.localNodeId).toBe("mac");
    expect(shell.getNode("mac")).toMatchObject({
      platform: "darwin/arm64",
      supportsServerSnooze: true,
    });
    expect(shell.isNodeCatalogConfirmed("mac")).toBe(true);
    expect(shell.getNode("peer-1")).toMatchObject({
      state: "online",
      nodeEpoch: "peer-e1",
    });
    expect(shell.isNodeCatalogConfirmed("peer-1")).toBe(false);
    expect(shell.loadingNodes).toBe(true);

    // Second response completes and confirms peer-1.
    pending[1]!({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "Mac",
          platform: "darwin/arm64",
          role: "hub",
          state: "online",
          nodeEpoch: "mac-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
        {
          nodeId: "peer-1",
          name: "Peer 1",
          role: "node",
          state: "online",
          nodeEpoch: "peer-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
      ],
    });
    await vi.waitFor(() => expect(shell.loadingNodes).toBe(false));
    expect(shell.getNode("peer-1")?.supportsServerSnooze).toBe(true);
    expect(shell.isNodeCatalogConfirmed("peer-1")).toBe(true);
  });

  it("invalidates stale offline catalog and reloads nodes when shell.snapshot brings a peer online without node.status", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    let peerOnline = false;
    const listNodes = vi.fn<ZavodApi["listNodes"]>(async (): Promise<Catalog> => ({
      localNodeId: "mac",
      nodes: [
        {
          nodeId: "mac",
          name: "Mac",
          role: "hub",
          state: "online",
          nodeEpoch: "mac-e1",
          supportsServerSnooze: true,
          capabilities: [],
        },
        peerOnline
          ? {
              nodeId: "peer-1",
              name: "Peer 1",
              role: "node",
              state: "online",
              nodeEpoch: "peer-e1",
              supportsServerSnooze: true,
              capabilities: [],
            }
          : {
              nodeId: "peer-1",
              name: "Peer 1",
              role: "node",
              state: "offline",
              capabilities: [],
            },
      ],
    }));
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));
    await shell.loadNodes();
    expect(shell.isNodeCatalogConfirmed("peer-1")).toBe(true);

    peerOnline = true;
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "peer-1",
      nodeEpoch: "peer-e1",
      seq: 3,
      items: [],
    });
    expect(shell.isNodeCatalogConfirmed("peer-1")).toBe(false);
    expect(shell.isNodeAwaitingCatalog("peer-1")).toBe(true);

    await vi.waitFor(() => expect(listNodes).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(shell.isNodeCatalogConfirmed("peer-1")).toBe(true));
    expect(shell.getNode("peer-1")?.supportsServerSnooze).toBe(true);
  });

  it("prevents an earlier loadNodes response from clearing authRequired or error after a newer request fails", async () => {
    type Catalog = Schemas["ListNodesResponse"];
    const pending: Array<{
      resolve: (catalog: Catalog) => void;
      reject: (err: unknown) => void;
    }> = [];
    const listNodes = vi.fn<ZavodApi["listNodes"]>(
      () =>
        new Promise((resolve, reject) => {
          pending.push({ resolve, reject });
        }),
    );
    const shell = new ShellStore(createFakeTransport(), createMockApi({ listNodes }));

    const first = shell.loadNodes();
    const second = shell.loadNodes();
    expect(pending).toHaveLength(2);

    pending[1]!.reject(new ApiError(401, "unauthorized", "Unauthorized"));
    await second;
    expect(shell.authRequired).toBe(true);
    expect(shell.error).toBe("Unauthorized");

    pending[0]!
      .resolve({
        localNodeId: "mac",
        nodes: [
          {
            nodeId: "mac",
            name: "Mac",
            role: "hub",
            state: "online",
            nodeEpoch: "mac-e1",
            capabilities: [],
          },
        ],
      });
    await first;
    expect(shell.authRequired).toBe(true);
    expect(shell.error).toBe("Unauthorized");
    expect(shell.localNodeId).toBeNull();
    expect(shell.getNode("mac")).toBeUndefined();
  });

  it("caches, deduplicates, and invalidates deferred tool-call details across session switches", async () => {
    const transport = createFakeTransport();
    const calls: Array<{ nodeId: string; sessionId: string; toolCallId: string }> = [];
    let resolveFirst: ((v: { toolCallId: string; output: string; rawArguments: string }) => void) | null = null;
    const api = {
      getToolCallDetails: vi.fn((nodeId: string, sessionId: string, params: { streamId: string; turnId?: string; toolCallId: string }) => {
        calls.push({ nodeId, sessionId, toolCallId: params.toolCallId });
        return new Promise((resolve) => {
          resolveFirst = resolve as typeof resolveFirst;
        });
      }),
    } as unknown as ZavodApi;

    const session = new SessionStore(transport, api);
    session.open("home", "sess-1");

    const req = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-1" };
    // Concurrent calls for the same tool call deduplicate to 1 API request.
    const p1 = session.loadToolCallDetails(req);
    const p2 = session.loadToolCallDetails(req);
    expect(calls).toHaveLength(1);
    expect(calls[0]).toEqual({ nodeId: "home", sessionId: "sess-1", toolCallId: "tc-1" });

    resolveFirst!({ toolCallId: "tc-1", output: "full output", rawArguments: '{"command":"ls"}' });
    const [r1, r2] = await Promise.all([p1, p2]);
    expect(r1?.output).toBe("full output");
    expect(r2).toEqual(r1);

    // Subsequent call hits cache without another API request.
    const r3 = await session.loadToolCallDetails(req);
    expect(r3?.output).toBe("full output");
    expect(calls).toHaveLength(1);
    expect(session.getCachedToolCallDetails(req)?.output).toBe("full output");

    // Live tool_call event for the same tool invalidates the cached entry so live updates are never shadowed.
    session.handleFrame({
      type: "session.snapshot",
      subId: session.activeSubId!,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: makeSnapshotState("sess-1"),
    });
    const liveReq = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-live" };
    resolveFirst = null;
    const pLive = session.loadToolCallDetails(liveReq);
    resolveFirst!({ toolCallId: "tc-live", output: "running output", rawArguments: '{"command":"ls"}' });
    await pLive;
    expect(session.getCachedToolCallDetails(liveReq)?.output).toBe("running output");

    session.handleFrame({
      type: "session.events",
      subId: session.activeSubId!,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "sess-1:root",
          turnId: "t1",
          createdAt: "2026-12-20T10:00:00Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-live",
            name: "bash",
            status: "completed",
            output: "final live output",
          },
        },
      ],
    });
    expect(session.getCachedToolCallDetails(liveReq)).toBeUndefined();

    // Live tool_call event arriving while a pre-update fetch is in flight must drop the stale response.
    resolveFirst = null;
    const raceReq = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-race" };
    const racePromise = session.loadToolCallDetails(raceReq);
    session.handleFrame({
      type: "session.events",
      subId: session.activeSubId!,
      nodeId: "home",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: "sess-1:root",
          turnId: "t1",
          createdAt: "2026-12-20T10:00:01Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-race",
            name: "bash",
            status: "completed",
            output: "fresh live output",
          },
        },
      ],
    });
    resolveFirst!({ toolCallId: "tc-race", output: "stale pre-update output", rawArguments: "{}" });
    expect(await racePromise).toBeNull();
    expect(session.getCachedToolCallDetails(raceReq)).toBeUndefined();

    // Resync (seq_gap / late secret redaction) arriving while a fetch is in flight must drop the stale response.
    resolveFirst = null;
    const redactionReq = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-redact" };
    const redactionPromise = session.loadToolCallDetails(redactionReq);
    session.handleFrame({
      type: "session.resync_required",
      subId: session.activeSubId!,
      nodeId: "home",
      sessionId: "sess-1",
      reason: "seq_gap",
    });
    resolveFirst!({ toolCallId: "tc-redact", output: "pre-redaction secret", rawArguments: "{}" });
    expect(await redactionPromise).toBeNull();
    expect(session.getCachedToolCallDetails(redactionReq)).toBeUndefined();

    // Resync with reason "epoch_changed" must immediately clear cached entries and fence both resolved and rejected in-flight responses.
    let rejectFirst: ((err: Error) => void) | null = null;
    api.getToolCallDetails = vi.fn(
      (nodeId: string, sessionId: string, params: { streamId: string; turnId?: string; toolCallId: string }) => {
        calls.push({ nodeId, sessionId, toolCallId: params.toolCallId });
        return new Promise((resolve, reject) => {
          resolveFirst = resolve as typeof resolveFirst;
          rejectFirst = reject;
        });
      },
    ) as unknown as ZavodApi["getToolCallDetails"];

    resolveFirst = null;
    const epochReq = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-epoch" };
    const epochPromise = session.loadToolCallDetails(epochReq);
    session.handleFrame({
      type: "session.resync_required",
      subId: session.activeSubId!,
      nodeId: "home",
      sessionId: "sess-1",
      reason: "epoch_changed",
    });
    resolveFirst!({ toolCallId: "tc-epoch", output: "pre-epoch output", rawArguments: "{}" });
    expect(await epochPromise).toBeNull();
    expect(session.getCachedToolCallDetails(epochReq)).toBeUndefined();

    // A pre-epoch HTTP failure rejecting after epoch_changed must also be fenced to null (no stale error banner).
    rejectFirst = null;
    const epochErrReq = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-epoch-err" };
    const epochErrPromise = session.loadToolCallDetails(epochErrReq);
    session.handleFrame({
      type: "session.resync_required",
      subId: session.activeSubId!,
      nodeId: "home",
      sessionId: "sess-1",
      reason: "epoch_changed",
    });
    rejectFirst!(new Error("503 peer restarting"));
    expect(await epochErrPromise).toBeNull();

    // Switching sessions clears cached details and ignores stale in-flight responses.
    resolveFirst = null;
    const staleReq = { streamId: "sess-1:root", turnId: "t1", toolCallId: "tc-stale" };
    const stalePromise = session.loadToolCallDetails(staleReq);
    session.open("home", "sess-2");
    resolveFirst!({ toolCallId: "tc-stale", output: "stale output", rawArguments: "{}" });
    expect(await stalePromise).toBeNull();
    expect(session.getCachedToolCallDetails(staleReq)).toBeUndefined();
  });
});
