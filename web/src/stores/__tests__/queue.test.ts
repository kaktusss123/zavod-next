import { describe, expect, it, vi } from "vitest";
import {
  createMemoryStorage,
  createMockApi,
} from "../../components/__tests__/shellFixtures.js";
import type { QueuedMessage, StreamEvent } from "../../gen/client.js";
import { ApiError, supportsGuardedResume, type ZavodApi } from "../../lib/api.js";
import {
  formatQueueError,
  isRestartRequiredError,
  isValidResumeCursor,
  RESTART_REQUIRED_ACTION_MESSAGE,
} from "../../lib/queuePresentation.js";
import { normalizeSubmissionError } from "../../lib/sessionSubmission.js";
import { SESSION_COMMAND_RECOVERY_STORAGE_KEY } from "../../lib/sessionCommandRecoveryStorage.js";
import { QueueStore } from "../queue.svelte.js";

function makeQueued(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-q-1",
    version: 1,
    text: "Initial text",
    state: "queued",
    createdAt: "2026-12-06T00:00:01Z",
    updatedAt: "2026-12-06T00:00:01Z",
    ...overrides,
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

const GUARDED_NODE = {
  supportsGuardedDelivery: true,
  supportsGuardedResume: true,
  supportsFirstSendRecovery: true,
};

function reconcile(
  store: QueueStore,
  queue: readonly QueuedMessage[],
  opts: {
    nodeId?: string;
    sessionId?: string;
    isFreshSnapshot?: boolean;
    isAuthoritativeQueue?: boolean;
  } = {},
): void {
  store.reconcileWithSession(
    opts.nodeId ?? "node-local",
    opts.sessionId ?? "sess-1",
    queue,
    [],
    "stream-root",
    false,
    opts.isFreshSnapshot ?? false,
    undefined,
    opts.isAuthoritativeQueue ?? true,
  );
}

describe("QueueStore event/HTTP ordering, independent edits, and promote deliveryProjection reconciliation", () => {
  it("settles edit when WS event arrives before HTTP 200 without hanging in awaiting_sync", async () => {
    const pending = deferred<QueuedMessage>();
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockReturnValueOnce(pending.promise);
    const store = new QueueStore(createMockApi({ updateQueuedMessageVersion }), {
      storage: createMemoryStorage(),
    });

    const msg = makeQueued({ id: "q-1", version: 1, text: "Original" });
    store.startEdit("node-local", "sess-1", msg);
    store.setEditText("node-local", "sess-1", "q-1", "Updated");

    const savePromise = store.saveEdit("node-local", "sess-1", "q-1", {
      node: GUARDED_NODE,
    });
    expect(store.getState("node-local", "sess-1").edits["q-1"]?.phase).toBe("submitting");

    // WS update arrives BEFORE HTTP 200 settles
    store.reconcileWithSession(
      "node-local",
      "sess-1",
      [makeQueued({ id: "q-1", version: 2, text: "Updated" })],
      [],
      "stream-root",
      false,
      false,
    );
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toBeUndefined();

    // Late HTTP 200 must NOT recreate or leave awaiting_sync
    pending.resolve(makeQueued({ id: "q-1", version: 2, text: "Updated" }));
    await savePromise;
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toBeUndefined();
  });

  it("ignores late first edit HTTP failure after early WS confirmation and never clobbers an in-flight v2 -> v3 edit", async () => {
    const firstSave = deferred<QueuedMessage>();
    const secondSave = deferred<QueuedMessage>();
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockReturnValueOnce(firstSave.promise)
      .mockReturnValueOnce(secondSave.promise);
    const onResyncFirst = vi.fn();
    const store = new QueueStore(createMockApi({ updateQueuedMessageVersion }), {
      storage: createMemoryStorage(),
    });

    const v1 = makeQueued({ id: "q-1", version: 1, text: "Version 1" });
    store.reconcileWithSession("node-local", "sess-1", [v1], [], "stream-root", false, true);
    store.startEdit("node-local", "sess-1", v1);
    store.setEditText("node-local", "sess-1", "q-1", "Version 2");
    const req1 = store.saveEdit("node-local", "sess-1", "q-1", {
      node: GUARDED_NODE,
      onRequestResync: onResyncFirst,
    });

    // Early WS confirms v2 and deletes the completed edit entry
    const v2 = makeQueued({ id: "q-1", version: 2, text: "Version 2" });
    store.reconcileWithSession("node-local", "sess-1", [v2], [], "stream-root", false, false);
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toBeUndefined();

    // User immediately starts a second edit v2 -> v3 while req1 HTTP is still in flight
    store.startEdit("node-local", "sess-1", v2);
    store.setEditText("node-local", "sess-1", "q-1", "Version 3");
    const req2 = store.saveEdit("node-local", "sess-1", "q-1", {
      node: GUARDED_NODE,
    });
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({
      baseVersion: 2,
      text: "Version 3",
      phase: "submitting",
      error: null,
    });

    // Late 502 from req1 arrives BEFORE req2 completes: must NOT clobber req2
    firstSave.reject(new ApiError(502, "peer_outcome_uncertain", "Lost v2 ack"));
    await req1;
    expect(onResyncFirst).not.toHaveBeenCalled();
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({
      baseVersion: 2,
      text: "Version 3",
      phase: "submitting",
      error: null,
    });

    // req2 finishes normally
    secondSave.resolve(makeQueued({ id: "q-1", version: 3, text: "Version 3" }));
    await req2;
    expect(store.getState("node-local", "sess-1").edits["q-1"]?.phase).toBe("awaiting_sync");

    const v3 = makeQueued({ id: "q-1", version: 3, text: "Version 3" });
    store.reconcileWithSession("node-local", "sess-1", [v3], [], "stream-root", false, false);
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toBeUndefined();
  });

  it("does not hang in awaiting_sync when edited row disappears or changes before HTTP 200 with no follow-up WS event", async () => {
    const saveDisappeared = deferred<QueuedMessage>();
    const saveCompeted = deferred<QueuedMessage>();
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockReturnValueOnce(saveDisappeared.promise)
      .mockReturnValueOnce(saveCompeted.promise);
    const store = new QueueStore(createMockApi({ updateQueuedMessageVersion }), {
      storage: createMemoryStorage(),
    });

    // Case 1: Row disappears before HTTP 200 and no subsequent WS event arrives
    const q1 = makeQueued({ id: "q-1", version: 1, text: "Original 1" });
    const q2 = makeQueued({ id: "q-2", position: 2, version: 1, text: "Original 2" });
    store.reconcileWithSession("node-local", "sess-1", [q1, q2], [], "stream-root", false, true);

    store.startEdit("node-local", "sess-1", q1);
    store.setEditText("node-local", "sess-1", "q-1", "Edited 1");
    const req1 = store.saveEdit("node-local", "sess-1", "q-1", { node: GUARDED_NODE });

    store.reconcileWithSession("node-local", "sess-1", [q2], [], "stream-root", false, false);
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({
      phase: "conflict",
      text: "Edited 1",
    });
    saveDisappeared.resolve(makeQueued({ id: "q-1", version: 2, text: "Edited 1" }));
    await req1;
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({
      phase: "conflict",
      text: "Edited 1",
    });

    // Case 2: Another client updates q-2 to v2 before HTTP 200 and no subsequent WS event arrives
    store.startEdit("node-local", "sess-1", q2);
    store.setEditText("node-local", "sess-1", "q-2", "My edit 2");
    const req2 = store.saveEdit("node-local", "sess-1", "q-2", { node: GUARDED_NODE });

    store.reconcileWithSession(
      "node-local",
      "sess-1",
      [makeQueued({ id: "q-2", position: 2, version: 2, text: "Other client 2" })],
      [],
      "stream-root",
      false,
      false,
    );
    expect(store.getState("node-local", "sess-1").edits["q-2"]).toMatchObject({
      phase: "conflict",
      text: "My edit 2",
    });
    saveCompeted.resolve(makeQueued({ id: "q-2", position: 2, version: 2, text: "My edit 2" }));
    await req2;
    expect(store.getState("node-local", "sess-1").edits["q-2"]).toMatchObject({
      phase: "conflict",
      text: "My edit 2",
    });
  });

  it("ignores late delete HTTP failure after early WS disappearance and never clobbers a newer delete attempt", async () => {
    const firstDelete = deferred<{ ok: boolean }>();
    const secondDelete = deferred<{ ok: boolean }>();
    const deleteQueuedMessageVersion = vi
      .fn<ZavodApi["deleteQueuedMessageVersion"]>()
      .mockReturnValueOnce(firstDelete.promise)
      .mockReturnValueOnce(secondDelete.promise);
    const store = new QueueStore(createMockApi({ deleteQueuedMessageVersion }), {
      storage: createMemoryStorage(),
    });

    const msg = makeQueued({ id: "q-1", version: 1 });
    const req1 = store.deleteItem("node-local", "sess-1", msg, {
      node: GUARDED_NODE,
    });
    expect(store.getState("node-local", "sess-1").deleting["q-1"]?.phase).toBe(
      "submitting",
    );

    // Item disappears via WS before HTTP responds
    store.reconcileWithSession("node-local", "sess-1", [], [], "stream-root", false, false);
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toBeUndefined();

    // Item reappears at version 2 via WS before starting a second delete attempt
    const v2 = makeQueued({ id: "q-1", version: 2 });
    store.reconcileWithSession("node-local", "sess-1", [v2], [], "stream-root", false, false);
    const req2 = store.deleteItem("node-local", "sess-1", v2, {
      node: GUARDED_NODE,
    });

    // Late failure from req1 must NOT overwrite req2
    firstDelete.reject(new ApiError(404, "not_found", "Gone"));
    await req1;
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toMatchObject({
      version: 2,
      phase: "submitting",
      error: null,
    });

    secondDelete.resolve({ ok: true });
    await req2;
    expect(store.getState("node-local", "sess-1").deleting["q-1"]?.phase).toBe(
      "awaiting_sync",
    );
  });

  it("keeps independent edits separate and reconciles uncertain edit only on a fresh snapshot for the same address", async () => {
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost"));
    const store = new QueueStore(createMockApi({ updateQueuedMessageVersion }), {
      storage: createMemoryStorage(),
    });

    const q1 = makeQueued({ id: "q-1", version: 1, text: "One" });
    const q2 = makeQueued({ id: "q-2", position: 2, version: 1, text: "Two" });
    store.reconcileWithSession("node-local", "sess-1", [q1, q2], [], "stream-root", false, true);

    store.startEdit("node-local", "sess-1", q1);
    store.setEditText("node-local", "sess-1", "q-1", "One edited");
    store.startEdit("node-local", "sess-1", q2);
    store.setEditText("node-local", "sess-1", "q-2", "Two edited");

    await store.saveEdit("node-local", "sess-1", "q-1", { node: GUARDED_NODE });
    expect(store.getState("node-local", "sess-1").edits["q-1"]?.phase).toBe("uncertain");
    expect(store.getState("node-local", "sess-1").edits["q-2"]).toMatchObject({
      phase: "editing",
      text: "Two edited",
    });

    // Incremental WS event (isFreshSnapshot=false) does NOT reconcile uncertain edit
    store.reconcileWithSession("node-local", "sess-1", [q1, q2], [], "stream-root", false, false);
    expect(store.getState("node-local", "sess-1").edits["q-1"]?.phase).toBe("uncertain");

    // Fresh snapshot for a different session does NOT touch sess-1
    store.reconcileWithSession("node-local", "sess-2", [], [], "stream-root", false, true);
    expect(store.getState("node-local", "sess-1").edits["q-1"]?.phase).toBe("uncertain");

    // Explicit fresh snapshot for sess-1 still showing v1 keeps uncertain risk (delayed PATCH can still land)
    // while preserving unsaved text and q-2
    store.reconcileWithSession("node-local", "sess-1", [q1, q2], [], "stream-root", false, true);
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({
      phase: "uncertain",
      text: "One edited",
    });
    expect(store.getMutationRisks("node-local", "sess-1")).toMatchObject([
      { kind: "queue_edit", msgId: "q-1", msgVersion: 1, status: "uncertain" },
    ]);
    expect(store.getState("node-local", "sess-1").edits["q-2"]).toMatchObject({
      phase: "editing",
      text: "Two edited",
    });

    // Once authoritative version advances to v2 with different text, uncertain risk clears -> conflict with preserved text
    reconcile(store, [makeQueued({ id: "q-1", version: 2, text: "Changed v2" }), q2]);
    expect(store.getMutationRisks("node-local", "sess-1")).toEqual([]);
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({
      phase: "conflict",
      text: "One edited",
    });
    expect(store.getState("node-local", "sess-1").edits["q-2"]).toMatchObject({
      phase: "editing",
      text: "Two edited",
    });
  });

  it("reconciles promote via deliveryProjection, ignores late HTTP ACK/receipt after history facts, blocks duplicate keys, and guards replay turn", async () => {
    const steerPending = deferred<Awaited<ReturnType<ZavodApi["steerSession"]>>>();
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockReturnValueOnce(steerPending.promise)
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>();

    let idSeq = 0;
    const store = new QueueStore(createMockApi({ steerSession, getInputReceipt }), {
      generateId: () => `cmd-${++idSeq}`,
      storage: createMemoryStorage(),
    });

    const q1 = makeQueued({ id: "q-1", version: 1, text: "Steer me" });
    const p1 = store.promote.promote("node-local", "sess-1", q1, "turn-1", {
      node: GUARDED_NODE,
    });

    // Cannot create a second key for the same (msgId, version) while active
    await store.promote.promote("node-local", "sess-1", q1, "turn-1", {
      node: GUARDED_NODE,
    });
    expect(steerSession).toHaveBeenCalledTimes(1);

    // Unambiguous history event with left_pending arrives BEFORE HTTP ACK
    const historyEvents: StreamEvent[] = [
      {
        seq: 10,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-06T00:00:10Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer me",
          inputMode: "steer",
          commandId: "cmd-1",
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 11,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-06T00:00:11Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-1",
          deliveryEvidence: "left_pending",
        },
      },
    ];
    store.promote.reconcileWithHistory("node-local", "sess-1", historyEvents, "stream-root");
    expect(store.promote.getPromotes("node-local", "sess-1")).toHaveLength(0);

    // Late HTTP ACK must NOT recreate or override history facts
    steerPending.resolve({
      commandId: "cmd-1",
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "att-1",
      deliveryState: "delivered",
    });
    await p1;
    expect(store.promote.getPromotes("node-local", "sess-1")).toHaveLength(0);

    // Second promote hits 502 -> uncertain; text-only match in history must NOT confirm it
    const q2 = makeQueued({ id: "q-2", version: 1, text: "Same text different command" });
    await store.promote.promote("node-local", "sess-1", q2, "turn-1", {
      node: GUARDED_NODE,
    });
    expect(store.promote.getPromotes("node-local", "sess-1")).toHaveLength(1);

    const unrelatedSameText: StreamEvent[] = [
      {
        seq: 12,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-06T00:00:12Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Same text different command",
          inputMode: "steer",
          commandId: "cmd-other",
          deliveryAttemptId: "att-other",
          deliveryState: "delivered",
        },
      },
    ];
    store.promote.reconcileWithHistory(
      "node-local",
      "sess-1",
      unrelatedSameText,
      "stream-root",
    );
    expect(store.promote.getPromotes("node-local", "sess-1")).toHaveLength(1);

    // Cannot create a new key for (q-2, v1) while uncertain
    await store.promote.promote("node-local", "sess-1", q2, "turn-1", {
      node: GUARDED_NODE,
    });
    expect(steerSession).toHaveBeenCalledTimes(2);

    // Cannot replay on a different active turn or different session address
    await store.promote.replay("node-local", "sess-1", "cmd-2", {
      activeRootTurnId: "turn-2",
    });
    await store.promote.replay("node-other", "sess-1", "cmd-2", {
      activeRootTurnId: "turn-1",
    });
    expect(steerSession).toHaveBeenCalledTimes(2);
  });

  it("recognizes restart_required exclusively from structured 409 conflict details.reason and scopes cleanup by address", async () => {
    const validErr = new ApiError(
      409,
      "conflict",
      "conflict: session process requires restart before accepting new input",
      { reason: "restart_required" },
    );
    expect(isRestartRequiredError(validErr)).toBe(true);
    expect(formatQueueError(validErr, "resume")).toMatchObject({
      isConflict: true,
      isRestartRequired: true,
      message: RESTART_REQUIRED_ACTION_MESSAGE,
    });
    expect(normalizeSubmissionError(validErr)).toMatchObject({
      code: "conflict",
      isUncertain: false,
      restartRequired: true,
      message: RESTART_REQUIRED_ACTION_MESSAGE,
    });

    const nonRestartErrors: unknown[] = [
      new ApiError(
        409,
        "conflict",
        "conflict: session process requires restart before accepting new input",
      ),
      new ApiError(409, "conflict", "steer_left_pending_restart_required", {
        reason: "steer_left_pending_restart_required",
      }),
      new ApiError(409, "conflict", "steer_state_uncertain_restart_required", {
        reason: "steer_state_uncertain_restart_required",
      }),
      new ApiError(409, "conflict", "busy", { reason: "session_busy" }),
      new ApiError(409, "conflict", "padded", { reason: " restart_required " }),
      new ApiError(409, "launch_superseded", "superseded", {
        reason: "restart_required",
      }),
      new ApiError(500, "conflict", "wrong status", {
        reason: "restart_required",
      }),
      new Error("conflict: session process requires restart before accepting new input"),
    ];
    for (const err of nonRestartErrors) {
      expect(isRestartRequiredError(err)).toBe(false);
      expect(formatQueueError(err, "resume").isRestartRequired).toBe(false);
      expect(Boolean(normalizeSubmissionError(err).restartRequired)).toBe(false);
    }

    // Address-scoped clearRestartRequired removes only restart_required state on the target address
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValue(validErr);
    const store = new QueueStore(createMockApi({ resumeQueueGuarded }), {
      storage: createMemoryStorage(),
    });
    const cursor = { nodeEpoch: "epoch-1", seq: 5 };
    await store.resumeQueue("node-local", "sess-1", cursor, { node: GUARDED_NODE });
    await store.resumeQueue("node-remote", "sess-1", cursor, { node: GUARDED_NODE });
    expect(store.getState("node-local", "sess-1").resume.restartRequired).toBe(true);
    expect(store.getState("node-remote", "sess-1").resume.restartRequired).toBe(true);

    store.clearRestartRequired("node-local", "sess-1");
    expect(store.getState("node-local", "sess-1").resume.restartRequired).toBe(false);
    expect(store.getState("node-local", "sess-1").resume.error).toBeNull();
    expect(store.getState("node-remote", "sess-1").resume.restartRequired).toBe(true);
  });

  it("enforces supportsGuardedResume and valid cursor, handles 409 state-changed resync, and never attributes foreign WS unpause as in-flight HTTP success", async () => {
    expect(supportsGuardedResume({ supportsGuardedResume: true })).toBe(true);
    expect(supportsGuardedResume({ supportsGuardedResume: false })).toBe(false);
    expect(supportsGuardedResume({})).toBe(false);
    expect(supportsGuardedResume(null)).toBe(false);
    expect(supportsGuardedResume(undefined)).toBe(false);

    expect(isValidResumeCursor({ nodeEpoch: "epoch-1", seq: 1 })).toBe(true);
    expect(isValidResumeCursor({ nodeEpoch: "", seq: 1 })).toBe(false);
    expect(isValidResumeCursor({ nodeEpoch: "epoch-1", seq: 0 })).toBe(false);
    expect(isValidResumeCursor(null)).toBe(false);

    const inflight = deferred<{ ok: boolean }>();
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "stale cursor"))
      .mockReturnValueOnce(inflight.promise);
    const onRequestResync = vi.fn();
    const store = new QueueStore(createMockApi({ resumeQueueGuarded }), {
      storage: createMemoryStorage(),
    });

    // Old node or missing/invalid cursor -> never calls API
    await store.resumeQueue("node-local", "sess-1", { nodeEpoch: "epoch-1", seq: 3 }, {
      node: { supportsGuardedResume: false },
      onRequestResync,
    });
    await store.resumeQueue("node-local", "sess-1", null, {
      node: GUARDED_NODE,
      onRequestResync,
    });
    await store.resumeQueue("node-local", "sess-1", { nodeEpoch: "epoch-1", seq: 0 }, {
      node: GUARDED_NODE,
      onRequestResync,
    });
    expect(resumeQueueGuarded).not.toHaveBeenCalled();

    // Non-restart 409 conflict -> explains state change and triggers targeted resync
    await store.resumeQueue("node-local", "sess-1", { nodeEpoch: "epoch-1", seq: 3 }, {
      node: GUARDED_NODE,
      onRequestResync,
    });
    expect(resumeQueueGuarded).toHaveBeenCalledWith("node-local", "sess-1", {
      nodeEpoch: "epoch-1",
      seq: 3,
    });
    expect(onRequestResync).toHaveBeenCalledTimes(1);
    expect(store.getState("node-local", "sess-1").resume).toMatchObject({
      busy: false,
      uncertain: false,
      restartRequired: false,
    });
    expect(store.getState("node-local", "sess-1").resume.error).toContain("изменилось");

    // In-flight guarded resume: foreign WS !queuePaused must NOT prematurely clear busy
    const req = store.resumeQueue("node-local", "sess-1", { nodeEpoch: "epoch-1", seq: 4 }, {
      node: GUARDED_NODE,
      onRequestResync,
    });
    expect(store.getState("node-local", "sess-1").resume.busy).toBe(true);
    store.reconcileWithSession(
      "node-local",
      "sess-1",
      [],
      [],
      "stream-root",
      false,
      false,
      { nodeEpoch: "epoch-1", seq: 5 },
    );
    expect(store.getState("node-local", "sess-1").resume.busy).toBe(true);

    // Late 409 from our request is honestly reported instead of swallowed as success
    inflight.reject(new ApiError(409, "conflict", "queue already resumed"));
    await req;
    expect(store.getState("node-local", "sess-1").resume.busy).toBe(false);
    expect(store.getState("node-local", "sess-1").resume.error).toContain("изменилось");
    expect(onRequestResync).toHaveBeenCalledTimes(2);
  });

  it("releases in-flight v1 delete on authoritative v2 update, allows immediate v2 delete, and ignores late v1 network drop", async () => {
    const storage = createMemoryStorage();
    const deleteV1 = deferred<{ ok: boolean }>();
    const deleteV2 = deferred<{ ok: boolean }>();
    const deleteQueuedMessageVersion = vi
      .fn<ZavodApi["deleteQueuedMessageVersion"]>()
      .mockReturnValueOnce(deleteV1.promise)
      .mockReturnValueOnce(deleteV2.promise);
    const onResyncV1 = vi.fn();
    const store = new QueueStore(createMockApi({ deleteQueuedMessageVersion }), { storage });

    const v1 = makeQueued({ id: "q-1", version: 1, text: "Original v1" });
    const v2 = makeQueued({ id: "q-1", version: 2, text: "Updated v2" });
    const req1 = store.deleteItem("node-local", "sess-1", v1, {
      node: GUARDED_NODE,
      onRequestResync: onResyncV1,
    });
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toMatchObject({
      version: 1,
      phase: "submitting",
    });

    // Non-authoritative partial state must NOT release the in-flight v1 delete or its marker
    reconcile(store, [v2], { isAuthoritativeQueue: false });
    expect(store.getState("node-local", "sess-1").deleting["q-1"]?.version).toBe(1);
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain('"msgVersion":1');

    // Authoritative update to v2 clears both the v1 ledger marker and the local submitting delete
    reconcile(store, [v2]);
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toBeUndefined();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // Immediate DELETE on v2 is allowed BEFORE v1 HTTP settles
    const req2 = store.deleteItem("node-local", "sess-1", v2, { node: GUARDED_NODE });
    expect(deleteQueuedMessageVersion).toHaveBeenLastCalledWith("node-local", "sess-1", "q-1", 2);
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toMatchObject({
      version: 2,
      phase: "submitting",
      error: null,
    });

    // Late v1 network drop must NOT touch v2 state or re-record a v1 uncertain marker
    deleteV1.reject(new ApiError(502, "peer_outcome_uncertain", "Late drop for v1"));
    await req1;
    expect(onResyncV1).not.toHaveBeenCalled();
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toMatchObject({
      version: 2,
      phase: "submitting",
      error: null,
    });
    expect(store.getMutationRisks("node-local", "sess-1")).toEqual([]);
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).not.toContain('"msgVersion":1');
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain('"msgVersion":2');

    deleteV2.resolve({ ok: true });
    await req2;
    expect(store.getState("node-local", "sess-1").deleting["q-1"]?.phase).toBe("awaiting_sync");
    reconcile(store, []);
    expect(store.getState("node-local", "sess-1").deleting["q-1"]).toBeUndefined();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("persists PATCH/DELETE markers before HTTP, recovers across reload without fake drafts, preserves risk on same-version snapshots and non-authoritative empty state, and clears on version change or deletion", async () => {
    const storage = createMemoryStorage();
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockReturnValueOnce(deferred<QueuedMessage>().promise);
    const deleteQueuedMessageVersion = vi
      .fn<ZavodApi["deleteQueuedMessageVersion"]>()
      .mockReturnValueOnce(deferred<{ ok: boolean }>().promise);
    const store = new QueueStore(
      createMockApi({ updateQueuedMessageVersion, deleteQueuedMessageVersion }),
      { storage },
    );

    const msgA = makeQueued({ id: "q-1", version: 2, text: "Secret draft A" });
    const msgB = makeQueued({ id: "q-1", version: 3, text: "Secret delete B" });
    store.startEdit("node-a", "sess-1", msgA);
    store.setEditText("node-a", "sess-1", "q-1", "Updated private text");
    void store.saveEdit("node-a", "sess-1", "q-1", { node: GUARDED_NODE });
    void store.deleteItem("node-b", "sess-1", msgB, { node: GUARDED_NODE });

    // Both markers are persisted BEFORE HTTP responses arrive, without private text
    const rawBeforeReload = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(rawBeforeReload).toContain('"kind":"queue_edit"');
    expect(rawBeforeReload).toContain('"kind":"queue_delete"');
    for (const secret of ["Updated private text", "Secret draft A", "Secret delete B"]) {
      expect(rawBeforeReload).not.toContain(secret);
    }

    // Simulate reload while both HTTP requests are still pending
    const reloaded = new QueueStore(createMockApi(), { storage });
    expect(reloaded.getState("node-a", "sess-1").edits["q-1"]).toBeUndefined();
    expect(reloaded.getState("node-b", "sess-1").deleting["q-1"]).toBeUndefined();
    expect(reloaded.getMutationRisks("node-a", "sess-1")).toMatchObject([
      { kind: "queue_edit", msgId: "q-1", msgVersion: 2, status: "uncertain" },
    ]);
    expect(reloaded.getMutationRisks("node-b", "sess-1")).toMatchObject([
      { kind: "queue_delete", msgId: "q-1", msgVersion: 3, status: "uncertain" },
    ]);

    // Non-authoritative empty state MUST NOT erase markers
    reconcile(reloaded, [], { nodeId: "node-a", isAuthoritativeQueue: false });
    reconcile(reloaded, [], { nodeId: "node-b", isFreshSnapshot: true, isAuthoritativeQueue: false });
    expect(reloaded.getMutationRisks("node-a", "sess-1")).toHaveLength(1);
    expect(reloaded.getMutationRisks("node-b", "sess-1")).toHaveLength(1);

    // Fresh snapshot still showing old versions or stale lower-version replay does NOT clear risk
    reconcile(reloaded, [msgA], { nodeId: "node-a", isFreshSnapshot: true });
    reconcile(reloaded, [msgB], { nodeId: "node-b", isFreshSnapshot: true });
    reconcile(reloaded, [makeQueued({ id: "q-1", version: 1, text: "Stale v1" })], { nodeId: "node-a" });
    expect(reloaded.getMutationRisks("node-a", "sess-1")).toMatchObject([{ kind: "queue_edit", msgVersion: 2 }]);
    expect(reloaded.getMutationRisks("node-b", "sess-1")).toMatchObject([{ kind: "queue_delete", msgVersion: 3 }]);

    // Authoritative version change on node-a clears node-a risk only; disappearance on node-b clears node-b & storage
    reconcile(reloaded, [makeQueued({ id: "q-1", version: 3, text: "Changed on server" })], { nodeId: "node-a" });
    expect(reloaded.getMutationRisks("node-a", "sess-1")).toEqual([]);
    expect(reloaded.getMutationRisks("node-b", "sess-1")).toHaveLength(1);

    reconcile(reloaded, [], { nodeId: "node-b" });
    expect(reloaded.getMutationRisks("node-b", "sess-1")).toEqual([]);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("blocks same-kind/version repeat until explicit versioned dismiss, allows independent ops, and ignores stale dismiss while a new request is in flight", async () => {
    const storage = createMemoryStorage();
    const delayedEdit = deferred<QueuedMessage>();
    const delayedDelete = deferred<{ ok: boolean }>();
    const updateQueuedMessageVersion = vi
      .fn<ZavodApi["updateQueuedMessageVersion"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Denied fresh"))
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost edit ack"))
      .mockReturnValueOnce(delayedEdit.promise);
    const deleteQueuedMessageVersion = vi
      .fn<ZavodApi["deleteQueuedMessageVersion"]>()
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Denied fresh delete"))
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost delete ack"))
      .mockReturnValueOnce(delayedDelete.promise);

    const store = new QueueStore(
      createMockApi({ updateQueuedMessageVersion, deleteQueuedMessageVersion }),
      { storage },
    );
    const msg = makeQueued({ id: "q-1", version: 1, text: "Original" });
    const targetFor = (kind: "queue_edit" | "queue_delete", msgVersion = 1) => ({
      kind,
      nodeId: "node-local",
      sessionId: "sess-1",
      msgId: "q-1",
      msgVersion,
    });

    // 1. Definite refusal on fresh PATCH/DELETE clears own pending marker
    store.startEdit("node-local", "sess-1", msg);
    store.setEditText("node-local", "sess-1", "q-1", "Exact draft");
    await store.saveEdit("node-local", "sess-1", "q-1", { node: GUARDED_NODE });
    await store.deleteItem("node-local", "sess-1", msg, { node: GUARDED_NODE });
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // 2. Uncertain PATCH blocks repeat PATCH on v1, preserves draft, allows independent DELETE on v1
    await store.saveEdit("node-local", "sess-1", "q-1", { node: GUARDED_NODE });
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({ phase: "uncertain", text: "Exact draft" });
    await store.saveEdit("node-local", "sess-1", "q-1", { node: GUARDED_NODE });
    expect(updateQueuedMessageVersion).toHaveBeenCalledTimes(2);

    await store.deleteItem("node-local", "sess-1", msg, { node: GUARDED_NODE });
    await store.deleteItem("node-local", "sess-1", msg, { node: GUARDED_NODE });
    expect(deleteQueuedMessageVersion).toHaveBeenCalledTimes(2);
    expect(store.getMutationRisks("node-local", "sess-1")).toHaveLength(2);

    // 3. Dismiss is version- and kind-scoped, and ignores stale dismiss while a new request is in flight
    expect(store.dismissMutationRisk(targetFor("queue_delete", 99))).toBe(false);
    expect(store.getMutationRisks("node-local", "sess-1")).toHaveLength(2);

    expect(store.dismissMutationRisk(targetFor("queue_delete"))).toBe(true);
    const secondDeleteReq = store.deleteItem("node-local", "sess-1", msg, { node: GUARDED_NODE });
    expect(deleteQueuedMessageVersion).toHaveBeenCalledTimes(3);
    expect(store.dismissMutationRisk(targetFor("queue_delete"))).toBe(false);
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain('"kind":"queue_delete"');

    expect(store.dismissMutationRisk(targetFor("queue_edit"))).toBe(true);
    expect(store.getState("node-local", "sess-1").edits["q-1"]).toMatchObject({ phase: "editing", text: "Exact draft" });
    const secondEditReq = store.saveEdit("node-local", "sess-1", "q-1", { node: GUARDED_NODE });
    expect(updateQueuedMessageVersion).toHaveBeenCalledTimes(3);
    expect(store.dismissMutationRisk(targetFor("queue_edit"))).toBe(false);
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain('"kind":"queue_edit"');

    // Cleanly settle delayed promises via authoritative disappearance
    reconcile(store, []);
    delayedDelete.resolve({ ok: true });
    delayedEdit.resolve(makeQueued({ id: "q-1", version: 2, text: "Exact draft" }));
    await Promise.all([secondDeleteReq, secondEditReq]);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });
});
