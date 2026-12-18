import { describe, expect, it } from "vitest";
import type { Session, Stream, StreamEvent } from "../../gen/client.js";
import { SessionStore } from "../../stores/session.svelte.js";
import { collectChildOutcomes, resolveChildRunSummary } from "../childVerdict.js";
import { SessionEventIndex } from "../sessionEventIndex.js";
import { projectRootStreamState } from "../steerTarget.js";
import { projectSessionUsage } from "../usageMetrics.js";
import {
  projectStreamPlan,
  projectStreamTurns,
  projectStreamTurnsIncremental,
} from "../xray.js";

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Test session",
    status: "running",
    harness: "agy",
    workspaceDir: "/tmp/ws",
    modelId: "gemini-2.5-pro",
    permissionMode: "on-request",
    sandboxRestartRequired: false,
    queuePaused: false,
    hasUncertain: false,
    createdAt: "2026-12-14T10:00:00Z",
    updatedAt: "2026-12-14T10:00:00Z",
    ...overrides,
  };
}

function makeStream(id: string, overrides: Partial<Stream> = {}): Stream {
  return {
    id,
    sessionId: "sess-1",
    role: id.endsWith(":root") ? "root" : "subagent",
    title: id,
    harness: "agy",
    status: "running",
    startedAt: "2026-12-14T10:00:00Z",
    ...overrides,
  };
}

function makeEvent(
  seq: number,
  streamId: string,
  payload: StreamEvent["payload"],
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId,
    createdAt: `2026-12-14T10:00:${String(seq % 60).padStart(2, "0")}Z`,
    payload,
    ...overrides,
  };
}

