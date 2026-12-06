import { describe, expect, it } from "vitest";
import type { Capabilities, NodeInfo } from "../../gen/client.js";
import { createEmptyFirstSendDraft } from "../firstSendState.js";
import {
  formatNodeDisplayName,
  formatProjectsSummary,
  hasDuplicateProjectBasename,
  needsCapabilityReconcile,
  pickInitialDraftNodeId,
  shouldShowNodePicker,
} from "../firstSendTarget.js";

function makeNode(
  nodeId: string,
  name: string,
  state: NodeInfo["state"] = "online",
): NodeInfo {
  return {
    nodeId,
    name,
    role: "node",
    state,
    capabilities: [],
  };
}

const CAP_CODEX: Capabilities = {
  harness: "codex",
  models: [
    { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
    { id: "gpt-5.2", displayName: "GPT-5.2", thinkingLevels: ["medium"] },
  ],
  supportsThinking: true,
  supportsSteer: true,
  supportsNativeResume: false,
  supportsSubagents: true,
  dialogAnswerMode: "protocol_acked",
  permissionModes: ["workspace-write", "full-access"],
};

const CAP_EMPTY_MODELS: Capabilities = {
  ...CAP_CODEX,
  harness: "pi",
  models: [],
  supportsThinking: false,
  permissionModes: ["default"],
};

describe("firstSendTarget helpers", () => {
  it("picks initial node preferring online local node, then online remote, then sole offline node", () => {
    const localOffline = makeNode("n-local", "Mac", "offline");
    const remoteOnline = makeNode("n-vm", "VM", "online");
    expect(pickInitialDraftNodeId([], null)).toBeNull();
    expect(pickInitialDraftNodeId([localOffline, remoteOnline], "n-local")).toBe("n-vm");
    expect(pickInitialDraftNodeId([localOffline], "n-local")).toBe("n-local");
    expect(
      pickInitialDraftNodeId([makeNode("n-local", "Mac", "online"), remoteOnline], "n-local"),
    ).toBe("n-local");
  });

  it("hides node picker only for a single online matching node", () => {
    const online = makeNode("n-1", "Mac", "online");
    const offline = makeNode("n-1", "Mac", "offline");
    const other = makeNode("n-2", "VM", "online");

    expect(shouldShowNodePicker([online], "n-1", null)).toBe(false);
    expect(shouldShowNodePicker([online], null, null)).toBe(false);
    expect(shouldShowNodePicker([offline], "n-1", null)).toBe(true);
    expect(shouldShowNodePicker([online], "n-missing", null)).toBe(true);
    expect(shouldShowNodePicker([online], "n-1", "n-other")).toBe(true);
    expect(shouldShowNodePicker([online, other], "n-1", null)).toBe(true);
    expect(shouldShowNodePicker([], null, null)).toBe(true);
  });

  it("disambiguates duplicate node names by nodeId", () => {
    const a = makeNode("node-alpha-1", "Office Mac");
    const b = makeNode("node-beta-2", "Office Mac");
    const c = makeNode("node-gamma-3", "Home VM");

    expect(formatNodeDisplayName(c, [a, b, c])).toBe("Home VM");
    expect(formatNodeDisplayName(a, [a, b, c])).toBe("Office Mac (node-alpha-1)");
    expect(formatNodeDisplayName(b, [a, b, c])).toBe("Office Mac (node-beta-2)");
  });

  it("preserves valid user capability choices and reconciles only missing or invalid ones", () => {
    const empty = createEmptyFirstSendDraft();
    expect(needsCapabilityReconcile(empty, [CAP_CODEX])).toBe(true);

    const validChoice = {
      ...empty,
      harness: "codex",
      modelId: "gpt-5.2",
      thinkingLevel: "medium",
      permissionMode: "full-access",
    };
    expect(needsCapabilityReconcile(validChoice, [CAP_CODEX])).toBe(false);

    const removedModel = { ...validChoice, modelId: "removed-model" };
    expect(needsCapabilityReconcile(removedModel, [CAP_CODEX])).toBe(true);

    const emptyCatalogValid = {
      ...empty,
      harness: "pi",
      modelId: null,
      thinkingLevel: null,
      permissionMode: "default",
    };
    expect(needsCapabilityReconcile(emptyCatalogValid, [CAP_EMPTY_MODELS])).toBe(false);
  });

  it("formats compact project summaries and detects duplicate basenames", () => {
    expect(formatProjectsSummary([])).toBe("Выбрать проект");
    expect(formatProjectsSummary(["/srv/zavod"])).toBe("zavod");
    expect(formatProjectsSummary(["/srv/zavod", "/srv/docs"])).toBe("zavod +1");

    const paths = ["/work/a/app", "/work/b/app", "/work/c/docs"];
    expect(hasDuplicateProjectBasename("/work/a/app", paths)).toBe(true);
    expect(hasDuplicateProjectBasename("/work/c/docs", paths)).toBe(false);
  });
});
