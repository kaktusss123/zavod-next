// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, Schemas, SessionSummary } from "../../gen/client.js";
import { ApiError, type AtlassianApi, type ZavodApi } from "../../lib/api.js";
import { BackgroundNotificationTracker } from "../../lib/backgroundNotifications.js";
import { ComposerActionRunner, type ComposerActionContext } from "../../lib/composerActionRunner.svelte.js";
import { formatMessageTime } from "../../lib/deliveryPresentation.js";
import { optimizeImageWithPreset } from "../../lib/imageOptimize.js";
import { pickNextInboxSession } from "../../lib/sidebarListView.js";
import { FirstSendStore } from "../../stores/firstSend.svelte.js";
import {
  PreferencesStore,
  type NodeSettingsSyncApi,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import { buildSnoozePresets, parseCustomSnoozeDuration } from "../../stores/snooze.svelte.js";
import { UpdatesStore } from "../../stores/updates.svelte.js";
import { ArchiveStore } from "../../stores/archive.svelte.js";
import { ShellStore } from "../../stores/shell.svelte.js";
import { WSStore } from "../../stores/ws.svelte.js";
import { formatNonResumableReason } from "../../lib/updates.js";
import { findSettingsMatches } from "../../lib/settingsCatalog.js";
import { resolveSettingsEntry } from "../settings/routes.js";
import {
  mergeNodeSettingsSlices,
  RemoteNodeSettingsController,
} from "../settings/remoteNodeSettings.svelte.js";
import SettingsModal from "../settings/SettingsModal.svelte";
import AtlassianSection from "../sidebar/AtlassianSection.svelte";
import SessionCard from "../sidebar/SessionCard.svelte";
import DraftGitOptions from "../feed/DraftGitOptions.svelte";

function createMemoryStorage(): PreferencesStorage & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => {
      data.set(key, value);
    },
  };
}

async function flushMicrotasks(): Promise<void> {
  flushSync();
  await tick();
  for (let i = 0; i < 8; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "macbook",
    displayName: "Mac Studio",
    role: "local",
    state: "online",
    platform: "darwin/arm64",
    supportsNodeSettings: true,
    supportsUpdates: true,
    capabilities: [
      {
        harness: "codex",
        availability: "ready",
        models: [
          {
            id: "gpt-5.3-codex",
            displayName: "GPT-5.3 Codex",
            thinkingLevels: ["low", "medium", "high"],
          },
        ],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["read-only", "workspace-write", "danger-full-access"],
        permissionModeKinds: {
          "read-only": "read_only",
          "workspace-write": "workspace_on_request",
          "danger-full-access": "unrestricted",
        },
        defaultPermissionMode: "workspace-write",
      },
    ],
    ...overrides,
  };
}

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Test task",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    createdAt: "2026-12-20T10:00:00Z",
    updatedAt: "2026-12-20T10:00:00Z",
    ...overrides,
  };
}

