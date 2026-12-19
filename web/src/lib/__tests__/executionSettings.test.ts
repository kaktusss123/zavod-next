import { describe, expect, it } from "vitest";
import type {
  ExecutionSettings,
  RuntimeSettings,
  StreamEvent,
} from "../../gen/client.js";
import {
  buildHandoffTransition,
  computeTurnSettingsTransition,
  extractEffectiveTurnSettings,
  extractProvenResponseSettings,
  formatExecutionModel,
  formatTransitionModel,
  matchesHandoffTarget,
  type TurnRuntimeSettingsSnapshot,
} from "../executionSettings.js";
import { projectStreamTurns } from "../xray.js";

const BASE: ExecutionSettings = {
  harness: "codex",
  provider: "openai",
  modelId: "gpt-5.2",
  thinkingLevel: "high",
  permissionMode: "workspace_write",
};

function makeEvents(
  entries: Array<{
    payload: StreamEvent["payload"];
    streamId?: string;
    turnId?: string;
    seq?: number;
  }>,
): StreamEvent[] {
  return entries.map((entry, index) => ({
    seq: entry.seq ?? index + 1,
    sessionId: "sess-1",
    streamId: entry.streamId ?? "root",
    ...(entry.turnId ? { turnId: entry.turnId } : {}),
    createdAt: `2026-12-07T10:${String(index).padStart(2, "0")}:00Z`,
    payload: entry.payload,
  }));
}

function provenTurn(
  turnId: string,
  observed: ExecutionSettings,
  saved?: ExecutionSettings,
): Array<{ payload: StreamEvent["payload"]; turnId: string }> {
  return [
    {
      turnId,
      payload: {
        kind: "message",
        role: "user",
        text: `Prompt ${turnId}`,
        deliveryAttemptId: `att-${turnId}`,
        deliveryState: "delivered",
        inputMode: "send",
        ...(saved ? { savedSettings: saved } : {}),
      },
    },
    {
      turnId,
      payload: {
        kind: "turn",
        status: "completed",
        runtimeSettings: { observed, scope: "response" },
      },
    },
  ];
}

function finalResponse(observed: ExecutionSettings): TurnRuntimeSettingsSnapshot {
  return {
    settings: { observed, scope: "response" },
    final: true,
    seq: 1,
  };
}

describe("executionSettings proven response comparison and formatting", () => {
  it.each([
    {
      name: "provider=p + modelId=m differs from omitted provider + modelId=p/m",
      a: { harness: "codex", provider: "p", modelId: "m", thinkingLevel: "high" },
      b: { harness: "codex", modelId: "p/m", thinkingLevel: "high" },
      changed: true,
    },
    {
      name: "provider=p + modelId=p/m differs from provider=p + modelId=m",
      a: { harness: "codex", provider: "p", modelId: "p/m", thinkingLevel: "high" },
      b: { harness: "codex", provider: "p", modelId: "m", thinkingLevel: "high" },
      changed: true,
    },
    {
      name: "split pairs compare exact (provider, modelId) rather than joined strings",
      a: { harness: "codex", provider: "a", modelId: "b/c", thinkingLevel: "high" },
      b: { harness: "codex", provider: "a/b", modelId: "c", thinkingLevel: "high" },
      changed: true,
    },
    {
      name: "omitted or whitespace-only provider is not a proven difference",
      a: { harness: "codex", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "high" },
      b: { harness: "codex", provider: "   ", modelId: "gpt-5.2", thinkingLevel: "high" },
      changed: false,
    },
    {
      name: "two distinct known providers for the same modelId differ",
      a: { harness: "codex", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "high" },
      b: { harness: "codex", provider: "azure", modelId: "gpt-5.2", thinkingLevel: "high" },
      changed: true,
    },
    {
      name: "significant whitespace in modelId is preserved during comparison",
      a: { harness: "codex", provider: "openai", modelId: "gpt-5.2 ", thinkingLevel: "high" },
      b: { harness: "codex", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "high" },
      changed: true,
    },
  ])("$name", ({ a, b, changed }) => {
    expect(Boolean(computeTurnSettingsTransition(finalResponse(a), finalResponse(b)))).toBe(
      changed,
    );
    expect(Boolean(computeTurnSettingsTransition(finalResponse(b), finalResponse(a)))).toBe(
      changed,
    );
  });

  it("formats exact provider/modelId without stripping prefix or falling back to provider alone", () => {
    expect(formatExecutionModel({ provider: "p", modelId: "p/m" })).toBe("p/p/m");
    expect(formatExecutionModel({ provider: "p", modelId: "m" })).toBe("p/m");
    expect(formatExecutionModel({ modelId: "gpt-5.2" })).toBe("gpt-5.2");
    expect(formatExecutionModel({ provider: "openai" })).toBeNull();
    expect(formatExecutionModel({ provider: "openai", modelId: "   " })).toBeNull();
  });
});

