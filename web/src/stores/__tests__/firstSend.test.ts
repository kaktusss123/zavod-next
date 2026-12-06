import { describe, expect, it, vi } from "vitest";
import type { AttachmentRef, NodeInfo, Session } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import {
  FIRST_SEND_RECOVERY_STORAGE_KEY,
  type KeyValueStorage,
} from "../../lib/firstSendRecoveryStorage.js";
import { requiresExplicitRemoval } from "../../lib/firstSendState.js";
import { createAppStores } from "../app.svelte.js";
import { FirstSendStore } from "../firstSend.svelte.js";

function createMemoryStorage(): KeyValueStorage & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => {
      data.set(key, value);
    },
    removeItem: (key) => {
      data.delete(key);
    },
  };
}

function makeNode(nodeId: string, overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId,
    name: nodeId,
    role: "local",
    state: "online",
    supportsFirstSendRecovery: true,
    capabilities: [
      {
        harness: "codex",
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        models: [
          { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
        ],
        permissionModes: ["workspace-write", "full-access"],
      },
    ],
    ...overrides,
  };
}

function makeSession(id: string): Session {
  return {
    id,
    title: "First task",
    harness: "codex",
    workspaceDir: `/tmp/${id}`,
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
  };
}

function makeRef(id: string, name = "file.txt"): AttachmentRef {
  return {
    id,
    name,
    relativePath: `uploads/${id}-${name}`,
    mimeType: "text/plain",
    sizeBytes: 4,
    createdAt: "2026-12-06T00:00:00Z",
  };
}

function makeMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unexpected = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: unexpected,
    listKnownProjects: unexpected,
    getCreationReceipt: unexpected,
    getInputReceipt: unexpected,
    getSessionUpload: unexpected,
    putSessionUpload: unexpected,
    createSession: unexpected,
    patchSession: unexpected,
    deleteSession: unexpected,
    submitInput: unexpected,
    updateQueuedMessage: unexpected,
    deleteQueuedMessage: unexpected,
    resumeQueue: unexpected,
    stopSession: unexpected,
    restartSession: unexpected,
    respondDialog: unexpected,
    attachProject: unexpected,
    detachProject: unexpected,
    inspectWorkspace: unexpected,
    getLocalDiff: unexpected,
    readSessionFile: unexpected,
    uploadSessionFile: unexpected,
    listPeers: unexpected,
    createPeerInvite: unexpected,
    connectPeer: unexpected,
    removePeer: unexpected,
    ...overrides,
  };
}

function createStore(opts: {
  api?: Partial<ZavodApi>;
  nodes?: Record<string, NodeInfo>;
  isConnected?: () => boolean;
  storage?: KeyValueStorage | null;
}) {
  const nodes = opts.nodes ?? { "work-mac": makeNode("work-mac") };
  let seq = 0;
  const storage = opts.storage === undefined ? createMemoryStorage() : opts.storage;
  const store = new FirstSendStore({
    api: makeMockApi(opts.api),
    getNode: (id) => nodes[id],
    isConnected: opts.isConnected,
    storage,
    generateId: () => `id-${++seq}`,
  });
  return { store, storage, nodes };
}

