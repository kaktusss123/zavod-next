import { describe, expect, it } from "vitest";
import type { Capabilities, NodeInfo } from "../../gen/client.js";
import { getExecutorAccentClass, getExecutorIconUrl } from "../executors.js";
import {
  createEmptyFirstSendDraft,
  findDraftCapabilityConflicts,
  populateMissingDraftCapabilities,
  reconcileDraftWithCapabilities,
  resolveThinkingLevelForModel,
  validateLaunchDraft,
} from "../firstSendState.js";
import {
  formatNodeDisplayName,
  formatProjectsSummary,
  hasDuplicateProjectBasename,
  pickInitialDraftNodeId,
  shouldShowNodePicker,
} from "../firstSendTarget.js";
import {
  getPermissionModeKind,
  getPermissionModeMeta,
  hasPermissionModeMetadataConflict,
  pickDefaultPermissionMode,
} from "../permissionModes.js";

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
  permissionModes: ["on-request", "untrusted", "never"],
  permissionModeKinds: {
    "on-request": "workspace_on_request",
    untrusted: "workspace_untrusted",
    never: "unrestricted",
  },
};

describe("firstSendTarget helpers", () => {
  it("applies node new-session defaults only to an empty or unavailable draft selection", () => {
    const capPi: Capabilities = {
      ...CAP_CODEX,
      harness: "pi",
      models: [
        { id: "haiku", displayName: "Haiku", thinkingLevels: ["off", "low"] },
        { id: "sonnet", displayName: "Sonnet", thinkingLevels: ["off", "high"] },
      ],
    };
    const caps = [{ ...CAP_CODEX, availability: "ready" as const }, capPi];
    const defaults = { harness: "pi", modelId: "sonnet", thinkingLevel: "high" };
    const empty = { ...createEmptyFirstSendDraft(), nodeId: "office" };

    for (const result of [
      reconcileDraftWithCapabilities(empty, caps, undefined, defaults),
      populateMissingDraftCapabilities(empty, caps, undefined, defaults),
    ]) {
      expect([result.harness, result.modelId, result.thinkingLevel]).toEqual(["pi", "sonnet", "high"]);
    }

    // An unavailable draft harness falls back to the defaults.
    const gone = reconcileDraftWithCapabilities({ ...empty, harness: "agy" }, caps, undefined, defaults);
    expect([gone.harness, gone.modelId]).toEqual(["pi", "sonnet"]);

    // Explicit harness, model and thinking level are never replaced.
    const explicitHarness = reconcileDraftWithCapabilities({ ...empty, harness: "codex" }, caps, undefined, defaults);
    expect([explicitHarness.harness, explicitHarness.modelId]).toEqual(["codex", "gpt-5.4"]);
    const explicitModel = reconcileDraftWithCapabilities(
      { ...empty, harness: "pi", modelId: "haiku", thinkingLevel: "low" },
      caps,
      undefined,
      defaults,
    );
    expect([explicitModel.modelId, explicitModel.thinkingLevel]).toEqual(["haiku", "low"]);
    const explicitLevel = populateMissingDraftCapabilities(
      { ...empty, harness: "pi", thinkingLevel: "off" },
      caps,
      undefined,
      defaults,
    );
    expect([explicitLevel.modelId, explicitLevel.thinkingLevel]).toEqual(["sonnet", "off"]);

    // Defaults that are not launchable or not advertised are ignored.
    const broken = reconcileDraftWithCapabilities(
      empty,
      [caps[0]!, { ...capPi, availability: "missing" }],
      undefined,
      defaults,
    );
    expect(broken.harness).toBe("codex");
    const unknownModel = reconcileDraftWithCapabilities(
      empty,
      caps,
      undefined,
      { harness: "pi", modelId: "retired", thinkingLevel: "ultra" },
    );
    expect([unknownModel.harness, unknownModel.modelId, unknownModel.thinkingLevel]).toEqual(["pi", "haiku", "off"]);
  });

  it("prefers ready harnesses and keeps an explicit selection through probe failures", () => {
    const node = makeNode("office", "Office");
    const draft = { ...createEmptyFirstSendDraft(), nodeId: node.nodeId, text: "hello" };
    const preferred = { ...CAP_CODEX, availability: "ready" as const };
    node.capabilities = [{ ...CAP_CODEX, harness: "pi", availability: "unverified" }, preferred];
    expect(populateMissingDraftCapabilities(draft, node.capabilities).harness).toBe("codex");
    const chosen = reconcileDraftWithCapabilities(draft, node.capabilities);
    for (const availability of ["unverified", "ready", undefined, "auth_required", "unavailable"] as const) {
      node.capabilities = [{ ...CAP_CODEX, availability }];
      expect(populateMissingDraftCapabilities(chosen, node.capabilities).harness).toBe("codex");
      expect(validateLaunchDraft(chosen, node, []).ok).toBe(
        availability !== "auth_required" && availability !== "unavailable",
      );
    }
  });

  it("picks initial node only from a confirmed catalog with localNodeId, preferring online local then online remote then sole offline", () => {
    const localOffline = makeNode("n-local", "Mac", "offline");
    const localOnline = makeNode("n-local", "Mac", "online");
    const remoteOnline = makeNode("n-vm", "VM", "online");
    expect(pickInitialDraftNodeId([], null)).toBeNull();
    expect(pickInitialDraftNodeId([remoteOnline], null)).toBeNull();
    expect(pickInitialDraftNodeId([remoteOnline], "n-local")).toBeNull();
    expect(pickInitialDraftNodeId([localOffline, remoteOnline], "n-local")).toBe("n-vm");
    expect(pickInitialDraftNodeId([localOffline], "n-local")).toBe("n-local");
    expect(pickInitialDraftNodeId([localOnline, remoteOnline], "n-local")).toBe("n-local");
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

  it("classifies permission modes strictly from permissionModeKinds with exact keys and safe defaults", () => {
    const codexKinds = CAP_CODEX.permissionModeKinds;
    expect(getPermissionModeMeta("never", codexKinds)).toMatchObject({
      label: "Полный доступ",
      elevated: true,
    });
    const onRequestMeta = getPermissionModeMeta("on-request", codexKinds);
    const untrustedMeta = getPermissionModeMeta("untrusted", codexKinds);
    expect(onRequestMeta.elevated).toBe(false);
    expect(untrustedMeta.elevated).toBe(false);
    expect(onRequestMeta.description).not.toBe(untrustedMeta.description);

    const agyCap: Capabilities = {
      ...CAP_CODEX,
      harness: "agy",
      permissionModes: ["auto", "full-readonly", "default", "plan", " auto ", "permissionModeKinds"],
      permissionModeKinds: {
        default: "manual",
        auto: "automatic",
        plan: "plan",
        permissionModeKinds: "manual",
      },
    };
    expect(getPermissionModeMeta("default", agyCap.permissionModeKinds).description).not.toContain("каждого");
    const autoMeta = getPermissionModeMeta("auto", agyCap.permissionModeKinds);
    expect(autoMeta).toMatchObject({ label: "Авто", elevated: true, warmAccent: false });
    expect(
      getPermissionModeMeta("full-access", { "full-access": "unrestricted" }),
    ).toMatchObject({ label: "Полный доступ", elevated: true, warmAccent: true });
    expect(autoMeta.description.toLowerCase()).not.toContain("полный доступ");
    expect(getPermissionModeMeta("plan", agyCap.permissionModeKinds)).toMatchObject({
      label: "План",
      elevated: false,
    });
    // Literal key named "permissionModeKinds" works without breaking lookup of sibling keys
    expect(getPermissionModeKind(agyCap.permissionModeKinds, "permissionModeKinds")).toBe("manual");
    expect(getPermissionModeKind(agyCap.permissionModeKinds, "auto")).toBe("automatic");

    // Exact names with spaces, unknown names, and prototype keys never inherit other modes' labels/rights
    for (const unknown of [" auto ", "full-readonly", "accept-edits", "toString", "constructor", "__proto__"]) {
      expect(getPermissionModeKind(agyCap.permissionModeKinds, unknown)).toBeNull();
      const meta = getPermissionModeMeta(unknown, agyCap.permissionModeKinds);
      expect(meta).toMatchObject({ label: unknown, elevated: false });
      expect(meta.description).toBe("Режим среды");
    }

    // Confirmed ordinary mode is preferred regardless of catalog ordering
    expect(pickDefaultPermissionMode(agyCap)).toEqual({ mode: "default", kind: "manual" });
    expect(reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [agyCap])).toMatchObject({
      permissionMode: "default",
      permissionModeKind: "manual",
    });

    // Without a confirmed ordinary mode (elevated/plan/unknown only or legacy node), no auto-pick and no empty bypass
    const noStandardCap: Capabilities = {
      ...agyCap,
      permissionModes: ["auto", "full-readonly", "plan"],
      permissionModeKinds: { auto: "automatic", plan: "plan" },
    };
    const legacyCap: Capabilities = { ...CAP_CODEX, permissionModeKinds: undefined };
    for (const cap of [noStandardCap, legacyCap]) {
      expect(pickDefaultPermissionMode(cap)).toBeNull();
      const rec = reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [cap]);
      expect(rec).toMatchObject({ permissionMode: null, permissionModeKind: null });
      expect(populateMissingDraftCapabilities(createEmptyFirstSendDraft(), [cap]).permissionMode).toBeNull();
      const node: NodeInfo = { ...makeNode("n-1", "Mac"), capabilities: [cap] };
      expect(validateLaunchDraft({ ...rec, nodeId: "n-1", text: "Hello" }, node, []).ok).toBe(false);
    }

    // Harness without permissionModes submits cleanly with permissionMode omitted
    const noModesCap: Capabilities = { ...CAP_CODEX, harness: "pi", permissionModes: [], permissionModeKinds: undefined };
    const noModesDraft = reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [noModesCap]);
    const noModesCheck = validateLaunchDraft(
      { ...noModesDraft, nodeId: "n-pi", text: "Run" },
      { ...makeNode("n-pi", "Mac"), capabilities: [noModesCap] },
      [],
    );
    expect(noModesCheck.ok).toBe(true);
    if (noModesCheck.ok) expect(noModesCheck.request).not.toHaveProperty("permissionMode");
  });

  it("carries over permission mode only on proven non-elevated match and flags metadata changes both ways", () => {
    const baseDraft = reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [CAP_CODEX]);
    expect(baseDraft).toMatchObject({ permissionMode: "on-request", permissionModeKind: "workspace_on_request" });

    expect(
      reconcileDraftWithCapabilities(
        { ...baseDraft, permissionMode: "untrusted", permissionModeKind: "workspace_untrusted" },
        [CAP_CODEX],
      ),
    ).toMatchObject({ permissionMode: "untrusted", permissionModeKind: "workspace_untrusted" });

    // Elevated mode is never carried over across switch
    expect(
      reconcileDraftWithCapabilities(
        { ...baseDraft, permissionMode: "never", permissionModeKind: "unrestricted" },
        [CAP_CODEX],
      ),
    ).toMatchObject({ permissionMode: "on-request", permissionModeKind: "workspace_on_request" });

    // Switch to legacy node without metadata clears selection; same-node metadata loss or gain blocks until re-picked
    const legacyCodex: Capabilities = { ...CAP_CODEX, permissionModeKinds: undefined };
    expect(reconcileDraftWithCapabilities(baseDraft, [legacyCodex])).toMatchObject({
      permissionMode: null,
      permissionModeKind: null,
    });
    expect(hasPermissionModeMetadataConflict("on-request", "workspace_on_request", legacyCodex)).toBe(true);
    expect(hasPermissionModeMetadataConflict("on-request", null, CAP_CODEX)).toBe(true);
    expect(findDraftCapabilityConflicts(baseDraft, [legacyCodex]).join(" ")).toContain("on-request");
    expect(
      validateLaunchDraft(
        { ...baseDraft, nodeId: "n-1", text: "Hi" },
        { ...makeNode("n-1", "Mac"), capabilities: [legacyCodex] },
        [],
      ).ok,
    ).toBe(false);
  });

  it("keeps disappeared model/permission selections intact and reports explicit conflicts instead of silent substitution", () => {
    const draft = {
      ...createEmptyFirstSendDraft(),
      harness: "codex",
      modelId: "gpt-5.4",
      thinkingLevel: "high",
      permissionMode: "on-request",
      permissionModeKind: "workspace_on_request" as const,
    };
    const reducedCaps: Capabilities[] = [
      {
        ...CAP_CODEX,
        models: [{ id: "gpt-5.2", displayName: "GPT-5.2", thinkingLevels: ["medium"] }],
        permissionModes: ["untrusted", "never"],
        permissionModeKinds: {
          untrusted: "workspace_untrusted",
          never: "unrestricted",
        },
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

  it("prefers native harness defaults for model, thinking level, and permission mode when advertised, while respecting explicit per-harness preferences", () => {
    const capWithDefaults: Capabilities = {
      ...CAP_CODEX,
      models: [
        { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "medium", "high"] },
        { id: "gpt-5.2", displayName: "GPT-5.2", thinkingLevels: ["low", "medium", "high"] },
      ],
      defaultModelId: "gpt-5.2",
      defaultThinkingLevel: "high",
      defaultPermissionMode: "untrusted",
    };

    const reconciled = reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [capWithDefaults]);
    expect(reconciled).toMatchObject({
      harness: "codex",
      modelId: "gpt-5.2",
      thinkingLevel: "high",
      permissionMode: "untrusted",
      permissionModeKind: "workspace_untrusted",
    });

    const populated = populateMissingDraftCapabilities(createEmptyFirstSendDraft(), [capWithDefaults]);
    expect(populated).toMatchObject({
      harness: "codex",
      modelId: "gpt-5.2",
      thinkingLevel: "high",
      permissionMode: "untrusted",
      permissionModeKind: "workspace_untrusted",
    });

    // Explicit per-harness preference overrides native defaultPermissionMode
    const withPref = reconcileDraftWithCapabilities(
      createEmptyFirstSendDraft(),
      [capWithDefaults],
      { codex: "never" },
    );
    expect(withPref).toMatchObject({
      permissionMode: "never",
      permissionModeKind: "unrestricted",
    });

    // resolveThinkingLevelForModel keeps a valid current selection, else prefers native default, else levels[0]
    expect(resolveThinkingLevelForModel(capWithDefaults, capWithDefaults.models[0], "low")).toBe("low");
    expect(resolveThinkingLevelForModel(capWithDefaults, capWithDefaults.models[0], null)).toBe("high");
    expect(resolveThinkingLevelForModel(capWithDefaults, capWithDefaults.models[0], "invalid")).toBe("high");

    // Unknown or unmapped native defaults fall back safely to catalog defaults
    const badDefaults: Capabilities = {
      ...CAP_CODEX,
      defaultModelId: "missing-model",
      defaultThinkingLevel: "xhigh",
      defaultPermissionMode: "unknown-mode",
    };
    expect(reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [badDefaults])).toMatchObject({
      modelId: "gpt-5.4",
      thinkingLevel: "low",
      permissionMode: "on-request",
      permissionModeKind: "workspace_on_request",
    });

    // accept-edits with verified accept_edits kind works as both native default and user preference
    const agyCap: Capabilities = {
      harness: "agy",
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "written_to_stdin",
      models: [{ id: "gemini-4-neon", displayName: "Gemini 4 Neon", thinkingLevels: ["high"] }],
      permissionModes: ["default", "accept-edits", "auto", "plan"],
      permissionModeKinds: {
        default: "manual",
        "accept-edits": "accept_edits",
        auto: "automatic",
        plan: "plan",
      },
      defaultModelId: "gemini-4-neon",
      defaultThinkingLevel: "high",
      defaultPermissionMode: "accept-edits",
    };
    expect(reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [agyCap])).toMatchObject({
      harness: "agy",
      permissionMode: "accept-edits",
      permissionModeKind: "accept_edits",
    });
    expect(
      reconcileDraftWithCapabilities(
        createEmptyFirstSendDraft(),
        [{ ...agyCap, defaultPermissionMode: "default" }],
        { agy: "accept-edits" },
      ),
    ).toMatchObject({
      harness: "agy",
      permissionMode: "accept-edits",
      permissionModeKind: "accept_edits",
    });

    // read_only is not auto-selected over workspace_on_request, unless explicitly advertised as defaultPermissionMode
    const codex4Modes: Capabilities = {
      ...CAP_CODEX,
      permissionModes: ["read-only", "on-request", "auto", "never"],
      permissionModeKinds: {
        "read-only": "read_only",
        "on-request": "workspace_on_request",
        auto: "automatic",
        never: "unrestricted",
      },
      defaultPermissionMode: undefined,
    };
    expect(reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [codex4Modes])).toMatchObject({
      permissionMode: "on-request",
      permissionModeKind: "workspace_on_request",
    });
    expect(
      reconcileDraftWithCapabilities(createEmptyFirstSendDraft(), [
        { ...codex4Modes, defaultPermissionMode: "read-only" },
      ]),
    ).toMatchObject({
      permissionMode: "read-only",
      permissionModeKind: "read_only",
    });
  });

  it("resolves declarative executor visuals safely for known, unknown, and Object.prototype names", () => {
    expect(getExecutorAccentClass("codex")).toBe("text-[#73b7ff]");
    expect(getExecutorAccentClass(" Claude ")).toBe("text-[#e08b5f]");
    expect(getExecutorAccentClass("AGY")).toBe("text-[#6ee7b7]");
    expect(getExecutorAccentClass("pi")).toBe("text-[#c084fc]");
    expect(getExecutorIconUrl("codex")).not.toBeNull();

    for (const fallbackName of [
      "unknown-agent",
      "",
      null,
      undefined,
      "toString",
      "constructor",
      "__proto__",
      "hasOwnProperty",
    ]) {
      expect(getExecutorAccentClass(fallbackName)).toBe("text-text-secondary");
      if (typeof fallbackName === "string") {
        expect(getExecutorIconUrl(fallbackName)).toBeNull();
      }
    }
  });
});
