import { describe, expect, it } from "vitest";
import {
  captureSavedSessionSettings,
  compareSavedWithLaunch,
  findLastTurnLaunchSettings,
  formatSavedSettingsRows,
  sameSavedSessionSettings,
} from "../sessionRuntimeSettings.js";
import type { Capabilities } from "../../gen/client.js";
import type { XRayTurn } from "../xray.js";

describe("sessionRuntimeSettings", () => {
  it("compares only saved settings against the latest root turn launch without false divergence from thread observed settings", () => {
    const turns = [
      {
        id: "t1",
        runtimeSettings: {
          final: true,
          seq: 2,
          settings: {
            scope: "thread",
            launch: {
              harness: "codex",
              modelId: "qa-model",
              thinkingLevel: "medium",
              permissionMode: "workspace-write",
            },
            sent: {
              harness: "codex",
              modelId: "qa-model",
              thinkingLevel: "medium",
            },
            observed: {
              harness: "codex",
              modelId: "reported-by-thread",
              thinkingLevel: "low",
            },
          },
        },
      },
      {
        id: "t2",
        runtimeSettings: {
          final: true,
          seq: 5,
          settings: {
            scope: "thread",
            observed: {
              harness: "codex",
              modelId: "reported-by-thread",
              thinkingLevel: "low",
            },
          },
        },
      },
    ] as unknown as XRayTurn[];

    const launch = findLastTurnLaunchSettings(turns);
    expect(launch?.modelId).toBe("qa-model");

    const same = compareSavedWithLaunch(
      {
        modelId: "qa-model",
        thinkingLevel: "medium",
        permissionMode: "workspace-write",
      },
      launch,
    );
    expect(same.hasLaunch).toBe(true);
    expect(same.comparedCount).toBe(3);
    expect(same.differences).toEqual([]);
  });

  it("reports direct launch differences and omits missing fields without guessing", () => {
    const missing = compareSavedWithLaunch(
      { modelId: "qa-model", thinkingLevel: "high", permissionMode: "full-access" },
      null,
    );
    expect(missing).toEqual({ hasLaunch: false, comparedCount: 0, differences: [] });

    const partial = compareSavedWithLaunch(
      { modelId: "qa-model-v2", thinkingLevel: undefined, permissionMode: "full-access" },
      { harness: "codex", modelId: "qa-model", thinkingLevel: "medium" },
    );
    expect(partial.comparedCount).toBe(1);
    expect(partial.differences).toEqual([
      {
        field: "modelId",
        label: "Модель",
        savedValue: "qa-model-v2",
        launchValue: "qa-model",
      },
    ]);
  });

  it("detects address or saved-settings changes on confirmation snapshots", () => {
    const base = captureSavedSessionSettings("node-1", {
      id: "s1",
      harness: "codex",
      modelId: "qa-model",
      thinkingLevel: "medium",
      permissionMode: "workspace-write",
    });
    const identical = captureSavedSessionSettings("node-1", {
      id: "s1",
      harness: "codex",
      modelId: "qa-model",
      thinkingLevel: "medium",
      permissionMode: "workspace-write",
    });
    const changedThinking = captureSavedSessionSettings("node-1", {
      id: "s1",
      harness: "codex",
      modelId: "qa-model",
      thinkingLevel: "high",
      permissionMode: "workspace-write",
    });
    const changedSession = captureSavedSessionSettings("node-1", {
      id: "s2",
      harness: "codex",
      modelId: "qa-model",
      thinkingLevel: "medium",
      permissionMode: "workspace-write",
    });

    expect(sameSavedSessionSettings(base, identical)).toBe(true);
    expect(sameSavedSessionSettings(base, changedThinking)).toBe(false);
    expect(sameSavedSessionSettings(base, changedSession)).toBe(false);
  });

  it("compares and formats serviceTier only when present", () => {
    const caps: Capabilities = {
      harness: "codex",
      models: [
        {
          id: "gpt-6.2-sol",
          displayName: "GPT-6.2-Sol",
          serviceTiers: [
            { id: "priority", name: "Fast", description: "2x speed" },
            { id: "ultrafast", name: "Ultrafast", description: "Fastest" },
          ],
        },
      ],
      permissionModes: ["on-request"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "written_to_stdin",
    };

    const diff = compareSavedWithLaunch(
      {
        modelId: "gpt-6.2-sol",
        thinkingLevel: "high",
        serviceTier: "ultrafast",
        permissionMode: "on-request",
      },
      {
        harness: "codex",
        modelId: "gpt-6.2-sol",
        thinkingLevel: "high",
        serviceTier: "default",
        permissionMode: "on-request",
      },
      caps,
    );
    expect(diff.comparedCount).toBe(4);
    expect(diff.differences).toEqual([
      {
        field: "serviceTier",
        label: "Скорость",
        savedValue: "Ultrafast (ultrafast)",
        launchValue: "Стандарт (default)",
      },
    ]);

    // Missing serviceTier on either side is omitted from comparison without guessing.
    const omitted = compareSavedWithLaunch(
      {
        modelId: "gpt-6.2-sol",
        thinkingLevel: "high",
        serviceTier: "priority",
        permissionMode: "on-request",
      },
      {
        harness: "codex",
        modelId: "gpt-6.2-sol",
        thinkingLevel: "high",
        permissionMode: "on-request",
      },
      caps,
    );
    expect(omitted.comparedCount).toBe(3);
    expect(omitted.differences).toEqual([]);

    // Nodes supporting live turn settings ignore model/thinking/serviceTier divergence
    // and only flag permissionMode as requiring a process restart.
    const liveOnlyModelChange = compareSavedWithLaunch(
      {
        modelId: "openai/gpt-6-astra",
        thinkingLevel: "high",
        serviceTier: "ultrafast",
        permissionMode: "on-request",
      },
      {
        harness: "codex",
        modelId: "gpt-6.2-sol",
        thinkingLevel: "low",
        serviceTier: "default",
        permissionMode: "on-request",
      },
      caps,
      { liveTurnSettings: true },
    );
    expect(liveOnlyModelChange.hasLaunch).toBe(true);
    expect(liveOnlyModelChange.comparedCount).toBe(1);
    expect(liveOnlyModelChange.differences).toEqual([]);

    const liveWithPermissionChange = compareSavedWithLaunch(
      {
        modelId: "openai/gpt-6-astra",
        thinkingLevel: "high",
        serviceTier: "ultrafast",
        permissionMode: "full-access",
      },
      {
        harness: "codex",
        modelId: "gpt-6.2-sol",
        thinkingLevel: "low",
        serviceTier: "default",
        permissionMode: "on-request",
      },
      caps,
      { liveTurnSettings: true },
    );
    expect(liveWithPermissionChange.differences.map((d) => d.field)).toEqual(["permissionMode"]);

    const withTier = captureSavedSessionSettings("node-1", {
      id: "s1",
      harness: "codex",
      modelId: "gpt-6.2-sol",
      thinkingLevel: "high",
      serviceTier: "priority",
      permissionMode: "on-request",
    });
    const withDefaultTier = captureSavedSessionSettings("node-1", {
      id: "s1",
      harness: "codex",
      modelId: "gpt-6.2-sol",
      thinkingLevel: "high",
      serviceTier: "default",
      permissionMode: "on-request",
    });
    const withoutTier = captureSavedSessionSettings("node-1", {
      id: "s1",
      harness: "codex",
      modelId: "gpt-6.2-sol",
      thinkingLevel: "high",
      permissionMode: "on-request",
    });
    expect(sameSavedSessionSettings(withTier, withDefaultTier)).toBe(false);
    expect(formatSavedSettingsRows(withTier, caps).find((r) => r.field === "serviceTier")).toEqual({
      field: "serviceTier",
      label: "Скорость",
      value: "Fast (priority)",
    });
    expect(formatSavedSettingsRows(withoutTier, caps).find((r) => r.field === "serviceTier")).toBeUndefined();
  });
});
