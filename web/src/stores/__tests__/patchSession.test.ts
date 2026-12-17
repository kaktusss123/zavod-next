import { describe, expect, it, vi } from "vitest";
import {
  createApiClient,
  type Capabilities,
  type Session,
  type SessionSummary,
  type StreamEvent,
} from "../../gen/client.js";
import { ApiError, createZavodApi, type ZavodApi } from "../../lib/api.js";
import {
  getFailedEditRetryUnavailableReason,
  SessionParamController,
} from "../../lib/composerSessionParams.svelte.js";
import { createAppStores } from "../app.svelte.js";
import { SessionStore } from "../session.svelte.js";

function makeSession(id: string, overrides: Partial<Session> = {}): Session {
  return {
    id,
    title: "Original",
    harness: "pi",
    workspaceDir: `/tmp/${id}`,
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    modelId: "gpt-5.4",
    thinkingLevel: "medium",
    ...overrides,
  };
}

function makeSessionEvent(seq: number, session: Session): StreamEvent {
  return {
    seq,
    sessionId: session.id,
    streamId: `stream-${session.id}`,
    createdAt: "2026-01-01T00:01:00Z",
    payload: { kind: "session", action: "updated", session },
  };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function createStore(patchSession: ZavodApi["patchSession"]): SessionStore {
  let subSeq = 0;
  const baseApi = createZavodApi(
    createApiClient({
      baseUrl: "https://hub.example",
      fetch: async () => {
        throw new Error("Unexpected API call");
      },
    }),
  );
  return new SessionStore(
    { send: () => true },
    { ...baseApi, patchSession },
    () => `sub-${++subSeq}`,
  );
}

function openWithSnapshot(
  store: SessionStore,
  nodeId: string,
  session: Session,
  seq = 10,
  nodeEpoch = "epoch-1",
): string {
  const subId = store.open(nodeId, session.id);
  store.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId: session.id,
    nodeEpoch,
    seq,
    state: {
      session,
      streams: [],
      events: [],
      queue: [],
      dialogs: [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
  return subId;
}

describe("SessionStore.patchSession authoritative WS ordering", () => {
  it("keeps WS event order across reordered HTTP responses and newer field updates", async () => {
    const p1 = deferred<Session>();
    const p2 = deferred<Session>();
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockReturnValueOnce(p1.promise)
      .mockReturnValueOnce(p2.promise);

    const store = createStore(patchSession);
    const base = makeSession("sess-1");
    const subId = openWithSnapshot(store, "node-A", base);

    const req1 = store.patchSession({ title: "First" });
    const req2 = store.patchSession({ title: "Second" });

    // Server commits req2 (seq 11), then req1 (seq 12), then a model update (seq 13).
    const at11 = makeSession("sess-1", { title: "Second" });
    const at12 = makeSession("sess-1", { title: "First" });
    const at13 = makeSession("sess-1", { title: "First", modelId: "o3", thinkingLevel: "high" });

    store.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-A",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [makeSessionEvent(11, at11), makeSessionEvent(12, at12), makeSessionEvent(13, at13)],
    });

    p1.resolve(at12);
    p2.resolve(at11);
    await expect(req1).resolves.toEqual(at12);
    await expect(req2).resolves.toEqual(at11);
    expect(store.session).toEqual(at13);
  });

  it("preserves snapshot state across resync and drops stale-epoch WS frames when a PATCH resolves late", async () => {
    const p = deferred<Session>();
    const store = createStore(vi.fn<ZavodApi["patchSession"]>().mockReturnValue(p.promise));
    const sub1 = openWithSnapshot(store, "node-A", makeSession("sess-1", { title: "Initial" }));

    const req = store.patchSession({ title: "Before reconnect" });
    store.handleFrame({
      type: "session.resync_required",
      subId: sub1,
      nodeId: "node-A",
      sessionId: "sess-1",
      reason: "epoch_changed",
    });

    const authoritative = makeSession("sess-1", { title: "Authoritative after resync" });
    store.handleFrame({
      type: "session.snapshot",
      subId: store.activeSubId!,
      nodeId: "node-A",
      sessionId: "sess-1",
      nodeEpoch: "epoch-2",
      seq: 2,
      state: {
        session: authoritative,
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    // Stale-epoch event on old subId and delayed HTTP response must both be ignored for state.
    store.handleFrame({
      type: "session.events",
      subId: sub1,
      nodeId: "node-A",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [makeSessionEvent(11, makeSession("sess-1", { title: "Old epoch" }))],
    });
    p.resolve(makeSession("sess-1", { title: "Before reconnect" }));

    await expect(req).resolves.toMatchObject({ title: "Before reconnect" });
    expect(store.session?.title).toBe("Authoritative after resync");
  });

  it("isolates delayed PATCH responses when switching to the same session ID on another node", async () => {
    const p = deferred<Session>();
    const store = createStore(vi.fn<ZavodApi["patchSession"]>().mockReturnValue(p.promise));
    openWithSnapshot(store, "node-A", makeSession("shared-id", { title: "Node A" }));

    const req = store.patchSession({ title: "Node A late" });
    openWithSnapshot(store, "node-B", makeSession("shared-id", { title: "Node B" }), 1, "epoch-b1");

    p.resolve(makeSession("shared-id", { title: "Node A late" }));
    await expect(req).resolves.toBeNull();
    expect(store.session?.title).toBe("Node B");
  });
});

describe("SessionParamController capability-gated retry", () => {
  const baseCaps: Capabilities = {
    harness: "pi",
    supportsSteer: true,
    supportsThinking: true,
    supportsNativeResume: true,
    supportsSubagents: true,
    dialogAnswerMode: "protocol_acked",
    models: [
      { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
      { id: "o3", displayName: "o3", thinkingLevels: ["medium"] },
    ],
    permissionModes: ["on-request", "never"],
    permissionModeKinds: {
      "on-request": "workspace_on_request",
      never: "unrestricted",
    },
  };

  it("blocks invalid retries across permissionMode, modelId, thinkingLevel, and missing capabilities, then re-enables when valid again", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Denied"))
      .mockResolvedValueOnce(makeSession("sess-1", { permissionMode: "never" }))
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost"))
      .mockResolvedValueOnce(makeSession("sess-1", { thinkingLevel: "high" }));

    const store = createStore(patchSession);
    openWithSnapshot(store, "node-A", makeSession("sess-1", { permissionMode: "on-request" }));
    const ctrl = new SessionParamController();
    const target = { nodeId: "node-A", sessionId: "sess-1" };
    const ctx = (capabilities: Capabilities | undefined, currentModelId: string | null) => ({
      canWrite: true,
      capabilities,
      currentModelId,
    });

    // permissionMode rejected -> disappears -> retry blocked -> returns -> explicit retry succeeds
    await ctrl.patch(store, target, "permissionMode", "never", ctx(baseCaps, "gpt-5.4"));
    const permIssue = () => ctrl.getEntry(target).permissionMode.issue;
    expect(permIssue()).toMatchObject({ field: "permissionMode", uncertain: false });
    const narrowedCaps: Capabilities = { ...baseCaps, permissionModes: ["on-request"] };
    expect(getFailedEditRetryUnavailableReason(permIssue(), narrowedCaps, "gpt-5.4")).toContain("never");
    expect(await ctrl.retryFailed(store, target, "permissionMode", ctx(narrowedCaps, "gpt-5.4"))).toBe(false);
    expect(patchSession).toHaveBeenCalledTimes(1);

    expect(getFailedEditRetryUnavailableReason(permIssue(), baseCaps, "gpt-5.4")).toBeNull();
    expect(await ctrl.retryFailed(store, target, "permissionMode", ctx(baseCaps, "gpt-5.4"))).toBe(true);
    expect(patchSession).toHaveBeenCalledTimes(2);
    expect(permIssue()).toBeNull();

    // thinkingLevel uncertain -> blocked on model change, supportsThinking: false, or missing caps; uncertain preserved
    await ctrl.patch(store, target, "thinkingLevel", "high", ctx(baseCaps, "gpt-5.4"));
    const thinkingIssue = () => ctrl.getEntry(target).thinkingLevel.issue;
    expect(thinkingIssue()?.uncertain).toBe(true);
    expect(getFailedEditRetryUnavailableReason(thinkingIssue(), baseCaps, "o3")).toContain("o3");
    expect(
      getFailedEditRetryUnavailableReason(thinkingIssue(), { ...baseCaps, supportsThinking: false }, "gpt-5.4"),
    ).toContain("не поддерживается");
    expect(getFailedEditRetryUnavailableReason(thinkingIssue(), undefined, "gpt-5.4")).toContain("недоступны");
    expect(await ctrl.retryFailed(store, target, "thinkingLevel", ctx(baseCaps, "o3"))).toBe(false);
    expect(thinkingIssue()?.uncertain).toBe(true);
    expect(patchSession).toHaveBeenCalledTimes(3);

    expect(await ctrl.retryFailed(store, target, "thinkingLevel", ctx(baseCaps, "gpt-5.4"))).toBe(true);
    expect(patchSession).toHaveBeenCalledTimes(4);

    // modelId missing from catalog is blocked at action time too
    expect(
      getFailedEditRetryUnavailableReason(
        { field: "modelId", attemptedValue: "retired", uncertain: false, message: "err" },
        baseCaps,
        "gpt-5.4",
      ),
    ).toContain("retired");
  });

  it("isolates modelId, thinkingLevel, and permissionMode issues, saved values, retries, and dismissals independently", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValueOnce(new ApiError(503, "internal_error", "Service unavailable"))
      .mockResolvedValueOnce(makeSession("sess-1", { modelId: "o3" }))
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Thinking denied"))
      .mockResolvedValueOnce(makeSession("sess-1", { permissionMode: "never" }));

    const store = createStore(patchSession);
    openWithSnapshot(
      store,
      "node-A",
      makeSession("sess-1", { permissionMode: "on-request", modelId: "gpt-5.4", thinkingLevel: "low" }),
    );
    const ctrl = new SessionParamController();
    const target = { nodeId: "node-A", sessionId: "sess-1" };
    const ctx = { canWrite: true, capabilities: baseCaps, currentModelId: "gpt-5.4" };

    // 503 on permissionMode, then successful modelId change keeps permissionMode uncertain issue
    expect(await ctrl.patch(store, target, "permissionMode", "never", ctx)).toBe(false);
    expect(await ctrl.patch(store, target, "modelId", "o3", ctx)).toBe(true);
    expect(ctrl.getEntry(target).permissionMode.issue).toMatchObject({
      field: "permissionMode",
      attemptedValue: "never",
      uncertain: true,
    });
    expect(ctrl.getEntry(target).modelId.saved).toMatchObject({ value: "o3", observed: false });
    expect(ctrl.getEntry(target).thinkingLevel.saved).toBeNull();
    expect(ctrl.getEntry(target).permissionMode.saved).toBeNull();

    // Reject thinkingLevel, then retry permissionMode successfully: thinkingLevel issue remains,
    // and permissionMode saved confirmation stays isolated from modelId and thinkingLevel
    expect(await ctrl.patch(store, target, "thinkingLevel", "high", ctx)).toBe(false);
    expect(await ctrl.retryFailed(store, target, "permissionMode", ctx)).toBe(true);
    expect(ctrl.getEntry(target).permissionMode.issue).toBeNull();
    expect(ctrl.getEntry(target).permissionMode.saved).toMatchObject({ value: "never" });
    expect(ctrl.getEntry(target).thinkingLevel.issue).toMatchObject({
      field: "thinkingLevel",
      attemptedValue: "high",
      uncertain: false,
    });

    // Dismissing thinkingLevel does not affect permissionMode saved confirmation
    ctrl.dismissFailedEdit(target, "thinkingLevel");
    expect(ctrl.getEntry(target).thinkingLevel.issue).toBeNull();
    expect(ctrl.getEntry(target).permissionMode.saved).toMatchObject({ value: "never" });
  });

  it("preserves late outcomes across A->B->A and node switches, reconciles across unrelated events and epoch changes, and drops deleted targets", async () => {
    const pAccessA = deferred<Session>();
    const pModelA = deferred<Session>();
    const pAccessNodeB = deferred<Session>();
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockReturnValueOnce(pAccessA.promise)
      .mockReturnValueOnce(pModelA.promise)
      .mockReturnValueOnce(pAccessNodeB.promise);

    const store = createStore(patchSession);
    openWithSnapshot(
      store,
      "node-A",
      makeSession("shared-id", { permissionMode: "on-request", modelId: "gpt-5.4" }),
      10,
      "epoch-1",
    );
    const ctrl = new SessionParamController();
    const targetA = { nodeId: "node-A", sessionId: "shared-id" };
    const targetB = { nodeId: "node-B", sessionId: "shared-id" };
    const ctx = { canWrite: true, capabilities: baseCaps, currentModelId: "gpt-5.4" };

    // Start two independent edits on (node-A, shared-id), then switch to (node-B, shared-id)
    const reqAccessA = ctrl.patch(store, targetA, "permissionMode", "never", ctx);
    const reqModelA = ctrl.patch(store, targetA, "modelId", "o3", ctx);

    openWithSnapshot(
      store,
      "node-B",
      makeSession("shared-id", { permissionMode: "on-request", modelId: "gpt-5.4" }),
      1,
      "epoch-b1",
    );
    const reqAccessB = ctrl.patch(store, targetB, "permissionMode", "never", ctx);

    // Late 503 and late success for node-A arrive while viewing node-B -> isolated to node-A
    pAccessA.reject(new ApiError(503, "internal_error", "Dropped"));
    pModelA.resolve(makeSession("shared-id", { modelId: "o3" }));
    await expect(reqAccessA).resolves.toBe(false);
    await expect(reqModelA).resolves.toBe(true);

    expect(ctrl.getEntry(targetB).permissionMode.issue).toBeNull();
    expect(ctrl.getEntry(targetA).permissionMode.issue).toMatchObject({
      attemptedValue: "never",
      uncertain: true,
    });
    expect(ctrl.getEntry(targetA).modelId.saved).toMatchObject({
      value: "o3",
      nodeEpoch: "epoch-1",
      observed: false,
    });

    // Unrelated WS event in same epoch does not prematurely discard unobserved saved confirmation
    ctrl.reconcileWithSession(
      targetA,
      makeSession("shared-id", { permissionMode: "on-request", modelId: "gpt-5.4" }),
      "epoch-1",
      { fromSnapshot: false },
    );
    expect(ctrl.getEntry(targetA).modelId.saved).toMatchObject({ value: "o3", observed: false });

    // Epoch change to epoch-2 with matching modelId observes it and resolves permissionMode uncertainty
    ctrl.reconcileWithSession(
      targetA,
      makeSession("shared-id", { permissionMode: "never", modelId: "o3" }),
      "epoch-2",
      { fromSnapshot: true },
    );
    expect(ctrl.getEntry(targetA).permissionMode.issue).toBeNull();
    expect(ctrl.getEntry(targetA).modelId.saved).toMatchObject({
      value: "o3",
      nodeEpoch: "epoch-2",
      observed: true,
    });

    // Epoch change to epoch-3 with superseded modelId clears stale saved confirmation
    ctrl.reconcileWithSession(
      targetA,
      makeSession("shared-id", { permissionMode: "never", modelId: "gpt-5.4" }),
      "epoch-3",
      { fromSnapshot: true },
    );
    expect(ctrl.getEntry(targetA).modelId.saved).toBeNull();
    expect(Object.keys(ctrl.entries)).toEqual(["node-B\u0000shared-id"]);

    // Clearing removed session drops in-flight response for node-B and prunes state
    ctrl.clearSessions("node-B", ["shared-id"]);
    pAccessNodeB.reject(new ApiError(403, "forbidden", "Late after delete"));
    await expect(reqAccessB).resolves.toBe(false);
    expect(ctrl.getEntry(targetB).permissionMode.issue).toBeNull();
    expect(ctrl.entries).toEqual({});
  });

  it("clears background sessionParams and invalidates late PATCH on direct delete, shell.delta, and full shell.snapshot while preserving sibling nodes, drafts, and first-send recovery", async () => {
    const [pDirect, pDelta, pSnap, pSibling] = [
      deferred<Session>(),
      deferred<Session>(),
      deferred<Session>(),
      deferred<Session>(),
    ];
    const deleteDef = deferred<{ sessionId: string; deleted: boolean }>();
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockReturnValueOnce(pDirect.promise)
      .mockReturnValueOnce(pDelta.promise)
      .mockReturnValueOnce(pSnap.promise)
      .mockReturnValueOnce(pSibling.promise);
    const deleteSession = vi
      .fn<ZavodApi["deleteSession"]>()
      .mockReturnValueOnce(deleteDef.promise);
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
      commandId,
      created: true,
      session: makeSession("sess-delta"),
    }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost"));

    const baseApi = createZavodApi(
      createApiClient({
        baseUrl: "https://hub.example",
        fetch: async () => {
          throw new Error("Unexpected API call");
        },
      }),
    );
    const app = createAppStores({
      api: { ...baseApi, patchSession, deleteSession, createSession, submitInput },
    });
    const ctx = { canWrite: true, capabilities: baseCaps, currentModelId: "gpt-5.4" };
    const makeNode = (nodeId: string, name: string, role: "local" | "node") => ({
      nodeId,
      name,
      role,
      state: "online" as const,
      supportsFirstSendRecovery: true,
      capabilities: [baseCaps],
    });
    const summary = (nodeId: string, id: string): SessionSummary => ({
      id,
      nodeId,
      title: id,
      harness: "pi",
      status: "idle",
      queuePaused: false,
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    });
    const entry = (nodeId: string, sessionId: string) =>
      app.composer.sessionParams.getEntry({ nodeId, sessionId });
    const startPatch = (
      nodeId: string,
      sessionId: string,
      field: "permissionMode" | "modelId" | "thinkingLevel",
      value: string,
    ) => app.composer.sessionParams.patch(app.session, { nodeId, sessionId }, field, value, ctx);
    const pushSnapshot = (nodeId: string, seq: number, ids: readonly string[]) => {
      app.shell.handleFrame({
        type: "shell.snapshot",
        nodeId,
        nodeEpoch: "e-a1",
        seq,
        items: ids.map((id) => summary(nodeId, id)),
      });
    };

    try {
      app.ws.status = "connected";
      app.shell.nodes = {
        "node-A": makeNode("node-A", "A", "local"),
        "node-B": makeNode("node-B", "B", "node"),
      };

      // Seed an unfinished home first-send attempt for sess-delta so shell removal must not drop it
      app.firstSend.setNodeId("node-A");
      app.firstSend.setText("Keep recovery safe");
      expect((await app.firstSend.submit()).kind).toBe("needs_action");
      expect(app.firstSend.attempt?.sessionId).toBe("sess-delta");

      const reqDirect = startPatch("node-A", "sess-direct", "permissionMode", "never");
      const reqDelta = startPatch("node-A", "sess-delta", "modelId", "o3");
      const reqSnap = startPatch("node-A", "sess-snap", "thinkingLevel", "high");
      const reqSibling = startPatch("node-B", "sess-delta", "modelId", "o3");
      app.composer.setDraftText("node-A", "sess-delta", "Keep draft on shell removal");

      // First snapshot (no prior cursor), offline status, and stale seq must not clear sessionParams
      pushSnapshot("node-A", 10, ["sess-delta", "sess-snap"]);
      expect(entry("node-A", "sess-direct").permissionMode.pending).not.toBeNull();
      app.shell.handleFrame({ type: "node.status", nodeId: "node-B", state: "offline", nodeEpoch: "e-b1" });
      pushSnapshot("node-A", 9, []);
      expect(entry("node-A", "sess-delta").modelId.pending).not.toBeNull();
      expect(entry("node-B", "sess-delta").modelId.pending).not.toBeNull();

      // 1. Direct deleteActiveSession clears sessionParams even after switching away and drops late PATCH
      openWithSnapshot(app.session, "node-A", makeSession("sess-direct"));
      const pendingDelete = app.session.deleteActiveSession();
      openWithSnapshot(app.session, "node-B", makeSession("sess-delta"), 1, "e-b1");
      deleteDef.resolve({ sessionId: "sess-direct", deleted: true });
      await expect(pendingDelete).resolves.toBe(false);
      expect(app.session.activeNodeId).toBe("node-B");
      expect(entry("node-A", "sess-direct").permissionMode.pending).toBeNull();
      pDirect.reject(new ApiError(503, "internal_error", "Late direct"));
      await expect(reqDirect).resolves.toBe(false);
      expect(entry("node-A", "sess-direct").permissionMode.issue).toBeNull();

      // 2. shell.delta keeps upserted sess-snap, clears sess-delta sessionParams, and preserves sibling, draft, and recovery
      app.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-A",
        nodeEpoch: "e-a1",
        seq: 11,
        removedIds: ["sess-delta", "sess-snap"],
        upserts: [summary("node-A", "sess-snap")],
      });
      expect(entry("node-A", "sess-delta").modelId.pending).toBeNull();
      expect(entry("node-A", "sess-snap").thinkingLevel.pending).not.toBeNull();
      expect(entry("node-B", "sess-delta").modelId.pending).not.toBeNull();
      expect(app.composer.getDraft("node-A", "sess-delta").text).toBe("Keep draft on shell removal");
      expect(app.firstSend.attempt?.sessionId).toBe("sess-delta");

      pDelta.resolve(makeSession("sess-delta", { modelId: "o3" }));
      await expect(reqDelta).resolves.toBe(false);
      expect(entry("node-A", "sess-delta").modelId.saved).toBeNull();

      // 3. Disappearance from next full shell.snapshot clears sess-snap and drops late PATCH; sibling resolves cleanly
      pushSnapshot("node-A", 12, []);
      expect(entry("node-A", "sess-snap").thinkingLevel.pending).toBeNull();
      pSnap.reject(new ApiError(403, "forbidden", "Late snap"));
      await expect(reqSnap).resolves.toBe(false);
      expect(entry("node-A", "sess-snap").thinkingLevel.issue).toBeNull();

      pSibling.resolve(makeSession("sess-delta", { modelId: "o3" }));
      await expect(reqSibling).resolves.toBe(true);
      expect(entry("node-B", "sess-delta").modelId.saved).toMatchObject({ value: "o3" });
    } finally {
      app.destroy();
    }
  });

  it("recalculates thinkingLevel and serviceTier together on modelId switch and sends empty string instead of null to clear incompatible values", async () => {
    const richCaps: Capabilities = {
      harness: "codex",
      defaultModelId: "gpt-5.4",
      defaultThinkingLevel: "medium",
      defaultServiceTier: "priority",
      models: [
        {
          id: "gpt-5.4",
          displayName: "GPT-5.4",
          thinkingLevels: ["low", "medium", "high"],
          defaultServiceTier: "default",
          serviceTiers: [
            { id: "priority", name: "Fast" },
            { id: "ultrafast", name: "Ultrafast" },
          ],
        },
        {
          id: "gpt-narrow",
          displayName: "GPT Narrow",
          thinkingLevels: ["low", "medium"],
          defaultServiceTier: "default",
          serviceTiers: [{ id: "priority", name: "Fast" }],
        },
        {
          id: "gpt-plain",
          displayName: "GPT Plain",
          thinkingLevels: [],
        },
      ],
      permissionModes: ["on-request", "never"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession("sess-1", { modelId: "gpt-plain", thinkingLevel: "", serviceTier: "" }))
      .mockResolvedValueOnce(makeSession("sess-1", { modelId: "gpt-narrow", thinkingLevel: "medium", serviceTier: "priority" }))
      .mockResolvedValueOnce(makeSession("sess-1", { modelId: "gpt-5.4", thinkingLevel: "medium", serviceTier: "priority" }))
      .mockRejectedValueOnce(new ApiError(409, "conflict", "rejected"));

    const store = createStore(patchSession);
    openWithSnapshot(
      store,
      "node-A",
      makeSession("sess-1", {
        modelId: "gpt-5.4",
        thinkingLevel: "high",
        serviceTier: "ultrafast",
      }),
    );
    const ctrl = new SessionParamController();
    const target = { nodeId: "node-A", sessionId: "sess-1" };

    // 1. Switching to a model with no thinkingLevels and no serviceTiers clears BOTH with "" (never null).
    expect(
      await ctrl.patch(store, target, "modelId", "gpt-plain", {
        canWrite: true,
        capabilities: richCaps,
        currentModelId: "gpt-5.4",
        currentThinkingLevel: "high",
        currentServiceTier: "ultrafast",
      }),
    ).toBe(true);
    expect(patchSession).toHaveBeenNthCalledWith(1, "node-A", "sess-1", {
      modelId: "gpt-plain",
      thinkingLevel: "",
      serviceTier: "",
    });
    expect(Object.values(patchSession.mock.calls[0][2])).not.toContain(null);

    // 2. Switching to a model with narrower thinkingLevels and serviceTiers recalculates both in one PATCH.
    expect(
      await ctrl.patch(store, target, "modelId", "gpt-narrow", {
        canWrite: true,
        capabilities: richCaps,
        currentModelId: "gpt-5.4",
        currentThinkingLevel: "high",
        currentServiceTier: "ultrafast",
      }),
    ).toBe(true);
    expect(patchSession).toHaveBeenNthCalledWith(2, "node-A", "sess-1", {
      modelId: "gpt-narrow",
      thinkingLevel: "medium",
      serviceTier: "priority",
    });

    // 3. Switching to a compatible model keeps existing thinkingLevel/serviceTier without redundant fields.
    expect(
      await ctrl.patch(store, target, "modelId", "gpt-5.4", {
        canWrite: true,
        capabilities: richCaps,
        currentModelId: "gpt-narrow",
        currentThinkingLevel: "medium",
        currentServiceTier: "priority",
      }),
    ).toBe(true);
    expect(patchSession).toHaveBeenNthCalledWith(3, "node-A", "sess-1", {
      modelId: "gpt-5.4",
    });

    // 4. Rejected PATCH leaves previous session settings untouched.
    expect(
      await ctrl.patch(store, target, "modelId", "gpt-plain", {
        canWrite: true,
        capabilities: richCaps,
        currentModelId: "gpt-5.4",
        currentThinkingLevel: "low",
        currentServiceTier: "priority",
      }),
    ).toBe(false);
    expect(store.session?.modelId).toBe("gpt-5.4");
    expect(store.session?.thinkingLevel).toBe("high");
    expect(store.session?.serviceTier).toBe("ultrafast");
  });
});
