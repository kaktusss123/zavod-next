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

  it("restores attachments and secret files on not_sent/uncertain, suppresses restore after user edit+clear, handles staged WS-before-HTTP, and isolates a second command submitted during dispatching", async () => {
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

    // 1. Restores uploads and selectedSecretFileIds on both not_sent and owner_uncertain.
    for (const outcome of ["not_sent", "uncertain"] as const) {
      let idSeq = 0;
      const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
        async (_n, _s, attachmentId, file) => ({
          id: attachmentId,
          name: file.name,
          relativePath: `uploads/${file.name}`,
          mimeType: file.type || "text/plain",
          sizeBytes: file.size,
          createdAt: "2026-12-07T00:00:00Z",
        }),
      );
      const submitInput = vi.fn<ZavodApi["submitInput"]>().mockResolvedValueOnce({
        commandId: "id-2",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: `att-att-${outcome}`,
        deliveryState: "dispatching",
      });
      const composer = new ComposerStore(
        createMockApi({ putSessionUpload, submitInput }),
        () => `id-${++idSeq}`,
      );
      await composer.uploadFiles("node-1", "sess-1", [
        new File(["log data"], "report.txt", { type: "text/plain" }),
      ]);
      composer.toggleSecretFile("node-1", "sess-1", "sec-1");
      composer.setDraftText("node-1", "sess-1", `With files ${outcome}`);
      await composer.submitInput("node-1", "sess-1", "send");

      expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
        text: "",
        uploads: [],
        selectedSecretFileIds: [],
      });

      composer.reconcileWithSession("node-1", "sess-1", [], [
        makeUserEvent(1, "id-2", `att-att-${outcome}`, "dispatching"),
        makeTurnEvent(2, `att-att-${outcome}`, outcome),
      ]);

      const restored = composer.getDraft("node-1", "sess-1");
      expect(restored.text).toBe(`With files ${outcome}`);
      expect(restored.selectedSecretFileIds).toEqual(["sec-1"]);
      expect(restored.uploads).toHaveLength(1);
      expect(restored.uploads[0]).toMatchObject({
        localId: "id-1",
        status: "accepted",
        name: "report.txt",
        ref: { id: "id-1", name: "report.txt" },
      });
    }

    // 2. User edits and then clears draft back to empty -> do NOT restore old text on not_sent.
    const submitEditClear = vi.fn<ZavodApi["submitInput"]>().mockResolvedValueOnce({
      commandId: "cmd-edit-clear",
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "att-edit-clear",
      deliveryState: "dispatching",
    });
    const composerEditClear = new ComposerStore(
      createMockApi({ submitInput: submitEditClear }),
      () => "cmd-edit-clear",
    );
    composerEditClear.setDraftText("node-1", "sess-1", "Original prompt");
    await composerEditClear.submitInput("node-1", "sess-1", "send");
    expect(composerEditClear.getDraft("node-1", "sess-1").text).toBe("");
    composerEditClear.setDraftText("node-1", "sess-1", "Temp");
    composerEditClear.setDraftText("node-1", "sess-1", "");
    composerEditClear.reconcileWithSession("node-1", "sess-1", [], [
      makeUserEvent(1, "cmd-edit-clear", "att-edit-clear", "dispatching"),
      makeTurnEvent(2, "att-edit-clear", "not_sent"),
    ]);
    expect(composerEditClear.getDraft("node-1", "sess-1").text).toBe("");
    expect(composerEditClear.getDraft("node-1", "sess-1").notSent).toBe(true);

    // 3. Staged WS-before-HTTP: WS dispatching clears draft while submitting=true,
    //    then WS terminal restores it, then late HTTP dispatching never regresses terminal state.
    for (const outcome of ["not_sent", "uncertain"] as const) {
      const req = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
      const submitInput = vi.fn<ZavodApi["submitInput"]>().mockReturnValueOnce(req.promise);
      const composer = new ComposerStore(createMockApi({ submitInput }), () => `cmd-staged-${outcome}`);
      composer.setDraftText("node-1", "sess-1", `Staged ${outcome}`);
      const p = composer.submitInput("node-1", "sess-1", "send");

      // Step A: WS dispatching arrives while HTTP is still pending.
      composer.reconcileWithSession("node-1", "sess-1", [], [
        makeUserEvent(1, `cmd-staged-${outcome}`, `att-staged-${outcome}`, "dispatching"),
      ]);
      expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
        text: "",
        submitting: true,
        deliveryAttemptId: `att-staged-${outcome}`,
      });

      // Step B: WS terminal outcome arrives before HTTP resolves.
      composer.reconcileWithSession("node-1", "sess-1", [], [
        makeUserEvent(1, `cmd-staged-${outcome}`, `att-staged-${outcome}`, "dispatching"),
        makeTurnEvent(2, `att-staged-${outcome}`, outcome),
      ]);
      expect(composer.getDraft("node-1", "sess-1").text).toBe(`Staged ${outcome}`);

      // Step C: Late HTTP dispatching resolves and must not erase or regress terminal state.
      req.resolve({
        commandId: `cmd-staged-${outcome}`,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: `att-staged-${outcome}`,
        deliveryState: "dispatching",
      });
      await p;
      if (outcome === "not_sent") {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: `Staged ${outcome}`,
          notSent: true,
          pendingSubmission: null,
        });
      } else {
        expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
          text: `Staged ${outcome}`,
          ownerUncertain: true,
          outcomeUncertain: true,
        });
      }
    }

    // 4. Submitting a second command (cmd-2) while cmd-1 is dispatching must NOT inherit cmd-1's deliveryAttemptId.
    let cmdSeq = 0;
    const req2 = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockResolvedValueOnce({
        commandId: "cmd-1",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "att-1",
        deliveryState: "dispatching",
      })
      .mockReturnValueOnce(req2.promise);
    const composer = new ComposerStore(
      createMockApi({ submitInput }),
      () => `cmd-${++cmdSeq}`,
    );

    composer.setDraftText("node-1", "sess-1", "First message");
    await composer.submitInput("node-1", "sess-1", "send");
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "",
      deliveryAttemptId: "att-1",
      submitting: false,
    });

    composer.setDraftText("node-1", "sess-1", "Second message");
    const p2 = composer.submitInput("node-1", "sess-1", "send");
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Second message",
      submitting: true,
      deliveryAttemptId: null,
      outcomeUncertain: false,
    });

    // WS events for att-1 (dispatching and delivered) must not prematurely clear or settle cmd-2.
    composer.reconcileWithSession("node-1", "sess-1", [], [
      makeUserEvent(1, "cmd-1", "att-1", "dispatching"),
      makeTurnEvent(2, "att-1", "delivered"),
    ]);
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Second message",
      submitting: true,
      deliveryAttemptId: null,
    });
    expect(composer.getDraft("node-1", "sess-1").pendingSubmission?.commandId).toBe("cmd-2");

    // If cmd-2 is rejected with 409 conflict, its text is preserved and error is surfaced.
    req2.reject(new ApiError(409, "conflict", "Session is busy"));
    await p2;
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "Second message",
      submitting: false,
      errorCode: "conflict",
      pendingSubmission: null,
    });
  });
});