describe("projectStreamTurns execution settings selection", () => {
  it("reads ACP written receipt runtimeSettings and replaces it wholesale on final snapshot", () => {
    const events = makeEvents([
      {
        turnId: "t1",
        payload: {
          kind: "message",
          role: "user",
          text: "Run check",
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
          inputMode: "send",
          savedSettings: { harness: "agy", modelId: "google/gemini-2.5-pro", thinkingLevel: "high" },
        },
      },
      {
        streamId: "",
        turnId: "t1",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-1",
          deliveryEvidence: "written",
          runtimeSettings: {
            launch: { harness: "agy", modelId: "google/gemini-2.5-pro", thinkingLevel: "high" },
            sent: { harness: "agy", modelId: "google/gemini-2.5-pro", thinkingLevel: "high" },
          },
        },
      },
      {
        turnId: "t1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "agy", modelId: "google/gemini-2.5-pro", thinkingLevel: "high" },
            observed: { harness: "agy", provider: "google", modelId: "gemini-2.5-pro", thinkingLevel: "high" },
            scope: "response",
          },
        },
      },
    ]);

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.userMessages[0].delivery?.outcome).toBe("written");
    expect(turn.userMessages[0].savedSettings?.modelId).toBe("google/gemini-2.5-pro");
    expect(turn.runtimeSettings?.final).toBe(true);
    expect(turn.runtimeSettings?.settings.sent).toBeUndefined();
    expect(extractProvenResponseSettings(turn.runtimeSettings)).toEqual({
      harness: "agy",
      provider: "google",
      modelId: "gemini-2.5-pro",
      thinkingLevel: "high",
    });
  });

  it("clears previous observed settings and divider when a later final snapshot has only launch", () => {
    const events = makeEvents([
      ...provenTurn("t1", BASE),
      ...provenTurn("t2", { ...BASE, modelId: "gpt-5.4" }),
      {
        turnId: "t2",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
          },
        },
      },
    ]);

    const turns = projectStreamTurns(events, "root");
    expect(turns[1].runtimeSettings?.settings.observed).toBeUndefined();
    expect(turns[1].runtimeSettings?.settings.launch?.modelId).toBe("gpt-5.4");
    expect(extractProvenResponseSettings(turns[1].runtimeSettings)).toBeUndefined();
    expect(extractEffectiveTurnSettings(turns[1].runtimeSettings)).toBeUndefined();
    expect(
      computeTurnSettingsTransition(turns[0].runtimeSettings, turns[1].runtimeSettings),
    ).toBeUndefined();
  });

  it("emits transition immediately on started turn while keeping proven response final-only and never rolling back a final snapshot", () => {
    const events = makeEvents([
      ...provenTurn("t1", BASE),
      { turnId: "t2", payload: { kind: "message", role: "user", text: "Started only" } },
      {
        turnId: "t2",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-5.2", thinkingLevel: "high" },
            sent: { modelId: "gpt-5.4", thinkingLevel: "xhigh" },
          },
        },
      },
      // Late started event on t1 must not roll back t1 final snapshot.
      {
        turnId: "t1",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "stale-model", thinkingLevel: "low" },
          },
        },
      },
    ]);

    const turns = projectStreamTurns(events, "root");
    expect(extractProvenResponseSettings(turns[0].runtimeSettings)?.modelId).toBe("gpt-5.2");
    expect(turns[1].runtimeSettings?.final).toBe(false);
    expect(extractProvenResponseSettings(turns[1].runtimeSettings)).toBeUndefined();
    expect(
      computeTurnSettingsTransition(turns[0].runtimeSettings, turns[1].runtimeSettings),
    ).toEqual({
      from: {
        harness: "codex",
        provider: "openai",
        modelId: "gpt-5.2",
        thinkingLevel: "high",
      },
      to: {
        harness: "codex",
        modelId: "gpt-5.4",
        thinkingLevel: "xhigh",
      },
    });
  });

  it("keeps steer and queued savedSettings on their messages without overwriting the running turn", () => {
    const events = makeEvents([
      {
        turnId: "t1",
        payload: {
          kind: "message",
          role: "user",
          text: "Primary",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
          inputMode: "send",
          savedSettings: { harness: "codex", modelId: "gpt-5.2", thinkingLevel: "medium" },
        },
      },
      {
        turnId: "t1",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer from queue",
          deliveryAttemptId: "att-steer",
          deliveryState: "delivered",
          inputMode: "steer",
          queueMessageId: "q-1",
          savedSettings: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "xhigh" },
        },
      },
      {
        turnId: "t1",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer",
          deliveryEvidence: "registered",
          runtimeSettings: {
            sent: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "xhigh" },
          },
        },
      },
      {
        turnId: "t1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: { harness: "codex", modelId: "gpt-5.2", thinkingLevel: "medium" },
            scope: "response",
          },
        },
      },
    ]);

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.userMessages[0].savedSettings?.modelId).toBe("gpt-5.2");
    expect(turn.userMessages[1].savedSettings?.modelId).toBe("gpt-5.4");
    expect(turn.runtimeSettings?.settings.sent).toBeUndefined();
    expect(extractProvenResponseSettings(turn.runtimeSettings)?.modelId).toBe("gpt-5.2");
  });

  it("leaves runtimeSettings undefined for legacy events", () => {
    const events = makeEvents([
      { turnId: "t1", payload: { kind: "message", role: "user", text: "Old" } },
      { turnId: "t1", payload: { kind: "turn", status: "completed" } },
    ]);

    const [turn] = projectStreamTurns(events, "root");
    expect(turn.runtimeSettings).toBeUndefined();
  });

  it("ignores runtimeSettings on turn events without turnId and treats uncertain as non-final", () => {
    const events = makeEvents([
      ...provenTurn("t1", BASE),
      {
        turnId: "t2",
        payload: {
          kind: "message",
          role: "user",
          text: "No turnId on turn event",
          deliveryAttemptId: "att-2",
          deliveryState: "dispatching",
          inputMode: "send",
        },
      },
      {
        streamId: "",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-2",
          deliveryEvidence: "written",
          runtimeSettings: { launch: { ...BASE, modelId: "gpt-5.4" } },
        },
      },
      {
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: { observed: { ...BASE, modelId: "gpt-5.4" }, scope: "response" },
        },
      },
      { turnId: "t3", payload: { kind: "message", role: "user", text: "Uncertain turn" } },
      {
        turnId: "t3",
        payload: {
          kind: "turn",
          status: "uncertain",
          runtimeSettings: { observed: { ...BASE, modelId: "gpt-5.4" }, scope: "response" },
        },
      },
    ]);

    const turns = projectStreamTurns(events, "root");
    expect(turns[1].runtimeSettings).toBeUndefined();
    expect(
      computeTurnSettingsTransition(turns[0].runtimeSettings, turns[1].runtimeSettings),
    ).toBeUndefined();
    expect(turns[2].runtimeSettings?.final).toBe(false);
    expect(extractProvenResponseSettings(turns[2].runtimeSettings)).toBeUndefined();
  });
});