describe("SessionEventIndex", () => {
  it("projects every stream, usage, outcomes, and root state identically to full-history scans across edge cases", () => {
    const rootStream = makeStream("sess-1:root");
    const subA = makeStream("sess-1:sub-a", {
      title: "Researcher A",
      parentStreamId: "sess-1:root",
      parentToolCallId: "tc-synth-a",
    });
    const subB = makeStream("sess-1:sub-b", {
      title: "Researcher B",
      parentStreamId: "sess-1:root",
      status: "completed",
      finishedAt: "2026-12-14T10:01:00Z",
    });
    const streams = [rootStream, subA, subB];
    const session = makeSession({ status: "interrupted" });

    const allEvents: StreamEvent[] = [
      // Foreign session noise + duplicate seq noise tested via reset()
      makeEvent(
        1,
        "sess-1:root",
        {
          kind: "message",
          role: "user",
          text: "Start task",
          deliveryAttemptId: "att-1",
          inputMode: "send",
        },
        { turnId: "t-1" },
      ),
      // Streamless turn delivery receipt
      makeEvent(
        2,
        "",
        {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
          deliveryEvidence: "registered",
        },
        { turnId: "t-1" },
      ),
      makeEvent(
        3,
        "sess-1:root",
        { kind: "turn", status: "started" },
        { turnId: "t-1" },
      ),
      makeEvent(
        4,
        "sess-1:root",
        {
          kind: "plan",
          entries: [{ text: "Step 1", status: "in_progress", stepId: "s-1" }],
        },
        { turnId: "t-1" },
      ),
      // Synthetic child launch (no parent tool_call)
      makeEvent(5, "sess-1:sub-a", {
        kind: "stream",
        stream: subA,
      }),
      makeEvent(
        6,
        "sess-1:sub-a",
        { kind: "turn", status: "started" },
        { turnId: "sub-t-1" },
      ),
      makeEvent(
        7,
        "sess-1:sub-a",
        {
          kind: "tool_call",
          toolCallId: "sub-tc-1",
          name: "read_file",
          category: "read",
          status: "running",
          summary: "foo.ts",
        },
        { turnId: "sub-t-1" },
      ),
      makeEvent(
        8,
        "sess-1:root",
        {
          kind: "tool_call",
          toolCallId: "root-tc-sub-b",
          name: "invoke_subagent",
          category: "subagent",
          status: "completed",
          childStreamId: "sess-1:sub-b",
          childOutcomes: [
            {
              childStreamId: "sess-1:sub-b",
              status: "completed",
              message: "**PASS** Verified B",
            },
          ],
        },
        { turnId: "t-1" },
      ),
      makeEvent(
        9,
        "sess-1:sub-b",
        {
          kind: "message",
          role: "assistant",
          text: "**PASS** Verified B",
        },
        { turnId: "sub-b-t-1" },
      ),
      makeEvent(
        10,
        "sess-1:sub-b",
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 100,
            outputTokens: 50,
            costUsd: 0.01,
          },
        },
        { turnId: "sub-b-t-1" },
      ),
      makeEvent(
        11,
        "sess-1:root",
        {
          kind: "dialog",
          dialog: {
            requestId: "dlg-1",
            sessionId: "sess-1",
            streamId: "sess-1:root",
            kind: "question",
            state: "pending",
            schemaJson: {},
            payloadJson: { prompt: "Confirm?" },
            createdAt: "2026-12-14T10:00:11Z",
          },
        },
        { turnId: "t-1" },
      ),
      makeEvent(12, "", {
        kind: "session",
        action: "updated",
        session: makeSession({ status: "stopping", queuePaused: true }),
      }),
      makeEvent(13, "", {
        kind: "session",
        action: "updated",
        session: makeSession({ status: "interrupted", queuePaused: true }),
      }),
      makeEvent(
        14,
        "sess-1:root",
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 500,
            outputTokens: 200,
            contextUsed: 700,
            contextLimit: 10000,
            costUsd: 0.05,
          },
        },
        { turnId: "t-1" },
      ),
    ];

    const noisyEvents: StreamEvent[] = [
      ...allEvents,
      makeEvent(99, "sess-other:root", { kind: "turn", status: "started" }, { sessionId: "sess-other" }),
      allEvents[3], // duplicate seq
    ];

    // 1. Test full reset path
    const idxReset = new SessionEventIndex();
    idxReset.reset(noisyEvents, "sess-1");

    // 2. Test incremental append path (first 5 via reset, rest appended one by one)
    const idxIncr = new SessionEventIndex();
    idxIncr.reset(allEvents.slice(0, 5), "sess-1");
    for (const ev of allEvents.slice(5)) {
      idxIncr.append([ev]);
    }

    for (const index of [idxReset, idxIncr]) {
      // Root projection + turns + plan
      const fullRoot = projectRootStreamState(session, streams, noisyEvents, false);
      const indexedRoot = projectRootStreamState(
        session,
        streams,
        index.getStreamRelevantEvents("sess-1:root", true),
        false,
      );
      expect(indexedRoot.activeRootTurnId).toEqual(fullRoot.activeRootTurnId);
      expect(indexedRoot.confirmedStop).toEqual(fullRoot.confirmedStop);
      expect(indexedRoot.rootStreamId).toEqual(fullRoot.rootStreamId);

      const fullRootTurns = projectStreamTurns(noisyEvents, "sess-1:root", { sessionId: "sess-1" });
      const indexedRootTurns = projectStreamTurns(
        index.getStreamRelevantEvents("sess-1:root", true),
        "sess-1:root",
        { sessionId: "sess-1", prepared: indexedRoot.prepared },
      );
      expect(indexedRootTurns).toEqual(fullRootTurns);
      expect(indexedRootTurns[0]?.eventMeta?.hasOpenDialog).toBe(true);
      expect(indexedRootTurns[0]?.eventMeta?.completedEventAtMs).toBe(
        Date.parse("2026-12-14T10:00:14Z"),
      );

      const fullPlan = projectStreamPlan(noisyEvents, "sess-1:root", { sessionId: "sess-1" });
      const indexedPlan = projectStreamPlan(
        index.getStreamRelevantEvents("sess-1:root", true),
        "sess-1:root",
        { sessionId: "sess-1", prepared: indexedRoot.prepared },
      );
      expect(indexedPlan).toEqual(fullPlan);

      // Subagent summaries
      const fullOutcomes = collectChildOutcomes(noisyEvents, "sess-1");
      const indexedOutcomes = collectChildOutcomes(index.getChildOutcomeEvents(), "sess-1");
      expect(indexedOutcomes).toEqual(fullOutcomes);

      for (const sub of [subA, subB]) {
        const fullSummary = resolveChildRunSummary(sub, noisyEvents, streams, {
          sessionId: "sess-1",
          childOutcomes: fullOutcomes,
        });
        const indexedSummary = resolveChildRunSummary(
          sub,
          index.getStreamRelevantEvents(sub.id, false),
          streams,
          { sessionId: "sess-1", childOutcomes: indexedOutcomes },
        );
        expect(indexedSummary).toEqual(fullSummary);
      }

      // Usage projection
      const fullUsage = projectSessionUsage(noisyEvents, streams, "sess-1:root", {
        sessionId: "sess-1",
      });
      const indexedUsage = projectSessionUsage(
        index.getUsageTurnEvents(),
        streams,
        "sess-1:root",
        { sessionId: "sess-1" },
      );
      expect(indexedUsage).toEqual(fullUsage);

      // Dialog slice
      expect(index.getDialogEvents().map((e) => e.seq)).toEqual([11]);
    }
  });

  it("isolates subagent stream updates from root and sibling subagents in SessionStore", () => {
    const store = new SessionStore({ send: () => true });
    const subId = store.open("node-1", "sess-1");
    const rootStream = makeStream("sess-1:root");
    const subA = makeStream("sess-1:sub-a", { title: "Agent A", parentStreamId: "sess-1:root" });
    const subB = makeStream("sess-1:sub-b", { title: "Agent B", parentStreamId: "sess-1:root" });

    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 3,
      state: {
        session: makeSession(),
        streams: [rootStream, subA, subB],
        events: [
          makeEvent(1, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
          makeEvent(2, "sess-1:sub-a", { kind: "turn", status: "started" }, { turnId: "sa-1" }),
          makeEvent(3, "sess-1:sub-b", { kind: "turn", status: "started" }, { turnId: "sb-1" }),
        ],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const initialRootEvents = store.rootRelevantEvents;
    const initialUsageEvents = store.usageTurnEvents;
    const initialSummaryA = store.resolveChildSummary(subA, false);
    const initialSummaryB = store.resolveChildSummary(subB, false);

    // Emit a tool call ONLY on sub-a
    store.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeEvent(
          4,
          "sess-1:sub-a",
          {
            kind: "tool_call",
            toolCallId: "tc-a1",
            name: "read_file",
            category: "read",
            status: "running",
            summary: "index.ts",
          },
          { turnId: "sa-1" },
        ),
      ],
    });

    // Root stream and usage slices keep identical references (zero root recompute)
    expect(store.rootRelevantEvents).toBe(initialRootEvents);
    expect(store.usageTurnEvents).toBe(initialUsageEvents);

    // Unchanged sibling sub-b returns exact cached summary object (O(1) hit)
    expect(store.resolveChildSummary(subB, false)).toBe(initialSummaryB);

    // Modified sub-a gets a fresh summary reflecting the new tool call
    const nextSummaryA = store.resolveChildSummary(subA, false);
    expect(nextSummaryA).not.toBe(initialSummaryA);
    expect(nextSummaryA.activeActionLabel).toContain("index.ts");
  });

  it("projects tail turn incrementally while preserving exact object identity of completed turns", () => {
    const baseEvents: StreamEvent[] = [
      makeEvent(1, "sess-1:root", { kind: "message", role: "user", text: "Turn 1" }, { turnId: "t-1" }),
      makeEvent(2, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
      makeEvent(3, "sess-1:root", { kind: "message", role: "assistant", text: "Done 1" }, { turnId: "t-1" }),
      makeEvent(4, "sess-1:root", { kind: "turn", status: "completed" }, { turnId: "t-1" }),
      makeEvent(5, "sess-1:root", { kind: "message", role: "user", text: "Turn 2" }, { turnId: "t-2" }),
      makeEvent(6, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-2" }),
      makeEvent(
        7,
        "sess-1:root",
        {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "running",
          summary: "a.ts",
        },
        { turnId: "t-2" },
      ),
    ];

    const state1 = projectStreamTurnsIncremental(null, baseEvents, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(state1.turns).toEqual(
      projectStreamTurns(baseEvents, "sess-1:root", { sessionId: "sess-1" }),
    );
    expect(state1.lastTurnStartIdx).toBe(4);

    // Append active-turn tool update + assistant delta (tail fast path)
    const nextEvents: StreamEvent[] = [
      ...baseEvents,
      makeEvent(
        8,
        "sess-1:root",
        {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read_file",
          category: "read",
          status: "completed",
          summary: "a.ts",
        },
        { turnId: "t-2" },
      ),
      makeEvent(
        9,
        "sess-1:root",
        { kind: "message", role: "assistant", text: "Working...", delta: true },
        { turnId: "t-2" },
      ),
    ];
    const state2 = projectStreamTurnsIncremental(state1, nextEvents, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(state2.turns).toEqual(
      projectStreamTurns(nextEvents, "sess-1:root", { sessionId: "sess-1" }),
    );
    // Exact object identity preserved for completed turn 1
    expect(state2.turns[0]).toBe(state1.turns[0]);
    expect(state2.turns[1]).not.toBe(state1.turns[1]);

    // Fallback path when a new turn starts
    const turn3Events: StreamEvent[] = [
      ...nextEvents,
      makeEvent(10, "sess-1:root", { kind: "turn", status: "completed" }, { turnId: "t-2" }),
      makeEvent(11, "sess-1:root", { kind: "message", role: "user", text: "Turn 3" }, { turnId: "t-3" }),
    ];
    const state3 = projectStreamTurnsIncremental(state2, turn3Events, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(state3.turns).toEqual(
      projectStreamTurns(turn3Events, "sess-1:root", { sessionId: "sess-1" }),
    );
    expect(state3.turns).toHaveLength(3);
  });

  it("falls back cleanly from projectStreamTurnsIncremental on cross-turn dialog, earlier child stream, and shared delivery attempts", () => {
    // 1) Cross-turn dialog update + subsequent thinking event on turn 2
    const dialogBase: StreamEvent[] = [
      makeEvent(1, "sess-1:root", { kind: "message", role: "user", text: "Turn 1" }, { turnId: "t-1" }),
      makeEvent(2, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
      makeEvent(
        3,
        "sess-1:root",
        {
          kind: "dialog",
          dialog: {
            requestId: "req-cross",
            sessionId: "sess-1",
            streamId: "sess-1:root",
            kind: "question",
            state: "answering",
            schemaJson: {},
            payloadJson: { prompt: "Pick?" },
            createdAt: "2026-12-14T10:00:03Z",
          },
        },
        { turnId: "t-1" },
      ),
      makeEvent(4, "sess-1:root", { kind: "turn", status: "completed" }, { turnId: "t-1" }),
      makeEvent(5, "sess-1:root", { kind: "message", role: "user", text: "Turn 2" }, { turnId: "t-2" }),
      makeEvent(6, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-2" }),
    ];
    let state = projectStreamTurnsIncremental(null, dialogBase, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    const dialogUpdated: StreamEvent[] = [
      ...dialogBase,
      makeEvent(
        7,
        "sess-1:root",
        {
          kind: "dialog",
          dialog: {
            requestId: "req-cross",
            sessionId: "sess-1",
            streamId: "sess-1:root",
            kind: "question",
            state: "answered",
            schemaJson: {},
            payloadJson: { prompt: "Pick?" },
            createdAt: "2026-12-14T10:00:03Z",
          },
        },
        { turnId: "t-2" },
      ),
    ];
    state = projectStreamTurnsIncremental(state, dialogUpdated, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(state.turns).toEqual(
      projectStreamTurns(dialogUpdated, "sess-1:root", { sessionId: "sess-1" }),
    );
    // Subsequent non-dialog event on turn 2 must still match full projection (preserve firstSeq & no duplicate)
    const dialogFollowUp: StreamEvent[] = [
      ...dialogUpdated,
      makeEvent(
        8,
        "sess-1:root",
        { kind: "thinking", text: "Continuing...", delta: false, finished: true },
        { turnId: "t-2" },
      ),
    ];
    state = projectStreamTurnsIncremental(state, dialogFollowUp, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(state.turns).toEqual(
      projectStreamTurns(dialogFollowUp, "sess-1:root", { sessionId: "sess-1" }),
    );

    // 2) Earlier child stream event linked by a delayed tool_call in turn 2
    const delayedChild = makeStream("sess-1:sub-delayed", {
      title: "Delayed child",
      parentStreamId: "sess-1:root",
      parentToolCallId: "tc-delayed",
    });
    const childBase: StreamEvent[] = [
      makeEvent(1, "sess-1:root", { kind: "message", role: "user", text: "Turn 1" }, { turnId: "t-1" }),
      makeEvent(2, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
      makeEvent(3, "sess-1:sub-delayed", { kind: "stream", stream: delayedChild }),
      makeEvent(4, "sess-1:root", { kind: "turn", status: "completed" }, { turnId: "t-1" }),
      makeEvent(5, "sess-1:root", { kind: "message", role: "user", text: "Turn 2" }, { turnId: "t-2" }),
      makeEvent(6, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-2" }),
    ];
    let childState = projectStreamTurnsIncremental(null, childBase, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    // Unrelated tool_call in turn 2 must still stay on the incremental tail fast path
    const childUnrelated: StreamEvent[] = [
      ...childBase,
      makeEvent(
        7,
        "sess-1:root",
        {
          kind: "tool_call",
          toolCallId: "tc-unrelated",
          name: "read_file",
          category: "read",
          status: "completed",
        },
        { turnId: "t-2" },
      ),
    ];
    const afterUnrelated = projectStreamTurnsIncremental(
      childState,
      childUnrelated,
      "sess-1:root",
      1,
      { sessionId: "sess-1" },
    );
    expect(afterUnrelated.turns[0]).toBe(childState.turns[0]);
    expect(afterUnrelated.turns).toEqual(
      projectStreamTurns(childUnrelated, "sess-1:root", { sessionId: "sess-1" }),
    );
    childState = afterUnrelated;

    // Delayed tool_call linking the earlier child stream must fall back to full projection
    const childLinked: StreamEvent[] = [
      ...childUnrelated,
      makeEvent(
        8,
        "sess-1:root",
        {
          kind: "tool_call",
          toolCallId: "tc-delayed",
          name: "invoke_subagent",
          category: "subagent",
          status: "completed",
        },
        { turnId: "t-2" },
      ),
    ];
    childState = projectStreamTurnsIncremental(childState, childLinked, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(childState.turns).toEqual(
      projectStreamTurns(childLinked, "sess-1:root", { sessionId: "sess-1" }),
    );

    // 3) Duplicate deliveryAttemptId across turns + cross-stream ambiguous streamless receipt + multi-attempt steer
    const deliveryBase: StreamEvent[] = [
      makeEvent(
        1,
        "sess-1:root",
        { kind: "message", role: "user", text: "Turn 1", deliveryAttemptId: "dup-att", inputMode: "send" },
        { turnId: "t-1" },
      ),
      makeEvent(2, "sess-1:root", { kind: "turn", status: "completed" }, { turnId: "t-1" }),
      makeEvent(
        3,
        "sess-1:other",
        { kind: "message", role: "user", text: "Other", deliveryAttemptId: "ambig-att", inputMode: "send" },
        { turnId: "other-t-1" },
      ),
      makeEvent(
        4,
        "sess-1:root",
        { kind: "message", role: "user", text: "Turn 2", deliveryAttemptId: "dup-att", inputMode: "send" },
        { turnId: "t-2" },
      ),
      makeEvent(
        5,
        "sess-1:root",
        { kind: "message", role: "user", text: "Steer 2", deliveryAttemptId: "ambig-att", inputMode: "steer" },
      ),
      makeEvent(
        6,
        "",
        {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "ambig-att",
          deliveryState: "delivered",
          deliveryEvidence: "registered",
        },
        { turnId: "t-2" },
      ),
      makeEvent(7, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-2" }),
    ];
    let delState = projectStreamTurnsIncremental(null, deliveryBase, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    const deliveryNext: StreamEvent[] = [
      ...deliveryBase,
      makeEvent(8, "sess-1:root", { kind: "message", role: "assistant", text: "Ok" }, { turnId: "t-2" }),
    ];
    delState = projectStreamTurnsIncremental(delState, deliveryNext, "sess-1:root", 1, {
      sessionId: "sess-1",
    });
    expect(delState.turns).toEqual(
      projectStreamTurns(deliveryNext, "sess-1:root", { sessionId: "sess-1" }),
    );
  });

  it("includes streamless queue events in session events and root-relevant slices", () => {
    const idx = new SessionEventIndex();
    idx.reset(
      [
        makeEvent(1, "", {
          kind: "queue",
          action: "paused",
          queuePaused: true,
        }),
      ],
      "sess-1",
    );
    expect(idx.getSessionEvents().map((e) => e.seq)).toEqual([1]);
    expect(idx.getStreamRelevantEvents("sess-1:root", true).map((e) => e.seq)).toEqual([1]);
  });

  it("indexes mid-turn context and compaction events into usage events and bumps usageVersion", () => {
    const idx = new SessionEventIndex();
    idx.reset(
      [makeEvent(1, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" })],
      "sess-1",
    );
    const v0 = idx.getUsageVersion();
    idx.append([
      makeEvent(
        2,
        "sess-1:root",
        { kind: "context", contextUsed: 120_000, contextLimit: 200_000 },
        { turnId: "t-1" },
      ),
    ]);
    const v1 = idx.getUsageVersion();
    expect(v1).toBeGreaterThan(v0);

    idx.append([
      makeEvent(
        3,
        "sess-1:root",
        { kind: "compaction", phase: "completed", tokensBefore: 120_000, tokensAfter: 30_000 },
        { turnId: "t-1" },
      ),
    ]);
    expect(idx.getUsageVersion()).toBeGreaterThan(v1);
    expect(idx.getUsageTurnEvents().map((e) => e.seq)).toEqual([1, 2, 3]);
  });

  it("indexes handoff events independently and exposes a stable SessionStore.handoffEvents slice", () => {
    const idx = new SessionEventIndex();
    idx.reset(
      [
        makeEvent(1, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
        makeEvent(2, "sess-1:root", {
          kind: "handoff",
          fromHarness: "codex",
          toHarness: "agy",
          strategy: "full",
        }),
      ],
      "sess-1",
    );
    expect(idx.getHandoffEvents().map((e) => e.seq)).toEqual([2]);
    expect(idx.getUsageTurnEvents().map((e) => e.seq)).toEqual([1, 2]);
    const hv0 = idx.getHandoffVersion();

    const nonHandoff = idx.append([
      makeEvent(3, "sess-1:root", { kind: "message", role: "assistant", text: "hi", delta: true }, { turnId: "t-1" }),
    ]);
    expect(nonHandoff.handoffTouched).toBe(false);
    expect(idx.getHandoffVersion()).toBe(hv0);

    const withHandoff = idx.append([
      makeEvent(4, "sess-1:root", {
        kind: "handoff",
        fromHarness: "agy",
        toHarness: "codex",
        strategy: "delta",
      }),
    ]);
    expect(withHandoff.handoffTouched).toBe(true);
    expect(withHandoff.usageTouched).toBe(true);
    expect(idx.getHandoffVersion()).toBeGreaterThan(hv0);
    expect(idx.getHandoffEvents().map((e) => e.seq)).toEqual([2, 4]);

    // Verify SessionStore exposes handoffEvents and preserves reference across non-handoff appends.
    const store = new SessionStore({ send: () => true });
    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 2,
      state: {
        session: makeSession(),
        streams: [makeStream("sess-1:root")],
        events: [
          makeEvent(1, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
          makeEvent(2, "sess-1:root", {
            kind: "handoff",
            fromHarness: "codex",
            toHarness: "agy",
            strategy: "full",
          }),
        ],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    const initialHandoffs = store.handoffEvents;
    expect(initialHandoffs.map((e) => e.seq)).toEqual([2]);

    store.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeEvent(3, "sess-1:root", { kind: "message", role: "assistant", text: "ok", delta: true }, { turnId: "t-1" }),
      ],
    });
    expect(store.handoffEvents).toBe(initialHandoffs);

    store.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        makeEvent(4, "sess-1:root", {
          kind: "handoff",
          fromHarness: "agy",
          toHarness: "codex",
          strategy: "delta",
        }),
      ],
    });
    expect(store.handoffEvents).not.toBe(initialHandoffs);
    expect(store.handoffEvents.map((e) => e.seq)).toEqual([2, 4]);
  });

  it("matches full reset incrementally across monotonic tail appends, duplicate seq overlaps, and non-monotonic visibility transitions", () => {
    const subA = makeStream("sess-1:sub-a", {
      parentStreamId: "sess-1:root",
      parentToolCallId: "tc-sub-a",
    });

    const timeline: StreamEvent[] = [
      // Initial root event without delivery attempts yet
      makeEvent(1, "sess-1:root", { kind: "turn", status: "started" }, { turnId: "t-1" }),
      // Sibling delivery attempt populates globalDeliveryEvents BEFORE root uses global deliveries
      makeEvent(
        2,
        "sess-1:sub-b",
        { kind: "message", role: "user", text: "Sub B prompt", deliveryAttemptId: "att-b", inputMode: "send" },
        { turnId: "sb-1" },
      ),
      makeEvent(3, "sess-1:root", { kind: "message", role: "assistant", text: "A", delta: true }, { turnId: "t-1" }),
      // First delivery attempt on root flips needsGlobalDelivery false -> true while global[0].seq (2) <= cached.lastSeq (3)
      // AND appears in both own and globalDeliveryEvents (same seq 4) -> forces fallback merge + dedup.
      makeEvent(
        4,
        "sess-1:root",
        { kind: "message", role: "user", text: "Root prompt", deliveryAttemptId: "att-root", inputMode: "send" },
        { turnId: "t-2" },
      ),
      // Streamless turn receipt (globalDeliveryEvents only)
      makeEvent(
        5,
        "",
        { kind: "turn", status: "started", deliveryAttemptId: "att-root", deliveryState: "delivered" },
        { turnId: "t-2" },
      ),
      // Root-scoped session event appears in both own and sessionEvents (same seq 6)
      makeEvent(6, "sess-1:root", { kind: "session", action: "updated", session: makeSession() }),
      // Streamless session event (sessionEvents only)
      makeEvent(7, "", { kind: "session", action: "updated", session: makeSession() }),
      // Child launch event (childStreamEventsByParent only)
      makeEvent(8, "sess-1:sub-a", { kind: "stream", stream: subA }),
      // Child own event
      makeEvent(9, "sess-1:sub-a", { kind: "turn", status: "started" }, { turnId: "sa-1" }),
      // Root assistant delta (own only)
      makeEvent(10, "sess-1:root", { kind: "message", role: "assistant", text: "B", delta: true }, { turnId: "t-2" }),
      // Multi-event batch mixing own + session + global receipt
      makeEvent(11, "sess-1:root", { kind: "message", role: "assistant", text: "C", delta: true }, { turnId: "t-2" }),
      makeEvent(12, "", { kind: "queue", action: "paused", queuePaused: true }),
      makeEvent(13, "sess-1:root", { kind: "session", action: "updated", session: makeSession() }),
    ];

    const idxIncr = new SessionEventIndex();
    idxIncr.reset(timeline.slice(0, 1), "sess-1");

    const seen: StreamEvent[] = [timeline[0]];
    const assertParity = () => {
      const idxFull = new SessionEventIndex();
      idxFull.reset(seen, "sess-1");
      for (const streamId of ["sess-1:root", "sess-1:sub-a", "sess-1:sub-b"]) {
        for (const includeSession of [false, true]) {
          expect(idxIncr.getStreamRelevantEvents(streamId, includeSession)).toEqual(
            idxFull.getStreamRelevantEvents(streamId, includeSession),
          );
        }
      }
    };

    assertParity();

    // Prime snapshots and verify earlier snapshots are never mutated by subsequent appends.
    const rootSnapshots: Array<{ len: number; ref: readonly StreamEvent[] }> = [];
    for (let i = 1; i < 10; i += 1) {
      const beforeRef = idxIncr.getStreamRelevantEvents("sess-1:root", true);
      rootSnapshots.push({ len: beforeRef.length, ref: beforeRef });
      idxIncr.append([timeline[i]]);
      seen.push(timeline[i]);
      assertParity();
    }

    // Append batch + out-of-order/duplicate seq noise (ignored by append)
    idxIncr.append([timeline[10], timeline[11], timeline[12], timeline[5], timeline[1]]);
    seen.push(timeline[10], timeline[11], timeline[12]);
    assertParity();

    // Every previously captured snapshot must remain immutable at its original length.
    for (const snap of rootSnapshots) {
      expect(snap.ref).toHaveLength(snap.len);
    }

    // Also verify reset() starting from session-only events (empty own list) doesn't alias internal sessionEvents.
    const sessionOnly = new SessionEventIndex();
    sessionOnly.reset([timeline[6]], "sess-1");
    const beforeOwn = sessionOnly.getStreamRelevantEvents("sess-1:root", true);
    expect(beforeOwn.map((e) => e.seq)).toEqual([7]);
    sessionOnly.append([timeline[9], timeline[12]]);
    expect(beforeOwn.map((e) => e.seq)).toEqual([7]);
    expect(sessionOnly.getStreamRelevantEvents("sess-1:root", true).map((e) => e.seq)).toEqual([
      7, 10, 13,
    ]);
  });
});
