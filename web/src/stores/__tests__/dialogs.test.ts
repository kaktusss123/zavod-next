import { describe, expect, it, vi } from "vitest";
import type { Dialog, Schemas, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import {
  canSubmitSingleClickOption,
  extractUserInputAnswerLines,
  formatDialogDeliveryStatus,
  formatUserInputAnswerSummary,
  formatUserInputDraftSummary,
  shouldGuardQuestionClick,
} from "../../lib/dialogAnswers.js";
import { formatDialogSeriesSummary } from "../../lib/dialogHistory.js";
import { buildRecoveryCopyText } from "../../lib/dialogRecoveryText.js";
import { freezePendingSubmission } from "../../lib/sessionSubmission.js";
import { projectStreamTurns } from "../../lib/xray.js";
import { ComposerStore } from "../composer.svelte.js";
import { DialogStore } from "../dialogs.svelte.js";

function makeUserInputDialog(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "req-1",
    sessionId: "sess-1",
    streamId: "stream-root",
    kind: "user_input",
    schemaJson: {
      type: "object",
      required: ["answers"],
      properties: { answers: { type: "object" } },
    },
    payloadJson: {
      questions: [
        {
          id: "env",
          header: "Окружение",
          question: "Куда выкатывать сборку?",
          options: [
            { label: "staging", description: "Тестовый стенд" },
            { label: "prod", description: "Рабочий контур" },
          ],
          isOther: true,
        },
      ],
    },
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
    ...overrides,
  };
}

function createMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unimplemented = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: unimplemented,
    listKnownProjects: unimplemented,
    getCreationReceipt: unimplemented,
    getInputReceipt: unimplemented,
    getSessionUpload: unimplemented,
    putSessionUpload: unimplemented,
    createSession: unimplemented,
    patchSession: unimplemented,
    deleteSession: unimplemented,
    submitInput: unimplemented,
    steerSession: unimplemented,
    updateQueuedMessageVersion: unimplemented,
    deleteQueuedMessageVersion: unimplemented,
    resumeQueueGuarded: unimplemented,
    stopSession: unimplemented,
    restartSession: unimplemented,
    respondDialog: unimplemented,
    attachProject: unimplemented,
    detachProject: unimplemented,
    inspectWorkspace: unimplemented,
    getLocalDiff: unimplemented,
    readSessionFile: unimplemented,
    uploadSessionFile: unimplemented,
    listPeers: unimplemented,
    createPeerInvite: unimplemented,
    connectPeer: unimplemented,
    removePeer: unimplemented,
    ...overrides,
  };
}

describe("dialogAnswers and dialogHistory helpers", () => {
  it("never upgrades historical dialogs to protocol_acked from current capability alone", () => {
    // Current capability alone cannot prove historical protocol_acked
    expect(
      formatDialogDeliveryStatus("answered", {
        currentCapabilityMode: "protocol_acked",
      }),
    ).toMatchObject({
      label: "Ответ передан",
      tone: "neutral",
      isProblem: false,
    });
    // Explicit recordedAckMode proves protocol_acked
    expect(
      formatDialogDeliveryStatus("answered", {
        recordedAckMode: "protocol_acked",
      }),
    ).toEqual({
      label: "Подтверждено исполнителем",
      tone: "online",
      isProblem: false,
    });
    // Current capability ceiling written_to_stdin is honest
    expect(
      formatDialogDeliveryStatus("answered", {
        currentCapabilityMode: "written_to_stdin",
      }),
    ).toEqual({
      label: "Записано в процесс",
      tone: "neutral",
      isProblem: false,
    });
    expect(formatDialogDeliveryStatus("answered")).toMatchObject({
      label: "Ответ передан",
      tone: "neutral",
      isProblem: false,
    });
    expect(
      formatDialogDeliveryStatus("uncertain", {
        recordedAckMode: "protocol_acked",
      }).isProblem,
    ).toBe(true);
    expect(
      formatDialogDeliveryStatus("failed", {
        currentCapabilityMode: "written_to_stdin",
      }).isProblem,
    ).toBe(true);
  });

  it("guards newly revealed next question against rapid repeat click at the same point", () => {
    const advance = { at: 1000, fromRequestId: "req-1", x: 120, y: 400 };
    const samePoint = { x: 120, y: 400 };
    const farPoint = { x: 300, y: 500 };

    const cases: Array<
      [string, { x: number | null; y: number | null }, number, number, boolean]
    > = [
      ["req-2", { x: 125, y: 405 }, 1150, 1, true],
      ["req-2", { x: 148, y: 400 }, 1400, 1, true],
      ["req-2", { x: 149, y: 400 }, 1150, 1, false],
      ["req-2", farPoint, 1150, 1, false],
      ["req-2", samePoint, 1401, 1, false],
      ["req-2", farPoint, 1150, 2, true],
      ["req-2", samePoint, 1484, 2, true],
      ["req-2", { x: null, y: null }, 5000, 3, true],
      ["req-2", samePoint, 1050, 0, false],
      ["req-1", samePoint, 1050, 1, false],
      ["req-1", samePoint, 1484, 2, false],
    ];
    for (const [reqId, coords, now, detail, expected] of cases) {
      expect(shouldGuardQuestionClick(advance, reqId, coords, now, detail)).toBe(expected);
    }
  });

  it("enables single-click option only for single non-secret question with options", () => {
    expect(
      canSubmitSingleClickOption([
        {
          id: "q1",
          question: "Pick one",
          options: [{ label: "A" }],
          isOther: false,
          isSecret: false,
        },
      ]),
    ).toBe(true);
    expect(
      canSubmitSingleClickOption([
        {
          id: "q1",
          question: "Secret",
          options: [{ label: "A" }],
          isOther: false,
          isSecret: true,
        },
      ]),
    ).toBe(false);
    expect(
      canSubmitSingleClickOption([
        { id: "q1", question: "One", options: [{ label: "A" }], isOther: false, isSecret: false },
        { id: "q2", question: "Two", options: [{ label: "B" }], isOther: false, isSecret: false },
      ]),
    ).toBe(false);
  });

  it("projects deduplicated user_input dialog series into feed history and redacts secrets", () => {
    const q1Pending = makeUserInputDialog({ requestId: "req-1", state: "pending" });
    const q1Answering = makeUserInputDialog({
      requestId: "req-1",
      state: "answering",
      answerJson: { answers: { env: { answers: ["staging"] } } },
    });
    const q1Answered = makeUserInputDialog({
      requestId: "req-1",
      state: "answered",
      answerJson: { answers: { env: { answers: ["staging"] } } },
    });
    const q2Secret = makeUserInputDialog({
      requestId: "req-2",
      state: "answered",
      payloadJson: {
        questions: [
          { id: "tok", header: "Токен", question: "Введите токен", isSecret: true },
        ],
      },
      answerJson: { answers: { tok: { answers: ["super-secret-value"] } } },
    });
    const permDialog: Dialog = {
      requestId: "perm-1",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "permissions",
      schemaJson: {},
      payloadJson: { reason: "Allow write", permissions: {} },
      state: "answered",
      createdAt: "2026-12-07T00:00:05Z",
    };

    expect(formatUserInputAnswerSummary(q2Secret)).toBe("");
    expect(extractUserInputAnswerLines(q2Secret)[0]).toMatchObject({
      isSecret: true,
      value: null,
    });

    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:01Z",
        payload: { kind: "dialog", dialog: q1Pending },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:02Z",
        payload: { kind: "dialog", dialog: q1Answering, commandId: "cmd-1" },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:03Z",
        payload: { kind: "dialog", dialog: q1Answered, commandId: "cmd-1" },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:04Z",
        payload: { kind: "dialog", dialog: q2Secret },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:05Z",
        payload: { kind: "dialog", dialog: permDialog },
      },
    ];

    const turns = projectStreamTurns(events, "stream-root", { sessionId: "sess-1" });
    expect(turns).toHaveLength(1);
    const seriesSeg = turns[0].segments.find((s) => s.kind === "dialog_series");
    expect(seriesSeg).toBeDefined();
    if (!seriesSeg || seriesSeg.kind !== "dialog_series") return;

    expect(seriesSeg.entries).toHaveLength(2);
    expect(seriesSeg.entries[0]).toMatchObject({
      requestId: "req-1",
      state: "answered",
      secretRedacted: false,
      lines: [{ id: "env", value: "staging", isSecret: false }],
    });
    expect(seriesSeg.entries[1]).toMatchObject({
      requestId: "req-2",
      state: "answered",
      secretRedacted: true,
      lines: [{ id: "tok", value: null, isSecret: true }],
    });
    expect(JSON.stringify(seriesSeg)).not.toContain("super-secret-value");
    expect(
      formatDialogSeriesSummary(seriesSeg.entries, {
        currentCapabilityMode: "written_to_stdin",
      }),
    ).toBe("Ответы на вопросы · записано 2 из 2");
    expect(
      formatDialogSeriesSummary(seriesSeg.entries, {
        currentCapabilityMode: "protocol_acked",
      }),
    ).toBe("Ответы на вопросы · передано 2 из 2");
    expect(
      formatDialogSeriesSummary(seriesSeg.entries, {
        recordedAckMode: "protocol_acked",
      }),
    ).toBe("Ответы на вопросы · подтверждено 2 из 2");
  });

  it("handles Object.prototype question IDs in history and draft summaries", () => {
    const questionsPayload = [
      { id: "constructor", header: "Ctor", question: "Constructor?" },
      { id: "__proto__", header: "Proto", question: "Proto?" },
      { id: "toString", header: "Str", question: "ToString?" },
    ];
    const cancelled = makeUserInputDialog({
      requestId: "constructor",
      state: "cancelled",
      payloadJson: { questions: questionsPayload },
    });
    const emptyAnswer = makeUserInputDialog({
      requestId: "req-empty-proto",
      state: "answered",
      payloadJson: { questions: questionsPayload },
      answerJson: { answers: {} },
    });
    const answered = makeUserInputDialog({
      requestId: "req-answered-proto",
      state: "answered",
      payloadJson: { questions: questionsPayload },
      answerJson: {
        answers: {
          constructor: { answers: ["  ctor\n  "] },
          ["__proto__"]: { answers: ["  proto  \n"] },
          toString: { answers: [] },
        },
      },
    });

    expect(extractUserInputAnswerLines(cancelled).map((l) => l.value)).toEqual([null, null, null]);
    expect(extractUserInputAnswerLines(emptyAnswer).map((l) => l.value)).toEqual([null, null, null]);
    expect(extractUserInputAnswerLines(answered).map((l) => l.value)).toEqual([
      "  ctor\n  ",
      "  proto  \n",
      null,
    ]);
    expect(formatUserInputAnswerSummary(answered)).toBe("Ctor:   ctor\n  \nProto:   proto  \n");

    const questions = questionsPayload.map((q) => ({
      ...q,
      options: [],
      isOther: false,
      isSecret: false,
    }));
    expect(formatUserInputDraftSummary(questions, {})).toBe("");
    expect(
      formatUserInputDraftSummary(questions, {
        constructor: { otherText: "  indented\n  " },
        ["__proto__"]: { otherText: "   \n" },
        toString: { otherText: "\ttrailing \n" },
      }),
    ).toBe("Ctor:   indented\n  \nStr: \ttrailing \n");
  });
});

