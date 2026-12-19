import { describe, expect, it, vi } from "vitest";
import { createMockApi } from "../../components/__tests__/shellFixtures.js";
import type { Dialog } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { ComposerStore } from "../composer.svelte.js";
import { DialogStore } from "../dialogs.svelte.js";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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

describe("In-memory session command reconciliation across races and late HTTP", () => {
  it("preserves draft when Stop is requested while submission is in flight", async () => {
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise);

    const composer = new ComposerStore(createMockApi({ submitInput }), () => "cmd-stop-1");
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
    const req1 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(req1.promise);

    const composer = new ComposerStore(createMockApi({ submitInput }), () => "cmd-1");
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

    // Confirmed AND new user draft preserved despite identical text!
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Run tests",
      pendingSubmission: null,
      submitting: false,
      outcomeUncertain: false,
    });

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
  });

  it("never hides a newer pending/accepted dialog attempt on an arbitrary older historical event of the same question", async () => {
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
  });

  it("clears draft on HTTP dispatching and settles identically across HTTP-before-WS and WS-before-HTTP terminal outcomes", async () => {
    const makeUserEvent = (
      seq: number,
      commandId: string,
      deliveryAttemptId: string,
      deliveryState: "dispatching" | "delivered" | "not_sent" | "uncertain",
    ) => ({
      seq,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId: `turn-${seq}`,
      createdAt: "2026-12-07T00:00:10Z",
      payload: {
        kind: "message" as const,
        role: "user" as const,
        text: "payload",
        commandId,
        deliveryAttemptId,
        deliveryState,
      },
    });

    const makeTurnEvent = (
      seq: number,
      deliveryAttemptId: string,
      deliveryState: "delivered" | "not_sent" | "uncertain",
    ) => ({
      seq,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId: `turn-${seq}`,
      createdAt: "2026-12-07T00:00:11Z",
      payload: {
        kind: "turn" as const,
        status: deliveryState === "delivered" ? ("started" as const) : ("failed" as const),
        deliveryAttemptId,
        deliveryState,
      },
    });

    // 1. HTTP-before-WS: HTTP dispatching clears unmodified draft while retaining pendingSubmission;
    //    WS not_sent/uncertain restores the payload if the user has not typed a new draft.
    for (const outcome of ["delivered", "not_sent", "uncertain"] as const) {
      const req = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
      const submitInput = vi.fn<ZavodApi["submitInput"]>().mockReturnValueOnce(req.promise);
      const composer = new ComposerStore(createMockApi({ submitInput }), () => `cmd-h-${outcome}`);
      composer.setDraftText("node-1", "sess-1", `Draft ${outcome}`);
      const p = composer.submitInput("node-1", "sess-1", "send");

      req.resolve({
        commandId: `cmd-h-${outcome}`,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: `att-h-${outcome}`,
        deliveryState: "dispatching",
      });
      await p;

      // Once Phase 1 is accepted into the feed, composer clears immediately while pendingSubmission stays tracked.
      expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
        text: "",
        submitting: false,
        outcomeUncertain: false,
      });
      expect(composer.getDraft("node-1", "sess-1").pendingSubmission?.commandId).toBe(
        `cmd-h-${outcome}`,
      );

      // WS carries initial dispatching user message + terminal turn event (twice for idempotency).
      const events = [
        makeUserEvent(1, `cmd-h-${outcome}`, `att-h-${outcome}`, "dispatching"),
        makeTurnEvent(2, `att-h-${outcome}`, outcome),
      ];
      composer.reconcileWithSession("node-1", "sess-1", [], events);
      composer.reconcileWithSession("node-1", "sess-1", [], events);

      if (outcome === "delivered") {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: "",
          pendingSubmission: null,
          outcomeUncertain: false,
          error: null,
        });
      } else if (outcome === "not_sent") {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: `Draft ${outcome}`,
          pendingSubmission: null,
          outcomeUncertain: false,
        });
        expect(composer.getDraft("node-1", "sess-1").error).toBeTruthy();
      } else {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: `Draft ${outcome}`,
          outcomeUncertain: true,
        });
        expect(composer.getDraft("node-1", "sess-1").pendingSubmission?.commandId).toBe(
          `cmd-h-${outcome}`,
        );
      }
    }

    // 2. WS-before-HTTP: terminal WS outcome arrives BEFORE HTTP dispatching; late HTTP never regresses it.
    for (const outcome of ["delivered", "not_sent", "uncertain"] as const) {
      const req = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
      const submitInput = vi.fn<ZavodApi["submitInput"]>().mockReturnValueOnce(req.promise);
      const composer = new ComposerStore(createMockApi({ submitInput }), () => `cmd-w-${outcome}`);
      composer.setDraftText("node-1", "sess-1", `WS first ${outcome}`);
      const p = composer.submitInput("node-1", "sess-1", "send");

      composer.reconcileWithSession("node-1", "sess-1", [], [
        makeUserEvent(1, `cmd-w-${outcome}`, `att-w-${outcome}`, "dispatching"),
        makeTurnEvent(2, `att-w-${outcome}`, outcome),
      ]);

      req.resolve({
        commandId: `cmd-w-${outcome}`,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: `att-w-${outcome}`,
        deliveryState: "dispatching",
      });
      await p;

      if (outcome === "delivered") {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: "",
          pendingSubmission: null,
          outcomeUncertain: false,
        });
      } else if (outcome === "not_sent") {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: `WS first ${outcome}`,
          pendingSubmission: null,
          outcomeUncertain: false,
        });
        expect(composer.getDraft("node-1", "sess-1").error).toBeTruthy();
      } else {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: `WS first ${outcome}`,
          outcomeUncertain: true,
        });
        expect(composer.getDraft("node-1", "sess-1").pendingSubmission?.commandId).toBe(
          `cmd-w-${outcome}`,
        );
      }
    }

    // 3. Concurrent user edit while dispatching is preserved on both delivered and not_sent outcomes.
    for (const outcome of ["delivered", "not_sent"] as const) {
      const reqEdit = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
      const submitEdit = vi.fn<ZavodApi["submitInput"]>().mockReturnValueOnce(reqEdit.promise);
      const composerEdit = new ComposerStore(createMockApi({ submitInput: submitEdit }), () => `cmd-edit-${outcome}`);
      composerEdit.setDraftText("node-1", "sess-1", "First message");
      const pEdit = composerEdit.submitInput("node-1", "sess-1", "send");
      reqEdit.resolve({
        commandId: `cmd-edit-${outcome}`,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: `att-edit-${outcome}`,
        deliveryState: "dispatching",
      });
      await pEdit;
      expect(composerEdit.getDraft("node-1", "sess-1").text).toBe("");
      composerEdit.setDraftText("node-1", "sess-1", "Second message typed while dispatching");
      composerEdit.reconcileWithSession("node-1", "sess-1", [], [
        makeUserEvent(3, `cmd-edit-${outcome}`, `att-edit-${outcome}`, "dispatching"),
        makeTurnEvent(4, `att-edit-${outcome}`, outcome),
      ]);
      expect(composerEdit.getDraft("node-1", "sess-1")).toMatchObject({
        text: "Second message typed while dispatching",
        pendingSubmission: null,
        outcomeUncertain: false,
      });
    }

    // 4. Queue mode settles immediately on HTTP accepted without waiting for delivered.
    const submitQueue = vi.fn<ZavodApi["submitInput"]>().mockResolvedValueOnce({
      commandId: "cmd-queue",
      mode: "queue",
      accepted: true,
      replayed: false,
      deliveryState: "dispatching",
    });
    const composerQueue = new ComposerStore(createMockApi({ submitInput: submitQueue }), () => "cmd-queue");
    composerQueue.setDraftText("node-1", "sess-1", "Queued item");
    await composerQueue.submitInput("node-1", "sess-1", "queue");
    expect(composerQueue.getDraft("node-1", "sess-1")).toMatchObject({
      text: "",
      pendingSubmission: null,
      outcomeUncertain: false,
    });
  });
});
