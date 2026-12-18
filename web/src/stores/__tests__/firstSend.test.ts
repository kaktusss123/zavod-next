import { describe, expect, it, vi } from "vitest";
import type { AttachmentRef, Capabilities, NodeInfo, Session } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { IntakeAddress, IntakeReceipt } from "../../lib/commandIntake.svelte.js";
import { SessionParamController } from "../../lib/composerSessionParams.svelte.js";
import { requiresExplicitRemoval } from "../../lib/firstSendState.js";
import { readConflictReason } from "../../lib/firstSendTransitions.js";
import { UPLOAD_CANCELED_MESSAGE } from "../../lib/sessionUploads.js";
import { createAppStores, type AppStores } from "../app.svelte.js";
import {
  FIRST_SEND_DRAFT_STORAGE_KEY,
  FirstSendStore,
  type FirstSendStorage,
} from "../firstSend.svelte.js";
import type { SessionStore } from "../session.svelte.js";

type SubmitInputResult = Awaited<ReturnType<ZavodApi["submitInput"]>>;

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
    nodeEpoch: "epoch-1",
    supportsCommandIntake: true,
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

function makeMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unexpected = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: unexpected,
    listKnownProjects: unexpected,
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
}) {
  const nodes = opts.nodes ?? { "work-mac": makeNode("work-mac") };
  let seq = 0;
  const store = new FirstSendStore({
    api: makeMockApi(opts.api),
    getNode: (id) => nodes[id],
    isConnected: opts.isConnected,
    generateId: () => `id-${++seq}`,
    storage: null,
    getNewSessionDefaults: (id) => nodes[id]?.newSessionDefaults,
  });
  return { store, nodes };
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

describe("FirstSendStore: happy path, guards, node switch, and known projects", () => {
  it("applies the target node's new-session defaults on node switch unless the user chose explicitly", () => {
    const piCap = {
      harness: "pi",
      models: [
        { id: "haiku", displayName: "Haiku", thinkingLevels: ["off", "low"] },
        { id: "sonnet", displayName: "Sonnet", thinkingLevels: ["off", "high"] },
      ],
    };
    const local = makeNode("local");
    const remote = makeNode("remote", {
      role: "node",
      capabilities: [makeCap(), makeCap(piCap)],
      newSessionDefaults: { harness: "pi", modelId: "sonnet", thinkingLevel: "high" },
    });
    const { store } = createStore({ nodes: { local, remote } });

    store.setNodeId("local");
    expect(store.draft.harness).toBe("codex");
    store.setNodeId("remote");
    expect([store.draft.harness, store.draft.modelId, store.draft.thinkingLevel]).toEqual([
      "pi",
      "sonnet",
      "high",
    ]);

    // An explicit choice survives switching away and back.
    store.setHarness("codex");
    store.setNodeId("local");
    store.setNodeId("remote");
    expect([store.draft.harness, store.draft.modelId]).toEqual(["codex", "gpt-5.4"]);
  });

  it("restores an explicit agy approval choice but never carries it to another node", () => {
    const agy = makeCap({
      harness: "agy",
      permissionModes: ["default", "auto", "zavod-auto-approve"],
      permissionModeKinds: { default: "manual", auto: "automatic", "zavod-auto-approve": "zavod_auto_approve" },
      defaultPermissionMode: "auto",
    });
    let saved: string | null = null;
    const create = (preferred?: string) => new FirstSendStore({
      api: makeMockApi({}),
      getNode: (id) => makeNode(id, { capabilities: [id === "legacy"
        ? { ...agy, permissionModes: ["default"], permissionModeKinds: { default: "manual" } }
        : agy] }),
      getPreferredPermissionModes: () => ({ agy: preferred ?? "" }),
      storage: {
        getItem: () => saved,
        setItem: (_, value) => { saved = value; },
        removeItem: () => { saved = null; },
      },
    });
    const store = create();
    store.setNodeId("home");
    expect(store.draft.permissionMode).toBe("auto");
    store.setPermissionMode("zavod-auto-approve");
    store.setText("Continue this draft");
    const restored = create();
    expect(restored.draft.permissionModeKind).toBe("zavod_auto_approve");
    restored.setNodeId("work");
    expect(restored.draft.permissionMode).toBe("auto");
    saved = null;
    const configured = create("zavod-auto-approve");
    configured.setNodeId("home");
    expect(configured.draft.permissionModeKind).toBe("zavod_auto_approve");
    configured.setNodeId("legacy");
    expect(configured.draft.permissionMode).toBe("default");
    configured.setNodeId("home");
    expect(configured.draft.permissionMode).toBe("zavod-auto-approve");
    configured.setPermissionMode("default");
    configured.setNodeId("work");
    expect(configured.draft.permissionMode).toBe("default");
  });

  it("runs create -> sequential uploads -> direct send once and guards double click", async () => {
    const order: string[] = [];
    const createGate = deferred();

    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, key, body) => {
      order.push(`create:${key}:${body.harness}`);
      await createGate.promise;
      return { commandId: key, created: true, session: makeSession("sess-1") };
    });
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, sessId, attId, file) => {
        order.push(`upload:${sessId}:${attId}:${file.name}`);
        return makeRef(attId, file.name);
      },
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, sessId, key, body) => {
      order.push(`input:${sessId}:${key}:${body.mode}:${body.attachments?.length ?? 0}`);
      return inputAck(key);
    });

    const { store } = createStore({
      api: { createSession, putSessionUpload, submitInput },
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
  });

  it("preserves last selected nodeId on clean reset without elevated params and requires file confirmation if attached before initial node selection", async () => {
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
    expect(store.draft).toMatchObject({
      nodeId: "node-remote",
      text: "",
      title: "",
      projectPaths: [],
      permissionMode: "on-request",
    });
    expect(store.files).toEqual([]);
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
    const app = createAppStores({ api });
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
    expect(app.composer.getDraft("work-mac", "sess-new").text).toBe("Existing session draft");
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
    expect(store.knownProjects.get("node-a")).toMatchObject({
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

    const p1 = store.knownProjects.load("work-mac");
    const p2 = store.knownProjects.load("work-mac");
    req2.resolve(["/fresh"]);
    await expect(p2).resolves.toEqual(["/fresh"]);
    rejectReq1(new ApiError(503, "node_offline", "Stale failure"));
    await expect(p1).resolves.toBeNull();
    expect(store.knownProjects.get("work-mac")).toMatchObject({
      paths: ["/fresh"],
      loading: false,
      error: null,
    });

    const p3 = store.knownProjects.load("work-mac");
    store.knownProjects.cancel("work-mac");
    const p4 = store.knownProjects.load("work-mac");
    req3.resolve(["/cancelled-stale"]);
    await expect(p3).resolves.toBeNull();
    expect(store.knownProjects.get("work-mac")).toMatchObject({
      paths: ["/fresh"],
      loading: true,
      error: null,
    });
    req4.resolve(["/after-cancel"]);
    await expect(p4).resolves.toEqual(["/after-cancel"]);
    expect(store.knownProjects.get("work-mac").paths).toEqual(["/after-cancel"]);

    const p5 = store.knownProjects.load("work-mac");
    store.destroy();
    req5.resolve(["/after-destroy"]);
    await expect(p5).resolves.toBeNull();
    expect(store.knownProjects.get("work-mac")).toMatchObject({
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

describe("FirstSendStore: write uncertainty, conflicts, delivery states, and capability recovery", () => {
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

  it("ignores late async results after in-flight session deletion without resurrecting attempt or overwriting text", async () => {
    const inputGate = deferred();
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, key) => {
      await inputGate.promise;
      return inputAck(key);
    });

    const { store } = createStore({
      api: { createSession: mockCreateSession(), submitInput },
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
    expect(store.draft.text).toBe("New draft after delete");
  });

  it("blocks acknowledgeAndRemoveFile while input is frozen and blocks abandon while busy", async () => {
    const submitStarted = deferred();
    const inputGate = deferred<SubmitInputResult>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>(() => {
      submitStarted.resolve();
      return inputGate.promise;
    });
    const { store } = createStore({
      api: {
        createSession: mockCreateSession(),
        putSessionUpload: mockPutUpload(),
        submitInput,
      },
    });

    store.setNodeId("work-mac");
    store.setText("Keep files locked");
    store.addFiles([makeFile("abc", "doc.txt")]);
    const fileId = store.files[0].attachmentId;

    const pendingSubmit = store.submit();
    await submitStarted.promise;

    expect(store.busy).toBe(true);
    expect(store.abandonAttempt()).toBe(false);
    expect(store.isInputFrozen).toBe(true);
    expect(store.acknowledgeAndRemoveFile(fileId)).toBe(false);

    inputGate.resolve(inputAck("id-3"));
    expect((await pendingSubmit).kind).toBe("completed");
  });

  it("keeps active attempt when shell list hides row and treats PUT 403 as integrity conflict with explicit replacement", async () => {
    const createSession = mockCreateSession();
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "public copy tampered"));

    const app = createAppStores({
      api: makeMockApi({
        createSession,
        putSessionUpload,
        submitInput: mockSubmitInput(),
      }),
    });
    app.ws.status = "connected";
    app.shell.nodes = { "work-mac": makeNode("work-mac") };

    app.firstSend.setNodeId("work-mac");
    app.firstSend.setText("Check upload conflict");
    app.firstSend.addFiles([makeFile("v1", "orig.txt")]);

    expect((await app.firstSend.submit()).kind).toBe("needs_action");
    expect(app.firstSend.files[0].status).toBe("integrity_conflict");
    expect(requiresExplicitRemoval(app.firstSend.files[0])).toBe(true);
    expect(app.firstSend.removeFile(app.firstSend.files[0].attachmentId)).toBe(false);

    // Hiding the session row from the shell list must NOT drop active attempt.
    removeSessionFromShell(app, "work-mac", "sess-1");
    expect(app.firstSend.attempt?.sessionId).toBe("sess-1");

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

  it("distinguishes initial session_busy 409 from session_busy after prior uncertainty", async () => {
    const createSession = mockCreateSession("sess-busy");
    const putSessionUpload = mockPutUpload();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(
        new ApiError(409, "conflict", "conflict: session is busy", { reason: "session_busy" }),
      )
      .mockImplementationOnce(async (_n, _s, key) => inputAck(key));

    const { store } = createStore({ api: { createSession, putSessionUpload, submitInput } });
    store.setNodeId("work-mac");
    store.setText("First prompt");
    store.addFiles([makeFile("body", "spec.txt")]);

    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.attempt?.input).toEqual({ kind: "rejected" });
    expect(store.attempt?.issue?.conflictReason).toBe("session_busy");
    expect(store.isTextLocked).toBe(false);

    store.setText("First prompt refined");
    expect((await store.continueAttempt()).kind).toBe("completed");
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    expect(submitInput.mock.calls[1][2]).not.toBe(submitInput.mock.calls[0][2]);

    // session_busy after prior 502 MUST keep uncertainty and reuse the same key on retry.
    const uncertainSubmit = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "tunnel dropped"))
      .mockRejectedValueOnce(
        new ApiError(409, "conflict", "conflict: session is busy", { reason: "session_busy" }),
      )
      .mockImplementationOnce(async (_n, _s, key) => inputAck(key, { replayed: true }));
    const { store: uStore } = createStore({
      api: { createSession: mockCreateSession(), submitInput: uncertainSubmit },
    });
    uStore.setNodeId("work-mac");
    uStore.setText("Uncertain prompt");
    await uStore.submit();
    const firstKey = uncertainSubmit.mock.calls[0][2];

    expect((await uStore.continueAttempt()).kind).toBe("needs_action");
    expect(uncertainSubmit.mock.calls[1][2]).toBe(firstKey);
    expect(uStore.attempt?.input).toMatchObject({ kind: "uncertain", commandId: firstKey });
    expect(uStore.isTextLocked).toBe(true);

    expect((await uStore.continueAttempt()).kind).toBe("completed");
    expect(uncertainSubmit.mock.calls[2][2]).toBe(firstKey);
  });

  it("allows identical create retry after opaque 409, blocks confirmed create collision, and preserves draft on abandon", async () => {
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

    // Confirmed idempotency_key_conflict blocks continueAttempt and preserves draft on abandon
    const confirmedCreate = vi.fn<ZavodApi["createSession"]>().mockRejectedValueOnce(
      new ApiError(409, "conflict", "body mismatch", { reason: "idempotency_key_conflict" }),
    );
    const { store: conflictStore } = createStore({
      api: { createSession: confirmedCreate, putSessionUpload: mockPutUpload(), submitInput },
    });
    conflictStore.setNodeId("work-mac");
    conflictStore.setText("Private local draft");
    conflictStore.addFiles([makeFile("secret", "plan.txt")]);

    expect((await conflictStore.submit()).kind).toBe("needs_action");
    expect(conflictStore.attempt?.createConflict).toBe("confirmed");
    expect((await conflictStore.continueAttempt()).kind).toBe("needs_action");
    expect(confirmedCreate).toHaveBeenCalledTimes(1);

    expect(conflictStore.abandonAttempt({ clearDraft: false })).toBe(true);
    expect(conflictStore.draft.text).toBe("Private local draft");
    expect(conflictStore.files).toHaveLength(1);
  });

  it("requires both status 409 and code conflict in readConflictReason and stays cautious on contradictory responses", async () => {
    expect(readConflictReason(new ApiError(409, "conflict", "busy", { reason: "session_busy" }))).toBe("session_busy");
    expect(readConflictReason(new ApiError(409, "conflict", "clash", { reason: "idempotency_key_conflict" }))).toBe("idempotency_key_conflict");
    expect(readConflictReason(new ApiError(409, "conflict", "branch busy", { reason: "worktree_branch_busy" }))).toBe("worktree_branch_busy");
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

  it("handles per-parameter stale capability recovery reactively without cross-param resets, escalation, or draft loss", async () => {
    const app = createAppStores({ api: makeMockApi() });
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

    // Locked attempt ignores per-param clears
    const { store: lockedStore } = createStore({
      api: {
        createSession: vi
          .fn<ZavodApi["createSession"]>()
          .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "drop")),
      },
    });
    lockedStore.setNodeId("work-mac");
    lockedStore.setText("Locked draft");
    await lockedStore.submit();
    const draftBefore = lockedStore.draft;
    lockedStore.setModelId(null);
    lockedStore.setThinkingLevel(null);
    lockedStore.setPermissionMode(null);
    expect(lockedStore.draft).toBe(draftBefore);
  });

  it("completes and navigates cleanly when intake returns dispatching and auto-derives initial title when blank", async () => {
    const createSession = mockCreateSession("sess-dispatching");
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockImplementationOnce(async (_n, _s, key) =>
        inputAck(key, {
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
        }),
      );

    const { store } = createStore({
      api: { createSession, submitInput },
    });
    store.setNodeId("work-mac");
    store.setText("Проверь выбор проекта\n\nСделай его быстрее");

    const res = await store.submit();
    expect(res).toEqual({
      kind: "completed",
      target: { nodeId: "work-mac", sessionId: "sess-dispatching" },
      shouldNavigate: true,
      deliveryState: "dispatching",
    });
    expect(store.attempt).toBeNull();
    expect(store.draft.text).toBe("");
    expect(createSession).toHaveBeenCalledWith(
      "work-mac",
      expect.any(String),
      expect.objectContaining({ title: "Проверь выбор проекта" }),
    );
  });

  it("includes trimmed worktreeBranch in CreateSessionRequest when projects are selected and clears it when projects are emptied", async () => {
    const createSession = mockCreateSession("sess-wt");
    const submitInput = mockSubmitInput();
    const { store } = createStore({
      api: { createSession, submitInput },
    });
    store.setNodeId("work-mac");
    store.setProjectPaths(["/srv/repo-a", "/srv/repo-b"]);
    store.setWorktreeBranch("  feat/multi-wt  ");
    store.setText("Start in worktrees");

    const res = await store.submit();
    expect(res.kind).toBe("completed");
    expect(createSession).toHaveBeenCalledWith(
      "work-mac",
      expect.any(String),
      expect.objectContaining({
        projectPaths: ["/srv/repo-a", "/srv/repo-b"],
        worktreeBranch: "feat/multi-wt",
      }),
    );
    expect(store.draft.worktreeBranch).toBe("");

    // Clearing all selected projects clears worktreeBranch as well.
    store.setProjectPaths(["/srv/repo-a"]);
    store.setWorktreeBranch("feat/temp");
    store.setProjectPaths([]);
    expect(store.draft.worktreeBranch).toBe("");
  });

  it("retries preparation with a local exception and the same draft and file", async () => {
    const createSession = mockCreateSession().mockRejectedValueOnce(
      new ApiError(400, "bad_request", "failed", undefined, {
        reason: "fetch_failed", path: "/web", message: "failed",
      }),
    );
    const putSessionUpload = mockPutUpload();
    const { store } = createStore({
      api: { createSession, putSessionUpload, submitInput: mockSubmitInput() },
    });
    store.setNodeId("work-mac");
    store.setText("Export reports");
    store.addFiles([makeFile("test", "example.txt")]);
    store.setProjectPaths(["/api", "/web"]);
    store.setWorktreeBranch("feat/export");
    store.setSyncRepos(true);
    try {
      store.setProjectBase("/api", "refs/remotes/origin/release");
      expect((await store.submit()).kind).toBe("needs_action");
      expect(store.isLaunchLocked).toBe(false);
      expect(store.preparationError?.path).toBe("/web");
      expect(store.draft.text).toBe("Export reports");
      expect(putSessionUpload).not.toHaveBeenCalled();
      store.setProjectBase("/web", "refs/heads/main");
      expect((await store.submit()).kind).toBe("completed");
      expect(createSession.mock.calls[0][1]).not.toBe(createSession.mock.calls[1][1]);
      expect(createSession.mock.calls[1][2]).toMatchObject({
        worktreeBranch: "feat/export", syncRepos: true,
        baseByProject: { "/api": "refs/remotes/origin/release", "/web": "refs/heads/main" },
      });
      expect(putSessionUpload).toHaveBeenCalledOnce();
      expect(store.draft.baseByProject).toEqual({});
    } finally {
      window.localStorage.removeItem("zavod.syncRepos.worktree");
    }
  });

  it("keeps independent sync preferences and discards out-of-scope project choices", () => {
    const { store } = createStore({});
    store.setNodeId("work-mac");
    store.setProjectPaths(["/api", "/web"]);
    store.setSyncRepos(true);
    try {
      store.setProjectBase("/api", "skip");
      store.setWorktreeBranch("feat/report");
      expect(store.syncRepos).toBe(false);
      expect(store.draft.baseByProject).toEqual({});
      store.setProjectBase("/api", "refs/heads/main");
      store.setProjectPaths(["/web"]);
      expect(store.draft.baseByProject).toEqual({});
      store.setProjectBase("/web", "refs/heads/main");
      store.setNodeId(null);
      expect(store.draft.baseByProject).toEqual({});
      expect(createStore({}).store.syncRepos).toBe(true);
    } finally {
      window.localStorage.removeItem("zavod.syncRepos.checkout");
    }
  });

  it("only sends working-copy exclusions while sync is enabled", async () => {
    const createSession = mockCreateSession().mockRejectedValue(
      new ApiError(400, "bad_request", "failed", undefined, {
        reason: "dirty", path: "/web", message: "failed", updated: ["/api"],
      }),
    );
    const { store } = createStore({ api: { createSession } });
    store.setNodeId("work-mac");
    store.setText("Inspect projects");
    store.setProjectPaths(["/api", "/web"]);
    store.setSyncRepos(true);
    try {
      await store.submit();
      expect(store.preparationError?.updated).toEqual(["/api"]);
      store.setProjectBase("/web", "skip");
      await store.submit();
      expect(createSession.mock.calls[1][2]).toMatchObject({
        syncRepos: true, baseByProject: { "/web": "skip" },
      });
      store.setSyncRepos(false);
      await store.submit();
      expect(createSession.mock.calls[2][2]).not.toHaveProperty("syncRepos");
      expect(createSession.mock.calls[2][2]).not.toHaveProperty("baseByProject");
    } finally {
      window.localStorage.removeItem("zavod.syncRepos.checkout");
    }
  });

  it("unlocks the draft and branch input on 409 worktree_branch_busy without locking into key-conflict recovery", async () => {
    const createSession = vi
      .fn<ZavodApi["createSession"]>()
      .mockRejectedValueOnce(
        new ApiError(409, "conflict", "branch already checked out", {
          reason: "worktree_branch_busy",
        }),
      );
    const { store } = createStore({ api: { createSession } });
    store.setNodeId("work-mac");
    store.setProjectPaths(["/srv/repo-a"]);
    store.setWorktreeBranch("feat/busy");
    store.setText("Run in worktree");

    const res = await store.submit();
    expect(res.kind).toBe("needs_action");
    expect(res.kind === "needs_action" ? res.reason : "").toContain("Ветка уже открыта");
    expect(store.attempt).toBeNull();
    expect(store.isLaunchLocked).toBe(false);
    expect(store.draft.worktreeBranch).toBe("feat/busy");
    expect(store.draft.text).toBe("Run in worktree");

    // User can immediately change the branch name because launch is unlocked.
    store.setWorktreeBranch("feat/free");
    expect(store.draft.worktreeBranch).toBe("feat/free");
  });

  it("reconciles serviceTier across Codex model switches in both draft and active session patching", async () => {
    const codexCap: Capabilities = {
      harness: "codex",
      availability: "ready",
      defaultModelId: "gpt-6.2-sol",
      defaultThinkingLevel: "medium",
      defaultServiceTier: "priority",
      models: [
        {
          id: "gpt-6.2-sol",
          displayName: "GPT-6.2-Sol",
          thinkingLevels: ["medium", "high"],
          defaultServiceTier: "default",
          serviceTiers: [
            { id: "priority", name: "Fast", description: "2x speed" },
            { id: "ultrafast", name: "Ultrafast", description: "Fastest" },
          ],
        },
        {
          id: "gpt-6.3-astra",
          displayName: "GPT-6.3-Astra",
          thinkingLevels: ["high"],
          defaultServiceTier: "default",
          serviceTiers: [
            { id: "priority", name: "Fast", description: "2x speed" },
          ],
        },
        {
          id: "gpt-5.3-mini",
          displayName: "GPT-5.3-Mini",
          thinkingLevels: ["low"],
        },
      ],
      permissionModes: ["on-request"],
      permissionModeKinds: { "on-request": "workspace_on_request" },
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "written_to_stdin",
    };

    const node: NodeInfo = {
      nodeId: "work-mac",
      name: "Work Mac",
      role: "local",
      state: "online",
      capabilities: [codexCap],
    };
    const createSession = mockCreateSession("sess-tier-1");
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockImplementation(async (_n, _s, key) => inputAck(key));

    const { store } = createStore({
      nodes: { "work-mac": node },
      api: { createSession, submitInput },
    });
    store.setNodeId("work-mac");
    expect(store.draft.modelId).toBe("gpt-6.2-sol");
    expect(store.draft.serviceTier).toBe("priority");

    // Pick ultrafast on gpt-6.2-sol, then switch to gpt-6.3-astra (only priority + default).
    store.setServiceTier("ultrafast");
    expect(store.draft.serviceTier).toBe("ultrafast");

    store.setModelId("gpt-6.3-astra");
    expect(store.draft.modelId).toBe("gpt-6.3-astra");
    expect(store.draft.serviceTier).toBe("priority");

    // Switch to a model without serviceTiers -> clears serviceTier to null.
    store.setModelId("gpt-5.3-mini");
    expect(store.draft.serviceTier).toBeNull();

    // Switch back to gpt-6.2-sol, select explicit Standard ("default"), and verify CreateSessionRequest sends it.
    store.setModelId("gpt-6.2-sol");
    store.setServiceTier("default");
    store.setText("Run with explicit standard speed");
    const res = await store.submit();
    expect(res.kind).toBe("completed");
    expect(createSession.mock.calls[0][2]).toMatchObject({
      harness: "codex",
      modelId: "gpt-6.2-sol",
      serviceTier: "default",
    });

    // Active session model switch reconciles incompatible serviceTier in the same PATCH.
    const controller = new SessionParamController();
    const patchSessionFor = vi.fn().mockResolvedValue({ ok: true });
    const fakeSessionStore = {
      activeNodeId: "work-mac",
      activeSessionId: "sess-1",
      session: {
        id: "sess-1",
        modelId: "gpt-6.2-sol",
        thinkingLevel: "high",
        serviceTier: "ultrafast",
        permissionMode: "on-request",
      },
      getCursor: () => ({ nodeEpoch: "e1", seq: 1 }),
      patchSessionFor,
    } as unknown as SessionStore;

    await controller.patch(
      fakeSessionStore,
      { nodeId: "work-mac", sessionId: "sess-1" },
      "modelId",
      "gpt-6.3-astra",
      {
        canWrite: true,
        capabilities: codexCap,
        currentModelId: "gpt-6.2-sol",
        currentServiceTier: "ultrafast",
      },
    );
    expect(patchSessionFor).toHaveBeenNthCalledWith(1, "work-mac", "sess-1", {
      modelId: "gpt-6.3-astra",
      serviceTier: "priority",
    });

    await controller.patch(
      fakeSessionStore,
      { nodeId: "work-mac", sessionId: "sess-1" },
      "modelId",
      "gpt-5.3-mini",
      {
        canWrite: true,
        capabilities: codexCap,
        currentModelId: "gpt-6.3-astra",
        currentServiceTier: "priority",
      },
    );
    expect(patchSessionFor).toHaveBeenNthCalledWith(2, "work-mac", "sess-1", {
      modelId: "gpt-5.3-mini",
      serviceTier: "",
    });
  });
});

describe("FirstSendStore reload attempt link and upload cancellation", () => {
  function createMemorySessionStorage(): FirstSendStorage & { dump(): string | null } {
    const map = new Map<string, string>();
    return {
      getItem: (k) => map.get(k) ?? null,
      setItem: (k, v) => {
        map.set(k, v);
      },
      removeItem: (k) => {
        map.delete(k);
      },
      dump: () => map.get(FIRST_SEND_DRAFT_STORAGE_KEY) ?? null,
    };
  }

  it("persists metadata-only attempt link before createSession, after sessionId, and before submitInput, then clears on completion, reset, and abandon", async () => {
    const storage = createMemorySessionStorage();
    const createGate = deferred<{ commandId: string; created: boolean; session: Session }>();
    const inputGate = deferred<SubmitInputResult>();
    const observedSnapshots: Array<Record<string, unknown> | null> = [];
    const readStored = () => {
      const raw = storage.dump();
      return raw ? (JSON.parse(raw) as Record<string, unknown>) : null;
    };

    const createSession = vi.fn<ZavodApi["createSession"]>(async () => {
      observedSnapshots.push(readStored());
      return createGate.promise;
    });
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async () => {
      observedSnapshots.push(readStored());
      return inputGate.promise;
    });

    const node = makeNode("work-mac", { nodeEpoch: "epoch-7" });
    let seq = 0;
    const store = new FirstSendStore({
      api: makeMockApi({ createSession, submitInput }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      generateId: () => `cmd-${++seq}`,
      storage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-7" }),
    });
    store.setNodeId("work-mac");
    store.setText("First prompt text");
    const submitPromise = store.submit();

    // 1. Persisted BEFORE createSession resolves: has createCommandId, no second copy of text inside attempt.
    await vi.waitFor(() => expect(createSession).toHaveBeenCalledTimes(1));
    expect(observedSnapshots[0]?.attempt).toEqual({
      nodeId: "work-mac",
      nodeEpoch: "epoch-7",
      createCommandId: "cmd-1",
      sessionId: null,
      attachmentIds: [],
      inputCommandId: null,
    });
    expect(Object.keys(observedSnapshots[0]?.attempt as Record<string, unknown>)).not.toContain("text");

    // 2. After createSession resolves and BEFORE submitInput resolves: has both sessionId and inputCommandId.
    createGate.resolve({
      commandId: "cmd-1",
      created: true,
      session: {
        id: "sess-link-1",
        title: "First prompt",
        harness: "codex",
        workspaceDir: "/tmp/s1",
        status: "idle",
        hasUncertain: false,
        queuePaused: false,
        sandboxRestartRequired: false,
        updatedAt: "2026-12-06T00:00:00Z",
        createdAt: "2026-12-06T00:00:00Z",
      },
    });
    await vi.waitFor(() => expect(submitInput).toHaveBeenCalledTimes(1));
    expect(observedSnapshots[1]?.attempt).toEqual({
      nodeId: "work-mac",
      nodeEpoch: "epoch-7",
      createCommandId: "cmd-1",
      sessionId: "sess-link-1",
      attachmentIds: [],
      inputCommandId: "cmd-2",
    });

    // 3. On completion, persisted draft & attempt link are cleared.
    inputGate.resolve(inputAck("cmd-2"));
    expect((await submitPromise).kind).toBe("completed");
    expect(storage.dump()).toBeNull();

    // 4. Abandon clears attempt link while keeping draft; reset clears everything.
    const failingCreate = vi
      .fn<ZavodApi["createSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "drop"));
    const store2 = new FirstSendStore({
      api: makeMockApi({ createSession: failingCreate }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      generateId: () => `cmd-${++seq}`,
      storage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-7" }),
    });
    store2.setNodeId("work-mac");
    store2.setText("Keep after abandon");
    expect((await store2.submit()).kind).toBe("needs_action");
    expect(readStored()?.attempt).toBeTruthy();

    expect(store2.abandonAttempt()).toBe(true);
    expect(readStored()?.attempt).toBeUndefined();
    expect((readStored()?.draft as Record<string, unknown>)?.text).toBe("Keep after abandon");

    store2.reset();
    expect(storage.dump()).toBeNull();
  });

  it("reconciles restored attempts across create, upload, and input reload points without auto-send or auto-recreate on 404", async () => {
    const node = makeNode("work-mac", { nodeEpoch: "epoch-9" });

    // 1. Legacy JSON without attempt parses cleanly without locking form.
    const legacyStorage = createMemorySessionStorage();
    legacyStorage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({ draft: { text: "Legacy draft", nodeId: "work-mac" }, pendingAttachmentNames: [] }),
    );
    const legacyStore = new FirstSendStore({
      api: makeMockApi(),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: legacyStorage,
    });
    expect(legacyStore.draft.text).toBe("Legacy draft");
    expect(legacyStore.attempt).toBeNull();
    expect(legacyStore.needsRestoredReconciliation).toBe(false);

    // 2. Reload before create response + uploads: verifies create receipt, checks uploads via GET (zero PUT), and allows explicit continue without duplicate create.
    const uploadStorage = createMemorySessionStorage();
    uploadStorage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Resume after reload", nodeId: "work-mac", harness: "codex" },
        pendingAttachmentNames: ["confirmed.txt", "missing.txt"],
        attempt: {
          nodeId: "work-mac",
          nodeEpoch: "epoch-9",
          createCommandId: "cmd-create-1",
          sessionId: null,
          attachmentIds: ["att-ok", "att-404"],
          inputCommandId: null,
        },
      }),
    );
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>();
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>(async (_n, _s, attId) => {
      if (attId === "att-ok") {
        return makeRef("att-ok", "confirmed.txt");
      }
      throw new ApiError(404, "not_found", "not uploaded");
    });
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, cmdId) => inputAck(cmdId));
    const lookupReceipt = vi.fn<(addr: IntakeAddress) => Promise<IntakeReceipt | undefined>>(async (addr) => ({
      ...addr,
      operation: "create_session",
      sessionId: "sess-restored-1",
      state: "applied",
      replayed: false,
    }));

    const restored = new FirstSendStore({
      api: makeMockApi({ createSession, putSessionUpload, getSessionUpload, submitInput }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: uploadStorage,
      lookupReceipt,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
    });
    expect(restored.attempt?.restored).toBe(true);
    expect(restored.needsRestoredReconciliation).toBe(true);
    // Blind submit is locked while restored attempt exists.
    expect((await restored.submit()).kind).toBe("needs_action");
    expect(createSession).not.toHaveBeenCalled();

    const recon = await restored.reconcileRestoredAttempt();
    expect(recon).toMatchObject({ kind: "needs_action", sessionId: "sess-restored-1" });
    expect(restored.attempt?.sessionId).toBe("sess-restored-1");
    expect(restored.files.find((f) => f.attachmentId === "att-ok")).toMatchObject({
      status: "accepted",
      file: null,
      ref: { id: "att-ok", name: "confirmed.txt" },
    });
    expect(restored.files.find((f) => f.attachmentId === "att-404")).toMatchObject({
      status: "failed",
      file: null,
      restoredName: "missing.txt",
    });
    // Preserves per-slot attachment names in sessionStorage across subsequent reloads.
    expect(JSON.parse(uploadStorage.dump() ?? "{}").pendingAttachmentNames).toEqual([
      "confirmed.txt",
      "missing.txt",
    ]);
    expect(putSessionUpload).not.toHaveBeenCalled();
    expect(submitInput).not.toHaveBeenCalled();

    // Remove the missing attachment and explicitly continue -> zero duplicate create or PUT for att-ok!
    expect(restored.removeFile("att-404")).toBe(true);
    const cont = await restored.continueAttempt();
    expect(cont.kind).toBe("completed");
    expect(createSession).not.toHaveBeenCalled();
    expect(putSessionUpload).not.toHaveBeenCalled();
    expect(submitInput).toHaveBeenCalledTimes(1);
    expect(submitInput.mock.calls[0][1]).toBe("sess-restored-1");
    expect(submitInput.mock.calls[0][3].attachments?.map((a) => a.id)).toEqual(["att-ok"]);

    // 3. Reload after input already delivered: shows confirmed session and blocks duplicate send.
    const postInputStorage = createMemorySessionStorage();
    postInputStorage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Already sent", nodeId: "work-mac" },
        pendingAttachmentNames: [],
        attempt: {
          nodeId: "work-mac",
          nodeEpoch: "epoch-9",
          createCommandId: "cmd-create-2",
          sessionId: "sess-restored-2",
          attachmentIds: [],
          inputCommandId: "cmd-input-2",
        },
      }),
    );
    const submitInput2 = vi.fn<ZavodApi["submitInput"]>();
    const restoredAfterInput = new FirstSendStore({
      api: makeMockApi({ submitInput: submitInput2 }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: postInputStorage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
      lookupReceipt: async (addr) =>
        addr.commandId === "cmd-create-2"
          ? {
              ...addr,
              operation: "create_session",
              sessionId: "sess-restored-2",
              state: "applied",
              replayed: false,
            }
          : {
              ...addr,
              operation: "submit_input",
              sessionId: "sess-restored-2",
              state: "applied",
              replayed: false,
              deliveryAttemptId: "att-2",
              deliveryState: "delivered",
            },
    });
    const afterInputRes = await restoredAfterInput.reconcileRestoredAttempt();
    expect(afterInputRes).toMatchObject({
      kind: "completed",
      target: { nodeId: "work-mac", sessionId: "sess-restored-2" },
      deliveryState: "delivered",
    });
    expect(restoredAfterInput.attempt).toBeNull();
    expect(restoredAfterInput.draft.text).toBe("");
    expect(submitInput2).not.toHaveBeenCalled();
    expect(postInputStorage.dump()).toBeNull();

    // 4. Negative controls: 404 on create lookup NEVER recreates; 409 epoch conflict and unknown node require explicit choice.
    const makeRestoredCase = (
      lookup: (addr: IntakeAddress) => Promise<IntakeReceipt | undefined>,
      nodeLookup: (id: string) => NodeInfo | undefined = (id) => (id === "work-mac" ? node : undefined),
    ) => {
      const s = createMemorySessionStorage();
      s.setItem(
        FIRST_SEND_DRAFT_STORAGE_KEY,
        JSON.stringify({
          draft: { text: "Never auto-recreate", nodeId: "work-mac" },
          pendingAttachmentNames: [],
          attempt: {
            nodeId: "work-mac",
            nodeEpoch: "epoch-9",
            createCommandId: "cmd-create-neg",
            sessionId: null,
            attachmentIds: [],
            inputCommandId: null,
          },
        }),
      );
      const createSpy = vi.fn<ZavodApi["createSession"]>();
      const store = new FirstSendStore({
        api: makeMockApi({ createSession: createSpy }),
        getNode: nodeLookup,
        storage: s,
        lookupReceipt: lookup,
        getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
      });
      return { store, createSpy };
    };

    const notFoundCase = makeRestoredCase(async () => {
      throw new ApiError(404, "not_found", "missing");
    });
    await notFoundCase.store.reconcileRestoredAttempt();
    expect(notFoundCase.store.attempt?.reconciliationState).toBe("needs_choice");
    expect(notFoundCase.createSpy).not.toHaveBeenCalled();
    expect((await notFoundCase.store.continueAttempt()).kind).toBe("needs_action");
    expect(notFoundCase.createSpy).not.toHaveBeenCalled();

    const conflictCase = makeRestoredCase(async () => {
      throw new ApiError(409, "conflict", "stale epoch");
    });
    await conflictCase.store.reconcileRestoredAttempt();
    expect(conflictCase.store.attempt?.reconciliationState).toBe("needs_choice");
    expect(conflictCase.createSpy).not.toHaveBeenCalled();

    const missingNodeCase = makeRestoredCase(
      async () => undefined,
      () => undefined,
    );
    await missingNodeCase.store.reconcileRestoredAttempt();
    expect(missingNodeCase.store.attempt?.reconciliationState).toBe("needs_choice");
    expect(missingNodeCase.createSpy).not.toHaveBeenCalled();
  });

  it("cancels an in-flight first-send upload via AbortSignal and reconciles via GET without blind re-upload", async () => {
    const node = makeNode("work-mac", { nodeEpoch: "epoch-1" });
    let capturedSignal: AbortSignal | undefined;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      (_n, _s, _id, _file, options) =>
        new Promise((_resolve, reject) => {
          capturedSignal = options?.signal;
          options?.signal?.addEventListener("abort", () => {
            reject(new ApiError(0, "network_error", "aborted"));
          });
        }),
    );
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>(async (_n, _s, id) =>
      makeRef(id, "big.bin"),
    );

    const store = new FirstSendStore({
      api: makeMockApi({
        createSession: mockCreateSession("sess-up-cancel"),
        putSessionUpload,
        getSessionUpload,
        submitInput: mockSubmitInput(),
      }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: null,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-1" }),
    });
    store.setNodeId("work-mac");
    store.setText("Upload then cancel");
    store.addFiles([makeFile("binary", "big.bin")]);
    const fileId = store.files[0].attachmentId;

    const submitPromise = store.submit();
    await vi.waitFor(() => expect(putSessionUpload).toHaveBeenCalledTimes(1));
    expect(store.files[0].status).toBe("uploading");
    expect(capturedSignal?.aborted).toBe(false);

    expect(store.cancelUpload(fileId)).toBe(true);
    expect(capturedSignal?.aborted).toBe(true);

    const result = await submitPromise;
    expect(result).toMatchObject({
      kind: "needs_action",
      reason: UPLOAD_CANCELED_MESSAGE,
      sessionId: "sess-up-cancel",
    });
    expect(store.files[0]).toMatchObject({
      status: "uncertain",
      issue: { message: UPLOAD_CANCELED_MESSAGE },
    });

    // Explicit reconcile confirms via GET without issuing a second PUT.
    expect(await store.reconcileFile(fileId)).toBe(true);
    expect(getSessionUpload).toHaveBeenCalledTimes(1);
    expect(putSessionUpload).toHaveBeenCalledTimes(1);
    expect(store.files[0].status).toBe("accepted");
  });

  it("keeps restored attachment names aligned across removals, reloads, abandon, and unnamed slots", async () => {
    const node = makeNode("work-mac", { nodeEpoch: "epoch-9" });
    const storage = createMemorySessionStorage();
    storage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Two files", nodeId: "work-mac", harness: "codex" },
        pendingAttachmentNames: ["first.txt", "second.txt"],
        attempt: {
          nodeId: "work-mac",
          nodeEpoch: "epoch-9",
          createCommandId: "cmd-create-align",
          sessionId: "sess-align",
          attachmentIds: ["att-1", "att-2"],
          inputCommandId: null,
        },
      }),
    );

    const store1 = new FirstSendStore({
      api: makeMockApi({
        getSessionUpload: async (_n, _s, id) => {
          if (id === "att-1") return makeRef("att-1", "first.txt");
          throw new ApiError(404, "not_found", "missing");
        },
      }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
    });
    await store1.reconcileRestoredAttempt();

    // Removing the leading slot must keep "second.txt" bound to att-2 in memory and storage.
    expect(store1.removeFile("att-1")).toBe(true);
    expect(store1.files.find((f) => f.attachmentId === "att-2")?.restoredName).toBe("second.txt");
    expect(JSON.parse(storage.dump() ?? "{}")).toMatchObject({
      pendingAttachmentNames: ["second.txt"],
      attempt: { attachmentIds: ["att-2"] },
    });

    // Reloading after removing att-1 preserves att-2's own filename without shifting.
    const store2 = new FirstSendStore({
      api: makeMockApi({
        getSessionUpload: async () => {
          throw new ApiError(0, "network_error", "temporary drop");
        },
      }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
    });
    expect(store2.files).toHaveLength(1);
    expect(store2.files[0]).toMatchObject({ attachmentId: "att-2", restoredName: "second.txt" });
    await store2.reconcileRestoredAttempt();
    expect(store2.files[0]).toMatchObject({
      attachmentId: "att-2",
      status: "uncertain",
      restoredName: "second.txt",
    });

    // Removing the last restored file must persist [] and never resurrect "second.txt".
    expect(store2.acknowledgeAndRemoveFile("att-2")).toBe(true);
    expect(JSON.parse(storage.dump() ?? "{}")).toMatchObject({
      pendingAttachmentNames: [],
      attempt: { attachmentIds: [] },
    });
    expect(store2.abandonAttempt({ clearDraft: false })).toBe(true);
    expect(store2.pendingAttachmentNames).toEqual([]);
    expect(JSON.parse(storage.dump() ?? "{}").pendingAttachmentNames).toEqual([]);

    // Removing an attachment during needs_choice must not be resurrected by a subsequent recheck.
    const recheckStorage = createMemorySessionStorage();
    recheckStorage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Recheck after removal", nodeId: "work-mac", harness: "codex" },
        pendingAttachmentNames: ["first.txt", "second.txt"],
        attempt: {
          nodeId: "work-mac",
          nodeEpoch: "epoch-9",
          createCommandId: "cmd-create-recheck",
          sessionId: null,
          attachmentIds: ["att-1", "att-2"],
          inputCommandId: null,
        },
      }),
    );
    let createState: "accepted" | "applied" = "accepted";
    const recheckStore = new FirstSendStore({
      api: makeMockApi({
        getSessionUpload: async (_n, _s, id) =>
          makeRef(id, id === "att-1" ? "first.txt" : "second.txt"),
      }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: recheckStorage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
      lookupReceipt: async (addr) => ({
        ...addr,
        operation: "create_session",
        sessionId: createState === "applied" ? "sess-recheck" : undefined,
        state: createState,
        replayed: false,
      }),
    });
    await recheckStore.reconcileRestoredAttempt();
    expect(recheckStore.attempt?.reconciliationState).toBe("needs_choice");
    expect(recheckStore.acknowledgeAndRemoveFile("att-1")).toBe(true);
    expect(JSON.parse(recheckStorage.dump() ?? "{}")).toMatchObject({
      pendingAttachmentNames: ["second.txt"],
      attempt: { attachmentIds: ["att-2"] },
    });
    createState = "applied";
    await recheckStore.reconcileRestoredAttempt();
    expect(recheckStore.files.find((f) => f.attachmentId === "att-1")?.status).toBe("removed");
    expect(recheckStore.files.find((f) => f.attachmentId === "att-2")?.status).toBe("accepted");
    expect(JSON.parse(recheckStorage.dump() ?? "{}")).toMatchObject({
      pendingAttachmentNames: ["second.txt"],
      attempt: { attachmentIds: ["att-2"] },
    });

    // Abandoning a restored attempt with both a lost restored file and a live local file keeps both names in storage.
    const mixedStorage = createMemorySessionStorage();
    mixedStorage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Mixed abandon", nodeId: "work-mac", harness: "codex" },
        pendingAttachmentNames: ["confirmed.txt", "missing.txt"],
        attempt: {
          nodeId: "work-mac",
          nodeEpoch: "epoch-9",
          createCommandId: "cmd-create-mixed",
          sessionId: "sess-mixed",
          attachmentIds: ["att-ok", "att-404"],
          inputCommandId: null,
        },
      }),
    );
    const mixedStore = new FirstSendStore({
      api: makeMockApi({
        getSessionUpload: async (_n, _s, id) => {
          if (id === "att-ok") return makeRef("att-ok", "confirmed.txt");
          throw new ApiError(404, "not_found", "missing");
        },
      }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: mixedStorage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
    });
    await mixedStore.reconcileRestoredAttempt();
    expect(mixedStore.replaceFile("att-404", makeFile("new", "replacement.txt"))).toBe(true);
    expect(mixedStore.abandonAttempt({ clearDraft: false })).toBe(true);
    expect(mixedStore.pendingAttachmentNames).toEqual(["confirmed.txt"]);
    expect(mixedStore.files.map((f) => f.file?.name)).toEqual(["replacement.txt"]);
    expect(JSON.parse(mixedStorage.dump() ?? "{}").pendingAttachmentNames).toEqual([
      "confirmed.txt",
      "replacement.txt",
    ]);

    // An unnamed leading slot ahead of a named slot must not shift names on reload.
    const sparseStorage = createMemorySessionStorage();
    sparseStorage.setItem(
      FIRST_SEND_DRAFT_STORAGE_KEY,
      JSON.stringify({
        draft: { text: "Sparse names", nodeId: "work-mac", harness: "codex" },
        pendingAttachmentNames: ["", "confirmed.txt"],
        attempt: {
          nodeId: "work-mac",
          nodeEpoch: "epoch-9",
          createCommandId: "cmd-create-sparse",
          sessionId: "sess-sparse",
          attachmentIds: ["att-unnamed", "att-named"],
          inputCommandId: null,
        },
      }),
    );
    const sparseStore = new FirstSendStore({
      api: makeMockApi(),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: sparseStorage,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-9" }),
    });
    expect(sparseStore.files[0].restoredName).toBeUndefined();
    expect(sparseStore.files[1].restoredName).toBe("confirmed.txt");
  });

  it("fails fast before POST /sessions when inline images exceed budget and clears notice on removal", async () => {
    const node = makeNode("work-mac", { nodeEpoch: "epoch-1" });
    const createSession = vi.fn(mockCreateSession("must-not-create"));
    const putSessionUpload = vi.fn(mockPutUpload());
    const store = new FirstSendStore({
      api: makeMockApi({ createSession, putSessionUpload, submitInput: mockSubmitInput() }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: null,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-1" }),
      optimizeImage: async (file) => file,
    });
    store.setNodeId("work-mac");
    store.setText("Analyze huge screenshot");

    const hugeImage = new File([new Uint8Array(11 * 1024 * 1024)], "huge.png", {
      type: "image/png",
    });
    store.addFiles([hugeImage]);

    const res = await store.submit();
    expect(res.kind).toBe("invalid");
    if (res.kind === "invalid") {
      expect(res.reason).toContain("huge.png");
      expect(res.reason).toContain("10 МБ");
    }
    expect(store.attempt).toBeNull();
    expect(store.activity).toBe("idle");
    expect(store.recoveryNotice).toBeNull();
    expect(createSession).not.toHaveBeenCalled();
    expect(putSessionUpload).not.toHaveBeenCalled();

    // Removing the offending file leaves draft clean without stale notices.
    expect(store.removeFile(store.files[0].attachmentId)).toBe(true);
    expect(store.recoveryNotice).toBeNull();

    // Total > 48 MiB across 5 images also fails fast without creating a session.
    const tenMb = new Uint8Array(10 * 1024 * 1024);
    store.addFiles([
      new File([tenMb], "1.png", { type: "image/png" }),
      new File([tenMb], "2.png", { type: "image/png" }),
      new File([tenMb], "3.png", { type: "image/png" }),
      new File([tenMb], "4.png", { type: "image/png" }),
      new File([tenMb], "5.png", { type: "image/png" }),
    ]);
    const totalRes = await store.submit();
    expect(totalRes.kind).toBe("invalid");
    if (totalRes.kind === "invalid") {
      expect(totalRes.reason).toContain("50.0 МБ");
      expect(totalRes.reason).toContain("48 МБ");
    }
    expect(store.attempt).toBeNull();
    expect(store.activity).toBe("idle");
    expect(createSession).not.toHaveBeenCalled();
  });

  it("optimizes oversized PNGs before budget check and uploads the compressed JPEG with preserved attachmentId", async () => {
    const node = makeNode("work-mac", { nodeEpoch: "epoch-1" });
    const createSession = vi.fn(mockCreateSession("sess-opt"));
    const uploadedFiles: Array<{ id: string; name: string; type: string; size: number }> = [];
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, _s, attachmentId, file) => {
        uploadedFiles.push({
          id: attachmentId,
          name: file.name,
          type: file.type,
          size: file.size,
        });
        return makeRef(attachmentId, file.name);
      },
    );
    const optimizeImage = vi.fn(async (file: File) => {
      if (file.type === "image/png") {
        return new File([new Uint8Array(300 * 1024)], "retina.jpg", {
          type: "image/jpeg",
        });
      }
      return file;
    });
    const store = new FirstSendStore({
      api: makeMockApi({ createSession, putSessionUpload, submitInput: mockSubmitInput() }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: null,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-1" }),
      optimizeImage,
    });
    store.setNodeId("work-mac");
    store.setText("Check retina capture");
    store.addFiles([
      new File([new Uint8Array(12 * 1024 * 1024)], "retina.png", { type: "image/png" }),
    ]);
    const originalId = store.files[0].attachmentId;

    const res = await store.submit();
    expect(res.kind).toBe("completed");
    expect(optimizeImage).toHaveBeenCalledTimes(1);
    expect(createSession).toHaveBeenCalledTimes(1);
    expect(uploadedFiles).toEqual([
      {
        id: originalId,
        name: "retina.jpg",
        type: "image/jpeg",
        size: 300 * 1024,
      },
    ]);
  });

  it("re-checks newly added files during continueAttempt before uploading", async () => {
    const node = makeNode("work-mac", { nodeEpoch: "epoch-1" });
    const putSessionUpload = vi.fn(mockPutUpload());
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "Retry later"));
    const store = new FirstSendStore({
      api: makeMockApi({
        createSession: mockCreateSession("sess-cont-budget"),
        putSessionUpload,
        submitInput,
      }),
      getNode: (id) => (id === "work-mac" ? node : undefined),
      storage: null,
      getRoute: () => ({ kind: "addressed", nodeEpoch: "epoch-1" }),
      optimizeImage: async (file) => file,
    });
    store.setNodeId("work-mac");
    store.setText("Initial");
    expect((await store.submit()).kind).toBe("needs_action");
    expect(store.attempt?.sessionId).toBe("sess-cont-budget");

    store.addFiles([
      new File([new Uint8Array(11 * 1024 * 1024)], "late-huge.png", { type: "image/png" }),
    ]);
    const res = await store.continueAttempt();
    expect(res.kind).toBe("needs_action");
    if (res.kind === "needs_action") {
      expect(res.reason).toContain("late-huge.png");
      expect(res.reason).toContain("10 МБ");
    }
    expect(store.attempt?.issue?.code).toBe("payload_too_large");
    expect(putSessionUpload).not.toHaveBeenCalled();

    // Removing the oversized file clears the stale payload_too_large issue on the attempt.
    expect(store.removeFile(store.files[0].attachmentId)).toBe(true);
    expect(store.attempt?.issue).toBeNull();
  });
});
