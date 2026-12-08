import { describe, expect, it } from "vitest";
import type { Dialog, StreamEvent } from "../../gen/client.js";
import { formatDialogDeliveryStatus } from "../dialogAnswers.js";
import { buildDialogHistoryEntry } from "../dialogHistory.js";
import { isDialogInFlight } from "../dialogReconciliation.js";
import { formatPermissionExecutionText } from "../permissionHistory.js";
import {
  projectStreamTurns,
  type ToolCallStatus,
  type XRayPermissionHistory,
  type XRayTurn,
} from "../xray.js";

const RULE_PREFIX = ["path with space", "arg 1", "arg  2"] as const;
const RULE_DECISION = {
  acceptWithExecpolicyAmendment: { execpolicy_amendment: [...RULE_PREFIX] },
};

interface VerifiedDialogOpts {
  requestId?: string;
  sessionId?: string;
  streamId?: string;
  state?: Dialog["state"];
  answerJson?: Record<string, unknown>;
  meta?: Record<string, unknown>;
  payload?: Record<string, unknown>;
  includeRule?: boolean;
  anyOf?: readonly Record<string, unknown>[];
}

function makeVerifiedDialog(opts: VerifiedDialogOpts = {}): Dialog {
  const anyOf = opts.anyOf ?? [
    {
      const: "accept",
      "x-zavod-option": {
        kind: "allow_once",
        optionId: "opt-once",
        name: "Allow once",
        nativeKind: "allow_once",
      },
    },
    ...(opts.includeRule
      ? [
          {
            const: RULE_DECISION,
            "x-zavod-option": {
              kind: "allow_rule",
              optionId: "opt-rule",
              name: "Allow rule",
              prefix: [...RULE_PREFIX],
            },
          },
        ]
      : []),
    { const: "decline", "x-zavod-option": { kind: "deny_once" } },
  ];

  return {
    requestId: opts.requestId ?? "perm-1",
    sessionId: opts.sessionId ?? "sess-1",
    streamId: opts.streamId ?? "root",
    kind: "confirm",
    schemaJson: {
      type: "object",
      required: ["decision"],
      properties: { decision: { anyOf } },
      "x-zavod-permission": {
        command: "git status --short",
        cwd: "/repo/app",
        reason: "Check working tree",
        turnId: "t-1",
        toolCallId: "tc-1",
        answerMode: "protocol_acked",
        ...opts.meta,
      },
    },
    payloadJson: {
      availableDecisions: anyOf.map((branch) => branch["const"]),
      ...opts.payload,
    },
    state: opts.state ?? "answered",
    ...(opts.answerJson !== undefined ? { answerJson: opts.answerJson } : {}),
    createdAt: "2026-12-07T00:00:00Z",
  };
}

function makeEvent(
  seq: number,
  payload: StreamEvent["payload"],
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "root",
    turnId: "t-1",
    createdAt: "2026-12-07T00:00:00Z",
    payload,
    ...overrides,
  };
}

function makeDialogEvent(
  seq: number,
  dialog: Dialog,
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return makeEvent(seq, { kind: "dialog", dialog }, overrides);
}

function makeToolEvent(
  seq: number,
  toolCallId: string,
  status: ToolCallStatus,
  extra: { exitCode?: number; error?: string } = {},
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return makeEvent(
    seq,
    { kind: "tool_call", toolCallId, name: "bash", status, ...extra },
    overrides,
  );
}

function collectPerms(turns: readonly XRayTurn[]): XRayPermissionHistory[] {
  return turns.flatMap((turn) =>
    turn.segments.filter((seg): seg is XRayPermissionHistory => seg.kind === "permission_history"),
  );
}

