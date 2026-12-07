import { describe, expect, it, vi } from "vitest";
import {
  createMemoryStorage,
  createMockApi,
  createTestStores,
} from "../../components/__tests__/shellFixtures.js";
import type {
  Dialog,
  QueuedMessage,
  Schemas,
  StreamEvent,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { KeyValueStorage } from "../../lib/firstSendRecoveryStorage.js";
import {
  SessionCommandRecoveryLedger,
  STORAGE_UNAVAILABLE_RECOVERY_WARNING,
} from "../../lib/sessionCommandRecoveryLedger.svelte.js";
import {
  SESSION_COMMAND_RECOVERY_STORAGE_KEY,
  type SessionCommandRecoveryRecord,
} from "../../lib/sessionCommandRecoveryStorage.js";
import { ComposerStore } from "../composer.svelte.js";
import { DialogStore } from "../dialogs.svelte.js";
import { QueueStore } from "../queue.svelte.js";
import { QueuePromoteStore } from "../queuePromote.svelte.js";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeQueued(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-q-1",
    version: 1,
    text: "Queued prompt",
    state: "queued",
    createdAt: "2026-12-07T00:00:01Z",
    updatedAt: "2026-12-07T00:00:01Z",
    ...overrides,
  };
}

function makeDialog(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "req-1",
    sessionId: "sess-1",
    streamId: "stream-root",
    kind: "user_input",
    schemaJson: {},
    payloadJson: {
      questions: [
        {
          id: "env",
          question: "Target env?",
          options: [{ label: "staging" }, { label: "prod" }],
        },
      ],
    },
    state: "pending",
    createdAt: "2026-12-07T00:00:01Z",
    ...overrides,
  };
}

const MODERN_NODE = {
  supportsGuardedDelivery: true,
  supportsFirstSendRecovery: true,
};

const OLD_OWNER_NODE = {
  supportsGuardedDelivery: true,
  supportsFirstSendRecovery: false,
};

