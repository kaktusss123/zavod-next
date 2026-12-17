import { describe, expect, it } from "vitest";
import type { Dialog } from "../../gen/client.js";
import type { DialogEventEvidence } from "../dialogAnswers.js";
import {
  isDialogReadyForDecision,
  reconcileDialogWithServer,
  type DialogOperation,
  type FrozenDialogAttempt,
} from "../dialogReconciliation.js";

function makeDialog(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "req-1",
    sessionId: "sess-1",
    streamId: "root",
    kind: "confirm",
    schemaJson: {},
    payloadJson: { availableDecisions: ["accept", "decline"] },
    state: "pending",
    createdAt: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

function makeAttempt(overrides: Partial<FrozenDialogAttempt> = {}): FrozenDialogAttempt {
  return {
    commandId: "cmd-1",
    nodeId: "node-1",
    sessionId: "sess-1",
    requestId: "req-1",
    streamId: "root",
    answer: { decision: "accept" },
    summaryText: "accept",
    isSecret: false,
    ...overrides,
  };
}

function makeEventEvidence(
  overrides: Partial<DialogEventEvidence> = {},
): DialogEventEvidence {
  return {
    latestState: "pending",
    seenCommandIds: new Set<string>(),
    seenDeliveryAttemptIds: new Set<string>(),
    latestSeq: 10,
    ...overrides,
  };
}

describe("reconcileDialogWithServer pending reopen transitions", () => {
  it("transitions dispatching and accepted ops to failed when a matching pending event arrives and enables retry", () => {
    const dialog = makeDialog({ state: "pending" });
    const attempt = makeAttempt({ commandId: "cmd-reopen" });
    const evInfo = makeEventEvidence({
      latestState: "pending",
      latestCommandId: "cmd-reopen",
      seenCommandIds: new Set(["cmd-reopen"]),
    });

    for (const op of [
      { kind: "dispatching", attempt },
      { kind: "accepted", attempt },
      { kind: "submitting", attempt, wasUncertain: false },
    ] satisfies DialogOperation[]) {
      const transition = reconcileDialogWithServer(
        dialog,
        op,
        undefined,
        evInfo,
        false,
      );
      expect(transition.operation).toMatchObject({
        kind: "failed",
        code: null,
      });
      expect(
        transition.operation?.kind === "failed" &&
          transition.operation.message.length > 0,
      ).toBe(true);
      expect(isDialogReadyForDecision(dialog, transition.operation)).toBe(true);
    }
  });

  it("transitions dispatching and accepted ops to failed on a fresh snapshot with state pending", () => {
    const dialog = makeDialog({ state: "pending" });
    const attempt = makeAttempt({ commandId: "cmd-snap" });

    for (const op of [
      { kind: "dispatching", attempt },
      { kind: "accepted", attempt },
    ] satisfies DialogOperation[]) {
      const transition = reconcileDialogWithServer(
        dialog,
        op,
        undefined,
        undefined,
        true,
      );
      expect(transition.operation).toMatchObject({
        kind: "failed",
        code: null,
      });
      expect(isDialogReadyForDecision(dialog, transition.operation)).toBe(true);
    }
  });

  it("does not fail an in-flight op on an unrelated initial pending event before answering arrives", () => {
    const dialog = makeDialog({ state: "pending" });
    const attempt = makeAttempt({ commandId: "cmd-inflight" });
    const initialOpenEvent = makeEventEvidence({
      latestState: "pending",
      latestCommandId: undefined,
    });

    for (const op of [
      { kind: "dispatching", attempt },
      { kind: "accepted", attempt },
      { kind: "submitting", attempt, wasUncertain: false },
    ] satisfies DialogOperation[]) {
      const transition = reconcileDialogWithServer(
        dialog,
        op,
        undefined,
        initialOpenEvent,
        false,
      );
      expect(transition.operation).toBeUndefined();
    }
  });

  it("does not fail submitting or network_uncertain on a fresh snapshot without matching commandId", () => {
    const dialog = makeDialog({ state: "pending" });
    const attempt = makeAttempt({ commandId: "cmd-unconfirmed" });

    for (const op of [
      { kind: "submitting", attempt, wasUncertain: false },
      {
        kind: "network_uncertain",
        attempt,
        message: "lost connection",
        code: "network_error",
      },
    ] satisfies DialogOperation[]) {
      const transition = reconcileDialogWithServer(
        dialog,
        op,
        undefined,
        undefined,
        true,
      );
      expect(transition.operation).toBeUndefined();
    }
  });
});