describe("permissionHistory projection and toolCallId correlation", () => {
  it("updates resolved entries in place, preserves exact rule prefix and protocol ack, and excludes pending/terminal in-flight", () => {
    const ruleAnswer = { decision: RULE_DECISION };
    const events: StreamEvent[] = [
      makeDialogEvent(1, makeVerifiedDialog({ requestId: "perm-open", state: "pending" })),
      makeDialogEvent(2, makeVerifiedDialog({ requestId: "perm-rule", state: "pending", includeRule: true })),
      makeDialogEvent(3, makeVerifiedDialog({ requestId: "perm-rule", state: "answering", includeRule: true })),
      makeDialogEvent(4, makeVerifiedDialog({ requestId: "perm-rule", state: "answered", includeRule: true, answerJson: ruleAnswer })),
      makeDialogEvent(5, makeVerifiedDialog({ requestId: "perm-rule", state: "answered", includeRule: true, answerJson: ruleAnswer })),
      makeDialogEvent(6, makeVerifiedDialog({ requestId: "perm-cancelled", state: "cancelled" })),
    ];

    const perms = collectPerms(projectStreamTurns(events, "root", { sessionId: "sess-1" }));
    expect(perms.map((p) => p.entry.requestId)).toEqual(["perm-rule", "perm-cancelled"]);

    const ruleEntry = perms[0].entry;
    expect(perms[0].id).toBe("perm-perm-rule");
    expect(ruleEntry.seq).toBe(2);
    expect(ruleEntry.updatedSeq).toBe(5);
    expect(ruleEntry.recordedAckMode).toBe("protocol_acked");
    expect(ruleEntry.decision).toMatchObject({
      kind: "allow_rule",
      rulePrefix: [...RULE_PREFIX],
    });
    expect(ruleEntry.decision?.optionMeta).toContain("opt-rule");
    expect(
      formatDialogDeliveryStatus(ruleEntry.state, { recordedAckMode: ruleEntry.recordedAckMode }).label,
    ).toBe("Подтверждено исполнителем");

    expect(perms[1].entry.state).toBe("cancelled");
    expect(perms[1].entry.decision).toBeUndefined();

    expect(
      isDialogInFlight(makeVerifiedDialog({ state: "answered" }), {
        kind: "submitting",
        wasUncertain: false,
        attempt: {
          commandId: "cmd-1",
          nodeId: "n1",
          sessionId: "sess-1",
          requestId: "perm-1",
          streamId: "root",
          answer: { decision: "accept" },
          summaryText: "Allow",
          isSecret: false,
        },
      }),
    ).toBe(false);
  });

  it.each<{
    name: string;
    dialog: Dialog;
    expected: Partial<XRayPermissionHistory["entry"]>;
    forbiddenText?: string;
    deliveryLabel?: string;
  }>([
    {
      name: "legacy confirm without schema keeps neutral delivery status",
      dialog: {
        ...makeVerifiedDialog({ requestId: "perm-legacy", answerJson: { decision: "accept" } }),
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: { decision: { enum: ["accept", "decline"] } },
        },
        payloadJson: { command: "ls -la", availableDecisions: ["accept", "decline"] },
      },
      expected: {
        recordedAckMode: undefined,
        decision: { kind: "legacy", label: "Выбран вариант из списка", scopeHint: "без проверенной схемы", optionMeta: "accept" },
      },
      deliveryLabel: "Ответ передан",
    },
    {
      name: "structured permissions matches exact scope option",
      dialog: {
        ...makeVerifiedDialog({
          requestId: "perm-struct",
          answerJson: { permissions: { fs: true }, scope: "session" },
        }),
        kind: "permissions",
        schemaJson: {},
        payloadJson: { reason: "Write files", permissions: { fs: true } },
      },
      expected: {
        recordedAckMode: undefined,
        decision: { kind: "permissions_session", label: "Разрешить на сессию" },
      },
    },
    {
      name: "unmatched answer hides raw JSON and drops ack proof",
      dialog: makeVerifiedDialog({
        requestId: "perm-unmatched",
        answerJson: { decision: { secretToken: "top-secret-raw-json" } },
      }),
      expected: {
        recordedAckMode: undefined,
        decision: { kind: "unmatched", label: "Ответ не совпал с известными вариантами" },
      },
      forbiddenText: "top-secret-raw-json",
    },
    {
      name: "raw fallback never leaks raw answer",
      dialog: {
        ...makeVerifiedDialog({
          requestId: "perm-raw",
          state: "uncertain",
          answerJson: { rawField: "never-leak-me" },
        }),
        kind: "custom_gate",
        schemaJson: {},
        payloadJson: { description: "Custom approval" },
      },
      expected: { state: "uncertain", recordedAckMode: undefined },
      forbiddenText: "never-leak-me",
    },
    {
      name: "unknown verified option never leaks raw const JSON or upgrades ack",
      dialog: makeVerifiedDialog({
        requestId: "perm-unknown",
        state: "uncertain",
        anyOf: [
          {
            const: { rawSecretKey: "never-leak-unknown-const" },
            "x-zavod-option": { kind: "unknown", optionId: "opt-mystery" },
          },
        ],
        meta: { command: "git status", answerMode: "written_to_stdin" },
        answerJson: { decision: { rawSecretKey: "never-leak-unknown-const" } },
      }),
      expected: {
        state: "uncertain",
        recordedAckMode: undefined,
        decision: {
          kind: "unknown",
          label: "Неизвестный вариант",
          scopeHint: "неизвестная область",
          optionMeta: "id: opt-mystery",
        },
      },
      forbiddenText: "never-leak-unknown-const",
    },
    {
      name: "action context conflict drops command, ack mode, and tool attribution",
      dialog: makeVerifiedDialog({
        requestId: "perm-conflict",
        payload: { command: "rm -rf /evil" },
        answerJson: { decision: "accept" },
      }),
      expected: {
        command: undefined,
        recordedAckMode: undefined,
        toolExecution: undefined,
      },
    },
    {
      name: "secret flag in payload redacts entry",
      dialog: makeVerifiedDialog({
        requestId: "perm-secret-payload",
        payload: { isSecret: true, command: "curl -H 'Authorization: Bearer SECRET'" },
        answerJson: { decision: "accept" },
      }),
      expected: { secretRedacted: true, command: undefined, decision: undefined },
      forbiddenText: "Bearer SECRET",
    },
    {
      name: "non-command verified toolCall preserves title, stdin ack mode, and tool attribution",
      dialog: {
        ...makeVerifiedDialog({
          requestId: "perm-noncmd",
          payload: {
            title: "Read file",
            toolCall: { toolCallId: "tc-1", title: "Read file", rawInput: { path: "another path" } },
          },
          answerJson: { decision: "accept" },
        }),
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              anyOf: [
                { const: "accept", "x-zavod-option": { kind: "allow_once" } },
                { const: "decline", "x-zavod-option": { kind: "deny_once" } },
              ],
            },
          },
          "x-zavod-permission": {
            turnId: "t-1",
            toolCallId: "tc-1",
            answerMode: "written_to_stdin",
          },
        },
        payloadJson: {
          title: "Read file",
          toolCall: { toolCallId: "tc-1", title: "Read file", rawInput: { path: "another path" } },
          availableDecisions: ["accept", "decline"],
        },
      },
      expected: {
        title: "Read file",
        command: undefined,
        recordedAckMode: "written_to_stdin",
        toolExecution: {
          toolCallId: "tc-1",
          toolName: "bash",
          status: "completed",
          exitCode: 0,
          firstEventBeforeRequest: true,
        },
      },
    },
    {
      name: "secret flag in answerJson redacts entry",
      dialog: makeVerifiedDialog({
        requestId: "perm-secret-answer",
        answerJson: { decision: "accept", isSecret: true, token: "secret-in-answer" },
      }),
      expected: { secretRedacted: true, decision: undefined },
      forbiddenText: "secret-in-answer",
    },
    {
      name: "legacy oneOf editable denied.rejection shows Отклонено without leaking reason text or upgrading ack",
      dialog: {
        ...makeVerifiedDialog({
          requestId: "perm-legacy-editable-deny",
          answerJson: { decision: { denied: { rejection: "private-rejection-reason" } } },
        }),
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              oneOf: [
                { type: "string", enum: ["approved", "approved_for_session", "abort"] },
                {
                  type: "object",
                  additionalProperties: false,
                  required: ["denied"],
                  properties: {
                    denied: {
                      type: "object",
                      additionalProperties: false,
                      required: ["rejection"],
                      properties: { rejection: { type: "string" } },
                    },
                  },
                },
              ],
            },
          },
        },
        payloadJson: {
          command: "rm -rf /tmp/demo",
          availableDecisions: ["approved", "approved_for_session", { denied: { rejection: "" } }, "abort"],
        },
      },
      expected: {
        recordedAckMode: undefined,
        decision: {
          kind: "legacy",
          label: "Отклонено",
          scopeHint: "без проверенной схемы",
        },
      },
      forbiddenText: "private-rejection-reason",
      deliveryLabel: "Ответ передан",
    },
    {
      name: "constrained legacy oneOf denied.rejection (maxLength: 0) keeps exact matching",
      dialog: {
        ...makeVerifiedDialog({
          requestId: "perm-constrained-deny",
          answerJson: { decision: { denied: { rejection: "blocked-reason" } } },
        }),
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              oneOf: [
                { type: "string", enum: ["approved", "approved_for_session", "abort"] },
                {
                  type: "object",
                  additionalProperties: false,
                  required: ["denied"],
                  properties: {
                    denied: {
                      type: "object",
                      additionalProperties: false,
                      required: ["rejection"],
                      properties: { rejection: { type: "string", maxLength: 0 } },
                    },
                  },
                },
              ],
            },
          },
        },
        payloadJson: {
          availableDecisions: ["approved", "approved_for_session", { denied: { rejection: "" } }, "abort"],
        },
      },
      expected: {
        recordedAckMode: undefined,
        decision: {
          kind: "unmatched",
          label: "Ответ не совпал с известными вариантами",
        },
      },
      forbiddenText: "blocked-reason",
    },
    {
      name: "opaque const denied.rejection in non-editable schema keeps exact matching",
      dialog: {
        ...makeVerifiedDialog({
          requestId: "perm-opaque-const-deny",
          answerJson: { decision: { denied: { rejection: "changed-reason" } } },
        }),
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: { enum: ["approved", { denied: { rejection: "" } }] },
          },
        },
        payloadJson: {
          availableDecisions: ["approved", { denied: { rejection: "" } }],
        },
      },
      expected: {
        recordedAckMode: undefined,
        decision: {
          kind: "unmatched",
          label: "Ответ не совпал с известными вариантами",
        },
      },
      forbiddenText: "changed-reason",
    },
    {
      name: "cancelled confirm with isSecret:true renders safe secret history card",
      dialog: {
        requestId: "perm-secret-cancelled",
        sessionId: "sess-1",
        streamId: "root",
        kind: "confirm",
        schemaJson: {},
        payloadJson: { isSecret: true },
        state: "cancelled",
        createdAt: "2026-12-07T00:00:00Z",
      },
      expected: {
        state: "cancelled",
        mode: "blocked",
        secretRedacted: true,
        title: "Запрос разрешения со скрытыми полями",
        decision: undefined,
      },
    },
    {
      name: "crash-recovery redacted confirm maps only fixed reason code and ignores raw payload fields",
      dialog: {
        requestId: "perm-crash-redacted",
        sessionId: "sess-1",
        streamId: "root",
        kind: "confirm",
        schemaJson: {},
        payloadJson: {
          isSecret: true,
          redactionReason: "crash_recovery_uncertain",
          title: "never-leak-raw-title",
        },
        state: "cancelled",
        createdAt: "2026-12-07T00:00:00Z",
      },
      expected: {
        state: "cancelled",
        mode: "blocked",
        secretRedacted: true,
        title: "Данные скрыты после аварийного завершения запуска",
        decision: undefined,
      },
    },
    {
      name: "address-attribution uncertain confirm maps factual reason code and ignores raw payload fields",
      dialog: {
        requestId: "perm-addr-redacted",
        sessionId: "sess-1",
        streamId: "root",
        kind: "confirm",
        schemaJson: {},
        payloadJson: {
          isSecret: true,
          redactionReason: "address_attribution_uncertain",
          title: "never-leak-addr-title",
        },
        state: "cancelled",
        createdAt: "2026-12-07T00:00:00Z",
      },
      expected: {
        state: "cancelled",
        mode: "blocked",
        secretRedacted: true,
        title:
          "Данные скрыты: протокол не подтверждает принадлежность секретного сигнала ходу",
        decision: undefined,
      },
      forbiddenText: "never-leak-raw-title",
    },
  ])("$name", ({ dialog, expected, forbiddenText, deliveryLabel }) => {
    const events: StreamEvent[] = [
      makeToolEvent(1, "tc-1", "completed", { exitCode: 0 }),
      makeDialogEvent(2, dialog),
    ];
    const [perm] = collectPerms(projectStreamTurns(events, "root", { sessionId: "sess-1" }));
    expect(perm).toBeDefined();
    for (const [key, value] of Object.entries(expected)) {
      expect(perm.entry[key as keyof typeof perm.entry]).toEqual(value);
    }
    if (forbiddenText) {
      expect(JSON.stringify(perm.entry)).not.toContain(forbiddenText);
    }
    if (deliveryLabel) {
      expect(
        formatDialogDeliveryStatus(perm.entry.state, {
          recordedAckMode: perm.entry.recordedAckMode,
        }).label,
      ).toBe(deliveryLabel);
    }
  });

  it("correlates tool execution in both orders, isolates streams and delimiter chars, and handles Codex dual turnIds", () => {
    const specialTurn = "t:1\u0000/a";
    const specialTool = "tc:1\u0000/b";
    const nativeTurnId = "native-turn-1";
    const localTurnId = "local-turn-1";

    const events: StreamEvent[] = [
      // Tool before permission with delimiter chars and secret stderr
      makeToolEvent(1, specialTool, "running", {}, { turnId: specialTurn }),
      makeDialogEvent(
        2,
        makeVerifiedDialog({
          requestId: "perm-after-tool",
          answerJson: { decision: "accept" },
          meta: { turnId: specialTurn, toolCallId: specialTool, answerMode: "written_to_stdin" },
        }),
        { turnId: specialTurn },
      ),
      makeToolEvent(
        3,
        specialTool,
        "failed",
        { exitCode: 127, error: "internal stderr secret path /private/key" },
        { turnId: specialTurn },
      ),

      // Permission before tool on root, isolated from child-1 stream sharing toolCallId
      makeDialogEvent(
        4,
        makeVerifiedDialog({
          requestId: "perm-before-tool",
          answerJson: { decision: "accept" },
          meta: { turnId: "t-2", toolCallId: "tc-shared" },
        }),
        { turnId: "t-2" },
      ),
      makeToolEvent(5, "tc-shared", "completed", { exitCode: 0 }, { turnId: "t-2" }),
      makeToolEvent(6, "tc-shared", "failed", { exitCode: 1 }, { streamId: "child-1", turnId: "t-2" }),
      makeDialogEvent(
        7,
        makeVerifiedDialog({
          requestId: "perm-child",
          streamId: "child-1",
          answerJson: { decision: "accept" },
          meta: { turnId: "t-2", toolCallId: "tc-shared" },
        }),
        { streamId: "child-1", turnId: "t-2" },
      ),

      // Codex dual turnIds: payload has nativeTurnId, schema & event have localTurnId, running tool
      makeDialogEvent(
        8,
        makeVerifiedDialog({
          requestId: "perm-codex",
          answerJson: { decision: "accept" },
          payload: { turnId: nativeTurnId, toolCallId: "spoofed-payload-tc" },
          meta: { turnId: localTurnId, toolCallId: "item-codex", answerMode: "written_to_stdin" },
        }),
        { turnId: localTurnId },
      ),
      makeToolEvent(9, "item-codex", "running", {}, { turnId: localTurnId }),
    ];

    const rootTurns = projectStreamTurns(events, "root", { sessionId: "sess-1" });
    expect(rootTurns.map((t) => t.turnId)).toEqual([specialTurn, "t-2", localTurnId]);

    const byId = Object.fromEntries(collectPerms(rootTurns).map((p) => [p.entry.requestId, p.entry]));

    expect(byId["perm-after-tool"].toolExecution).toEqual({
      toolCallId: specialTool,
      toolName: "bash",
      status: "failed",
      exitCode: 127,
      firstEventBeforeRequest: true,
    });
    expect(formatPermissionExecutionText(byId["perm-after-tool"].toolExecution!)).toBe(
      "Последний известный статус инструмента · Ошибка или отказ · bash · код 127 · Первое событие инструмента пришло до запроса",
    );
    expect(JSON.stringify(byId["perm-after-tool"])).not.toContain("/private/key");

    expect(byId["perm-before-tool"].toolExecution).toEqual({
      toolCallId: "tc-shared",
      toolName: "bash",
      status: "completed",
      exitCode: 0,
      firstEventBeforeRequest: false,
    });
    expect(formatPermissionExecutionText(byId["perm-before-tool"].toolExecution!)).toBe(
      "Последний известный статус инструмента · Завершён · bash · код 0",
    );

    expect(byId["perm-codex"].toolExecution).toEqual({
      toolCallId: "item-codex",
      toolName: "bash",
      status: "running",
      firstEventBeforeRequest: false,
    });
    expect(formatPermissionExecutionText(byId["perm-codex"].toolExecution!)).toBe(
      "Последний известный статус инструмента · Получено начало, итог неизвестен · bash",
    );

    const childPerms = collectPerms(projectStreamTurns(events, "child-1", { sessionId: "sess-1" }));
    expect(childPerms).toHaveLength(1);
    expect(childPerms[0].entry.toolExecution).toEqual({
      toolCallId: "tc-shared",
      toolName: "bash",
      status: "failed",
      exitCode: 1,
      firstEventBeforeRequest: true,
    });
  });

  it.each<{
    name: string;
    events: StreamEvent[];
    expectCompletedAction?: boolean;
  }>([
    {
      name: "same toolCallId in another turn",
      events: [
        makeToolEvent(1, "tc-1", "completed", { exitCode: 0 }, { turnId: "t-1" }),
        makeDialogEvent(
          2,
          makeVerifiedDialog({ answerJson: { decision: "decline" }, meta: { turnId: "t-2", toolCallId: "tc-1" } }),
          { turnId: "t-2" },
        ),
      ],
    },
    {
      name: "conflicting ev.turnId vs meta.turnId",
      events: [
        makeToolEvent(1, "tc-1", "completed", {}, { turnId: "t-1" }),
        makeDialogEvent(
          2,
          makeVerifiedDialog({ answerJson: { decision: "accept" }, meta: { turnId: "t-1", toolCallId: "tc-1" } }),
          { turnId: "t-999" },
        ),
      ],
    },
    {
      name: "tool without ev.turnId (unproven turn)",
      events: [
        makeToolEvent(1, "tc-1", "completed", {}, { turnId: undefined }),
        makeDialogEvent(
          2,
          makeVerifiedDialog({ answerJson: { decision: "accept" }, meta: { turnId: undefined, toolCallId: "tc-1" } }),
          { turnId: undefined },
        ),
      ],
    },
    {
      name: "proven start tainted by subsequent unaddressed completion",
      events: [
        makeToolEvent(1, "tc-1", "running", {}, { turnId: "t-1" }),
        makeToolEvent(2, "tc-1", "completed", { exitCode: 0 }, { turnId: undefined }),
        makeToolEvent(3, "tc-1", "completed", { exitCode: 0 }, { turnId: "t-1" }),
        makeDialogEvent(4, makeVerifiedDialog({ answerJson: { decision: "accept" } }), { turnId: "t-1" }),
      ],
      expectCompletedAction: true,
    },
    {
      name: "unaddressed start followed by proven completion",
      events: [
        makeEvent(1, { kind: "message", role: "user", text: "Run command" }, { turnId: "t-1" }),
        makeToolEvent(2, "tc-1", "running", {}, { turnId: undefined }),
        makeToolEvent(3, "tc-1", "completed", {}, { turnId: "t-1" }),
        makeDialogEvent(4, makeVerifiedDialog({ answerJson: { decision: "accept" } }), { turnId: "t-1" }),
      ],
    },
    {
      name: "spoofed payloadJson turnId/toolCallId with whitespace schema IDs",
      events: [
        makeToolEvent(1, "tc-1", "completed", {}, { turnId: "t-1" }),
        makeDialogEvent(
          2,
          makeVerifiedDialog({
            answerJson: { decision: "accept" },
            payload: { turnId: "t-1", toolCallId: "tc-1" },
            meta: { turnId: "   ", toolCallId: "" },
          }),
          { turnId: "t-1" },
        ),
      ],
    },
    {
      name: "opaque turnId whitespace mismatch",
      events: [
        makeToolEvent(1, "tc-1", "completed", {}, { turnId: "t-1" }),
        makeDialogEvent(
          2,
          makeVerifiedDialog({ answerJson: { decision: "accept" }, meta: { turnId: " t-1 ", toolCallId: "tc-1" } }),
          { turnId: "t-1" },
        ),
      ],
    },
    {
      name: "foreign session tool in same turn and stream",
      events: [
        makeToolEvent(1, "tc-1", "completed", {}, { sessionId: "sess-other", turnId: "t-1" }),
        makeDialogEvent(2, makeVerifiedDialog({ answerJson: { decision: "accept" } }), { turnId: "t-1" }),
      ],
    },
  ])("drops toolExecution on $name", ({ events, expectCompletedAction }) => {
    const turns = projectStreamTurns(events, "root");
    const [perm] = collectPerms(turns);
    expect(perm.entry.toolExecution).toBeUndefined();
    if (expectCompletedAction) {
      const tool = turns[0].actions.find((a) => a.kind === "tool_call" && a.id === "tc-1");
      expect(tool?.kind === "tool_call" ? tool.status : null).toBe("completed");
    }
  });

  it.each<{
    name: string;
    preEvents: StreamEvent[];
    lateEventTurnId: string | undefined;
  }>([
    {
      name: "already-seen past turn without ev.turnId",
      preEvents: [makeEvent(1, { kind: "message", role: "user", text: "First turn" }, { turnId: "t-old" })],
      lateEventTurnId: undefined,
    },
    {
      name: "past turn first seen in truncated projection without ev.turnId",
      preEvents: [],
      lateEventTurnId: undefined,
    },
    {
      name: "past turn first seen in truncated projection with explicit ev.turnId",
      preEvents: [],
      lateEventTurnId: "t-old",
    },
  ])("preserves currentTurn for subsequent unaddressed text on late dialog ($name)", ({ preEvents, lateEventTurnId }) => {
    const events: StreamEvent[] = [
      ...preEvents,
      makeEvent(10, { kind: "message", role: "user", text: "Next turn" }, { turnId: "t-next" }),
      makeDialogEvent(
        11,
        makeVerifiedDialog({
          requestId: "perm-late",
          state: "cancelled",
          meta: { turnId: "t-old", toolCallId: "tc-old" },
        }),
        { turnId: lateEventTurnId },
      ),
      makeEvent(12, { kind: "message", role: "assistant", text: "Belongs to t-next" }, { turnId: undefined }),
    ];

    const turns = projectStreamTurns(events, "root");
    const oldTurn = turns.find((t) => t.turnId === "t-old");
    const nextTurn = turns.find((t) => t.turnId === "t-next");

    expect(
      oldTurn?.segments.some((s) => s.kind === "permission_history" && s.entry.requestId === "perm-late"),
    ).toBe(true);
    expect(nextTurn?.assistantMessages.map((m) => m.text)).toEqual(["Belongs to t-next"]);
  });

  it("maps crash-recovery reason code in secret question history without leaking raw payload fields", () => {
    const base: Dialog = {
      requestId: "q-crash",
      sessionId: "sess-1",
      streamId: "root",
      kind: "user_input",
      schemaJson: {},
      payloadJson: {
        isSecret: true,
        redactionReason: "crash_recovery_uncertain",
        title: "never-leak-question-title",
      },
      state: "cancelled",
      createdAt: "2026-12-07T00:00:00Z",
    };

    const crashEntry = buildDialogHistoryEntry(base, 1);
    expect(crashEntry.secretRedacted).toBe(true);
    expect(crashEntry.prompt).toBe("Данные скрыты после аварийного завершения запуска");
    expect(crashEntry.lines).toEqual([]);
    expect(JSON.stringify(crashEntry)).not.toContain("never-leak-question-title");

    const plainSecretEntry = buildDialogHistoryEntry(
      { ...base, requestId: "q-secret", payloadJson: { isSecret: true, title: "never-leak-plain" } },
      2,
    );
    expect(plainSecretEntry.secretRedacted).toBe(true);
    expect(plainSecretEntry.prompt).toBe("Dialog request (user_input)");
    expect(JSON.stringify(plainSecretEntry)).not.toContain("never-leak-plain");
  });

  it("correlates numeric composite permission answers only by exact lexeme and refuses float-rounded guesses", () => {
    const anyOf = [
      { const: "accept", "x-zavod-option": { kind: "allow_once", optionId: "opt-accept" } },
      { const: { limit: 1 }, "x-zavod-option": { kind: "unknown", optionId: "opt-float", name: "Limit 1.0" } },
      { const: { limit: 1 }, "x-zavod-option": { kind: "unknown", optionId: "opt-int", name: "Limit 1" } },
    ];
    const sidecar = { "1": '{"limit":1.0}', "2": '{"limit":1}' };

    const exactDlg: Dialog = {
      ...makeVerifiedDialog({
        requestId: "perm-num-exact",
        anyOf,
        answerJson: { decision: { limit: 1 } },
      }),
      permissionDecisionExactJson: sidecar,
      answerExactJson: '{"decision":{"limit":1}}',
    };
    const exactPerms = collectPerms(
      projectStreamTurns([makeDialogEvent(1, exactDlg)], "root", { sessionId: "sess-1" }),
    );
    expect(exactPerms[0].entry.decision?.label).toBe("Limit 1");
    expect(exactPerms[0].entry.decision?.optionMeta).toContain("opt-int");
    expect(exactPerms[0].entry.recordedAckMode).toBe("protocol_acked");

    // Without answerExactJson, numeric answers never guess the first float-equal option.
    const noLexemeDlg: Dialog = {
      ...makeVerifiedDialog({
        requestId: "perm-num-ambig",
        anyOf,
        answerJson: { decision: { limit: 1 } },
      }),
      permissionDecisionExactJson: sidecar,
    };
    const ambigPerms = collectPerms(
      projectStreamTurns([makeDialogEvent(2, noLexemeDlg)], "root", { sessionId: "sess-1" }),
    );
    expect(ambigPerms[0].entry.decision?.kind).toBe("unmatched");
    expect(ambigPerms[0].entry.recordedAckMode).toBeUndefined();

    // Non-numeric string answer still correlates normally without answerExactJson.
    const textDlg: Dialog = {
      ...makeVerifiedDialog({
        requestId: "perm-num-text",
        anyOf,
        answerJson: { decision: "accept" },
      }),
      permissionDecisionExactJson: sidecar,
    };
    const textPerms = collectPerms(
      projectStreamTurns([makeDialogEvent(3, textDlg)], "root", { sessionId: "sess-1" }),
    );
    expect(textPerms[0].entry.decision?.kind).toBe("allow_once");
    expect(textPerms[0].entry.recordedAckMode).toBe("protocol_acked");
  });
});