describe("Settings scope isolation, multi-node propagation, and expanded controls", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    vi.stubGlobal("matchMedia", () => ({
      matches: false,
      addEventListener() {},
      removeEventListener() {},
    }));
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("strictly isolates browser-local preferences from server NodeSettings snapshots and preserves legacy server fields on node writes", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    prefs.setReadingFont("mono");
    prefs.setVisualizationMode("collapsed");
    prefs.setMessageTimeFormat("exact");
    prefs.setShowQuotaRings(false);
    prefs.setSubmitShortcut("mod_enter");
    prefs.setArchiveAutoAdvance(false);
    prefs.setInboxAdvanceScope("attention_only");
    prefs.setImageOptimizePreset("compact");
    prefs.setNotificationScope("background_or_inactive");
    prefs.setNotificationEvents({ snoozeWoken: false, turnCompleted: true });
    prefs.setSnoozeMorningHour(8);
    prefs.setSnoozeEveningHour(20);

    let version = 3;
    const savedBodies: Schemas["UpdateNodeSettingsRequest"][] = [];
    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(async (): Promise<Schemas["NodeSettingsResponse"]> => ({
        version,
        settings: {
          // Legacy browser fields saved by an older client on the server:
          readingFont: "sans",
          busySubmitMode: "queue",
          notificationsEnabled: true,
          // Node-scoped fields:
          mcp: { accessMode: "read_only", subagentWakeMode: "queue" },
          workspace: {
            projectRoots: ["~/work"],
            cloneTargetDir: "~/clones",
            defaultGitMode: "worktree",
            syncReposWorktree: true,
          },
          runtime: {
            harnessIdleTimeoutMinutes: 30,
            shareCodexAppServer: false,
            coldArchiveAgeDays: 14,
          },
          updates: { autoCheck: false, autoResumeOnUpdate: false },
        },
        storageStats: {
          dbBytes: 13_000_000,
          freelistBytes: 1_200_000,
          autoVacuum: 2,
        },
        effectiveDefaults: {
          harnessIdleTimeoutMinutes: 15,
          shareCodexAppServer: true,
          coldArchiveAgeDays: 30,
        },
      })),
      updateNodeSettings: vi.fn(async (_id, body) => {
        savedBodies.push(body);
        version += 1;
        return { version, settings: body.settings };
      }),
    };

    expect(await prefs.loadNodeSettings("node-local", api)).toBe(true);

    // Browser-local values stay strictly untouched by server snapshot.
    expect(prefs.readingFont).toBe("mono");
    expect(prefs.busySubmitMode).toBe("steer");
    expect(prefs.notificationsEnabled).toBe(false);
    expect(prefs.visualizationMode).toBe("collapsed");
    expect(prefs.messageTimeFormat).toBe("exact");
    expect(prefs.showQuotaRings).toBe(false);
    expect(prefs.submitShortcut).toBe("mod_enter");
    expect(prefs.archiveAutoAdvance).toBe(false);
    expect(prefs.inboxAdvanceScope).toBe("attention_only");
    expect(prefs.imageOptimizePreset).toBe("compact");
    expect(prefs.notificationScope).toBe("background_or_inactive");
    expect(prefs.notificationEvents).toEqual({
      waitingInput: true,
      error: true,
      turnCompleted: true,
      snoozeWoken: false,
    });
    expect(prefs.snoozeMorningHour).toBe(8);
    expect(prefs.snoozeEveningHour).toBe(20);

    // Node-scoped values and sibling metadata hydrate cleanly.
    expect(prefs.mcp).toEqual({ accessMode: "read_only", subagentWakeMode: "queue" });
    expect(prefs.workspace?.defaultGitMode).toBe("worktree");
    expect(prefs.runtime).toEqual({
      harnessIdleTimeoutMinutes: 30,
      shareCodexAppServer: false,
      coldArchiveAgeDays: 14,
    });
    expect(prefs.updates).toEqual({ autoCheck: false, autoResumeOnUpdate: false });
    expect(prefs.localNodeStorageStats?.dbBytes).toBe(13_000_000);
    expect(prefs.localNodeEffectiveDefaults?.harnessIdleTimeoutMinutes).toBe(15);

    // Mutating browser-local preferences must NEVER trigger a server PUT.
    prefs.setShowCardPreview(false);
    prefs.setShowCardStatusAge(false);
    await Promise.resolve();
    expect(savedBodies).toHaveLength(0);

    // Mutating a node-scoped field triggers CAS PUT while preserving legacy server fields.
    const res = await prefs.setMCP({ accessMode: "disabled", subagentWakeMode: "queue" });
    expect(res.ok).toBe(true);
    expect(savedBodies).toHaveLength(1);
    expect(savedBodies[0]!.expectedVersion).toBe(3);
    expect(savedBodies[0]!.settings.mcp).toEqual({
      accessMode: "disabled",
      subagentWakeMode: "queue",
    });
    // Legacy server fields are preserved untouched for older browsers.
    expect(savedBodies[0]!.settings.readingFont).toBe("sans");
    expect(savedBodies[0]!.settings.busySubmitMode).toBe("queue");
    expect(savedBodies[0]!.settings.notificationsEnabled).toBe(true);

    // Reloading a second store from the same localStorage restores all browser-local settings.
    const reloaded = new PreferencesStore({ storage });
    expect(reloaded.visualizationMode).toBe("collapsed");
    expect(reloaded.messageTimeFormat).toBe("exact");
    expect(reloaded.showQuotaRings).toBe(false);
    expect(reloaded.showCardPreview).toBe(false);
    expect(reloaded.showCardStatusAge).toBe(false);
    expect(reloaded.submitShortcut).toBe("mod_enter");
    expect(reloaded.archiveAutoAdvance).toBe(false);
    expect(reloaded.inboxAdvanceScope).toBe("attention_only");
    expect(reloaded.imageOptimizePreset).toBe("compact");
    expect(reloaded.notificationScope).toBe("background_or_inactive");
    expect(reloaded.notificationEvents.snoozeWoken).toBe(false);
    expect(reloaded.snoozeMorningHour).toBe(8);
    expect(reloaded.snoozeEveningHour).toBe(20);

    prefs.destroy();
    reloaded.destroy();
  });

  it("merges only selected node slices without copying node identity or unrelated runtime fields", () => {
    const target: Schemas["NodeSettings"] = {
      nodeDisplayName: "Target Box",
      nodeIcon: "cloud",
      nodeColor: "green",
      harnessDefaultModes: { codex: "read-only" },
      triggerModel: { harness: "pi", modelId: "target-trigger" },
      runtime: {
        shareCodexAppServer: false,
        harnessIdleTimeoutMinutes: 60,
        coldArchiveAgeDays: 90,
      },
      updates: { autoCheck: false, autoResumeOnUpdate: false },
      workspace: { cloneTargetDir: "/target/clones" },
    };
    const source: Schemas["NodeSettings"] = {
      nodeDisplayName: "Source Box",
      nodeIcon: "rocket",
      nodeColor: "red",
      harnessDefaultModes: { codex: "workspace-write" },
      newSessionDefaults: { harness: "codex", modelId: "gpt-5.3-codex" },
      triggerModel: {
        harness: "codex",
        modelId: "gpt-5.3-codex-mini",
        thinkingLevel: "low",
      },
      runtime: {
        shareCodexAppServer: true,
        harnessIdleTimeoutMinutes: 10,
        coldArchiveAgeDays: 7,
      },
      updates: { autoCheck: true, autoResumeOnUpdate: true },
      workspace: { projectRoots: ["~/src"], defaultGitMode: "worktree" },
    };

    const mergedDefaults = mergeNodeSettingsSlices(target, source, ["agents_defaults"]);
    expect(mergedDefaults.nodeDisplayName).toBe("Target Box");
    expect(mergedDefaults.nodeIcon).toBe("cloud");
    expect(mergedDefaults.nodeColor).toBe("green");
    expect(mergedDefaults.newSessionDefaults).toEqual({
      harness: "codex",
      modelId: "gpt-5.3-codex",
    });
    expect(mergedDefaults.triggerModel).toEqual({
      harness: "pi",
      modelId: "target-trigger",
    });
    expect(mergedDefaults.runtime).toEqual({
      shareCodexAppServer: true,
      harnessIdleTimeoutMinutes: 60,
      coldArchiveAgeDays: 90,
    });
    expect(mergedDefaults.workspace).toEqual({ cloneTargetDir: "/target/clones" });

    const mergedTrigger = mergeNodeSettingsSlices(target, source, [
      "agents_trigger_model",
    ]);
    expect(mergedTrigger.triggerModel).toEqual({
      harness: "codex",
      modelId: "gpt-5.3-codex-mini",
      thinkingLevel: "low",
    });
    expect(mergedTrigger.nodeDisplayName).toBe("Target Box");

    const mergedRuntime = mergeNodeSettingsSlices(target, source, ["runtime_updates"]);
    expect(mergedRuntime.nodeDisplayName).toBe("Target Box");
    expect(mergedRuntime.runtime).toEqual({
      shareCodexAppServer: false,
      harnessIdleTimeoutMinutes: 10,
      coldArchiveAgeDays: 7,
    });
    expect(mergedRuntime.updates).toEqual({ autoCheck: true, autoResumeOnUpdate: true });
  });

  it("propagates selected slices to online peers with 409 retry, per-node error reporting, and retry button", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeNode({ nodeId: "node-local", displayName: "Mac Local" });
    const peerOk = makeNode({
      nodeId: "node-ok",
      name: "worker-ok",
      displayName: "Worker OK",
      role: "node",
    });
    const peerFail = makeNode({
      nodeId: "node-fail",
      name: "worker-fail",
      displayName: "Worker Fail",
      role: "node",
    });
    const peerOffline = makeNode({
      nodeId: "node-off",
      name: "worker-off",
      displayName: "Worker Offline",
      role: "node",
      state: "offline",
    });

    await prefs.loadNodeSettings("node-local", {
      getNodeSettings: async () => ({
        version: 2,
        settings: {
          nodeDisplayName: "Mac Local",
          workspace: {
            projectRoots: ["~/code"],
            defaultGitMode: "worktree",
            syncReposWorktree: true,
          },
        },
      }),
      updateNodeSettings: async (_id, body) => ({
        version: body.expectedVersion + 1,
        settings: body.settings,
      }),
    });

    let okVersion = 5;
    let okFirstPut = true;
    let failAlways = true;
    const savedByTarget: Record<string, Schemas["NodeSettings"]> = {};

    const onLoadNodeSettings = vi.fn(
      async (nodeId: string): Promise<Schemas["NodeSettingsResponse"]> => {
        if (nodeId === "node-ok") {
          return {
            version: okVersion,
            settings: {
              nodeDisplayName: "Worker OK",
              nodeColor: "blue",
              workspace: { cloneTargetDir: "/old" },
            },
          };
        }
        return {
          version: 1,
          settings: { nodeDisplayName: "Worker Fail" },
        };
      },
    );

    const onSaveNodeSettings = vi.fn(
      async (
        nodeId: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ): Promise<Schemas["NodeSettingsResponse"]> => {
        if (nodeId === "node-ok" && okFirstPut) {
          okFirstPut = false;
          okVersion = 6;
          throw new ApiError(409, "conflict", "stale version");
        }
        if (nodeId === "node-fail" && failAlways) {
          throw new Error("network timeout");
        }
        savedByTarget[nodeId] = body.settings;
        return { version: body.expectedVersion + 1, settings: body.settings };
      },
    );

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "workspace",
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode, peerOk, peerFail, peerOffline],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes: vi.fn().mockResolvedValue(undefined),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      const propBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-propagate-btn"]',
      )!;
      expect(propBtn).not.toBeNull();
      propBtn.click();
      await flushMicrotasks();

      // Offline target is rendered disabled.
      const offlineCheckbox = document.querySelector<HTMLInputElement>(
        '[data-testid="propagate-target-node-off"]',
      )!;
      expect(offlineCheckbox.disabled).toBe(true);

      // Workspace slice is checked by default; apply to the 2 online targets.
      const wsSlice = document.querySelector<HTMLInputElement>(
        '[data-testid="propagate-slice-workspace"]',
      )!;
      expect(wsSlice.checked).toBe(true);

      document
        .querySelector<HTMLButtonElement>('[data-testid="propagate-apply-btn"]')!
        .click();
      await vi.waitFor(() => {
        expect(
          document.querySelector('[data-testid="propagate-result-summary"]'),
        ).not.toBeNull();
      });

      // node-ok succeeded via automatic 409 retry and preserved its own identity!
      expect(savedByTarget["node-ok"]?.nodeDisplayName).toBe("Worker OK");
      expect(savedByTarget["node-ok"]?.nodeColor).toBe("blue");
      expect(savedByTarget["node-ok"]?.workspace).toEqual({
        projectRoots: ["~/code"],
        defaultGitMode: "worktree",
        syncReposWorktree: true,
      });

      const summary = document.querySelector('[data-testid="propagate-result-summary"]')!;
      expect(summary.textContent).toContain("Применено на 1 из 2 узлов");
      expect(summary.textContent).toContain("Worker Fail");
      expect(summary.textContent).toContain("network timeout");

      // Retry only failed nodes succeeds once network recovers.
      failAlways = false;
      document
        .querySelector<HTMLButtonElement>('[data-testid="propagate-retry-failed-btn"]')!
        .click();
      await vi.waitFor(() => {
        expect(savedByTarget["node-fail"]?.workspace?.defaultGitMode).toBe("worktree");
        expect(
          document.querySelector('[data-testid="propagate-result-summary"]')?.textContent,
        ).toContain("Применено на 1 из 1 узлов");
      });
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("renders and persists new controls across Agents, Workspace, and NodeDetailView (MCP, Codex share, AutoRename language/style, Workspace roots/Git, Updates channel/policy, Runtime/SQLite stats, quick jumps)", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeNode({ nodeId: "node-local", displayName: "Mac Local" });
    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "linux-box",
      displayName: "Linux Box",
      role: "node",
    });

    let localVersion = 1;
    let localSettings: Schemas["NodeSettings"] = {
      autoRename: { enabled: true, harness: "codex", modelId: "gpt-5.3-codex" },
    };
    await prefs.loadNodeSettings("node-local", {
      getNodeSettings: async () => ({
        version: localVersion,
        settings: localSettings,
        storageStats: {
          dbBytes: 12_582_912,
          freelistBytes: 1_048_576,
          autoVacuum: 2,
        },
        effectiveDefaults: {
          harnessIdleTimeoutMinutes: 15,
          shareCodexAppServer: true,
          coldArchiveAgeDays: 30,
        },
      }),
      updateNodeSettings: async (_id, body) => {
        localVersion += 1;
        localSettings = body.settings;
        return { version: localVersion, settings: localSettings };
      },
    });

    const emptyActivity: Schemas["UpdateActivity"] = {
      runningSessions: 0,
      waitingInputSessions: 0,
      otherBlockingSessions: 0,
      resumableSessions: 0,
    };
    const setNodeUpdateChannel = vi.fn(async (_nodeId: string, channel: "edge" | "stable") => ({
      channel,
      state: "idle" as const,
      canSelfUpdate: true,
      current: { version: "v1.0.0", commit: "abcdef1", os: "darwin", arch: "arm64" },
      activity: emptyActivity,
    }));
    const fakeApi = {
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: localNode.nodeId, name: localNode.name },
        outbound: [],
        inbound: [],
      }),
      getNodeUpdate: vi.fn().mockResolvedValue({
        channel: "stable",
        state: "idle",
        canSelfUpdate: true,
        current: { version: "v1.0.0", commit: "abcdef1", os: "darwin", arch: "arm64" },
        activity: emptyActivity,
      }),
      setNodeUpdateChannel,
    } as unknown as ZavodApi;
    const updates = new UpdatesStore(fakeApi);
    updates.statusByNode[localNode.nodeId] = {
      channel: "stable",
      state: "idle",
      canSelfUpdate: true,
      current: { version: "v1.0.0", commit: "abcdef1", os: "darwin", arch: "arm64" },
      activity: emptyActivity,
    };

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        api: fakeApi,
        updates,
        preferences: prefs,
        initialSectionId: "agents",
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode, remoteNode],
        onLoadNodeSettings: async () => ({ version: 1, settings: {} }),
        onSaveNodeSettings: async (_id, body) => ({
          version: body.expectedVersion + 1,
          settings: body.settings,
        }),
        onRefreshNodes: vi.fn().mockResolvedValue(undefined),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // 1. Agents: expand codex -> toggle shareCodexAppServer.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')!
        .click();
      await flushMicrotasks();
      const shareSwitch = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-share-codex-app-server"]',
      )!;
      expect(shareSwitch.getAttribute("aria-checked")).toBe("true");
      shareSwitch.click();
      await flushMicrotasks();
      expect(prefs.runtime?.shareCodexAppServer).toBe(false);

      // 2. Agents: AutoRename language & styleHint.
      document
        .querySelector<HTMLButtonElement>('[data-testid="auto-rename-lang-ru"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.autoRename?.language).toBe("ru");

      const hintInput = document.querySelector<HTMLInputElement>(
        '[data-testid="auto-rename-style-hint-input"]',
      )!;
      hintInput.value = "Начинай с имени сервиса";
      hintInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="auto-rename-style-hint-save-btn"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.autoRename?.styleHint).toBe("Начинай с имени сервиса");

      // 3. Agents: Zavod MCP accessMode & subagentWakeMode.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-mcp-access-read-only"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-mcp-wake-queue"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.mcp).toEqual({ accessMode: "read_only", subagentWakeMode: "queue" });

      // 4. Workspace page: projectRoots, cloneTargetDir, defaultGitMode, sync switches.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-workspace"]')!
        .click();
      await flushMicrotasks();
      const rootInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-project-root-input"]',
      )!;
      rootInput.value = "~/projects";
      rootInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-project-root-add-btn"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.workspace?.projectRoots).toEqual(["~/projects"]);

      const cloneInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-clone-target-dir-input"]',
      )!;
      cloneInput.value = "~/repos";
      cloneInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-clone-target-dir-save-btn"]')!
        .click();
      await flushMicrotasks();
      await vi.waitFor(() => {
        expect(prefs.workspace?.cloneTargetDir).toBe("~/repos");
        expect(
          document.querySelector<HTMLButtonElement>(
            '[data-testid="settings-git-mode-worktree"]',
          )?.disabled,
        ).toBe(false);
      });

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-git-mode-worktree"]')!
        .click();
      await flushMicrotasks();
      await vi.waitFor(() => {
        expect(prefs.workspace?.defaultGitMode).toBe("worktree");
        expect(
          document.querySelector<HTMLButtonElement>(
            '[data-testid="settings-workspace-sync-worktree"]',
          )?.disabled,
        ).toBe(false);
      });
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-workspace-sync-worktree"]')!
        .click();
      await flushMicrotasks();
      await vi.waitFor(() => {
        expect(prefs.workspace?.syncReposWorktree).toBe(true);
      });

      // 5. NodeDetailView: updates channel, autoCheck/autoResume, runtime idle/cold, SQLite stats, quick jumps.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-nodes"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-row-node-local"]')!
        .click();
      await flushMicrotasks();

      expect(
        document.querySelector('[data-testid="settings-node-storage-stats"]')?.textContent,
      ).toContain("12.0 МБ · свободно 1.0 МБ");

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-channel-edge"]')!
        .click();
      await flushMicrotasks();
      expect(setNodeUpdateChannel).toHaveBeenCalledWith("node-local", "edge");

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-updates-auto-check"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-updates-auto-resume"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.updates).toEqual({ autoCheck: false, autoResumeOnUpdate: false });

      // Quick jump from NodeDetailView straight to this node's Workspace page.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-jump-workspace"]')!
        .click();
      await flushMicrotasks();
      expect(document.querySelector('[data-testid="settings-section-workspace"]')).not.toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("validates Jira defaultProject against scope in AtlassianSection and displays badge when connected", async () => {
    const connect = vi.fn(
      async (
        _nodeId: string,
        _product: Schemas["AtlassianProduct"],
        body: Schemas["AtlassianLogin"],
      ): Promise<Schemas["AtlassianStatus"]> => ({
        connections: [
          {
            product: "jira" as const,
            edition: body.edition,
            baseUrl: body.baseUrl,
            email: body.email ?? "",
            cloudId: body.cloudId ?? "",
            account: "dev@example.org",
            scope: body.scope,
            accessMode: body.accessMode,
            defaultProject: body.defaultProject,
          },
        ],
      }),
    );
    const atlassian: AtlassianApi = {
      status: vi.fn(async () => ({ connections: [] })),
      connect,
      disconnect: vi.fn(async () => ({ connections: [] })),
      lookupJiraIssues: vi.fn(),
    };

    const comp = mount(AtlassianSection, {
      target: host,
      props: {
        api: atlassian,
        nodeId: "node-local",
        online: true,
        remote: false,
        highlighted: false,
      },
    });

    try {
      await flushMicrotasks();
      host
        .querySelector<HTMLButtonElement>('[data-product-action="jira"]')!
        .click();
      await flushMicrotasks();

      const urlInput = host.querySelector<HTMLInputElement>("#atl-url-jira")!;
      urlInput.value = "https://team.atlassian.net";
      urlInput.dispatchEvent(new Event("input", { bubbles: true }));
      const emailInput = host.querySelector<HTMLInputElement>("#atl-email-jira")!;
      emailInput.value = "dev@example.org";
      emailInput.dispatchEvent(new Event("input", { bubbles: true }));
      const tokenInput = host.querySelector<HTMLInputElement>("#atl-token-jira")!;
      tokenInput.value = "secret-token";
      tokenInput.dispatchEvent(new Event("input", { bubbles: true }));
      const scopeInput = host.querySelector<HTMLInputElement>("#atl-scope-jira")!;
      scopeInput.value = "TEAM, DOCS";
      scopeInput.dispatchEvent(new Event("input", { bubbles: true }));
      const defInput = host.querySelector<HTMLInputElement>(
        '[data-testid="atlassian-jira-default-project-input"]',
      )!;
      defInput.value = "OTHER";
      defInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      // Invalid defaultProject outside restricted scope is blocked locally.
      urlInput.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushMicrotasks();
      expect(connect).not.toHaveBeenCalled();
      expect(host.textContent).toContain("должен входить в список ограниченных проектов");

      // Valid defaultProject inside scope submits and renders badge.
      defInput.value = "team";
      defInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      urlInput.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushMicrotasks();

      expect(connect).toHaveBeenCalledWith(
        "node-local",
        "jira",
        expect.objectContaining({ defaultProject: "TEAM" }),
      );
      expect(
        host.querySelector('[data-testid="atlassian-jira-default-project"]')?.textContent?.trim(),
      ).toBe("#TEAM");
    } finally {
      await unmount(comp);
    }
  });

  it("wires runtime behaviors for submitShortcut, inboxAdvanceScope, imageOptimizePreset, notificationScope/snoozeWoken, snooze hours, messageTimeFormat, DraftGitOptions defaultGitMode, and SessionCard visibility toggles", async () => {
    // 1. submitShortcut === "mod_enter"
    const origPlatform = Object.getOwnPropertyDescriptor(Navigator.prototype, "platform");
    const origUA = Object.getOwnPropertyDescriptor(Navigator.prototype, "userAgent");
    Object.defineProperty(Navigator.prototype, "platform", {
      configurable: true,
      get: () => "Linux x86_64",
    });
    Object.defineProperty(Navigator.prototype, "userAgent", {
      configurable: true,
      get: () => "Mozilla/5.0 (X11; Linux x86_64)",
    });
    const runner = new ComposerActionRunner();
    const executeSpy = vi.spyOn(runner, "execute").mockResolvedValue(undefined);
    const fakeCtx = {
      mode: "session",
      actions: {
        primary: { kind: "send", disabled: false, busy: false },
      },
      tryHandleExactAppCommand: () => false,
    } as unknown as ComposerActionContext;

    try {
      const plainEnter = new KeyboardEvent("keydown", { key: "Enter", cancelable: true });
      expect(runner.handleEnterKeydown(plainEnter, false, fakeCtx, "mod_enter")).toBe(false);
      expect(executeSpy).not.toHaveBeenCalled();

      const ctrlEnter = new KeyboardEvent("keydown", {
        key: "Enter",
        ctrlKey: true,
        cancelable: true,
      });
      expect(runner.handleEnterKeydown(ctrlEnter, false, fakeCtx, "mod_enter")).toBe(true);
      expect(executeSpy).toHaveBeenCalledWith("send", fakeCtx, { advance: false });

      const shiftCtrlEnter = new KeyboardEvent("keydown", {
        key: "Enter",
        ctrlKey: true,
        shiftKey: true,
        cancelable: true,
      });
      expect(runner.handleEnterKeydown(shiftCtrlEnter, false, fakeCtx, "mod_enter")).toBe(true);
      expect(executeSpy).toHaveBeenLastCalledWith("send", fakeCtx, { advance: true });
    } finally {
      if (origPlatform) {
        Object.defineProperty(Navigator.prototype, "platform", origPlatform);
      }
      if (origUA) {
        Object.defineProperty(Navigator.prototype, "userAgent", origUA);
      }
    }

    // 2. inboxAdvanceScope === "attention_only" skips completed result sessions
    const resultSess = makeSummary({
      id: "res-1",
      status: "idle",
      result: { turnId: "t1", status: "completed", text: "Done" },
    });
    const waitSess = makeSummary({
      id: "wait-1",
      status: "waiting_input",
      pendingDialogsCount: 1,
    });
    expect(
      pickNextInboxSession([resultSess, waitSess], null, () => true, undefined, "all")?.id,
    ).toBe("res-1");
    expect(
      pickNextInboxSession(
        [resultSess, waitSess],
        null,
        () => true,
        undefined,
        "attention_only",
      )?.id,
    ).toBe("wait-1");

    // 3. imageOptimizePreset === "original" bypasses decode/encode completely
    const rawFile = new File([new Uint8Array(600 * 1024)], "big.png", { type: "image/png" });
    const decodeSpy = vi.fn();
    expect(
      await optimizeImageWithPreset(rawFile, "original", { decode: decodeSpy }),
    ).toBe(rawFile);
    expect(decodeSpy).not.toHaveBeenCalled();

    // 4. notificationScope === "background_or_inactive" and snoozeWoken transition
    const tracker = new BackgroundNotificationTracker();
    const s1 = makeSummary({ id: "s1", status: "idle" });
    const s2 = makeSummary({ id: "s2", status: "idle" });
    // Initial load records baselines without firing even for already-woken reminders.
    expect(
      tracker.evaluate([s1, s2], {
        enabled: true,
        isBackground: false,
        scope: "background_or_inactive",
        activeSessionKey: "node-local\u0000s1",
        isSnoozed: () => false,
        wokenEntries: { "node-local\u0000s2": 1000 },
      }),
    ).toEqual([]);

    // Active session s1 entering waiting_input does NOT notify while focused,
    // while inactive session s2 waking from snooze DOES notify.
    const alerts = tracker.evaluate(
      [makeSummary({ id: "s1", status: "waiting_input" }), s2],
      {
        enabled: true,
        isBackground: false,
        scope: "background_or_inactive",
        activeSessionKey: "node-local\u0000s1",
        isSnoozed: () => false,
        wokenEntries: { "node-local\u0000s2": 2000 },
      },
    );
    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toMatchObject({ sessionId: "s2", kind: "snooze_woken" });

    // 5. Snooze custom morning/evening hours
    const noon = new Date(2026, 5, 10, 12, 0, 0, 0).getTime();
    const presets = buildSnoozePresets(noon, { morningHour: 7, eveningHour: 21 });
    expect(presets.find((p) => p.id === "evening")?.hint).toBe("21:00");
    expect(presets.find((p) => p.id === "tomorrow")?.hint).toBe("07:00");
    const customTomorrow = parseCustomSnoozeDuration("tomorrow", noon, { morningHour: 7 });
    expect(new Date(customTomorrow!).getHours()).toBe(7);

    // 6. formatMessageTime exact and hidden modes
    const ts = new Date(2026, 4, 5, 14, 7, 0).toISOString();
    expect(formatMessageTime(ts, noon, "exact")).toBe("05.05.2026, 14:07");
    expect(formatMessageTime(ts, noon, "hidden")).toBeNull();

    // 7. FirstSendStore + DraftGitOptions honor node.workspace defaults
    const wsNode = makeNode({
      workspace: {
        defaultGitMode: "worktree",
        syncReposWorktree: true,
        syncReposCheckout: true,
      },
    });
    const fakeApi = {
      getProjectBranches: vi.fn().mockResolvedValue({
        current: "main",
        upstream: "refs/remotes/origin/main",
        branches: ["refs/heads/main", "refs/remotes/origin/main"],
        kind: "repo",
        truncated: false,
      }),
    } as unknown as ZavodApi;
    const firstSend = new FirstSendStore({
      api: fakeApi,
      getNode: () => wsNode,
      storage: null,
    });
    firstSend.setNodeId(wsNode.nodeId);
    firstSend.setProjectPaths(["/repo/a"]);
    expect(firstSend.defaultGitMode).toBe("worktree");
    expect(firstSend.syncWorktree).toBe(true);
    expect(firstSend.syncCheckout).toBe(true);

    const gitHost = document.createElement("div");
    document.body.appendChild(gitHost);
    const gitComp = mount(DraftGitOptions, {
      target: gitHost,
      props: {
        firstSend,
        nodeId: wsNode.nodeId,
        paths: ["/repo/a"],
        kindByPath: { "/repo/a": "repo" },
        isPhone: false,
        disabled: false,
        onRetry: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      gitHost.querySelector<HTMLButtonElement>('[data-testid="draft-bases"]')!.click();
      await flushMicrotasks();
      const wtTab = document.querySelector<HTMLButtonElement>(
        '[data-testid="draft-git-mode-worktree"]',
      )!;
      expect(wtTab.getAttribute("aria-pressed")).toBe("true");
    } finally {
      await unmount(gitComp);
      gitHost.remove();
      firstSend.destroy();
    }

    // 8. SessionCard respects showCardPreview=false and showCardStatusAge=false
    const cardHost = document.createElement("div");
    document.body.appendChild(cardHost);
    const ws = new WSStore();
    const shell = new ShellStore(ws, fakeApi);
    const archive = new ArchiveStore(fakeApi, shell, ws);
    const cardItem = makeSummary({
      status: "idle",
      statusChangedAt: "2026-12-20T09:50:00Z",
      result: { turnId: "t1", status: "completed", text: "Visible preview text" },
    });
    const cardComp = mount(SessionCard, {
      target: cardHost,
      props: {
        item: cardItem,
        node: wsNode,
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.parse("2026-12-20T10:00:00Z"),
        inFlight: false,
        reconciling: false,
        showCardPreview: false,
        showCardStatusAge: false,
        onSelect: vi.fn(),
        onArchive: vi.fn(),
        onRestore: vi.fn(),
        onDismissError: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      expect(cardHost.textContent).not.toContain("Visible preview text");
      expect(cardHost.querySelector('[data-testid="card-status-age"]')).toBeNull();
    } finally {
      await unmount(cardComp);
      cardHost.remove();
      archive.destroy();
      ws.disconnect();
    }
  });

  it("fails closed on multi-node propagation when source settings are unloaded, conflicted, or fail to load", async () => {
    const localNode = makeNode({ nodeId: "node-local", role: "local" });
    const remoteSource = makeNode({
      nodeId: "node-remote-src",
      name: "remote-src",
      displayName: "Remote Src",
      role: "node",
    });
    const remoteTarget = makeNode({
      nodeId: "node-remote-dst",
      name: "remote-dst",
      displayName: "Remote Dst",
      role: "node",
    });
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });

    const onLoad = vi.fn(async (nodeId: string): Promise<Schemas["NodeSettingsResponse"]> => {
      if (nodeId === "node-remote-src") {
        throw new Error("remote source unavailable");
      }
      return {
        version: 2,
        settings: { mcp: { accessMode: "full", subagentWakeMode: "steer" } },
      };
    });
    const onSave = vi.fn(async (_id: string, body: Schemas["UpdateNodeSettingsRequest"]) => ({
      version: body.expectedVersion + 1,
      settings: body.settings,
    }));

    const controller = new RemoteNodeSettingsController({
      isOpen: () => true,
      getNodes: () => [localNode, remoteSource, remoteTarget],
      getLocalNodeId: () => "node-local",
      getPreferences: () => prefs,
      getOnLoadNodeSettings: () => onLoad,
      getOnSaveNodeSettings: () => onSave,
      getOnRefreshNodes: () => undefined,
    });

    // 1. Local source not loaded yet -> fail closed without writing to targets.
    const unloadedOutcomes = await controller.propagateSlices(
      localNode,
      ["node-remote-dst"],
      ["agents_mcp"],
    );
    expect(unloadedOutcomes).toEqual([
      {
        nodeId: "node-remote-dst",
        ok: false,
        error: "Настройки исходного узла ещё не загружены.",
      },
    ]);
    expect(onSave).not.toHaveBeenCalled();

    // 2. Local source in 409 conflict -> fail closed without writing to targets.
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = "node-local";
    prefs.serverSyncConflict = true;
    const conflictOutcomes = await controller.propagateSlices(
      localNode,
      ["node-remote-dst"],
      ["agents_mcp"],
    );
    expect(conflictOutcomes[0]?.ok).toBe(false);
    expect(conflictOutcomes[0]?.error).toContain("устарели");
    expect(onSave).not.toHaveBeenCalled();

    // 3. Remote source GET fails -> fail closed without overwriting target slices with {}.
    const remoteFailOutcomes = await controller.propagateSlices(
      remoteSource,
      ["node-remote-dst"],
      ["agents_mcp"],
    );
    expect(remoteFailOutcomes).toEqual([
      {
        nodeId: "node-remote-dst",
        ok: false,
        error: "remote source unavailable",
      },
    ]);
    expect(onSave).not.toHaveBeenCalled();
  });

  it("defaults shareCodexAppServer to false when effectiveDefaults are omitted and localizes auto_resume_disabled", async () => {
    expect(formatNonResumableReason("auto_resume_disabled")).toBe(
      "автовозобновление отключено в настройках узла",
    );

    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    const node = makeNode({ nodeId: "node-local", role: "local" });
    await prefs.loadNodeSettings("node-local", {
      getNodeSettings: vi.fn(async () => ({
        version: 1,
        settings: {},
      })),
      updateNodeSettings: vi.fn(async (_id, body) => ({
        version: body.expectedVersion + 1,
        settings: body.settings,
      })),
    });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        nodes: [node],
        localNodeId: node.nodeId,
        activeNode: node,
        initialSectionId: "agents",
        onClose: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      const codexRow = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-harness-toggle-codex"]',
      )!;
      codexRow.click();
      await flushMicrotasks();
      const shareSwitch = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-share-codex-app-server"]',
      )!;
      expect(shareSwitch.getAttribute("aria-checked")).toBe("false");
    } finally {
      await unmount(comp);
    }
  });

  it("clears triggerModel from CAS payload on reset and keeps TriggerModelCard accessible in Agents", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeNode({ nodeId: "node-local", role: "local" });
    const savedPayloads: Schemas["NodeSettings"][] = [];

    await prefs.loadNodeSettings("node-local", {
      getNodeSettings: vi.fn(async () => ({
        version: 2,
        settings: {
          triggerModel: { harness: "codex", modelId: "gpt-5.3-codex" },
          mcp: { accessMode: "read_only" as const },
        },
      })),
      updateNodeSettings: vi.fn(async (_id, body) => {
        savedPayloads.push(body.settings);
        return {
          version: body.expectedVersion + 1,
          settings: body.settings,
        };
      }),
    });

    expect(prefs.triggerModel).toEqual({ harness: "codex", modelId: "gpt-5.3-codex" });

    const clearRes = await prefs.setTriggerModel(null);
    expect(clearRes.ok).toBe(true);
    expect(prefs.triggerModel).toBeUndefined();
    expect(savedPayloads).toHaveLength(1);
    expect(savedPayloads[0]?.triggerModel).toBeUndefined();
    expect(savedPayloads[0]?.mcp).toEqual({ accessMode: "read_only" });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        nodes: [node],
        localNodeId: node.nodeId,
        activeNode: node,
        initialSectionId: "agents",
        onClose: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="trigger-model-section"]'),
      ).not.toBeNull();
      expect(
        document.querySelector('[data-setting-field="nodes.triggerModel"]'),
      ).not.toBeNull();
      const resolved = resolveSettingsEntry({
        fieldId: "nodes.triggerModel",
        nodes: [node],
        localNodeId: node.nodeId,
      });
      expect(resolved.kind).toBe("route");
      if (resolved.kind === "route") {
        expect(resolved.route.page).toBe("agents");
        expect(resolved.highlightField).toBe("nodes.triggerModel");
      }
      expect(
        findSettingsMatches("триггер").some((item) => item.id === "nodes.triggerModel"),
      ).toBe(true);
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("lets subsequent node.workspace syncRepos updates override an earlier DraftGitOptions toggle on the same node", async () => {
    let serverNode = makeNode({
      nodeId: "node-local",
      workspace: {
        defaultGitMode: "worktree",
        syncReposWorktree: true,
        syncReposCheckout: false,
      },
    });
    const fakeApi = {
      listNodes: vi.fn(async () => ({ nodes: [serverNode] })),
    } as unknown as ZavodApi;
    const ws = new WSStore();
    const shell = new ShellStore(ws, fakeApi);
    await shell.loadNodes();
    const firstSend = new FirstSendStore({
      api: fakeApi,
      getNode: (id) => shell.getNode(id),
      storage: null,
    });
    try {
      firstSend.setNodeId("node-local");
      expect(firstSend.syncWorktree).toBe(true);
      expect(firstSend.syncCheckout).toBe(false);

      // User toggles worktree sync off from DraftGitOptions (optimistic override).
      firstSend.setSyncRepos(false, "worktree");
      expect(firstSend.syncWorktree).toBe(false);

      // Server confirms the toggle with a fresh workspace snapshot via loadNodes().
      serverNode = makeNode({
        nodeId: "node-local",
        workspace: {
          defaultGitMode: "worktree",
          syncReposWorktree: false,
          syncReposCheckout: false,
        },
      });
      await shell.loadNodes();
      expect(firstSend.syncWorktree).toBe(false);

      // Later, user enables syncRepos in Settings on the SAME node without switching nodes.
      serverNode = makeNode({
        nodeId: "node-local",
        workspace: {
          defaultGitMode: "worktree",
          syncReposWorktree: true,
          syncReposCheckout: true,
        },
      });
      await shell.loadNodes();
      expect(firstSend.syncWorktree).toBe(true);
      expect(firstSend.syncCheckout).toBe(true);
    } finally {
      firstSend.destroy();
      ws.disconnect();
    }
  });
});
