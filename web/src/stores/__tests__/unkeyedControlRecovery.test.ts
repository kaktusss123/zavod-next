import { describe, expect, it, vi } from "vitest";
import {
  createMockApi,
  makeRootStream,
  makeSession,
} from "../../components/__tests__/shellFixtures.js";
import type { StreamEvent, WSClientFrame } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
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

describe("In-memory session-control operations (Stop, Restart, Resume) across races and deletion", () => {
  it("preserves uncertain Stop across A -> B -> A navigation, isolates nodes, never auto-retries, and keeps uncertainty until explicit dismiss", async () => {
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));

    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession }),
    );

    const subA = session.open("node-1", "sess-A");
    deliverSnapshot(session, subA, {
      nodeId: "node-1",
      sessionId: "sess-A",
      status: "running",
      events: [makeTurnEvent(1, "turn-1", "started", "sess-A")],
    });

    await session.stop();
    expect(stopSession).toHaveBeenCalledTimes(1);
    expect(session.stopPhase).toBe("uncertain");

    // Navigate A -> B -> A and another node with same sessionId: isolated to node-1::sess-A
    const subB = session.open("node-1", "sess-B");
    deliverSnapshot(session, subB, { nodeId: "node-1", sessionId: "sess-B", status: "running" });
    expect(session.stopPhase).toBe("idle");

    session.open("node-2", "sess-A");
    expect(session.stopPhase).toBe("idle");

    const subA2 = session.open("node-1", "sess-A");
    expect(session.stopPhase).toBe("uncertain");
    deliverSnapshot(session, subA2, {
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
    expect(session.stopPhase).toBe("uncertain");
    expect(session.stopError).toContain("выполняет ход");
    await session.stop();
    expect(stopSession).toHaveBeenCalledTimes(1);

    // Another client's stopping + interrupted does not erase uncertain Stop until explicit dismiss
    session.handleFrame({
      type: "session.events",
      subId: subA2,
      nodeId: "node-1",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        makeSessionUpdateEvent(4, "stopping", true, "sess-A"),
        makeTurnEvent(5, "turn-2", "interrupted", "sess-A"),
        makeSessionUpdateEvent(6, "interrupted", true, "sess-A"),
      ],
    });
    expect(session.session?.status).toBe("interrupted");
    expect(session.confirmedStop).toBe(true);
    expect(session.stopPhase).toBe("uncertain");
    expect(session.stopError).toContain("прервана");

    // Turn 3 starts after another client's stop -> warning stays active
    session.handleFrame({
      type: "session.events",
      subId: subA2,
      nodeId: "node-1",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        makeTurnEvent(7, "turn-3", "started", "sess-A"),
        makeSessionUpdateEvent(8, "running", true, "sess-A"),
      ],
    });
    expect(session.session?.status).toBe("running");
    expect(session.stopPhase).toBe("uncertain");
    expect(session.stopError).toContain("выполняет ход");
    await session.stop();
    expect(stopSession).toHaveBeenCalledTimes(1);

    // Explicit dismissal clears uncertainty
    session.dismissStopError();
    expect(session.stopPhase).toBe("idle");
    expect(session.stopError).toBeNull();
  });

  it("waits for HTTP result on requesting Stop instead of attributing early WS stopping to it, avoids sticking in requested after HTTP 200 on a new turn, and preserves direct Stop completion", async () => {
    const stop1 = deferred<{ ok: boolean }>();
    const stop2 = deferred<{ ok: boolean }>();
    const stop3 = deferred<{ ok: boolean }>();
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockReturnValueOnce(stop1.promise)
      .mockReturnValueOnce(stop2.promise)
      .mockReturnValueOnce(stop3.promise);
    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession }),
    );

    const subId = session.open("node-1", "sess-1");
    deliverSnapshot(session, subId, {
      status: "running",
      events: [makeTurnEvent(1, "turn-1", "started")],
    });

    // 1. Client A sends Stop; client B stops turn-1 BEFORE A's HTTP settles -> A gets 502.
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

    stop1.reject(new ApiError(502, "peer_outcome_uncertain", "Late 502"));
    await stopPromise1;
    expect(session.stopPhase).toBe("uncertain");
    expect(session.stopError).not.toBeNull();

    session.dismissStopError();
    expect(session.stopPhase).toBe("idle");

    // 2. Client A sends Stop on turn-2; client B stops turn-2 AND turn-3 starts BEFORE A's HTTP 200.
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

    // 3. Direct Stop HTTP 200 on turn-3 -> requested -> WS stopping + interrupted -> completed
    const stopPromise3 = session.stop();
    expect(session.stopPhase).toBe("requesting");
    stop3.resolve({ ok: true });
    await stopPromise3;
    expect(session.stopPhase).toBe("requested");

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

  it("blocks duplicate restart while uncertain and fences late 409 restart_required via restartEpoch", async () => {
    const restartSession = vi
      .fn<ZavodApi["restartSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Drop"))
      .mockResolvedValueOnce({ ok: true });

    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ restartSession }),
    );
    session.open("node-1", "sess-1");
    await session.restart();
    expect(session.restartPhase).toBe("uncertain");

    // Duplicate restart is blocked until explicit dismiss
    await session.restart();
    expect(restartSession).toHaveBeenCalledTimes(1);

    session.dismissRestartError();
    expect(session.restartPhase).toBe("idle");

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

    const getRestartEpoch = (n: string, s: string) => session.getRestartEpoch(n, s);
    const composer = new ComposerStore(createMockApi({ submitInput }), undefined, {
      getRestartEpoch,
    });
    const queue = new QueueStore(createMockApi({ resumeQueueGuarded }), {
      getRestartEpoch,
    });
    const cursor = { nodeEpoch: "epoch-1", seq: 5 };

    composer.setDraftText("node-1", "sess-1", "Draft before restart");
    const submitBefore = composer.submitInput("node-1", "sess-1", "send");
    const resumeBefore = queue.resumeQueue("node-1", "sess-1", cursor);

    // Successful restart bumps restartEpoch
    await session.restart();
    expect(restartSession).toHaveBeenCalledTimes(2);
    expect(session.getRestartEpoch("node-1", "sess-1")).toBe(1);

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
    await queue.resumeQueue("node-1", "sess-1", cursor);
    expect(queue.getState("node-1", "sess-1").resume.restartRequired).toBe(true);
  });

  it("tracks guarded uncertain queue Resume with cursor, blocks duplicate on same pause, and clears on superseded pause", async () => {
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Resume dropped"))
      .mockResolvedValueOnce({ ok: true });

    const queue = new QueueStore(createMockApi({ resumeQueueGuarded }));
    await queue.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 5 });
    expect(queue.getState("node-1", "sess-1").resume.uncertain).toBe(true);
    expect(queue.getState("node-1", "sess-1").resume.error).toContain("Более новую остановку она не отменит");
    expect(queue.getState("node-1", "sess-1").resume.guardedCursor).toEqual({
      nodeEpoch: "epoch-1",
      seq: 5,
    });

    // Fresh snapshot still on the same pause (no newer session/queue event) -> keeps warning, blocks duplicate
    queue.reconcileWithSession(
      "node-1",
      "sess-1",
      [],
      [],
      "stream-root",
      true,
      true,
      { nodeEpoch: "epoch-1", seq: 5 },
    );
    expect(queue.getState("node-1", "sess-1").resume.uncertain).toBe(true);
    await queue.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 5 });
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(1);

    // Newer Stop (session event at seq=6, still paused) supersedes the old guarded cursor
    queue.reconcileWithSession(
      "node-1",
      "sess-1",
      [],
      [makeSessionUpdateEvent(6, "interrupted", true, "sess-1")],
      "stream-root",
      true,
      false,
      { nodeEpoch: "epoch-1", seq: 6 },
    );
    expect(queue.getState("node-1", "sess-1").resume.uncertain).toBe(false);

    // New explicit resume succeeds with the updated cursor
    await queue.resumeQueue("node-1", "sess-1", { nodeEpoch: "epoch-1", seq: 6 });
    expect(resumeQueueGuarded).toHaveBeenCalledTimes(2);
    expect(resumeQueueGuarded).toHaveBeenLastCalledWith("node-1", "sess-1", {
      nodeEpoch: "epoch-1",
      seq: 6,
    });
  });

  it("ignores stale Stop/Resume responses after confirmed session deletion (clearSessions)", async () => {
    const pendingStop = deferred<{ ok: boolean }>();
    const pendingResume = deferred<{ ok: boolean }>();
    const session = new SessionStore(
      createFakeTransport(),
      createMockApi({ stopSession: vi.fn(() => pendingStop.promise) }),
    );
    const queue = new QueueStore(
      createMockApi({ resumeQueueGuarded: vi.fn(() => pendingResume.promise) }),
    );

    const subId = session.open("node-1", "sess-del");
    deliverSnapshot(session, subId, { nodeId: "node-1", sessionId: "sess-del", status: "running" });

    const stopP = session.stop();
    const resumeP = queue.resumeQueue(
      "node-1",
      "sess-del",
      { nodeEpoch: "epoch-1", seq: 1 },
    );

    session.clearControlSessions("node-1", ["sess-del"]);
    queue.clearSessions("node-1", ["sess-del"]);

    pendingStop.reject(new ApiError(502, "peer_outcome_uncertain", "Late stop 502"));
    pendingResume.reject(new ApiError(502, "peer_outcome_uncertain", "Late resume 502"));
    await Promise.all([stopP, resumeP]);

    expect(session.stopPhase).toBe("idle");
    expect(queue.getState("node-1", "sess-del").resume.uncertain).toBe(false);
  });
});
