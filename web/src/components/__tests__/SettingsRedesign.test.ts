// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, Schemas } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { defaultNodeIcon, resolveNodeIcon } from "../../lib/nodeIcons.js";
import { findSettingsMatches, SETTINGS_FIELDS } from "../../lib/settingsCatalog.js";
import {
  PreferencesStore,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import { UpdatesStore } from "../../stores/updates.svelte.js";
import SettingsModal from "../settings/SettingsModal.svelte";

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
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "macbook-pro",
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
        models: [],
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
        models: [],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "written_to_stdin",
        permissionModes: ["default", "accept-edits", "auto", "zavod-auto-approve", "plan"],
        permissionModeKinds: {
          default: "manual",
          "accept-edits": "accept_edits",
          auto: "automatic",
          "zavod-auto-approve": "zavod_auto_approve",
          plan: "plan",
        },
        defaultPermissionMode: "default",
      },
    ],
    ...overrides,
  };
}

describe("Settings redesign contracts", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    document.documentElement.style.removeProperty("--zavod-reading-font-size");
    Object.defineProperty(window, "matchMedia", {
      writable: true,
      configurable: true,
      value: vi.fn().mockImplementation((query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(() => false),
      })),
    });
  });

  afterEach(() => {
    host.remove();
    document.body.innerHTML = "";
    document.documentElement.style.removeProperty("--zavod-reading-font-size");
    vi.restoreAllMocks();
  });

  it("reuses ComposerAccessMenu on both codex and agy tabs and never renders active session banner", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeNode();
    prefs.serverSyncLoaded = true;
    prefs.serverSyncNodeId = node.nodeId;
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        activeNode: node,
        localNodeId: node.nodeId,
        nodes: [node],
        session: {
          id: "sess-active-1",
          title: "Should Never Show In Settings",
          harness: "agy",
          permissionMode: "auto",
        } as unknown as Parameters<typeof SettingsModal>[1]["session"],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Active session banner must NOT appear in Settings.
      expect(document.body.textContent).not.toContain("Открытая сессия");
      expect(document.body.textContent).not.toContain("Should Never Show In Settings");

      // Both codex and agy expose ComposerAccessMenu directly in the accordion rows without expanding.
      const codexTrigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-access-mode-codex"]',
      )!;
      expect(codexTrigger).not.toBeNull();
      expect(codexTrigger.tagName).toBe("BUTTON");
      expect(codexTrigger.getAttribute("aria-haspopup")).toBe("menu");

      codexTrigger.click();
      await flushMicrotasks();
      const codexMenu = document.querySelector<HTMLElement>(
        '[data-testid="pref-access-mode-codex-menu"]',
      )!;
      expect(codexMenu).not.toBeNull();
      expect(codexMenu.parentElement?.getAttribute("style") ?? "").toContain(
        "z-index: var(--zavod-z-popover-top)",
      );
      expect(codexMenu.querySelectorAll("[data-permission-mode]").length).toBe(3);
      document
        .querySelector<HTMLButtonElement>(
          '[data-testid="pref-access-mode-codex-menu"] [data-permission-mode="read-only"]',
        )!
        .click();
      await flushMicrotasks();
      expect(prefs.harnessDefaultModes.codex).toBe("read-only");

      // Adjacent agy row reuses the exact same ComposerAccessMenu contract directly in the row.
      const agyTrigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-access-mode-agy"]',
      )!;
      expect(agyTrigger).not.toBeNull();
      expect(agyTrigger.tagName).toBe("BUTTON");
      expect(agyTrigger.getAttribute("aria-haspopup")).toBe("menu");

      agyTrigger.click();
      await flushMicrotasks();
      expect(
        document.querySelectorAll('[data-testid="pref-access-mode-agy-menu"] [data-permission-mode]')
          .length,
      ).toBe(5);
      document
        .querySelector<HTMLButtonElement>(
          '[data-testid="pref-access-mode-agy-menu"] [data-permission-mode="accept-edits"]',
        )!
        .click();
      await flushMicrotasks();
      expect(prefs.harnessDefaultModes.agy).toBe("accept-edits");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("renders font options in their own font-family, steps readingFontSize across 10..28, uses real TurnCard preview, and SegmentedControl for feed width", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "display",
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Real TurnCard feed preview must render actual user bubble, X-Ray action strip, and MarkdownBody.
      const preview = document.querySelector<HTMLElement>('[data-testid="pref-feed-preview"]')!;
      expect(preview.querySelector('[data-user-bubble="true"]')).not.toBeNull();
      expect(preview.querySelector('[data-action-group-toggle="true"]')).not.toBeNull();
      expect(preview.querySelector(".markdown-body")).not.toBeNull();

      // Reading font SelectMenu renders each option in its own fontFamily.
      const fontTrigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-reading-font"]',
      )!;
      fontTrigger.click();
      await flushMicrotasks();

      const monoOpt = document.querySelector<HTMLElement>(
        '[data-testid="pref-reading-font-opt-mono"]',
      )!;
      const sansOpt = document.querySelector<HTMLElement>(
        '[data-testid="pref-reading-font-opt-sans"]',
      )!;
      expect(monoOpt.innerHTML).toContain("var(--font-mono)");
      expect(sansOpt.innerHTML).toContain("Avenir Next");
      monoOpt.click();
      await flushMicrotasks();
      expect(prefs.readingFont).toBe("mono");

      // Reading font size stepper updates store + CSS custom property by 1px steps.
      const sizeValue = document.querySelector<HTMLElement>(
        '[data-testid="pref-reading-font-size-value"]',
      )!;
      const incBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-reading-font-size-inc"]',
      )!;
      const decBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-reading-font-size-dec"]',
      )!;
      expect(sizeValue.textContent?.trim()).toBe("15 px");
      incBtn.click();
      incBtn.click();
      await flushMicrotasks();
      expect(prefs.readingFontSize).toBe(17);
      expect(sizeValue.textContent?.trim()).toBe("17 px");
      expect(document.documentElement.style.getPropertyValue("--zavod-reading-font-size")).toBe(
        "17px",
      );
      decBtn.click();
      await flushMicrotasks();
      expect(prefs.readingFontSize).toBe(16);

      // Feed column width uses SegmentedControl radiogroup.
      const widthGroup = document.querySelector<HTMLElement>(
        '[data-testid="pref-feed-column-width"]',
      )!;
      expect(widthGroup.getAttribute("role")).toBe("radiogroup");
      const wideRadio = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-width-wide"]',
      )!;
      expect(wideRadio.getAttribute("role")).toBe("radio");
      wideRadio.click();
      await flushMicrotasks();
      expect(prefs.feedColumnWidth).toBe("wide");
      expect(wideRadio.getAttribute("aria-checked")).toBe("true");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("saves unified node-level name & icon on remote nodes with CAS and locks offline/legacy nodes", async () => {
    expect(defaultNodeIcon("darwin/arm64", true)).toBe("apple");
    expect(defaultNodeIcon("linux/amd64", false)).toBe("server");
    expect(
      resolveNodeIcon({
        nodeId: "n1",
        role: "node",
        platform: "linux/amd64",
        icon: "cpu",
      }),
    ).toBe("cpu");

    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeNode();
    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "gpu-box",
      role: "node",
      platform: "linux/amd64",
      displayName: "GPU Box",
      icon: "server",
    });
    const offlineNode = makeNode({
      nodeId: "node-offline",
      name: "sleepy-box",
      role: "node",
      state: "offline",
      platform: "linux/amd64",
    });

    const onLoadNodeSettings = vi.fn(
      async (): Promise<Schemas["NodeSettingsResponse"]> => ({
        version: 4,
        settings: {
          readingFont: "mono",
          nodeDisplayName: "GPU Box",
          nodeIcon: "server",
        },
      }),
    );
    const onSaveNodeSettings = vi.fn(
      async (
        _nodeId: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ): Promise<Schemas["NodeSettingsResponse"]> => ({
        version: body.expectedVersion + 1,
        settings: body.settings,
      }),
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
        nodes: [localNode, remoteNode, offlineNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      const nameInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-node-name-input"]',
      )!;
      expect(nameInput.value).toBe("GPU Box");

      // Pick CPU icon -> saves immediately with CAS version 4 preserving readingFont.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-icon-cpu"]')!
        .click();
      await flushMicrotasks();

      expect(onSaveNodeSettings).toHaveBeenCalledWith("node-remote", {
        expectedVersion: 4,
        settings: {
          readingFont: "mono",
          nodeDisplayName: "GPU Box",
          nodeIcon: "cpu",
        },
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(1);

      // Update display name -> saves with incremented CAS version 5 and preserves just-saved cpu icon!
      nameInput.value = "Production GPU";
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-name-save-btn"]')!
        .click();
      await flushMicrotasks();

      expect(onSaveNodeSettings).toHaveBeenLastCalledWith("node-remote", {
        expectedVersion: 5,
        settings: {
          readingFont: "mono",
          nodeDisplayName: "Production GPU",
          nodeIcon: "cpu",
        },
      });

      // Return to node list and open offline node -> identity controls are read-only.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-back-btn"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-row-node-offline"]')!
        .click();
      await flushMicrotasks();

      const offlineInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-node-name-input"]',
      )!;
      expect(offlineInput.disabled).toBe(true);
      const offlineCpu = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-icon-cpu"]',
      )!;
      expect(offlineCpu.disabled).toBe(true);
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("manages peers inside Nodes section, resolves outbound hubNodeId/id, formats CLI pin, routes updates deep-link without nested modals, and routes catalog fields cleanly", async () => {
    expect(SETTINGS_FIELDS.find((f) => f.id === "actionGroupDefault")?.sectionId).toBe("display");
    expect(SETTINGS_FIELDS.find((f) => f.id === "nodes.connections")?.sectionId).toBe("nodes");
    expect(SETTINGS_FIELDS.some((f) => f.id.startsWith("session."))).toBe(false);
    expect(findSettingsMatches("среды", true).some((f) => f.id === "harnessDefaultModes")).toBe(
      true,
    );
    expect(findSettingsMatches("среды", true).some((f) => f.id === "nodes.harnessLaunch")).toBe(
      true,
    );

    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeNode();
    const remoteHub = makeNode({
      nodeId: "hub-remote-99",
      name: "eu-server",
      displayName: "EU Production",
      role: "hub",
      icon: "cloud",
      platform: "linux/amd64",
    });
    const removePeer = vi.fn().mockResolvedValue({ ok: true });
    const pin64 = "a".repeat(64);
    const createPeerInvite = vi.fn().mockResolvedValue({
      id: "inv-1",
      name: "laptop-2",
      token: "tok-secret-123",
      expiresAt: "2026-12-18T00:00:00Z",
    });
    const listPeers = vi.fn().mockResolvedValue({
      localNode: { nodeId: node.nodeId, name: node.name },
      direct: { url: "https://192.168.1.10:7444", pin: pin64 },
      outbound: [
        {
          id: "out-entry-7",
          bindingId: "bind-out-7",
          peerId: node.nodeId,
          hubNodeId: remoteHub.nodeId,
          name: "eu-server",
          hubUrl: "https://eu.example.com",
          online: true,
          lastError: "",
        },
      ],
      inbound: [
        {
          bindingId: "bind-in-1",
          peerId: "peer-12345678",
          name: "worker-eu",
          online: true,
        },
      ],
    });
    const fakeApi = {
      listPeers,
      createPeerInvite,
      removePeer,
      checkNodeUpdate: vi.fn(),
      getNodeUpdateStatus: vi.fn(),
    } as unknown as ZavodApi;
    const updates = new UpdatesStore(fakeApi);

    // Deep-link "updates" closes Settings and invokes onOpenUpdates (no nested modals).
    const updatesOnClose = vi.fn();
    const onOpenUpdates = vi.fn();
    const updatesProbe = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "updates",
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node, remoteHub],
        onOpenUpdates,
        onClose: updatesOnClose,
      },
    });
    await flushMicrotasks();
    expect(updatesOnClose).toHaveBeenCalledTimes(1);
    expect(onOpenUpdates).toHaveBeenCalledTimes(1);
    await unmount(updatesProbe);

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        api: fakeApi,
        updates,
        preferences: prefs,
        initialSectionId: "peers",
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node, remoteHub],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();
      expect(document.querySelector('[data-testid="settings-section-nodes"]')).not.toBeNull();
      expect(listPeers).toHaveBeenCalledTimes(1);
      // Outbound peer resolves remote hub display name (not local node).
      expect(document.body.textContent).toContain("EU Production");
      expect(document.body.textContent).toContain("worker-eu");

      // Open remoteHub detail to disconnect outbound peer with peer.id ("out-entry-7"), NOT local nodeId.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-row-hub-remote-99"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-disconnect-btn"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-remove-confirm-btn"]')!
        .click();
      await flushMicrotasks();
      await flushMicrotasks();
      expect(removePeer).toHaveBeenCalledWith("out-entry-7", "outbound", "bind-out-7");
      expect(document.querySelector('[data-testid="settings-node-detail"]')).toBeNull();

      // Back on list: revoke unmatched inbound peer passes peer.peerId + bindingId.
      const revokeBtn = Array.from(document.querySelectorAll("button")).find(
        (b) => b.textContent?.trim() === "Отозвать доступ",
      )!;
      revokeBtn.click();
      await flushMicrotasks();
      const confirmRevoke = Array.from(document.querySelectorAll("button")).find(
        (b) => b.textContent?.trim() === "Подтвердить отзыв",
      )!;
      confirmRevoke.click();
      await flushMicrotasks();
      expect(removePeer).toHaveBeenCalledWith("peer-12345678", "inbound", "bind-in-1");

      // Open connect/invite panel and generate direct TLS invite CLI command with --name and --pin.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-nodes-connect-btn"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-peers-invite-tab"]')!
        .click();
      await flushMicrotasks();
      const inviteNameInput = document.querySelector<HTMLInputElement>("#zvs-inv-name")!;
      inviteNameInput.value = "laptop-2";
      inviteNameInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      inviteNameInput.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushMicrotasks();
      const cliBtn = Array.from(document.querySelectorAll("button")).find(
        (b) => b.textContent?.includes("Команда для командной строки"),
      )!;
      cliBtn.click();
      await flushMicrotasks();
      expect(document.body.textContent).toContain("--name laptop-2");
      expect(document.body.textContent).toContain(`--pin ${pin64}`);
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("gates local node identity edits until server sync is loaded and preserves unsaved nameDraft when picking an icon", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeNode({ displayName: "MacBook" });

    // Before serverSyncLoaded: local node identity controls are gated (never silently drop icon).
    const compUnloaded = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode],
        onClose: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      const nameInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-node-name-input"]',
      )!;
      expect(nameInput.disabled).toBe(true);
      expect(document.body.textContent).toContain("Загрузка настроек узла");
    } finally {
      await unmount(compUnloaded);
    }

    // With remote node: typing an unsaved name draft and picking an icon must NOT wipe nameDraft.
    const remoteNode = makeNode({
      nodeId: "node-remote-2",
      name: "linux-box",
      displayName: "Linux Box",
      role: "node",
      icon: "server",
      platform: "linux/amd64",
    });
    const onLoadNodeSettings = vi.fn(
      async (): Promise<Schemas["NodeSettingsResponse"]> => ({
        version: 2,
        settings: { nodeDisplayName: "Linux Box", nodeIcon: "server" },
      }),
    );
    const onSaveNodeSettings = vi.fn(
      async (
        _nodeId: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ): Promise<Schemas["NodeSettingsResponse"]> => ({
        version: body.expectedVersion + 1,
        settings: body.settings,
      }),
    );
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "node:node-remote-2",
        localNodeId: localNode.nodeId,
        activeNode: localNode,
        nodes: [localNode, remoteNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onClose: vi.fn(),
      },
    });
    try {
      await flushMicrotasks();
      const nameInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-node-name-input"]',
      )!;
      nameInput.value = "Unsaved Draft Name";
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-icon-cloud"]')!
        .click();
      await flushMicrotasks();

      expect(nameInput.value).toBe("Unsaved Draft Name");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("marks only the actual localNodeId as 'этот' and treats remote peers with role='local' as remote", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localMac = makeNode({
      nodeId: "sc-mac-02104",
      name: "sc-mac-02104",
      role: "local",
      platform: "darwin/arm64",
    });
    const remotePeerAlsoLocalRole = makeNode({
      nodeId: "agent-dev",
      name: "agent-dev",
      role: "local",
      platform: "linux/amd64",
    });
    const onLoadNodeSettings = vi.fn(
      async (): Promise<Schemas["NodeSettingsResponse"]> => ({
        version: 2,
        settings: { nodeDisplayName: "Agent Dev", nodeIcon: "server" },
      }),
    );

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        localNodeId: localMac.nodeId,
        activeNode: localMac,
        nodes: [remotePeerAlsoLocalRole, localMac],
        onLoadNodeSettings,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Switching to remotePeerAlsoLocalRole via NodeScopeBar must load its remote NodeSettings, not treat it as local.
      const remoteChip = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-scope-agent-dev"]',
      )!;
      expect(remoteChip).not.toBeNull();
      remoteChip.click();
      await flushMicrotasks();
      expect(onLoadNodeSettings).toHaveBeenCalledWith("agent-dev");

      // In Узлы list, only localMac is labeled "Этот узел" even though agent-dev also has role='local'.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-nodes"]')!
        .click();
      await flushMicrotasks();
      const localRow = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-row-sc-mac-02104"]',
      )!;
      const remoteRow = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-row-agent-dev"]',
      )!;
      expect(localRow.textContent).toContain("Этот узел");
      expect(remoteRow.textContent).not.toContain("Этот узел");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("propagates remote settings load error into AutoRenameSection with retry, and locks harness controls during local 409 conflict", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const localNode = makeNode({ nodeId: "node-local", name: "mac-local", role: "local" });
    const remoteNode = makeNode({ nodeId: "node-remote", name: "linux-remote", role: "local" });

    let remoteFail = true;
    const onLoadNodeSettings = vi.fn(
      async (nodeId: string): Promise<Schemas["NodeSettingsResponse"]> => {
        if (nodeId === "node-remote" && remoteFail) {
          throw new Error("remote node settings unreachable");
        }
        return { version: 3, settings: {} };
      },
    );

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "agents",
        localNodeId: localNode.nodeId,
        activeNode: remoteNode,
        nodes: [localNode, remoteNode],
        onLoadNodeSettings,
        onSaveNodeSettings: vi.fn(async () => ({ version: 4, settings: {} })),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Remote load error must surface inside AutoRenameSection (not blank box) with single initial GET.
      expect(onLoadNodeSettings).toHaveBeenCalledTimes(1);
      const autoRename = document.querySelector<HTMLElement>(
        '[data-testid="auto-rename-section"]',
      )!;
      expect(autoRename.textContent).toContain("remote node settings unreachable");

      // Retry recovers both parent cache and AutoRenameSection.
      remoteFail = false;
      const retryBtn = autoRename.querySelector<HTMLButtonElement>("button")!;
      retryBtn.click();
      await flushMicrotasks();
      expect(autoRename.querySelector('[data-testid="auto-rename-toggle"]')).not.toBeNull();

      // Local 409 conflict must lock harness mode and permission rule controls on local node.
      prefs.serverSyncNodeId = localNode.nodeId;
      prefs.serverSyncLoaded = true;
      prefs.serverSyncConflict = true;
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-node-local"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-codex"]')!
        .click();
      await flushMicrotasks();
      const codexTrigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-access-mode-codex"]',
      )!;
      const ruleInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-permission-rule-input"]',
      )!;
      expect(codexTrigger.disabled).toBe(true);
      expect(ruleInput.disabled).toBe(true);
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });
});