describe("FirstSendStore: happy path, guards, node switch, and storage gate", () => {
  it("runs create -> sequential uploads -> direct send once, guards double click, and persists keys before calls", async () => {
    const order: string[] = [];
    let releaseCreate!: () => void;
    const createGate = new Promise<void>((r) => {
      releaseCreate = r;
    });
    const storage = createMemoryStorage();

    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key, body) => {
      order.push(`create:${key}:${body.harness}`);
      expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain(key);
      await createGate;
      return { commandId: key, created: true, session: makeSession("sess-1") };
    });
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, sessId, attId, file) => {
        order.push(`upload:${sessId}:${attId}:${file.name}`);
        expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain(attId);
        return makeRef(attId, file.name);
      },
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, sessId, key, body) => {
      order.push(`input:${sessId}:${key}:${body.mode}:${body.attachments?.length ?? 0}`);
      const stored = storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)!;
      expect(stored).toContain(key);
      expect(stored).not.toContain("Secret prompt");
      expect(stored).not.toContain("a.txt");
      return {
        commandId: key,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered",
      };
    });

    const { store } = createStore({
      api: { createSession, putSessionUpload, submitInput },
      storage,
    });
    store.setNodeId("work-mac");
    store.setProjectPaths(["/srv/repo-a"]);
    store.setTitle("Task title");
    store.setText("Secret prompt");
    store.setSelection({ start: 0, end: 6 });
    store.addFiles([
      new File(["aaaa"], "a.txt", { type: "text/plain" }),
      new File(["bbbb"], "b.txt", { type: "text/plain" }),
    ]);

    const first = store.submit();
    expect(await store.submit()).toEqual({ kind: "busy" });
    store.setText("Should not overwrite");
    expect(store.draft.text).toBe("Secret prompt");

    releaseCreate();
    const res = await first;
    expect(res).toEqual({
      kind: "completed",
      target: { nodeId: "work-mac", sessionId: "sess-1" },
      shouldNavigate: true,
      deliveryState: "delivered",
    });
    expect(order).toEqual([
      "create:id-3:codex",
      "upload:sess-1:id-1:a.txt",
      "upload:sess-1:id-2:b.txt",
      "input:sess-1:id-4:send:2",
    ]);
    expect(store.draft.text).toBe("");
    expect(store.draft.nodeId).toBe("work-mac");
    expect(store.draft.projectPaths).toEqual([]);
    expect(store.draft.title).toBe("");
    expect(store.files).toEqual([]);
    expect(store.attempt).toBeNull();
    expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
    expect(storage.data.size).toBe(0);
  });

  it("preserves last selected nodeId on clean reset without elevated params and requires file confirmation if attached before initial node selection", async () => {
    const storage = createMemoryStorage();
    const nodes: Record<string, NodeInfo> = {
      "node-remote": makeNode("node-remote", {
        name: "Build VM",
        role: "node",
        capabilities: [
          {
            harness: "codex",
            supportsSteer: true,
            supportsThinking: true,
            supportsNativeResume: true,
            supportsSubagents: true,
            dialogAnswerMode: "protocol_acked",
            models: [
              { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
            ],
            permissionModes: ["on-request", "never"],
          },
        ],
      }),
    };
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-remote"),
    }));
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(async (_n, _s, id, file) =>
      makeRef(id, file.name),
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => ({
      commandId: key,
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    }));

    const { store } = createStore({
      api: { createSession, putSessionUpload, submitInput },
      nodes,
      storage,
    });

    // Attaching a file before any node is confirmed must require confirmation once assigned.
    store.addFiles([new File(["abc"], "early.txt", { type: "text/plain" })]);
    expect(store.draft.nodeId).toBeNull();
    expect((await store.submit()).kind).toBe("invalid");

    store.setNodeId("node-remote");
    expect(store.files[0].status).toBe("needs_node_confirmation");
    expect((await store.submit()).kind).toBe("invalid");
    expect(store.confirmFileForCurrentNode(store.files[0].attachmentId)).toBe(true);

    store.setProjectPaths(["/srv/app"]);
    store.setTitle("Dangerous run");
    store.setPermissionMode("never");
    store.setText("Run on remote");

    expect((await store.submit()).kind).toBe("completed");
    expect(storage.data.size).toBe(0);
    expect(store.draft.nodeId).toBe("node-remote");
    expect(store.draft.text).toBe("");
    expect(store.draft.title).toBe("");
    expect(store.draft.projectPaths).toEqual([]);
    expect(store.draft.permissionMode).toBe("on-request");
    expect(store.files).toEqual([]);
  });

  it("blocks silent send when storage write fails and allows explicit continuation with warning", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-1"),
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => ({
      commandId: key,
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    }));

    const { store } = createStore({
      api: { createSession, submitInput },
      storage: null,
    });
    expect(store.storageAvailable).toBe(false);
    expect(store.storageWarning).toMatch(/памяти вкладки/i);

    store.setNodeId("work-mac");
    store.setText("Run task");
    const blocked = await store.submit();
    expect(blocked).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(createSession).not.toHaveBeenCalled();

    store.acknowledgeStorageUnavailable();
    const ok = await store.submit();
    expect(ok.kind).toBe("completed");
    expect(store.storageWarning).toBeTruthy();
    expect(createSession).toHaveBeenCalledTimes(1);
  });

  it("switches nodes safely: preserves text, clears projects, requires file confirmation, and never escalates access", async () => {
    const nodes: Record<string, NodeInfo> = {
      "node-a": makeNode("node-a"),
      "node-b": makeNode("node-b", {
        capabilities: [
          {
            harness: "codex",
            supportsSteer: true,
            supportsThinking: false,
            supportsNativeResume: true,
            supportsSubagents: false,
            dialogAnswerMode: "protocol_acked",
            models: [{ id: "gpt-5.4", displayName: "GPT-5.4" }],
            permissionModes: ["full-access"],
          },
        ],
      }),
    };
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key, body) => {
      expect(body.permissionMode).toBeUndefined();
      expect(body.thinkingLevel).toBeUndefined();
      return { commandId: key, created: true, session: makeSession("sess-b") };
    });
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(async (_n, _s, id, file) =>
      makeRef(id, file.name),
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => ({
      commandId: key,
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    }));

    const { store } = createStore({
      api: { createSession, putSessionUpload, submitInput },
      nodes,
    });
    store.setNodeId("node-a");
    store.setProjectPaths(["/a/repo"]);
    store.setText("Keep my prompt");
    store.addFiles([new File(["data"], "doc.txt", { type: "text/plain" })]);

    store.setNodeId("node-b");
    expect(store.draft.text).toBe("Keep my prompt");
    expect(store.draft.projectPaths).toEqual([]);
    expect(store.draft.permissionMode).toBeNull();
    expect(store.draft.thinkingLevel).toBeNull();
    expect(store.files[0].status).toBe("needs_node_confirmation");

    // Blocked until user explicitly confirms or replaces the file for node-b.
    expect((await store.submit()).kind).toBe("invalid");
    expect(createSession).not.toHaveBeenCalled();

    expect(store.confirmFileForCurrentNode(store.files[0].attachmentId)).toBe(true);
    expect((await store.submit()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
  });

  it("blocks submit when disconnected, node offline, or selected capability disappeared", async () => {
    let connected = false;
    const nodes: Record<string, NodeInfo> = { "work-mac": makeNode("work-mac") };
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const { store } = createStore({
      api: { createSession },
      nodes,
      isConnected: () => connected,
    });

    store.setNodeId("work-mac");
    store.setText("Hello");
    expect((await store.submit()).kind).toBe("invalid");

    connected = true;
    nodes["work-mac"] = makeNode("work-mac", { state: "offline" });
    expect((await store.submit()).kind).toBe("invalid");

    nodes["work-mac"] = makeNode("work-mac", {
      capabilities: [
        {
          harness: "codex",
          supportsSteer: true,
          supportsThinking: true,
          supportsNativeResume: true,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          models: [{ id: "other-model", displayName: "Other" }],
          permissionModes: ["workspace-write"],
        },
      ],
    });
    // Draft still references disappeared model "gpt-5.4".
    expect((await store.submit()).kind).toBe("invalid");
    expect(createSession).not.toHaveBeenCalled();
  });

  it("does not force navigation on late success after leaving home view and preserves ordinary session drafts", async () => {
    let finishInput!: () => void;
    const inputGate = new Promise<void>((r) => {
      finishInput = r;
    });
    const api = makeMockApi({
      createSession: vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
        commandId: key,
        created: true,
        session: makeSession("sess-new"),
      })),
      submitInput: vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => {
        await inputGate;
        return {
          commandId: key,
          mode: "send",
          accepted: true,
          replayed: false,
          deliveryAttemptId: "del-1",
          deliveryState: "delivered",
        };
      }),
    });
    const app = createAppStores({ api, firstSendStorage: createMemoryStorage() });
    app.ws.status = "connected";
    app.shell.nodes = { "work-mac": makeNode("work-mac") };

    app.firstSend.setNodeId("work-mac");
    app.firstSend.setText("Launch prompt");
    const pending = app.firstSend.submit();

    app.firstSend.setOnHomeView(false);
    app.session.open("work-mac", "sess-other");
    app.composer.setDraftText("work-mac", "sess-new", "Existing session draft");

    finishInput();
    expect(await pending).toEqual({
      kind: "completed",
      target: { nodeId: "work-mac", sessionId: "sess-new" },
      shouldNavigate: false,
      deliveryState: "delivered",
    });
    expect(app.firstSend.lastCompletedSession).toEqual({
      nodeId: "work-mac",
      sessionId: "sess-new",
      deliveryState: "delivered",
    });
    expect(app.composer.getDraft("work-mac", "sess-new").text).toBe(
      "Existing session draft",
    );

    app.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "work-mac",
      nodeEpoch: "e1",
      seq: 1,
      items: [
        {
          id: "sess-new",
          nodeId: "work-mac",
          title: "First",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-12-06T00:00:00Z",
          updatedAt: "2026-12-06T00:00:00Z",
        },
      ],
    });
    app.shell.handleFrame({
      type: "shell.delta",
      nodeId: "work-mac",
      nodeEpoch: "e1",
      seq: 2,
      upserts: [],
      removedIds: ["sess-new"],
    });
    expect(app.firstSend.lastCompletedSession).toBeNull();
    app.destroy();
  });

  it("cancels late known-projects responses on node switch, preserves isolation, and reloads cleanly on return", async () => {
    let finishFirstA!: (paths: string[]) => void;
    let aCalls = 0;
    const listKnownProjects = vi.fn<ZavodApi["listKnownProjects"]>((nodeId) => {
      if (nodeId === "node-a") {
        aCalls += 1;
        if (aCalls === 1) {
          return new Promise((r) => {
            finishFirstA = (paths) => r({ paths });
          });
        }
        return Promise.resolve({ paths: ["/a/fresh", "/a "] });
      }
      return Promise.resolve({ paths: ["/b/repo"] });
    });
    const { store } = createStore({
      api: { listKnownProjects },
      nodes: { "node-a": makeNode("node-a"), "node-b": makeNode("node-b") },
    });

    store.setNodeId("node-a");
    store.setProjectPaths(["/a/repo"]);
    const reqA = store.loadKnownProjects("node-a");
    expect(store.knownProjectsLoading["node-a"]).toBe(true);

    store.setNodeId("node-b");
    expect(store.knownProjectsLoading["node-a"]).toBe(false);
    expect(store.draft.projectPaths).toEqual([]);
    await store.loadKnownProjects("node-b");

    finishFirstA(["/a/late"]);
    await expect(reqA).resolves.toBeNull();
    expect(store.knownProjectsByNode["node-a"]).toBeUndefined();
    expect(store.knownProjectsLoading["node-a"]).toBe(false);
    expect(store.knownProjectsByNode["node-b"]).toEqual(["/b/repo"]);
    expect(store.draft.nodeId).toBe("node-b");
    expect(store.draft.projectPaths).toEqual([]);

    // Returning to node-a must not be stuck loading and loads fresh verbatim paths
    store.setNodeId("node-a");
    expect(store.knownProjectsLoading["node-a"]).toBe(false);
    await expect(store.loadKnownProjects("node-a")).resolves.toEqual([
      "/a/fresh",
      "/a ",
    ]);
    expect(store.knownProjectsByNode["node-a"]).toEqual(["/a/fresh", "/a "]);
    expect(store.knownProjectsLoading["node-a"]).toBe(false);
  });

  it("preserves trailing-space known project paths verbatim all the way to createSession API", async () => {
    const listKnownProjects = vi
      .fn<ZavodApi["listKnownProjects"]>()
      .mockResolvedValue({ paths: ["/a", "/a "] });
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key, body) => ({
      commandId: key,
      created: true,
      session: makeSession(body.projectPaths?.[0] === "/a " ? "sess-space" : "sess-wrong"),
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => ({
      commandId: key,
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    }));

    const { store } = createStore({
      api: { listKnownProjects, createSession, submitInput },
    });
    store.setNodeId("work-mac");
    const known = await store.loadKnownProjects("work-mac");
    expect(known).toEqual(["/a", "/a "]);

    store.setProjectPaths(["/a "]);
    store.setText("Inspect trailing space project");
    const res = await store.submit();
    expect(res.kind).toBe("completed");
    expect(createSession).toHaveBeenCalledWith(
      "work-mac",
      expect.any(String),
      expect.objectContaining({ projectPaths: ["/a "] }),
    );
  });
});

