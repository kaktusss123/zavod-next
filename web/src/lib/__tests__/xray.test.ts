import { describe, expect, it } from "vitest";
import type { Session, StreamEvent } from "../../gen/client.js";
import {
  formatSafeDeliveryReason,
  NO_AUTO_RETRY_NOTE,
  RESTART_PROCESS_HINT,
  resolveUserMessageDeliveryView,
} from "../deliveryPresentation.js";
import { isDeliveryConfirmedForTurnStart } from "../deliveryProjection.js";
import { uuidv7 } from "../uuidv7.js";
import {
  formatRussianStepCount,
  formatToolSummary,
  isTurnActiveInFeed,
  projectStreamTurns,
  projectStreamTurnsIncremental,
} from "../xray.js";

describe("projectStreamTurns (Inline X-Ray)", () => {
  it("shows each steer delivery on its own message after the shared turn completes", () => {
    const events = ([
      { kind: "message", role: "user", text: "Start", deliveryAttemptId: "primary", deliveryState: "delivered" },
      { kind: "message", role: "user", text: "Steer once", deliveryAttemptId: "steer-1", deliveryState: "dispatching" },
      { kind: "message", role: "user", text: "Steer again", deliveryAttemptId: "steer-2", deliveryState: "dispatching" },
      { kind: "message", role: "assistant", text: "Done" },
      { kind: "turn", status: "completed" },
      { kind: "turn", status: "started", deliveryAttemptId: "steer-1", deliveryState: "delivered" },
      { kind: "turn", status: "uncertain", deliveryAttemptId: "steer-2", deliveryState: "uncertain", errorCode: "process_restarted" },
    ] satisfies StreamEvent["payload"][]).map((payload, index): StreamEvent => ({
      seq: index + 1,
      sessionId: "s1",
      streamId: index < 5 ? "root" : "",
      turnId: "t1",
      createdAt: "2026-01-01T00:00:00Z",
      payload,
    }));

    const turns = projectStreamTurns(events, "root");

    expect(turns).toHaveLength(1);
    expect(turns[0]).toMatchObject({
      turnId: "t1",
      status: "completed",
      deliveryAttemptId: "primary",
      assistantMessages: [{ text: "Done" }],
      userMessages: [
        { text: "Start", deliveryState: "delivered" },
        { text: "Steer once", deliveryState: "delivered" },
        { text: "Steer again", deliveryState: "uncertain" },
      ],
    });
    expect(turns[0].errorCode).toBeUndefined();
  });

  it("keeps a native completion when the initial send receipt is uncertain", () => {
    const events = ([
      { kind: "message", role: "user", text: "Start", deliveryAttemptId: "send", deliveryState: "dispatching" },
      { kind: "turn", status: "completed", usage: { inputTokens: 10, outputTokens: 20 } },
      { kind: "turn", status: "uncertain", deliveryAttemptId: "send", deliveryState: "uncertain", errorCode: "process_restarted" },
    ] satisfies StreamEvent["payload"][]).map((payload, index): StreamEvent => ({
      seq: index + 1,
      sessionId: "s1",
      streamId: "root",
      turnId: "t1",
      createdAt: "2026-01-01T00:00:00Z",
      payload,
    }));

    const [turn] = projectStreamTurns(events, "root");
    expect(turn).toMatchObject({
      status: "completed",
      usage: { inputTokens: 10, outputTokens: 20 },
      deliveryState: "uncertain",
      userMessages: [{ deliveryState: "uncertain" }],
    });
    expect(turn.errorCode).toBeUndefined();
  });

  it("keeps a failed turn and the completed turn after resume separate", () => {
    const events = ([
      { kind: "message", role: "user", text: "Original", deliveryAttemptId: "send", deliveryState: "dispatching" },
      { kind: "turn", status: "started" },
      { kind: "message", role: "assistant", text: "Partial response", delta: true },
      { kind: "turn", status: "started", deliveryAttemptId: "send", deliveryState: "delivered" },
      { kind: "turn", status: "failed", errorCode: "process_exited" },
      { kind: "message", role: "user", text: "From the queue", deliveryAttemptId: "queued", deliveryState: "dispatching" },
      { kind: "turn", status: "started" },
      { kind: "turn", status: "completed" },
      { kind: "turn", status: "started", deliveryAttemptId: "queued", deliveryState: "delivered" },
    ] satisfies StreamEvent["payload"][]).map((payload, index): StreamEvent => ({
      seq: index + 1,
      sessionId: "session",
      streamId: index === 3 || index === 8 ? "" : "root",
      turnId: index < 5 ? "original" : "resumed",
      createdAt: "2026-01-01T00:00:00Z",
      payload,
    }));

    expect(projectStreamTurns(events, "root")).toMatchObject([
      {
        turnId: "original",
        status: "failed",
        errorCode: "process_exited",
        userMessages: [{ text: "Original", deliveryState: "delivered" }],
        assistantMessages: [{ text: "Partial response", streaming: false }],
      },
      {
        turnId: "resumed",
        status: "completed",
        userMessages: [{ text: "From the queue", deliveryState: "delivered" }],
        assistantMessages: [],
      },
    ]);
  });

  it("groups thinking, merged tool calls, deltas, and subagent links into compact turns", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "Check repo status" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: { kind: "thinking", text: "Inspecting ", delta: true },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "thinking", text: "files first.", delta: true, finished: true },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "running",
          summary: "README.md",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "completed",
          lineCount: 42,
          output: "# ZAVOD",
        },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-2",
          name: "run_bash",
          category: "bash",
          status: "completed",
          cwd: "/repo/app",
          exitCode: 0,
          output: "clean",
        },
      },
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:07Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-3",
          name: "spawn_subagent",
          category: "subagent",
          status: "completed",
          childStreamId: "sub-stream-1",
        },
      },
      {
        seq: 8,
        sessionId: "s1",
        streamId: "sub-stream-1",
        turnId: "sub-t1",
        createdAt: "2026-01-01T00:00:08Z",
        payload: { kind: "message", role: "assistant", text: "Subagent report" },
      },
      {
        seq: 9,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:09Z",
        payload: { kind: "message", role: "assistant", text: "All ", delta: true },
      },
      {
        seq: 10,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:10Z",
        payload: { kind: "message", role: "assistant", text: "clean.", delta: true },
      },
      {
        seq: 11,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:11Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const rootTurns = projectStreamTurns(events, "root");
    expect(rootTurns).toHaveLength(1);
    const turn = rootTurns[0];
    expect(turn.actionSummary).toBe("4 шага · read, bash, subagent");
    expect(turn.toolCallCount).toBe(3);
    expect(turn.thinkingCount).toBe(1);
    expect(turn.actions[0]).toMatchObject({
      kind: "thinking",
      text: "Inspecting files first.",
      finished: true,
    });
    expect(turn.actions[1]).toMatchObject({
      kind: "tool_call",
      id: "tc-1",
      status: "completed",
      lineCount: 42,
    });
    expect(turn.actions[3]).toMatchObject({
      kind: "tool_call",
      id: "tc-3",
      childStreamId: "sub-stream-1",
    });
    expect(turn.assistantMessages[0].text).toBe("All clean.");
    expect(turn.assistantMessages[0].streaming).toBe(false);

    // Subagent stream projects independently
    const subTurns = projectStreamTurns(events, "sub-stream-1");
    expect(subTurns).toHaveLength(1);
    expect(subTurns[0].assistantMessages[0].text).toBe("Subagent report");
  });

  it("merges queued user message and assistant/thinking/tool_call events sharing the same turnId into one turn", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "queue",
          action: "dispatched",
          queuePaused: false,
          messageId: "q-msg-1",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "turn-queued-1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Run queued integration check",
          deliveryAttemptId: "att-q1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        // FinishDelivery may omit turnId and link by deliveryAttemptId
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-q1",
          deliveryState: "delivered",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "turn-queued-1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "thinking",
          text: "Planning test execution",
          finished: true,
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "turn-queued-1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-q1",
          name: "run_bash",
          category: "bash",
          status: "completed",
          exitCode: 0,
        },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "turn-queued-1",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Integration checks passed.",
        },
      },
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "turn-queued-1",
        createdAt: "2026-01-01T00:00:07Z",
        payload: {
          kind: "turn",
          status: "completed",
        },
      },
    ];

    const turns = projectStreamTurns(events, "root");
    expect(turns).toHaveLength(1);
    const turn = turns[0];
    expect(turn.turnId).toBe("turn-queued-1");
    expect(turn.userMessages).toHaveLength(1);
    expect(turn.userMessages[0].text).toBe("Run queued integration check");
    expect(turn.userMessages[0].deliveryState).toBe("delivered");
    expect(turn.thinkingCount).toBe(1);
    expect(turn.toolCallCount).toBe(1);
    expect(turn.assistantMessages).toHaveLength(1);
    expect(turn.assistantMessages[0].text).toBe("Integration checks passed.");
    expect(turn.status).toBe("completed");
  });

  it("keeps a not_sent attempt visible as an unstarted failed attempt alongside a later confirmed retry", () => {
    const events: StreamEvent[] = [
      // Attempt 1 cancelled before stdin write
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-cancelled",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Deploy release",
          inputMode: "send",
          commandId: "cmd-1",
          deliveryAttemptId: "att-cancelled",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-cancelled",
          deliveryState: "not_sent",
          errorCode: "launch_superseded",
        },
      },
      // Attempt 2 succeeds on re-dispatch
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-confirmed",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Deploy release",
          inputMode: "send",
          commandId: "cmd-2",
          deliveryAttemptId: "att-ok",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-ok",
          deliveryState: "delivered",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-confirmed",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Release deployed.",
        },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-confirmed",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "turn",
          status: "completed",
        },
      },
    ];

    const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turns).toHaveLength(2);
    expect(turns[0].turnId).toBe("t-cancelled");
    expect(turns[0].status).toBeUndefined();
    expect(turns[0].deliveryState).toBe("not_sent");
    expect(isTurnActiveInFeed(turns[0], true, "running")).toBe(false);
    expect(turns[0].userMessages).toHaveLength(1);
    expect(turns[0].userMessages[0]).toMatchObject({
      id: "attempt-att-cancelled",
      text: "Deploy release",
      commandId: "cmd-1",
      deliveryAttemptId: "att-cancelled",
      deliveryState: "not_sent",
      delivery: {
        outcome: "not_sent",
        isProblem: true,
        errorCodes: ["launch_superseded"],
      },
    });

    expect(turns[1].turnId).toBe("t-confirmed");
    expect(turns[1].status).toBe("completed");
    expect(turns[1].userMessages).toHaveLength(1);
    expect(turns[1].userMessages[0]).toMatchObject({
      id: "attempt-att-ok",
      commandId: "cmd-2",
      deliveryAttemptId: "att-ok",
      deliveryState: "delivered",
    });
    expect(turns[1].assistantMessages[0].text).toBe("Release deployed.");
  });

  it("keeps a not_sent steer attempt visible inside the active turn without finalizing the turn or hiding uncertain turns", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-active",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Start refactor",
          inputMode: "send",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-active",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Cancelled steer",
          inputMode: "steer",
          deliveryAttemptId: "att-steer-cancelled",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-steer-cancelled",
          deliveryState: "not_sent",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-uncertain",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Uncertain turn",
          inputMode: "send",
          deliveryAttemptId: "att-uncertain",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "turn",
          status: "uncertain",
          deliveryAttemptId: "att-uncertain",
          deliveryState: "uncertain",
        },
      },
    ];

    const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turns).toHaveLength(2);
    expect(turns[0].turnId).toBe("t-active");
    expect(turns[0].status).toBeUndefined();
    expect(turns[0].userMessages.map((m) => [m.text, m.deliveryState])).toEqual([
      ["Start refactor", "delivered"],
      ["Cancelled steer", "not_sent"],
    ]);
    expect(turns[1].turnId).toBe("t-uncertain");
    expect(turns[1].status).toBeUndefined();
    expect(turns[1].deliveryState).toBe("uncertain");
    expect(turns[1].userMessages[0].deliveryState).toBe("uncertain");
    expect(isTurnActiveInFeed(turns[1], true, "running")).toBe(false);
  });

  it("preserves both the not_sent queued attempt and the later delivered retry as distinct records", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "queued B",
          inputMode: "queue",
          queueMessageId: "q-b",
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "queue",
          action: "dispatched",
          queuePaused: false,
          messageId: "q-b",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "interrupted",
          deliveryAttemptId: "att-1",
          deliveryState: "not_sent",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "queue",
          action: "updated",
          queuePaused: false,
          messageId: "q-b",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-2",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "message",
          role: "user",
          text: "queued B",
          inputMode: "queue",
          queueMessageId: "q-b",
          deliveryAttemptId: "att-2",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "queue",
          action: "dispatched",
          queuePaused: false,
          messageId: "q-b",
        },
      },
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-2",
        createdAt: "2026-01-01T00:00:07Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-2",
          deliveryState: "delivered",
        },
      },
      {
        seq: 8,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:08Z",
        payload: {
          kind: "queue",
          action: "deleted",
          queuePaused: false,
          messageId: "q-b",
        },
      },
      {
        seq: 9,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-2",
        createdAt: "2026-01-01T00:00:09Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "reply B",
        },
      },
      {
        seq: 10,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-2",
        createdAt: "2026-01-01T00:00:10Z",
        payload: {
          kind: "turn",
          status: "completed",
        },
      },
    ];

    const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turns).toHaveLength(2);
    expect(turns[0]).toMatchObject({
      turnId: "t-1",
      deliveryAttemptId: "att-1",
      deliveryState: "not_sent",
    });
    expect(turns[0].status).toBeUndefined();
    expect(turns[0].userMessages[0]).toMatchObject({
      id: "attempt-att-1",
      queueMessageId: "q-b",
      deliveryState: "not_sent",
    });

    const confirmedTurn = turns[1];
    expect(confirmedTurn.turnId).toBe("t-2");
    expect(confirmedTurn.status).toBe("completed");
    expect(confirmedTurn.deliveryAttemptId).toBe("att-2");
    expect(confirmedTurn.deliveryState).toBe("delivered");
    expect(confirmedTurn.userMessages).toHaveLength(1);
    expect(confirmedTurn.userMessages[0]).toMatchObject({
      id: "attempt-att-2",
      text: "queued B",
      queueMessageId: "q-b",
      deliveryAttemptId: "att-2",
      deliveryState: "delivered",
    });
    expect(confirmedTurn.assistantMessages).toHaveLength(1);
    expect(confirmedTurn.assistantMessages[0].text).toBe("reply B");
  });

  it("projects single-step user -> tools -> assistant into [user_message, action_group, assistant_message]", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "List files" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "run_bash",
          category: "bash",
          status: "completed",
          summary: "ls",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "message", role: "assistant", text: "Found README.md." },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.segments.map((s) => s.kind)).toEqual([
      "user_message",
      "action_group",
      "assistant_message",
    ]);
    const group = turn.segments[1];
    expect(group.kind).toBe("action_group");
    if (group.kind === "action_group") {
      expect(group.toolCallCount).toBe(1);
      expect(group.actionSummary).toBe("1 шаг · bash");
    }
  });

  it("preserves multi-step chronology without concatenating or duplicating assistant messages", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "Inspect and fix" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "run_bash",
          category: "bash",
          status: "completed",
          summary: "git diff",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "message", role: "assistant", text: "Checked ", delta: true },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: { kind: "message", role: "assistant", text: "diff.", delta: true },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: { kind: "message", role: "assistant", text: "Checked diff.", delta: false },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-2",
          name: "edit_file",
          category: "edit",
          status: "completed",
          summary: "src/app.ts",
        },
      },
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:07Z",
        payload: { kind: "message", role: "assistant", text: "## Summary\nFixed.", delta: true },
      },
      {
        seq: 8,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:08Z",
        payload: { kind: "message", role: "assistant", text: "## Summary\nFixed.", delta: false },
      },
      {
        seq: 9,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:09Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.segments.map((s) => s.kind)).toEqual([
      "user_message",
      "action_group",
      "assistant_message",
      "action_group",
      "assistant_message",
    ]);
    expect(turn.assistantMessages).toHaveLength(2);
    expect(turn.assistantMessages[0]).toMatchObject({ text: "Checked diff.", streaming: false });
    expect(turn.assistantMessages[1]).toMatchObject({ text: "## Summary\nFixed.", streaming: false });
    expect(turn.segments[1]).toMatchObject({
      kind: "action_group",
      toolCallCount: 1,
      actionSummary: "1 шаг · bash",
    });
    expect(turn.segments[3]).toMatchObject({
      kind: "action_group",
      toolCallCount: 1,
      actionSummary: "1 шаг · edit",
    });
    expect(turn.toolCallCount).toBe(2);
  });

  it("updates a tool call in place inside its original action group on late completion", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "Run checks" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "run_bash",
          category: "bash",
          status: "running",
          summary: "npm test",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "message", role: "assistant", text: "Running ", delta: true },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "run_bash",
          category: "bash",
          status: "completed",
          exitCode: 0,
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: { kind: "message", role: "assistant", text: "now complete.", delta: true },
      },
    ];

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.segments.map((s) => s.kind)).toEqual([
      "user_message",
      "action_group",
      "assistant_message",
    ]);
    const group = turn.segments[1];
    expect(group.kind).toBe("action_group");
    if (group.kind === "action_group") {
      expect(group.actions).toHaveLength(1);
      expect(group.actions[0]).toMatchObject({
        kind: "tool_call",
        id: "tc-1",
        status: "completed",
        exitCode: 0,
      });
      expect(group.hasRunningAction).toBe(false);
    }
    expect(turn.assistantMessages).toHaveLength(1);
    expect(turn.assistantMessages[0]).toMatchObject({
      text: "Running now complete.",
      streaming: true,
    });
  });

  it("finalizes an open streaming thinking block on snapshot and deduplicates later replays", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "Check" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: { kind: "thinking", text: "Need ", delta: true, finished: false },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "thinking", text: "check.", delta: true, finished: false },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: { kind: "thinking", text: "Need check.", delta: false, finished: true },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: { kind: "thinking", text: "Need check.", delta: false, finished: true },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:06Z",
        payload: { kind: "thinking", text: "Second thought.", delta: false, finished: true },
      },
    ];

    const [turn] = projectStreamTurns(events, "root");
    const thoughts = turn.actions.filter((a) => a.kind === "thinking");
    expect(thoughts).toHaveLength(2);
    expect(thoughts[0]).toMatchObject({ text: "Need check.", finished: true });
    expect(thoughts[1]).toMatchObject({ text: "Second thought.", finished: true });
  });

  it("places a mid-turn steer user message chronologically between segments", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Start work",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "completed",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "message", role: "assistant", text: "Interim note", delta: true },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Also check tests",
          deliveryAttemptId: "att-steer",
          deliveryState: "delivered",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: { kind: "message", role: "assistant", text: "Checked tests too.", delta: false },
      },
    ];

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.segments.map((s) => s.kind)).toEqual([
      "user_message",
      "action_group",
      "assistant_message",
      "user_message",
      "assistant_message",
    ]);
    expect(turn.assistantMessages[0]).toMatchObject({ text: "Interim note", streaming: false });
    expect(turn.assistantMessages[1]).toMatchObject({ text: "Checked tests too.", streaming: false });
    expect(turn.segments[3]).toMatchObject({
      kind: "user_message",
      message: { text: "Also check tests" },
    });
  });

  it("pins a waiting steer to the bottom of the turn and moves the same record to firstRegisteredSeq without breaking earlier action_group IDs", () => {
    const baseEvents: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Inspect files",
          inputMode: "send",
          deliveryAttemptId: "att-main",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "completed",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Also run unit tests",
          inputMode: "steer",
          commandId: "cmd-steer-1",
          deliveryAttemptId: "att-steer-1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-2",
          name: "run_bash",
          category: "bash",
          status: "running",
        },
      },
    ];

    // While waiting: tc-1 and tc-2 sit ABOVE the steer in grp-2; steer sits once at bottom.
    const [pendingTurn] = projectStreamTurns(baseEvents, "root", { sessionId: "s1" });
    expect(pendingTurn.segments.map((s) => [s.kind, s.id])).toEqual([
      ["user_message", "attempt-att-main"],
      ["action_group", "grp-2"],
      ["user_message", "attempt-att-steer-1"],
    ]);
    const pendingSteer = pendingTurn.userMessages[1];
    expect(pendingSteer.commandId).toBe("cmd-steer-1");
    expect(resolveUserMessageDeliveryView(pendingSteer, "started")).toMatchObject({
      isPendingSteer: true,
      bubbleVariant: "pending_steer",
      showNotice: false,
    });
    expect(
      resolveUserMessageDeliveryView(
        { inputMode: "send", deliveryState: "dispatching" },
        "started",
      ),
    ).toMatchObject({
      bubbleVariant: "pending_steer",
      showNotice: false,
    });

    // Once registered at seq 5 (and duplicated at seq 7), steer moves to seq 5 before tc-3 (seq 6),
    // keeping its stable ID and preserving grp-2's ID for disclosure state.
    const registeredEvents: StreamEvent[] = [
      ...baseEvents,
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer-1",
          deliveryEvidence: "registered",
        },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-3",
          name: "edit_file",
          category: "edit",
          status: "completed",
        },
      },
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:07Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer-1",
          deliveryEvidence: "registered",
        },
      },
    ];

    const [registeredTurn] = projectStreamTurns(registeredEvents, "root", { sessionId: "s1" });
    expect(registeredTurn.segments.map((s) => [s.kind, s.id])).toEqual([
      ["user_message", "attempt-att-main"],
      ["action_group", "grp-2"],
      ["user_message", "attempt-att-steer-1"],
      ["action_group", "grp-6"],
    ]);
    const grp2 = registeredTurn.segments[1];
    const grp6 = registeredTurn.segments[3];
    expect(grp2.kind === "action_group" && grp2.actions.map((a) => a.id)).toEqual([
      "tc-1",
      "tc-2",
    ]);
    expect(grp6.kind === "action_group" && grp6.actions.map((a) => a.id)).toEqual([
      "tc-3",
    ]);
    expect(registeredTurn.userMessages[1].delivery?.firstRegisteredSeq).toBe(5);
    expect(
      resolveUserMessageDeliveryView(registeredTurn.userMessages[1], "started"),
    ).toMatchObject({
      isPendingSteer: false,
      showNotice: false,
      boxed: false,
      bubbleVariant: "normal",
      headline: null,
    });
  });

  it("never moves a primary send even when registered evidence arrives late after tool calls", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Initial prompt",
          inputMode: "send",
          deliveryAttemptId: "att-main",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "completed",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-main",
          deliveryEvidence: "registered",
        },
      },
    ];

    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.segments.map((s) => [s.kind, s.id])).toEqual([
      ["user_message", "attempt-att-main"],
      ["action_group", "grp-2"],
    ]);
  });

  it("preserves left_pending, rejected, and uncertain evidence alongside a delivered receipt regardless of arrival order", () => {
    for (const preciseEvidence of ["left_pending", "rejected", "uncertain"] as const) {
      for (const deliveredFirst of [true, false]) {
        const deliveryEvents: StreamEvent["payload"][] = deliveredFirst
          ? [
              { kind: "turn", status: "started", deliveryAttemptId: "att-s", deliveryState: "delivered" },
              {
                kind: "turn",
                status: "started",
                deliveryAttemptId: "att-s",
                deliveryEvidence: preciseEvidence,
                errorCode: "turn_ended",
              },
            ]
          : [
              {
                kind: "turn",
                status: "started",
                deliveryAttemptId: "att-s",
                deliveryEvidence: preciseEvidence,
                errorCode: "turn_ended",
              },
              { kind: "turn", status: "started", deliveryAttemptId: "att-s", deliveryState: "delivered" },
            ];

        const events: StreamEvent[] = [
          {
            seq: 1,
            sessionId: "s1",
            streamId: "root",
            turnId: "t1",
            createdAt: "2026-01-01T00:00:01Z",
            payload: {
              kind: "message",
              role: "user",
              text: "Main",
              inputMode: "send",
              deliveryAttemptId: "att-main",
              deliveryState: "delivered",
            },
          },
          {
            seq: 2,
            sessionId: "s1",
            streamId: "root",
            turnId: "t1",
            createdAt: "2026-01-01T00:00:02Z",
            payload: {
              kind: "message",
              role: "user",
              text: "Steer follow-up",
              inputMode: "steer",
              deliveryAttemptId: "att-s",
              deliveryState: "dispatching",
            },
          },
          ...deliveryEvents.map(
            (payload, idx): StreamEvent => ({
              seq: idx + 3,
              sessionId: "s1",
              streamId: "",
              turnId: "t1",
              createdAt: "2026-01-01T00:00:03Z",
              payload,
            }),
          ),
          {
            seq: 5,
            sessionId: "s1",
            streamId: "root",
            turnId: "t1",
            createdAt: "2026-01-01T00:00:05Z",
            payload: { kind: "turn", status: "completed" },
          },
        ];

        const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
        const steer = turn.userMessages[1];
        expect(steer.delivery?.outcome).toBe(preciseEvidence);
        expect(steer.delivery?.hasConflict).toBe(false);
        expect(steer.delivery?.isProblem).toBe(true);

        const view = resolveUserMessageDeliveryView(steer, turn.status);
        expect(view.showNotice).toBe(true);
        expect(view.role).toBe("alert");
        expect(view.details).toContain(NO_AUTO_RETRY_NOTE);
        if (preciseEvidence === "left_pending") {
          expect(view.details).toContain(RESTART_PROCESS_HINT);
        } else {
          expect(view.details).not.toContain(RESTART_PROCESS_HINT);
        }
      }
    }
  });

  it("does not overwrite early registered/completed/failed with late written or acknowledged and distinguishes owner uncertainty from late facts", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Primary",
          inputMode: "send",
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-1",
          deliveryEvidence: "registered",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-1",
          deliveryEvidence: "written",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-1",
          deliveryEvidence: "acknowledged",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Owner uncertain steer",
          inputMode: "steer",
          deliveryAttemptId: "att-owner-unc",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 6,
        sessionId: "s1",
        streamId: "",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "turn",
          status: "uncertain",
          deliveryAttemptId: "att-owner-unc",
          deliveryState: "uncertain",
          errorCode: "process_restarted",
        },
      },
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:07Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-owner-unc",
          deliveryEvidence: "registered",
        },
      },
    ];

    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.userMessages[0].delivery?.outcome).toBe("registered");

    const ownerUnc = turn.userMessages[1];
    expect(ownerUnc.delivery?.ownerUncertain).toBe(true);
    expect(ownerUnc.delivery?.outcome).toBe("uncertain");
    expect(ownerUnc.delivery?.lateEvidence).toEqual(["registered"]);
    const view = resolveUserMessageDeliveryView(ownerUnc, "completed");
    expect(view.headline).toBe("Позже исполнитель принял сообщение в ход");
    expect(view.details).toContain("Квитанция отправки была неопределённой.");
    expect(view.details).not.toContain(RESTART_PROCESS_HINT);
  });

  it("handles interrupted turn with written + delivered steer without claiming application or infinite waiting", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Run long task",
          inputMode: "send",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Stop and switch",
          inputMode: "steer",
          deliveryAttemptId: "att-steer",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer",
          deliveryEvidence: "written",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer",
          deliveryState: "delivered",
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: { kind: "turn", status: "interrupted" },
      },
    ];

    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.status).toBe("interrupted");
    const steer = turn.userMessages[1];
    expect(steer.delivery?.outcome).toBe("written");
    const view = resolveUserMessageDeliveryView(steer, turn.status);
    expect(view.isPendingSteer).toBe(false);
    expect(view.bubbleVariant).toBe("normal");
    expect(view.headline).toBe("Уточнение передано, но место в ходе неизвестно");
  });

  it("keeps duplicate identical steer texts separate, ignores foreign session/stream/turn IDs, and flags contradictory facts", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Start",
          inputMode: "send",
          deliveryAttemptId: "att-main",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Same steer text",
          inputMode: "steer",
          deliveryAttemptId: "att-s1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Same steer text",
          inputMode: "steer",
          deliveryAttemptId: "att-s2",
          deliveryState: "dispatching",
        },
      },
      // Foreign session event with matching attemptId must be ignored
      {
        seq: 4,
        sessionId: "s-foreign",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:04Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-s1",
          deliveryEvidence: "rejected",
        },
      },
      // Foreign streamId event with matching attemptId must be ignored
      {
        seq: 5,
        sessionId: "s1",
        streamId: "sub-stream-1",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:05Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-s1",
          deliveryEvidence: "rejected",
        },
      },
      // Foreign turnId event with matching attemptId must be ignored
      {
        seq: 6,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-other",
        createdAt: "2026-01-01T00:00:06Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-s1",
          deliveryEvidence: "rejected",
        },
      },
      // Contradictory facts on att-s2: not_sent + written
      {
        seq: 7,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:07Z",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-s2",
          deliveryState: "not_sent",
        },
      },
      {
        seq: 8,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:08Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-s2",
          deliveryEvidence: "written",
        },
      },
      // Duplicate seq 8 must be deduplicated
      {
        seq: 8,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:08Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-s2",
          deliveryEvidence: "written",
        },
      },
    ];

    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.userMessages).toHaveLength(3);
    expect(turn.userMessages[1]).toMatchObject({
      id: "attempt-att-s1",
      text: "Same steer text",
      delivery: { outcome: "dispatching", isProblem: false },
    });
    expect(turn.userMessages[2]).toMatchObject({
      id: "attempt-att-s2",
      text: "Same steer text",
      delivery: {
        outcome: "not_sent",
        hasConflict: true,
        isProblem: true,
      },
    });
    expect(turn.userMessages[2].delivery?.hasConflict).toBe(true);
  });

  it("keeps own-stream message when a foreign stream uses the same deliveryAttemptId in either order and ignores ambiguous empty-stream receipts", () => {
    for (const foreignFirst of [true, false]) {
      const foreignMsg: StreamEvent = {
        seq: foreignFirst ? 1 : 2,
        sessionId: "s1",
        streamId: "sub-stream-1",
        turnId: "t-sub",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Foreign stream prompt",
          inputMode: "send",
          deliveryAttemptId: "att-shared",
          deliveryState: "dispatching",
        },
      };
      const rootMsg: StreamEvent = {
        seq: foreignFirst ? 2 : 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-root",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Root stream prompt",
          inputMode: "steer",
          deliveryAttemptId: "att-shared",
          deliveryState: "dispatching",
        },
      };
      const events: StreamEvent[] = [
        foreignMsg,
        rootMsg,
        // Ambiguous legacy receipt without streamId and without turnId must NOT falsely confirm or register.
        {
          seq: 3,
          sessionId: "s1",
          streamId: "",
          createdAt: "2026-01-01T00:00:03Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-shared",
            deliveryState: "delivered",
            deliveryEvidence: "registered",
          },
        },
        // Foreign stream receipt must be ignored for root.
        {
          seq: 4,
          sessionId: "s1",
          streamId: "sub-stream-1",
          turnId: "t-sub",
          createdAt: "2026-01-01T00:00:04Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-shared",
            deliveryEvidence: "rejected",
          },
        },
      ];

      const rootTurns = projectStreamTurns(events, "root", { sessionId: "s1" });
      expect(rootTurns).toHaveLength(1);
      expect(rootTurns[0].userMessages).toHaveLength(1);
      expect(rootTurns[0].userMessages[0]).toMatchObject({
        text: "Root stream prompt",
        deliveryAttemptId: "att-shared",
        delivery: {
          outcome: "dispatching",
        },
      });
      expect(
        rootTurns[0].userMessages[0].delivery?.firstRegisteredSeq,
      ).toBeUndefined();
    }
  });

  it("keeps two turns with the same deliveryAttemptId separate in either order and ignores ambiguous turnless receipts", () => {
    for (const t1First of [true, false]) {
      const turnA: StreamEvent = {
        seq: t1First ? 1 : 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "First turn message",
          inputMode: "steer",
          deliveryAttemptId: "att-dup",
          deliveryState: "dispatching",
        },
      };
      const turnB: StreamEvent = {
        seq: t1First ? 2 : 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t2",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Second turn message",
          inputMode: "steer",
          deliveryAttemptId: "att-dup",
          deliveryState: "dispatching",
        },
      };
      const events: StreamEvent[] = [
        turnA,
        turnB,
        // Turnless receipt is ambiguous across t1 and t2 -> no false delivered/registered.
        {
          seq: 3,
          sessionId: "s1",
          streamId: "root",
          createdAt: "2026-01-01T00:00:03Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-dup",
            deliveryState: "delivered",
            deliveryEvidence: "registered",
          },
        },
        // Turn-scoped receipt binds only to t2.
        {
          seq: 4,
          sessionId: "s1",
          streamId: "root",
          turnId: "t2",
          createdAt: "2026-01-01T00:00:04Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-dup",
            deliveryEvidence: "registered",
          },
        },
      ];

      const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
      expect(turns).toHaveLength(2);
      const t1 = turns.find((t) => t.turnId === "t1")!;
      const t2 = turns.find((t) => t.turnId === "t2")!;
      expect(t1.userMessages[0].text).toBe("First turn message");
      expect(t2.userMessages[0].text).toBe("Second turn message");
      expect(t1.userMessages[0].id).not.toBe(t2.userMessages[0].id);
      expect(t1.userMessages[0].delivery?.outcome).toBe("dispatching");
      expect(t1.userMessages[0].delivery?.firstRegisteredSeq).toBeUndefined();
      expect(t2.userMessages[0].delivery?.outcome).toBe("registered");
      expect(t2.userMessages[0].delivery?.firstRegisteredSeq).toBe(4);
    }
  });

  it("shows conditional restart hint for both restart_required codes even with earlier delivered, and hides raw/prototype codes", () => {
    expect(formatSafeDeliveryReason("rpc_error_-32600")).toBeNull();
    expect(formatSafeDeliveryReason("toString")).toBeNull();
    expect(formatSafeDeliveryReason("constructor")).toBeNull();
    expect(formatSafeDeliveryReason("__proto__")).toBeNull();
    expect(formatSafeDeliveryReason("agy_prompt_waiting_dialog")).toBe(
      "Исполнитель ждёт ответа на вопрос или разрешения.",
    );

    for (const code of [
      "steer_left_pending_restart_required",
      "steer_state_uncertain_restart_required",
    ] as const) {
      const events: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Primary",
            inputMode: "send",
            deliveryAttemptId: "att-main",
            deliveryState: "delivered",
          },
        },
        {
          seq: 2,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:02Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-main",
            deliveryEvidence: "acknowledged",
          },
        },
        {
          seq: 3,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:03Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Steer check",
            inputMode: "steer",
            deliveryAttemptId: "att-steer",
            deliveryState: "delivered",
          },
        },
        {
          seq: 4,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:04Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-steer",
            deliveryEvidence:
              code === "steer_left_pending_restart_required"
                ? "left_pending"
                : "uncertain",
            errorCode: code,
            errorMessage: "internal raw stderr should never appear",
          },
        },
        {
          seq: 5,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:05Z",
          payload: { kind: "turn", status: "completed" },
        },
      ];

      const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
      expect(turn.status).toBe("completed");
      // Primary send with acknowledged evidence renders cleanly without extra badge.
      expect(
        resolveUserMessageDeliveryView(turn.userMessages[0], turn.status),
      ).toMatchObject({ showNotice: false });

      const steerView = resolveUserMessageDeliveryView(
        turn.userMessages[1],
        turn.status,
      );
      expect(steerView.showNotice).toBe(true);
      expect(steerView.role).toBe("alert");
      expect(steerView.details).toContain(RESTART_PROCESS_HINT);
      expect(steerView.details).toContain(NO_AUTO_RETRY_NOTE);
      const renderedText = [steerView.headline ?? "", ...steerView.details].join(" ");
      expect(renderedText).not.toContain(code);
      expect(renderedText).not.toContain("internal raw stderr");
    }
  });

  it("folds legacy user deltas without deliveryAttemptId into one projection in all dispatching/delivered/uncertain orders without merging unrelated attempts", () => {
    const orders = [
      ["dispatching", "uncertain"],
      ["uncertain", "dispatching"],
      ["delivered", "uncertain"],
      ["uncertain", "delivered"],
    ] as const;

    for (const [firstState, secondState] of orders) {
      const events: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "s1",
          streamId: "root",
          turnId: "t-delta",
          createdAt: "2026-01-01T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Part 1 ",
            delta: true,
            inputMode: "send",
            deliveryState: firstState,
          },
        },
        {
          seq: 2,
          sessionId: "s1",
          streamId: "root",
          turnId: "t-delta",
          createdAt: "2026-01-01T00:00:02Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Part 2",
            delta: true,
            inputMode: "send",
            deliveryState: secondState,
          },
        },
      ];

      const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
      expect(turns).toHaveLength(1);
      expect(turns[0].userMessages).toHaveLength(1);
      const msg = turns[0].userMessages[0];
      expect(msg.text).toBe("Part 1 Part 2");
      expect(msg.deliveryState).toBe("uncertain");
      expect(msg.delivery).toMatchObject({
        inputMode: "send",
        receiptState: "uncertain",
        ownerUncertain: true,
        outcome: "uncertain",
        isProblem: true,
      });

      const view = resolveUserMessageDeliveryView(msg, turns[0].status);
      expect(view).toMatchObject({
        showNotice: true,
        boxed: true,
        role: "alert",
        tone: "uncertain",
        bubbleVariant: "uncertain",
        headline: "Неизвестно, дошло ли сообщение",
      });
      expect(isTurnActiveInFeed(turns[0], true, "running")).toBe(false);
    }

    // Unrelated legacy delta attempts (distinct commandId or inputMode) stay separate.
    const unrelatedEvents: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-sep",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "First attempt",
          delta: true,
          inputMode: "send",
          commandId: "cmd-a",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t-sep",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Second attempt",
          delta: true,
          inputMode: "send",
          commandId: "cmd-b",
          deliveryState: "uncertain",
        },
      },
    ];
    const [sepTurn] = projectStreamTurns(unrelatedEvents, "root", { sessionId: "s1" });
    expect(sepTurn.userMessages).toHaveLength(2);
    expect(sepTurn.userMessages[0]).toMatchObject({
      text: "First attempt",
      deliveryState: "delivered",
      delivery: { outcome: "delivered", isProblem: false },
    });
    expect(sepTurn.userMessages[1]).toMatchObject({
      text: "Second attempt",
      deliveryState: "uncertain",
      delivery: { outcome: "uncertain", isProblem: true },
    });
  });

  it("merges compatible inline user deltas across an interleaved steer registration receipt without duplicating the message or uncertainty", () => {
    for (const receiptStreamId of ["root", ""] as const) {
      const events: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Steer clarification",
            inputMode: "steer",
            deliveryAttemptId: "att-steer-1",
            deliveryState: "dispatching",
          },
        },
        {
          seq: 2,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:02Z",
          payload: {
            kind: "message",
            role: "user",
            text: "part2",
            delta: true,
            inputMode: "send",
            deliveryState: "dispatching",
          },
        },
        {
          seq: 3,
          sessionId: "s1",
          streamId: receiptStreamId,
          turnId: "t1",
          createdAt: "2026-01-01T00:00:03Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-steer-1",
            deliveryEvidence: "registered",
          },
        },
        {
          seq: 4,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:04Z",
          payload: {
            kind: "message",
            role: "user",
            text: "part4",
            delta: true,
            inputMode: "send",
            deliveryState: "uncertain",
          },
        },
      ];

      const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
      expect(turns).toHaveLength(1);
      const turn = turns[0];
      expect(turn.userMessages).toHaveLength(2);
      expect(turn.segments.map((seg) => seg.id)).toEqual([
        "msg-2",
        "attempt-att-steer-1",
      ]);

      const inlineSeg = turn.segments[0];
      expect(inlineSeg.kind).toBe("user_message");
      if (inlineSeg.kind === "user_message") {
        expect(inlineSeg.message).toMatchObject({
          id: "msg-2",
          text: "part2part4",
          deliveryState: "uncertain",
          delivery: {
            inputMode: "send",
            receiptState: "uncertain",
            ownerUncertain: true,
            outcome: "uncertain",
            isProblem: true,
          },
        });
      }

      const steerSeg = turn.segments[1];
      expect(steerSeg.kind).toBe("user_message");
      if (steerSeg.kind === "user_message") {
        expect(steerSeg.message).toMatchObject({
          id: "attempt-att-steer-1",
          text: "Steer clarification",
          delivery: {
            inputMode: "steer",
            firstRegisteredSeq: 3,
            outcome: "registered",
            isProblem: false,
          },
        });
      }

      const uncertainMessages = turn.userMessages.filter(
        (msg) => msg.delivery?.outcome === "uncertain",
      );
      expect(uncertainMessages).toHaveLength(1);
    }
  });

  it("signals an honest conflict without guessing a turn, fabricating an owner receipt, or admitting a turn when a turnless attempt receives receipts with conflicting turnIds in either order", () => {
    for (const firstTurnFirst of [true, false]) {
      const receiptA: StreamEvent = {
        seq: firstTurnFirst ? 2 : 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-ambig",
          deliveryState: "delivered",
        },
      };
      const receiptB: StreamEvent = {
        seq: firstTurnFirst ? 3 : 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t2",
        createdAt: "2026-01-01T00:00:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-ambig",
          deliveryState: "delivered",
        },
      };
      const events: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "s1",
          streamId: "root",
          createdAt: "2026-01-01T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Turnless prompt",
            inputMode: "send",
            deliveryAttemptId: "att-ambig",
            deliveryState: "dispatching",
          },
        },
        receiptA,
        receiptB,
      ];

      const turns = projectStreamTurns(events, "root", { sessionId: "s1" });
      expect(turns).toHaveLength(1);
      expect(turns[0].turnId).toBeUndefined();
      const msg = turns[0].userMessages[0];
      expect(msg).toMatchObject({
        text: "Turnless prompt",
        deliveryState: "dispatching",
        delivery: {
          outcome: "dispatching",
          receiptState: "dispatching",
          ownerUncertain: false,
          hasConflict: true,
          isProblem: true,
          lateEvidence: [],
        },
      });
      expect(isDeliveryConfirmedForTurnStart(msg.delivery!)).toBe(false);
      expect(isTurnActiveInFeed(turns[0], true, "running")).toBe(false);

      const view = resolveUserMessageDeliveryView(msg, turns[0].status);
      expect(view).toMatchObject({
        showNotice: true,
        boxed: true,
        role: "alert",
        tone: "uncertain",
        bubbleVariant: "uncertain",
        headline: "Противоречивые сведения о доставке",
      });
      expect(view.details).toContain("Сведения о доставке противоречат друг другу.");
      expect(view.details).toContain("Проверьте историю чата перед повторной отправкой.");
      expect(view.details).toContain(NO_AUTO_RETRY_NOTE);
    }
  });

  it("projects not_sent + rejected, conflicts, unknown/foreign codes, and uncertain + evidence orders accurately", () => {
    type TurnPayload = Extract<StreamEvent["payload"], { kind: "turn" }>;
    const mk = (
      mode: "send" | "steer",
      tail: ReadonlyArray<{ streamId?: string; payload: TurnPayload }>,
    ): StreamEvent[] => [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Prompt",
          inputMode: mode,
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
        },
      },
      ...tail.map((item, idx): StreamEvent => ({
        seq: idx + 2,
        sessionId: "s1",
        streamId: item.streamId ?? "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: item.payload,
      })),
    ];

    const evOf = (deliveryEvidence: "written" | "acknowledged" | "registered" | "completed") => ({
      payload: { kind: "turn", status: "started", deliveryAttemptId: "att-1", deliveryEvidence } as TurnPayload,
    });
    const rejEv = (errorCode?: string) => ({
      payload: { kind: "turn", status: "failed", deliveryAttemptId: "att-1", deliveryEvidence: "rejected", errorCode } as TurnPayload,
    });
    const receiptEv = (deliveryState: "not_sent" | "uncertain", errorCode?: string) => ({
      streamId: "",
      payload: {
        kind: "turn",
        status: deliveryState === "not_sent" ? "failed" : "uncertain",
        deliveryAttemptId: "att-1",
        deliveryState,
        errorCode,
      } as TurnPayload,
    });

    for (const mode of ["send", "steer"] as const) {
      for (const withWritten of [false, true]) {
        for (const rejectedFirst of [false, true]) {
          const pair = rejectedFirst
            ? [rejEv("rpc_error_-32600"), receiptEv("not_sent")]
            : [receiptEv("not_sent"), rejEv("rpc_error_-32600")];
          const [turn] = projectStreamTurns(mk(mode, withWritten ? [evOf("written"), ...pair] : pair), "root", { sessionId: "s1" });
          const msg = turn.userMessages[0];
          expect(msg.delivery).toMatchObject({ outcome: "rejected", receiptState: "not_sent", ownerUncertain: false, hasConflict: false, isProblem: true });
          expect(isDeliveryConfirmedForTurnStart(msg.delivery!)).toBe(false);
          if (mode === "send") expect(isTurnActiveInFeed(turn, true, "running")).toBe(false);
          const view = resolveUserMessageDeliveryView(msg, turn.status);
          expect(view).toMatchObject({ boxed: true, role: "alert", tone: "danger", bubbleVariant: "danger", headline: "Исполнитель отклонил сообщение" });
          expect(view.details).toContain("Код отказа: rpc_error_-32600");
          expect(view.details).toContain(NO_AUTO_RETRY_NOTE);
          expect(view.details.join(" ")).not.toMatch(/противоречат|неопределённой|;/);
        }
      }
    }

    const assertCase = (
      mode: "send" | "steer",
      tail: ReadonlyArray<{ streamId?: string; payload: TurnPayload }>,
      expected: { outcome: string; conflict?: boolean; headline: string; need?: readonly string[]; ban?: readonly string[] },
    ) => {
      const [turn] = projectStreamTurns(mk(mode, tail), "root", { sessionId: "s1" });
      const msg = turn.userMessages[0];
      expect(msg.delivery).toMatchObject({ outcome: expected.outcome, hasConflict: expected.conflict ?? false, isProblem: true });
      expect(isDeliveryConfirmedForTurnStart(msg.delivery!)).toBe(false);
      const view = resolveUserMessageDeliveryView(msg, turn.status);
      expect(view.headline).toBe(expected.headline);
      expect(view.details).toContain(NO_AUTO_RETRY_NOTE);
      const fullText = [view.headline ?? "", ...view.details].join(" ");
      expect(fullText).not.toContain(";");
      for (const line of expected.need ?? []) expect(view.details).toContain(line);
      for (const line of expected.ban ?? []) expect(fullText).not.toContain(line);
    };

    assertCase("steer", [rejEv(), receiptEv("not_sent"), evOf("registered")], {
      outcome: "rejected",
      conflict: true,
      headline: "Исполнитель отклонил сообщение",
      need: ["При этом исполнитель принял сообщение в ход.", "Сведения о доставке противоречат друг другу."],
    });
    assertCase("send", [receiptEv("not_sent", "untrusted_payload_code")], {
      outcome: "not_sent",
      headline: "Сообщение не принято",
      ban: ["untrusted_payload_code"],
    });
    assertCase("send", [rejEv("pi_command_rejected"), receiptEv("uncertain", "rpc_error_-32600")], {
      outcome: "rejected",
      headline: "Исполнитель отклонил сообщение",
      need: ["Квитанция отправки была неопределённой."],
      ban: ["pi_command_rejected", "rpc_error_-32600"],
    });

    for (const evidenceFirst of [false, true]) {
      const order = <T, U>(ev: T, rec: U) => (evidenceFirst ? [ev, rec] : [rec, ev]);
      assertCase("send", order(rejEv("rpc_error_-32600"), receiptEv("uncertain", "arbitrary_code")), {
        outcome: "rejected",
        headline: "Исполнитель отклонил сообщение",
        need: ["Код отказа: rpc_error_-32600", "Квитанция отправки была неопределённой."],
        ban: ["arbitrary_code", "Неизвестно, дошло ли"],
      });
      for (const row of [
        { ev: "acknowledged" as const, mode: "send" as const, early: "Исполнитель подтвердил получение сообщения", late: "Позже исполнитель подтвердил получение сообщения", extra: ["Применение сообщения этим не доказано."] },
        { ev: "registered" as const, mode: "steer" as const, early: "Исполнитель принял сообщение в ход", late: "Позже исполнитель принял сообщение в ход", extra: [] },
        { ev: "completed" as const, mode: "send" as const, early: "Обработка сообщения завершилась", late: "Позже пришло подтверждение: сообщение обработано", extra: [] },
      ]) {
        assertCase(row.mode, order(evOf(row.ev), receiptEv("uncertain")), {
          outcome: "uncertain",
          headline: evidenceFirst ? row.early : row.late,
          need: ["Квитанция отправки была неопределённой.", ...row.extra],
          ban: evidenceFirst ? ["Позже", "Неизвестно, дошло ли"] : ["Неизвестно, дошло ли"],
        });
      }
    }
  });

  it("suppresses primary uncertain delivery notice when turn already has agent activity, while preserving steer, conflict, and no-output notices", () => {
    const mkEvents = (
      mode: "send" | "steer",
      errorCode: string,
      opts?: { ownerUncertain?: boolean; conflict?: boolean },
    ): StreamEvent[] => {
      const list: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Prompt",
            inputMode: mode,
            deliveryAttemptId: "att-1",
            deliveryState: "dispatching",
          },
        },
        {
          seq: 2,
          sessionId: "s1",
          streamId: "",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:02Z",
          payload: {
            kind: "turn",
            status: opts?.ownerUncertain ? "uncertain" : "started",
            deliveryAttemptId: "att-1",
            deliveryState: opts?.ownerUncertain ? "uncertain" : "delivered",
            ...(opts?.ownerUncertain ? { errorCode: "process_restarted" } : {}),
          },
        },
        {
          seq: 3,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:03Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-1",
            deliveryEvidence: "written",
          },
        },
        {
          seq: 4,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:04Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-1",
            deliveryEvidence: "uncertain",
            errorCode,
          },
        },
      ];
      if (opts?.conflict) {
        list.push({
          seq: 5,
          sessionId: "s1",
          streamId: "root",
          turnId: "t1",
          createdAt: "2026-01-01T00:00:05Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-1",
            deliveryEvidence: "completed",
          },
        });
      }
      return list;
    };

    const [cancelledTurn] = projectStreamTurns(mkEvents("send", "agy_prompt_cancelled"), "root", { sessionId: "s1" });
    const cancelledPrimary = cancelledTurn.userMessages[0];

    // Without agent activity in the turn, the warning stays visible with the safe interruption reason.
    const noActivityView = resolveUserMessageDeliveryView(cancelledPrimary, "interrupted", {
      turnHasAgentActivity: false,
    });
    expect(noActivityView.showNotice).toBe(true);
    expect(noActivityView.headline).toBe("Неизвестно, обработано ли сообщение");
    expect(noActivityView.details).toContain("Выполнение хода было прервано.");
    expect(noActivityView.details).toContain("Проверьте историю чата перед повторной отправкой.");
    expect(noActivityView.details.join(" ").toLowerCase()).not.toContain("журнал");

    // Once the turn has observed agent activity, primary uncertain notice is suppressed.
    const withActivityView = resolveUserMessageDeliveryView(cancelledPrimary, "interrupted", {
      turnHasAgentActivity: true,
    });
    expect(withActivityView.showNotice).toBe(false);
    expect(withActivityView.bubbleVariant).toBe("normal");

    // Owner-uncertain primary with agent activity is also suppressed when non-conflicting.
    const [ownerUncTurn] = projectStreamTurns(
      mkEvents("send", "transport_closed", { ownerUncertain: true }),
      "root",
      { sessionId: "s1" },
    );
    expect(
      resolveUserMessageDeliveryView(ownerUncTurn.userMessages[0], "interrupted", {
        turnHasAgentActivity: true,
      }).showNotice,
    ).toBe(false);
    expect(
      resolveUserMessageDeliveryView(ownerUncTurn.userMessages[0], "interrupted", {
        turnHasAgentActivity: false,
      }).details,
    ).toContain("Соединение с процессом исполнителя закрылось.");

    // Steer uncertain notice must NOT be suppressed by primary turn activity.
    const [steerTurn] = projectStreamTurns(mkEvents("steer", "agy_prompt_cancelled"), "root", { sessionId: "s1" });
    const steerView = resolveUserMessageDeliveryView(steerTurn.userMessages[0], "interrupted", {
      turnHasAgentActivity: true,
    });
    expect(steerView.showNotice).toBe(true);
    expect(steerView.details).toContain("Выполнение хода было прервано.");

    // Conflicting primary evidence must NOT be suppressed even with agent activity.
    const [conflictTurn] = projectStreamTurns(
      mkEvents("send", "agy_prompt_cancelled", { conflict: true }),
      "root",
      { sessionId: "s1" },
    );
    const conflictView = resolveUserMessageDeliveryView(conflictTurn.userMessages[0], "interrupted", {
      turnHasAgentActivity: true,
    });
    expect(conflictView.showNotice).toBe(true);
    expect(conflictView.details).toContain("Сведения о доставке противоречат друг другу.");
  });

  it("keeps streaming turns incremental across session, context, queue, and handoff events and short-circuits pure no-op appends", () => {
    const runningSession: Session = {
      id: "s1",
      title: "Live session",
      status: "running",
      harness: "codex",
      workspaceDir: "/tmp/ws",
      modelId: "gpt-5.4",
      permissionMode: "workspace-write",
      sandboxRestartRequired: false,
      queuePaused: false,
      hasUncertain: false,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:05Z",
    };

    const mkEv = (
      seq: number,
      streamId: string,
      payload: StreamEvent["payload"],
      overrides: Partial<StreamEvent> = {},
    ): StreamEvent => ({
      seq,
      sessionId: "s1",
      streamId,
      createdAt: `2026-01-01T00:00:${String(seq).padStart(2, "0")}Z`,
      payload,
      ...overrides,
    });

    // Initial history has completed turn 1 + running turn 2 containing root and streamless session events,
    // a turnless context event, and a handoff event.
    const initial: StreamEvent[] = [
      mkEv(1, "root", { kind: "message", role: "user", text: "Turn 1" }, { turnId: "t1" }),
      mkEv(2, "root", { kind: "turn", status: "started" }, { turnId: "t1" }),
      mkEv(3, "root", { kind: "message", role: "assistant", text: "Done 1" }, { turnId: "t1" }),
      mkEv(4, "root", { kind: "turn", status: "completed" }, { turnId: "t1" }),
      mkEv(5, "root", { kind: "message", role: "user", text: "Turn 2", deliveryAttemptId: "att-2", inputMode: "send" }, { turnId: "t2" }),
      mkEv(6, "root", { kind: "session", action: "updated", session: runningSession }),
      mkEv(7, "", { kind: "session", action: "updated", session: runningSession }),
      mkEv(8, "root", { kind: "turn", status: "started" }, { turnId: "t2" }),
      mkEv(9, "root", { kind: "context", contextUsed: 12000, contextLimit: 200000 }),
      mkEv(10, "root", { kind: "handoff", fromHarness: "codex", toHarness: "agy", strategy: "delta" }),
    ];

    let state = projectStreamTurnsIncremental(null, initial, "root", 1, { sessionId: "s1" });
    expect(state.lastTurnStartIdx).toBe(4);
    expect(state.turns).toEqual(projectStreamTurns(initial, "root", { sessionId: "s1" }));

    // Pure no-op appends (streamless/root session, turnless/matching context, queue, handoff)
    // must return the exact prev.turns reference without re-projecting.
    const afterNoops: StreamEvent[] = [
      ...initial,
      mkEv(11, "", { kind: "session", action: "updated", session: runningSession }),
      mkEv(12, "root", { kind: "session", action: "updated", session: runningSession }),
      mkEv(13, "root", { kind: "context", contextUsed: 14000, contextLimit: 200000 }),
      mkEv(14, "root", { kind: "context", contextUsed: 15000, contextLimit: 200000 }, { turnId: "t2" }),
      mkEv(15, "", { kind: "queue", action: "paused", queuePaused: true }),
      mkEv(16, "root", { kind: "handoff", fromHarness: "agy", toHarness: "codex", strategy: "full" }),
    ];
    const noopState = projectStreamTurnsIncremental(state, afterNoops, "root", 1, { sessionId: "s1" });
    expect(noopState.turns).toBe(state.turns);
    expect(noopState.turns).toEqual(projectStreamTurns(afterNoops, "root", { sessionId: "s1" }));
    state = noopState;

    // Mixed batch containing session/context no-ops + active assistant delta must stay on the
    // incremental tail fast path (preserving exact object identity of completed turn 1).
    const afterDelta: StreamEvent[] = [
      ...afterNoops,
      mkEv(17, "", { kind: "session", action: "updated", session: runningSession }),
      mkEv(18, "root", { kind: "message", role: "assistant", text: "Hello ", delta: true }, { turnId: "t2" }),
      mkEv(19, "root", { kind: "context", contextUsed: 16000, contextLimit: 200000 }),
    ];
    const deltaState = projectStreamTurnsIncremental(state, afterDelta, "root", 1, { sessionId: "s1" });
    expect(deltaState.turns[0]).toBe(state.turns[0]);
    expect(deltaState.turns[1]).not.toBe(state.turns[1]);
    expect(deltaState.turns).toEqual(projectStreamTurns(afterDelta, "root", { sessionId: "s1" }));
    state = deltaState;

    // Earlier-timestamp context event on an earlier turn must still fall back and update its eventMeta.
    const afterEarlierMeta: StreamEvent[] = [
      ...afterDelta,
      mkEv(
        20,
        "root",
        { kind: "context", contextUsed: 16500, contextLimit: 200000 },
        { turnId: "t1", createdAt: "2026-01-01T00:00:00.500Z" },
      ),
    ];
    const earlierMetaState = projectStreamTurnsIncremental(state, afterEarlierMeta, "root", 1, {
      sessionId: "s1",
    });
    expect(earlierMetaState.turns).toEqual(
      projectStreamTurns(afterEarlierMeta, "root", { sessionId: "s1" }),
    );
    expect(earlierMetaState.turns[0].eventMeta?.earliestEventAtMs).toBe(
      Date.parse("2026-01-01T00:00:00.500Z"),
    );

    // Pure no-op appends must also return prev.turns directly when prev.lastTurnStartIdx < 0
    // (e.g. empty turn list or turn without a turnId).
    const emptyBase = [mkEv(1, "", { kind: "session", action: "updated", session: runningSession })];
    const emptyState1 = projectStreamTurnsIncremental(null, emptyBase, "root", 1, { sessionId: "s1" });
    expect(emptyState1.lastTurnStartIdx).toBe(-1);
    const emptyNext = [
      ...emptyBase,
      mkEv(2, "root", { kind: "context", contextUsed: 100, contextLimit: 200000 }),
    ];
    const emptyState2 = projectStreamTurnsIncremental(emptyState1, emptyNext, "root", 1, {
      sessionId: "s1",
    });
    expect(emptyState2.turns).toBe(emptyState1.turns);
    expect(emptyState2.turns).toEqual([]);

    const turnlessBase = [mkEv(1, "root", { kind: "message", role: "user", text: "No turnId" })];
    const turnlessState1 = projectStreamTurnsIncremental(null, turnlessBase, "root", 1, {
      sessionId: "s1",
    });
    expect(turnlessState1.lastTurnStartIdx).toBe(-1);
    const turnlessNext = [
      ...turnlessBase,
      mkEv(2, "", { kind: "session", action: "updated", session: runningSession }),
    ];
    const turnlessState2 = projectStreamTurnsIncremental(turnlessState1, turnlessNext, "root", 1, {
      sessionId: "s1",
    });
    expect(turnlessState2.turns).toBe(turnlessState1.turns);
    expect(turnlessState2.turns).toEqual(
      projectStreamTurns(turnlessNext, "root", { sessionId: "s1" }),
    );
  });

  it("does not break inline user delta merging when a handoff event occurs in between", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "Hello ", delta: true },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:02Z",
        payload: { kind: "handoff", fromHarness: "codex", toHarness: "agy", strategy: "delta" },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "message", role: "user", text: "world", delta: true },
      },
    ];

    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.userMessages).toHaveLength(1);
    expect(turn.userMessages[0].text).toBe("Hello world");
  });

  it("treats empty sessionId option as unscoped in projectStreamTurnsIncremental matching projectStreamTurns", () => {
    const base: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:01Z",
        payload: { kind: "message", role: "user", text: "Hello" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:02Z",
        payload: { kind: "turn", status: "started" },
      },
    ];

    const state1 = projectStreamTurnsIncremental(null, base, "root", 1, { sessionId: "" });
    expect(state1.turns).toEqual(projectStreamTurns(base, "root", { sessionId: "" }));

    // Appending an assistant delta with { sessionId: "" } must project it (never drop as foreign).
    const withDelta: StreamEvent[] = [
      ...base,
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-01-01T00:00:03Z",
        payload: { kind: "message", role: "assistant", text: "World", delta: true },
      },
    ];
    const state2 = projectStreamTurnsIncremental(state1, withDelta, "root", 1, { sessionId: "" });
    expect(state2.turns).toEqual(projectStreamTurns(withDelta, "root", { sessionId: "" }));
    expect(state2.turns[0].assistantMessages[0]?.text).toBe("World");
  });
});

