// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type NodeInfo, type Schemas } from "../../gen/client.js";
import { ApiError, createZavodApi } from "../../lib/api.js";
import { findSettingsMatches } from "../../lib/settingsCatalog.js";
import {
  PreferencesStore,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import { ShellStore } from "../../stores/shell.svelte.js";
import SettingsModal from "../sidebar/SettingsModal.svelte";
import { createMockApi } from "./shellFixtures.js";

function createMemoryStorage(): PreferencesStorage & {
  data: Map<string, string>;
} {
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
    name: "work-mac",
    role: "local",
    state: "online",
    capabilities: [
      {
        harness: "agy",
        models: [],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["default"],
      },
      {
        harness: "codex",
        models: [],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: false,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["workspace-write"],
      },
    ],
    ...overrides,
  };
}

function makeLaunchConfig(
  overrides?: Partial<Record<string, Partial<Schemas["HarnessLaunchEntry"]>>>,
): Schemas["NodeHarnessLaunchConfigResponse"] {
  const defaults: Schemas["HarnessLaunchEntry"][] = [
    {
      harness: "agy",
      defaultBinary: "agy",
      command: [],
      env: {},
    },
    {
      harness: "codex",
      defaultBinary: "codex",
      command: [],
      env: {},
    },
    {
      harness: "pi",
      defaultBinary: "pi",
      command: [],
      env: {},
    },
  ];
  return {
    harnesses: defaults.map((entry) => ({
      ...entry,
      ...(overrides?.[entry.harness] ?? {}),
    })),
  };
}