describe("FirstSendStore: write uncertainty, tampering re-check, and delivery states", () => {
  it("never clears form or drops key on 500, 404, mismatched response, or late rejection after uncertainty", async () => {
    const createSession = vi
      .fn<ZavodApi["createSession"]>()
      .mockRejectedValueOnce(new ApiError(500, "internal_error", "boom /var/private"))
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "late rejection"))
      .mockResolvedValueOnce({
        commandId: "wrong-id",
        created: true,
        session: makeSession("sess-1"),
      })
      .mockResolvedValueOnce({
        commandId: "id-1",
        created: true,
        session: makeSession("sess-1"),
      });
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce({
        commandId: "id-2",
        mode: "send",
        accepted: false,
        replayed: false,
      })
      .mockRejectedValueOnce(new ApiError(404, "not_found", "proxy miss"))
      .mockResolvedValueOnce({
        commandId: "id-2",
        mode: "send",
        accepted: true,
        replayed: true,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered",
      });

    const { store } = createStore({ api: { createSession, submitInput } });
    store.setNodeId("work-mac");
    store.setText("Important prompt");

    // 500 on create keeps attempt and key.
    await store.submit();
    expect(store.attempt?.createCommandId).toBe("id-1");
    expect(store.attempt?.createUncertain).toBe(true);
    expect(store.attempt?.issue?.message).not.toContain("/var/private");

    // Late 400 after prior uncertainty STILL keeps key.
    await store.continueAttempt();
    expect(store.attempt?.createCommandId).toBe("id-1");

    // Mismatched commandId in 200 response stays uncertain and keeps key.
    await store.continueAttempt();
    expect(store.attempt?.sessionId).toBeNull();
    expect(store.attempt?.createCommandId).toBe("id-1");

    // Create succeeds, then submitInput returns accepted: false -> stays uncertain with same key.
    await store.continueAttempt();
    expect(store.attempt?.sessionId).toBe("sess-1");
    expect(store.attempt?.input.kind).toBe("uncertain");
    const inputKey =
      store.attempt?.input.kind === "uncertain" ? store.attempt.input.commandId : null;
    expect(inputKey).toBe("id-2");

    // 404 on write keeps same input key and text.
    await store.continueAttempt();
    expect(store.attempt?.input.kind).toBe("uncertain");
    expect(store.draft.text).toBe("Important prompt");

    // Final retry with exact same key succeeds.
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(submitInput).toHaveBeenLastCalledWith("work-mac", "sess-1", "id-2", {
      mode: "send",
      text: "Important prompt",
    });
  });

  it("re-verifies previously accepted files on reconcile after tampering and allows recovery on the same session", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-1"),
    }));
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockResolvedValueOnce(makeRef("id-1", "good.txt"))
      .mockResolvedValueOnce(makeRef("id-4", "fresh.txt"));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce({
        commandId: "id-3",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-1",
        deliveryState: "not_sent",
      })
      .mockResolvedValueOnce({
        commandId: "id-5",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-2",
        deliveryState: "delivered",
      });
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValueOnce({
      sessionId: "sess-1",
      deliveryAttemptId: "att-1",
      deliveryState: "not_sent",
    });
    const getSessionUpload = vi
      .fn<ZavodApi["getSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "tampered /var/zavod/x"));

    const { store } = createStore({
      api: {
        createSession,
        putSessionUpload,
        submitInput,
        getInputReceipt,
        getSessionUpload,
      },
    });
    store.setNodeId("work-mac");
    store.setText("Check tampered file");
    store.addFiles([new File(["ok"], "good.txt", { type: "text/plain" })]);

    const r1 = await store.submit();
    expect(r1).toMatchObject({ kind: "accepted_not_delivered", deliveryState: "not_sent" });
    expect(store.files[0].status).toBe("accepted");

    // Reconcile re-reads even the previously accepted file and catches 403 tampering.
    await store.reconcile();
    expect(getSessionUpload).toHaveBeenCalledWith("work-mac", "sess-1", "id-1");
    expect(store.files[0].status).toBe("integrity_conflict");
    expect(requiresExplicitRemoval(store.files[0])).toBe(true);
    expect(store.files[0].issue?.message).not.toContain("/var/zavod");
    expect(store.removeFile("id-1")).toBe(false);

    expect(store.acknowledgeAndRemoveFile("id-1")).toBe(true);
    store.addFiles([new File(["fresh"], "fresh.txt", { type: "text/plain" })]);
    const done = await store.continueAttempt();
    expect(done.kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
    // New input key on the same session!
    expect(submitInput).toHaveBeenLastCalledWith(
      "work-mac",
      "sess-1",
      "id-5",
      expect.objectContaining({ attachments: [makeRef("id-4", "fresh.txt")] }),
    );
  });

  it("distinguishes not_sent and uncertain deliveryState and allows explicit abandon without deleting session", async () => {
    const deleteSession = vi.fn<ZavodApi["deleteSession"]>();
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-1"),
    }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce({
        commandId: "id-2",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-1",
        deliveryState: "not_sent",
      })
      .mockResolvedValueOnce({
        commandId: "id-3",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-2",
        deliveryState: "uncertain",
      });

    const { store } = createStore({
      api: { createSession, submitInput, deleteSession },
    });
    store.setNodeId("work-mac");
    store.setText("First try");

    const r1 = await store.submit();
    expect(r1).toEqual({
      kind: "accepted_not_delivered",
      target: { nodeId: "work-mac", sessionId: "sess-1" },
      deliveryState: "not_sent",
      deliveryAttemptId: "att-1",
    });
    expect(store.isTextLocked).toBe(false);

    store.setText("Second try");
    const r2 = await store.continueAttempt();
    expect(r2).toEqual({
      kind: "accepted_not_delivered",
      target: { nodeId: "work-mac", sessionId: "sess-1" },
      deliveryState: "uncertain",
      deliveryAttemptId: "att-2",
    });
    expect(store.draft.text).toBe("Second try");
    expect((await store.continueAttempt()).kind).toBe("needs_action");

    expect(store.abandonAttempt()).toBe(true);
    expect(deleteSession).not.toHaveBeenCalled();
    expect(store.attempt).toBeNull();
    expect(store.draft.text).toBe("Second try");
  });
});

