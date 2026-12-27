// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, Schemas } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { NODE_COLOR_OPTIONS, NODE_ICON_OPTIONS } from "../../lib/nodeIcons.js";
import {
  PreferencesStore,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import PeerInviteForm from "../settings/PeerInviteForm.svelte";
import SettingsModal from "../settings/SettingsModal.svelte";
import {
  createReactiveNodesState,
  createReactivePeersDataState,
} from "./settingsRedesignState.svelte.js";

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

function makeRichNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "macbook-pro",
    displayName: "Mac Studio",
    role: "local",
    state: "online",
    platform: "darwin/arm64",
    supportsNodeSettings: true,
    supportsUpdates: true,
    supportsAgySharedPermissions: true,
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
      {
        harness: "agy",
        availability: "ready",
        models: [
          {
            id: "claude-sonnet-4-6",
            displayName: "Claude Sonnet 4.6",
            thinkingLevels: ["off", "low", "high"],
          },
        ],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "written_to_stdin",
        permissionModes: ["default", "auto", "zavod-auto-approve"],
        permissionModeKinds: {
          default: "manual",
          auto: "automatic",
          "zavod-auto-approve": "zavod_auto_approve",
        },
        defaultPermissionMode: "auto",
      },
      {
        harness: "pi",
        availability: "ready",
        models: [
          {
            id: "claude-haiku-4-5",
            displayName: "Claude Haiku 4.5",
            thinkingLevels: ["off"],
          },
        ],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
    ],
    ...overrides,
  };
}

