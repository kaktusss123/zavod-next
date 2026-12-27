import { describe, expect, it, vi } from "vitest";
import type { Session, SessionSummary, Stream, StreamEvent } from "../../gen/client.js";
import type { ZavodApi } from "../api.js";
import { ActiveSeriesLabelTracker, toolBarHeightPx } from "../activeToolSeries.js";
import {
  collectChildOutcomes,
  extractVerdictFromText,
  hasAncestorCycle,
  resolveChildRunSummary,
  resolveUnavailableChildSummary,
} from "../childVerdict.js";
import { ClipboardCopyController } from "../clipboardCopy.svelte.js";
import {
  computeConfirmedElapsedMs,
  computeServerClockOffsetMs,
  formatElapsedClock,
} from "../serverClock.js";
import { computeActivityBars } from "../sessionList.js";
import { projectRootStreamState } from "../steerTarget.js";
import {
  computeContextOccupancy,
  formatCostUsd,
  projectSessionUsage,
} from "../usageMetrics.js";
import {
  formatToolSummary,
  projectStreamPlan,
  projectStreamTurns,
} from "../xray.js";
import { QueuePromoteStore } from "../../stores/queuePromote.svelte.js";

function ev(
  seq: number,
  payload: StreamEvent["payload"],
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "sess-1:root",
    turnId: "turn-1",
    createdAt: "2026-12-08T10:00:00.000Z",
    payload,
    ...overrides,
  };
}

function makeStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "sess-1:root",
    sessionId: "sess-1",
    role: "root",
    title: "root",
    harness: "codex",
    status: "running",
    startedAt: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-1",
    title: "Session 1",
    harness: "codex",
    status: "idle",
    queuedCount: 0,
    queuePaused: false,
    pendingDialogsCount: 0,
    hasUncertain: false,
    createdAt: "2026-12-08T10:00:00.000Z",
    updatedAt: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

describe("Structured plan projection", () => {
  it("applies full replacement semantics, counts completed+cancelled as closed, and clears on empty entries", () => {
    const events: StreamEvent[] = [
      ev(1, {
        kind: "plan",
        explanation: "Initial plan",
        entries: [
          { text: "~~Not cancelled by markdown~~", status: "pending", stepId: "s1" },
          { text: "Run tests", status: "in_progress", stepId: "s2", toolCallId: "tc-1" },
          { text: "Old step", status: "cancelled", stepId: "s3" },
        ],
      }),
    ];

    const first = projectStreamPlan(events, "sess-1:root", { sessionId: "sess-1" });
    expect(first).not.toBeNull();
    expect(first!.totalCount).toBe(3);
    expect(first!.completedCount).toBe(0);
    expect(first!.cancelledCount).toBe(1);
    expect(first!.closedCount).toBe(1);
    // Strikethrough text does NOT alter status from pending.
    expect(first!.entries[0].status).toBe("pending");
    expect(first!.inProgressEntry?.stepId).toBe("s2");
    expect(first!.isFromPreviousTurn).toBe(false);

    // Replacement on same turn updates counts.
    const replaced = projectStreamPlan(
      [
        ...events,
        ev(2, {
          kind: "plan",
          entries: [
            { text: "Step A", status: "completed", stepId: "s1" },
            { text: "Step B", status: "cancelled", stepId: "s2" },
          ],
        }),
      ],
      "sess-1:root",
      { sessionId: "sess-1" },
    );
    expect(replaced!.totalCount).toBe(2);
    expect(replaced!.closedCount).toBe(2);
    expect(replaced!.inProgressEntry).toBeNull();

    // Moving to a new turn marks old plan clearly.
    const nextTurn = projectStreamPlan(
      [
        ...events,
        ev(3, { kind: "turn", status: "started" }, { turnId: "turn-2" }),
      ],
      "sess-1:root",
      { sessionId: "sess-1" },
    );
    expect(nextTurn!.isFromPreviousTurn).toBe(true);

    // Explicit empty plan clears completely.
    const cleared = projectStreamPlan(
      [...events, ev(4, { kind: "plan", entries: [] })],
      "sess-1:root",
      { sessionId: "sess-1" },
    );
    expect(cleared).toBeNull();
  });
});

