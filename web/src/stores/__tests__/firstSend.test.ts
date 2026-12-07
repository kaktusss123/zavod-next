import { describe, expect, it, vi } from "vitest";
import type { AttachmentRef, Capabilities, NodeInfo, Session } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { readConflictReason } from "../../lib/firstSendRecovery.js";
import {
  FIRST_SEND_RECOVERY_STORAGE_KEY,
  type FirstSendRecoveryRecord,
  type KeyValueStorage,
} from "../../lib/firstSendRecoveryStorage.js";
import { requiresExplicitRemoval } from "../../lib/firstSendState.js";
import { createAppStores, type AppStores } from "../app.svelte.js";
import { FirstSendStore } from "../firstSend.svelte.js";

type SubmitInputResult = Awaited<ReturnType<ZavodApi["submitInput"]>>;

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

function deferred<T = void>(): { promise: Promise<T>; resolve: (value: T) => void } {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function makeCap(overrides: Partial<Capabilities> = {}): Capabilities {
  return {
    harness: "codex",
    supportsSteer: true,
    supportsThinking: true,
    supportsNativeResume: true,
    supportsSubagents: true,
    dialogAnswerMode: "protocol_acked",
    models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] }],
    permissionModes: ["workspace-write", "full-access"],
    permissionModeKinds: {
      "workspace-write": "workspace_on_request",
      "full-access": "unrestricted",
    },
    ...overrides,
  };
}

function makeNode(
  nodeId: string,
  overrides: Partial<NodeInfo> = {},
  capOverrides?: Partial<Capabilities>,
): NodeInfo {
  return {
    nodeId,
    name: nodeId,
    role: "local",
    state: "online",
    supportsFirstSendRecovery: true,
    capabilities: [makeCap(capOverrides)],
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

function makeFile(content: string, name: string): File {
  return new File([content], name, { type: "text/plain" });
}

function inputAck(
  commandId: string,
  overrides: Partial<SubmitInputResult> = {},
): SubmitInputResult {
  return {
    commandId,
    mode: "send",
    accepted: true,
    replayed: false,
    deliveryAttemptId: "del-1",
    deliveryState: "delivered",
    ...overrides,
  };
}

function mockCreateSession(sessionId = "sess-1") {
  return vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
    commandId: key,
    created: true,
    session: makeSession(sessionId),
  }));
}

function mockSubmitInput(overrides: Partial<SubmitInputResult> = {}) {
  return vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => inputAck(key, overrides));
}

function mockPutUpload() {
  return vi.fn<ZavodApi["putSessionUpload"]>(async (_n, _s, id, file) =>
    makeRef(id, file.name),
  );
}

function seedRecoveryStorage(overrides: Partial<FirstSendRecoveryRecord> = {}) {
  const storage = createMemoryStorage();
  const record: FirstSendRecoveryRecord = {
    version: 1,
    nodeId: "work-mac",
    supportsRecovery: true,
    createCommandId: "c-1",
    sessionId: "sess-9",
    uploads: [],
    inputCommandId: "in-1",
    inputAccepted: false,
    ...overrides,
  };
  storage.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, JSON.stringify(record));
  return storage;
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
    steerSession: unexpected,
    updateQueuedMessageVersion: unexpected,
    deleteQueuedMessageVersion: unexpected,
    resumeQueueGuarded: unexpected,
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

