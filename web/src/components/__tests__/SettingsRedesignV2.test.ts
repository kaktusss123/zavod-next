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
import SettingsModal from "../sidebar/SettingsModal.svelte";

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

  it("renders pi without permission mode selector or rules section, keeping only launch & env", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode();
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

      // All 48 icons rendered without visible text labels (accessible via title & aria-label).
      for (const opt of NODE_ICON_OPTIONS) {
        const btn = document.querySelector<HTMLButtonElement>(
          `[data-testid="settings-node-icon-${opt.id}"]`,
        );
        expect(btn).not.toBeNull();
        expect(btn!.textContent?.trim()).toBe("");
        expect(btn!.getAttribute("aria-label")).toBe(`Иконка: ${opt.label}`);
        expect(btn!.getAttribute("title")).toBe(opt.label);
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

  it("toggles notification events with undo + section reset, shows honest local-node subtitle, and supports per-row reset on Display", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeRichNode({ displayName: "Workstation" });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "delivery",
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Honest Interface subtitle names the local node.
      expect(document.body.textContent).toContain(
        "Общие для всех браузеров, открытых через Workstation.",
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

      // Toggle again and confirm delivery section reset includes notificationEvents.
      turnCompletedBtn.click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-section-btn"]')!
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
      });

      // Switch to Лента и чтение -> change readingFontSize -> per-row reset restores default.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushMicrotasks();
      expect(document.body.textContent).toContain(
        "Общие для всех браузеров, открытых через Workstation.",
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
});
