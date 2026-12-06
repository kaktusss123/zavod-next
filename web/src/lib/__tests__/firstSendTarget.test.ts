import { describe, expect, it } from "vitest";
import type { Capabilities, NodeInfo } from "../../gen/client.js";
import {
  createEmptyFirstSendDraft,
  findDraftCapabilityConflicts,
  isElevatedPermissionMode,
  populateMissingDraftCapabilities,
  reconcileDraftWithCapabilities,
} from "../firstSendState.js";
import {
  describePermissionMode,
  formatNodeDisplayName,
  formatProjectsSummary,
  getPermissionModeMeta,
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
  it("picks initial node only from a confirmed catalog with localNodeId, preferring online local then online remote then sole offline", () => {
    const localOffline = makeNode("n-local", "Mac", "offline");
    const localOnline = makeNode("n-local", "Mac", "online");
    const remoteOnline = makeNode("n-vm", "VM", "online");
    expect(pickInitialDraftNodeId([], null)).toBeNull();
    expect(pickInitialDraftNodeId([remoteOnline], null, false)).toBeNull();
    expect(pickInitialDraftNodeId([remoteOnline], "n-local", true)).toBeNull();
    expect(pickInitialDraftNodeId([localOnline, remoteOnline], "n-local", false)).toBeNull();
    expect(pickInitialDraftNodeId([localOffline, remoteOnline], "n-local", true)).toBe("n-vm");
    expect(pickInitialDraftNodeId([localOffline], "n-local", true)).toBe("n-local");
    expect(pickInitialDraftNodeId([localOnline, remoteOnline], "n-local", true)).toBe("n-local");
  });

  it("hides node picker only for a confirmed single online matching node", () => {
    const online = makeNode("n-1", "Mac", "online");
    const offline = makeNode("n-1", "Mac", "offline");
    const other = makeNode("n-2", "VM", "online");

    expect(shouldShowNodePicker([online], "n-1", null, true)).toBe(false);
    expect(shouldShowNodePicker([online], null, "n-1", true)).toBe(false);
    expect(shouldShowNodePicker([online], null, null, true)).toBe(true);
    expect(shouldShowNodePicker([online], "n-1", null, false)).toBe(true);
    expect(shouldShowNodePicker([offline], "n-1", null, true)).toBe(true);
    expect(shouldShowNodePicker([online], "n-missing", null, true)).toBe(true);
    expect(shouldShowNodePicker([online], "n-1", "n-other", true)).toBe(true);
    expect(shouldShowNodePicker([online, other], "n-1", null, true)).toBe(true);
    expect(shouldShowNodePicker([], null, null, true)).toBe(true);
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

  it("formats compact project summaries, marks trailing spaces, and detects duplicate basenames", () => {
    expect(formatProjectsSummary([])).toBe("Выбрать проект");
    expect(formatProjectsSummary(["/srv/zavod"])).toBe("zavod");
    expect(formatProjectsSummary(["/srv/zavod", "/srv/docs"])).toBe("zavod +1");
    expect(formatProjectsSummary(["/a "])).toBe("a␣");

    const paths = ["/work/a/app", "/work/b/app", "/work/c/docs", "/a", "/a "];
    expect(hasDuplicateProjectBasename("/work/a/app", paths)).toBe(true);
    expect(hasDuplicateProjectBasename("/work/c/docs", paths)).toBe(false);
    expect(hasDuplicateProjectBasename("/a ", paths)).toBe(true);
  });

  it("produces distinct display labels for duplicate node names sharing a UUIDv7 prefix", () => {
    const sharedPrefix = "01945f2a-1234-7000-8000-";
    const nodes = Array.from({ length: 9 }, (_, i) =>
      makeNode(`${sharedPrefix}00000000000${i + 1}`, "Work Mac"),
    );
    const labels = nodes.map((n) => formatNodeDisplayName(n, nodes));
    expect(new Set(labels).size).toBe(9);
    for (const label of labels) {
      expect(label).toMatch(/^Work Mac \(…[0-9a-f]{8}\)$/);
    }
  });

  it("classifies real permission modes honestly by value and treats never as elevated full access", () => {
    expect(isElevatedPermissionMode("never")).toBe(true);
    expect(getPermissionModeMeta("never").elevated).toBe(true);
    expect(getPermissionModeMeta("never").label).toBe("Полный доступ");

    // on-request and untrusted must not be misrepresented as read-only
    for (const mode of ["on-request", "untrusted"]) {
      expect(isElevatedPermissionMode(mode)).toBe(false);
      expect(getPermissionModeMeta(mode).elevated).toBe(false);
      expect(describePermissionMode(mode).toLowerCase()).not.toContain("только чтение");
    }

    // agy modes remain non-elevated without invented guarantees
    for (const mode of ["default", "accept-edits", "auto", "plan"]) {
      expect(isElevatedPermissionMode(mode)).toBe(false);
      expect(getPermissionModeMeta(mode).elevated).toBe(false);
    }

    // Reconcile and initial population never implicitly select "never"
    const neverOnly: Capabilities = {
      ...CAP_CODEX,
      permissionModes: ["never"],
    };
    const reconciled = reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [neverOnly]);
    expect(reconciled.permissionMode).toBeNull();
    const populated = populateMissingDraftCapabilities(createEmptyFirstSendDraft(), [neverOnly]);
    expect(populated.permissionMode).toBeNull();
  });

  it("keeps disappeared model/permission selections intact and reports explicit conflicts instead of silent substitution", () => {
    const draft = {
      ...createEmptyFirstSendDraft(),
      harness: "codex",
      modelId: "gpt-5.4",
      thinkingLevel: "high",
      permissionMode: "on-request",
    };
    const reducedCaps: Capabilities[] = [
      {
        ...CAP_CODEX,
        models: [{ id: "gpt-5.2", displayName: "GPT-5.2", thinkingLevels: ["medium"] }],
        permissionModes: ["untrusted", "never"],
      },
    ];

    const synced = populateMissingDraftCapabilities(draft, reducedCaps);
    expect(synced.modelId).toBe("gpt-5.4");
    expect(synced.permissionMode).toBe("on-request");

    const conflicts = findDraftCapabilityConflicts(synced, reducedCaps);
    expect(conflicts.length).toBe(2);
    expect(conflicts.join(" ")).toContain("gpt-5.4");
    expect(conflicts.join(" ")).toContain("on-request");
  });
});