describe("formatToolSummary", () => {
  it("unwraps zsh -lc wrapper and strips leading export prefixes when a command follows", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "run_bash",
        summary: `/usr/bin/zsh -lc "export AGENT_TASK_ROOT='/foo'; ls -la && cat src/math.ts"`,
      }),
    ).toBe("ls -la && cat src/math.ts");
  });

  it("unwraps single-quoted /bin/bash -c commands", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "run_bash",
        summary: `/bin/bash -c 'git status'`,
      }),
    ).toBe("git status");
  });

  it("unescapes double quotes inside double-quoted shell wrappers", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "run_bash",
        summary: `/bin/sh -c "export A=\\"1;2\\" && echo \\"hello\\""`,
      }),
    ).toBe(`echo "hello"`);
  });

  it("leaves non-shell tools unchanged", () => {
    expect(
      formatToolSummary({
        category: "read",
        name: "read_file",
        summary: `/bin/bash -c 'not-a-bash-tool'`,
      }),
    ).toBe(`/bin/bash -c 'not-a-bash-tool'`);
  });

  it("keeps pure export-only commands readable instead of stripping to empty", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "run_bash",
        summary: `/usr/bin/zsh -lc "export FOO='bar'"`,
      }),
    ).toBe(`export FOO='bar'`);

    expect(
      formatToolSummary({
        category: "bash",
        name: "run_bash",
        summary: `/bin/bash -c "export A=1; export B=2"`,
      }),
    ).toBe("export A=1; export B=2");
  });

  it("unwraps real Codex multiline shell-wrapped export prefixes and mixed outer quotes", () => {
    const codexPayload =
      '/usr/bin/zsh -lc "export AGENT_TASK_ROOT=\'/srv/workspace/worktrees\'\nexport AGENT_KIT_REAL_GIT=\'/usr/bin/git\'\nexport AGENT_KIT_POLICY_RUNTIME=\'/usr/bin/node\'\nexport AGENT_KIT_POLICY=\'/srv/workspace/repos/agent-kit/extensions/task-workspace/shim/policy.mjs\'\nexport PATH=\'/srv/workspace/repos/agent-kit/extensions/task-workspace/shim\'\\":"\'$PATH"\nls -la && rg --files && cat src/math.ts\'';

    expect(
      formatToolSummary({
        category: "bash",
        name: "bash",
        summary: codexPayload,
      }),
    ).toBe("ls -la && rg --files && cat src/math.ts");
  });

  it("collapses multiline bash commands and preserves pure multiline export commands", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "bash",
        summary: `/usr/bin/zsh -lc "export FOO='bar'\ngit -C /repo\n  diff --stat"`,
      }),
    ).toBe("git -C /repo diff --stat");

    expect(
      formatToolSummary({
        category: "bash",
        name: "bash",
        summary: `/usr/bin/zsh -lc "export A='1'\nexport B='2'"`,
      }),
    ).toBe("export A='1' export B='2'");
  });

  it("falls back to tool name when summary is absent", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "run_bash",
      }),
    ).toBe("run_bash");
  });
});