describe("Settings redesign v2 contracts", () => {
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
    vi.unstubAllGlobals();
  });

  it("hides NodeScopeBar in single-node mode, labels nav 'Узел', opens detail directly, and offers connect-another-node CTA", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode();
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = node.nodeId;
    const fakeApi = {
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: node.nodeId, name: node.name },
        outbound: [],
        inbound: [],
      }),
      connectPeer: vi.fn(),
      createPeerInvite: vi.fn(),
      removePeer: vi.fn(),
    } as unknown as ZavodApi;

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        api: fakeApi,
        preferences: prefs,
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Default route is Агенты with no scope bar for 1 node.
      expect(document.querySelector('[data-testid="settings-section-agents"]')).not.toBeNull();
      expect(document.querySelector('[data-testid="settings-node-scope-bar"]')).toBeNull();

      // AutoRename copy reflects updated wording without "первому сообщению".
      expect(document.body.textContent).toContain("Автогенерация названий");
      expect(document.body.textContent).toContain(
        "Агент придумывает короткое название новой сессии",
      );
      expect(document.body.textContent).not.toContain("первому сообщению");

      // Single-node nav item reads "Узел" and opens detail directly without a back button.
      const nodesTab = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-section-tab-nodes"]',
      )!;
      expect(nodesTab.textContent?.trim()).toBe("Узел");
      nodesTab.click();
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="settings-node-detail"]')).not.toBeNull();
      expect(document.querySelector('[data-testid="settings-node-back-btn"]')).toBeNull();

      // Bottom CTA opens PeerConnectPanel.
      const ctaBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-single-node-connect-btn"]',
      )!;
      expect(ctaBtn).not.toBeNull();
      expect(document.querySelector('[data-testid="settings-peer-connect-panel"]')).toBeNull();
      ctaBtn.click();
      await flushMicrotasks();
      expect(document.querySelector('[data-testid="settings-peer-connect-panel"]')).not.toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("renders pi without permission mode selector or rules section, including guidance on unavailable models", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode();
    const pi = node.capabilities.find((cap) => cap.harness === "pi")!;
    pi.availability = "unavailable";
    pi.models = [];
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = node.nodeId;

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onLoadHarnessLaunchConfig: vi.fn().mockResolvedValue({
          harnesses: [
            { harness: "codex", command: [], env: {} },
            { harness: "agy", command: [], env: {} },
            { harness: "pi", command: ["proxychains4", "pi"], env: { HTTP_PROXY: "http://p:1" } },
          ],
        }),
        onSaveHarnessLaunchConfig: vi.fn(),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="pref-access-mode-pi"]')).toBeNull();
      const piLabel = document.querySelector('[data-testid="pref-access-mode-pi-unrestricted"]');
      expect(piLabel?.textContent?.trim()).toBe("Без ограничений");

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-pi"]')!
        .click();
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="settings-permission-rules"]')).toBeNull();
      const piCmd = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-pi"]',
      )!;
      expect(piCmd).not.toBeNull();
      expect(piCmd.value).toBe("proxychains4 pi");
      expect(document.querySelector('[data-testid="settings-harness-row-pi"]')?.textContent)
        .toContain("Не удалось получить список моделей Pi");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("hides Allow/Ask rules without deleting them in unrestricted and zavod-auto-approve modes and shows AX nav warning dot", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.addPermissionRule("codex", "allow", "git status*");
    prefs.addPermissionRule("codex", "deny", "rm -rf*");
    const node = makeRichNode();
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = node.nodeId;

    const getAgySharedPermissions = vi.fn().mockResolvedValue({
      version: "v1",
      allow: ["command(go test)"],
      ask: ["command(git push)"],
      deny: ["command(rm -rf /)"],
    });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        agySharedApi: {
          getAgySharedPermissions,
          updateAgySharedPermissions: vi.fn(),
        },
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Initially no elevated mode -> no warning dot.
      expect(
        document.querySelector('[data-testid="settings-section-tab-agents-warning-dot"]'),
      ).toBeNull();

      // Expand codex -> both allow and deny chips visible.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')!
        .click();
      await flushMicrotasks();
      expect(document.querySelectorAll('[data-testid="settings-rule-chip-allow"]').length).toBe(1);
      expect(document.querySelectorAll('[data-testid="settings-rule-chip-deny"]').length).toBe(1);
      expect(document.querySelector('[data-testid="settings-permission-rule-kind"]')).not.toBeNull();

      // Switch codex to danger-full-access (unrestricted) with explicit confirmation.
      document
        .querySelector<HTMLButtonElement>('[data-testid="pref-access-mode-codex"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>(
          '[data-testid="pref-access-mode-codex-menu"] [data-permission-mode="danger-full-access"]',
        )!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-elevated-mode-confirm-btn"]')!
        .click();
      await flushMicrotasks();

      // Allow list hidden (NOT deleted from store), deny chip + exact note visible, nav dot shown.
      expect(prefs.permissionRules.codex?.allow).toEqual(["git status*"]);
      expect(document.querySelectorAll('[data-testid="settings-rule-chip-allow"]').length).toBe(0);
      expect(document.querySelectorAll('[data-testid="settings-rule-chip-deny"]').length).toBe(1);
      expect(document.querySelector('[data-testid="settings-permission-rule-kind"]')).toBeNull();
      expect(
        document.querySelector('[data-testid="settings-rules-deny-only-note"]')?.textContent?.trim(),
      ).toBe("Режим без подтверждений: используются только запреты.");
      expect(
        document.querySelector('[data-testid="settings-section-tab-agents-warning-dot"]'),
      ).not.toBeNull();

      // Now expand agy and switch it to zavod-auto-approve.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-agy"]')!
        .click();
      await flushMicrotasks();
      expect(document.querySelectorAll('[data-testid="agy-shared-chip-allow"]').length).toBe(1);
      expect(document.querySelectorAll('[data-testid="agy-shared-chip-ask"]').length).toBe(1);
      expect(document.querySelectorAll('[data-testid="agy-shared-chip-deny"]').length).toBe(1);

      document
        .querySelector<HTMLButtonElement>('[data-testid="pref-access-mode-agy"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>(
          '[data-testid="pref-access-mode-agy-menu"] [data-permission-mode="zavod-auto-approve"]',
        )!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-elevated-mode-confirm-btn"]')!
        .click();
      await flushMicrotasks();

      expect(document.querySelectorAll('[data-testid="agy-shared-chip-allow"]').length).toBe(0);
      expect(document.querySelectorAll('[data-testid="agy-shared-chip-ask"]').length).toBe(0);
      expect(document.querySelectorAll('[data-testid="agy-shared-chip-deny"]').length).toBe(1);
      expect(
        document.querySelector('[data-testid="agy-shared-deny-only-note"]')?.textContent?.trim(),
      ).toBe("Завод сам разрешает всё, что агент спрашивает: используются только запреты.");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("renders 48 label-free node icons, 9 palette colors + neutral, saves color with CAS, and warns on duplicate identity", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeRichNode({
      nodeId: "node-local",
      name: "mac-local",
      displayName: "Mac Studio",
      icon: "server",
      color: "",
    });
    const remoteNode = makeRichNode({
      nodeId: "node-remote",
      name: "linux-box",
      displayName: "GPU Box",
      role: "node",
      icon: "server",
      color: "",
      platform: "linux/amd64",
    });

    let remoteVersion = 3;
    const onLoadNodeSettings = vi.fn().mockResolvedValue({
      version: remoteVersion,
      settings: { nodeDisplayName: "GPU Box", nodeIcon: "server", nodeColor: "" },
    });
    const onSaveNodeSettings = vi.fn(
      async (
        _nodeId: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ): Promise<Schemas["NodeSettingsResponse"]> => {
        remoteVersion += 1;
        return { version: remoteVersion, settings: body.settings };
      },
    );
    const onRefreshNodes = vi.fn().mockResolvedValue(undefined);

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "node:node-remote",
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode, remoteNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // All 48 icons rendered without visible text labels (accessible via Tooltip & aria-label, no native title).
      for (const opt of NODE_ICON_OPTIONS) {
        const btn = document.querySelector<HTMLButtonElement>(
          `[data-testid="settings-node-icon-${opt.id}"]`,
        );
        expect(btn).not.toBeNull();
        expect(btn!.textContent?.trim()).toBe("");
        expect(btn!.getAttribute("aria-label")).toBe(`Иконка: ${opt.label}`);
        expect(btn!.getAttribute("title")).toBeNull();
      }

      // Neutral + all 9 palette swatches present.
      expect(document.querySelector('[data-testid="settings-node-color-neutral"]')).not.toBeNull();
      for (const colorOpt of NODE_COLOR_OPTIONS) {
        expect(
          document.querySelector(`[data-testid="settings-node-color-${colorOpt.id}"]`),
        ).not.toBeNull();
      }

      // Both nodes have icon "server" + neutral color -> duplicate warning appears.
      const dupWarn = document.querySelector<HTMLElement>(
        '[data-testid="settings-node-identity-duplicate-warning"]',
      );
      expect(dupWarn).not.toBeNull();
      expect(dupWarn!.textContent).toContain(
        "Так же выглядит «Mac Studio» — в списке сессий их не различить.",
      );

      // Typing unsaved nameDraft and picking a color saves color without wiping nameDraft and clears duplicate warning.
      const nameInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-node-name-input"]',
      )!;
      nameInput.value = "Unsaved Draft";
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-color-cyan"]')!
        .click();
      await flushMicrotasks();

      expect(onSaveNodeSettings).toHaveBeenCalledWith("node-remote", {
        expectedVersion: 3,
        settings: { nodeDisplayName: "GPU Box", nodeIcon: "server", nodeColor: "cyan" },
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(1);
      expect(nameInput.value).toBe("Unsaved Draft");
      expect(
        document.querySelector('[data-testid="settings-node-identity-duplicate-warning"]'),
      ).toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("toggles notification events with undo + section reset, shows strict browser-local subtitle, and supports per-row reset on Display", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode({ displayName: "Workstation" });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "notifications",
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Browser-scoped subtitle explicitly declares browser-local persistence.
      expect(document.body.textContent).toContain(
        "Сохраняются только в этом браузере и не влияют на другие устройства.",
      );

      // Toggle "Ход завершён" -> updates store and opens undo toast.
      const turnCompletedBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-notif-event-turnCompleted"]',
      )!;
      expect(turnCompletedBtn.getAttribute("aria-pressed")).toBe("false");
      turnCompletedBtn.click();
      await flushMicrotasks();

      expect(prefs.notificationEvents.turnCompleted).toBe(true);
      expect(turnCompletedBtn.getAttribute("aria-pressed")).toBe("true");
      expect(document.querySelector('[data-testid="settings-undo-toast"]')).not.toBeNull();

      // Undo restores notificationEvents.turnCompleted back to false.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.notificationEvents.turnCompleted).toBe(false);

      // Toggle again and confirm notifications section reset includes notificationEvents.
      turnCompletedBtn.click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-notifications-btn"]')!
        .click();
      await flushMicrotasks();
      const preview = document.querySelector('[data-testid="settings-reset-preview"]')!;
      expect(preview.textContent).toContain("О чём сообщать");
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-confirm-btn"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.notificationEvents).toEqual({
        waitingInput: true,
        error: true,
        turnCompleted: false,
        snoozeWoken: true,
      });

      // Switch to Лента и чтение -> change readingFontSize -> per-row reset restores default.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushMicrotasks();
      expect(document.body.textContent).toContain(
        "Сохраняются только в этом браузере и не влияют на другие устройства.",
      );
      document
        .querySelector<HTMLButtonElement>('[data-testid="pref-reading-font-size-inc"]')!
        .click();
      await flushMicrotasks();
      expect(prefs.readingFontSize).toBe(16);
      const rowReset = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-reading-font-size-reset"]',
      )!;
      expect(rowReset).not.toBeNull();
      rowReset.click();
      await flushMicrotasks();
      expect(prefs.readingFontSize).toBe(15);
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("saves and resets NewSessionDefaults on local and remote nodes via ComposerModelMenu", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    let localVersion = 1;
    let localSettings: Schemas["NodeSettings"] = {};
    await prefs.loadNodeSettings("node-local", {
      getNodeSettings: vi.fn(async () => ({ version: localVersion, settings: localSettings })),
      updateNodeSettings: vi.fn(async (_id, body) => {
        localVersion += 1;
        localSettings = body.settings;
        return { version: localVersion, settings: localSettings };
      }),
    });

    const localNode = makeRichNode();
    const remoteNode = makeRichNode({
      nodeId: "node-remote",
      name: "remote-box",
      displayName: "Remote Box",
      role: "node",
    });

    let remoteVersion = 2;
    const onLoadNodeSettings = vi.fn().mockResolvedValue({
      version: remoteVersion,
      settings: { readingFont: "mono" },
    });
    const onSaveNodeSettings = vi.fn(
      async (
        _id: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ): Promise<Schemas["NodeSettingsResponse"]> => {
        remoteVersion += 1;
        return { version: remoteVersion, settings: body.settings };
      },
    );
    const onRefreshNodes = vi.fn().mockResolvedValue(undefined);

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode, remoteNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      const trigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="new-session-defaults-trigger"]',
      )!;
      expect(trigger.textContent).toContain("Автоматически");

      // Pick codex harness from executor rail -> auto-picks default model GPT-5.3 Codex and saves.
      trigger.click();
      await flushMicrotasks();
      const codexBtn = Array.from(
        document.querySelectorAll<HTMLButtonElement>(
          '[data-testid="new-session-defaults-menu"] button',
        ),
      ).find((b) => b.textContent?.toLowerCase().includes("codex"))!;
      expect(codexBtn).not.toBeUndefined();
      codexBtn.click();
      await flushMicrotasks();
      await flushMicrotasks();

      expect(prefs.newSessionDefaults).toMatchObject({
        harness: "codex",
        modelId: "gpt-5.3-codex",
      });
      expect(onRefreshNodes).toHaveBeenCalled();

      // Reset back to Автоматически.
      document
        .querySelector<HTMLButtonElement>('[data-testid="new-session-defaults-reset-btn"]')!
        .click();
      await flushMicrotasks();
      await flushMicrotasks();
      expect(prefs.newSessionDefaults).toBeUndefined();

      // Switch scope to remote node and save defaults with CAS preserving readingFont.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-remote"]')!
        .click();
      await flushMicrotasks();

      document
        .querySelector<HTMLButtonElement>('[data-testid="new-session-defaults-trigger"]')!
        .click();
      await flushMicrotasks();
      const remoteAgyBtn = Array.from(
        document.querySelectorAll<HTMLButtonElement>(
          '[data-testid="new-session-defaults-menu"] button',
        ),
      ).find((b) => b.textContent?.toLowerCase().includes("agy"))!;
      expect(remoteAgyBtn).not.toBeUndefined();
      remoteAgyBtn.click();
      await flushMicrotasks();

      expect(onSaveNodeSettings).toHaveBeenCalledWith(
        "node-remote",
        expect.objectContaining({
          expectedVersion: 2,
          settings: expect.objectContaining({
            readingFont: "mono",
            newSessionDefaults: expect.objectContaining({
              harness: "agy",
              modelId: "claude-sonnet-4-6",
            }),
          }),
        }),
      );
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("expands node-scoped search hits across nodes, jumps to exact node + anchor, and switches to Popover switcher for >=7 nodes", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const nodes: NodeInfo[] = Array.from({ length: 7 }, (_, i) =>
      makeRichNode({
        nodeId: i === 0 ? "node-local" : `node-${i}`,
        name: i === 0 ? "mac-local" : `worker-${i}`,
        displayName: i === 0 ? "Mac Studio" : `Worker ${i}`,
        role: i === 0 ? "local" : "node",
      }),
    );

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: "node-local",
        activeNode: nodes[0],
        nodes,
        onLoadHarnessLaunchConfig: vi.fn().mockResolvedValue({
          harnesses: [
            { harness: "codex", command: [], env: {} },
            { harness: "agy", command: [], env: {} },
            { harness: "pi", command: [], env: {} },
          ],
        }),
        onSaveHarnessLaunchConfig: vi.fn(),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // >=7 nodes uses compact Popover switcher instead of flat chip row.
      const switcher = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-switcher-btn"]',
      )!;
      expect(switcher).not.toBeNull();
      switcher.click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-6"]')!
        .click();
      await flushMicrotasks();
      expect(document.querySelector("[data-dialog-title]")?.textContent).toContain("Worker 6");

      // Searching "прокси" expands per-node hits and routes directly to Worker 3 + highlights launch anchor.
      const searchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-rail-search"]',
      )!;
      searchInput.value = "прокси";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      const hit = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-search-hit-nodes.harnessLaunch-node-3"]',
      )!;
      expect(hit).not.toBeNull();
      expect(hit.textContent).toContain("Запуск сред и прокси · Worker 3");
      hit.click();
      await flushMicrotasks();

      expect(document.querySelector("[data-dialog-title]")?.textContent).toContain("Worker 3");
      expect(document.querySelector('[data-setting-field="nodes.harnessLaunch"]')).not.toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("supports isPhone full-screen list/page navigation with back button", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode();
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        isPhone: true,
        preferences: prefs,
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();
      // Phone opens on page view with back button to nav list.
      expect(document.querySelector('[data-testid="settings-nav-rail"]')).toBeNull();
      expect(document.querySelector('[data-testid="settings-section-agents"]')).not.toBeNull();

      const backBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-mobile-back-btn"]',
      )!;
      expect(backBtn).not.toBeNull();
      backBtn.click();
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="settings-nav-rail"]')).not.toBeNull();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="settings-nav-rail"]')).toBeNull();
      expect(document.querySelector('[data-testid="settings-section-display"]')).not.toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("expands a non-pi harness and mounts permissionRules anchor when pi is first or already expanded", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const baseNode = makeRichNode();
    const piFirstNode = makeRichNode({
      capabilities: [
        baseNode.capabilities[2]!, // pi first
        baseNode.capabilities[0]!, // codex
        baseNode.capabilities[1]!, // agy
      ],
    });
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = piFirstNode.nodeId;

    // Case 1: Deep link directly to permissionRules when pi is first capability.
    const comp1 = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "agents",
        initialFieldId: "permissionRules",
        localNodeId: piFirstNode.nodeId,
        activeNode: piFirstNode,
        nodes: [piFirstNode],
        onClose: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      expect(document.querySelector('[data-setting-field="permissionRules"]')).not.toBeNull();
      expect(
        document
          .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-pi"]')
          ?.getAttribute("aria-expanded"),
      ).toBe("false");
    } finally {
      await unmount(comp1);
    }

    // Case 2: User manually expands pi, then searches permissionRules in the rail.
    const comp2 = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: piFirstNode.nodeId,
        activeNode: piFirstNode,
        nodes: [piFirstNode],
        onClose: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-pi"]')!
        .click();
      await flushMicrotasks();
      expect(document.querySelector('[data-setting-field="permissionRules"]')).toBeNull();

      const searchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-rail-search"]',
      )!;
      searchInput.value = "правила команд";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      const hit = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-search-hit-permissionRules"]',
      )!;
      expect(hit).not.toBeNull();
      hit.click();
      await flushMicrotasks();

      expect(document.querySelector('[data-setting-field="permissionRules"]')).not.toBeNull();
      expect(
        document
          .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')
          ?.getAttribute("aria-expanded"),
      ).toBe("true");
    } finally {
      await unmount(comp2);
      prefs.destroy();
    }
  });

  it("renders OrphanPeersCard in single-node mode and allows removing an outbound peer with empty hubNodeId", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode();
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = node.nodeId;

    let outboundPeers = [
      {
        id: "peer-out-1",
        bindingId: "bind-out-1",
        name: "broken-hub",
        hubUrl: "https://broken-hub.example.com",
        hubNodeId: "",
        state: "offline",
      },
    ];
    const listPeers = vi.fn(async () => ({
      localNode: { nodeId: node.nodeId, name: node.name },
      outbound: outboundPeers,
      inbound: [],
    }));
    const removePeer = vi.fn(async () => {
      outboundPeers = [];
    });
    const fakeApi = {
      listPeers,
      connectPeer: vi.fn(),
      createPeerInvite: vi.fn(),
      removePeer,
    } as unknown as ZavodApi;

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        api: fakeApi,
        preferences: prefs,
        initialSectionId: "nodes",
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      const orphanSection = document.querySelector<HTMLElement>(
        '[data-testid="settings-orphan-peers-section"]',
      );
      expect(orphanSection).not.toBeNull();
      expect(orphanSection!.textContent).toContain("broken-hub");

      const disconnectBtn = Array.from(
        orphanSection!.querySelectorAll<HTMLButtonElement>("button"),
      ).find((b) => b.textContent?.trim() === "Отключить")!;
      expect(disconnectBtn).not.toBeUndefined();
      disconnectBtn.click();
      await flushMicrotasks();

      const confirmBtn = Array.from(
        orphanSection!.querySelectorAll<HTMLButtonElement>("button"),
      ).find((b) => b.textContent?.trim() === "Подтвердить отключение")!;
      expect(confirmBtn).not.toBeUndefined();
      confirmBtn.click();
      await flushMicrotasks();

      expect(removePeer).toHaveBeenCalledWith("peer-out-1", "outbound", "bind-out-1");
      expect(document.querySelector('[data-testid="settings-orphan-peers-section"]')).toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("resets NodeDetailView confirmation state when switching directly between two node detail pages via search", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const nodeA = makeRichNode({
      nodeId: "node-a",
      name: "box-a",
      displayName: "Alpha Box",
      role: "node",
    });
    const nodeB = makeRichNode({
      nodeId: "node-b",
      name: "box-b",
      displayName: "Beta Box",
      role: "node",
    });
    const localNode = makeRichNode({
      nodeId: "node-local",
      name: "mac-local",
      displayName: "Mac Local",
      role: "local",
    });

    const fakeApi = {
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: localNode.nodeId, name: localNode.name },
        outbound: [
          {
            id: "out-a",
            bindingId: "bind-a",
            name: "box-a",
            hubUrl: "https://a.example.com",
            hubNodeId: "node-a",
            state: "online",
          },
          {
            id: "out-b",
            bindingId: "bind-b",
            name: "box-b",
            hubUrl: "https://b.example.com",
            hubNodeId: "node-b",
            state: "online",
          },
        ],
        inbound: [],
      }),
      connectPeer: vi.fn(),
      createPeerInvite: vi.fn(),
      removePeer: vi.fn(),
    } as unknown as ZavodApi;

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        api: fakeApi,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "node:node-a",
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode, nodeA, nodeB],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Open remove confirmation on Alpha Box.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-disconnect-btn"]')!
        .click();
      await flushMicrotasks();
      expect(document.querySelector('[data-testid="settings-node-remove-confirm"]')).not.toBeNull();
      expect(
        document.querySelector('[data-testid="settings-node-remove-confirm"]')?.textContent,
      ).toContain("Alpha Box");

      // Jump directly to Beta Box detail via rail search (nodes.identity · Beta Box).
      const searchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-rail-search"]',
      )!;
      searchInput.value = "цвет Beta Box";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      const betaHit = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-search-hit-nodes.identity-node-b"]',
      )!;
      expect(betaHit).not.toBeNull();
      betaHit.click();
      await flushMicrotasks();

      // Beta Box detail page must NOT inherit Alpha Box's confirmRemove dialog.
      expect(document.querySelector('[data-testid="settings-node-detail"]')).not.toBeNull();
      expect(
        document.querySelector<HTMLInputElement>('[data-testid="settings-node-name-input"]')?.value,
      ).toBe("Beta Box");
      expect(document.querySelector('[data-testid="settings-node-remove-confirm"]')).toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("keeps 'Автоматически' after clearing remote NewSessionDefaults even with stale node prop and isolates in-flight save errors on node switch", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    await prefs.loadNodeSettings("node-local", {
      getNodeSettings: vi.fn().mockResolvedValue({ version: 1, settings: {} }),
      updateNodeSettings: vi.fn().mockResolvedValue({ version: 2, settings: {} }),
    });

    const localNode = makeRichNode();
    const remoteNode = makeRichNode({
      nodeId: "node-remote",
      name: "remote-box",
      displayName: "Remote Box",
      role: "node",
      newSessionDefaults: {
        harness: "agy",
        modelId: "claude-sonnet-4-6",
        thinkingLevel: "low",
      },
    });

    let remoteVersion = 4;
    let rejectDeferredSave: ((err: Error) => void) | null = null;
    let saveCallCount = 0;
    const onLoadNodeSettings = vi.fn().mockResolvedValue({
      version: remoteVersion,
      settings: {
        newSessionDefaults: {
          harness: "agy",
          modelId: "claude-sonnet-4-6",
          thinkingLevel: "low",
        },
      },
    });
    const onSaveNodeSettings = vi.fn(
      async (
        _id: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ): Promise<Schemas["NodeSettingsResponse"]> => {
        saveCallCount += 1;
        if (saveCallCount === 1) {
          remoteVersion += 1;
          return { version: remoteVersion, settings: body.settings };
        }
        return new Promise((_resolve, reject) => {
          rejectDeferredSave = reject;
        });
      },
    );

    // Intentionally omit onRefreshNodes so remoteNode.newSessionDefaults stays stale.
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: localNode.nodeId,
        activeNode: remoteNode,
        nodes: [localNode, remoteNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      const trigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="new-session-defaults-trigger"]',
      )!;
      expect(trigger.textContent).not.toContain("Автоматически");

      // Clear remote defaults to Автоматически.
      document
        .querySelector<HTMLButtonElement>('[data-testid="new-session-defaults-auto-btn"]')!
        .click();
      await flushMicrotasks();

      expect(trigger.textContent).toContain("Автоматически");
      expect(
        document.querySelector('[data-testid="new-session-defaults-auto-btn"]'),
      ).toBeNull();

      // Trigger a second remote save that stays in flight, switch to local node, then reject it.
      trigger.click();
      await flushMicrotasks();
      const codexBtn = Array.from(
        document.querySelectorAll<HTMLButtonElement>(
          '[data-testid="new-session-defaults-menu"] button',
        ),
      ).find((b) => b.textContent?.toLowerCase().includes("codex"))!;
      codexBtn.click();
      await flushMicrotasks();
      expect(rejectDeferredSave).not.toBeNull();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-local"]')!
        .click();
      await flushMicrotasks();

      rejectDeferredSave!(new Error("Remote write timed out"));
      await flushMicrotasks();

      // Local node must stay clean and editable (no leaked saveError or stuck saving).
      const section = document.querySelector<HTMLElement>(
        '[data-testid="new-session-defaults-section"]',
      )!;
      expect(section.querySelector('[role="alert"]')).toBeNull();
      const localTrigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="new-session-defaults-trigger"]',
      )!;
      expect(localTrigger.disabled).toBe(false);
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("resolves agents nodeId when nodes populate after modal open and keeps NodeScopeBar visible when selected node disappears", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeRichNode();
    const remoteNode = makeRichNode({
      nodeId: "node-remote",
      name: "remote-box",
      displayName: "Remote Box",
      role: "node",
    });
    const nodesState = createReactiveNodesState([]);

    const modalProps = {
      open: true,
      preferences: prefs,
      localNodeId: localNode.nodeId,
      get nodes() {
        return nodesState.nodes;
      },
      onClose: vi.fn(),
    };

    const comp = mount(SettingsModal, {
      target: host,
      props: modalProps,
    });

    try {
      await flushMicrotasks();
      // Initially no nodes -> empty state without crashing.
      expect(document.querySelector('[data-testid="settings-node-scope-bar"]')).toBeNull();

      // Populate nodes after modal is already open -> agents route resolves automatically.
      nodesState.nodes = [localNode, remoteNode];
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="settings-section-agents"]')).not.toBeNull();
      expect(
        document.querySelector('[data-testid="new-session-defaults-section"]'),
      ).not.toBeNull();
      expect(document.querySelector('[data-testid="settings-node-scope-bar"]')).not.toBeNull();

      // Select remote node, then remove it so only localNode remains.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-remote"]')!
        .click();
      await flushMicrotasks();
      nodesState.nodes = [localNode];
      await flushMicrotasks();

      // Missing selected node on agents must still show NodeScopeBar so user can pick localNode.
      expect(document.querySelector('[data-testid="settings-section-agents"]')).not.toBeNull();
      const scopeChip = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-scope-node-local"]',
      );
      expect(scopeChip).not.toBeNull();
      scopeChip!.click();
      await flushMicrotasks();

      expect(
        document.querySelector('[data-testid="new-session-defaults-section"]'),
      ).not.toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("populates PeerInviteForm from late peersData arrival unless the user already edited the URL", async () => {
    const fakeApi = {
      createPeerInvite: vi.fn(),
    } as unknown as ZavodApi;

    // Case 1: Untouched form receives late peersData with direct listener -> enables direct & fills direct URL.
    const state1 = createReactivePeersDataState(null);
    const comp1 = mount(PeerInviteForm, {
      target: host,
      props: {
        api: fakeApi,
        localLabel: "Mac Studio",
        get peersData() {
          return state1.peersData;
        },
      },
    });
    try {
      await flushMicrotasks();
      const urlInput = host.querySelector<HTMLInputElement>("#zvs-inv-addr")!;
      expect(urlInput.value).toBe(window.location.origin);

      state1.peersData = {
        localNode: { nodeId: "node-local", name: "mac", role: "local" },
        publicUrl: "https://public.example.com",
        direct: { url: "https://10.0.0.5:9443", pin: "sha256:abcdef" },
        outbound: [],
        inbound: [],
      };
      await flushMicrotasks();

      expect(urlInput.value).toBe("https://10.0.0.5:9443");
      const directSwitch = host.querySelector<HTMLButtonElement>(
        'button[role="switch"][aria-label="Прямое подключение по ключу"]',
      );
      expect(directSwitch?.getAttribute("aria-checked")).toBe("true");
    } finally {
      await unmount(comp1);
    }

    // Case 2: Untouched form receives late peersData with publicUrl only -> fills publicUrl.
    const state2 = createReactivePeersDataState(null);
    const comp2 = mount(PeerInviteForm, {
      target: host,
      props: {
        api: fakeApi,
        localLabel: "Mac Studio",
        get peersData() {
          return state2.peersData;
        },
      },
    });
    try {
      await flushMicrotasks();
      const urlInput = host.querySelector<HTMLInputElement>("#zvs-inv-addr")!;
      state2.peersData = {
        localNode: { nodeId: "node-local", name: "mac", role: "local" },
        publicUrl: "https://hub.example.com",
        outbound: [],
        inbound: [],
      };
      await flushMicrotasks();
      expect(urlInput.value).toBe("https://hub.example.com");
    } finally {
      await unmount(comp2);
    }

    // Case 3: User edits URL before peersData arrives -> late peersData must NOT clobber manual input.
    const state3 = createReactivePeersDataState(null);
    const comp3 = mount(PeerInviteForm, {
      target: host,
      props: {
        api: fakeApi,
        localLabel: "Mac Studio",
        get peersData() {
          return state3.peersData;
        },
      },
    });
    try {
      await flushMicrotasks();
      const urlInput = host.querySelector<HTMLInputElement>("#zvs-inv-addr")!;
      urlInput.value = "https://custom.internal:8443";
      urlInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      state3.peersData = {
        localNode: { nodeId: "node-local", name: "mac", role: "local" },
        publicUrl: "https://public.example.com",
        direct: { url: "https://10.0.0.5:9443", pin: "sha256:abcdef" },
        outbound: [],
        inbound: [],
      };
      await flushMicrotasks();

      expect(urlInput.value).toBe("https://custom.internal:8443");
      const directSwitch = host.querySelector<HTMLButtonElement>(
        'button[role="switch"][aria-label="Прямое подключение по ключу"]',
      );
      expect(directSwitch?.getAttribute("aria-checked")).toBe("false");
    } finally {
      await unmount(comp3);
    }
  });

  it("resets HarnessRulesEditor draft/error on node switch, shows empty-filter notice in >=7-node popover, and enforces 44px isPhone touch targets", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.addPermissionRule("codex", "allow", "git status*");
    prefs.setReadingFontSize(18);
    const nodes: NodeInfo[] = Array.from({ length: 7 }, (_, i) =>
      makeRichNode({
        nodeId: i === 0 ? "node-local" : `node-${i}`,
        name: i === 0 ? "mac-local" : `worker-${i}`,
        displayName: i === 0 ? "Mac Studio" : `Worker ${i}`,
        role: i === 0 ? "local" : "node",
      }),
    );
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = "node-local";

    const getAgySharedPermissions = vi.fn().mockResolvedValue({
      version: "v1",
      allow: ["command(go test)"],
      ask: [],
      deny: [],
    });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        isPhone: true,
        preferences: prefs,
        localNodeId: "node-local",
        activeNode: nodes[0],
        nodes,
        agySharedApi: {
          getAgySharedPermissions,
          updateAgySharedPermissions: vi.fn(),
        },
        onLoadNodeSettings: vi.fn().mockResolvedValue({ version: 1, settings: {} }),
        onSaveNodeSettings: vi.fn().mockResolvedValue({ version: 2, settings: {} }),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Expand codex, enter duplicate rule to trigger ruleError, verify 44px chip remove target.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')!
        .click();
      await flushMicrotasks();

      const chipRemoveBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-rule-chip-allow"] button',
      )!;
      expect(chipRemoveBtn.className).toContain("min-h-[44px]");
      expect(chipRemoveBtn.className).toContain("min-w-[44px]");

      const ruleInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-permission-rule-input"]',
      )!;
      ruleInput.value = "git status*";
      ruleInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-permission-rule-add-btn"]')!
        .click();
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="settings-permission-rules"] [role="alert"]'),
      ).not.toBeNull();

      // Open >=7-node switcher popover, test empty filter notice, then switch to Worker 1 -> draft/error reset.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-switcher-btn"]')!
        .click();
      await flushMicrotasks();

      const popoverSearch = document.querySelector<HTMLInputElement>(
        'input[aria-label="Поиск узла"]',
      )!;
      popoverSearch.value = "does-not-exist";
      popoverSearch.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      const emptyEl = document.querySelector('[data-testid="settings-node-switcher-empty"]');
      expect(emptyEl).not.toBeNull();
      expect(emptyEl?.textContent).toContain("does-not-exist");

      popoverSearch.value = "Worker 1";
      popoverSearch.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-1"]')!
        .click();
      await flushMicrotasks();

      const ruleInputAfterSwitch = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-permission-rule-input"]',
      )!;
      expect(ruleInputAfterSwitch.value).toBe("");
      expect(
        document.querySelector('[data-testid="settings-permission-rules"] [role="alert"]'),
      ).toBeNull();

      // Check AgySharedPermissions chip remove 44px target on phone.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-agy"]')!
        .click();
      await flushMicrotasks();
      const agyRemoveBtn = document.querySelector<HTMLButtonElement>(
        'button[aria-label="Удалить command(go test)"]',
      )!;
      expect(agyRemoveBtn.className).toContain("min-h-[44px]");
      expect(agyRemoveBtn.className).toContain("min-w-[44px]");

      // Check SettingsRow reset button 44px target on Display page.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-mobile-back-btn"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushMicrotasks();
      const rowResetBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-reading-font-size-reset"]',
      )!;
      expect(rowResetBtn.className).toContain("h-11");
      expect(rowResetBtn.className).toContain("w-11");

      // Check NodeIdentityEditor color swatch 44px target on Nodes detail page.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-mobile-back-btn"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-nodes"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-row-node-local"]')!
        .click();
      await flushMicrotasks();
      const neutralSwatch = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-color-neutral"]',
      )!;
      const cyanSwatch = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-color-cyan"]',
      )!;
      expect(neutralSwatch.className).toContain("h-11");
      expect(neutralSwatch.className).toContain("w-11");
      expect(cyanSwatch.className).toContain("h-11");
      expect(cyanSwatch.className).toContain("w-11");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("persists and resets node triggerModel in Agents settings", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode();
    let version = 1;
    const savedBodies: Schemas["UpdateNodeSettingsRequest"][] = [];
    const getNodeSettings = vi.fn().mockResolvedValue({
      version,
      settings: {},
    });
    const updateNodeSettings = vi.fn(
      async (_nodeId: string, body: Schemas["UpdateNodeSettingsRequest"]) => {
        savedBodies.push(structuredClone(body));
        version += 1;
        return { version, settings: body.settings };
      },
    );
    await prefs.loadNodeSettings(node.nodeId, { getNodeSettings, updateNodeSettings });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onLoadNodeSettings: getNodeSettings,
        onSaveNodeSettings: updateNodeSettings,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();
      const trigger = document.querySelector<HTMLButtonElement>('[data-testid="trigger-model-trigger"]');
      expect(trigger).not.toBeNull();
      expect(trigger!.textContent).toContain("Модель чата");

      const res = await prefs.setTriggerModel({
        harness: "codex",
        modelId: "gpt-5.4",
        thinkingLevel: "low",
      });
      await flushMicrotasks();
      expect(res.ok).toBe(true);
      expect(savedBodies.at(-1)?.settings.triggerModel).toEqual({
        harness: "codex",
        modelId: "gpt-5.4",
        thinkingLevel: "low",
      });

      expect(
        document.querySelector('[data-testid="trigger-model-chat-btn"]'),
      ).toBeNull();
      const resetBtn = document.querySelector<HTMLButtonElement>('[data-testid="trigger-model-reset-btn"]');
      expect(resetBtn).not.toBeNull();
      resetBtn!.click();
      await flushMicrotasks();
      expect(prefs.triggerModel).toBeUndefined();
      expect(savedBodies.at(-1)?.settings.triggerModel).toBeUndefined();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });
});