describe("messageId/phase merging and tool summary secret redaction", () => {
  it("merges assistant chunks by messageId even across interleaved tool_call events without duplication", () => {
    const events: StreamEvent[] = [
      ev(1, { kind: "message", role: "assistant", text: "Hello ", messageId: "m1", phase: "final_answer", delta: true }),
      ev(2, { kind: "tool_call", toolCallId: "tc-1", name: "read", status: "completed" }),
      ev(3, { kind: "message", role: "assistant", text: "world", messageId: "m1", phase: "final_answer", delta: true }),
      ev(4, { kind: "message", role: "assistant", text: "Hello world!", messageId: "m1", phase: "final_answer", delta: false }),
    ];

    const turns = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    expect(turns).toHaveLength(1);
    expect(turns[0].assistantMessages).toHaveLength(1);
    expect(turns[0].assistantMessages[0].text).toBe("Hello world!");
    expect(turns[0].assistantMessages[0].streaming).toBe(false);
    expect(turns[0].assistantMessages[0].phase).toBe("final_answer");
  });

  it("redacts tokens, env secrets, URL credentials, Authorization headers, and CLI secret flags in summaries", () => {
    expect(
      formatToolSummary({
        category: "bash",
        name: "bash",
        summary: "API_TOKEN=supersecret123 curl -H 'Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123def456' https://user:pass123@example.com/api?token=xyz999",
      }),
    ).toBe(
      "API_TOKEN=[REDACTED] curl -H 'Authorization: Bearer [REDACTED]' https://[REDACTED]@example.com/api?token=[REDACTED]",
    );

    expect(
      formatToolSummary({
        category: "web",
        name: "fetch",
        summary: "GET https://api.example.com?api_key=sk-1234567890abcdef123456 --password mysecret",
      }),
    ).toBe("GET https://api.example.com?api_key=[REDACTED] --password [REDACTED]");
  });
});

