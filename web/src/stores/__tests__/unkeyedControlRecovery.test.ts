import { describe, expect, it, vi } from "vitest";
import {
  createMemoryStorage,
  createMockApi,
  makeRootStream,
  makeSession,
} from "../../components/__tests__/shellFixtures.js";
import type { StreamEvent, WSClientFrame } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { KeyValueStorage } from "../../lib/firstSendRecoveryStorage.js";
import {
  SessionCommandRecoveryLedger,
  STORAGE_UNAVAILABLE_RECOVERY_WARNING,
} from "../../lib/sessionCommandRecoveryLedger.svelte.js";
import { SESSION_COMMAND_RECOVERY_STORAGE_KEY } from "../../lib/sessionCommandRecoveryStorage.js";
import { ComposerStore } from "../composer.svelte.js";
import { QueueStore } from "../queue.svelte.js";
import { SessionStore } from "../session.svelte.js";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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

function makeTurnEvent(
  seq: number,
  turnId: string,
  status: "started" | "completed" | "interrupted",
  sessionId = "sess-1",
): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    turnId,
    createdAt: `2026-12-07T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: { kind: "turn", status },
  };
}

function makeSessionUpdateEvent(
  seq: number,
  status: "running" | "idle" | "stopping" | "interrupted",
  queuePaused: boolean,
  sessionId = "sess-1",
): StreamEvent {
  return {
    seq,
    sessionId,
    streamId: "stream-root",
    createdAt: `2026-12-07T00:00:${String(seq).padStart(2, "0")}Z`,
    payload: {
      kind: "session",
      action: "updated",
      session: makeSession({ id: sessionId, status, queuePaused }),
    },
  };
}

function deliverSnapshot(
  session: SessionStore,
  subId: string,
  opts: {
    nodeId?: string;
    sessionId?: string;
    status?: "idle" | "running" | "stopping" | "interrupted" | "waiting_input" | "error";
    queuePaused?: boolean;
    events?: StreamEvent[];
    seq?: number;
  } = {},
): void {
  const nodeId = opts.nodeId ?? "node-1";
  const sessionId = opts.sessionId ?? "sess-1";
  session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId,
    nodeEpoch: "epoch-1",
    seq: opts.seq ?? 1,
    state: {
      session: makeSession({
        id: sessionId,
        status: opts.status ?? "running",
        queuePaused: opts.queuePaused ?? false,
      }),
      streams: [makeRootStream({ sessionId })],
      events: opts.events ?? [],
      queue: [],
      dialogs: [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
}

describe("Unkeyed session-control recovery (Stop, Restart, Resume) across races, reload, and storage failure", () => {
  it("persists Stop across A -> B -> A, subscription switch, and reload; never auto-retries; keeps uncertainty across unkeyed stopping/interrupted until explicit dismiss", async () => {
    const storage = createMemoryStorage();
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));

    const ledger1 = new SessionCommandRecoveryLedger(storage);
    const session1 = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession }),
      undefined,
      undefined,
      undefined,
      ledger1,
    );

    const subA = session1.open("node-1", "sess-A");
    deliverSnapshot(session1, subA, {
      nodeId: "node-1",
      sessionId: "sess-A",
      status: "running",
      events: [makeTurnEvent(1, "turn-1", "started", "sess-A")],
    });

    await session1.stop();
    expect(stopSession).toHaveBeenCalledTimes(1);
    expect(session1.stopPhase).toBe("uncertain");
    const raw = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(raw).toContain("session_stop");
    expect(raw).toContain("sess-A");
    expect(raw).not.toContain("commandId");

    // Navigate A -> B -> A: B stays clean, A keeps uncertain Stop
    const subB = session1.open("node-1", "sess-B");
    deliverSnapshot(session1, subB, { nodeId: "node-1", sessionId: "sess-B", status: "running" });
    expect(session1.stopPhase).toBe("idle");

    const subA2 = session1.open("node-1", "sess-A");
    expect(session1.stopPhase).toBe("uncertain");
    deliverSnapshot(session1, subA2, {
      nodeId: "node-1",
      sessionId: "sess-A",
      status: "running",
      events: [
        makeTurnEvent(1, "turn-1", "started", "sess-A"),
        makeTurnEvent(2, "turn-1", "completed", "sess-A"),
        makeTurnEvent(3, "turn-2", "started", "sess-A"),
      ],
      seq: 3,
    });
    // Still uncertain after fresh snapshot showing running turn-2 (residual late-arrival risk)
    expect(session1.stopPhase).toBe("uncertain");
    expect(session1.stopError).toContain("выполняет ход");
    expect(stopSession).toHaveBeenCalledTimes(1);

    // Simulate full page reload with empty memory
    const ledger2 = new SessionCommandRecoveryLedger(storage);
    const session2 = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession }),
      undefined,
      undefined,
      undefined,
      ledger2,
    );

    // Different node with same sessionId is isolated
    session2.open("node-2", "sess-A");
    expect(session2.stopPhase).toBe("idle");

    // Original address recovers uncertain Stop without auto-retrying
    const subReloaded = session2.open("node-1", "sess-A");
    expect(session2.stopPhase).toBe("uncertain");
    deliverSnapshot(session2, subReloaded, {
      nodeId: "node-1",
      sessionId: "sess-A",
      status: "running",
      events: [makeTurnEvent(3, "turn-2", "started", "sess-A")],
      seq: 3,
    });
    expect(session2.stopPhase).toBe("uncertain");
    await session2.stop();
    expect(stopSession).toHaveBeenCalledTimes(1);

    // Another client's stopping + interrupted MUST NOT erase uncertain Stop or storage:
    // without command correlation, our delayed Stop may still interrupt a subsequent turn.
    session2.handleFrame({
      type: "session.events",
      subId: subReloaded,
      nodeId: "node-1",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        makeSessionUpdateEvent(4, "stopping", true, "sess-A"),
        makeTurnEvent(5, "turn-2", "interrupted", "sess-A"),
        makeSessionUpdateEvent(6, "interrupted", true, "sess-A"),
      ],
    });
    expect(session2.session?.status).toBe("interrupted");
    expect(session2.confirmedStop).toBe(true);
    expect(session2.stopPhase).toBe("uncertain");
    expect(session2.stopError).toContain("прервана");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(true);

    // Turn 3 starts after client B's stop -> warning & storage still remain active
    session2.handleFrame({
      type: "session.events",
      subId: subReloaded,
      nodeId: "node-1",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        makeTurnEvent(7, "turn-3", "started", "sess-A"),
        makeSessionUpdateEvent(8, "running", true, "sess-A"),
      ],
    });
    expect(session2.session?.status).toBe("running");
    expect(session2.stopPhase).toBe("uncertain");
    expect(session2.stopError).toContain("выполняет ход");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(true);
    await session2.stop();
    expect(stopSession).toHaveBeenCalledTimes(1);

    // Explicit dismissal clears uncertainty and storage record
    session2.dismissStopError();
    expect(session2.stopPhase).toBe("idle");
    expect(session2.stopError).toBeNull();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("waits for HTTP result on requesting Stop instead of attributing early WS stopping to it, avoids sticking in requested after HTTP 200 on a new turn, and preserves direct Stop completion", async () => {
    const storage = createMemoryStorage();
    const stop1 = deferred<{ ok: boolean }>();
    const stop2 = deferred<{ ok: boolean }>();
    const stop3 = deferred<{ ok: boolean }>();
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockReturnValueOnce(stop1.promise)
      .mockReturnValueOnce(stop2.promise)
      .mockReturnValueOnce(stop3.promise);
    const ledger = new SessionCommandRecoveryLedger(storage);
    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession }),
      undefined,
      undefined,
      undefined,
      ledger,
    );

    const subId = session.open("node-1", "sess-1");
    deliverSnapshot(session, subId, {
      status: "running",
      events: [makeTurnEvent(1, "turn-1", "started")],
    });

    // 1. Client A sends Stop; client B stops turn-1 BEFORE A's HTTP settles -> A gets 502.
    //    A must stay "requesting" until HTTP settles, then become "uncertain" (never drop storage).
    const stopPromise1 = session.stop();
    expect(session.stopPhase).toBe("requesting");

    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeSessionUpdateEvent(2, "stopping", true),
        makeTurnEvent(3, "turn-1", "interrupted"),
        makeSessionUpdateEvent(4, "interrupted", true),
      ],
    });
    expect(session.session?.status).toBe("interrupted");
    expect(session.confirmedStop).toBe(true);
    expect(session.stopPhase).toBe("requesting");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(true);

    stop1.reject(new ApiError(502, "peer_outcome_uncertain", "Late 502"));
    await stopPromise1;
    expect(session.stopPhase).toBe("uncertain");
    expect(session.stopError).not.toBeNull();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(true);

    // Explicit dismiss clears before next test step
    session.dismissStopError();
    expect(session.stopPhase).toBe("idle");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // 2. Client A sends Stop on turn-2; client B stops turn-2 AND turn-3 starts BEFORE A's HTTP 200.
    //    HTTP 200 must NOT leave A stuck in "requested" while turn-3 is running.
    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeTurnEvent(5, "turn-2", "started"),
        makeSessionUpdateEvent(6, "running", false),
      ],
    });
    const stopPromise2 = session.stop();
    expect(session.stopPhase).toBe("requesting");

    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeSessionUpdateEvent(7, "stopping", true),
        makeTurnEvent(8, "turn-2", "interrupted"),
        makeSessionUpdateEvent(9, "interrupted", true),
        makeTurnEvent(10, "turn-3", "started"),
        makeSessionUpdateEvent(11, "running", true),
      ],
    });
    expect(session.stopPhase).toBe("requesting");

    stop2.resolve({ ok: true });
    await stopPromise2;
    expect(session.stopPhase).toBe("idle");
    expect(session.stopError).toBeNull();
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // 3. Direct Stop HTTP 200 on turn-3 -> requested -> WS stopping + interrupted -> completed + Continue
    const stopPromise3 = session.stop();
    expect(session.stopPhase).toBe("requesting");
    stop3.resolve({ ok: true });
    await stopPromise3;
    expect(session.stopPhase).toBe("requested");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeSessionUpdateEvent(12, "stopping", true),
        makeTurnEvent(13, "turn-3", "interrupted"),
        makeSessionUpdateEvent(14, "interrupted", true),
      ],
    });
    expect(session.stopPhase).toBe("completed");
    expect(session.confirmedStop).toBe(true);
  });

  it("persists uncertain Restart across reload, blocks duplicate restart, and fences late 409 restart_required via restartEpoch", async () => {
    const storage = createMemoryStorage();
    const restartSession = vi
      .fn<ZavodApi["restartSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Drop"))
      .mockResolvedValueOnce({ ok: true });

    const ledger1 = new SessionCommandRecoveryLedger(storage);
    const session1 = new SessionStore(
      createFakeTransport(),
      createMockApi({ restartSession }),
      undefined,
      undefined,
      undefined,
      ledger1,
    );
    session1.open("node-1", "sess-1");
    await session1.restart();
    expect(session1.restartPhase).toBe("uncertain");
    expect(storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain("session_restart");

    // Reload recovers uncertain restart and blocks duplicate restart until explicit dismiss
    const ledger2 = new SessionCommandRecoveryLedger(storage);
    const session2 = new SessionStore(
      createFakeTransport(),
      createMockApi({ restartSession }),
      undefined,
      undefined,
      undefined,
      ledger2,
    );
    session2.open("node-1", "sess-1");
    expect(session2.restartPhase).toBe("uncertain");
    await session2.restart();
    expect(restartSession).toHaveBeenCalledTimes(1);

    session2.dismissRestartError();
    expect(session2.restartPhase).toBe("idle");
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // Late 409 restart_required from a command sent BEFORE a successful restart is ignored,
    // while a fresh 409 restart_required AFTER restart IS surfaced.
    const staleSubmit = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const staleResume = deferred<{ ok: boolean }>();
    const restartErr = new ApiError(409, "conflict", "restart required", {
      reason: "restart_required",
    });
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(staleSubmit.promise)
      .mockRejectedValueOnce(restartErr);
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockReturnValueOnce(staleResume.promise)
      .mockRejectedValueOnce(restartErr);

    const getRestartEpoch = (n: string, s: string) => session2.getRestartEpoch(n, s);
    const composer = new ComposerStore(createMockApi({ submitInput }), undefined, {
      ledger: ledger2,
      getRestartEpoch,
    });
    const queue = new QueueStore(createMockApi({ resumeQueueGuarded }), {
      ledger: ledger2,
      getRestartEpoch,
    });
    const guardedNode = { supportsGuardedResume: true };
    const cursor = { nodeEpoch: "epoch-1", seq: 5 };

    composer.setDraftText("node-1", "sess-1", "Draft before restart");
    const submitBefore = composer.submitInput("node-1", "sess-1", "send");
    const resumeBefore = queue.resumeQueue("node-1", "sess-1", cursor, { node: guardedNode });

    // Successful restart bumps restartEpoch
    await session2.restart();
    expect(restartSession).toHaveBeenCalledTimes(2);
    expect(session2.getRestartEpoch("node-1", "sess-1")).toBe(1);

    // Late 409s from before restart arrive -> must NOT re-show restart prompt
    staleSubmit.reject(restartErr);
    staleResume.reject(restartErr);
    await Promise.all([submitBefore, resumeBefore]);
    expect(composer.getDraft("node-1", "sess-1").restartRequired).toBe(false);
    expect(composer.getDraft("node-1", "sess-1").error).toBeNull();
    expect(composer.getDraft("node-1", "sess-1").text).toBe("Draft before restart");
    expect(queue.getState("node-1", "sess-1").resume.restartRequired).toBe(false);
    expect(queue.getState("node-1", "sess-1").resume.error).toBeNull();

    // Subsequent real 409 AFTER restart MUST still be shown
    await composer.submitInput("node-1", "sess-1", "send");
    expect(composer.getDraft("node-1", "sess-1").restartRequired).toBe(true);
    await queue.resumeQueue("node-1", "sess-1", cursor, { node: guardedNode });
    expect(queue.getState("node-1", "sess-1").resume.restartRequired).toBe(true);
  });

  it("persists guarded uncertain queue Resume with cursor across reload, clears on superseded pause/epoch/unpause, keeps honest legacy wording, and tolerates storage failure", async () => {
    const storage = createMemoryStorage();
    const guardedNode = { supportsGuardedResume: true };
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Resume dropped"))
      .mockResolvedValueOnce({ ok: true });

    const ledger1 = new SessionCommandRecoveryLedger(storage);
    const queue1 = new QueueStore(createMockApi({ resumeQueueGuarded }), { ledger: ledger1 });
    await queue1.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 5 }, { node: guardedNode });
    expect(queue1.getState("node-1", "sess-1").resume.uncertain).toBe(true);
    expect(queue1.getState("node-1", "sess-1").resume.error).not.toContain("даже после новой паузы");
    expect(queue1.getState("node-1", "sess-1").resume.error).toContain("Более новую остановку она не отменит");
    const persisted = storage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(persisted).toContain("queue_resume");
    expect(persisted).toContain("epoch-1");

    // Reload with empty memory while queue is still on the same pause (seq=5)
    const ledger2 = new SessionCommandRecoveryLedger(storage);
    const queue2 = new QueueStore(createMockApi({ resumeQueueGuarded }), { ledger: ledger2 });
    expect(queue2.getState("node-1", "sess-1").resume.uncertain).toBe(true);
    expect(queue2.getState("node-1", "sess-1").resume.fromStorage).toBe(true);
    expect(queue2.getState("node-1", "sess-1").resume.guardedCursor).toEqual({
      nodeEpoch: "epoch-1",
      seq: 5,
    });

    // Fresh snapshot still on the same pause (no newer session/queue event) -> keeps warning, blocks duplicate
    queue2.reconcileWithSession(
      "node-1",
      "sess-1",
      [],
      [],
      "stream-root",
      true,
      true,
      { nodeEpoch: "epoch-1", seq: 5 },
    );
    expect(queue2.getState("node-1", "sess-1").resume.uncertain).toBe(true);
    expect(queue2.getState("node-1", "sess-1").resume.error).toContain("прежней паузе");
    await queue2.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 5 }, { node: guardedNode });
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(1);

    // Newer Stop (session event at seq=6, still paused) supersedes the old guarded cursor -> clears stale warning so user can resume explicitly
    queue2.reconcileWithSession(
      "node-1",
      "sess-1",
      [],
      [makeSessionUpdateEvent(6, "interrupted", true, "sess-1")],
      "stream-root",
      true,
      false,
      { nodeEpoch: "epoch-1", seq: 6 },
    );
    expect(queue2.getState("node-1", "sess-1").resume.uncertain).toBe(false);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // New explicit resume succeeds with the updated cursor
    await queue2.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 6 }, { node: guardedNode });
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-1", "sess-1", {
      nodeEpoch: "epoch-1",
      seq: 6,
    });

    // Legacy unconditional queue_resume record (no nodeEpoch/seq) keeps honest legacy wording even on newer pause
    const legacyStorage = createMemoryStorage();
    legacyStorage.setItem(
      SESSION_COMMAND_RECOVERY_STORAGE_KEY,
      JSON.stringify([
        { version: 1, kind: "queue_resume", nodeId: "node-1", sessionId: "sess-legacy", status: "uncertain" },
      ]),
    );
    const legacyQueue = new QueueStore(createMockApi({ resumeQueueGuarded }), {
      ledger: new SessionCommandRecoveryLedger(legacyStorage),
    });
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.guardedCursor).toBeNull();
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.error).toContain("старая команда");
    legacyQueue.reconcileWithSession(
      "node-1",
      "sess-legacy",
      [],
      [makeSessionUpdateEvent(9, "interrupted", true, "sess-legacy")],
      "stream-root",
      true,
      true,
      { nodeEpoch: "epoch-1", seq: 9 },
    );
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.uncertain).toBe(true);
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.error).toContain("старая команда");

    // Authoritative !queuePaused MUST NOT clear legacy unguarded record without command link:
    // the delayed legacy request can still unpause a subsequent pause until explicitly dismissed.
    legacyQueue.reconcileWithSession("node-1", "sess-legacy", [], [], "stream-root", false, false);
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.uncertain).toBe(true);
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.guardedCursor).toBeNull();
    expect(legacyStorage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(true);

    // Explicit dismissal clears the legacy record and storage
    legacyQueue.dismissResumeError("node-1", "sess-legacy");
    expect(legacyQueue.getState("node-1", "sess-legacy").resume.uncertain).toBe(false);
    expect(legacyStorage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);

    // Storage failure degrades honestly to in-memory operation
    const failingStorage: KeyValueStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => {},
    };
    const failingLedger = new SessionCommandRecoveryLedger(failingStorage);
    const queue3 = new QueueStore(
      createMockApi({
        resumeQueueGuarded: vi.fn().mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Drop")),
      }),
      { ledger: failingLedger },
    );
    await queue3.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 1 }, { node: guardedNode });
    expect(queue3.getState("node-1", "sess-1").resume.uncertain).toBe(true);
    expect(failingLedger.storageWarning).toBe(STORAGE_UNAVAILABLE_RECOVERY_WARNING);

    // Explicit dismissal works even when storage is failing
    queue3.dismissResumeError("node-1", "sess-1");
    expect(queue3.getState("node-1", "sess-1").resume.uncertain).toBe(false);
  });

  it("ignores stale Stop/Resume responses after confirmed session deletion (clearSessions)", async () => {
    const storage = createMemoryStorage();
    const pendingStop = deferred<{ ok: boolean }>();
    const pendingResume = deferred<{ ok: boolean }>();
    const ledger = new SessionCommandRecoveryLedger(storage);
    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession: vi.fn(() => pendingStop.promise) }),
      undefined,
      undefined,
      undefined,
      ledger,
    );
    const queue = new QueueStore(
      createMockApi({ resumeQueueGuarded: vi.fn(() => pendingResume.promise) }),
      { ledger },
    );

    const subId = session.open("node-1", "sess-del");
    deliverSnapshot(session, subId, { nodeId: "node-1", sessionId: "sess-del", status: "running" });

    const stopP = session.stop();
    const resumeP = queue.resumeQueue(
      "node-1",
      "sess-del",
      { nodeEpoch: "epoch-1", seq: 1 },
      { node: { supportsGuardedResume: true } },
    );

    ledger.clearSessions("node-1", ["sess-del"]);
    session.clearControlSessions("node-1", ["sess-del"]);
    queue.clearSessions("node-1", ["sess-del"]);

    pendingStop.reject(new ApiError(502, "peer_outcome_uncertain", "Late stop 502"));
    pendingResume.reject(new ApiError(502, "peer_outcome_uncertain", "Late resume 502"));
    await Promise.all([stopP, resumeP]);

    expect(session.stopPhase).toBe("idle");
    expect(queue.getState("node-1", "sess-del").resume.uncertain).toBe(false);
    expect(storage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });
});
