import { describe, expect, it } from "vitest";
import type {
  ExecutionSettings,
  RuntimeSettings,
  StreamEvent,
} from "../../gen/client.js";
import {
  computeTurnSettingsTransition,
  extractProvenResponseSettings,
  formatExecutionModel,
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
    expect(
      computeTurnSettingsTransition(turns[0].runtimeSettings, turns[1].runtimeSettings),
    ).toBeUndefined();
  });

  it("never builds a divider from a preliminary start snapshot and never rolls back a final snapshot", () => {
    const events = makeEvents([
      ...provenTurn("t1", BASE),
      { turnId: "t2", payload: { kind: "message", role: "user", text: "Started only" } },
      {
        turnId: "t2",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            observed: { ...BASE, modelId: "gpt-5.4" },
            scope: "response",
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
    ).toBeUndefined();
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
    expect(
      computeTurnSettingsTransition(turns[0].runtimeSettings, turns[2].runtimeSettings),
    ).toBeUndefined();
  });
});

describe("projectStreamTurns settings transition boundaries", () => {
  it.each([
    { name: "model change", second: { ...BASE, modelId: "gpt-5.4" }, expected: true },
    { name: "thinkingLevel change", second: { ...BASE, thinkingLevel: "xhigh" }, expected: true },
    { name: "harness change", second: { ...BASE, harness: "pi" }, expected: true },
    { name: "known provider change", second: { ...BASE, provider: "azure" }, expected: true },
    { name: "permissionMode-only change", second: { ...BASE, permissionMode: "full_access" }, expected: false },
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
    { name: "thread scope", mid: { observed: BASE, scope: "thread" } as RuntimeSettings },
    { name: "session scope", mid: { observed: BASE, scope: "session" } as RuntimeSettings },
    { name: "launch only", mid: { launch: BASE } as RuntimeSettings },
    { name: "incomplete response", mid: { observed: { harness: "codex", modelId: "gpt-5.2" }, scope: "response" } as RuntimeSettings },
  ])("does not jump over intermediate turn with $name", ({ mid }) => {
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