describe("projectStreamTurns settings transition boundaries", () => {
  it.each([
    { name: "model change", second: { ...BASE, modelId: "gpt-5.4" }, expected: true },
    { name: "thinkingLevel change", second: { ...BASE, thinkingLevel: "xhigh" }, expected: true },
    { name: "thinkingLevel removed", second: { harness: "codex", provider: "openai", modelId: "gpt-5.2" }, expected: true },
    { name: "harness change", second: { ...BASE, harness: "pi" }, expected: true },
    { name: "known provider change", second: { ...BASE, provider: "azure" }, expected: true },
    { name: "permissionMode-only change", second: { ...BASE, permissionMode: "full_access" }, expected: false },
    { name: "serviceTier-only change", second: { ...BASE, serviceTier: "ultrafast" }, expected: false },
    { name: "omitted provider on same model", second: { harness: "codex", modelId: "gpt-5.2", thinkingLevel: "high" }, expected: false },
  ])("$name -> divider=$expected", ({ second, expected }) => {
    const turns = projectStreamTurns(
      makeEvents([...provenTurn("t1", BASE), ...provenTurn("t2", second)]),
      "root",
    );
    expect(
      Boolean(
        computeTurnSettingsTransition(turns[0].runtimeSettings, turns[1].runtimeSettings),
      ),
    ).toBe(expected);
  });

  it.each([
    { name: "missing runtimeSettings", mid: undefined as RuntimeSettings | undefined },
    { name: "launch only (stale process startup)", mid: { launch: BASE } as RuntimeSettings },
    {
      name: "partial session without modelId (agy race)",
      mid: { launch: BASE, observed: { permissionMode: "auto" }, scope: "session" } as RuntimeSettings,
    },
    {
      name: "ambiguous response without modelId",
      mid: {
        launch: BASE,
        observed: { harness: "pi" },
        scope: "response",
      } as RuntimeSettings,
    },
  ])("does not jump over intermediate turn or fabricate launch revert with $name", ({ mid }) => {
    const events = makeEvents([
      ...provenTurn("t1", BASE),
      { turnId: "t2", payload: { kind: "message", role: "user", text: "Middle" } },
      { turnId: "t2", payload: { kind: "turn", status: "completed", ...(mid ? { runtimeSettings: mid } : {}) } },
      ...provenTurn("t3", { ...BASE, modelId: "gpt-5.4" }),
    ]);

    const turns = projectStreamTurns(events, "root");
    expect(
      computeTurnSettingsTransition(turns[0].runtimeSettings, turns[1].runtimeSettings),
    ).toBeUndefined();
    expect(
      computeTurnSettingsTransition(turns[1].runtimeSettings, turns[2].runtimeSettings),
    ).toBeUndefined();
  });

  it("extracts effective turn settings for Codex (sent over stale thread), agy (session), and Pi (session -> response)", () => {
    // Codex live switch: sent overrides stale thread-scoped observed model and does not inherit stale thinkingLevel.
    const codexEvents = makeEvents([
      {
        turnId: "c1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
            sent: { modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
            observed: { modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
            scope: "thread",
          },
        },
      },
      {
        turnId: "c2",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
            sent: { modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
            observed: { modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
            scope: "thread",
          },
        },
      },
      {
        turnId: "c3",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
            sent: { modelId: "gpt-5-nano" },
            observed: { modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
            scope: "thread",
          },
        },
      },
    ]);
    const codexTurns = projectStreamTurns(codexEvents, "root");
    expect(computeTurnSettingsTransition(codexTurns[0].runtimeSettings, codexTurns[1].runtimeSettings)).toEqual({
      from: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
      to: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
    });
    expect(computeTurnSettingsTransition(codexTurns[1].runtimeSettings, codexTurns[2].runtimeSettings)).toEqual({
      from: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
      to: { harness: "codex", modelId: "gpt-5-nano" },
    });

    // agy live switch: session-scoped observed without harness inherits harness from launch on written evidence.
    const agyEvents = makeEvents([
      {
        turnId: "a1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "medium" },
            observed: { modelId: "gemini-neon", thinkingLevel: "medium" },
            scope: "session",
          },
        },
      },
      {
        turnId: "a2",
        payload: {
          kind: "message",
          role: "user",
          text: "Switch effort",
          deliveryAttemptId: "att-a2",
          deliveryState: "dispatching",
          inputMode: "send",
        },
      },
      {
        streamId: "",
        turnId: "a2",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-a2",
          deliveryEvidence: "written",
          runtimeSettings: {
            launch: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "medium" },
            observed: { modelId: "gemini-neon", thinkingLevel: "xhigh" },
            scope: "session",
          },
        },
      },
    ]);
    const agyTurns = projectStreamTurns(agyEvents, "root");
    expect(computeTurnSettingsTransition(agyTurns[0].runtimeSettings, agyTurns[1].runtimeSettings)).toEqual({
      from: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "medium" },
      to: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "xhigh" },
    });

    // Pi live switch + unchanged follow-up: session snapshot matches response split so no flicker occurs.
    const piEvents = makeEvents([
      {
        turnId: "p1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "low" },
            scope: "response",
          },
        },
      },
      {
        turnId: "p2",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
            sent: { harness: "pi", modelId: "anthropic/claude-sonnet-4", thinkingLevel: "high" },
            observed: { harness: "pi", provider: "anthropic", modelId: "claude-sonnet-4", thinkingLevel: "high" },
            scope: "session",
          },
        },
      },
      {
        turnId: "p3",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
            observed: { harness: "pi", provider: "anthropic", modelId: "claude-sonnet-4", thinkingLevel: "high" },
            scope: "session",
          },
        },
      },
    ]);
    const piTurns = projectStreamTurns(piEvents, "root");
    expect(computeTurnSettingsTransition(piTurns[0].runtimeSettings, piTurns[1].runtimeSettings)).toEqual({
      from: { harness: "pi", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "low" },
      to: { harness: "pi", provider: "anthropic", modelId: "claude-sonnet-4", thinkingLevel: "high" },
    });
    expect(computeTurnSettingsTransition(piTurns[1].runtimeSettings, piTurns[2].runtimeSettings)).toBeUndefined();
  });

  it("normalizes Pi composite sent vs split observed and keeps thinking stable when message_end omits thinkingLevel", () => {
    // 1. Composite sent ("openai/gpt-5.2") matches split observed ({ provider: "openai", modelId: "gpt-5.2" }).
    const compositeVsSplit = makeEvents([
      {
        turnId: "p1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "low" },
            scope: "response",
          },
        },
      },
      {
        turnId: "p2",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
            sent: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
          },
        },
      },
      {
        turnId: "p3",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5.2", thinkingLevel: "low" },
            sent: { harness: "pi", modelId: "azure/gpt-5.2", thinkingLevel: "low" },
          },
        },
      },
    ]);
    const cvTurns = projectStreamTurns(compositeVsSplit, "root");
    expect(computeTurnSettingsTransition(cvTurns[0].runtimeSettings, cvTurns[1].runtimeSettings)).toBeUndefined();
    expect(computeTurnSettingsTransition(cvTurns[1].runtimeSettings, cvTurns[2].runtimeSettings)).toEqual({
      from: { harness: "pi", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "low" },
      to: { harness: "pi", provider: "azure", modelId: "gpt-5.2", thinkingLevel: "low" },
    });

    // 2. Pi model-only message_end (omitting thinkingLevel) preserves the turn's own session thinkingLevel
    //    when model matches, so unchanged follow-ups do not flicker and thinking switches persist after completion.
    const modelOnlyEvents = makeEvents([
      {
        turnId: "m1",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5", thinkingLevel: "low" },
            scope: "session",
          },
        },
      },
      {
        turnId: "m1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5" },
            scope: "response",
          },
        },
      },
      {
        turnId: "m2",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5", thinkingLevel: "low" },
            scope: "session",
          },
        },
      },
      {
        turnId: "m3",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            sent: { harness: "pi", thinkingLevel: "high" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5", thinkingLevel: "high" },
            scope: "session",
          },
        },
      },
      {
        turnId: "m3",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            sent: { harness: "pi", thinkingLevel: "high" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5" },
            scope: "response",
          },
        },
      },
      // Mismatched response model must NOT inherit start-time sessionObserved or thinking-only sent.
      {
        turnId: "m4",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            sent: { harness: "pi", thinkingLevel: "high" },
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5", thinkingLevel: "high" },
            scope: "session",
          },
        },
      },
      {
        turnId: "m4",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "pi", modelId: "openai/gpt-5", thinkingLevel: "low" },
            sent: { harness: "pi", thinkingLevel: "high" },
            observed: { harness: "pi", provider: "actual", modelId: "other-model" },
            scope: "response",
          },
        },
      },
    ]);
    const moTurns = projectStreamTurns(modelOnlyEvents, "root");
    // TurnSettingsPanel honesty stays intact: response without thinkingLevel is still NOT fully proven.
    expect(extractProvenResponseSettings(moTurns[0].runtimeSettings)).toBeUndefined();
    // Unchanged m2 does not flicker.
    expect(computeTurnSettingsTransition(moTurns[0].runtimeSettings, moTurns[1].runtimeSettings)).toBeUndefined();
    // Thinking-only switch m1 -> m3 persists even after m3 completes without thinkingLevel in message_end.
    expect(computeTurnSettingsTransition(moTurns[1].runtimeSettings, moTurns[2].runtimeSettings)).toEqual({
      from: { harness: "pi", provider: "openai", modelId: "gpt-5", thinkingLevel: "low" },
      to: { harness: "pi", provider: "openai", modelId: "gpt-5", thinkingLevel: "high" },
    });
    // m4 observed a different model -> does not carry over "high" from openai/gpt-5.
    expect(extractEffectiveTurnSettings(moTurns[3].runtimeSettings)).toEqual({
      harness: "pi",
      provider: "actual",
      modelId: "other-model",
    });

    // 3. In scope: "session", sent.thinkingLevel from a mismatched sent.modelId is NOT merged onto observed.modelId.
    expect(
      extractEffectiveTurnSettings({
        settings: {
          launch: { harness: "pi", modelId: "openai/gpt-5" },
          sent: { harness: "pi", modelId: "openai/old-model", thinkingLevel: "high" },
          observed: { harness: "pi", provider: "openai", modelId: "gpt-5" },
          scope: "session",
        },
        final: false,
        seq: 10,
      }),
    ).toEqual({
      harness: "pi",
      provider: "openai",
      modelId: "gpt-5",
    });
  });

  it("builds handoff transitions with thinking fallback, target matching (including omitted toThinkingLevel), and displayName formatting", () => {
    const prevEffective = extractEffectiveTurnSettings({
      settings: {
        launch: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "xhigh" },
        observed: { modelId: "gemini-neon", thinkingLevel: "xhigh" },
        scope: "session",
      },
      final: true,
      seq: 2,
    });
    const legacyHandoff = buildHandoffTransition(
      {
        kind: "handoff",
        fromHarness: "agy",
        toHarness: "codex",
        fromModelId: "gemini-neon",
        toModelId: "gpt-6.3-astra",
        toThinkingLevel: "persistent",
        strategy: "full",
      },
      prevEffective,
    );
    expect(legacyHandoff).toEqual({
      from: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "xhigh" },
      to: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
    });
    // Prefer the previous actually executed turn over an unexecuted PATCH recorded in payload.from*.
    const patchedBeforeHandoff = buildHandoffTransition(
      {
        kind: "handoff",
        fromHarness: "agy",
        toHarness: "codex",
        fromModelId: "gemini-pro-patched",
        fromThinkingLevel: "low",
        toModelId: "gpt-6.3-astra",
        toThinkingLevel: "persistent",
        strategy: "full",
      },
      prevEffective,
    );
    expect(patchedBeforeHandoff).toEqual({
      from: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "xhigh" },
      to: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
    });
    // Without a preceding executed turn on fromHarness, payload.from* is used verbatim.
    expect(
      buildHandoffTransition({
        kind: "handoff",
        fromHarness: "agy",
        toHarness: "codex",
        fromModelId: "gemini-pro",
        fromThinkingLevel: "medium",
        toModelId: "gpt-6.3-astra",
        toThinkingLevel: "persistent",
        strategy: "full",
      }),
    ).toEqual({
      from: { harness: "agy", modelId: "gemini-pro", thinkingLevel: "medium" },
      to: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
    });
    const piHandoff = buildHandoffTransition({
      kind: "handoff",
      fromHarness: "agy",
      toHarness: "pi",
      fromModelId: "gemini-neon",
      toModelId: "openai/gpt-5.4",
      strategy: "full",
    });
    expect(piHandoff.to).toEqual({
      harness: "pi",
      provider: "openai",
      modelId: "gpt-5.4",
    });
    // Omitted toThinkingLevel matches a target turn running with runtime default thinkingLevel.
    expect(
      matchesHandoffTarget(
        piHandoff.to,
        extractEffectiveTurnSettings({
          settings: {
            observed: { harness: "pi", provider: "openai", modelId: "gpt-5.4", thinkingLevel: "high" },
            scope: "session",
          },
          final: false,
          seq: 5,
        }),
      ),
    ).toBe(true);
    // Target turn omitting thinkingLevel (old Pi node / agy without thought_level) does not trigger a duplicate divider.
    expect(
      matchesHandoffTarget(
        { harness: "pi", provider: "openai", modelId: "gpt-5.4", thinkingLevel: "high" },
        { harness: "pi", provider: "openai", modelId: "gpt-5.4" },
      ),
    ).toBe(true);
    // Explicit toThinkingLevel mismatch triggers a follow-up transition.
    expect(
      matchesHandoffTarget(
        { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "low" },
        { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "high" },
      ),
    ).toBe(false);
    expect(
      formatTransitionModel(
        { harness: "codex", modelId: "gpt-6.3-astra" },
        [
          {
            harness: "codex",
            availability: "ready",
            models: [{ id: "gpt-6.3-astra", displayName: "GPT-6.3-Astra" }],
            permissionModes: [],
            supportsSteer: true,
            supportsThinking: true,
            supportsNativeResume: true,
            supportsSubagents: true,
            dialogAnswerMode: "protocol_acked",
          },
        ],
      ),
    ).toBe("GPT-6.3-Astra");
  });

  it("keeps one transition on duplicate completion and preserves child stream snapshots", () => {
    const events = makeEvents([
      ...provenTurn("t5", BASE),
      ...provenTurn("t6", { ...BASE, modelId: "gpt-5.4" }),
      {
        turnId: "t6",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: { observed: { ...BASE, modelId: "gpt-5.4" }, scope: "response" },
        },
      },
      { payload: { kind: "session", action: "updated" } },
      {
        streamId: "child-1",
        turnId: "ct1",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: { observed: { harness: "pi", modelId: "sonnet-4", thinkingLevel: "low" }, scope: "response" },
        },
      },
      {
        streamId: "child-1",
        turnId: "ct2",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: { observed: { harness: "pi", modelId: "opus-4", thinkingLevel: "high" }, scope: "response" },
        },
      },
    ]);

    const rootTurns = projectStreamTurns(events, "root");
    expect(rootTurns).toHaveLength(2);
    const transition = computeTurnSettingsTransition(
      rootTurns[0].runtimeSettings,
      rootTurns[1].runtimeSettings,
    );
    expect(transition?.from.modelId).toBe("gpt-5.2");
    expect(transition?.to.modelId).toBe("gpt-5.4");

    const childTurns = projectStreamTurns(events, "child-1");
    expect(childTurns).toHaveLength(2);
    expect(extractProvenResponseSettings(childTurns[0].runtimeSettings)?.modelId).toBe("sonnet-4");
    expect(extractProvenResponseSettings(childTurns[1].runtimeSettings)?.modelId).toBe("opus-4");
  });
});
