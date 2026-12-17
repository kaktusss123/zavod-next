import { describe, expect, it } from "vitest";
import type { Capabilities, Stream, StreamEvent } from "../../gen/client.js";
import { resolveHandoffPermissionMode } from "../permissionModes.js";
import { SessionEventIndex } from "../sessionEventIndex.js";
import { projectSessionUsage } from "../usageMetrics.js";

function makeStream(id: string): Stream {
  return {
    id,
    sessionId: "sess-1",
    role: "root",
    title: "Main",
    harness: "codex",
    status: "completed",
    startedAt: "2026-12-17T10:00:00Z",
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
    streamId: "sess-1:root",
    createdAt: `2026-12-17T10:00:${String(seq % 60).padStart(2, "0")}Z`,
    payload,
    ...overrides,
  };
}

describe("session handoff usage metrics & event index", () => {
  it("indexes handoff events in usageTurnEvents and marks usageTouched on append", () => {
    const index = new SessionEventIndex();
    index.reset(
      [
        makeEvent(
          1,
          {
            kind: "turn",
            status: "completed",
            usage: {
              inputTokens: 1000,
              outputTokens: 200,
              contextUsed: 12000,
              contextLimit: 200000,
              usageScope: "session",
            },
          },
          { turnId: "t1" },
        ),
      ],
      "sess-1",
    );

    const handoffEv = makeEvent(2, {
      kind: "handoff",
      fromHarness: "codex",
      toHarness: "agy",
      strategy: "full",
    });
    const appendRes = index.append([handoffEv]);
    expect(appendRes.usageTouched).toBe(true);
    expect(index.getUsageTurnEvents().map((e) => e.seq)).toEqual([1, 2]);
  });

  it("partitions usage by handoff epochs and resets latestContext at each handoff", () => {
    const root = makeStream("sess-1:root");

    // Epoch 0: Codex reports cumulative session-scoped snapshots across 2 turns.
    const epoch0Events: StreamEvent[] = [
      makeEvent(
        1,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 1000,
            outputTokens: 200,
            totalTokens: 1200,
            costUsd: 0.01,
            contextUsed: 40000,
            contextLimit: 200000,
            usageScope: "session",
          },
        },
        { turnId: "t1" },
      ),
      makeEvent(
        2,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 2500,
            outputTokens: 500,
            totalTokens: 3000,
            costUsd: 0.03,
            contextUsed: 80000,
            contextLimit: 200000,
            usageScope: "session",
          },
        },
        { turnId: "t2" },
      ),
    ];

    const beforeHandoff = projectSessionUsage(epoch0Events, [root], root.id, {
      sessionId: "sess-1",
    });
    expect(beforeHandoff.root?.inputTokens).toBe(2500);
    expect(beforeHandoff.context?.used).toBe(80000);

    // Handoff 1: codex -> agy (full). Context occupancy must immediately clear to null.
    const handoff1 = makeEvent(3, {
      kind: "handoff",
      fromHarness: "codex",
      toHarness: "agy",
      strategy: "full",
    });
    const rightAfterHandoff = projectSessionUsage(
      [...epoch0Events, handoff1],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(rightAfterHandoff.context).toBeNull();
    expect(rightAfterHandoff.root?.inputTokens).toBe(2500);

    // Epoch 1: agy reports turn-scoped usage across 2 turns + new context occupancy.
    const epoch1Events: StreamEvent[] = [
      makeEvent(
        4,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 400,
            outputTokens: 100,
            totalTokens: 500,
            costUsd: 0.005,
            contextUsed: 15000,
            contextLimit: 1000000,
            usageScope: "turn",
          },
        },
        { turnId: "t3" },
      ),
      makeEvent(
        5,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 600,
            outputTokens: 150,
            totalTokens: 750,
            costUsd: 0.007,
            contextUsed: 22000,
            contextLimit: 1000000,
            usageScope: "turn",
          },
        },
        { turnId: "t4" },
      ),
    ];

    const afterAgy = projectSessionUsage(
      [...epoch0Events, handoff1, ...epoch1Events],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    // Epoch 0 latest (2500/500) + Epoch 1 turns (400+600 / 100+150) — Turn 1 (1000) NOT double-counted!
    expect(afterAgy.root?.inputTokens).toBe(3500);
    expect(afterAgy.root?.outputTokens).toBe(750);
    expect(afterAgy.root?.totalTokens).toBe(4250);
    expect(afterAgy.root?.costUsd).toBeCloseTo(0.042, 6);
    expect(afterAgy.root?.scope).toBe("partial");
    expect(afterAgy.rootIncludesSessionScope).toBe(true);
    expect(afterAgy.context?.used).toBe(22000);
    expect(afterAgy.context?.limit).toBe(1000000);

    // Handoff 2: agy -> codex (delta) + Epoch 2 session-scoped snapshots.
    const handoff2 = makeEvent(6, {
      kind: "handoff",
      fromHarness: "agy",
      toHarness: "codex",
      strategy: "delta",
    });
    const afterHandoff2 = projectSessionUsage(
      [...epoch0Events, handoff1, ...epoch1Events, handoff2],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(afterHandoff2.context).toBeNull();

    const epoch2Events: StreamEvent[] = [
      makeEvent(
        7,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 700,
            outputTokens: 120,
            totalTokens: 820,
            costUsd: 0.01,
            contextUsed: 30000,
            contextLimit: 200000,
            usageScope: "session",
          },
        },
        { turnId: "t5" },
      ),
      makeEvent(
        8,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 1500,
            outputTokens: 300,
            totalTokens: 1800,
            costUsd: 0.02,
            contextUsed: 45000,
            contextLimit: 200000,
            usageScope: "session",
          },
        },
        { turnId: "t6" },
      ),
    ];

    const finalProj = projectSessionUsage(
      [...epoch0Events, handoff1, ...epoch1Events, handoff2, ...epoch2Events],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    // Epoch 0 latest (2500) + Epoch 1 turns (1000) + Epoch 2 latest (1500) = 5000.
    expect(finalProj.root?.inputTokens).toBe(5000);
    expect(finalProj.root?.outputTokens).toBe(1050);
    expect(finalProj.root?.totalTokens).toBe(6050);
    expect(finalProj.rootIncludesSessionScope).toBe(true);
    expect(finalProj.context?.used).toBe(45000);
    expect(finalProj.context?.limit).toBe(200000);

    // Pure turn-scoped epochs across handoff keep rootIncludesSessionScope === false.
    const turnOnlyProj = projectSessionUsage(
      [...epoch1Events, handoff2],
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(turnOnlyProj.rootIncludesSessionScope).toBe(false);

    // Verify indexed projection matches full-history projection identically.
    const index = new SessionEventIndex();
    index.reset(
      [...epoch0Events, handoff1, ...epoch1Events, handoff2, ...epoch2Events],
      "sess-1",
    );
    const indexedProj = projectSessionUsage(
      index.getUsageTurnEvents(),
      [root],
      root.id,
      { sessionId: "sess-1" },
    );
    expect(indexedProj).toEqual(finalProj);
  });

  it("maps permission modes across harnesses without escalating privileges", () => {
    const codexCap: Capabilities = {
      harness: "codex",
      models: [],
      permissionModes: ["read-only", "workspace-write", "full-access"],
      permissionModeKinds: {
        "read-only": "read_only",
        "workspace-write": "workspace_on_request",
        "full-access": "unrestricted",
      },
      defaultPermissionMode: "workspace-write",
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };
    const agyCap: Capabilities = {
      harness: "agy",
      models: [],
      permissionModes: ["plan", "default", "accept-edits", "auto", "zavod-auto-approve", "yolo"],
      permissionModeKinds: {
        plan: "plan",
        default: "manual",
        "accept-edits": "accept_edits",
        auto: "automatic",
        "zavod-auto-approve": "zavod_auto_approve",
        yolo: "unrestricted",
      },
      defaultPermissionMode: "default",
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    // read_only (rank 0) maps to plan (rank 0), never escalating to default/auto/yolo.
    expect(resolveHandoffPermissionMode("read-only", codexCap, agyCap)).toBe("plan");
    // workspace_on_request (rank 3) maps to accept-edits (rank 2 <= 3), never auto (rank 4).
    expect(resolveHandoffPermissionMode("workspace-write", codexCap, agyCap)).toBe("accept-edits");
    // unrestricted (rank 6) maps to exact match yolo (rank 6).
    expect(resolveHandoffPermissionMode("full-access", codexCap, agyCap)).toBe("yolo");
    // automatic (rank 4) on agy maps to workspace-write (rank 3 <= 4) on codex, never full-access.
    expect(resolveHandoffPermissionMode("auto", agyCap, codexCap)).toBe("workspace-write");
    // zavod_auto_approve is never auto-opted into when switching from another mode.
    expect(resolveHandoffPermissionMode("workspace-write", codexCap, agyCap)).not.toBe("zavod-auto-approve");

    // When target has no mode <= sourceRank, pick the strictest available ranked mode
    // instead of falling back to a permissive target default (e.g. "auto").
    const permissiveTargetCap: Capabilities = {
      harness: "permissive",
      models: [],
      permissionModes: ["auto", "on-request", "never"],
      permissionModeKinds: {
        auto: "automatic",
        "on-request": "workspace_on_request",
        never: "unrestricted",
      },
      defaultPermissionMode: "auto",
      supportsSteer: false,
      supportsThinking: false,
      supportsNativeResume: false,
      supportsSubagents: false,
      dialogAnswerMode: "protocol_acked",
    };
    expect(resolveHandoffPermissionMode("plan", agyCap, permissiveTargetCap)).toBe("on-request");
  });
});