describe("uuidv7", () => {
  it("produces RFC 9562 version-7 monotonically ordered UUIDs", () => {
    const ids = Array.from({ length: 20 }, () => uuidv7());
    const v7Pattern =
      /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
    for (const id of ids) {
      expect(id).toMatch(v7Pattern);
    }
    const sorted = [...ids].sort();
    expect(ids).toEqual(sorted);
    expect(new Set(ids).size).toBe(ids.length);
  });
});

describe("formatRussianStepCount", () => {
  it("pluralizes Russian step counts across 1, 2-4, 5-20, and compound numbers", () => {
    expect(formatRussianStepCount(0)).toBe("0 шагов");
    expect(formatRussianStepCount(1)).toBe("1 шаг");
    expect(formatRussianStepCount(2)).toBe("2 шага");
    expect(formatRussianStepCount(4)).toBe("4 шага");
    expect(formatRussianStepCount(5)).toBe("5 шагов");
    expect(formatRussianStepCount(11)).toBe("11 шагов");
    expect(formatRussianStepCount(12)).toBe("12 шагов");
    expect(formatRussianStepCount(14)).toBe("14 шагов");
    expect(formatRussianStepCount(21)).toBe("21 шаг");
    expect(formatRussianStepCount(22)).toBe("22 шага");
    expect(formatRussianStepCount(34)).toBe("34 шага");
    expect(formatRussianStepCount(111)).toBe("111 шагов");
    expect(formatRussianStepCount(121)).toBe("121 шаг");
  });
});