describe("Child verdict matrix, multi-turn child, missing target, and cycle guard", () => {
  it("matches exact case-sensitive PASS/FAIL prefix regex before formatting and rejects non-matching forms", () => {
    expect(extractVerdictFromText("**FAIL — нет теста**\nDetails")).toEqual({
      verdict: "FAIL",
      detail: "нет теста",
      remainder: "Details",
    });
    expect(extractVerdictFromText("  ** PASS **\nAll green")).toEqual({
      verdict: "PASS",
      detail: "",
      remainder: "All green",
    });
    expect(extractVerdictFromText("**PASS** — Все 12 сценариев прошли")).toEqual({
      verdict: "PASS",
      detail: "",
      remainder: "Все 12 сценариев прошли",
    });
    expect(extractVerdictFromText("PASS")).toBeNull();
    expect(extractVerdictFromText("**pass**")).toBeNull();
    expect(extractVerdictFromText("**PASSING**")).toBeNull();
    expect(extractVerdictFromText("Summary: **PASS**")).toBeNull();
  });

  it("enforces adverse/observed precedence over PASS text and preserves full report", () => {
    const child = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "failed",
    });
    const events: StreamEvent[] = [
      ev(1, { kind: "message", role: "assistant", text: "**PASS** looks good", phase: "final_answer" }, { streamId: child.id, turnId: "ct-1" }),
      ev(2, { kind: "turn", status: "failed", errorMessage: "process crashed" }, { streamId: child.id, turnId: "ct-1" }),
    ];

    const summary = resolveChildRunSummary(child, events, [makeStream(), child], { sessionId: "sess-1" });
    expect(summary.latestOutcome.state).toBe("failed");
    expect(summary.latestOutcome.verdict).toBeNull();
    expect(summary.latestOutcome.fullReport).toBe("**PASS** looks good");

    // Partial owner reason overrides **FAIL** text.
    const partialChild = makeStream({ id: "sess-1:sub-2", role: "subagent", status: "completed" });
    const partialEvents: StreamEvent[] = [
      ev(10, {
        kind: "tool_call",
        toolCallId: "tc-sub",
        name: "subagent",
        status: "completed",
        childStreamId: partialChild.id,
        childOutcomes: [{ childStreamId: partialChild.id, status: "completed", reason: "partial", message: "**FAIL** incomplete" }],
      }),
    ];
    const partial = resolveChildRunSummary(partialChild, partialEvents, [makeStream(), partialChild], { sessionId: "sess-1" });
    expect(partial.latestOutcome.state).toBe("partial");
    expect(partial.latestOutcome.verdict).toBeNull();
    expect(partial.latestOutcome.fullReport).toBe("**FAIL** incomplete");

    // Heuristic observed confidence without confirmed owner completion cannot assert PASS.
    const observedChild = makeStream({ id: "sess-1:sub-3", role: "subagent", status: "completed" });
    const observedEvents: StreamEvent[] = [
      ev(1, { kind: "message", role: "assistant", text: "**PASS** heuristic" }, { streamId: observedChild.id, turnId: "ct-obs" }),
      ev(2, { kind: "turn", status: "completed", outcomeConfidence: "observed" }, { streamId: observedChild.id, turnId: "ct-obs" }),
    ];
    const observed = resolveChildRunSummary(observedChild, observedEvents, [makeStream(), observedChild], { sessionId: "sess-1" });
    expect(observed.latestOutcome.state).toBe("observed");
    expect(observed.latestOutcome.verdict).toBeNull();
  });

  it("preserves separate outcomes for multiple turns of the same child stream and resolves unavailable targets honestly", () => {
    const child = makeStream({
      id: "sess-1:sub-multi",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "completed",
    });
    const events: StreamEvent[] = [
      ev(1, { kind: "turn", status: "started" }, { streamId: child.id, turnId: "ct-1" }),
      ev(2, { kind: "message", role: "assistant", text: "**FAIL — missing check**", phase: "final_answer" }, { streamId: child.id, turnId: "ct-1" }),
      ev(3, { kind: "turn", status: "completed", outcomeConfidence: "confirmed" }, { streamId: child.id, turnId: "ct-1" }),
      ev(4, { kind: "turn", status: "started" }, { streamId: child.id, turnId: "ct-2" }),
      ev(5, { kind: "message", role: "assistant", text: "**PASS — fixed**", phase: "final_answer" }, { streamId: child.id, turnId: "ct-2" }),
      ev(6, { kind: "turn", status: "completed", outcomeConfidence: "confirmed" }, { streamId: child.id, turnId: "ct-2" }),
    ];

    const summary = resolveChildRunSummary(child, events, [makeStream(), child], { sessionId: "sess-1" });
    expect(summary.turnOutcomes).toHaveLength(2);
    expect(summary.turnOutcomes[0].verdict).toBe("FAIL");
    expect(summary.turnOutcomes[1].verdict).toBe("PASS");
    expect(summary.latestOutcome.verdict).toBe("PASS");

    // Missing requested target preserves known owner ChildOutcome without falling back.
    const missingEvents: StreamEvent[] = [
      ev(20, {
        kind: "tool_call",
        toolCallId: "tc-missing",
        name: "subagent",
        status: "completed",
        childOutcomes: [
          {
            childStreamId: "sess-1:ghost",
            status: "completed",
            message: "**FAIL — missing migration**\nFull report text",
          },
        ],
      }),
    ];
    const outcomes = collectChildOutcomes(missingEvents, "sess-1");
    const unavailable = resolveUnavailableChildSummary("sess-1:ghost", missingEvents, "sess-1", outcomes);
    expect(unavailable.requestedStreamId).toBe("sess-1:ghost");
    expect(unavailable.verdict).toBe("FAIL");
    expect(unavailable.verdictDetail).toBe("missing migration");
    expect(unavailable.fullReport).toContain("Full report text");

    expect(hasAncestorCycle(new Set(["sess-1:root", "sess-1:sub-a"]), "sess-1:sub-a")).toBe(true);
    expect(hasAncestorCycle(new Set(["sess-1:root"]), "sess-1:sub-b")).toBe(false);
  });

  it("never lets a stale turn-1 parent PASS override a newer turn-2 FAIL when no turn-2 parent outcome exists", () => {
    const child = makeStream({
      id: "sess-1:sub-regression",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "completed",
    });
    const events: StreamEvent[] = [
      ev(1, { kind: "turn", status: "started" }, { streamId: child.id, turnId: "ct-1" }),
      ev(2, { kind: "message", role: "assistant", text: "**PASS — first check ok**", phase: "final_answer" }, { streamId: child.id, turnId: "ct-1" }),
      ev(3, { kind: "turn", status: "completed", outcomeConfidence: "confirmed" }, { streamId: child.id, turnId: "ct-1" }),
      // Parent tool call reports turn-1 PASS after turn 1 finishes.
      ev(4, {
        kind: "tool_call",
        toolCallId: "tc-parent-1",
        name: "subagent",
        status: "completed",
        childStreamId: child.id,
        childOutcomes: [
          {
            childStreamId: child.id,
            status: "completed",
            message: "**PASS — first check ok**",
          },
        ],
      }),
      // Later turn 2 runs on the same child stream and finishes with FAIL (no parent outcome for turn 2 yet).
      ev(10, { kind: "turn", status: "started" }, { streamId: child.id, turnId: "ct-2" }),
      ev(11, { kind: "message", role: "assistant", text: "**FAIL — regression found**", phase: "final_answer" }, { streamId: child.id, turnId: "ct-2" }),
      ev(12, { kind: "turn", status: "completed", outcomeConfidence: "confirmed" }, { streamId: child.id, turnId: "ct-2" }),
    ];

    const summary = resolveChildRunSummary(child, events, [makeStream(), child], { sessionId: "sess-1" });
    expect(summary.turnOutcomes).toHaveLength(2);
    expect(summary.turnOutcomes[0].verdict).toBe("PASS");
    expect(summary.turnOutcomes[1].verdict).toBe("FAIL");
    expect(summary.turnOutcomes[1].verdictDetail).toBe("regression found");
    expect(summary.latestOutcome.verdict).toBe("FAIL");
    expect(summary.latestOutcome.fullReport).toContain("**FAIL — regression found**");
  });

  it("sanitizes markdown snippets in linear time even on pathological unclosed syntax", () => {
    const child = makeStream({ id: "sess-1:sub-redos", role: "subagent", status: "completed", title: "scanner" });
    const streams = [makeStream(), child];
    const adversarialInputs = [
      "[".repeat(40_000),
      "[a](".repeat(20_000),
      `${" \n".repeat(20_000)}done`,
    ];
    for (const payload of adversarialInputs) {
      const start = performance.now();
      const summary = resolveChildRunSummary(
        child,
        [
          ev(1, { kind: "turn", status: "started" }, { streamId: child.id, turnId: "ct-1" }),
          ev(2, { kind: "message", role: "assistant", text: payload, phase: "final_answer" }, { streamId: child.id, turnId: "ct-1" }),
          ev(3, { kind: "turn", status: "completed", outcomeConfidence: "confirmed" }, { streamId: child.id, turnId: "ct-1" }),
        ],
        streams,
        { sessionId: "sess-1" },
      );
      expect(performance.now() - start).toBeLessThan(250);
      expect(summary.latestOutcome.snippet).toBeTruthy();
    }
  });
});

