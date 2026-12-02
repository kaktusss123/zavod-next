import { describe, expect, it } from "vitest";
import type { StreamEvent } from "../../gen/client.js";
import { uuidv7 } from "../uuidv7.js";
import { projectStreamTurns } from "../xray.js";

describe("projectStreamTurns (Inline X-Ray)", () => {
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