describe("firstRegisteredAt delivery timestamp", () => {
  it("records the earliest registered evidence timestamp for direct and turnless receipts", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:00.000Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Primary",
          inputMode: "send",
          deliveryAttemptId: "att-main",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:01:00.000Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer",
          inputMode: "steer",
          deliveryAttemptId: "att-steer",
          deliveryState: "delivered",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:02:30.000Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer",
          deliveryEvidence: "registered",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:04:00.000Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer",
          deliveryEvidence: "registered",
        },
      },
    ];
    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.userMessages[1].delivery?.firstRegisteredSeq).toBe(3);
    expect(turn.userMessages[1].delivery?.firstRegisteredAt).toBe("2026-12-08T10:02:30.000Z");

    // Turnless attempt message whose turnId arrives only on the registered receipt.
    const turnlessEvents: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        createdAt: "2026-12-08T10:00:00.000Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Turnless steer",
          inputMode: "steer",
          deliveryAttemptId: "att-turnless",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t2",
        createdAt: "2026-12-08T10:03:15.000Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-turnless",
          deliveryEvidence: "registered",
        },
      },
    ];
    const [turnlessTurn] = projectStreamTurns(turnlessEvents, "root", { sessionId: "s1" });
    expect(turnlessTurn.userMessages[0].delivery?.firstRegisteredSeq).toBe(2);
    expect(turnlessTurn.userMessages[0].delivery?.firstRegisteredAt).toBe("2026-12-08T10:03:15.000Z");
  });

  it("reuses unchanged earlier segments on incremental active-turn updates", () => {
    const baseEvents: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:00.000Z",
        payload: { kind: "turn", status: "started" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:01.000Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "bash",
          category: "bash",
          status: "completed",
          summary: "echo first",
        },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:02.000Z",
        payload: {
          kind: "message",
          role: "assistant",
          messageId: "m-1",
          text: "First update",
          delta: false,
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:03.000Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-2",
          name: "bash",
          category: "bash",
          status: "running",
          summary: "echo second",
        },
      },
    ];

    const state1 = projectStreamTurnsIncremental(null, baseEvents, "root", 1, {
      sessionId: "s1",
    });
    const nextEvents: StreamEvent[] = [
      ...baseEvents,
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:04.000Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-2",
          name: "bash",
          category: "bash",
          status: "completed",
          summary: "echo second",
          output: "done",
        },
      },
    ];
    const state2 = projectStreamTurnsIncremental(state1, nextEvents, "root", 1, {
      sessionId: "s1",
    });

    expect(state1.turns).toHaveLength(1);
    expect(state2.turns).toHaveLength(1);
    // Unchanged earlier action_group and assistant_message keep exact object identity.
    expect(state2.turns[0]!.segments[0]).toBe(state1.turns[0]!.segments[0]);
    expect(state2.turns[0]!.segments[1]).toBe(state1.turns[0]!.segments[1]);
    // Updated trailing action_group produces a fresh segment with updated tool status.
    expect(state2.turns[0]!.segments[2]).not.toBe(state1.turns[0]!.segments[2]);
  });

  it("closes an open streaming thinking block when a subsequent tool_call or assistant message arrives", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:00.000Z",
        payload: { kind: "turn", status: "started" },
      },
      {
        seq: 2,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:01.000Z",
        payload: { kind: "thinking", text: "Plan step 1", delta: true },
      },
      {
        seq: 3,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:02.000Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "bash",
          category: "bash",
          status: "completed",
          summary: "echo ok",
        },
      },
      {
        seq: 4,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:03.000Z",
        payload: {
          kind: "message",
          role: "assistant",
          messageId: "m-1",
          text: "Done step 1",
          delta: false,
        },
      },
      {
        seq: 5,
        sessionId: "s1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-08T10:00:04.000Z",
        payload: { kind: "thinking", text: "Still thinking...", delta: true },
      },
    ];
    const [turn] = projectStreamTurns(events, "root", { sessionId: "s1" });
    expect(turn.segments).toHaveLength(3);
    const firstGroup = turn.segments[0]!;
    expect(firstGroup.kind).toBe("action_group");
    if (firstGroup.kind === "action_group") {
      expect(firstGroup.hasRunningAction).toBe(false);
      expect(firstGroup.actions[0]).toMatchObject({ kind: "thinking", finished: true });
    }
    const lastGroup = turn.segments[2]!;
    expect(lastGroup.kind).toBe("action_group");
    if (lastGroup.kind === "action_group") {
      expect(lastGroup.hasRunningAction).toBe(true);
      expect(lastGroup.actions[0]).toMatchObject({ kind: "thinking", finished: false });
    }
  });
});