describe("Usage metrics and context occupancy thresholds", () => {
  it("evaluates exact context thresholds BEFORE rounding and rejects zero/missing limits", () => {
    expect(computeContextOccupancy({ inputTokens: 0, outputTokens: 0, contextUsed: 536, contextLimit: 1000 })?.band).toBe("normal");
    expect(computeContextOccupancy({ inputTokens: 0, outputTokens: 0, contextUsed: 700, contextLimit: 1000 })?.band).toBe("normal");
    expect(computeContextOccupancy({ inputTokens: 0, outputTokens: 0, contextUsed: 701, contextLimit: 1000 })?.band).toBe("warning");
    expect(computeContextOccupancy({ inputTokens: 0, outputTokens: 0, contextUsed: 900, contextLimit: 1000 })?.band).toBe("warning");
    expect(computeContextOccupancy({ inputTokens: 0, outputTokens: 0, contextUsed: 901, contextLimit: 1000 })?.band).toBe("danger");
    expect(computeContextOccupancy({ inputTokens: 0, outputTokens: 0, contextUsed: 700, contextLimit: 0 })).toBeNull();
    expect(computeContextOccupancy({ inputTokens: 50000, outputTokens: 10000 })).toBeNull();
  });

  it("distinguishes confirmed 0 from unknown, labels partial scope, and avoids summing children into session-scoped parent", () => {
    const root = makeStream({ id: "sess-1:root", role: "root" });
    const child = makeStream({ id: "sess-1:sub-1", role: "subagent", title: "worker" });
    const events: StreamEvent[] = [
      ev(1, {
        kind: "turn",
        status: "completed",
        usage: {
          inputTokens: 1000,
          outputTokens: 200,
          cacheReadTokens: 0,
          usageScope: "session",
          contextUsed: 7010,
          contextLimit: 10000,
        },
      }, { streamId: root.id, turnId: "t1" }),
      ev(2, {
        kind: "turn",
        status: "completed",
        usage: {
          inputTokens: 500,
          outputTokens: 100,
          usageScope: "request",
        },
      }, { streamId: child.id, turnId: "ct1" }),
    ];

    const proj = projectSessionUsage(events, [root, child], root.id, { sessionId: "sess-1" });
    expect(proj.rootIncludesSessionScope).toBe(true);
    expect(proj.root?.inputTokens).toBe(1000); // Child 500 NOT double-added!
    expect(proj.root?.cacheReadTokens).toBe(0); // Confirmed 0!
    expect(proj.root?.costUsd).toBeNull(); // Unknown, NOT $0.00!
    expect(formatCostUsd(proj.root?.costUsd)).toBeNull();
    expect(formatCostUsd(0)).toBe("$0.00");
    expect(formatCostUsd(0.0042)).toBe("$0.0042");
    expect(formatCostUsd(1.25)).toBe("$1.25");
    expect(proj.children).toHaveLength(1);
    expect(proj.children[0].scope).toBe("request");
    expect(proj.children[0].isPartial).toBe(true);
    expect(proj.context?.band).toBe("warning");
    expect(proj.context?.percentLabel).toBe("70.1%");
  });

  it("updates context occupancy live mid-turn from context and compaction events", () => {
    const root = makeStream({ id: "sess-1:root", role: "root" });
    const baseEvents: StreamEvent[] = [
      ev(1, {
        kind: "turn",
        status: "completed",
        usage: {
          inputTokens: 100_000,
          outputTokens: 5_000,
          contextUsed: 244_867,
          contextLimit: 258_400,
          usageScope: "turn",
        },
      }, { streamId: root.id, turnId: "t1" }),
      ev(2, { kind: "turn", status: "started" }, { streamId: root.id, turnId: "t2" }),
    ];

    // Before any measurement in t2, context is stale from t1.
    const beforeLive = projectSessionUsage(baseEvents, [root], root.id, { sessionId: "sess-1" });
    expect(beforeLive.context?.band).toBe("danger");
    expect(beforeLive.context?.isStale).toBe(true);

    // Compaction starts mid-turn: marks isCompacting while keeping last known percent.
    const duringCompact = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "compaction", phase: "started", tokensBefore: 244_867 }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(duringCompact.context?.isCompacting).toBe(true);
    expect(duringCompact.context?.used).toBe(244_867);

    // Compaction completes with confirmed tokensAfter: immediately drops occupancy even before turn completes.
    const afterCompact = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "compaction", phase: "started", tokensBefore: 244_867 }, { streamId: root.id, turnId: "t2" }),
        ev(4, { kind: "compaction", phase: "completed", tokensBefore: 244_867, tokensAfter: 48_477 }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(afterCompact.context?.isCompacting).toBeUndefined();
    expect(afterCompact.context?.isStale).toBe(false);
    expect(afterCompact.context?.isEstimated).toBeUndefined();
    expect(afterCompact.context?.used).toBe(48_477);
    expect(afterCompact.context?.limit).toBe(258_400);
    expect(afterCompact.context?.band).toBe("normal");
    expect(afterCompact.context?.percentLabel).toBe("18.8%");

    // Live mid-turn context event updates occupancy again and keeps turn token totals untouched.
    const afterLive = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "compaction", phase: "started", tokensBefore: 244_867 }, { streamId: root.id, turnId: "t2" }),
        ev(4, { kind: "compaction", phase: "completed", tokensBefore: 244_867, tokensAfter: 48_477 }, { streamId: root.id, turnId: "t2" }),
        ev(5, { kind: "context", contextUsed: 77_520, contextLimit: 258_400 }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(afterLive.context?.used).toBe(77_520);
    expect(afterLive.context?.percentLabel).toBe("30%");
    expect(afterLive.context?.isStale).toBe(false);
    expect(afterLive.root?.inputTokens).toBe(100_000);

    // Estimate-only compaction (Pi) marks isEstimated until the next confirmed context event.
    const estimated = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "compaction", phase: "completed", tokensBefore: 244_867, estimatedTokensAfter: 51_680 }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(estimated.context?.used).toBe(51_680);
    expect(estimated.context?.isEstimated).toBe(true);
    expect(estimated.context?.isStale).toBe(false);

    // Bare compaction completion without counts marks pre-compaction context stale,
    // unless a fresh context measurement already arrived after compaction started.
    const bareStale = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "context", contextUsed: 245_000, contextLimit: 258_400 }, { streamId: root.id, turnId: "t2" }),
        ev(4, { kind: "compaction", phase: "started" }, { streamId: root.id, turnId: "t2" }),
        ev(5, { kind: "compaction", phase: "completed" }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(bareStale.context?.isStale).toBe(true);

    const freshBeforeBareComplete = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "compaction", phase: "started" }, { streamId: root.id, turnId: "t2" }),
        ev(4, { kind: "context", contextUsed: 48_477, contextLimit: 258_400 }, { streamId: root.id, turnId: "t2" }),
        ev(5, { kind: "compaction", phase: "completed" }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(freshBeforeBareComplete.context?.used).toBe(48_477);
    expect(freshBeforeBareComplete.context?.isStale).toBe(false);
    expect(freshBeforeBareComplete.context?.isCompacting).toBeUndefined();

    // Late duplicate completed details for the same compactionId without tokensAfter
    // (e.g. Codex thread/compacted carrying only summary after item/completed) must not mark fresh context stale.
    const lateDuplicateDetails = projectSessionUsage(
      [
        ...baseEvents,
        ev(3, { kind: "compaction", phase: "started", compactionId: "ci-1" }, { streamId: root.id, turnId: "t2" }),
        ev(4, { kind: "compaction", phase: "completed", compactionId: "ci-1", tokensAfter: 48_477 }, { streamId: root.id, turnId: "t2" }),
        ev(5, { kind: "compaction", phase: "completed", compactionId: "ci-1", summary: "Compacted summary" }, { streamId: root.id, turnId: "t2" }),
      ],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(lateDuplicateDetails.context?.used).toBe(48_477);
    expect(lateDuplicateDetails.context?.isStale).toBe(false);
  });
});