function removeSessionFromShell(app: AppStores, nodeId: string, sessionId: string): void {
  app.shell.handleFrame({
    type: "shell.snapshot",
    nodeId,
    nodeEpoch: "e1",
    seq: 1,
    items: [
      {
        id: sessionId,
        nodeId,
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
    nodeId,
    nodeEpoch: "e1",
    seq: 2,
    upserts: [],
    removedIds: [sessionId],
  });
}

describe("FirstSendStore: happy path, guards, node switch, and storage gate", () => {
  it("runs create -> sequential uploads -> direct send once, guards double click, and persists keys before calls", async () => {
    const order: string[] = [];
    const createGate = deferred();
    const storage = createMemoryStorage();

    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key, body) => {
      order.push(`create:${key}:${body.harness}`);
      expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain(key);
      await createGate.promise;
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
      return inputAck(key);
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
    store.addFiles([makeFile("aaaa", "a.txt"), makeFile("bbbb", "b.txt")]);

    const first = store.submit();
    expect(await store.submit()).toEqual({ kind: "busy" });
    store.setText("Should not overwrite");
    expect(store.draft.text).toBe("Secret prompt");

    createGate.resolve();
    expect(await first).toEqual({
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
    expect(store.draft).toMatchObject({
      text: "",
      nodeId: "work-mac",
      projectPaths: [],
      title: "",
    });
    expect(store.files).toEqual([]);
    expect(store.attempt).toBeNull();
    expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
    expect(storage.data.size).toBe(0);
  });

  it("preserves last selected nodeId on clean reset without elevated params and requires file confirmation if attached before initial node selection", async () => {
    const storage = createMemoryStorage();
    const nodes = {
      "node-remote": makeNode(
        "node-remote",
        { name: "Build VM", role: "node" },
        {
          permissionModes: ["on-request", "never"],
          permissionModeKinds: {
            "on-request": "workspace_on_request",
            never: "unrestricted",
          },
        },
      ),
    };
    const { store } = createStore({
      api: {
        createSession: mockCreateSession("sess-remote"),
        putSessionUpload: mockPutUpload(),
        submitInput: mockSubmitInput(),
      },
      nodes,
      storage,
    });

    // Attaching a file before any node is confirmed must require confirmation once assigned.
    store.addFiles([makeFile("abc", "early.txt")]);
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
    expect(store.draft).toMatchObject({
      nodeId: "node-remote",
      text: "",
      title: "",
      projectPaths: [],
      permissionMode: "on-request",
    });
    expect(store.files).toEqual([]);
  });

  it("blocks silent send when storage write fails and allows explicit continuation with warning", async () => {
    const createSession = mockCreateSession();
    const { store } = createStore({
      api: { createSession, submitInput: mockSubmitInput() },
      storage: null,
    });
    expect(store.storageAvailable).toBe(false);
    expect(store.storageWarning).toMatch(/памяти вкладки/i);

    store.setNodeId("work-mac");
    store.setText("Run task");
    expect(await store.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(createSession).not.toHaveBeenCalled();

    store.acknowledgeStorageUnavailable();
    expect((await store.submit()).kind).toBe("completed");
    expect(store.storageWarning).toBeTruthy();
    expect(createSession).toHaveBeenCalledTimes(1);
  });

  it("switches nodes safely: preserves text, clears projects, requires file confirmation, and never escalates access", async () => {
    const nodes = {
      "node-a": makeNode("node-a"),
      "node-b": makeNode(
        "node-b",
        {},
        {
          supportsThinking: false,
          supportsSubagents: false,
          models: [{ id: "gpt-5.4", displayName: "GPT-5.4" }],
          permissionModes: ["full-access"],
        },
      ),
    };
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key, body) => {
      expect(body.permissionMode).toBe("full-access");
      expect(body.thinkingLevel).toBeUndefined();
      return { commandId: key, created: true, session: makeSession("sess-b") };
    });

    const { store } = createStore({
      api: { createSession, putSessionUpload: mockPutUpload(), submitInput: mockSubmitInput() },
      nodes,
    });
    store.setNodeId("node-a");
    store.setProjectPaths(["/a/repo"]);
    store.setText("Keep my prompt");
    store.addFiles([makeFile("data", "doc.txt")]);

    store.setNodeId("node-b");
    expect(store.draft).toMatchObject({
      text: "Keep my prompt",
      projectPaths: [],
      permissionMode: null,
      thinkingLevel: null,
    });
    expect(store.files[0].status).toBe("needs_node_confirmation");

    expect((await store.submit()).kind).toBe("invalid");
    expect(createSession).not.toHaveBeenCalled();

    // Even after confirming file, elevated-only node requires explicit access selection
    expect(store.confirmFileForCurrentNode(store.files[0].attachmentId)).toBe(true);
    expect((await store.submit()).kind).toBe("invalid");
    expect(createSession).not.toHaveBeenCalled();

    store.setPermissionMode("full-access");
    expect((await store.submit()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
  });

  it.each([
    {
      reason: "disconnected",
      apply: (ctx: { connected: boolean; nodes: Record<string, NodeInfo> }) => {
        ctx.connected = false;
      },
    },
    {
      reason: "node offline",
      apply: (ctx: { connected: boolean; nodes: Record<string, NodeInfo> }) => {
        ctx.nodes["work-mac"] = makeNode("work-mac", { state: "offline" });
      },
    },
    {
      reason: "selected capability disappeared",
      apply: (ctx: { connected: boolean; nodes: Record<string, NodeInfo> }) => {
        // Draft still references disappeared model "gpt-5.4".
        ctx.nodes["work-mac"] = makeNode(
          "work-mac",
          {},
          {
            models: [{ id: "other-model", displayName: "Other" }],
            permissionModes: ["workspace-write"],
          },
        );
      },
    },
  ])("blocks submit when $reason", async ({ apply }) => {
    const ctx = {
      connected: true,
      nodes: { "work-mac": makeNode("work-mac") } as Record<string, NodeInfo>,
    };
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const { store } = createStore({
      api: { createSession },
      nodes: ctx.nodes,
      isConnected: () => ctx.connected,
    });

    store.setNodeId("work-mac");
    store.setText("Hello");
    apply(ctx);

    expect((await store.submit()).kind).toBe("invalid");
    expect(createSession).not.toHaveBeenCalled();
  });

  it("does not force navigation on late success after leaving home view and preserves ordinary session drafts", async () => {
    const inputGate = deferred();
    const api = makeMockApi({
      createSession: mockCreateSession("sess-new"),
      submitInput: vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => {
        await inputGate.promise;
        return inputAck(key);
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

    inputGate.resolve();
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
    expect(app.composer.getDraft("work-mac", "sess-new").text).toBe("Existing session draft");

    removeSessionFromShell(app, "work-mac", "sess-new");
    expect(app.firstSend.lastCompletedSession).toBeNull();
    app.destroy();
  });

  it("cancels late known-projects responses on node switch, preserves isolation and cached paths on error, and reloads cleanly on return", async () => {
    const firstA = deferred<string[]>();
    let aCalls = 0;
    const listKnownProjects = vi.fn<ZavodApi["listKnownProjects"]>((nodeId) => {
      if (nodeId === "node-a") {
        aCalls += 1;
        if (aCalls === 1) return firstA.promise.then((paths) => ({ paths }));
        if (aCalls === 2) return Promise.resolve({ paths: ["/a/fresh", "/a "] });
        return Promise.reject(new ApiError(503, "node_offline", "Node offline"));
      }
      return Promise.resolve({ paths: ["/b/repo"] });
    });
    const { store } = createStore({
      api: { listKnownProjects },
      nodes: { "node-a": makeNode("node-a"), "node-b": makeNode("node-b") },
    });

    store.setNodeId("node-a");
    store.setProjectPaths(["/a/repo"]);
    const reqA = store.knownProjects.load("node-a");
    expect(store.knownProjects.get("node-a").loading).toBe(true);

    store.setNodeId("node-b");
    expect(store.knownProjects.get("node-a").loading).toBe(false);
    expect(store.draft.projectPaths).toEqual([]);
    await store.knownProjects.load("node-b");

    firstA.resolve(["/a/late"]);
    await expect(reqA).resolves.toBeNull();
    expect(store.knownProjects.get("node-a").paths).toEqual([]);
    expect(store.knownProjects.get("node-a").loading).toBe(false);
    expect(store.knownProjects.get("node-b").paths).toEqual(["/b/repo"]);
    expect(store.draft.nodeId).toBe("node-b");
    expect(store.draft.projectPaths).toEqual([]);

    // Returning to node-a must not be stuck loading and loads fresh verbatim paths
    store.setNodeId("node-a");
    expect(store.knownProjects.get("node-a").loading).toBe(false);
    await expect(store.knownProjects.load("node-a")).resolves.toEqual(["/a/fresh", "/a "]);
    expect(store.knownProjects.get("node-a")).toEqual({
      paths: ["/a/fresh", "/a "],
      loading: false,
      error: null,
    });

    // Transient error preserves last successful paths while surfacing error
    await expect(store.knownProjects.load("node-a")).resolves.toBeNull();
    expect(store.knownProjects.get("node-a").paths).toEqual(["/a/fresh", "/a "]);
    expect(store.knownProjects.get("node-a").loading).toBe(false);
    expect(store.knownProjects.get("node-a").error).toBeTruthy();
  });

  it("ignores stale same-node known-projects responses across newer load, cancel, and destroy", async () => {
    let rejectReq1!: (err: Error) => void;
    const req2 = deferred<string[]>();
    const req3 = deferred<string[]>();
    const req4 = deferred<string[]>();
    const req5 = deferred<string[]>();
    const listKnownProjects = vi
      .fn<ZavodApi["listKnownProjects"]>()
      .mockImplementationOnce(() => new Promise((_res, rej) => { rejectReq1 = rej; }))
      .mockImplementationOnce(() => req2.promise.then((paths) => ({ paths })))
      .mockImplementationOnce(() => req3.promise.then((paths) => ({ paths })))
      .mockImplementationOnce(() => req4.promise.then((paths) => ({ paths })))
      .mockImplementationOnce(() => req5.promise.then((paths) => ({ paths })));
    const { store } = createStore({ api: { listKnownProjects } });

    // Newer same-node load supersedes earlier in-flight load (late error ignored)
    const p1 = store.knownProjects.load("work-mac");
    const p2 = store.knownProjects.load("work-mac");
    req2.resolve(["/fresh"]);
    await expect(p2).resolves.toEqual(["/fresh"]);
    rejectReq1(new ApiError(503, "node_offline", "Stale failure"));
    await expect(p1).resolves.toBeNull();
    expect(store.knownProjects.get("work-mac")).toEqual({
      paths: ["/fresh"],
      loading: false,
      error: null,
    });

    // Cancel + new load on same node: late resolution of cancelled load must not overwrite or clear loading
    const p3 = store.knownProjects.load("work-mac");
    store.knownProjects.cancel("work-mac");
    const p4 = store.knownProjects.load("work-mac");
    req3.resolve(["/cancelled-stale"]);
    await expect(p3).resolves.toBeNull();
    expect(store.knownProjects.get("work-mac")).toEqual({
      paths: ["/fresh"],
      loading: true,
      error: null,
    });
    req4.resolve(["/after-cancel"]);
    await expect(p4).resolves.toEqual(["/after-cancel"]);
    expect(store.knownProjects.get("work-mac").paths).toEqual(["/after-cancel"]);

    // Destroy clears entries and invalidates in-flight load
    const p5 = store.knownProjects.load("work-mac");
    store.destroy();
    req5.resolve(["/after-destroy"]);
    await expect(p5).resolves.toBeNull();
    expect(store.knownProjects.get("work-mac")).toEqual({
      paths: [],
      loading: false,
      error: null,
    });
  });

  it("preserves trailing-space known project paths verbatim all the way to createSession API", async () => {
    const listKnownProjects = vi
      .fn<ZavodApi["listKnownProjects"]>()
      .mockResolvedValue({ paths: ["/a", "/a "] });
    const createSession = mockCreateSession("sess-space");
    const { store } = createStore({
      api: { listKnownProjects, createSession, submitInput: mockSubmitInput() },
    });

    store.setNodeId("work-mac");
    expect(await store.knownProjects.load("work-mac")).toEqual(["/a", "/a "]);

    store.setProjectPaths(["/a "]);
    store.setText("Inspect trailing space project");
    expect((await store.submit()).kind).toBe("completed");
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
      .mockResolvedValueOnce(inputAck("id-2", { replayed: true }));

    const { store } = createStore({ api: { createSession, submitInput } });
    store.setNodeId("work-mac");
    store.setText("Important prompt");

    // 500 on create keeps attempt and key, sanitizing error details.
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
    expect(store.attempt?.input).toMatchObject({ kind: "uncertain", commandId: "id-2" });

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
    const createSession = mockCreateSession();
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockResolvedValueOnce(makeRef("id-1", "good.txt"))
      .mockResolvedValueOnce(makeRef("id-4", "fresh.txt"));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce(
        inputAck("id-3", { deliveryAttemptId: "att-1", deliveryState: "not_sent" }),
      )
      .mockResolvedValueOnce(inputAck("id-5", { deliveryAttemptId: "att-2" }));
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
    store.addFiles([makeFile("ok", "good.txt")]);

    expect(await store.submit()).toMatchObject({
      kind: "accepted_not_delivered",
      deliveryState: "not_sent",
    });
    expect(store.files[0].status).toBe("accepted");

    // Reconcile re-reads even the previously accepted file and catches 403 tampering.
    await store.reconcile();
    expect(getSessionUpload).toHaveBeenCalledWith("work-mac", "sess-1", "id-1");
    expect(store.files[0].status).toBe("integrity_conflict");
    expect(requiresExplicitRemoval(store.files[0])).toBe(true);
    expect(store.files[0].issue?.message).not.toContain("/var/zavod");
    expect(store.removeFile("id-1")).toBe(false);

    expect(store.acknowledgeAndRemoveFile("id-1")).toBe(true);
    store.addFiles([makeFile("fresh", "fresh.txt")]);
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(submitInput).toHaveBeenLastCalledWith(
      "work-mac",
      "sess-1",
      "id-5",
      expect.objectContaining({ attachments: [makeRef("id-4", "fresh.txt")] }),
    );
  });

  it("distinguishes not_sent and uncertain deliveryState and allows explicit abandon without deleting session", async () => {
    const deleteSession = vi.fn<ZavodApi["deleteSession"]>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce(
        inputAck("id-2", { deliveryAttemptId: "att-1", deliveryState: "not_sent" }),
      )
      .mockResolvedValueOnce(
        inputAck("id-3", { deliveryAttemptId: "att-2", deliveryState: "uncertain" }),
      );

    const { store } = createStore({
      api: { createSession: mockCreateSession(), submitInput, deleteSession },
    });
    store.setNodeId("work-mac");
    store.setText("First try");

    expect(await store.submit()).toEqual({
      kind: "accepted_not_delivered",
      target: { nodeId: "work-mac", sessionId: "sess-1" },
      deliveryState: "not_sent",
      deliveryAttemptId: "att-1",
    });
    expect(store.isTextLocked).toBe(false);

    store.setText("Second try");
    expect(await store.continueAttempt()).toEqual({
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
    const storage = seedRecoveryStorage({
      uploads: [{ attachmentId: "up-1", state: "accepted" }],
    });
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValueOnce({
      sessionId: "sess-9",
      deliveryAttemptId: "del-9",
      deliveryState: "delivered",
    });
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>();

    const { store } = createStore({ api: { getInputReceipt, getSessionUpload }, storage });
    // Unverified storage must not become draft.nodeId default target.
    expect(store.draft.nodeId).toBeNull();
    expect(store.files[0].status).toBe("accepted");

    expect(await store.reconcile()).toEqual({
      kind: "completed",
      target: { nodeId: "work-mac", sessionId: "sess-9" },
      shouldNavigate: true,
      deliveryState: "delivered",
    });
    expect(getInputReceipt).toHaveBeenCalledTimes(1);
    expect(getSessionUpload).not.toHaveBeenCalled();
  });

  it("blocks replaying lost input with empty/partial attachments and preserves key on 409", async () => {
    const storage = seedRecoveryStorage({
      uploads: [{ attachmentId: "up-1", state: "accepted" }],
    });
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
    expect((await store.replayLostInputWithSameKey()).kind).toBe("needs_action");
    expect(submitInput).not.toHaveBeenCalled();

    // Reconcile gets 404 for input, reconciles up-1 ref, and preserves input key.
    await store.reconcile();
    expect(store.attempt?.issue?.notFoundOnReconcile).toBe(true);
    expect(store.files[0].ref?.id).toBe("up-1");

    // Manual replay sends full attachments under exact same key; 409 keeps key.
    expect((await store.replayLostInputWithSameKey()).kind).toBe("needs_action");
    expect(submitInput).toHaveBeenCalledWith("work-mac", "sess-9", "in-1", {
      mode: "send",
      text: "Re-entered",
      attachments: [makeRef("up-1", "report.txt")],
    });

    expect(await store.reconcile()).toEqual({
      kind: "accepted_not_delivered",
      target: { nodeId: "work-mac", sessionId: "sess-9" },
      deliveryState: "dispatching",
      deliveryAttemptId: "del-9",
    });
  });

  it("uses legacy POST on unsupported nodes, never switches protocol on reconnect, and allows explicit exit", async () => {
    const nodes = {
      "legacy-node": makeNode(
        "legacy-node",
        { supportsFirstSendRecovery: undefined },
        { permissionModeKinds: undefined },
      ),
    };
    const createSession = mockCreateSession("sess-old");
    const uploadSessionFile = vi
      .fn<ZavodApi["uploadSessionFile"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "lost"));
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>();
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>();

    const { store } = createStore({
      api: {
        createSession,
        uploadSessionFile,
        putSessionUpload,
        getSessionUpload,
        submitInput: mockSubmitInput(),
      },
      nodes,
    });

    store.setNodeId("legacy-node");
    expect(store.legacyNodeLimitationNotice).toBeTruthy();
    expect(store.draft.permissionMode).toBeNull();
    store.setPermissionMode("workspace-write");
    store.setText("Legacy task");
    store.addFiles([makeFile("data", "a.txt")]);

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
    const inputGate = deferred();
    const storage = createMemoryStorage();
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => {
      await inputGate.promise;
      return inputAck(key);
    });

    const { store } = createStore({
      api: { createSession: mockCreateSession(), submitInput },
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

    inputGate.resolve();
    expect(await inflight).toEqual({ kind: "aborted" });
    expect(store.attempt).toBeNull();
    expect(store.lastCompletedSession).toBeNull();
    expect(store.draft.text).toBe("New draft after delete");
    expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
  });

  it("blocks acknowledgeAndRemoveFile while input is frozen and blocks abandon while busy", async () => {
    const storage = seedRecoveryStorage({
      uploads: [{ attachmentId: "up-1", state: "uncertain" }],
    });
    const reconcileGate = deferred();
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>(async () => {
      await reconcileGate.promise;
      return {
        sessionId: "sess-9",
        deliveryAttemptId: "del-9",
        deliveryState: "dispatching" as const,
      };
    });
    const submitInput = vi.fn<ZavodApi["submitInput"]>();

    const { store } = createStore({ api: { getInputReceipt, submitInput }, storage });

    expect(store.isInputFrozen).toBe(true);
    expect(store.acknowledgeAndRemoveFile("up-1")).toBe(false);
    expect(store.files[0].status).toBe("uncertain");

    store.setText("Should not replay without up-1");
    expect((await store.replayLostInputWithSameKey()).kind).toBe("needs_action");
    expect(submitInput).not.toHaveBeenCalled();

    const pendingReconcile = store.reconcile();
    expect(store.busy).toBe(true);
    expect(store.abandonAttempt()).toBe(false);
    reconcileGate.resolve();
    await pendingReconcile;
    expect(store.attempt?.input.kind).toBe("accepted");
  });

  it.each([
    { label: "404 path", triggerConflict: false },
    { label: "409 conflict path", triggerConflict: true },
  ])(
    "preserves newly typed text after reload when reconcile confirms original message ($label)",
    async ({ triggerConflict }) => {
      const storage = seedRecoveryStorage();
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

      const { store } = createStore({ api: { getInputReceipt, submitInput }, storage });

      await store.reconcile();
      expect(store.isTextLocked).toBe(false);
      store.setText("Different local text");

      if (triggerConflict) {
        expect((await store.replayLostInputWithSameKey()).kind).toBe("needs_action");
        expect(store.isTextLocked).toBe(false);
        expect(store.draft.text).toBe("Different local text");
      }

      expect(await store.reconcile()).toEqual({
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
    },
  );

  it("keeps recovery attempt when shell list hides row, treats PUT 403 as integrity conflict with explicit replacement, and never claims unverified uploads are confirmed", async () => {
    const storage = createMemoryStorage();
    const createSession = mockCreateSession();
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "public copy tampered"));
    const getSessionUpload = vi
      .fn<ZavodApi["getSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(404, "not_found", "missing"));

    const app = createAppStores({
      api: makeMockApi({
        createSession,
        putSessionUpload,
        getSessionUpload,
        submitInput: mockSubmitInput(),
      }),
      firstSendStorage: storage,
    });
    app.ws.status = "connected";
    app.shell.nodes = { "work-mac": makeNode("work-mac") };

    app.firstSend.setNodeId("work-mac");
    app.firstSend.setText("Check upload recovery");
    app.firstSend.addFiles([makeFile("v1", "orig.txt")]);

    expect((await app.firstSend.submit()).kind).toBe("needs_action");
    expect(app.firstSend.files[0].status).toBe("integrity_conflict");

    // Hiding the session row from the shell list must NOT drop active recovery.
    removeSessionFromShell(app, "work-mac", "sess-1");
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
    expect(app.firstSend.replaceFile(oldId, makeFile("v2", "replacement.txt"))).toBe(true);
    expect(app.firstSend.files[0].attachmentId).not.toBe(oldId);
    putSessionUpload.mockResolvedValueOnce(
      makeRef(app.firstSend.files[0].attachmentId, "replacement.txt"),
    );

    expect((await app.firstSend.continueAttempt()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
    app.destroy();
  });

  it("blocks PUT-to-POST fallback on recovery downgrade, including mid-list", async () => {
    const nodes: Record<string, NodeInfo> = { "work-mac": makeNode("work-mac") };
    const uploadSessionFile = vi.fn<ZavodApi["uploadSessionFile"]>();
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockImplementationOnce(async (_n, _s, id, file) => {
        nodes["work-mac"] = makeNode("work-mac", { supportsFirstSendRecovery: false });
        return makeRef(id, file.name);
      })
      .mockImplementation(async (_n, _s, id, file) => makeRef(id, file.name));

    const { store, storage } = createStore({
      api: {
        createSession: mockCreateSession("sess-1"),
        putSessionUpload,
        uploadSessionFile,
        submitInput: mockSubmitInput(),
      },
      nodes,
    });
    store.setNodeId("work-mac");
    store.setText("Two files");
    store.addFiles([makeFile("1", "one.txt"), makeFile("2", "two.txt")]);

    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.files.map((f) => f.status)).toEqual(["accepted", "pending"]);
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    expect(uploadSessionFile).not.toHaveBeenCalled();

    // Continuing while downgraded (live or after reload) stays blocked without POST.
    const secondId = store.files[1].attachmentId;
    expect(store.targetNodeSupportsRecovery).toBe(false);
    expect((await store.continueAttempt()).kind).toBe("needs_action");
    expect(store.draft.text).toBe("Two files");

    const reloaded = createStore({
      api: { putSessionUpload, uploadSessionFile, submitInput: mockSubmitInput() },
      nodes,
      storage,
    }).store;
    expect((await reloaded.continueAttempt()).kind).toBe("needs_action");
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    expect(uploadSessionFile).not.toHaveBeenCalled();

    // Capability return resumes PUT under the exact same attachmentId.
    nodes["work-mac"] = makeNode("work-mac", { supportsFirstSendRecovery: true });
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(uploadSessionFile).not.toHaveBeenCalled();
    expect(putSessionUpload).toHaveBeenLastCalledWith(
      "work-mac",
      "sess-1",
      secondId,
      expect.any(File),
    );
  });

  it("keeps reattached check across lost 409 and restores GET after confirmed PUT", async () => {
    const storage = seedRecoveryStorage({
      uploads: [{ attachmentId: "up-1", state: "uncertain" }],
      inputCommandId: null,
    });
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>();
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "lost 409"));
    const { store } = createStore({ api: { getSessionUpload, putSessionUpload }, storage });

    store.setText("Keep draft");
    const fileB = makeFile("BBBB", "notes.txt");
    expect(store.reattachFileForRetry("up-1", fileB)).toBe(true);
    const saved = storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)!;
    expect(saved).toContain("reattached_uncertain");
    expect(saved).not.toContain("notes.txt");
    expect(saved).not.toContain("BBBB");

    // Lost 409 response keeps content-check requirement across reload and skips GET.
    expect((await store.continueAttempt()).kind).toBe("needs_action");
    expect(putSessionUpload).toHaveBeenCalledWith("work-mac", "sess-9", "up-1", fileB);
    const reloaded = createStore({ api: { getSessionUpload }, storage }).store;
    expect(reloaded.files[0]).toMatchObject({ status: "uncertain", ref: null, reattached: true });
    expect((await reloaded.reconcile()).kind).toBe("needs_action");
    expect(getSessionUpload).not.toHaveBeenCalled();

    // Persisted integrity_conflict also skips GET after reload.
    const conflictStorage = seedRecoveryStorage({
      uploads: [{ attachmentId: "up-c", state: "integrity_conflict" }],
      inputCommandId: null,
    });
    const conflictStore = createStore({ api: { getSessionUpload }, storage: conflictStorage }).store;
    expect(conflictStore.files[0].status).toBe("integrity_conflict");
    await conflictStore.reconcile();
    expect(getSessionUpload).not.toHaveBeenCalled();

    // Confirmed PUT clears reattached and returns to normal GET recovery.
    const okStorage = seedRecoveryStorage({
      uploads: [{ attachmentId: "up-2", state: "reattached_uncertain" }],
      inputCommandId: null,
    });
    const okGet = vi
      .fn<ZavodApi["getSessionUpload"]>()
      .mockResolvedValueOnce(makeRef("up-2", "ok.txt"));
    const { store: okStore } = createStore({
      api: {
        putSessionUpload: mockPutUpload(),
        submitInput: vi
          .fn<ZavodApi["submitInput"]>()
          .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "lost input")),
        getSessionUpload: okGet,
        getInputReceipt: vi
          .fn<ZavodApi["getInputReceipt"]>()
          .mockRejectedValueOnce(new ApiError(404, "not_found", "missing")),
      },
      storage: okStorage,
    });
    okStore.setText("Send ok");
    expect(okStore.reattachFileForRetry("up-2", makeFile("OK", "ok.txt"))).toBe(true);
    expect((await okStore.continueAttempt()).kind).toBe("needs_action");
    expect(okStore.files[0]).toMatchObject({ status: "accepted", reattached: false });
    expect(okStorage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain('"accepted"');
    await okStore.reconcile();
    expect(okGet).toHaveBeenCalledWith("work-mac", "sess-9", "up-2");
  });

  it("keeps legacy_uncertain on POST after reload on an upgraded node", async () => {
    const storage = seedRecoveryStorage({
      supportsRecovery: false,
      uploads: [{ attachmentId: "up-legacy", state: "uncertain" }],
      inputCommandId: null,
    });
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>();
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>();
    const uploadSessionFile = vi
      .fn<ZavodApi["uploadSessionFile"]>()
      .mockResolvedValueOnce(makeRef("post-ref", "fresh.txt"));
    const { store } = createStore({
      api: { getSessionUpload, putSessionUpload, uploadSessionFile, submitInput: mockSubmitInput() },
      storage,
    });

    expect(store.files[0].status).toBe("legacy_uncertain");
    expect(store.targetNodeSupportsRecovery).toBe(false);
    expect((await store.reconcile()).kind).toBe("needs_action");
    expect((await store.continueAttempt()).kind).toBe("needs_action");
    expect(getSessionUpload).not.toHaveBeenCalled();
    expect(putSessionUpload).not.toHaveBeenCalled();

    store.setText("Retry via POST");
    expect(store.replaceFile("up-legacy", makeFile("new", "fresh.txt"))).toBe(true);
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(uploadSessionFile).toHaveBeenCalledTimes(1);
    expect(putSessionUpload).not.toHaveBeenCalled();
  });

  it("distinguishes initial session_busy 409 from session_busy after prior uncertainty", async () => {
    // Initial reliable session_busy -> rejected, keeps session/files/editable text, uses new key on continue.
    const storage = createMemoryStorage();
    const createSession = mockCreateSession("sess-busy");
    const putSessionUpload = mockPutUpload();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(
        new ApiError(409, "conflict", "conflict: session is busy", { reason: "session_busy" }),
      )
      .mockImplementationOnce(async (_n, _s, key) => inputAck(key));

    const { store } = createStore({ api: { createSession, putSessionUpload, submitInput }, storage });
    store.setNodeId("work-mac");
    store.setText("First prompt");
    store.addFiles([makeFile("body", "spec.txt")]);

    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.attempt?.input).toEqual({ kind: "rejected" });
    expect(store.attempt?.issue?.conflictReason).toBe("session_busy");
    expect(store.isTextLocked).toBe(false);
    expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain('"inputCommandId":null');

    store.setText("First prompt refined");
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    expect(submitInput.mock.calls[1][2]).not.toBe(submitInput.mock.calls[0][2]);

    // session_busy after prior 502 MUST keep uncertainty, same key, and reconcile path.
    const uncertainSubmit = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "tunnel dropped"))
      .mockRejectedValueOnce(
        new ApiError(409, "conflict", "conflict: session is busy", { reason: "session_busy" }),
      );
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValueOnce({
      sessionId: "sess-1",
      deliveryAttemptId: "del-1",
      deliveryState: "delivered",
    });
    const { store: uStore } = createStore({
      api: { createSession: mockCreateSession(), submitInput: uncertainSubmit, getInputReceipt },
    });
    uStore.setNodeId("work-mac");
    uStore.setText("Uncertain prompt");
    await uStore.submit();
    const firstKey = uncertainSubmit.mock.calls[0][2];

    expect((await uStore.continueAttempt()).kind).toBe("needs_action");
    expect(uncertainSubmit.mock.calls[1][2]).toBe(firstKey);
    expect(uStore.attempt?.input).toMatchObject({ kind: "uncertain", commandId: firstKey });
    expect(uStore.isTextLocked).toBe(true);
    expect(await uStore.reconcile()).toMatchObject({ kind: "completed", deliveryState: "delivered" });
    expect(getInputReceipt).toHaveBeenCalledWith("work-mac", "sess-1", firstKey);
  });

  it("handles generic 409 without reason on legacy node and create without claiming acceptance or losing in-memory text", async () => {
    const createSession = vi
      .fn<ZavodApi["createSession"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "conflict: opaque"))
      .mockImplementationOnce(async (_n, key) => ({
        commandId: key,
        created: true,
        session: makeSession("sess-legacy"),
      }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "conflict: session is busy"))
      .mockImplementationOnce(async (_n, _s, key) => inputAck(key));

    const { store } = createStore({
      api: { createSession, submitInput },
      nodes: { "legacy-node": makeNode("legacy-node", { supportsFirstSendRecovery: false }) },
    });
    store.setNodeId("legacy-node");
    store.setText("Legacy prompt");

    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.attempt?.createUncertain).toBe(true);
    expect(store.attempt?.issue?.message).not.toMatch(/принят/i);

    expect((await store.continueAttempt()).kind).toBe("needs_action");
    expect(createSession.mock.calls[1][1]).toBe(createSession.mock.calls[0][1]);
    expect(store.attempt?.input).toMatchObject({
      kind: "uncertain",
      pending: { request: { text: "Legacy prompt" } },
    });
    expect(store.attempt?.issue?.message).not.toMatch(/принят|не сохранился/i);

    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(submitInput.mock.calls[1][2]).toBe(submitInput.mock.calls[0][2]);
  });

  it.each([
    {
      label: "structured idempotency_key_conflict",
      error: new ApiError(409, "conflict", "body mismatch", { reason: "idempotency_key_conflict" }),
      expectedConflict: "confirmed" as const,
    },
    {
      label: "opaque 409 without details",
      error: new ApiError(409, "conflict", "conflict"),
      expectedConflict: "opaque" as const,
    },
  ])(
    "blocks receipt-only binding to a foreign session on create $label (live and reloaded) and preserves draft on abandon",
    async ({ error, expectedConflict }) => {
      const storage = createMemoryStorage();
      const createSession = vi.fn<ZavodApi["createSession"]>().mockRejectedValueOnce(error);
      const getCreationReceipt = vi
        .fn<ZavodApi["getCreationReceipt"]>()
        .mockResolvedValue({ sessionId: "sess-foreign" });
      const api = {
        createSession,
        getCreationReceipt,
        putSessionUpload: mockPutUpload(),
        submitInput: mockSubmitInput(),
      };

      const { store } = createStore({ api, storage });
      store.setNodeId("work-mac");
      store.setText("Private local draft");
      store.addFiles([makeFile("secret", "plan.txt")]);

      expect((await store.submit()).kind).toBe("needs_action");
      expect(store.attempt?.createConflict).toBe(expectedConflict);
      expect(store.canReconcile).toBe(false);
      expect((await store.reconcile()).kind).toBe("needs_action");
      expect(getCreationReceipt).not.toHaveBeenCalled();
      expect(storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain(
        `"createConflict":"${expectedConflict}"`,
      );
      if (expectedConflict === "confirmed") {
        expect((await store.continueAttempt()).kind).toBe("needs_action");
        expect(createSession).toHaveBeenCalledTimes(1);
      }

      const reloaded = createStore({ api, storage }).store;
      expect(reloaded.attempt?.createConflict).toBe(expectedConflict);
      expect(reloaded.canReconcile).toBe(false);
      expect((await reloaded.reconcile()).kind).toBe("needs_action");
      expect((await reloaded.continueAttempt()).kind).toBe("needs_action");
      expect(getCreationReceipt).not.toHaveBeenCalled();

      expect(store.abandonAttempt({ clearDraft: false })).toBe(true);
      expect(store.draft.text).toBe("Private local draft");
      expect(store.files).toHaveLength(1);
    },
  );

  it("allows identical create retry after opaque 409 and keeps normal receipt reconcile after 502", async () => {
    const createSession = vi
      .fn<ZavodApi["createSession"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "opaque conflict"))
      .mockImplementationOnce(async (_n, key) => ({
        commandId: key,
        created: true,
        session: makeSession("sess-proven"),
      }));
    const submitInput = mockSubmitInput();
    const { store } = createStore({ api: { createSession, submitInput } });
    store.setNodeId("work-mac");
    store.setText("Proven after retry");

    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.attempt?.createConflict).toBe("opaque");
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(createSession.mock.calls[1][1]).toBe(createSession.mock.calls[0][1]);

    const getCreationReceipt = vi
      .fn<ZavodApi["getCreationReceipt"]>()
      .mockResolvedValueOnce({ sessionId: "sess-lost-ok" });
    const { store: lostStore } = createStore({
      api: {
        createSession: vi
          .fn<ZavodApi["createSession"]>()
          .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "dropped")),
        getCreationReceipt,
      },
    });
    lostStore.setNodeId("work-mac");
    lostStore.setText("Lost create");
    expect((await lostStore.submit()).kind).toBe("needs_action");
    expect(lostStore.canReconcile).toBe(true);
    await lostStore.reconcile();
    expect(lostStore.attempt?.sessionId).toBe("sess-lost-ok");
  });

  it("preserves local text on reconcile after input 409 (opaque and confirmed) and blocks replaying confirmed collision", async () => {
    // In-memory opaque input 409 -> reconcile preserves local draft.
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValue({
      sessionId: "sess-1",
      deliveryAttemptId: "del-other",
      deliveryState: "delivered",
    });
    const { store } = createStore({
      api: {
        createSession: mockCreateSession("sess-1"),
        submitInput: vi
          .fn<ZavodApi["submitInput"]>()
          .mockRejectedValueOnce(new ApiError(409, "conflict", "opaque body collision")),
        getInputReceipt,
      },
    });
    store.setNodeId("work-mac");
    store.setText("Fresh local text");
    expect((await store.submit()).kind).toBe("needs_action");
    expect(await store.reconcile()).toMatchObject({ kind: "completed", shouldNavigate: false });
    expect(store.draft.text).toBe("Fresh local text");
    expect(store.lastCompletedSession?.preservedLocalDraft).toBe(true);

    // Reloaded confirmed idempotency_key_conflict -> blocks pointless same-key replay and preserves local text on reconcile.
    const replaySubmit = vi.fn<ZavodApi["submitInput"]>().mockRejectedValueOnce(
      new ApiError(409, "conflict", "mismatch", { reason: "idempotency_key_conflict" }),
    );
    const { store: replayStore } = createStore({
      api: {
        submitInput: replaySubmit,
        getInputReceipt: vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValueOnce({
          sessionId: "sess-9",
          deliveryAttemptId: "del-9",
          deliveryState: "delivered",
        }),
      },
      storage: seedRecoveryStorage(),
    });
    replayStore.setText("Different text");
    expect((await replayStore.replayLostInputWithSameKey()).kind).toBe("needs_action");
    expect(replayStore.isTextLocked).toBe(false);
    expect((await replayStore.replayLostInputWithSameKey()).kind).toBe("needs_action");
    expect(replaySubmit).toHaveBeenCalledTimes(1);
    expect(await replayStore.reconcile()).toMatchObject({ kind: "completed", shouldNavigate: false });
    expect(replayStore.draft.text).toBe("Different text");
    expect(replayStore.lastCompletedSession?.preservedLocalDraft).toBe(true);
  });

  it("requires both status 409 and code conflict in readConflictReason and stays cautious on contradictory responses", async () => {
    expect(readConflictReason(new ApiError(409, "conflict", "busy", { reason: "session_busy" }))).toBe("session_busy");
    expect(readConflictReason(new ApiError(409, "conflict", "clash", { reason: "idempotency_key_conflict" }))).toBe("idempotency_key_conflict");
    for (const contradictory of [
      new ApiError(500, "conflict", "bad", { reason: "session_busy" }),
      new ApiError(409, "internal_error", "bad", { reason: "session_busy" }),
      new ApiError(409, "bad_request", "bad", { reason: "idempotency_key_conflict" }),
      new ApiError(200, "conflict", "bad", { reason: "idempotency_key_conflict" }),
    ]) {
      expect(readConflictReason(contradictory)).toBeNull();
    }

    const { store } = createStore({
      api: {
        createSession: mockCreateSession("sess-1"),
        submitInput: vi
          .fn<ZavodApi["submitInput"]>()
          .mockRejectedValueOnce(new ApiError(500, "conflict", "contradictory", { reason: "session_busy" })),
      },
    });
    store.setNodeId("work-mac");
    store.setText("Keep uncertain");
    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.attempt?.input.kind).toBe("uncertain");
    expect(store.attempt?.issue?.conflictReason).toBeUndefined();
  });

  it("clears stale recovery record on QuotaExceededError during createConflict write (remove and empty-string fallback) and warns on complete denial", async () => {
    const base = createMemoryStorage();
    base.setItem("foreign.key", "keep-me");
    let failConflictWrite = false;
    let failRemove = false;
    const storage: KeyValueStorage = {
      getItem: (key) => base.getItem(key),
      setItem: (key, value) => {
        if (failConflictWrite && key === FIRST_SEND_RECOVERY_STORAGE_KEY && value.includes('"createConflict"')) {
          throw new DOMException("Quota exceeded", "QuotaExceededError");
        }
        base.setItem(key, value);
      },
      removeItem: (key) => {
        if (failRemove && key === FIRST_SEND_RECOVERY_STORAGE_KEY) {
          throw new DOMException("Denied", "SecurityError");
        }
        base.removeItem(key);
      },
    };

    const getCreationReceipt = vi
      .fn<ZavodApi["getCreationReceipt"]>()
      .mockResolvedValue({ sessionId: "sess-foreign" });
    const makeConflictCreate = () =>
      vi.fn<ZavodApi["createSession"]>().mockRejectedValueOnce(
        new ApiError(409, "conflict", "different body", { reason: "idempotency_key_conflict" }),
      );

    // 1. QuotaExceededError on createConflict write -> removeItem clears stale record cleanly.
    const { store } = createStore({ api: { createSession: makeConflictCreate(), getCreationReceipt }, storage });
    store.setNodeId("work-mac");
    store.setText("Private draft");
    failConflictWrite = true;

    expect((await store.submit()).kind).toBe("needs_action");
    expect(base.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
    expect(base.getItem("foreign.key")).toBe("keep-me");

    const reloaded = createStore({ api: { getCreationReceipt }, storage }).store;
    expect(reloaded.attempt).toBeNull();
    expect(getCreationReceipt).not.toHaveBeenCalled();

    // 2. removeItem also throws, but empty-string fallback succeeds -> neutralizes stale record safely.
    failRemove = true;
    const { store: fallbackStore } = createStore({
      api: { createSession: makeConflictCreate(), getCreationReceipt },
      storage,
    });
    fallbackStore.setNodeId("work-mac");
    fallbackStore.setText("Private draft");

    expect((await fallbackStore.submit()).kind).toBe("needs_action");
    expect(base.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBe("");
    expect(base.getItem("foreign.key")).toBe("keep-me");
    expect(fallbackStore.storageState.kind).toBe("write_failed");
    expect(createStore({ api: { getCreationReceipt }, storage }).store.attempt).toBeNull();
    expect(getCreationReceipt).not.toHaveBeenCalled();

    // 3. Complete denial (removeItem throws AND both createConflict and empty-string writes throw) -> original key stays and warns.
    const deniedBase = createMemoryStorage();
    const deniedStorage: KeyValueStorage = {
      getItem: (key) => deniedBase.getItem(key),
      setItem: (key, value) => {
        if (
          key === FIRST_SEND_RECOVERY_STORAGE_KEY &&
          (value.includes('"createConflict"') || value === "")
        ) {
          throw new DOMException("Quota exceeded", "QuotaExceededError");
        }
        deniedBase.setItem(key, value);
      },
      removeItem: (key) => {
        if (key === FIRST_SEND_RECOVERY_STORAGE_KEY) {
          throw new DOMException("Denied", "SecurityError");
        }
        deniedBase.removeItem(key);
      },
    };
    const { store: deniedStore } = createStore({
      api: { createSession: makeConflictCreate() },
      storage: deniedStorage,
    });
    deniedStore.setNodeId("work-mac");
    deniedStore.setText("Private draft");

    expect((await deniedStore.submit()).kind).toBe("needs_action");
    expect(deniedBase.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain(
      deniedStore.attempt!.createCommandId,
    );
    expect(deniedStore.storageState.kind).toBe("stale_cleanup");
    expect(deniedStore.storageRiskAcknowledged).toBe(false);
    expect(deniedStore.storageWarning).toContain("устаревшие данные");
  });

  it("handles per-parameter stale capability recovery reactively without cross-param resets, escalation, or draft loss", async () => {
    const app = createAppStores({ api: makeMockApi(), firstSendStorage: createMemoryStorage() });
    const setCaps = (capabilities: Capabilities[]) => {
      app.shell.nodes = { "work-mac": makeNode("work-mac", { capabilities }) };
      app.firstSend.syncCapabilities("work-mac", capabilities);
    };

    app.ws.status = "connected";
    setCaps([makeCap()]);
    app.firstSend.setNodeId("work-mac");
    app.firstSend.setText("Keep draft text");
    app.firstSend.setProjectPaths(["/srv/repo"]);
    app.firstSend.setThinkingLevel("high");
    app.firstSend.addFiles([makeFile("abc", "note.txt")]);

    // Simultaneous loss of model (to []) and permission (to []): clearing model must not touch permissionMode
    setCaps([makeCap({ models: [], permissionModes: [] })]);
    expect(app.firstSend.capabilityConflicts).toHaveLength(2);
    expect((await app.firstSend.submit()).kind).toBe("invalid");

    app.firstSend.setModelId(null);
    expect(app.firstSend.draft).toMatchObject({
      harness: "codex",
      modelId: null,
      thinkingLevel: null,
      permissionMode: "workspace-write",
      text: "Keep draft text",
      projectPaths: ["/srv/repo"],
    });
    expect(app.firstSend.files).toHaveLength(1);
    expect(app.firstSend.capabilityConflicts).toHaveLength(1);

    // Clearing stale permissionMode when no alternatives remain leaves model/thinking untouched
    app.firstSend.setPermissionMode(null);
    expect(app.firstSend.draft.permissionMode).toBeNull();
    expect(app.firstSend.capabilityConflicts).toEqual([]);

    // Elevated-only alternatives: selecting a new model preserves stale permissionMode, and clearing cannot bypass explicit choice
    setCaps([makeCap({ models: [{ id: "o3", displayName: "o3", thinkingLevels: ["medium"] }], permissionModes: ["workspace-write"] })]);
    app.firstSend.setModelId("o3");
    app.firstSend.setPermissionMode("workspace-write");
    setCaps([makeCap({ models: [{ id: "gpt-5.5", displayName: "GPT-5.5" }], permissionModes: ["full-access"] })]);
    app.firstSend.setModelId("gpt-5.5");
    expect(app.firstSend.draft.modelId).toBe("gpt-5.5");
    expect(app.firstSend.draft.permissionMode).toBe("workspace-write");
    app.firstSend.setPermissionMode(null);
    expect(app.firstSend.draft.permissionMode).toBeNull();
    expect((await app.firstSend.submit()).kind).toBe("invalid");

    // Thinking-only disappearance allows clearing only thinkingLevel
    setCaps([makeCap({ models: [{ id: "gpt-5.5", displayName: "GPT-5.5", thinkingLevels: ["high"] }] })]);
    app.firstSend.setThinkingLevel("high");
    setCaps([makeCap({ supportsThinking: false, models: [{ id: "gpt-5.5", displayName: "GPT-5.5" }] })]);
    expect(app.firstSend.capabilityConflicts).toHaveLength(1);
    app.firstSend.setThinkingLevel(null);
    expect(app.firstSend.draft).toMatchObject({ modelId: "gpt-5.5", thinkingLevel: null });
    expect(app.firstSend.capabilityConflicts).toEqual([]);

    // Empty capabilities preserve params without reset and avoid contradictory "Выберите другую"
    setCaps([]);
    expect(app.firstSend.draft).toMatchObject({ harness: "codex", modelId: "gpt-5.5", text: "Keep draft text" });
    expect(app.firstSend.capabilityConflicts[0]).toContain("нет доступных сред");
    expect(app.firstSend.capabilityConflicts[0]).not.toContain("Выберите другую");
    expect((await app.firstSend.submit()).kind).toBe("invalid");
    app.destroy();

    // Locked attempt ignores per-param clears and preserves recovery storage
    const lockedStorage = seedRecoveryStorage();
    const rawBefore = lockedStorage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY);
    const { store: lockedStore } = createStore({ storage: lockedStorage });
    const draftBefore = lockedStore.draft;
    lockedStore.setModelId(null);
    lockedStore.setThinkingLevel(null);
    lockedStore.setPermissionMode(null);
    expect(lockedStore.draft).toBe(draftBefore);
    expect(lockedStorage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBe(rawBefore);
  });

  it("hydrates readable recovery receipts without false warning on quota, keeps last useful key on write failure, and clears cleanly on full recovery", async () => {
    // Successful reconcile + removeItem under quota must leave NO false storage warning.
    const deliveredBacking = seedRecoveryStorage({
      createCommandId: "cmd-delivered-quota",
      sessionId: "sess-del",
      inputCommandId: "in-del",
    });
    const deliveredQuotaStorage: KeyValueStorage = {
      getItem: (key) => deliveredBacking.getItem(key),
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: (key) => deliveredBacking.removeItem(key),
    };
    const { store: deliveredStore } = createStore({
      api: {
        getInputReceipt: vi.fn<ZavodApi["getInputReceipt"]>().mockResolvedValueOnce({
          sessionId: "sess-del",
          deliveryAttemptId: "del-1",
          deliveryState: "delivered",
        }),
      },
      storage: deliveredQuotaStorage,
    });
    expect(deliveredStore.storageWarning).toBeNull();
    expect((await deliveredStore.reconcile()).kind).toBe("completed");
    expect(deliveredStore.storageWarning).toBeNull();
    expect(deliveredBacking.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();

    // Reconcile resolving sessionId when setItem fails keeps last useful key and surfaces persisted_write_failed.
    const backing = seedRecoveryStorage({
      createCommandId: "cmd-quota-1",
      sessionId: null,
      inputCommandId: null,
    });
    let failWrites = true;
    const quotaStorage: KeyValueStorage = {
      getItem: (key) => backing.getItem(key),
      setItem: (key, value) => {
        if (failWrites) throw new Error("QuotaExceededError");
        backing.setItem(key, value);
      },
      removeItem: (key) => backing.removeItem(key),
    };
    const createSession = mockCreateSession("sess-dup");
    const getCreationReceipt = vi.fn<ZavodApi["getCreationReceipt"]>(async (_n, cmdId) => {
      expect(cmdId).toBe("cmd-quota-1");
      return { sessionId: "sess-existing" };
    });

    const { store } = createStore({
      api: { createSession, getCreationReceipt },
      storage: quotaStorage,
    });
    expect(store.attempt?.createCommandId).toBe("cmd-quota-1");
    expect(store.storageWarning).toBeNull();

    expect((await store.reconcile()).kind).toBe("needs_action");
    expect(store.attempt?.sessionId).toBe("sess-existing");
    expect(store.storageState.kind).toBe("persisted_write_failed");
    expect(store.storageCanAcknowledge).toBe(false);
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("cmd-quota-1");

    failWrites = false;
    expect(store.retryStorageCheck()).toBe(true);
    expect(store.storageAvailable).toBe(true);
    expect(store.storageWarning).toBeNull();
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("sess-existing");
  });

  it("blocks new input and upload keys when setItem fails after a record is already persisted, including after temporary access return", async () => {
    const backing = createMemoryStorage();
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key) => ({
      commandId: key,
      created: true,
      session: makeSession("sess-1"),
    }));
    const putSessionUpload = mockPutUpload();
    const submitInput = mockSubmitInput();

    // Fail setItem immediately after sess-1 is persisted -> blocks upload and new input key even if acknowledge is called.
    let quotaBlocked = false;
    let tripQuotaOnSessionPersist = true;
    const stepFailingStorage: KeyValueStorage = {
      getItem: (key) => backing.getItem(key),
      setItem: (key, value) => {
        if (quotaBlocked) throw new Error("QuotaExceededError");
        backing.setItem(key, value);
        if (tripQuotaOnSessionPersist && value.includes('"sessionId":"sess-1"')) {
          quotaBlocked = true;
        }
      },
      removeItem: (key) => backing.removeItem(key),
    };
    const { store } = createStore({
      api: { createSession, putSessionUpload, submitInput },
      storage: stepFailingStorage,
    });
    store.setNodeId("work-mac");
    store.setText("Send once");
    store.addFiles([makeFile("abc", "doc.txt")]);

    expect(await store.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(putSessionUpload).not.toHaveBeenCalled();
    expect(submitInput).not.toHaveBeenCalled();
    expect(store.storageState.kind).toBe("persisted_write_failed");
    expect(store.storageCanAcknowledge).toBe(false);
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("sess-1");

    // Acknowledge must NOT bypass persistence for a persisted attempt, and reconcile remains available.
    store.acknowledgeStorageUnavailable();
    expect(store.storageRiskAcknowledged).toBe(false);
    expect(store.canReconcile).toBe(true);
    expect(await store.continueAttempt()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(putSessionUpload).not.toHaveBeenCalled();
    expect(submitInput).not.toHaveBeenCalled();

    // Removing the file still blocks new inputCommandId while quota is failing.
    expect(store.removeFile(store.files[0].attachmentId)).toBe(true);
    expect(await store.continueAttempt()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(submitInput).not.toHaveBeenCalled();

    // Freeing quota and retrying allows continuation with persisted inputCommandId.
    tripQuotaOnSessionPersist = false;
    quotaBlocked = false;
    expect(store.retryStorageCheck()).toBe(true);
    expect(store.storageAvailable).toBe(true);
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(submitInput).toHaveBeenCalledTimes(1);

    // Temporary access return after prior ack: once create saves a record, later input write failure MUST block.
    backing.data.clear();
    let failTempWrites = true;
    const tempSubmit = mockSubmitInput();
    const { store: tempStore } = createStore({
      api: {
        createSession: vi.fn<ZavodApi["createSession"]>(async (_n, key) => {
          failTempWrites = false; // storage temporarily recovers when saving sessionId
          return { commandId: key, created: true, session: makeSession("sess-temp") };
        }),
        submitInput: tempSubmit,
      },
      storage: {
        getItem: (key) => backing.getItem(key),
        setItem: (key, value) => {
          if (failTempWrites) throw new Error("QuotaExceededError");
          backing.setItem(key, value);
          if (value.includes("sess-temp")) failTempWrites = true; // fails again before inputCommandId
        },
        removeItem: (key) => backing.removeItem(key),
      },
    });
    tempStore.setNodeId("work-mac");
    tempStore.setText("Temp return");
    expect(await tempStore.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    tempStore.acknowledgeStorageUnavailable();
    expect(await tempStore.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(tempSubmit).not.toHaveBeenCalled();
    expect(tempStore.storageState.kind).toBe("persisted_write_failed");
    expect(tempStore.storageRiskAcknowledged).toBe(false);
  });

  it("stops on draft_conflict without losing local files or text when read recovers, across retry and submit", async () => {
    const backing = seedRecoveryStorage({
      nodeId: "node-other",
      createCommandId: "cmd-old-1",
      sessionId: "sess-old",
      uploads: [],
      inputCommandId: "in-old-1",
    });
    let failRead = true;
    const storage: KeyValueStorage = {
      getItem: (key) => {
        if (failRead) throw new Error("ReadDenied");
        return backing.getItem(key);
      },
      setItem: (key, value) => backing.setItem(key, value),
      removeItem: (key) => backing.removeItem(key),
    };
    const createSession = mockCreateSession("sess-new");
    const nodes = {
      "work-mac": makeNode("work-mac"),
      "node-other": makeNode("node-other"),
    };

    const { store } = createStore({ api: { createSession }, nodes, storage });
    store.setNodeId("work-mac");
    store.setText("Brand new prompt");
    store.addFiles([makeFile("local-bytes", "local.txt")]);

    // Read recovers while user has new text + file on another node -> retryStorageCheck stops at draft_conflict.
    failRead = false;
    expect(store.retryStorageCheck()).toBe(false);
    expect(store.storageState.kind).toBe("draft_conflict");
    expect(store.storageWarning).toContain("node-other");
    expect(store.attempt).toBeNull();
    expect(store.draft.text).toBe("Brand new prompt");
    expect(store.files).toHaveLength(1);
    expect(store.files[0].file?.name).toBe("local.txt");

    // submit() also stops without creating a new session or losing local materials.
    expect(await store.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(createSession).not.toHaveBeenCalled();
    expect(store.files).toHaveLength(1);

    // Explicit restore switches to old attempt and preserves typed text (not auto-sent).
    expect(store.restorePendingRecoveredAttempt()).toBe(true);
    expect(store.attempt?.createCommandId).toBe("cmd-old-1");
    expect(store.attempt?.nodeId).toBe("node-other");
    expect(store.draft.text).toBe("Brand new prompt");
    expect(store.storageAvailable).toBe(true);

    // Same recovery on submit() after user had already acknowledged read_failed: still stops at draft_conflict, and discard keeps new draft+file.
    failRead = true;
    const { store: submitStore } = createStore({ api: { createSession, submitInput: mockSubmitInput() }, nodes, storage });
    submitStore.setNodeId("work-mac");
    submitStore.setText("Keep this draft");
    submitStore.addFiles([makeFile("abc", "keep.txt")]);
    submitStore.acknowledgeStorageUnavailable();

    failRead = false;
    expect(await submitStore.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(submitStore.storageState.kind).toBe("draft_conflict");
    expect(createSession).not.toHaveBeenCalled();
    expect(submitStore.files).toHaveLength(1);

    expect(submitStore.discardPendingRecoveredAttempt()).toBe(true);
    expect(submitStore.storageAvailable).toBe(true);
    expect(submitStore.draft.text).toBe("Keep this draft");
    expect(submitStore.files).toHaveLength(1);
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBeNull();
  });

  it("uses empty-string fallback when only removeItem fails, and retries stale cleanup without resurrecting abandoned attempt", async () => {
    const backing = seedRecoveryStorage({
      createCommandId: "cmd-clean-1",
      sessionId: "sess-clean",
      inputCommandId: null,
    });
    backing.setItem("foreign.key", "untouched");
    let failDelete = true;
    let failWrite = false;
    const storage: KeyValueStorage = {
      getItem: (key) => backing.getItem(key),
      setItem: (key, value) => {
        if (failWrite) throw new Error("QuotaExceededError");
        backing.setItem(key, value);
      },
      removeItem: (key) => {
        if (failDelete) throw new Error("DeleteDenied");
        backing.removeItem(key);
      },
    };

    // Only removeItem fails -> fallback overwrites our key with "" cleanly without warning.
    const { store } = createStore({ storage });
    expect(store.abandonAttempt()).toBe(true);
    expect(store.storageAvailable).toBe(true);
    expect(store.storageWarning).toBeNull();
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBe("");
    expect(backing.getItem("foreign.key")).toBe("untouched");

    // Both removeItem and setItem fail -> enters stale_cleanup; retryStorageCheck retries cleanup without resurrecting attempt.
    backing.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "cmd-stale-2",
        sessionId: "sess-stale",
        uploads: [],
        inputCommandId: null,
        inputAccepted: false,
      }),
    );
    failDelete = true;
    failWrite = true;
    const { store: staleStore } = createStore({ storage });
    expect(staleStore.abandonAttempt()).toBe(true);
    expect(staleStore.attempt).toBeNull();
    expect(staleStore.storageState.kind).toBe("stale_cleanup");
    expect(staleStore.storageRetryLabel).toBe("Повторить очистку");

    // Retry while still failing must NOT resurrect the cancelled attempt.
    expect(staleStore.retryStorageCheck()).toBe(false);
    expect(staleStore.attempt).toBeNull();
    expect(staleStore.storageState.kind).toBe("stale_cleanup");

    // Once setItem or removeItem recovers, retry cleans the matching stale record without resurrecting it.
    failWrite = false;
    expect(staleStore.retryStorageCheck()).toBe(true);
    expect(staleStore.attempt).toBeNull();
    expect(staleStore.storageAvailable).toBe(true);
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toBe("");
    expect(backing.getItem("foreign.key")).toBe("untouched");

    // Stale cleanup retry MUST NOT overwrite a different record that replaced the old key.
    backing.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "cmd-stale-orig",
        sessionId: "sess-stale-orig",
        uploads: [],
        inputCommandId: null,
        inputAccepted: false,
      }),
    );
    failDelete = true;
    failWrite = true;
    const { store: guardedStore } = createStore({ storage });
    expect(guardedStore.abandonAttempt()).toBe(true);
    expect(guardedStore.storageState.kind).toBe("stale_cleanup");

    backing.setItem(
      FIRST_SEND_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        nodeId: "work-mac",
        supportsRecovery: true,
        createCommandId: "cmd-other-record",
        sessionId: "sess-other",
        uploads: [],
        inputCommandId: null,
        inputAccepted: false,
      }),
    );
    failDelete = false;
    failWrite = false;
    expect(guardedStore.retryStorageCheck()).toBe(true);
    expect(guardedStore.attempt?.createCommandId).toBe("cmd-other-record");
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("cmd-other-record");
  });

  it("blocks silent overwrite on read failure or throwing sessionStorage getter, recovers after ack without erasing foreign attempts", async () => {
    const backing = seedRecoveryStorage({
      createCommandId: "cmd-unread-1",
      sessionId: "sess-unread",
      inputCommandId: null,
    });
    let failRead = true;
    const setItemSpy = vi.fn((key: string, value: string) => backing.setItem(key, value));
    const flakyStorage: KeyValueStorage = {
      getItem: (key) => {
        if (failRead) throw new Error("ReadDenied");
        return backing.getItem(key);
      },
      setItem: setItemSpy,
      removeItem: (key) => backing.removeItem(key),
    };
    const createSession = mockCreateSession("sess-new");
    const submitInput = mockSubmitInput();

    const { store } = createStore({
      api: { createSession, submitInput },
      storage: flakyStorage,
    });
    expect(store.storageReadFailed).toBe(true);
    expect(store.storageAvailable).toBe(false);
    expect(store.attempt).toBeNull();

    // Blocked before acknowledgment; write-only storage is never silently overwritten.
    store.setNodeId("work-mac");
    store.setText("Should wait");
    expect(await store.submit()).toMatchObject({ kind: "needs_action", storageBlocked: true });
    expect(createSession).not.toHaveBeenCalled();
    expect(setItemSpy).not.toHaveBeenCalled();

    // Even after explicit acknowledgment while still unreadable, never overwrite or delete existing key.
    store.acknowledgeStorageUnavailable();
    expect((await store.submit()).kind).toBe("completed");
    expect(setItemSpy).not.toHaveBeenCalled();
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("cmd-unread-1");
    expect(store.storageReadFailed).toBe(true);

    // Once read access returns after acknowledged bypass, retryStorageCheck surfaces the unread record intact.
    failRead = false;
    expect(store.retryStorageCheck()).toBe(true);
    expect(store.storageReadFailed).toBe(false);
    expect(store.attempt?.createCommandId).toBe("cmd-unread-1");
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("cmd-unread-1");

    // Active in-memory attempt after acknowledged read_failed must NOT erase a foreign record when read returns.
    failRead = true;
    const { store: activeUnreadStore } = createStore({
      api: {
        createSession: mockCreateSession("sess-in-mem"),
        submitInput: vi
          .fn<ZavodApi["submitInput"]>()
          .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "dropped")),
      },
      storage: flakyStorage,
    });
    activeUnreadStore.setNodeId("work-mac");
    activeUnreadStore.setText("In-memory attempt");
    activeUnreadStore.acknowledgeStorageUnavailable();
    expect((await activeUnreadStore.submit()).kind).toBe("needs_action");
    expect(activeUnreadStore.attempt?.sessionId).toBe("sess-in-mem");

    failRead = false;
    expect(activeUnreadStore.retryStorageCheck()).toBe(false);
    expect(activeUnreadStore.storageState.kind).toBe("draft_conflict");
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("cmd-unread-1");

    // Abandoning the in-memory attempt preserves and surfaces the foreign record without deleting it.
    expect(activeUnreadStore.abandonAttempt({ clearDraft: true })).toBe(true);
    expect(activeUnreadStore.attempt?.createCommandId).toBe("cmd-unread-1");
    expect(backing.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY)).toContain("cmd-unread-1");

    // Throwing globalThis.sessionStorage getter recovers dynamically once getter succeeds.
    const origDesc = Object.getOwnPropertyDescriptor(globalThis, "sessionStorage");
    let throwGetter = true;
    try {
      Object.defineProperty(globalThis, "sessionStorage", {
        configurable: true,
        get() {
          if (throwGetter) throw new Error("SecurityError");
          return backing;
        },
      });
      const dynamicStore = new FirstSendStore({
        api: makeMockApi({ createSession }),
        getNode: () => makeNode("work-mac"),
      });
      expect(dynamicStore.storageReadFailed).toBe(true);
      throwGetter = false;
      expect(dynamicStore.retryStorageCheck()).toBe(true);
      expect(dynamicStore.storageReadFailed).toBe(false);
      expect(dynamicStore.attempt?.createCommandId).toBe("cmd-unread-1");
    } finally {
      if (origDesc) {
        Object.defineProperty(globalThis, "sessionStorage", origDesc);
      } else {
        delete (globalThis as { sessionStorage?: Storage }).sessionStorage;
      }
    }
  });
});
