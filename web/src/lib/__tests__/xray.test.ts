import { describe, expect, it } from "vitest";
import type { StreamEvent } from "../../gen/client.js";
import { uuidv7 } from "../uuidv7.js";
import { formatToolSummary, projectStreamTurns } from "../xray.js";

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
    expect(turn.actionSummary).toBe("3 actions · read, bash, subagent");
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

  it("filters out delivery attempts finalized as not_sent so cancelled attempts do not create duplicate turns", () => {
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

    const turns = projectStreamTurns(events, "root");
    expect(turns).toHaveLength(1);
    expect(turns[0].turnId).toBe("t-confirmed");
    expect(turns[0].userMessages).toHaveLength(1);
    expect(turns[0].userMessages[0].deliveryAttemptId).toBe("att-ok");
    expect(turns[0].userMessages[0].deliveryState).toBe("delivered");
    expect(turns[0].assistantMessages[0].text).toBe("Release deployed.");
  });

  it("drops only a not_sent steer attempt without hiding the confirmed turn or uncertain turns", () => {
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

    const turns = projectStreamTurns(events, "root");
    expect(turns).toHaveLength(2);
    expect(turns[0].turnId).toBe("t-active");
    expect(turns[0].userMessages.map((m) => m.text)).toEqual(["Start refactor"]);
    expect(turns[1].turnId).toBe("t-uncertain");
    expect(turns[1].status).toBeUndefined();
    expect(turns[1].deliveryState).toBe("uncertain");
    expect(turns[1].userMessages[0].deliveryState).toBe("uncertain");
  });

  it("projects exactly one confirmed turn for a queued not_sent -> retry -> delivered sequence", () => {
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

    const turns = projectStreamTurns(events, "root");
    expect(turns).toHaveLength(1);
    const turn = turns[0];
    expect(turn.turnId).toBe("t-2");
    expect(turn.status).toBe("completed");
    expect(turn.deliveryAttemptId).toBe("att-2");
    expect(turn.deliveryState).toBe("delivered");
    expect(turn.userMessages).toHaveLength(1);
    expect(turn.userMessages[0].text).toBe("queued B");
    expect(turn.userMessages[0].deliveryAttemptId).toBe("att-2");
    expect(turn.userMessages[0].deliveryState).toBe("delivered");
    expect(turn.assistantMessages).toHaveLength(1);
    expect(turn.assistantMessages[0].text).toBe("reply B");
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
      expect(group.actionSummary).toBe("1 action · bash");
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
      actionSummary: "1 action · bash",
    });
    expect(turn.segments[3]).toMatchObject({
      kind: "action_group",
      toolCallCount: 1,
      actionSummary: "1 action · edit",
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