describe("Confirmed clocks, serverTime offset, and 5s active tool series", () => {
  it("adjusts confirmed startedAt by serverTime offset and shows clock only at >=60s", () => {
    // Browser clock is 30s behind server clock -> offset = +30_000ms.
    const browserNow = Date.parse("2026-12-08T10:00:30.000Z");
    const serverNow = "2026-12-08T10:01:00.000Z";
    const offset = computeServerClockOffsetMs(serverNow, browserNow);
    expect(offset).toBe(30_000);
    expect(computeServerClockOffsetMs(undefined, browserNow)).toBeNull();

    // Tool started at 10:00:01Z on server -> 59s elapsed -> null (no clock).
    const elapsed59 = computeConfirmedElapsedMs("2026-12-08T10:00:01.000Z", browserNow, offset!);
    expect(elapsed59).toBe(59_000);
    expect(formatElapsedClock(elapsed59)).toBeNull();

    // Tool started at 10:00:00Z on server -> 60s elapsed -> "1:00".
    const elapsed60 = computeConfirmedElapsedMs("2026-12-08T10:00:00.000Z", browserNow, offset!);
    expect(elapsed60).toBe(60_000);
    expect(formatElapsedClock(elapsed60)).toBe("1:00");

    // Missing startedAt never produces a clock.
    expect(computeConfirmedElapsedMs(undefined, browserNow, offset!)).toBeNull();
  });

  it("assigns each tool a stable bar height between 7 and 14 pixels", () => {
    const ids = ["tc-1", "tc-2", "tc-3", "tc-4"];
    const heights = ids.map(toolBarHeightPx);
    expect(new Set(heights).size).toBeGreaterThan(1);
    for (const height of heights) {
      expect(height).toBeGreaterThanOrEqual(7);
      expect(height).toBeLessThanOrEqual(14);
    }
    expect(ids.map(toolBarHeightPx)).toEqual(heights);
  });

  it("holds active series label for 5s without shifting on deltas and switches cleanly after 5s", () => {
    const tracker = new ActiveSeriesLabelTracker(5000);

    const r0 = tracker.sync({ id: "tc-1", label: "read a.ts" }, 1000);
    expect(r0.tool?.id).toBe("tc-1");
    expect(r0.pendingNext).toBe(false);

    // Streaming delta on same tool at t=3000ms must NOT shift the 5s window (still ends at 6000ms).
    const rDelta = tracker.sync({ id: "tc-1", label: "read a.ts" }, 3000);
    expect(rDelta.tool?.id).toBe("tc-1");

    // New tool at t=4000ms is held until 6000ms.
    const rHeld = tracker.sync({ id: "tc-2", label: "edit b.ts" }, 4000);
    expect(rHeld.tool?.id).toBe("tc-1");
    expect(rHeld.pendingNext).toBe(true);
    expect(rHeld.nextSwitchAtMs).toBe(6000);

    // At t=6000ms, switches directly to latest tool (skipping tc-2).
    const rSwitch = tracker.sync({ id: "tc-3", label: "test c.ts" }, 6000);
    expect(rSwitch.tool?.id).toBe("tc-3");
    expect(rSwitch.pendingNext).toBe(false);

    // Completion clears immediately.
    const rDone = tracker.sync(null, 6500);
    expect(rDone.tool).toBeNull();
  });
});