describe("Addressed session command recovery across reload, late HTTP, and storage failures", () => {
  it("persists send/queue/steer keys BEFORE HTTP, never stores text, and recovers across reload", async () => {
    const storage = createMemoryStorage();
    const sendPending = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(sendPending.promise);
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>();

    let seq = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput, getInputReceipt }),
      () => `cmd-send-${++seq}`,
      { storage },
    );

    composer.setDraftText("node-1", "sess-1", "CONFIDENTIAL SEND BODY");
    void composer.submitInput("node-1", "sess-1", "send");

    // Key is persisted BEFORE HTTP resolves, and text is never written to storage
    const rawBeforeAck = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(rawBeforeAck).toContain("cmd-send-1");
    expect(rawBeforeAck).toContain("node-1");
    expect(rawBeforeAck).toContain("sess-1");
    expect(rawBeforeAck).not.toContain("CONFIDENTIAL SEND BODY");

    // Simulate page reload before HTTP returns
    const reloaded = new ComposerStore(
      createMockApi({ submitInput, getInputReceipt }),
      () => `cmd-send-${++seq}`,
      { storage },
    );
    const recovered = reloaded.getRecoveredInputs("node-1", "sess-1");
    expect(recovered).toHaveLength(1);
    expect(recovered[0]).toMatchObject({
      commandId: "cmd-send-1",
      mode: "send",
      status: "uncertain",
    });
    // Does not leak to another node or session
    expect(reloaded.getRecoveredInputs("node-2", "sess-1")).toHaveLength(0);
    expect(reloaded.getRecoveredInputs("node-1", "sess-2")).toHaveLength(0);

    // Positive receipt without local history keeps visible awaiting_sync and requests resync
    getInputReceipt.mockResolvedValueOnce({
      sessionId: "sess-1",
      deliveryAttemptId: "att-send-1",
      deliveryState: "delivered",
    });
    const onRequestResync = vi.fn();
    await reloaded.reconcileRecoveredInput("node-1", "sess-1", "cmd-send-1", {
      node: MODERN_NODE,
      onRequestResync,
    });
    expect(onRequestResync).toHaveBeenCalled();
    expect(reloaded.getRecoveredInputs("node-1", "sess-1")[0]).toMatchObject({
      status: "awaiting_sync",
      deliveryAttemptId: "att-send-1",
    });
    // Still persisted until authoritative history arrives
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      "awaiting_sync",
    );

    // Authoritative history event arrives (matching deliveryAttemptId) -> clears cleanly
    const events: StreamEvent[] = [
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:05Z",
        payload: {
          kind: "message",
          role: "user",
          text: "CONFIDENTIAL SEND BODY",
          commandId: "cmd-send-1",
          deliveryAttemptId: "att-send-1",
          deliveryState: "delivered",
        },
      },
    ];
    reloaded.reconcileWithSession("node-1", "sess-1", [], events);
    expect(reloaded.getRecoveredInputs("node-1", "sess-1")).toHaveLength(0);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("never queries /input-receipts for queue commands (live or post-reload), keeps warning and same-key retry, and reconciles via intakeCommandId", async () => {
    const storage = createMemoryStorage();
    const queuePending = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(queuePending.promise)
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Drop"));
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>();

    let seq = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput, getInputReceipt }),
      () => `cmd-queue-${++seq}`,
      { storage },
    );
    composer.setDraftText("node-1", "sess-1", "Queued secret");
    void composer.submitInput("node-1", "sess-1", "queue");

    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      "cmd-queue-1",
    );
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).not.toContain(
      "Queued secret",
    );

    // Post-reload recovered queue command on MODERN_NODE must NOT call /input-receipts
    const reloaded = new ComposerStore(
      createMockApi({ submitInput, getInputReceipt }),
      () => `cmd-queue-${++seq}`,
      { storage },
    );
    const onResync = vi.fn();
    await reloaded.reconcileRecoveredInput("node-1", "sess-1", "cmd-queue-1", {
      node: MODERN_NODE,
      onRequestResync: onResync,
    });
    expect(onResync).toHaveBeenCalledTimes(1);
    expect(getInputReceipt).not.toHaveBeenCalled();
    const recoveredAfter = reloaded.getRecoveredInputs("node-1", "sess-1");
    expect(recoveredAfter).toHaveLength(1);
    expect(recoveredAfter[0]).toMatchObject({
      mode: "queue",
      legacyLimited: false,
      status: "uncertain",
    });
    expect(recoveredAfter[0].message.toLowerCase()).not.toContain("квитанц");
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      "cmd-queue-1",
    );

    // Authoritative queue item with matching intakeCommandId clears the recovered notice
    reloaded.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeQueued({ id: "q-99", intakeCommandId: "cmd-queue-1" })],
      [],
    );
    expect(reloaded.getRecoveredInputs("node-1", "sess-1")).toHaveLength(0);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // Live uncertain queue submission also never queries /input-receipts and preserves same-key replay
    reloaded.setDraftText("node-1", "sess-1", "Live queued prompt");
    await reloaded.submitInput("node-1", "sess-1", "queue");
    expect(reloaded.getDraft("node-1", "sess-1")).toMatchObject({
      outcomeUncertain: true,
      pendingSubmission: { commandId: "cmd-queue-2", mode: "queue" },
    });

    const onLiveResync = vi.fn();
    await reloaded.reconcilePendingSubmission("node-1", "sess-1", {
      node: MODERN_NODE,
      onRequestResync: onLiveResync,
    });
    expect(onLiveResync).toHaveBeenCalledTimes(1);
    expect(getInputReceipt).not.toHaveBeenCalled();
    const liveDraft = reloaded.getDraft("node-1", "sess-1");
    expect(liveDraft.outcomeUncertain).toBe(true);
    expect(liveDraft.pendingSubmission?.commandId).toBe("cmd-queue-2");
    expect(liveDraft.error?.toLowerCase()).not.toContain("квитанц");
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      "cmd-queue-2",
    );

    // Explicit same-key retry is still available when body is in memory
    submitInput.mockResolvedValueOnce({
      commandId: "cmd-queue-2",
      mode: "queue",
      accepted: true,
      replayed: true,
      deliveryState: "delivered",
    });
    await reloaded.retryInput("node-1", "sess-1");
    expect(submitInput).toHaveBeenCalledTimes(3);
    expect(submitInput.mock.calls[2][2]).toBe("cmd-queue-2");
    expect(reloaded.getDraft("node-1", "sess-1").pendingSubmission).toBeNull();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("handles old owner boundary for direct send/steer and retains key on 404 receipt until proven or dismissed", async () => {
    const storage = createMemoryStorage();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Drop"));
    const getInputReceipt = vi
      .fn<ZavodApi["getInputReceipt"]>()
      .mockRejectedValueOnce(new ApiError(404, "not_found", "Receipt not found"));

    const composer = new ComposerStore(
      createMockApi({ submitInput, getInputReceipt }),
      () => "cmd-direct-404",
      { storage },
    );
    composer.setDraftText("node-1", "sess-1", "Direct prompt");
    await composer.submitInput("node-1", "sess-1", "send");

    // 404 from /input-receipts must keep key and uncertain warning intact
    await composer.reconcilePendingSubmission("node-1", "sess-1", {
      node: MODERN_NODE,
    });
    expect(getInputReceipt).toHaveBeenCalledTimes(1);
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      outcomeUncertain: true,
      pendingSubmission: { commandId: "cmd-direct-404" },
    });
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      "cmd-direct-404",
    );

    // Post-reload direct send on OLD_OWNER_NODE marks legacyLimited without calling /input-receipts
    const reloaded = new ComposerStore(
      createMockApi({ submitInput, getInputReceipt }),
      () => "cmd-next",
      { storage },
    );
    const onResync = vi.fn();
    await reloaded.reconcileRecoveredInput("node-1", "sess-1", "cmd-direct-404", {
      node: OLD_OWNER_NODE,
      onRequestResync: onResync,
    });
    expect(onResync).toHaveBeenCalledTimes(1);
    expect(getInputReceipt).toHaveBeenCalledTimes(1);
    expect(reloaded.getRecoveredInputs("node-1", "sess-1")[0]).toMatchObject({
      legacyLimited: true,
      status: "uncertain",
    });

    // Explicit dismissal removes key
    reloaded.dismissRecoveredInput("node-1", "sess-1", "cmd-direct-404");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("preserves draft when Stop is requested while submission is in flight", async () => {
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise);

    const composer = new ComposerStore(createMockApi({ submitInput }), () => "cmd-stop-1", {
      storage: createMemoryStorage(),
    });
    composer.setDraftText("node-1", "sess-1", "Keep me after stop");
    const submitPromise = composer.submitInput("node-1", "sess-1", "send");

    composer.markStopRequested("node-1", "sess-1");

    req1.resolve({
      commandId: "cmd-stop-1",
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    });
    await submitPromise;
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Keep me after stop",
      pendingSubmission: null,
      submitting: false,
    });
  });

  it("never rolls back history confirmation on late HTTP error and never erases new draft edits even with identical text", async () => {
    const storage = createMemoryStorage();
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise);

    const composer = new ComposerStore(createMockApi({ submitInput }), () => "cmd-1", {
      storage,
    });
    composer.setDraftText("node-1", "sess-1", "Run tests");
    const submitPromise = composer.submitInput("node-1", "sess-1", "send");

    // User edits the draft while HTTP is in flight, then types the exact same text again
    composer.setDraftText("node-1", "sess-1", "Run tests please");
    composer.setDraftText("node-1", "sess-1", "Run tests");

    // Authoritative WS event confirms cmd-1 BEFORE HTTP returns
    composer.reconcileWithSession("node-1", "sess-1", [], [
      {
        seq: 10,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:10Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Run tests",
          commandId: "cmd-1",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        },
      },
    ]);

    // Confirmed, ledger cleared, AND new user draft preserved despite identical text!
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Run tests",
      pendingSubmission: null,
      submitting: false,
      outcomeUncertain: false,
    });
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // Late 502 HTTP failure arrives after WS confirmation -> must NOT resurrect uncertainty
    req1.reject(new ApiError(502, "peer_outcome_uncertain", "Late proxy drop"));
    await submitPromise;
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Run tests",
      pendingSubmission: null,
      submitting: false,
      outcomeUncertain: false,
      error: null,
    });
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("persists queue_promote BEFORE HTTP, keeps key during explicit replay, keeps positive receipt visible until history, and degrades honestly on storage failure", async () => {
    const storage = createMemoryStorage();
    const promotePending = deferred<Awaited<ReturnType<ZavodApi["steerSession"]>>>();
    const replayPending = deferred<Awaited<ReturnType<ZavodApi["steerSession"]>>>();
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockReturnValueOnce(promotePending.promise)
      .mockReturnValueOnce(replayPending.promise);
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>();

    const queue = new QueueStore(createMockApi({ steerSession, getInputReceipt }), {
      generateId: () => "cmd-promote-1",
      storage,
    });

    const msg = makeQueued({ id: "q-1", version: 2, text: "PRIVATE QUEUE TEXT" });
    void queue.promote.promote("node-1", "sess-1", msg, "turn-5", {
      node: MODERN_NODE,
    });

    // Persisted BEFORE HTTP settles!
    const rawBeforeAck = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(rawBeforeAck).toContain("cmd-promote-1");
    expect(rawBeforeAck).toContain("queue_promote");
    expect(rawBeforeAck).toContain("turn-5");
    expect(rawBeforeAck).not.toContain("PRIVATE QUEUE TEXT");

    // Simulate reload right between outgoing promote request and response
    const reloaded = new QueueStore(createMockApi({ steerSession, getInputReceipt }), {
      generateId: () => "cmd-promote-NEW-MUST-NOT-BE-USED",
      storage,
    });
    expect(reloaded.promote.getPromotes("node-1", "sess-1")).toHaveLength(1);
    expect(reloaded.promote.getPromotes("node-1", "sess-1")[0]).toMatchObject({
      commandId: "cmd-promote-1",
      expectedTurnId: "turn-5",
      msgId: "q-1",
      version: 2,
      status: "uncertain",
      fromStorage: true,
    });

    // Explicit replay keeps the exact same key persisted while in-flight
    const replayPromise = reloaded.promote.replay("node-1", "sess-1", "cmd-promote-1", {
      activeRootTurnId: "turn-5",
    });
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      "cmd-promote-1",
    );
    expect(steerSession).toHaveBeenCalledTimes(2);
    expect(steerSession.mock.calls[1][2]).toBe("cmd-promote-1");

    // Replay drops with 502 -> still uncertain with same key
    replayPending.reject(new ApiError(502, "peer_outcome_uncertain", "Drop"));
    await replayPromise;

    // Positive delivered receipt without local history stays visible as awaiting_sync
    getInputReceipt.mockResolvedValueOnce({
      sessionId: "sess-1",
      deliveryAttemptId: "att-p-1",
      deliveryState: "delivered",
    });
    const onResync = vi.fn();
    await reloaded.promote.reconcile("node-1", "sess-1", "cmd-promote-1", {
      node: MODERN_NODE,
      onRequestResync: onResync,
    });
    expect(onResync).toHaveBeenCalled();
    expect(reloaded.promote.getPromotes("node-1", "sess-1")[0]).toMatchObject({
      status: "awaiting_sync",
      deliveryAttemptId: "att-p-1",
    });

    // Storage failure warns honestly and continues in memory without throwing
    const brokenStorage: KeyValueStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => {},
    };
    const steerOk = vi.fn<ZavodApi["steerSession"]>().mockResolvedValueOnce({
      commandId: "cmd-mem-1",
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "att-mem-1",
      deliveryState: "delivered",
    });
    const memQueue = new QueueStore(createMockApi({ steerSession: steerOk }), {
      generateId: () => "cmd-mem-1",
      storage: brokenStorage,
    });
    await memQueue.promote.promote("node-1", "sess-1", msg, "turn-5", {
      node: MODERN_NODE,
    });
    expect(memQueue.promote.ledger.storageWarning).toBe(
      STORAGE_UNAVAILABLE_RECOVERY_WARNING,
    );
    expect(steerOk).toHaveBeenCalledTimes(1);
    expect(memQueue.promote.getPromotes("node-1", "sess-1")[0]?.status).toBe(
      "awaiting_sync",
    );
  });

  it("persists dialog_respond BEFORE HTTP without answer text, protects dialog after reload, and reconciles via dialog.commandId", async () => {
    const storage = createMemoryStorage();
    const respondPending = deferred<Schemas["RespondDialogResponse"]>();
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockReturnValueOnce(respondPending.promise);

    const dialogs = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-dlg-1",
      { storage },
    );
    void dialogs.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-1",
      { answers: { env: { answers: ["SECRET-PROD-ANSWER"] } } },
      { summaryText: "SECRET-PROD-ANSWER", isSecret: false },
    );

    // Persisted BEFORE HTTP settles, with ZERO answer content on disk
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(raw).toContain("cmd-dlg-1");
    expect(raw).toContain("req-1");
    expect(raw).not.toContain("SECRET-PROD-ANSWER");

    // Reload before HTTP returns -> recovered_uncertain protects the dialog
    const reloaded = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-dlg-2",
      { storage },
    );
    expect(reloaded.getSessionOperations("node-1", "sess-1")).toHaveLength(1);
    expect(reloaded.getOperation("node-1", "sess-1", "req-1")).toMatchObject({
      kind: "recovered_uncertain",
      commandId: "cmd-dlg-1",
    });

    // Pending dialog without event is NOT safe to clear
    reloaded.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeDialog({ requestId: "req-1", state: "pending" })],
      [],
      true,
    );
    expect(reloaded.getOperation("node-1", "sess-1", "req-1")?.kind).toBe(
      "recovered_uncertain",
    );

    // Authoritative dialog event with matching commandId clears recovery and ledger
    const answeredDialog = makeDialog({ requestId: "req-1", state: "answered" });
    reloaded.reconcileWithSession(
      "node-1",
      "sess-1",
      [answeredDialog],
      [
        {
          seq: 20,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:20Z",
          payload: {
            kind: "dialog",
            dialog: answeredDialog,
            commandId: "cmd-dlg-1",
          },
        },
      ],
      false,
    );
    expect(reloaded.getOperation("node-1", "sess-1", "req-1")).toBeNull();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("allows reading addressed operations from DialogStore and removing temporary protection via dismissRecoveredOperation", () => {
    const storage = createMemoryStorage();
    const ledger = new SessionCommandRecoveryLedger(storage);
    ledger.upsert({
      version: 1,
      kind: "dialog_respond",
      nodeId: "node-1",
      sessionId: "sess-1",
      requestId: "req-42",
      commandId: "cmd-42",
      status: "uncertain",
    });

    const dialogs = new DialogStore(createMockApi(), undefined, { ledger });
    expect(dialogs.getSessionOperations("node-1", "sess-1")).toHaveLength(1);
    expect(dialogs.hasVisibleOperations("node-1", "sess-1")).toBe(true);

    dialogs.dismissRecoveredOperation("node-1", "sess-1", "req-42");
    expect(dialogs.getSessionOperations("node-1", "sess-1")).toHaveLength(0);
    expect(dialogs.hasVisibleOperations("node-1", "sess-1")).toBe(false);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("never hides a newer pending/accepted dialog attempt on an arbitrary older historical event of the same question", async () => {
    const storage = createMemoryStorage();
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockResolvedValueOnce({
      commandId: "cmd-new",
      requestId: "req-1",
      replayed: false,
      state: "answering",
      deliveryState: "dispatching",
    });

    const dialogs = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-new",
      { storage },
    );
    await dialogs.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-1",
      { answers: { env: { answers: ["prod"] } } },
      { summaryText: "prod" },
    );
    expect(dialogs.getOperation("node-1", "sess-1", "req-1")?.kind).toBe("dispatching");

    // Fresh snapshot still shows an older failed attempt (cmd-old) for the same question
    const olderFailed = makeDialog({ requestId: "req-1", state: "failed" });
    dialogs.reconcileWithSession(
      "node-1",
      "sess-1",
      [olderFailed],
      [
        {
          seq: 5,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:05Z",
          payload: {
            kind: "dialog",
            dialog: olderFailed,
            commandId: "cmd-old",
          },
        },
      ],
      true,
    );

    // Must NOT hide or overwrite cmd-new with cmd-old's failure
    const op = dialogs.getOperation("node-1", "sess-1", "req-1");
    expect(op?.kind).toBe("dispatching");
    if (op?.kind === "dispatching") {
      expect(op.attempt.commandId).toBe("cmd-new");
    }

    // Also verify recovered_uncertain is not falsely cleared when cmd-1 only appeared in an earlier failed event and another client answered
    const ledger = new SessionCommandRecoveryLedger(createMemoryStorage());
    ledger.upsert({
      version: 1,
      kind: "dialog_respond",
      nodeId: "node-1",
      sessionId: "sess-1",
      requestId: "req-2",
      commandId: "cmd-rec-1",
      status: "uncertain",
    });
    const reloaded = new DialogStore(createMockApi(), undefined, { ledger });
    const req2Failed = makeDialog({ requestId: "req-2", state: "failed" });
    const req2Answered = makeDialog({ requestId: "req-2", state: "answered" });
    reloaded.reconcileWithSession(
      "node-1",
      "sess-1",
      [req2Answered],
      [
        {
          seq: 10,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:10Z",
          payload: { kind: "dialog", dialog: req2Failed, commandId: "cmd-rec-1" },
        },
        {
          seq: 11,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:11Z",
          payload: { kind: "dialog", dialog: req2Answered, commandId: "cmd-other" },
        },
      ],
      true,
    );
    expect(reloaded.getOperation("node-1", "sess-1", "req-2")?.kind).toBe("closed");
  });

  it("clears shared app ledger once on confirmed deletion and leaves it intact on ordinary list removal", () => {
    const storage = createMemoryStorage();
    const stores = createTestStores({}, undefined, storage);
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    try {
      stores.commandRecovery.upsert({
        version: 1,
        kind: "send",
        nodeId: "node-local",
        sessionId: "sess-1",
        commandId: "cmd-app-1",
        status: "uncertain",
      });
      const subId = stores.session.open("node-local", "sess-1");
      const clearLedgerSpy = vi.spyOn(stores.commandRecovery, "clearSessions");

      // Ordinary hiding (archive or partial shell list) must not clear recovery records.
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 1,
        items: stores.shell.sessionsByNode["node-local"],
      });
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 2,
        upserts: [],
        removedIds: ["sess-1"],
      });
      expect(clearLedgerSpy).not.toHaveBeenCalled();
      expect(stores.commandRecovery.get("cmd-app-1")).toBeDefined();

      // Confirmed deletion clears the shared ledger once via app ownership.
      stores.session.handleFrame({
        type: "session.subscription_error",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        code: "not_found",
      });
      expect(clearLedgerSpy).toHaveBeenCalledTimes(1);
      expect(clearLedgerSpy).toHaveBeenCalledWith("node-local", ["sess-1"]);
      expect(stores.commandRecovery.getAll()).toEqual([]);
      expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
    } finally {
      stores.destroy();
    }
  });

  it("clears private storage ledgers in standalone stores, including QueueStore without local entries", () => {
    const api = createMockApi();
    const queueStorage = createMemoryStorage();
    new SessionCommandRecoveryLedger(queueStorage).upsert({
      version: 1,
      kind: "queue_edit",
      nodeId: "node-1",
      sessionId: "sess-1",
      msgId: "q-1",
      msgVersion: 1,
      status: "uncertain",
    });
    const queue = new QueueStore(api, { storage: queueStorage });
    expect(queue.bySession).toEqual({});
    expect(queue.promote.bySession).toEqual({});
    expect(queue.getMutationRisks("node-1", "sess-1")).toHaveLength(1);

    const queueLedgerSpy = vi.spyOn(queue.promote.ledger, "clearSessions");
    queue.clearSessions("node-1", ["sess-1"]);
    expect(queueLedgerSpy).toHaveBeenCalledTimes(1);
    expect(queueStorage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
    expect(
      new QueueStore(api, { storage: queueStorage }).getMutationRisks("node-1", "sess-1"),
    ).toEqual([]);

    const standaloneCases: ReadonlyArray<{
      record: SessionCommandRecoveryRecord;
      create: (
        storage: KeyValueStorage,
      ) => { clearSessions(nodeId: string, ids: readonly string[]): void };
    }> = [
      {
        record: {
          version: 1,
          kind: "queue_promote",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-p-1",
          expectedTurnId: "turn-1",
          msgId: "q-1",
          msgVersion: 1,
          status: "uncertain",
        },
        create: (storage) => new QueuePromoteStore(api, { storage }),
      },
      {
        record: {
          version: 1,
          kind: "send",
          nodeId: "node-1",
          sessionId: "sess-1",
          commandId: "cmd-c-1",
          status: "uncertain",
        },
        create: (storage) => new ComposerStore(api, undefined, { storage }),
      },
      {
        record: {
          version: 1,
          kind: "dialog_respond",
          nodeId: "node-1",
          sessionId: "sess-1",
          requestId: "req-1",
          commandId: "cmd-d-1",
          status: "uncertain",
        },
        create: (storage) => new DialogStore(api, undefined, { storage }),
      },
    ];

    for (const { record, create } of standaloneCases) {
      const storage = createMemoryStorage();
      new SessionCommandRecoveryLedger(storage).upsert(record);
      create(storage).clearSessions("node-1", ["sess-1"]);
      expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
    }
  });
});