describe("FirstSendStore: reload recovery, legacy nodes, and late-result fencing", () => {
  it("checks furthest reached step first on reconcile so confirmed delivered input does not depend on upload copies", async () => {
    const storage = createMemoryStorage();
    storage.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "c-1",
        sessionId: "sess-9",
        uploads: [{ attachmentId: "up-1", state: "accepted" }],
        inputCommandId: "in-1",
        inputAccepted: false,
      }),
    );

    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValueOnce({
      sessionId: "sess-9",
      deliveryAttemptId: "del-9",
      deliveryState: "delivered",
    });
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>();

    const { store } = createStore({
      api: { getInputReceipt, getSessionUpload },
      storage,
    });
    // Unverified storage must not become draft.nodeId default target.
    expect(store.draft.nodeId).toBeNull();
    expect(store.files[0].status).toBe("accepted");

    const res = await store.reconcile();
    expect(res).toEqual({
      kind: "completed",
      target: { nodeId: "work-mac", sessionId: "sess-9" },
      shouldNavigate: true,
      deliveryState: "delivered",
    });
    expect(getInputReceipt).toHaveBeenCalledTimes(1);
    expect(getSessionUpload).not.toHaveBeenCalled();
  });

  it("blocks replaying lost input with empty/partial attachments and preserves key on 409", async () => {
    const storage = createMemoryStorage();
    storage.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "c-1",
        sessionId: "sess-9",
        uploads: [{ attachmentId: "up-1", state: "accepted" }],
        inputCommandId: "in-1",
        inputAccepted: false,
      }),
    );

    const getInputReceipt = vi
      .fn<ZavodApi["getInputReceipt"]>()
      .mockRejectedValueOnce(new ApiError(404, "not_found", "not yet"))
      .mockResolvedValueOnce({
        sessionId: "sess-9",
        deliveryAttemptId: "del-9",
        deliveryState: "dispatching",
      });
    const getSessionUpload = vi
      .fn<ZavodApi["getSessionUpload"]>()
      .mockResolvedValueOnce(makeRef("up-1", "report.txt"));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "body hash mismatch"));

    const { store } = createStore({
      api: { getInputReceipt, getSessionUpload, submitInput },
      storage,
    });

    // Before reconciling uploads, replay MUST refuse to send empty attachments under old key.
    store.setText("Re-entered");
    const blocked = await store.replayLostInputWithSameKey();
    expect(blocked.kind).toBe("needs_action");
    expect(submitInput).not.toHaveBeenCalled();

    // Reconcile gets 404 for input, reconciles up-1 ref, and preserves input key.
    await store.reconcile();
    expect(store.attempt?.issue?.notFoundOnReconcile).toBe(true);
    expect(store.files[0].ref?.id).toBe("up-1");

    // Manual replay sends full attachments under exact same key; 409 keeps key.
    const replay = await store.replayLostInputWithSameKey();
    expect(replay.kind).toBe("needs_action");
    expect(submitInput).toHaveBeenCalledWith("work-mac", "sess-9", "in-1", {
      mode: "send",
      text: "Re-entered",
      attachments: [makeRef("up-1", "report.txt")],
    });

    const confirmed = await store.reconcile();
    expect(confirmed).toEqual({
      kind: "accepted_not_delivered",
      target: { nodeId: "work-mac", sessionId: "sess-9" },
      deliveryState: "dispatching",
      deliveryAttemptId: "del-9",
    });
  });

  it("uses legacy POST on unsupported nodes, never switches protocol on reconnect, and allows explicit exit", async () => {
    const nodes: Record<string, NodeInfo> = {
      "legacy-node": makeNode("legacy-node", { supportsFirstSendRecovery: undefined }),
    };
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-old"),
    }));
    const uploadSessionFile = vi
      .fn<ZavodApi["uploadSessionFile"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "lost"));
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>();
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => ({
      commandId: key,
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    }));

    const { store } = createStore({
      api: {
        createSession,
        uploadSessionFile,
        putSessionUpload,
        getSessionUpload,
        submitInput,
      },
      nodes,
    });

    store.setNodeId("legacy-node");
    expect(store.legacyNodeLimitationNotice).toBeTruthy();
    store.setText("Legacy task");
    store.addFiles([new File(["data"], "a.txt", { type: "text/plain" })]);

    expect((await store.submit()).kind).toBe("needs_action");
    expect(uploadSessionFile).toHaveBeenCalledTimes(1);
    expect(putSessionUpload).not.toHaveBeenCalled();
    expect(store.files[0].status).toBe("legacy_uncertain");

    // Reconnect advertising support does NOT switch active attempt protocol.
    nodes["legacy-node"] = makeNode("legacy-node", { supportsFirstSendRecovery: true });
    expect(store.targetNodeSupportsRecovery).toBe(false);
    expect((await store.reconcile()).kind).toBe("needs_action");
    expect(getSessionUpload).not.toHaveBeenCalled();

    // Explicit acknowledgement lets user continue on the same session without recreating.
    expect(store.acknowledgeAndRemoveFile(store.files[0].attachmentId)).toBe(true);
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
  });

  it("ignores late async results after manual abandon or in-flight session deletion without resurrecting attempt or overwriting text", async () => {
    let finishInput!: () => void;
    const inputGate = new Promise<void>((r) => {
      finishInput = r;
    });
    const storage = createMemoryStorage();
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-1"),
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => {
      await inputGate;
      return {
        commandId: key,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered",
      };
    });

    const { store } = createStore({
      api: { createSession, submitInput },
      storage,
    });
    store.setNodeId("work-mac");
    store.setText("Original task");
    const inflight = store.submit();
    await Promise.resolve();
    await Promise.resolve();

    // Session deleted while submitInput is in-flight.
    store.clearSessions("work-mac", ["sess-1"]);
    expect(store.attempt).toBeNull();
    expect(store.draft.text).toBe("Original task");
    store.setText("New draft after delete");

    finishInput();
    expect(await inflight).toEqual({ kind: "aborted" });
    expect(store.attempt).toBeNull();
    expect(store.lastCompletedSession).toBeNull();
    expect(store.draft.text).toBe("New draft after delete");
    expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
  });

  it("blocks acknowledgeAndRemoveFile while input is frozen and blocks abandon while busy", async () => {
    const storage = createMemoryStorage();
    storage.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "c-1",
        sessionId: "sess-9",
        uploads: [{ attachmentId: "up-1", state: "uncertain" }],
        inputCommandId: "in-1",
        inputAccepted: false,
      }),
    );

    let finishReconcile!: () => void;
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>(
      () =>
        new Promise((resolve) => {
          finishReconcile = () =>
            resolve({
              sessionId: "sess-9",
              deliveryAttemptId: "del-9",
              deliveryState: "dispatching",
            });
        }),
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>();

    const { store } = createStore({
      api: { getInputReceipt, submitInput },
      storage,
    });

    expect(store.isInputFrozen).toBe(true);
    expect(store.acknowledgeAndRemoveFile("up-1")).toBe(false);
    expect(store.files[0].status).toBe("uncertain");

    store.setText("Should not replay without up-1");
    expect((await store.replayLostInputWithSameKey()).kind).toBe("needs_action");
    expect(submitInput).not.toHaveBeenCalled();

    const pendingReconcile = store.reconcile();
    expect(store.busy).toBe(true);
    expect(store.abandonAttempt()).toBe(false);
    finishReconcile();
    await pendingReconcile;
    expect(store.attempt?.input.kind).toBe("accepted");
  });

  it("preserves newly typed text after reload when reconcile confirms original message (both 404 and 409 paths)", async () => {
    for (const triggerConflict of [false, true]) {
      const storage = createMemoryStorage();
      storage.setItem(
        FIRST_SEND_RECOVERY_STORAGE_KEY,
        JSON.stringify({
          version: 1,
          nodeId: "work-mac",
          supportsRecovery: true,
          createCommandId: "c-1",
          sessionId: "sess-9",
          uploads: [],
          inputCommandId: "in-1",
          inputAccepted: false,
        }),
      );

      const getInputReceipt = vi
        .fn<ZavodApi["getInputReceipt"]>()
        .mockRejectedValueOnce(new ApiError(404, "not_found", "not yet"))
        .mockResolvedValueOnce({
          sessionId: "sess-9",
          deliveryAttemptId: "del-9",
          deliveryState: "delivered",
        });
      const submitInput = vi
        .fn<ZavodApi["submitInput"]>()
        .mockRejectedValueOnce(new ApiError(409, "conflict", "different body"));

      const { store } = createStore({
        api: { getInputReceipt, submitInput },
        storage,
      });

      await store.reconcile();
      expect(store.isTextLocked).toBe(false);
      store.setText("Different local text");

      if (triggerConflict) {
        const conflictRes = await store.replayLostInputWithSameKey();
        expect(conflictRes.kind).toBe("needs_action");
        expect(store.isTextLocked).toBe(false);
        expect(store.draft.text).toBe("Different local text");
      }

      const confirmed = await store.reconcile();
      expect(confirmed).toEqual({
        kind: "completed",
        target: { nodeId: "work-mac", sessionId: "sess-9" },
        shouldNavigate: false,
        deliveryState: "delivered",
      });
      expect(store.attempt).toBeNull();
      expect(store.draft.text).toBe("Different local text");
      expect(store.lastCompletedSession).toEqual({
        nodeId: "work-mac",
        sessionId: "sess-9",
        deliveryState: "delivered",
        preservedLocalDraft: true,
      });
      expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
    }
  });

  it("keeps recovery attempt when shell list hides row, treats PUT 403 as integrity conflict with explicit replacement, and never claims unverified uploads are confirmed", async () => {
    const storage = createMemoryStorage();
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-1"),
    }));
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "public copy tampered"))
      .mockResolvedValueOnce(makeRef("id-3", "replacement.txt"));
    const getSessionUpload = vi
      .fn<ZavodApi["getSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(404, "not_found", "missing"));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => ({
      commandId: key,
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    }));

    const app = createAppStores({
      api: makeMockApi({ createSession, putSessionUpload, getSessionUpload, submitInput }),
      firstSendStorage: storage,
    });
    app.ws.status = "connected";
    app.shell.nodes = { "work-mac": makeNode("work-mac") };

    app.firstSend.setNodeId("work-mac");
    app.firstSend.setText("Check upload recovery");
    app.firstSend.addFiles([new File(["v1"], "orig.txt", { type: "text/plain" })]);

    expect((await app.firstSend.submit()).kind).toBe("needs_action");
    expect(app.firstSend.files[0].status).toBe("integrity_conflict");

    // Hiding the session row from the shell list must NOT drop active recovery.
    app.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "work-mac",
      nodeEpoch: "e1",
      seq: 1,
      items: [
        {
          id: "sess-1",
          nodeId: "work-mac",
          title: "First",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-12-06T00:00:00Z",
          updatedAt: "2026-12-06T00:00:00Z",
        },
      ],
    });
    app.shell.handleFrame({
      type: "shell.delta",
      nodeId: "work-mac",
      nodeEpoch: "e1",
      seq: 2,
      upserts: [],
      removedIds: ["sess-1"],
    });
    expect(app.firstSend.attempt?.sessionId).toBe("sess-1");
    expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).not.toBeNull();

    // Reconcile when upload returns 404 must not claim uploads are confirmed.
    const rec = await app.firstSend.reconcile();
    expect(rec.kind).toBe("needs_action");
    if (rec.kind === "needs_action") {
      expect(rec.reason).not.toMatch(/подтверждены/i);
    }

    // Explicit replacement assigns a fresh attachmentId and completes on the same session.
    const oldId = app.firstSend.files[0].attachmentId;
    expect(
      app.firstSend.replaceFile(
        oldId,
        new File(["v2"], "replacement.txt", { type: "text/plain" }),
      ),
    ).toBe(true);
    expect(app.firstSend.files[0].attachmentId).not.toBe(oldId);
    putSessionUpload.mockReset();
    putSessionUpload.mockResolvedValueOnce(
      makeRef(app.firstSend.files[0].attachmentId, "replacement.txt"),
    );

    expect((await app.firstSend.continueAttempt()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
    app.destroy();
  });
});