describe("Background runningSubagentCount in sessionList", () => {
  it("renders bars strictly for running subagents (never the main agent) and caps visual bars at 6 while keeping exact count in label", () => {
    // Unknown or 0 subagents on a running main session renders no subagent bars.
    expect(
      computeActivityBars(
        makeSummary({ status: "running", runningSubagentCount: undefined }),
        null,
        false,
      ),
    ).toEqual({ kind: "none" });

    expect(
      computeActivityBars(
        makeSummary({ status: "running", runningSubagentCount: 0 }),
        null,
        false,
      ),
    ).toEqual({ kind: "none" });

    // Running root with 2 subagents -> 2 visual bars (not 3).
    const withChildren = computeActivityBars(
      makeSummary({ status: "running", runningSubagentCount: 2 }),
      null,
      false,
    );
    expect(withChildren.kind).toBe("active");
    if (withChildren.kind === "active") {
      expect(withChildren.knownTotal).toBe(true);
      expect(withChildren.count).toBe(2);
      expect(withChildren.total).toBe(2);
      expect(withChildren.runningSubagents).toBe(2);
    }

    // Idle root with 8 running background subagents -> 6 visual bars, exact count 8 in label!
    const manyChildren = computeActivityBars(
      makeSummary({ status: "idle", runningSubagentCount: 8 }),
      null,
      false,
    );
    expect(manyChildren.kind).toBe("active");
    if (manyChildren.kind === "active") {
      expect(manyChildren.knownTotal).toBe(true);
      expect(manyChildren.count).toBe(6);
      expect(manyChildren.total).toBe(8);
      expect(manyChildren.label).toContain("8");
    }

    // Idle root with confirmed 0 subagents -> none.
    expect(
      computeActivityBars(makeSummary({ status: "idle", runningSubagentCount: 0 }), null, false),
    ).toEqual({ kind: "none" });
  });
});

