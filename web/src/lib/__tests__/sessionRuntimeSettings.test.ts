import { describe, expect, it } from "vitest";
import {
  captureSavedSessionSettings,
  compareSavedWithLaunch,
  findLastTurnLaunchSettings,
  sameSavedSessionSettings,
} from "../sessionRuntimeSettings.js";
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
});