describe("DialogStore addressing, reconciliation, and eviction", () => {
  it("isolates identical sessionId and requestId across two nodes and evicts resolved entries", async () => {
    let rejectMac!: (err: unknown) => void;
    let resolveVm!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_res, rej) => {
            rejectMac = rej;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveVm = res;
          }),
      );

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-${++seq}`,
    );

    const pMac = store.submitDialogAnswer(
      "node-mac",
      "shared-sess",
      "shared-req",
      { answers: { env: { answers: ["staging"] } } },
      { summaryText: "staging" },
    );
    const pVm = store.submitDialogAnswer(
      "node-vm",
      "shared-sess",
      "shared-req",
      { answers: { env: { answers: ["prod"] } } },
      { summaryText: "prod" },
    );

    resolveVm({
      commandId: "cmd-2",
      requestId: "shared-req",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });
    await pVm;

    rejectMac(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));
    await pMac;

    const macOp = store.getOperation("node-mac", "shared-sess", "shared-req");
    expect(macOp?.kind).toBe("network_uncertain");
    if (macOp?.kind === "network_uncertain") {
      expect(macOp.attempt.commandId).toBe("cmd-1");
    }
    // Accepted entry on node-vm stays hidden until WS/snapshot confirms, then evicts
    expect(store.getOperation("node-vm", "shared-sess", "shared-req")?.kind).toBe(
      "accepted",
    );
    expect(store.getEdit("node-vm", "shared-sess", "shared-req")).toEqual({});

    const answeredVm = makeUserInputDialog({
      sessionId: "shared-sess",
      requestId: "shared-req",
      state: "answered",
      answerJson: { answers: { env: { answers: ["prod"] } } },
    });
    store.reconcileWithSession(
      "node-vm",
      "shared-sess",
      [answeredVm],
      [
        {
          seq: 5,
          sessionId: "shared-sess",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:05Z",
          payload: { kind: "dialog", dialog: answeredVm, commandId: "cmd-2" },
        },
      ],
    );
    expect(store.getOperation("node-vm", "shared-sess", "shared-req")).toBeNull();
    // node-mac entry remains completely isolated
    expect(store.getOperation("node-mac", "shared-sess", "shared-req")?.kind).toBe(
      "network_uncertain",
    );
  });

  it("handles two independent answers in reverse order with delayed failure on first", async () => {
    let rejectQ1!: (err: unknown) => void;
    let resolveQ2!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_res, rej) => {
            rejectQ1 = rej;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveQ2 = res;
          }),
      );

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-${++seq}`,
    );

    const p1 = store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-1",
      { answers: { q1: { answers: ["A"] } } },
      { summaryText: "A" },
    );
    const p2 = store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-2",
      { answers: { q2: { answers: ["B"] } } },
      { summaryText: "B" },
    );

    resolveQ2({
      commandId: "cmd-2",
      requestId: "req-2",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });
    await p2;

    rejectQ1(new ApiError(503, "node_offline", "Node offline"));
    await p1;

    expect(store.getOperation("node-1", "sess-1", "req-2")?.kind).toBe("accepted");
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeUserInputDialog({ requestId: "req-2", state: "answered" })],
      [],
    );
    expect(store.getOperation("node-1", "sess-1", "req-2")).toBeNull();
    const op1 = store.getOperation("node-1", "sess-1", "req-1");
    expect(op1?.kind).toBe("failed");
    if (op1?.kind === "failed") {
      expect(op1.message).toContain("Машина не в сети");
    }
  });

  it("does not confirm our answer when another client answers with identical text and blocks late HTTP promotion", async () => {
    let resolveHttp!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>(
      () =>
        new Promise((res) => {
          resolveHttp = res;
        }),
    );
    const store = new DialogStore(createMockApi({ respondDialog }), () => "cmd-ours");

    const pending = store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-1",
      { answers: { env: { answers: ["staging"] } } },
      { summaryText: "staging" },
    );

    // Another client answers with the EXACT same text but a different commandId
    const otherAnswered = makeUserInputDialog({
      requestId: "req-1",
      state: "answered",
      answerJson: { answers: { env: { answers: ["staging"] } } },
    });
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [otherAnswered],
      [
        {
          seq: 10,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:10Z",
          payload: {
            kind: "dialog",
            dialog: otherAnswered,
            commandId: "cmd-other-client",
          },
        },
      ],
    );

    const beforeLateHttp = store.getOperation("node-1", "sess-1", "req-1");
    expect(beforeLateHttp?.kind).toBe("closed");
    if (beforeLateHttp?.kind === "closed") {
      expect(beforeLateHttp.reason).toContain("другом окне");
      expect(beforeLateHttp.preservedText).toBe("staging");
    }

    // Late HTTP 200 receipt must NOT promote or erase the closed state
    resolveHttp({
      commandId: "cmd-ours",
      requestId: "req-1",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });
    await pending;

    const afterLateHttp = store.getOperation("node-1", "sess-1", "req-1");
    expect(afterLateHttp?.kind).toBe("closed");
  });

  it("shows cautious message and preserves text on legacy node without commandId during dispatching", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockResolvedValue({
      commandId: "cmd-dispatch",
      requestId: "req-legacy",
      replayed: false,
      state: "answering",
      deliveryState: "dispatching",
    });
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-dispatch",
    );

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-legacy",
      { answers: { env: { answers: ["staging"] } } },
      { summaryText: "staging" },
    );
    expect(store.getOperation("node-1", "sess-1", "req-legacy")?.kind).toBe(
      "dispatching",
    );

    // Old node emits answered without commandId
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeUserInputDialog({ requestId: "req-legacy", state: "answered" })],
      [],
    );

    const op = store.getOperation("node-1", "sess-1", "req-legacy");
    expect(op?.kind).toBe("closed");
    if (op?.kind === "closed") {
      expect(op.reason).toContain("идентификатор команды");
      expect(op.preservedText).toBe("staging");
    }
  });

  it("ignores late HTTP 502 when WS already confirmed our exact commandId", async () => {
    let rejectHttp!: (err: unknown) => void;
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>(
      () =>
        new Promise((_res, rej) => {
          rejectHttp = rej;
        }),
    );
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-ws-first",
    );

    const pending = store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-1",
      { answers: { env: { answers: ["staging"] } } },
      { summaryText: "staging" },
    );

    const answeredDialog = makeUserInputDialog({
      requestId: "req-1",
      state: "answered",
      answerJson: { answers: { env: { answers: ["staging"] } } },
    });
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [answeredDialog],
      [
        {
          seq: 10,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:10Z",
          payload: {
            kind: "dialog",
            dialog: answeredDialog,
            commandId: "cmd-ws-first",
          },
        },
      ],
    );

    rejectHttp(new ApiError(502, "peer_outcome_uncertain", "Late proxy drop"));
    await pending;

    expect(store.getOperation("node-1", "sess-1", "req-1")).toBeNull();
  });

  it("replays exact frozen commandId and body on 502 even after server closes dialog, and preserves unaccepted text on 409", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response"))
      .mockResolvedValueOnce({
        commandId: "cmd-fixed-1",
        requestId: "req-1",
        replayed: true,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response 2"))
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"));

    let idSeq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-fixed-${++idSeq}`,
    );

    const answer1 = { answers: { env: { answers: ["staging"] } } };
    await store.submitDialogAnswer("node-1", "sess-1", "req-1", answer1, {
      summaryText: "staging",
    });

    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeUserInputDialog({ requestId: "req-1", state: "answered" })],
      [],
    );

    const beforeRetry = store.getOperation("node-1", "sess-1", "req-1");
    expect(beforeRetry?.kind).toBe("network_uncertain");
    if (beforeRetry?.kind === "network_uncertain") {
      expect(beforeRetry.attempt.commandId).toBe("cmd-fixed-1");
      expect(beforeRetry.serverStateNote).toContain("тем же ключом");
    }

    await store.retryDialogAnswer("node-1", "sess-1", "req-1");
    expect(respondDialog).toHaveBeenNthCalledWith(
      2,
      "node-1",
      "sess-1",
      "req-1",
      "cmd-fixed-1",
      answer1,
    );
    expect(store.getOperation("node-1", "sess-1", "req-1")).toBeNull();

    const answer2 = { answers: { env: { answers: ["prod"] } } };
    await store.submitDialogAnswer("node-1", "sess-1", "req-2", answer2, {
      summaryText: "prod",
    });
    await store.retryDialogAnswer("node-1", "sess-1", "req-2");
    const afterConflict = store.getOperation("node-1", "sess-1", "req-2");
    expect(afterConflict?.kind).toBe("closed");
    if (afterConflict?.kind === "closed") {
      expect(afterConflict.preservedText).toBe("prod");
    }
  });

  it("keeps dismissed owner_uncertain warning suppressed across resubscribes", () => {
    const store = new DialogStore(createMockApi());
    const uncertainDialog = makeUserInputDialog({
      requestId: "req-old-uncertain",
      state: "uncertain",
      answerJson: { answers: { env: { answers: ["staging"] } } },
    });

    store.reconcileWithSession("node-1", "sess-1", [uncertainDialog], []);
    expect(store.getOperation("node-1", "sess-1", "req-old-uncertain")?.kind).toBe(
      "owner_uncertain",
    );
    expect(store.isNoticeDismissed("node-1", "sess-1", "req-old-uncertain")).toBe(
      false,
    );

    store.dismissNotice("node-1", "sess-1", "req-old-uncertain");
    expect(store.isNoticeDismissed("node-1", "sess-1", "req-old-uncertain")).toBe(
      true,
    );

    // Subsequent snapshot/resubscribe with the same historical uncertain dialog
    store.reconcileWithSession("node-1", "sess-1", [uncertainDialog], []);
    expect(store.isNoticeDismissed("node-1", "sess-1", "req-old-uncertain")).toBe(
      true,
    );
  });

  it("preserves unsent draft text for copying when Stop cancels an open question", () => {
    const store = new DialogStore(createMockApi());
    const questions = [
      {
        id: "env",
        header: "Окружение",
        question: "Куда выкатывать сборку?",
        options: [{ label: "staging" }],
        isOther: true,
        isSecret: false,
      },
    ];

    store.setUserInputDraft("node-1", "sess-1", "req-stop", questions, "env", {
      useOther: true,
      otherText: "  canary-eu  \n",
    });

    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeUserInputDialog({ requestId: "req-stop", state: "cancelled" })],
      [],
    );

    const op = store.getOperation("node-1", "sess-1", "req-stop");
    expect(op?.kind).toBe("closed");
    if (op?.kind === "closed") {
      expect(op.reason).toBe("Вопрос отменён.");
      expect(op.preservedText).toBe("  canary-eu  \n");
    }
  });

  it("keeps two early HTTP receipts hidden while WS is delayed, blocks duplicate keys, and reconciles all edge cases", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockResolvedValueOnce({
        commandId: "cmd-1",
        requestId: "req-1",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "cmd-2",
        requestId: "req-2",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "cmd-3",
        requestId: "req-diverge",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "cmd-4",
        requestId: "req-late-fail",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "cmd-5",
        requestId: "req-gone",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      })
      .mockResolvedValueOnce({
        commandId: "cmd-6",
        requestId: "perm-1",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-${++seq}`,
    );

    const q1 = makeUserInputDialog({ requestId: "req-1", state: "pending" });
    const q2 = makeUserInputDialog({ requestId: "req-2", state: "pending" });
    const qDiverge = makeUserInputDialog({ requestId: "req-diverge", state: "pending" });
    const qLateFail = makeUserInputDialog({ requestId: "req-late-fail", state: "pending" });
    const qGone = makeUserInputDialog({ requestId: "req-gone", state: "pending" });
    const perm: Dialog = {
      requestId: "perm-1",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "permissions",
      schemaJson: {},
      payloadJson: { permissions: { fs: true } },
      state: "pending",
      createdAt: "2026-12-07T00:00:00Z",
    };

    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [q1, q2, qDiverge, qLateFail, qGone, perm],
      [],
      true,
    );

    // HTTP receipts succeed before any WS frame updates state
    await store.submitDialogAnswer("node-1", "sess-1", "req-1", { answers: { env: { answers: ["staging"] } } }, { summaryText: "staging" });
    await store.submitDialogAnswer("node-1", "sess-1", "req-2", { answers: { env: { answers: ["prod"] } } }, { summaryText: "prod" });
    await store.submitDialogAnswer("node-1", "sess-1", "req-diverge", { answers: { env: { answers: ["ours"] } } }, { summaryText: "ours" });
    await store.submitDialogAnswer("node-1", "sess-1", "req-late-fail", { answers: { env: { answers: ["try"] } } }, { summaryText: "try" });
    await store.submitDialogAnswer("node-1", "sess-1", "req-gone", { answers: { env: { answers: ["gone"] } } }, { summaryText: "gone" });
    await store.submitDialogAnswer("node-1", "sess-1", "perm-1", { permissions: {}, scope: "turn" });

    // Stale pending snapshot does NOT reactivate any accepted dialog
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [q1, q2, qDiverge, qLateFail, qGone, perm],
      [],
      false,
    );
    expect(store.getOperation("node-1", "sess-1", "req-1")?.kind).toBe("accepted");
    expect(store.getOperation("node-1", "sess-1", "req-2")?.kind).toBe("accepted");
    expect(store.getOperation("node-1", "sess-1", "perm-1")?.kind).toBe("accepted");

    // Duplicate submission with a new key is blocked for both questions and permissions
    expect(
      await store.submitDialogAnswer("node-1", "sess-1", "req-1", { answers: { env: { answers: ["other"] } } }),
    ).toBeNull();
    expect(
      await store.submitDialogAnswer("node-1", "sess-1", "perm-1", { permissions: {}, scope: "session" }),
    ).toBeNull();
    expect(respondDialog).toHaveBeenCalledTimes(6);

    // Delayed WS frames / fresh snapshot reconcile all cases accurately
    const q1Done = { ...q1, state: "answered" as const };
    const q2Done = { ...q2, state: "answered" as const };
    const qDivergeDone = { ...qDiverge, state: "answered" as const };
    const qLateFailDone = { ...qLateFail, state: "failed" as const };
    const permDone = { ...perm, state: "answered" as const };

    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [q1Done, q2Done, qDivergeDone, qLateFailDone, permDone], // req-gone disappeared
      [
        {
          seq: 11,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:11Z",
          payload: { kind: "dialog", dialog: q1Done, commandId: "cmd-1" },
        },
        // q2Done intentionally has NO commandId (legacy node) -> must evict cleanly without warning
        {
          seq: 12,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:12Z",
          payload: { kind: "dialog", dialog: q2Done },
        },
        {
          seq: 13,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:13Z",
          payload: { kind: "dialog", dialog: qDivergeDone, commandId: "cmd-other" },
        },
        {
          seq: 14,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:14Z",
          payload: { kind: "dialog", dialog: qLateFailDone, commandId: "cmd-4" },
        },
        {
          seq: 15,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:15Z",
          payload: { kind: "dialog", dialog: permDone, commandId: "cmd-6" },
        },
      ],
      true,
    );

    expect(store.getOperation("node-1", "sess-1", "req-1")).toBeNull();
    expect(store.getOperation("node-1", "sess-1", "req-2")).toBeNull();
    expect(store.getOperation("node-1", "sess-1", "req-gone")).toBeNull();
    expect(store.getOperation("node-1", "sess-1", "perm-1")).toBeNull();

    const divergeOp = store.getOperation("node-1", "sess-1", "req-diverge");
    expect(divergeOp?.kind).toBe("closed");
    if (divergeOp?.kind === "closed") {
      expect(divergeOp.reason).toContain("другом окне");
      expect(divergeOp.preservedText).toBe("ours");
    }

    expect(store.getOperation("node-1", "sess-1", "req-late-fail")?.kind).toBe("failed");
  });

  it("handles reverse order (WS answered before HTTP receipt) both with commandId and on legacy node without commandId", async () => {
    let resolveQ1!: (res: Schemas["RespondDialogResponse"]) => void;
    let resolveQ2!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementationOnce(
        () => new Promise((res) => { resolveQ1 = res; }),
      )
      .mockImplementationOnce(
        () => new Promise((res) => { resolveQ2 = res; }),
      );

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-rev-${++seq}`,
    );

    const p1 = store.submitDialogAnswer("node-1", "sess-1", "req-1", { answers: { env: { answers: ["staging"] } } }, { summaryText: "staging" });
    const p2 = store.submitDialogAnswer("node-1", "sess-1", "req-2", { answers: { env: { answers: ["prod"] } } }, { summaryText: "prod" });

    // WS arrives BEFORE HTTP receipts: req-1 has commandId, req-2 is from a legacy node without commandId
    const q1Done = makeUserInputDialog({ requestId: "req-1", state: "answered" });
    const q2Done = makeUserInputDialog({ requestId: "req-2", state: "answered" });
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [q1Done, q2Done],
      [
        {
          seq: 20,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:20Z",
          payload: { kind: "dialog", dialog: q1Done, commandId: "cmd-rev-1" },
        },
        {
          seq: 21,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:21Z",
          payload: { kind: "dialog", dialog: q2Done },
        },
      ],
    );

    expect(store.getOperation("node-1", "sess-1", "req-1")).toBeNull();
    expect(store.getOperation("node-1", "sess-1", "req-2")?.kind).toBe("submitting");

    resolveQ1({
      commandId: "cmd-rev-1",
      requestId: "req-1",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });
    resolveQ2({
      commandId: "cmd-rev-2",
      requestId: "req-2",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });
    await Promise.all([p1, p2]);

    // Both are cleanly evicted with no lingering accepted state
    expect(store.getOperation("node-1", "sess-1", "req-1")).toBeNull();
    expect(store.getOperation("node-1", "sess-1", "req-2")).toBeNull();
  });

  it("isolates raw drafts across nodes with colliding requestId, preserves unaccepted raw text on cancel, and never stores secrets", () => {
    const store = new DialogStore(createMockApi());
    store.setRawDraft("node-a", "sess-1", "req-1", '{"note":"from-node-a"}', false);
    store.setRawDraft("node-b", "sess-1", "req-1", '{"note":"from-node-b"}', false);
    store.setRawDraft("node-a", "sess-1", "req-secret", '{"token":"s3cr3t"}', true);

    expect(store.getEdit("node-a", "sess-1", "req-1").rawText).toBe('{"note":"from-node-a"}');
    expect(store.getEdit("node-b", "sess-1", "req-1").rawText).toBe('{"note":"from-node-b"}');
    expect(store.getEdit("node-a", "sess-1", "req-secret").rawText).toBeUndefined();

    const rawFallbackDialog = makeUserInputDialog({
      requestId: "req-1",
      payloadJson: { questions: [] },
      state: "cancelled",
    });
    store.reconcileWithSession("node-a", "sess-1", [rawFallbackDialog], []);

    const closedOp = store.getOperation("node-a", "sess-1", "req-1");
    expect(closedOp?.kind).toBe("closed");
    if (closedOp?.kind === "closed") {
      expect(closedOp.preservedText).toBe('{"note":"from-node-a"}');
    }
    expect(store.getEdit("node-b", "sess-1", "req-1").rawText).toBe('{"note":"from-node-b"}');
  });

  it("keeps userInputDraft without derived answer copy, blocks secret drafts, and replays exact frozen body after editing", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response"))
      .mockResolvedValueOnce({
        commandId: "cmd-frozen-1",
        requestId: "req-edit",
        replayed: true,
        state: "answered",
        deliveryState: "delivered",
      });

    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-frozen-1",
    );
    const questions = [
      {
        id: "env",
        header: "Окружение",
        question: "Куда выкатывать сборку?",
        options: [{ label: "staging" }, { label: "prod" }],
        isOther: true,
        isSecret: false,
      },
    ];
    const secretQuestions = [
      {
        id: "token",
        header: "Токен",
        question: "Введите токен",
        options: [],
        isOther: true,
        isSecret: true,
      },
    ];

    // Secret form draft is blocked and never stored.
    store.setUserInputDraft("node-1", "sess-1", "req-secret", secretQuestions, "token", {
      otherText: "s3cr3t",
    });
    expect(store.getEdit("node-1", "sess-1", "req-secret")).toEqual({});

    // Regular draft stores only userInputDraft and questions without a parallel derived answer copy.
    store.setUserInputDraft("node-1", "sess-1", "req-edit", questions, "env", {
      selected: "staging",
      useOther: false,
    });
    const edit = store.getEdit("node-1", "sess-1", "req-edit");
    expect(edit).toEqual({
      userInputDraft: { env: { selected: "staging", useOther: false } },
      userInputQuestions: questions,
    });
    expect("answer" in edit).toBe(false);

    const submittedBody = { answers: { env: { answers: ["staging"] } } };
    await store.submitDialogAnswer("node-1", "sess-1", "req-edit", submittedBody, {
      summaryText: "staging",
    });

    // Mutate both the caller object and the stored draft after 502.
    submittedBody.answers.env.answers[0] = "mutated";
    store.setUserInputDraft("node-1", "sess-1", "req-edit", questions, "env", {
      selected: "prod",
      useOther: false,
    });

    await store.retryDialogAnswer("node-1", "sess-1", "req-edit");
    expect(respondDialog).toHaveBeenNthCalledWith(
      2,
      "node-1",
      "sess-1",
      "req-edit",
      "cmd-frozen-1",
      { answers: { env: { answers: ["staging"] } } },
    );
  });

  it("preserves both form and JSON drafts across conflict/close/uncertain in both modes and event orders without mixing clarification or sent body", async () => {
    let resolveFormWsFirst!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      // 1. JSON sent -> 409 conflict arrives before WS
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"))
      // 2. Form sent -> WS other-client arrives before HTTP receipt
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveFormWsFirst = res;
          }),
      )
      // 3. JSON sent -> 502 uncertain -> same-key retry -> 409 conflict
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response"))
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"))
      // 4. JSON sent -> owner_uncertain receipt
      .mockResolvedValueOnce({
        commandId: "cmd-mix-4",
        requestId: "req-owner-unc",
        replayed: false,
        state: "uncertain",
        deliveryState: "uncertain",
      })
      // 5. Quick option sent while custom otherText is filled -> 409 conflict
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"));

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-mix-${++seq}`,
    );

    const questions = [
      {
        id: "env",
        header: "Окружение",
        question: "Куда выкатывать сборку?",
        options: [{ label: "staging" }, { label: "prod" }],
        isOther: true,
        isSecret: false,
      },
    ];

    // 1. Both Form and JSON filled; send JSON -> HTTP 409 before WS
    store.setUserInputDraft("node-1", "sess-1", "req-json-409", questions, "env", {
      useOther: true,
      otherText: "form-draft-alpha",
    });
    const json1 = '{"answers":{"env":{"answers":["json-draft-beta"]}}}';
    store.setRawDraft("node-1", "sess-1", "req-json-409", json1, false);
    store.setRawMode("node-1", "sess-1", "req-json-409", true, false);

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-json-409",
      JSON.parse(json1) as Record<string, unknown>,
      { summaryText: json1 },
    );
    expect(respondDialog).toHaveBeenNthCalledWith(
      1,
      "node-1",
      "sess-1",
      "req-json-409",
      "cmd-mix-1",
      { answers: { env: { answers: ["json-draft-beta"] } } },
    );
    const opJson409 = store.getOperation("node-1", "sess-1", "req-json-409");
    expect(opJson409?.kind).toBe("closed");
    if (opJson409?.kind === "closed") {
      expect(opJson409.preservedText).toContain("json-draft-beta");
      expect(opJson409.preservedText).toContain("form-draft-alpha");
    }

    // 2. Symmetric: both Form and JSON filled; send Form -> WS other-client before HTTP
    store.setUserInputDraft("node-1", "sess-1", "req-form-ws", questions, "env", {
      useOther: true,
      otherText: "form-draft-gamma",
    });
    const json2 = '{"answers":{"env":{"answers":["json-draft-delta"]}}}';
    store.setRawDraft("node-1", "sess-1", "req-form-ws", json2, false);
    store.setRawMode("node-1", "sess-1", "req-form-ws", false, false);

    const pendingForm = store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-form-ws",
      { answers: { env: { answers: ["form-draft-gamma"] } } },
      { summaryText: "form-draft-gamma" },
    );
    const otherAnswered = makeUserInputDialog({
      requestId: "req-form-ws",
      state: "answered",
      answerJson: { answers: { env: { answers: ["prod"] } } },
    });
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [otherAnswered],
      [
        {
          seq: 50,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:00:50Z",
          payload: {
            kind: "dialog",
            dialog: otherAnswered,
            commandId: "cmd-other-window",
          },
        },
      ],
    );
    resolveFormWsFirst({
      commandId: "cmd-mix-2",
      requestId: "req-form-ws",
      replayed: false,
      state: "answered",
      deliveryState: "delivered",
    });
    await pendingForm;

    const opFormWs = store.getOperation("node-1", "sess-1", "req-form-ws");
    expect(opFormWs?.kind).toBe("closed");
    if (opFormWs?.kind === "closed") {
      expect(opFormWs.preservedText).toContain("form-draft-gamma");
      expect(opFormWs.preservedText).toContain("json-draft-delta");
    }

    // 3. 502 network_uncertain keeps exact frozen body for retry and preserves both drafts on 409
    store.setUserInputDraft("node-1", "sess-1", "req-502-409", questions, "env", {
      useOther: true,
      otherText: "form-kept-across-502",
    });
    const json3 = '{"answers":{"env":{"answers":["json-sent-502"]}}}';
    store.setRawDraft("node-1", "sess-1", "req-502-409", json3, false);
    store.setRawMode("node-1", "sess-1", "req-502-409", true, false);

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-502-409",
      JSON.parse(json3) as Record<string, unknown>,
      { summaryText: json3 },
    );
    const uncertainOp = store.getOperation("node-1", "sess-1", "req-502-409");
    expect(uncertainOp?.kind).toBe("network_uncertain");
    if (uncertainOp?.kind === "network_uncertain") {
      expect(uncertainOp.attempt.summaryText).toBe(json3);
    }

    await store.retryDialogAnswer("node-1", "sess-1", "req-502-409");
    expect(respondDialog).toHaveBeenNthCalledWith(
      4,
      "node-1",
      "sess-1",
      "req-502-409",
      "cmd-mix-3",
      { answers: { env: { answers: ["json-sent-502"] } } },
    );
    const opAfterRetry409 = store.getOperation("node-1", "sess-1", "req-502-409");
    expect(opAfterRetry409?.kind).toBe("closed");
    if (opAfterRetry409?.kind === "closed") {
      expect(opAfterRetry409.preservedText).toContain("json-sent-502");
      expect(opAfterRetry409.preservedText).toContain("form-kept-across-502");
    }

    // 4. owner_uncertain preserves both drafts for copying, while clarification seeds ONLY the sent summary
    store.setUserInputDraft("node-1", "sess-1", "req-owner-unc", questions, "env", {
      useOther: true,
      otherText: "unsent-form-text",
    });
    const json4 = '{"answers":{"env":{"answers":["sent-json-uncertain"]}}}';
    store.setRawDraft("node-1", "sess-1", "req-owner-unc", json4, false);
    store.setRawMode("node-1", "sess-1", "req-owner-unc", true, false);

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-owner-unc",
      JSON.parse(json4) as Record<string, unknown>,
      { summaryText: json4 },
    );
    const opOwnerUnc = store.getOperation("node-1", "sess-1", "req-owner-unc");
    expect(opOwnerUnc?.kind).toBe("owner_uncertain");
    if (opOwnerUnc?.kind === "owner_uncertain") {
      expect(opOwnerUnc.preservedText).toContain("sent-json-uncertain");
      expect(opOwnerUnc.preservedText).toContain("unsent-form-text");
    }
    expect(store.getClarification("node-1", "sess-1", "req-owner-unc").text).toBe(json4);
    expect(store.getClarification("node-1", "sess-1", "req-owner-unc").text).not.toContain(
      "unsent-form-text",
    );

    // 5. Quick option sent while custom otherText is typed: sends ONLY option, preserves both on 409
    store.setUserInputDraft("node-1", "sess-1", "req-quick-409", questions, "env", {
      useOther: true,
      otherText: "custom-note-not-sent",
    });
    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-quick-409",
      { answers: { env: { answers: ["staging"] } } },
      { summaryText: "staging" },
    );
    expect(respondDialog).toHaveBeenNthCalledWith(
      6,
      "node-1",
      "sess-1",
      "req-quick-409",
      "cmd-mix-5",
      { answers: { env: { answers: ["staging"] } } },
    );
    const opQuick409 = store.getOperation("node-1", "sess-1", "req-quick-409");
    expect(opQuick409?.kind).toBe("closed");
    if (opQuick409?.kind === "closed") {
      expect(opQuick409.preservedText).toContain("staging");
      expect(opQuick409.preservedText).toContain("custom-note-not-sent");
    }
  });

  it("preserves hidden custom otherText on HTTP 409 without dialog, clears edit on confirmed completion, and orders/deduplicates recovery sections", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Dialog already answered"))
      .mockResolvedValueOnce({
        commandId: "cmd-hidden-2",
        requestId: "req-confirmed",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-hidden-${++seq}`,
    );

    const compoundQuestions = [
      {
        id: "target",
        header: "Стенд",
        question: "Куда выкатить?",
        options: [{ label: "staging" }, { label: "prod" }],
        isOther: true,
        isSecret: false,
      },
      {
        id: "mode",
        header: "Режим",
        question: "Как запускать?",
        options: [{ label: "fast" }, { label: "safe" }],
        isOther: false,
        isSecret: false,
      },
    ];

    // 1. User types custom text, then switches back to "staging" -> hidden otherText is NOT sent, but IS preserved on 409
    store.setUserInputDraft("node-1", "sess-1", "req-hidden-409", compoundQuestions, "target", {
      useOther: true,
      otherText: "hidden-canary-eu",
    });
    store.setUserInputDraft("node-1", "sess-1", "req-hidden-409", compoundQuestions, "target", {
      selected: "staging",
      useOther: false,
    });
    store.setUserInputDraft("node-1", "sess-1", "req-hidden-409", compoundQuestions, "mode", {
      selected: "fast",
      useOther: false,
    });

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-hidden-409",
      {
        answers: {
          target: { answers: ["staging"] },
          mode: { answers: ["fast"] },
        },
      },
      { summaryText: "Стенд: staging\nРежим: fast" },
    );

    expect(respondDialog).toHaveBeenNthCalledWith(
      1,
      "node-1",
      "sess-1",
      "req-hidden-409",
      "cmd-hidden-1",
      {
        answers: {
          target: { answers: ["staging"] },
          mode: { answers: ["fast"] },
        },
      },
    );
    const opHidden409 = store.getOperation("node-1", "sess-1", "req-hidden-409");
    expect(opHidden409?.kind).toBe("closed");
    if (opHidden409?.kind === "closed") {
      expect(opHidden409.preservedText).toBe(
        "Форма:\nСтенд: staging\nРежим: fast\n\nСвой ответ:\nСтенд: hidden-canary-eu",
      );
    }
    expect(store.getEdit("node-1", "sess-1", "req-hidden-409")).toEqual({});

    // 2. Confirmed command completion clears the entire edit draft including userInputQuestions
    store.setUserInputDraft("node-1", "sess-1", "req-confirmed", compoundQuestions, "target", {
      selected: "prod",
      useOther: false,
    });
    store.setRawDraft("node-1", "sess-1", "req-confirmed", '{"answers":{}}', false);

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-confirmed",
      { answers: { target: { answers: ["prod"] } } },
      { summaryText: "Стенд: prod" },
    );
    expect(store.getOperation("node-1", "sess-1", "req-confirmed")?.kind).toBe("accepted");
    expect(store.getEdit("node-1", "sess-1", "req-confirmed")).toEqual({});

    const confirmedDialog = makeUserInputDialog({
      requestId: "req-confirmed",
      state: "answered",
    });
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [confirmedDialog],
      [
        {
          seq: 60,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-07T00:01:00Z",
          payload: {
            kind: "dialog",
            dialog: confirmedDialog,
            commandId: "cmd-hidden-2",
          },
        },
      ],
    );
    expect(store.getOperation("node-1", "sess-1", "req-confirmed")).toBeNull();
    expect(store.getEdit("node-1", "sess-1", "req-confirmed")).toEqual({});

    // 3. Pure recovery text helper: unsent prefers active mode, deduplicates, and blocks secrets
    const rawOnly = '{"answers":{"target":{"answers":["json-val"]}}}';
    expect(
      buildRecoveryCopyText(null, {
        userInputDraft: { target: { selected: "staging", useOther: false } },
        userInputQuestions: compoundQuestions,
        rawText: rawOnly,
        rawMode: true,
      }),
    ).toBe(`JSON:\n${rawOnly}\n\nФорма:\nСтенд: staging`);

    expect(
      buildRecoveryCopyText(
        "Стенд: staging",
        {
          userInputDraft: { target: { selected: "staging", useOther: false } },
          userInputQuestions: compoundQuestions,
          rawText: "Стенд: staging",
          rawMode: false,
        },
      ),
    ).toBe("Стенд: staging");

    const secretQuestions = [
      { id: "tok", question: "Token", options: [], isOther: true, isSecret: true },
    ];
    // Secrecy from edit.userInputQuestions alone must hide both sentSummary and raw
    expect(
      buildRecoveryCopyText("should-not-leak", {
        userInputQuestions: secretQuestions,
        rawText: '{"answers":{"tok":{"answers":["secret-val"]}}}',
      }),
    ).toBeNull();
    expect(
      buildRecoveryCopyText(
        "should-not-leak",
        {
          userInputDraft: { tok: { otherText: "secret-val" } },
          userInputQuestions: secretQuestions,
          rawText: '{"answers":{"tok":{"answers":["secret-val"]}}}',
        },
        { isSecret: true },
      ),
    ).toBeNull();
  });

  it("preserves alternative question drafts on dispatching while clearing plain dialog drafts", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockResolvedValueOnce({
        commandId: "cmd-disp-1",
        requestId: "req-q-dispatch",
        replayed: false,
        state: "answering",
        deliveryState: "dispatching",
      })
      .mockResolvedValueOnce({
        commandId: "cmd-disp-2",
        requestId: "req-plain-dispatch",
        replayed: false,
        state: "answering",
        deliveryState: "dispatching",
      });

    let seq = 0;
    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => `cmd-disp-${++seq}`,
    );

    const questions = [
      {
        id: "env",
        header: "Окружение",
        question: "Куда выкатывать сборку?",
        options: [{ label: "staging" }, { label: "prod" }],
        isOther: true,
        isSecret: false,
      },
    ];

    // Question dialog with an alternative JSON draft keeps its edit during dispatching
    store.setUserInputDraft("node-1", "sess-1", "req-q-dispatch", questions, "env", {
      selected: "staging",
      useOther: false,
    });
    store.setRawDraft(
      "node-1",
      "sess-1",
      "req-q-dispatch",
      '{"answers":{"env":{"answers":["alt-json"]}}}',
      false,
    );

    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-q-dispatch",
      { answers: { env: { answers: ["staging"] } } },
      { summaryText: "staging" },
    );
    expect(store.getOperation("node-1", "sess-1", "req-q-dispatch")?.kind).toBe("dispatching");
    expect(store.getEdit("node-1", "sess-1", "req-q-dispatch").rawText).toBe(
      '{"answers":{"env":{"answers":["alt-json"]}}}',
    );

    // If a legacy node answers without commandId, both sent text and alternative draft are preserved
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeUserInputDialog({ requestId: "req-q-dispatch", state: "answered" })],
      [],
    );
    const closedOp = store.getOperation("node-1", "sess-1", "req-q-dispatch");
    expect(closedOp?.kind).toBe("closed");
    if (closedOp?.kind === "closed") {
      expect(closedOp.preservedText).toContain("staging");
      expect(closedOp.preservedText).toContain("alt-json");
    }
    expect(store.getEdit("node-1", "sess-1", "req-q-dispatch")).toEqual({});

    // Other dialog without alternative edits clears its draft immediately on dispatching
    store.setRawDraft("node-1", "sess-1", "req-plain-dispatch", '{"approved":true}', false);
    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-plain-dispatch",
      { approved: true },
    );
    expect(store.getOperation("node-1", "sess-1", "req-plain-dispatch")?.kind).toBe("dispatching");
    expect(store.getEdit("node-1", "sess-1", "req-plain-dispatch")).toEqual({});
  });

  it("preserves prototype-key drafts through Svelte proxy and exact whitespace in recovery and dispatching", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockResolvedValue({
      commandId: "cmd-ws-1",
      requestId: "req-dispatch-ws",
      replayed: false,
      state: "answering",
      deliveryState: "dispatching",
    });
    const store = new DialogStore(createMockApi({ respondDialog }), () => "cmd-ws-1");

    const protoQuestions = [
      { id: "constructor", header: "Ctor", question: "Ctor?", options: [], isOther: false, isSecret: false },
      { id: "__proto__", header: "Proto", question: "Proto?", options: [{ label: "opt-a" }], isOther: true, isSecret: false },
      { id: "toString", header: "Str", question: "Str?", options: [], isOther: false, isSecret: false },
    ];
    store.setUserInputDraft("node-1", "sess-1", "constructor", protoQuestions, "__proto__", {
      useOther: true,
      otherText: "  proto draft  \n",
    });
    store.setUserInputDraft("node-1", "sess-1", "constructor", protoQuestions, "__proto__", {
      selected: "opt-a",
      useOther: false,
    });
    store.setUserInputDraft("node-1", "sess-1", "constructor", protoQuestions, "constructor", {
      otherText: "  ctor line\n  ",
    });

    const draft = store.getEdit("node-1", "sess-1", "constructor").userInputDraft!;
    expect(Object.getPrototypeOf(draft)).toBe(Object.prototype);
    expect(Object.hasOwn(draft, "__proto__")).toBe(true);
    expect(Object.hasOwn(draft, "toString")).toBe(false);
    expect(draft["__proto__"]).toEqual({ selected: "opt-a", useOther: false, otherText: "  proto draft  \n" });
    expect(({} as Record<string, unknown>)["otherText"]).toBeUndefined();

    const rawJson = '  {"answers":{"__proto__":{"answers":["  raw  \\n"]}}}\n';
    store.setRawDraft("node-1", "sess-1", "constructor", rawJson, false);
    store.reconcileWithSession(
      "node-1",
      "sess-1",
      [makeUserInputDialog({ requestId: "constructor", state: "cancelled", payloadJson: { questions: protoQuestions } })],
      [],
    );
    const closedProto = store.getOperation("node-1", "sess-1", "constructor");
    expect(closedProto?.kind).toBe("closed");
    if (closedProto?.kind === "closed") {
      expect(closedProto.preservedText).toBe(
        `Форма:\nCtor:   ctor line\n  \nProto: opt-a\n\nСвой ответ:\nProto:   proto draft  \n\n\nJSON:\n${rawJson}`,
      );
    }

    // Matching indented draft clears edit on dispatching; buildRecoveryCopyText distinguishes indentation
    const exactAnswer = "  line 1\n    line 2  \n";
    const singleQuestions = [{ id: "note", header: "Note", question: "Note?", options: [], isOther: false, isSecret: false }];
    store.setUserInputDraft("node-1", "sess-1", "req-dispatch-ws", singleQuestions, "note", { otherText: exactAnswer });
    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-dispatch-ws",
      { answers: { note: { answers: [exactAnswer] } } },
      { summaryText: exactAnswer },
    );
    expect(store.getOperation("node-1", "sess-1", "req-dispatch-ws")?.kind).toBe("dispatching");
    expect(store.getEdit("node-1", "sess-1", "req-dispatch-ws")).toEqual({});

    expect(
      buildRecoveryCopyText("   \n\t ", {
        userInputDraft: { note: { otherText: "   \n" } },
        userInputQuestions: singleQuestions,
        rawText: "  \n ",
      }),
    ).toBeNull();
    expect(
      buildRecoveryCopyText("  sent\n", {
        userInputDraft: { note: { otherText: "sent" } },
        userInputQuestions: singleQuestions,
      }),
    ).toBe("Ответ:\n  sent\n\n\nФорма:\nsent");
  });
});

describe("ComposerStore.submitClarification unified delivery", () => {
  function createClarificationStores(apiOverrides: Partial<ZavodApi> = {}) {
    let seq = 0;
    const api = createMockApi(apiOverrides);
    const dialogs = new DialogStore(api);
    const composer = new ComposerStore(api, () => `comp-${++seq}`, {
      onClarificationSettled: (submission, result) => {
        dialogs.recordClarificationResult(submission, result);
      },
    });
    return { dialogs, composer };
  }

  it("replays exact frozen key/body after 502 while keeping newer clarification edits and main draft independent", async () => {
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response"))
      .mockResolvedValueOnce({
        commandId: "comp-1",
        mode: "steer",
        accepted: true,
        replayed: true,
        deliveryState: "delivered",
      });
    const submitInput = vi.fn<ZavodApi["submitInput"]>().mockResolvedValueOnce({
      commandId: "comp-2",
      mode: "queue",
      accepted: true,
      replayed: false,
    });
    const { dialogs, composer } = createClarificationStores({
      steerSession,
      submitInput,
    });

    const exactClarify = "  Уточнение: staging\n  ";
    composer.setDraftText("node-1", "sess-1", "My untouched main draft");
    dialogs.setClarificationText("node-1", "sess-1", "req-1", exactClarify);

    expect(
      await composer.submitClarification("node-1", "sess-1", "   \n ", {
        mode: "steer",
        expectedTurnId: "turn-active",
        dialogRequestId: "req-1",
      }),
    ).toBeNull();

    // 502 freezes exact address, turn, key, and whitespace-preserved body without touching main draft
    expect(
      await composer.submitClarification("node-1", "sess-1", exactClarify, {
        mode: "steer",
        expectedTurnId: "turn-active",
        dialogRequestId: "req-1",
      }),
    ).toBeNull();
    expect(composer.getDraft("node-1", "sess-1")).toMatchObject({
      text: "My untouched main draft",
      outcomeUncertain: true,
      pendingSubmission: {
        commandId: "comp-1",
        nodeId: "node-1",
        sessionId: "sess-1",
        mode: "steer",
        expectedTurnId: "turn-active",
        text: exactClarify,
        fromDraft: false,
        dialogRequestId: "req-1",
      },
    });

    // Editing clarification while uncertain keeps newer text, blocks new attempt, and main identical text never replays it
    dialogs.setClarificationText("node-1", "sess-1", "req-1", "Более новый текст уточнения");
    expect(
      await composer.submitClarification("node-1", "sess-1", "Более новый текст уточнения", {
        mode: "steer",
        expectedTurnId: "turn-active",
        dialogRequestId: "req-1",
      }),
    ).toBeNull();
    composer.setDraftText("node-1", "sess-1", exactClarify);
    expect(
      await composer.submitInput("node-1", "sess-1", "steer", {
        expectedTurnId: "turn-active",
      }),
    ).toBeNull();
    expect(steerSession).toHaveBeenCalledTimes(1);
    composer.setDraftText("node-1", "sess-1", "My untouched main draft");

    // Explicit same-key retry replays exact original key/body and keeps newer text unlocked
    const retried = await composer.retryInput("node-1", "sess-1");
    expect(retried?.accepted).toBe(true);
    expect(steerSession).toHaveBeenLastCalledWith("node-1", "sess-1", "comp-1", {
      expectedTurnId: "turn-active",
      text: exactClarify,
    });
    expect(composer.getDraft("node-1", "sess-1").text).toBe("My untouched main draft");
    expect(dialogs.getClarification("node-1", "sess-1", "req-1")).toMatchObject({
      text: "Более новый текст уточнения",
      lastResult: { mode: "steer", kind: "accepted" },
      resendLocked: false,
    });

    // Regular main send does not erase the recorded clarification outcome
    await composer.submitInput("node-1", "sess-1", "queue");
    expect(dialogs.getClarification("node-1", "sess-1", "req-1").lastResult).toEqual({
      mode: "steer",
      kind: "accepted",
    });
  });

  it("blocks concurrent or foreign pending submissions and rejects 409 without silent queue fallback", async () => {
    let resolveMain!: (res: Schemas["SubmitInputResponse"]) => void;
    const submitInput = vi.fn<ZavodApi["submitInput"]>().mockImplementationOnce(
      () =>
        new Promise((res) => {
          resolveMain = res;
        }),
    );
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockRejectedValueOnce(
        new ApiError(409, "conflict", "Turn changed", { reason: "turn_mismatch" }),
      )
      .mockRejectedValueOnce(new ApiError(503, "node_offline", "Node offline"));
    const { dialogs, composer } = createClarificationStores({
      submitInput,
      steerSession,
    });

    // Active main submission blocks concurrent clarification
    composer.setDraftText("node-1", "sess-1", "In-flight main message");
    const mainPending = composer.submitInput("node-1", "sess-1", "send");
    expect(
      await composer.submitClarification("node-1", "sess-1", "Уточнение", {
        mode: "steer",
        expectedTurnId: "turn-1",
        dialogRequestId: "req-1",
      }),
    ).toBeNull();
    expect(steerSession).not.toHaveBeenCalled();

    resolveMain({
      commandId: "comp-1",
      mode: "send",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    });
    await mainPending;

    // 409 conflict records rejected outcome, preserves text, and never silently falls back to queue
    dialogs.setClarificationText("node-1", "sess-1", "req-1", "Уточнение в turn-1");
    await composer.submitClarification("node-1", "sess-1", "Уточнение в turn-1", {
      mode: "steer",
      expectedTurnId: "turn-1",
      dialogRequestId: "req-1",
    });
    expect(submitInput).toHaveBeenCalledTimes(1);
    expect(dialogs.getClarification("node-1", "sess-1", "req-1")).toMatchObject({
      text: "Уточнение в turn-1",
      lastResult: { mode: "steer", kind: "rejected" },
      resendLocked: false,
    });

    // Pending node_offline clarification cannot be overwritten by main input or another question
    await composer.submitClarification("node-1", "sess-1", "Offline clarify", {
      mode: "steer",
      expectedTurnId: "turn-1",
      dialogRequestId: "req-1",
    });
    composer.setDraftText("node-1", "sess-1", "New main message");
    expect(await composer.submitInput("node-1", "sess-1", "send")).toBeNull();
    expect(
      await composer.submitClarification("node-1", "sess-1", "Other question", {
        mode: "steer",
        expectedTurnId: "turn-1",
        dialogRequestId: "req-2",
      }),
    ).toBeNull();
    expect(composer.getDraft("node-1", "sess-1").pendingSubmission?.dialogRequestId).toBe(
      "req-1",
    );
  });

  it("preserves text and duplicate-resend lock on history-first steer with late not_sent, unlocks explicitly, and surfaces early not_sent", async () => {
    let resolveHistoryFirst!: (res: Schemas["SubmitInputResponse"]) => void;
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveHistoryFirst = res;
          }),
      )
      .mockResolvedValueOnce({
        commandId: "comp-2",
        mode: "steer",
        accepted: false,
        replayed: false,
        deliveryState: "not_sent",
      });
    const { dialogs, composer } = createClarificationStores({ steerSession });

    dialogs.setClarificationText("node-1", "sess-1", "req-1", "Исходное уточнение");
    const pending = composer.submitClarification("node-1", "sess-1", "Исходное уточнение", {
      mode: "steer",
      expectedTurnId: "turn-1",
      dialogRequestId: "req-1",
    });

    // History records commandId before HTTP resolves with late not_sent
    composer.reconcileWithSession("node-1", "sess-1", [], [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-07T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Исходное уточнение",
          inputMode: "steer",
          commandId: "comp-1",
        },
      },
    ]);
    expect(dialogs.getClarification("node-1", "sess-1", "req-1")).toMatchObject({
      text: "Исходное уточнение",
      lastResult: { kind: "accepted", mode: "steer" },
      resendLocked: true,
    });

    resolveHistoryFirst({
      commandId: "comp-1",
      mode: "steer",
      accepted: false,
      replayed: false,
      deliveryState: "not_sent",
    });
    await pending;
    expect(dialogs.getClarification("node-1", "sess-1", "req-1")).toMatchObject({
      text: "Исходное уточнение",
      lastResult: { kind: "accepted", mode: "steer" },
      resendLocked: true,
    });

    // Same-text input is a no-op; explicit unlock clears resendLocked while keeping lastResult
    dialogs.setClarificationText("node-1", "sess-1", "req-1", "Исходное уточнение");
    expect(dialogs.getClarification("node-1", "sess-1", "req-1").resendLocked).toBe(true);
    dialogs.unlockClarificationResend("node-1", "sess-1", "req-1");
    expect(dialogs.getClarification("node-1", "sess-1", "req-1")).toMatchObject({
      text: "Исходное уточнение",
      lastResult: { kind: "accepted", mode: "steer" },
      resendLocked: false,
    });

    // Early HTTP not_sent before history surfaces error and keeps text unlocked
    await composer.submitClarification("node-1", "sess-1", "Исходное уточнение", {
      mode: "steer",
      expectedTurnId: "turn-1",
      dialogRequestId: "req-1",
    });
    expect(dialogs.getClarification("node-1", "sess-1", "req-1")).toMatchObject({
      text: "Исходное уточнение",
      lastResult: { kind: "not_sent", mode: "steer" },
      resendLocked: false,
    });
  });

  it("isolates colliding requestId across addresses and ignores late settlement after session deletion", async () => {
    let resolveLocal!: (res: Schemas["SubmitInputResponse"]) => void;
    const steerSession = vi.fn<ZavodApi["steerSession"]>().mockImplementationOnce(
      () =>
        new Promise((res) => {
          resolveLocal = res;
        }),
    );
    const { dialogs, composer } = createClarificationStores({ steerSession });

    dialogs.setClarificationText("node-1", "sess-1", "shared-req", "Local in-flight");
    dialogs.setClarificationText("node-2", "sess-1", "shared-req", "Remote draft");
    dialogs.setClarificationText("node-1", "sess-2", "shared-req", "Other session draft");

    const pending = composer.submitClarification("node-1", "sess-1", "Local in-flight", {
      mode: "steer",
      expectedTurnId: "turn-1",
      dialogRequestId: "shared-req",
    });

    resolveLocal({
      commandId: "comp-1",
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    });
    await pending;

    expect(dialogs.getClarification("node-1", "sess-1", "shared-req")).toMatchObject({
      text: "Local in-flight",
      lastResult: { mode: "steer", kind: "accepted" },
      resendLocked: true,
    });
    expect(dialogs.getClarification("node-2", "sess-1", "shared-req")).toMatchObject({
      text: "Remote draft",
      lastResult: null,
      resendLocked: false,
    });
    expect(dialogs.getClarification("node-1", "sess-2", "shared-req")).toMatchObject({
      text: "Other session draft",
      lastResult: null,
      resendLocked: false,
    });

    // Deleting a session prevents late settlement from resurrecting its clarification draft
    dialogs.clearSessions("node-1", ["sess-1"]);
    composer.clearSessions("node-1", ["sess-1"]);
    dialogs.recordClarificationResult(
      freezePendingSubmission({
        commandId: "comp-late",
        nodeId: "node-1",
        sessionId: "sess-1",
        mode: "steer",
        expectedTurnId: "turn-1",
        text: "Local in-flight",
        attachments: [],
        fromDraft: false,
        dialogRequestId: "shared-req",
        requestSeq: 99,
      }),
      { mode: "steer", kind: "accepted" },
    );
    expect(dialogs.getClarification("node-1", "sess-1", "shared-req")).toMatchObject({
      text: "",
      lastResult: null,
      resendLocked: false,
    });
  });

  it("preserves exactAnswerJson across volatile retry without writing answer text to storage", async () => {
    const stored = new Map<string, string>();
    const storage = {
      getItem: (k: string) => stored.get(k) ?? null,
      setItem: (k: string, v: string) => {
        stored.set(k, v);
      },
      removeItem: (k: string) => {
        stored.delete(k);
      },
    };
    let calls = 0;
    const respondDialog = vi.fn(
      async (
        _nodeId: string,
        _sessionId: string,
        requestId: string,
        commandId: string,
        _answer: Record<string, unknown>,
        _exactAnswerJson?: string,
      ): Promise<Schemas["RespondDialogResponse"]> => {
        calls += 1;
        if (calls === 1) {
          throw new ApiError(0, "network_error", "offline");
        }
        return {
          commandId,
          requestId,
          replayed: false,
          state: "answered",
          deliveryState: "delivered",
        };
      },
    );

    const store = new DialogStore(
      createMockApi({ respondDialog }),
      () => "cmd-exact-1",
      { storage },
    );
    const exactJson = '{"decision":{"limit":1.0}}';
    await store.submitDialogAnswer(
      "node-1",
      "sess-1",
      "req-exact",
      { decision: { limit: 1 } },
      { exactAnswerJson: exactJson, summaryText: "Limit 1.0" },
    );

    expect(respondDialog).toHaveBeenNthCalledWith(
      1,
      "node-1",
      "sess-1",
      "req-exact",
      "cmd-exact-1",
      { decision: { limit: 1 } },
      exactJson,
    );
    // Storage holds only recovery IDs, never the exact answer JSON.
    for (const val of stored.values()) {
      expect(val).not.toContain("1.0");
      expect(val).not.toContain("limit");
    }

    await store.retryDialogAnswer("node-1", "sess-1", "req-exact");
    expect(respondDialog).toHaveBeenNthCalledWith(
      2,
      "node-1",
      "sess-1",
      "req-exact",
      "cmd-exact-1",
      { decision: { limit: 1 } },
      exactJson,
    );
  });
});
