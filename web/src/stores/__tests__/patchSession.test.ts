import { describe, expect, it, vi } from "vitest";
import { createApiClient, type Capabilities, type Session, type StreamEvent } from "../../gen/client.js";
import { ApiError, createZavodApi, type ZavodApi } from "../../lib/api.js";
import {
  getFailedEditRetryUnavailableReason,
  SessionParamController,
} from "../../lib/composerSessionParams.svelte.js";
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
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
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

    // permissionMode rejected -> disappears -> retry blocked -> returns -> explicit retry succeeds
    await ctrl.patch(store, true, "permissionMode", "never", baseCaps, "gpt-5.4");
    expect(ctrl.failedEdit).toMatchObject({ field: "permissionMode", uncertain: false });
    const narrowedCaps: Capabilities = { ...baseCaps, permissionModes: ["on-request"] };
    expect(getFailedEditRetryUnavailableReason(ctrl.failedEdit, narrowedCaps, "gpt-5.4")).toContain("never");
    expect(await ctrl.retryFailed(store, true, narrowedCaps, "gpt-5.4")).toBe(false);
    expect(patchSession).toHaveBeenCalledTimes(1);

    expect(getFailedEditRetryUnavailableReason(ctrl.failedEdit, baseCaps, "gpt-5.4")).toBeNull();
    expect(await ctrl.retryFailed(store, true, baseCaps, "gpt-5.4")).toBe(true);
    expect(patchSession).toHaveBeenCalledTimes(2);
    expect(ctrl.failedEdit).toBeNull();

    // thinkingLevel uncertain -> blocked on model change, supportsThinking: false, or missing caps; uncertain preserved
    await ctrl.patch(store, true, "thinkingLevel", "high", baseCaps, "gpt-5.4");
    expect(ctrl.failedEdit?.uncertain).toBe(true);
    expect(getFailedEditRetryUnavailableReason(ctrl.failedEdit, baseCaps, "o3")).toContain("o3");
    expect(
      getFailedEditRetryUnavailableReason(ctrl.failedEdit, { ...baseCaps, supportsThinking: false }, "gpt-5.4"),
    ).toContain("не поддерживается");
    expect(getFailedEditRetryUnavailableReason(ctrl.failedEdit, undefined, "gpt-5.4")).toContain("недоступны");
    expect(await ctrl.retryFailed(store, true, baseCaps, "o3")).toBe(false);
    expect(ctrl.failedEdit?.uncertain).toBe(true);
    expect(patchSession).toHaveBeenCalledTimes(3);

    expect(await ctrl.retryFailed(store, true, baseCaps, "gpt-5.4")).toBe(true);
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
});