function setInputValue(
  el: HTMLInputElement | HTMLTextAreaElement,
  value: string,
): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("SettingsModal -> Nodes Harness Launch Config UI", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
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
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("exposes nodes.harnessLaunch in settings catalog for proxy/env/wrapper search queries", () => {
    expect(
      findSettingsMatches("прокси", false).some(
        (f) => f.id === "nodes.harnessLaunch" && f.sectionId === "nodes",
      ),
    ).toBe(true);
    expect(
      findSettingsMatches("HTTPS_PROXY", false).some(
        (f) => f.id === "nodes.harnessLaunch",
      ),
    ).toBe(true);
    expect(
      findSettingsMatches("wrapper", false).some(
        (f) => f.id === "nodes.harnessLaunch",
      ),
    ).toBe(true);
  });

  it("loads entries, edits agy command/env, saves + refreshes nodes, and reverts via floating Undo toast", async () => {
    vi.useFakeTimers();
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeNode();
    const initialConfig = makeLaunchConfig({
      codex: {
        command: ["/opt/bin/codex"],
        env: { HTTP_PROXY: "http://127.0.0.1:8080" },
      },
    });
    const onLoad = vi.fn().mockResolvedValue(initialConfig);
    const onSave = vi.fn().mockImplementation(
      async (
        _nodeId: string,
        body: Schemas["UpdateHarnessLaunchConfigRequest"],
      ): Promise<Schemas["NodeHarnessLaunchConfigResponse"]> => ({
        harnesses: initialConfig.harnesses.map((entry) => ({
          ...entry,
          command: [...(body.harnesses[entry.harness]?.command ?? [])],
          env: { ...(body.harnesses[entry.harness]?.env ?? {}) },
        })),
      }),
    );
    const onRefreshNodes = vi.fn().mockResolvedValue(undefined);

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        activeNode: node,
        nodes: [node],
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: onSave,
        onRefreshNodes,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      expect(onLoad).toHaveBeenCalledTimes(1);
      expect(onLoad).toHaveBeenCalledWith("node-local");

      const section = document.querySelector<HTMLElement>(
        '[data-setting-field="nodes.harnessLaunch"]',
      )!;
      expect(section).not.toBeNull();
      expect(section.textContent).toContain("/opt/bin/codex · env: 1");
      // Honest UI: no misleading "настроено" chip on default entries.
      expect(section.textContent).not.toContain("настроено");

      // Switch to agy tab on the unified Harnesses screen (launch section is already expanded for nodes.harnessLaunch).
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();
      expect(section.textContent).toContain("стандартный запуск (agy)");

      const agyCmd = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      )!;
      const agyEnv = document.querySelector<HTMLTextAreaElement>(
        '[data-testid="harness-launch-env-agy"]',
      )!;
      const saveBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="harness-launch-save-agy"]',
      )!;

      // Save is disabled while pristine.
      expect(saveBtn.disabled).toBe(true);

      // Edit agy command and env (using zshrc export paste format)
      setInputValue(agyCmd, "proxychains4 -q agy");
      setInputValue(
        agyEnv,
        'export HTTPS_PROXY="http://127.0.0.1:7890"\nNO_PROXY=localhost,127.0.0.1',
      );
      await flushMicrotasks();

      expect(saveBtn.disabled).toBe(false);
      const secondaryBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="harness-launch-reset-draft-agy"]',
      )!;
      expect(secondaryBtn.textContent?.trim()).toBe("Отменить правки");

      // Save triggers onSaveHarnessLaunchConfig and refreshes nodes
      saveBtn.click();
      await flushMicrotasks();

      expect(onSave).toHaveBeenCalledTimes(1);
      expect(onSave).toHaveBeenCalledWith("node-local", {
        harnesses: {
          agy: {
            command: ["proxychains4", "-q", "agy"],
            env: {
              HTTPS_PROXY: "http://127.0.0.1:7890",
              NO_PROXY: "localhost,127.0.0.1",
            },
          },
          codex: {
            command: ["/opt/bin/codex"],
            env: { HTTP_PROXY: "http://127.0.0.1:8080" },
          },
          pi: {
            command: [],
            env: {},
          },
        },
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(1);
      expect(section.textContent).toContain("proxychains4 -q agy · env: 2");
      expect(saveBtn.disabled).toBe(true);

      // Floating Undo toast appears and clicking "Вернуть" reverts on the node
      const toast = document.querySelector<HTMLElement>(
        '[data-testid="settings-undo-toast"]',
      )!;
      expect(toast).not.toBeNull();
      expect(toast.textContent).toContain("Сохранено");

      const undoBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-undo-btn"]',
      )!;
      expect(undoBtn.textContent?.trim()).toBe("Вернуть");
      undoBtn.click();
      await flushMicrotasks();

      expect(onSave).toHaveBeenCalledTimes(2);
      expect(onSave).toHaveBeenLastCalledWith("node-local", {
        harnesses: {
          agy: { command: [], env: {} },
          codex: {
            command: ["/opt/bin/codex"],
            env: { HTTP_PROXY: "http://127.0.0.1:8080" },
          },
          pi: { command: [], env: {} },
        },
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(2);
      expect(agyCmd.value).toBe("");
      expect(agyEnv.value).toBe("");
      expect(section.textContent).toContain("стандартный запуск (agy)");

      const revertedToast = document.querySelector<HTMLElement>(
        '[data-testid="settings-undo-toast"]',
      )!;
      expect(revertedToast.textContent).toContain("Изменение отменено");
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("shows inline validation errors, disables save, and lets user discard or clear drafts", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node = makeNode();
    const onLoad = vi.fn().mockResolvedValue(
      makeLaunchConfig({
        agy: {
          command: ["proxychains4", "agy"],
          env: { HTTPS_PROXY: "http://proxy:8080" },
        },
      }),
    );
    const onSave = vi.fn();

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        activeNode: node,
        nodes: [node],
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: onSave,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();

      const agyCmd = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      )!;
      const agyEnv = document.querySelector<HTMLTextAreaElement>(
        '[data-testid="harness-launch-env-agy"]',
      )!;
      const saveBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="harness-launch-save-agy"]',
      )!;

      // Invalid quote in command
      setInputValue(agyCmd, 'proxychains4 "unclosed');
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="harness-launch-command-error-agy"]')
          ?.textContent,
      ).toContain("Незакрытая кавычка");
      expect(saveBtn.disabled).toBe(true);

      // Reserved env key in env textarea
      setInputValue(agyEnv, "HTTPS_PROXY=http://proxy:8080\nZAVOD_WATCHDOG_MODE=off");
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="harness-launch-env-error-agy"]')
          ?.textContent,
      ).toContain("Строка 2");
      expect(saveBtn.disabled).toBe(true);

      // Discard restores saved config and clears errors
      const resetBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="harness-launch-reset-draft-agy"]',
      )!;
      expect(resetBtn.textContent?.trim()).toBe("Отменить правки");
      resetBtn.click();
      await flushMicrotasks();

      expect(agyCmd.value).toBe("proxychains4 agy");
      expect(agyEnv.value).toBe("HTTPS_PROXY=http://proxy:8080");
      expect(
        document.querySelector('[data-testid="harness-launch-command-error-agy"]'),
      ).toBeNull();
      expect(
        document.querySelector('[data-testid="harness-launch-env-error-agy"]'),
      ).toBeNull();

      // Clear draft makes save enabled so user can persist empty config
      const clearBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="harness-launch-reset-draft-agy"]',
      )!;
      expect(clearBtn.textContent?.trim()).toBe("Очистить настройки");
      clearBtn.click();
      await flushMicrotasks();

      expect(agyCmd.value).toBe("");
      expect(agyEnv.value).toBe("");
      expect(saveBtn.disabled).toBe(false);
      expect(onSave).not.toHaveBeenCalled();
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("renders offline read-only state without loading and disables inputs when node is offline", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const offlineNode = makeNode({
      nodeId: "node-remote",
      name: "gpu-vm",
      role: "node",
      state: "offline",
    });
    const onLoad = vi.fn().mockResolvedValue(makeLaunchConfig());
    const onSave = vi.fn();

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        activeNode: offlineNode,
        nodes: [offlineNode],
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: onSave,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      expect(onLoad).not.toHaveBeenCalled();
      expect(
        document.querySelector('[data-testid="harness-launch-offline-notice"]'),
      ).not.toBeNull();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();
      const saveBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="harness-launch-save-agy"]',
      )!;
      expect(saveBtn).not.toBeNull();
      expect(saveBtn.disabled).toBe(true);
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("ignores stale load responses when switching nodes rapidly and supports retry on load error", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const nodeA = makeNode({ nodeId: "node-a", name: "mac-a", role: "local" });
    const nodeB = makeNode({ nodeId: "node-b", name: "linux-b", role: "node" });

    let resolveA!: (v: Schemas["NodeHarnessLaunchConfigResponse"]) => void;
    let resolveB!: (v: Schemas["NodeHarnessLaunchConfigResponse"]) => void;
    let loadCalls = 0;

    const onLoad = vi.fn((nodeId: string) => {
      loadCalls += 1;
      if (nodeId === "node-a") {
        return new Promise<Schemas["NodeHarnessLaunchConfigResponse"]>((res) => {
          resolveA = res;
        });
      }
      if (nodeId === "node-b" && loadCalls === 2) {
        return Promise.reject(new Error("Temporary network error"));
      }
      return new Promise<Schemas["NodeHarnessLaunchConfigResponse"]>((res) => {
        resolveB = res;
      });
    });

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        activeNode: nodeA,
        nodes: [nodeA, nodeB],
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: vi.fn(),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();
      expect(onLoad).toHaveBeenCalledWith("node-a");

      // Switch to node-b before node-a resolves; node-b fails first
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-tab-node-b"]')!
        .click();
      await flushMicrotasks();

      expect(
        document.querySelector('[data-testid="harness-launch-load-error"]')
          ?.textContent,
      ).toContain("Temporary network error");

      // Now stale node-a response resolves — must be ignored!
      resolveA(
        makeLaunchConfig({
          agy: { command: ["stale-from-a"], env: {} },
        }),
      );
      await flushMicrotasks();
      expect(document.body.textContent).not.toContain("stale-from-a");

      // Retry node-b succeeds
      document
        .querySelector<HTMLButtonElement>('[data-testid="harness-launch-retry-btn"]')!
        .click();
      await flushMicrotasks();
      resolveB(
        makeLaunchConfig({
          agy: { command: ["proxychains4", "agy-b"], env: {} },
        }),
      );
      await flushMicrotasks();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();
      if (!document.querySelector('[data-testid="harness-launch-command-agy"]')) {
        document
          .querySelector<HTMLButtonElement>('[data-testid="harness-launch-toggle-agy"]')!
          .click();
        await flushMicrotasks();
      }
      const agyCmd = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      )!;
      expect(agyCmd.value).toBe("proxychains4 agy-b");
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("clears previous node launch entries and blocks editing when switching to a node whose load fails or is pending", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const nodeA = makeNode({ nodeId: "node-a", name: "mac-a", role: "local" });
    const nodeB = makeNode({ nodeId: "node-b", name: "linux-b", role: "node" });

    let rejectB!: (err: Error) => void;
    const onLoad = vi.fn((nodeId: string) => {
      if (nodeId === "node-a") {
        return Promise.resolve(
          makeLaunchConfig({
            codex: { command: ["proxychains4", "codex-a"], env: { NODE_A: "1" } },
          }),
        );
      }
      return new Promise<Schemas["NodeHarnessLaunchConfigResponse"]>((_res, rej) => {
        rejectB = rej;
      });
    });
    const onSave = vi.fn();

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        activeNode: nodeA,
        nodes: [nodeA, nodeB],
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: onSave,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();
      expect(document.body.textContent).toContain("proxychains4 codex-a");

      // Switch to node-b while its GET is still pending: node-a entries and editable rows must vanish immediately
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-tab-node-b"]')!
        .click();
      await flushMicrotasks();

      expect(document.body.textContent).not.toContain("proxychains4 codex-a");
      expect(
        document.querySelector('[data-testid="harness-launch-loading"]'),
      ).not.toBeNull();
      expect(
        document.querySelector('[data-testid="harness-launch-toggle-agy"]'),
      ).toBeNull();
      expect(
        document.querySelector('[data-testid="harness-launch-save-agy"]'),
      ).toBeNull();

      // Reject node-b GET: editable rows remain hidden so sibling harnesses cannot be wiped
      rejectB(new Error("Node B unreachable"));
      await flushMicrotasks();

      expect(
        document.querySelector('[data-testid="harness-launch-load-error"]')
          ?.textContent,
      ).toContain("Node B unreachable");
      expect(
        document.querySelector('[data-testid="harness-launch-toggle-agy"]'),
      ).toBeNull();
      expect(onSave).not.toHaveBeenCalled();
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("preserves open drawer, unsaved draft, and loaded state across same-node ShellStore refreshes", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    let refreshCount = 0;
    const api = createMockApi({
      listNodes: vi.fn(async () => {
        refreshCount += 1;
        return {
          localNodeId: "node-a",
          nodes: [
            makeNode({
              nodeId: "node-a",
              name: "mac-a",
              role: "local",
              state: "online",
              nodeEpoch: `epoch-${refreshCount}`,
            }),
          ],
        };
      }),
    });
    const shell = new ShellStore({ send: () => true }, api);
    await shell.loadNodes();

    let savedCfg = makeLaunchConfig({
      agy: { command: ["proxychains4", "agy"], env: {} },
    });
    const onLoad = vi.fn(async () => savedCfg);
    const onSave = vi.fn(
      async (
        _nodeId: string,
        req: Schemas["UpdateHarnessLaunchConfigRequest"],
      ) => {
        savedCfg = makeLaunchConfig({
          agy: req.harnesses.agy,
        });
        return savedCfg;
      },
    );

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        get activeNode() {
          return shell.nodeList[0] ?? null;
        },
        get nodes() {
          return shell.nodeList;
        },
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: onSave,
        onRefreshNodes: (opts) => shell.loadNodes(opts),
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();
      expect(onLoad).toHaveBeenCalledTimes(1);

      // Select agy tab, edit, and save (which triggers onRefreshNodes -> fresh NodeInfo object)
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();

      const agyCmd = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      )!;
      agyCmd.value = "proxychains4 -q agy";
      agyCmd.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      document
        .querySelector<HTMLButtonElement>('[data-testid="harness-launch-save-agy"]')!
        .click();
      await flushMicrotasks();

      expect(onSave).toHaveBeenCalledTimes(1);
      expect(refreshCount).toBe(2);
      // Same-node NodeInfo refresh must NOT re-trigger GET or collapse the open drawer
      expect(onLoad).toHaveBeenCalledTimes(1);
      const stillOpenCmd = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      );
      expect(stillOpenCmd).not.toBeNull();
      expect(stillOpenCmd!.value).toBe("proxychains4 -q agy");

      // Typing an unsaved draft and receiving a live ShellStore refresh must preserve the draft
      stillOpenCmd!.value = "unsaved-wrapper agy";
      stillOpenCmd!.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();

      await shell.loadNodes({ refresh: true });
      await flushMicrotasks();

      expect(refreshCount).toBe(3);
      expect(onLoad).toHaveBeenCalledTimes(1);
      expect(
        document.querySelector<HTMLInputElement>(
          '[data-testid="harness-launch-command-agy"]',
        )?.value,
      ).toBe("unsaved-wrapper agy");
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("does not replay stale Undo launchSync when remounting NodeLaunchSection after a newer save", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const nodeA = makeNode({ nodeId: "node-a", name: "mac-a", role: "local" });
    let serverCfg = makeLaunchConfig({
      agy: { command: ["v0-agy"], env: {} },
    });

    const onLoad = vi.fn(async () => serverCfg);
    const onSave = vi.fn(
      async (
        _nodeId: string,
        req: Schemas["UpdateHarnessLaunchConfigRequest"],
      ) => {
        serverCfg = makeLaunchConfig({
          agy: req.harnesses.agy,
          codex: req.harnesses.codex,
          pi: req.harnesses.pi,
        });
        return serverCfg;
      },
    );

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.harnessLaunch",
        activeNode: nodeA,
        nodes: [nodeA],
        onLoadHarnessLaunchConfig: onLoad,
        onSaveHarnessLaunchConfig: onSave,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      // Save v1 on agy tab
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();
      const cmdInput1 = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      )!;
      cmdInput1.value = "v1-agy";
      cmdInput1.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="harness-launch-save-agy"]')!
        .click();
      await flushMicrotasks();

      // Undo back to v0 (populates launchSync in SettingsModal)
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!
        .click();
      await flushMicrotasks();
      expect(
        document.querySelector<HTMLInputElement>(
          '[data-testid="harness-launch-command-agy"]',
        )?.value,
      ).toBe("v0-agy");

      // Save v2
      const cmdInput2 = document.querySelector<HTMLInputElement>(
        '[data-testid="harness-launch-command-agy"]',
      )!;
      cmdInput2.value = "v2-agy";
      cmdInput2.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="harness-launch-save-agy"]')!
        .click();
      await flushMicrotasks();
      expect(document.body.textContent).toContain("v2-agy");

      // Navigate away to Node overview and back to Harnesses (remounts NodeHarnessesSection)
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-sub-node-a-node"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-session"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-access-tab-agy"]')!
        .click();
      await flushMicrotasks();

      expect(document.body.textContent).toContain("v2-agy");
      expect(document.body.textContent).not.toContain("v0-agy");
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("calls GET and PUT /api/nodes/{nodeId}/harness-launch-config via createZavodApi with standard ApiError handling", async () => {
    const sample = makeLaunchConfig({
      agy: { command: ["proxychains4", "agy"], env: { HTTPS_PROXY: "http://p:8080" } },
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const req = input instanceof Request ? input : new Request(input, init);
      const url = new URL(req.url, "http://example.test");
      if (url.pathname === "/api/nodes/node-1/harness-launch-config" && req.method === "GET") {
        return new Response(JSON.stringify(sample), {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      }
      if (url.pathname === "/api/nodes/node-1/harness-launch-config" && req.method === "PUT") {
        const body = (await req.json()) as Schemas["UpdateHarnessLaunchConfigRequest"];
        expect(body).toEqual({
          harnesses: {
            agy: { command: ["proxychains4", "agy"], env: { HTTPS_PROXY: "http://p:8080" } },
          },
        });
        return new Response(JSON.stringify(sample), {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      }
      return new Response(
        JSON.stringify({ code: "node_offline", message: "Node is offline" }),
        { status: 503, headers: { "content-type": "application/json" } },
      );
    });

    const api = createZavodApi(
      createApiClient({ baseUrl: "http://example.test", fetch: fetchMock }),
      "http://example.test",
      fetchMock,
    );

    expect(await api.getHarnessLaunchConfig!("node-1")).toEqual(sample);
    expect(
      await api.updateHarnessLaunchConfig!("node-1", {
        harnesses: {
          agy: { command: ["proxychains4", "agy"], env: { HTTPS_PROXY: "http://p:8080" } },
        },
      }),
    ).toEqual(sample);

    await expect(api.getHarnessLaunchConfig!("node-offline")).rejects.toSatisfy(
      (err: unknown) => err instanceof ApiError && err.isNodeOffline && err.status === 503,
    );
  });
});
