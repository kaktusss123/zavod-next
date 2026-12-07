import { describe, expect, it } from "vitest";
import type { Stream, StreamEvent } from "../../gen/client.js";
import {
  hasConfirmedStop,
  resolveActiveRootTurnId,
  resolveClarificationTarget,
  resolveSteerAvailability,
  supportsGuardedDelivery,
} from "../steerTarget.js";

const rootStream: Stream = {
  id: "stream-root",
  sessionId: "sess-1",
  role: "root",
  title: "Main",
  harness: "codex",
  status: "running",
  startedAt: "2026-12-06T00:00:00Z",
};

const subagentStream: Stream = {
  id: "stream-sub",
  sessionId: "sess-1",
  parentStreamId: "stream-root",
  role: "subagent",
  title: "Child",
  harness: "codex",
  status: "running",
  startedAt: "2026-12-06T00:00:01Z",
};

function ev(
  seq: number,
  overrides: Partial<StreamEvent> & { payload: StreamEvent["payload"] },
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "stream-root",
    createdAt: `2026-12-06T00:00:${String(seq).padStart(2, "0")}Z`,
    ...overrides,
  };
}

describe("supportsGuardedDelivery and canonical root turnId resolution", () => {
  it("checks supportsGuardedDelivery strictly from explicit NodeInfo flag", () => {
    expect(supportsGuardedDelivery({ supportsGuardedDelivery: true })).toBe(true);
    expect(supportsGuardedDelivery({ supportsGuardedDelivery: false })).toBe(false);
    expect(supportsGuardedDelivery({})).toBe(false);
    expect(supportsGuardedDelivery(null)).toBe(false);
    expect(supportsGuardedDelivery(undefined)).toBe(false);
  });

  it("ignores child subagent turns, late delivery receipts on ended turns, not_sent turns, and non-turn events", () => {
    const running = { id: "sess-1", status: "running" as const };

    // 1. Subagent turn never overrides canonical root turnId
    const withSubagent: StreamEvent[] = [
      ev(1, { turnId: "root-t1", payload: { kind: "turn", status: "started" } }),
      ev(2, {
        streamId: "stream-sub",
        turnId: "sub-t9",
        payload: { kind: "turn", status: "started" },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [subagentStream, rootStream], withSubagent),
    ).toBe("root-t1");

    // 2. Late delivery evidence/receipt with status=started after root turn completed must NOT revive ended turn
    const lateReceiptAfterEnd: StreamEvent[] = [
      ev(1, { turnId: "root-t1", payload: { kind: "turn", status: "started" } }),
      ev(2, { turnId: "root-t1", payload: { kind: "turn", status: "completed" } }),
      ev(3, {
        turnId: "root-t1",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-late",
          deliveryEvidence: "registered",
        },
      }),
      ev(4, {
        payload: {
          kind: "queue",
          action: "paused",
          queuePaused: true,
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], lateReceiptAfterEnd),
    ).toBeNull();

    // 3. Initial user message that failed with not_sent is never an active turn
    const notSentOnly: StreamEvent[] = [
      ev(1, {
        turnId: "root-fail",
        payload: {
          kind: "message",
          role: "user",
          text: "Failed send",
          inputMode: "send",
          deliveryAttemptId: "att-fail",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        streamId: "",
        turnId: "root-fail",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-fail",
          deliveryState: "not_sent",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], notSentOnly),
    ).toBeNull();

    // 4. Turn generation advances cleanly from root-t1 to root-t2
    const nextGeneration: StreamEvent[] = [
      ev(1, { turnId: "root-t1", payload: { kind: "turn", status: "started" } }),
      ev(2, { turnId: "root-t1", payload: { kind: "turn", status: "completed" } }),
      ev(3, {
        turnId: "root-t2",
        payload: {
          kind: "message",
          role: "user",
          text: "Second turn",
          inputMode: "send",
          deliveryAttemptId: "att-2",
          deliveryState: "delivered",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], nextGeneration),
    ).toBe("root-t2");
  });

  it("returns null when session is not actively running or is restarting", () => {
    const events: StreamEvent[] = [
      ev(1, { turnId: "root-t1", payload: { kind: "turn", status: "started" } }),
    ];
    expect(
      resolveActiveRootTurnId(
        { id: "sess-1", status: "stopping" },
        [rootStream],
        events,
      ),
    ).toBeNull();
    expect(
      resolveActiveRootTurnId(
        { id: "sess-1", status: "interrupted" },
        [rootStream],
        events,
      ),
    ).toBeNull();
    expect(
      resolveActiveRootTurnId(
        { id: "sess-1", status: "running" },
        [rootStream],
        events,
        true,
      ),
    ).toBeNull();
  });

  it("explains each guarded steer unavailability reason honestly and resolves clarification target consistently", () => {
    const events: StreamEvent[] = [
      ev(1, { turnId: "root-t1", payload: { kind: "turn", status: "started" } }),
    ];
    const running = { id: "sess-1", status: "running" as const };
    const waiting = { id: "sess-1", status: "waiting_input" as const };
    const confirmedTurnId = resolveActiveRootTurnId(running, [rootStream], events);
    const waitingTurnId = resolveActiveRootTurnId(waiting, [rootStream], events);

    expect(
      resolveSteerAvailability({
        session: running,
        node: { supportsGuardedDelivery: true },
        capabilities: { supportsSteer: true },
        activeRootTurnId: confirmedTurnId,
      }),
    ).toEqual({ ok: true, expectedTurnId: "root-t1" });

    expect(
      resolveSteerAvailability({
        session: running,
        node: { supportsGuardedDelivery: false },
        capabilities: { supportsSteer: true },
        activeRootTurnId: confirmedTurnId,
      }),
    ).toMatchObject({ ok: false, reasonCode: "node_unsupported" });

    expect(
      resolveSteerAvailability({
        session: running,
        node: { supportsGuardedDelivery: true },
        capabilities: { supportsSteer: false },
        activeRootTurnId: confirmedTurnId,
      }),
    ).toMatchObject({ ok: false, reasonCode: "harness_unsupported" });

    expect(
      resolveSteerAvailability({
        session: running,
        node: { supportsGuardedDelivery: true },
        capabilities: { supportsSteer: true },
        activeRootTurnId: resolveActiveRootTurnId(running, [rootStream], []),
      }),
    ).toMatchObject({ ok: false, reasonCode: "turn_unconfirmed" });

    // Clarification target uses the same single availability calculation for running & waiting_input
    expect(
      resolveClarificationTarget({
        session: waiting,
        node: { supportsGuardedDelivery: true },
        capabilities: { supportsSteer: true },
        activeRootTurnId: waitingTurnId,
      }),
    ).toEqual({ kind: "steer", expectedTurnId: "root-t1" });

    expect(
      resolveClarificationTarget({
        session: running,
        node: { supportsGuardedDelivery: false },
        capabilities: { supportsSteer: true },
        activeRootTurnId: confirmedTurnId,
      }),
    ).toMatchObject({
      kind: "queue_only",
      reason: "Эта версия узла не поддерживает безопасное уточнение во время хода",
    });

    expect(
      resolveClarificationTarget({
        session: { id: "sess-1", status: "stopping" },
        node: { supportsGuardedDelivery: true },
        capabilities: { supportsSteer: true },
        activeRootTurnId: null,
      }),
    ).toMatchObject({ kind: "queue_only", reason: "Сейчас нет активного хода" });

    expect(
      resolveClarificationTarget({
        session: { id: "sess-1", status: "idle" },
        node: { supportsGuardedDelivery: true },
        capabilities: { supportsSteer: true },
        activeRootTurnId: null,
      }),
    ).toEqual({ kind: "send" });
  });

  it("ignores late output from an old turn while a new turn is active and never fabricates a turn from arbitrary actions", () => {
    const running = { id: "sess-1", status: "running" as const };
    const waiting = { id: "sess-1", status: "waiting_input" as const };

    // Late assistant message, thinking, and tool call from turn-1 must not override active turn-2
    const lateOldTurnOutput: StreamEvent[] = [
      ev(1, { turnId: "turn-1", payload: { kind: "turn", status: "started" } }),
      ev(2, { turnId: "turn-2", payload: { kind: "turn", status: "started" } }),
      ev(3, {
        turnId: "turn-1",
        payload: { kind: "message", role: "assistant", text: "Late chunk from turn-1" },
      }),
      ev(4, {
        turnId: "turn-1",
        payload: { kind: "thinking", text: "Late thought", finished: true },
      }),
      ev(5, {
        turnId: "turn-1",
        payload: { kind: "tool_call", toolCallId: "tc-1", name: "bash", status: "completed" },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], lateOldTurnOutput),
    ).toBe("turn-2");

    // Arbitrary assistant text, thinking, tool_call, steer, or dialog alone never fabricate a turnId
    const arbitraryOnly: StreamEvent[] = [
      ev(1, {
        turnId: "ghost-1",
        payload: { kind: "message", role: "assistant", text: "Stray text" },
      }),
      ev(2, {
        turnId: "ghost-2",
        payload: { kind: "thinking", text: "Stray thought", finished: false },
      }),
      ev(3, {
        turnId: "ghost-3",
        payload: { kind: "tool_call", toolCallId: "tc-2", name: "read", status: "running" },
      }),
      ev(4, {
        turnId: "ghost-4",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer only",
          inputMode: "steer",
          deliveryState: "delivered",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], arbitraryOnly),
    ).toBeNull();
    expect(
      resolveActiveRootTurnId(waiting, [rootStream], arbitraryOnly),
    ).toBeNull();

    // Open question in waiting_input preserves an already-confirmed root turn
    const openQuestionEvents: StreamEvent[] = [
      ev(1, { turnId: "turn-q", payload: { kind: "turn", status: "started" } }),
      ev(2, {
        turnId: "turn-q",
        payload: {
          kind: "dialog",
          dialog: {
            requestId: "req-1",
            sessionId: "sess-1",
            streamId: "stream-root",
            kind: "question",
            schemaJson: {},
            payloadJson: { title: "Proceed?" },
            state: "pending",
            createdAt: "2026-12-06T00:00:02Z",
          },
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(waiting, [rootStream], openQuestionEvents),
    ).toBe("turn-q");
  });

  it("supports harnesses without a separate turn started event while rejecting write-only, unconfirmed, or ambiguous receipts", () => {
    const running = { id: "sess-1", status: "running" as const };

    // Plain first user message without delivery tracking (e.g. harness without separate started)
    const plainFirstUser: StreamEvent[] = [
      ev(1, {
        turnId: "turn-plain",
        payload: { kind: "message", role: "user", text: "Start work" },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], plainFirstUser),
    ).toBe("turn-plain");

    // Queue dispatch confirmed with delivered
    const queueDispatch: StreamEvent[] = [
      ev(1, {
        turnId: "turn-q1",
        payload: {
          kind: "message",
          role: "user",
          text: "From queue",
          inputMode: "queue",
          deliveryAttemptId: "att-q1",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        streamId: "",
        turnId: "turn-q1",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-q1",
          deliveryState: "delivered",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], queueDispatch),
    ).toBe("turn-q1");

    // Write-only confirmation (`written`) does NOT confirm a dispatching turn
    const writeOnly: StreamEvent[] = [
      ev(1, {
        turnId: "turn-written",
        payload: {
          kind: "message",
          role: "user",
          text: "Only written",
          inputMode: "send",
          deliveryAttemptId: "att-w1",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        turnId: "turn-written",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-w1",
          deliveryEvidence: "written",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], writeOnly),
    ).toBeNull();

    // Ambiguous streamless/turnless receipt across duplicate deliveryAttemptId never confirms a turn
    const ambiguousReceipt: StreamEvent[] = [
      ev(1, {
        turnId: "turn-a",
        payload: {
          kind: "message",
          role: "user",
          text: "A",
          deliveryAttemptId: "att-dup",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        turnId: "turn-b",
        payload: {
          kind: "message",
          role: "user",
          text: "B",
          deliveryAttemptId: "att-dup",
          deliveryState: "dispatching",
        },
      }),
      ev(3, {
        streamId: "",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-dup",
          deliveryState: "delivered",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], ambiguousReceipt),
    ).toBeNull();
  });

  it("rejects legacy user delta fragments with uncertain state in all four orders while preserving independent turn started", () => {
    const running = { id: "sess-1", status: "running" as const };
    const orders = [
      ["dispatching", "uncertain"],
      ["uncertain", "dispatching"],
      ["delivered", "uncertain"],
      ["uncertain", "delivered"],
    ] as const;

    for (const [firstState, secondState] of orders) {
      const deltaEvents: StreamEvent[] = [
        ev(1, {
          turnId: "turn-delta",
          payload: {
            kind: "message",
            role: "user",
            text: "Hello ",
            delta: true,
            inputMode: "send",
            deliveryState: firstState,
          },
        }),
        ev(2, {
          turnId: "turn-delta",
          payload: {
            kind: "message",
            role: "user",
            text: "world",
            delta: true,
            inputMode: "send",
            deliveryState: secondState,
          },
        }),
      ];

      expect(
        resolveActiveRootTurnId(running, [rootStream], deltaEvents),
      ).toBeNull();

      // Independent authoritative turn(started) remains an independent source of activity.
      const withTurnStarted: StreamEvent[] = [
        ...deltaEvents,
        ev(3, {
          turnId: "turn-delta",
          payload: { kind: "turn", status: "started" },
        }),
      ];
      expect(
        resolveActiveRootTurnId(running, [rootStream], withTurnStarted),
      ).toBe("turn-delta");
    }

    // Interleaved steer registration receipt between inline user delta frames still blocks turn admission when uncertain.
    const interleavedSteerReg: StreamEvent[] = [
      ev(1, {
        turnId: "turn-interleave",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer note",
          inputMode: "steer",
          deliveryAttemptId: "att-steer-1",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        turnId: "turn-interleave",
        payload: {
          kind: "message",
          role: "user",
          text: "part2",
          delta: true,
          inputMode: "send",
          deliveryState: "dispatching",
        },
      }),
      ev(3, {
        turnId: "turn-interleave",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer-1",
          deliveryEvidence: "registered",
        },
      }),
      ev(4, {
        turnId: "turn-interleave",
        payload: {
          kind: "message",
          role: "user",
          text: "part4",
          delta: true,
          inputMode: "send",
          deliveryState: "uncertain",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], interleavedSteerReg),
    ).toBeNull();
  });

  it("enforces strict admission for turnless attempts, conflicting receipt turnIds, early/late receipts, evidence conflicts, and foreign negative receipts", () => {
    const running = { id: "sess-1", status: "running" as const };

    // 1. Single turnless user message + receipt with turnId must NOT authorize steering that turnId.
    const turnlessWithSingleReceipt: StreamEvent[] = [
      ev(1, {
        payload: {
          kind: "message",
          role: "user",
          text: "No turnId on message",
          inputMode: "send",
          deliveryAttemptId: "att-turnless",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        turnId: "turn-from-receipt",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-turnless",
          deliveryState: "delivered",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], turnlessWithSingleReceipt),
    ).toBeNull();

    // 2. Single turnless user message + two receipts with different turnIds in either order.
    for (const t1First of [true, false]) {
      const conflictingReceipts: StreamEvent[] = [
        ev(1, {
          payload: {
            kind: "message",
            role: "user",
            text: "Ambiguous turnless",
            inputMode: "send",
            deliveryAttemptId: "att-ambig",
            deliveryState: "dispatching",
          },
        }),
        ev(t1First ? 2 : 3, {
          turnId: "turn-1",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-ambig",
            deliveryState: "delivered",
          },
        }),
        ev(t1First ? 3 : 2, {
          turnId: "turn-2",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-ambig",
            deliveryState: "delivered",
          },
        }),
      ];
      expect(
        resolveActiveRootTurnId(running, [rootStream], conflictingReceipts),
      ).toBeNull();
    }

    // 3. Late negative outcome and conflicting evidence block turn admission.
    const lateNegative: StreamEvent[] = [
      ev(1, {
        turnId: "turn-late-neg",
        payload: {
          kind: "message",
          role: "user",
          text: "Initially delivered",
          inputMode: "send",
          deliveryAttemptId: "att-late-neg",
          deliveryState: "delivered",
        },
      }),
      ev(2, {
        streamId: "",
        turnId: "turn-late-neg",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-late-neg",
          deliveryEvidence: "rejected",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], lateNegative),
    ).toBeNull();

    const evidenceConflict: StreamEvent[] = [
      ev(1, {
        turnId: "turn-conflict",
        payload: {
          kind: "message",
          role: "user",
          text: "Conflicting evidence",
          inputMode: "send",
          deliveryAttemptId: "att-conflict",
          deliveryState: "dispatching",
        },
      }),
      ev(2, {
        turnId: "turn-conflict",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-conflict",
          deliveryEvidence: "completed",
        },
      }),
      ev(3, {
        turnId: "turn-conflict",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-conflict",
          deliveryEvidence: "failed",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], evidenceConflict),
    ).toBeNull();

    // 4. Early receipt (smaller seq than user message) confirms a regular root user attempt.
    const earlyReceipt: StreamEvent[] = [
      ev(1, {
        streamId: "",
        turnId: "turn-early",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-early",
          deliveryState: "delivered",
        },
      }),
      ev(2, {
        turnId: "turn-early",
        payload: {
          kind: "message",
          role: "user",
          text: "Early receipt send",
          inputMode: "send",
          deliveryAttemptId: "att-early",
          deliveryState: "dispatching",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream], earlyReceipt),
    ).toBe("turn-early");

    // 5. Foreign explicitly-addressed negative receipt must NOT poison a valid confirmed attempt.
    const foreignNegative: StreamEvent[] = [
      ev(1, {
        turnId: "turn-valid",
        payload: {
          kind: "message",
          role: "user",
          text: "Valid send",
          inputMode: "send",
          deliveryAttemptId: "att-shared",
          deliveryState: "delivered",
        },
      }),
      ev(2, {
        turnId: "turn-foreign",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-shared",
          deliveryState: "not_sent",
        },
      }),
      ev(3, {
        streamId: "stream-sub",
        turnId: "turn-valid",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-shared",
          deliveryState: "not_sent",
        },
      }),
    ];
    expect(
      resolveActiveRootTurnId(running, [rootStream, subagentStream], foreignNegative),
    ).toBe("turn-valid");

    // 6. Rejected or uncertain deliveries (either order, with or without written) never authorize steering.
    const blockedCases: ReadonlyArray<{
      withWritten?: boolean;
      evidence: Extract<StreamEvent["payload"], { kind: "turn" }>;
      receipt: Extract<StreamEvent["payload"], { kind: "turn" }>;
    }> = [
      {
        evidence: { kind: "turn", status: "failed", deliveryAttemptId: "att-b", deliveryEvidence: "rejected", errorCode: "rpc_error_-32600" },
        receipt: { kind: "turn", status: "failed", deliveryAttemptId: "att-b", deliveryState: "not_sent" },
      },
      {
        withWritten: true,
        evidence: { kind: "turn", status: "failed", deliveryAttemptId: "att-b", deliveryEvidence: "rejected", errorCode: "rpc_error_-32600" },
        receipt: { kind: "turn", status: "failed", deliveryAttemptId: "att-b", deliveryState: "not_sent" },
      },
      {
        evidence: { kind: "turn", status: "started", deliveryAttemptId: "att-b", deliveryEvidence: "acknowledged" },
        receipt: { kind: "turn", status: "uncertain", deliveryAttemptId: "att-b", deliveryState: "uncertain" },
      },
      {
        evidence: { kind: "turn", status: "failed", deliveryAttemptId: "att-b", deliveryEvidence: "rejected" },
        receipt: { kind: "turn", status: "uncertain", deliveryAttemptId: "att-b", deliveryState: "uncertain" },
      },
    ];
    for (const tc of blockedCases) {
      for (const evidenceFirst of [false, true]) {
        const tail: StreamEvent[] = [
          ...(tc.withWritten ? [ev(2, { turnId: "turn-b", payload: { kind: "turn", status: "started", deliveryAttemptId: "att-b", deliveryEvidence: "written" } })] : []),
          ev(evidenceFirst ? 3 : 4, { turnId: "turn-b", payload: tc.evidence }),
          ev(evidenceFirst ? 4 : 3, { streamId: "", turnId: "turn-b", payload: tc.receipt }),
        ];
        const events: StreamEvent[] = [
          ev(1, { turnId: "turn-b", payload: { kind: "message", role: "user", text: "Blocked send", inputMode: "send", deliveryAttemptId: "att-b", deliveryState: "dispatching" } }),
          ...tail,
        ];
        expect(resolveActiveRootTurnId(running, [rootStream], events)).toBeNull();
      }
    }
  });

  it("derives confirmed Stop strictly from authoritative stopping+queuePaused -> interrupted history", () => {
    const baseSession = {
      id: "sess-1",
      title: "Task",
      harness: "codex",
      workspaceDir: "/tmp/s",
      queuePaused: true,
      hasUncertain: false,
      sandboxRestartRequired: false,
      createdAt: "2026-12-06T00:00:00Z",
      updatedAt: "2026-12-06T00:00:00Z",
    };
    const interrupted = { id: "sess-1", status: "interrupted" as const };

    // Real Stop transition survives reload / metadata updates
    const realStopEvents: StreamEvent[] = [
      ev(1, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "stopping", queuePaused: true },
        },
      }),
      ev(2, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "interrupted", queuePaused: true },
        },
      }),
      ev(3, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, title: "Renamed", status: "interrupted", queuePaused: true },
        },
      }),
    ];
    expect(hasConfirmedStop(interrupted, [rootStream], realStopEvents)).toBe(true);
    expect(hasConfirmedStop({ id: "sess-1", status: "running" }, [rootStream], realStopEvents)).toBe(false);

    // Solitary interrupted without preceding stopping+queuePaused is NOT a confirmed Stop
    const solitaryInterrupted: StreamEvent[] = [
      ev(1, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "interrupted", queuePaused: true },
        },
      }),
    ];
    expect(hasConfirmedStop(interrupted, [rootStream], solitaryInterrupted)).toBe(false);

    // Restart (stopping without queuePaused) is NOT a confirmed Stop
    const restartEvents: StreamEvent[] = [
      ev(1, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "stopping", queuePaused: false },
        },
      }),
      ev(2, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "interrupted", queuePaused: false },
        },
      }),
    ];
    expect(hasConfirmedStop(interrupted, [rootStream], restartEvents)).toBe(false);

    // New turn after an old Stop invalidates the old Stop proof
    const oldStopThenNewTurn: StreamEvent[] = [
      ...realStopEvents,
      ev(4, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "running", queuePaused: true },
        },
      }),
      ev(5, {
        payload: {
          kind: "session",
          action: "updated",
          session: { ...baseSession, status: "interrupted", queuePaused: true },
        },
      }),
    ];
    expect(hasConfirmedStop(interrupted, [rootStream], oldStopThenNewTurn)).toBe(false);
  });
});