describe("Unified root-history pass and shared clipboard controller", () => {
  it("reuses one root normalization pass across steerTarget, xray, and queuePromote while isolating child stream IDs", async () => {
    const session: Pick<Session, "id" | "status"> = { id: "sess-1", status: "running" };
    const rootStream = makeStream({ id: "sess-1:root", role: "root" });
    const childStream = makeStream({ id: "sess-1:child", role: "subagent" });
    const events: StreamEvent[] = [
      ev(1, { kind: "turn", status: "started" }, { streamId: rootStream.id, turnId: "t1" }),
      // Child stream message with matching commandId must NOT reconcile root queue promotion!
      ev(2, { kind: "message", role: "user", text: "child", commandId: "cmd-1" }, { streamId: childStream.id, turnId: "ct1" }),
      ev(3, { kind: "message", role: "user", text: "hello", deliveryAttemptId: "att-1", deliveryState: "delivered" }, { streamId: rootStream.id, turnId: "t1" }),
    ];

    const rootProj = projectRootStreamState(session, [childStream, rootStream], events);
    expect(rootProj.rootStreamId).toBe(rootStream.id);
    expect(rootProj.activeRootTurnId).toBe("t1");
    expect(rootProj.prepared).not.toBeNull();

    // Reuse prepared projection in xray without re-normalizing.
    const turns = projectStreamTurns(events, rootStream.id, {
      sessionId: "sess-1",
      prepared: rootProj.prepared,
    });
    expect(turns).toHaveLength(1);
    expect(turns[0].userMessages[0].text).toBe("hello");

    // Canonical root guard still blocks steering when no root stream exists.
    const noRoot = projectRootStreamState(session, [childStream], events);
    expect(noRoot.rootStreamId).toBeNull();
    expect(noRoot.activeRootTurnId).toBeNull();

    // QueuePromoteStore ignores child stream with same commandId, reconciles only root stream.
    const api = {
      steerSession: vi.fn().mockResolvedValue({ deliveryState: "delivered", deliveryAttemptId: "att-99" }),
    } as unknown as ZavodApi;
    const promote = new QueuePromoteStore(api, { generateId: () => "cmd-1" });
    await promote.promote("node-1", "sess-1", { id: "q1", version: 1, text: "steer" }, "t1");
    promote.reconcileWithHistory("node-1", "sess-1", events, rootStream.id, rootProj.prepared);
    expect(promote.getPromotes("node-1", "sess-1")).toHaveLength(1);

    // Once root stream has cmd-1, reconciliation clears it.
    const rootWithCmd = [
      ...events,
      ev(4, { kind: "message", role: "user", text: "steer", commandId: "cmd-1" }, { streamId: rootStream.id, turnId: "t1" }),
    ];
    promote.reconcileWithHistory("node-1", "sess-1", rootWithCmd, rootStream.id);
    expect(promote.getPromotes("node-1", "sess-1")).toHaveLength(0);
  });

  it("prevents out-of-order clipboard rejections and stale timers from overwriting a newer copy result", async () => {
    vi.useFakeTimers();
    try {
      let rejectFirst!: (err: Error) => void;
      let resolveSecond!: () => void;
      const writeText = vi
        .fn<(t: string) => Promise<void>>()
        .mockImplementationOnce(() => new Promise((_res, rej) => { rejectFirst = rej; }))
        .mockImplementationOnce(() => new Promise((res) => { resolveSecond = res; }));

      Object.defineProperty(globalThis, "navigator", {
        value: { clipboard: { writeText } },
        configurable: true,
      });

      const ctrl = new ClipboardCopyController(2000);
      const p1 = ctrl.copy("first", "row-1");
      const p2 = ctrl.copy("second", "row-1");

      // Second resolves first -> status becomes "copied".
      resolveSecond();
      expect(await p2).toBe(true);
      expect(ctrl.getStatus("row-1")).toBe("copied");

      // First rejects AFTER second succeeded -> must NOT overwrite "copied" with "error"!
      rejectFirst(new Error("late failure"));
      expect(await p1).toBe(false);
      expect(ctrl.getStatus("row-1")).toBe("copied");

      // Separate row key stays isolated ("idle").
      expect(ctrl.getStatus("row-2")).toBe("idle");

      // Advance 2000ms -> resets cleanly to "idle".
      vi.advanceTimersByTime(2000);
      expect(ctrl.getStatus("row-1")).toBe("idle");
      ctrl.destroy();
    } finally {
      vi.useRealTimers();
    }
  });
});
