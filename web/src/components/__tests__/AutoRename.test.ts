// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  createApiClient,
  type Capabilities,
  type NodeInfo,
  type Schemas,
} from "../../gen/client.js";
import { ApiError, createZavodApi, type ZavodApi } from "../../lib/api.js";
import {
  createEmptyFirstSendDraft,
  validateLaunchDraft,
} from "../../lib/firstSendState.js";
import { findSettingsMatches } from "../../lib/settingsCatalog.js";
import {
  PreferencesStore,
  type NodeSettingsSyncApi,
} from "../../stores/preferences.svelte.js";
import { SessionStore } from "../../stores/session.svelte.js";
import SessionHeader from "../feed/SessionHeader.svelte";
import SettingsModal from "../sidebar/SettingsModal.svelte";
import {
  activateSession,
  createMemoryStorage,
  createMockApi,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

async function flushMicrotasks(): Promise<void> {
  flushSync();
  await tick();
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

const CAP_AGY_UNAUTH: Capabilities = {
  harness: "agy",
  availability: "auth_required",
  models: [],
  supportsThinking: true,
  supportsSteer: true,
  supportsNativeResume: true,
  supportsSubagents: true,
  dialogAnswerMode: "protocol_acked",
  permissionModes: ["default"],
};

const CAP_CODEX: Capabilities = {
  harness: "codex",
  availability: "ready",
  defaultModelId: "gpt-5.4-mini",
  defaultThinkingLevel: "low",
  models: [
    {
      id: "gpt-5.4",
      displayName: "GPT-5.4",
      thinkingLevels: ["low", "medium", "high"],
    },
    {
      id: "gpt-5.4-mini",
      displayName: "GPT-5.4 Mini",
      thinkingLevels: ["low", "medium"],
    },
  ],
  supportsThinking: true,
  supportsSteer: true,
  supportsNativeResume: false,
  supportsSubagents: true,
  dialogAnswerMode: "protocol_acked",
  permissionModes: ["workspace-write"],
  permissionModeKinds: { "workspace-write": "workspace_on_request" },
};

const CAP_PI: Capabilities = {
  harness: "pi",
  availability: "ready",
  defaultModelId: "claude-haiku-4-5",
  defaultThinkingLevel: "off",
  models: [
    {
      id: "claude-haiku-4-5",
      displayName: "Claude Haiku 4.5",
      thinkingLevels: ["off", "low"],
    },
    {
      id: "claude-sonnet-4-5",
      displayName: "Claude Sonnet 4.5",
      thinkingLevels: ["off", "medium", "high"],
    },
  ],
  supportsThinking: true,
  supportsSteer: true,
  supportsNativeResume: true,
  supportsSubagents: false,
  dialogAnswerMode: "protocol_acked",
  permissionModes: [],
};

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "work-mac",
    role: "local",
    state: "online",
    supportsNodeSettings: true,
    capabilities: [CAP_AGY_UNAUTH, CAP_CODEX, CAP_PI],
    ...overrides,
  };
}

describe("Session Auto-Rename & LLM Title Regeneration", () => {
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
    vi.restoreAllMocks();
  });

  it("validateLaunchDraft sets titleManual only when draft.title has non-whitespace text", () => {
    const node = makeNode({ capabilities: [CAP_CODEX] });
    const baseDraft = {
      ...createEmptyFirstSendDraft(),
      nodeId: node.nodeId,
      harness: "codex",
      modelId: "gpt-5.4",
      thinkingLevel: "low",
      permissionMode: "workspace-write",
      permissionModeKind: "workspace_on_request" as const,
      text: "Исправить кэширование настроек узла",
    };

    const emptyTitle = validateLaunchDraft({ ...baseDraft, title: "   " }, node, []);
    expect(emptyTitle.ok).toBe(true);
    if (emptyTitle.ok) {
      expect(emptyTitle.request.title).toBe("Исправить кэширование настроек узла");
      expect("titleManual" in emptyTitle.request).toBe(false);
    }

    const manualTitle = validateLaunchDraft(
      { ...baseDraft, title: "  Мой ручной заголовок  " },
      node,
      [],
    );
    expect(manualTitle.ok).toBe(true);
    if (manualTitle.ok) {
      expect(manualTitle.request.title).toBe("Мой ручной заголовок");
      expect(manualTitle.request.titleManual).toBe(true);
    }
  });

  it("ZavodApi.regenerateSessionTitle posts to the regenerate-title endpoint and maps API errors", async () => {
    const updatedSession = makeSession({ title: "Сжатый заголовок от LLM" });
    const fetchMock = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        new Response(JSON.stringify(updatedSession), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            code: "conflict",
            message: "Перегенерация уже выполняется",
          }),
          {
            status: 409,
            headers: { "Content-Type": "application/json" },
          },
        ),
      );

    const api = createZavodApi(
      createApiClient({ baseUrl: "http://localhost", fetch: fetchMock }),
      "http://localhost",
      fetchMock,
    );

    const res = await api.regenerateSessionTitle!("node-local", "sess-1");
    expect(res.title).toBe("Сжатый заголовок от LLM");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const req = fetchMock.mock.calls[0]![0] as Request;
    expect(req.method).toBe("POST");
    expect(new URL(req.url, "http://localhost").pathname).toBe(
      "/api/nodes/node-local/sessions/sess-1/regenerate-title",
    );

    await expect(
      api.regenerateSessionTitle!("node-local", "sess-1"),
    ).rejects.toMatchObject({
      name: "ApiError",
      status: 409,
      code: "conflict",
      message: "Перегенерация уже выполняется",
    });
  });

  it("PreferencesStore preserves autoRename across unrelated preference edits, resets, and handles CAS conflicts", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });

    let serverVersion = 3;
    let serverSettings: Schemas["NodeSettings"] = {
      busySubmitMode: "steer",
      actionGroupDefault: "collapsed",
      readingFont: "system",
      feedColumnWidth: "normal",
      notificationsEnabled: false,
      notificationsSound: false,
      harnessDefaultModes: {},
      permissionRules: {},
      autoRename: {
        enabled: true,
        harness: "codex",
        modelId: "gpt-5.4-mini",
        thinkingLevel: "low",
      },
    };
    const putPayloads: Schemas["UpdateNodeSettingsRequest"][] = [];
    let forceConflict = false;

    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(async () => ({
        version: serverVersion,
        updatedAt: "2026-12-16T10:00:00Z",
        settings: serverSettings,
      })),
      updateNodeSettings: vi.fn(async (_nodeId, body) => {
        putPayloads.push(body);
        if (forceConflict || body.expectedVersion !== serverVersion) {
          throw new ApiError(409, "conflict", "version mismatch");
        }
        serverVersion += 1;
        serverSettings = body.settings;
        return {
          version: serverVersion,
          updatedAt: "2026-12-16T10:01:00Z",
          settings: serverSettings,
        };
      }),
    };

    expect(await prefs.loadNodeSettings("node-local", api)).toBe(true);
    expect(prefs.autoRename).toEqual({
      enabled: true,
      harness: "codex",
      modelId: "gpt-5.4-mini",
      thinkingLevel: "low",
    });

    // Editing readingFont MUST preserve autoRename on PUT.
    prefs.setReadingFont("mono");
    await vi.waitFor(() => {
      expect(prefs.serverSyncBusy).toBe(false);
      expect(prefs.serverSyncVersion).toBe(4);
    });
    expect(putPayloads.at(-1)!.settings.readingFont).toBe("mono");
    expect(putPayloads.at(-1)!.settings.autoRename).toEqual({
      enabled: true,
      harness: "codex",
      modelId: "gpt-5.4-mini",
      thinkingLevel: "low",
    });

    // Resetting display section MUST NOT clear or touch autoRename.
    const batch = prefs.resetSection("display");
    expect(batch?.changes.some((c) => c.field === "readingFont")).toBe(true);
    await vi.waitFor(() => {
      expect(prefs.serverSyncBusy).toBe(false);
      expect(prefs.serverSyncVersion).toBe(5);
    });
    expect(prefs.autoRename?.enabled).toBe(true);
    expect(putPayloads.at(-1)!.settings.autoRename?.modelId).toBe("gpt-5.4-mini");

    // Updating autoRename via setAutoRename serializes with concurrent edits without CAS race.
    prefs.setBusySubmitMode("queue");
    const saveRes = await prefs.setAutoRename({
      enabled: true,
      harness: "pi",
      modelId: "claude-haiku-4-5",
      thinkingLevel: "off",
    });
    expect(saveRes.ok).toBe(true);
    expect(prefs.autoRename).toEqual({
      enabled: true,
      harness: "pi",
      modelId: "claude-haiku-4-5",
      thinkingLevel: "off",
    });
    expect(serverSettings.autoRename).toEqual({
      enabled: true,
      harness: "pi",
      modelId: "claude-haiku-4-5",
      thinkingLevel: "off",
    });

    // 409 CAS conflict rolls back in-memory autoRename to last confirmed value and returns conflict=true.
    forceConflict = true;
    const conflictRes = await prefs.setAutoRename({
      enabled: false,
      harness: "pi",
      modelId: "claude-haiku-4-5",
    });
    expect(conflictRes.ok).toBe(false);
    expect(conflictRes.conflict).toBe(true);
    expect(prefs.serverSyncConflict).toBe(true);
    expect(prefs.autoRename).toEqual({
      enabled: true,
      harness: "pi",
      modelId: "claude-haiku-4-5",
      thinkingLevel: "off",
    });

    forceConflict = false;
    expect(await prefs.reloadNodeSettings()).toBe(true);
    expect(prefs.serverSyncConflict).toBe(false);
    expect(prefs.autoRename?.harness).toBe("pi");

    prefs.destroy();
  });

  it("SessionStore.regenerateTitle updates active session title while guarding against session switches", async () => {
    let resolveRegen!: (s: Schemas["Session"]) => void;
    const regenerateSessionTitle = vi.fn(
      () =>
        new Promise<Schemas["Session"]>((resolve) => {
          resolveRegen = resolve;
        }),
    );
    const api = createMockApi({ regenerateSessionTitle });
    const store = new SessionStore({ send: () => true }, api);
    store.open("node-local", "sess-1");
    store.session = makeSession({
      id: "sess-1",
      title: "Исходное название",
      status: "running",
      queuePaused: true,
    });

    const p1 = store.regenerateTitle();
    expect(regenerateSessionTitle).toHaveBeenCalledWith("node-local", "sess-1");
    resolveRegen(
      makeSession({
        id: "sess-1",
        title: "Новое название от модели",
        status: "idle",
        queuePaused: false,
        updatedAt: "2026-12-16T11:00:00Z",
      }),
    );
    const updated = await p1;
    expect(updated?.title).toBe("Новое название от модели");
    // Title and updatedAt update immediately while preserving live WS status/queuePaused.
    expect(store.session?.title).toBe("Новое название от модели");
    expect(store.session?.status).toBe("running");
    expect(store.session?.queuePaused).toBe(true);

    // Switching sessions mid-flight ignores stale response.
    const p2 = store.regenerateTitle();
    store.open("node-local", "sess-2");
    store.session = makeSession({ id: "sess-2", title: "Другая сессия" });
    resolveRegen(makeSession({ id: "sess-1", title: "Устаревшее название" }));
    expect(await p2).toBeNull();
    expect(store.session?.title).toBe("Другая сессия");
  });

  it("SessionHeader hides regenerate button when disabled/read-only, shows loading state, and surfaces errors without closing menu", async () => {
    let resolveRegen!: (s: Schemas["Session"]) => void;
    let rejectRegen!: (err: Error) => void;
    const regenerateSessionTitle = vi
      .fn<NonNullable<ZavodApi["regenerateSessionTitle"]>>()
      .mockImplementationOnce(
        () =>
          new Promise<Schemas["Session"]>((resolve) => {
            resolveRegen = resolve;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise<Schemas["Session"]>((_resolve, reject) => {
            rejectRegen = reject;
          }),
      );

    const stores = createTestStores({ regenerateSessionTitle });
    activateSession(stores, [], { title: "Старое название" });
    const node = makeNode({ autoRenameEnabled: true });

    // Hidden when writeEnabled=false even if autoRenameEnabled=true.
    const readOnlyHeader = mount(SessionHeader, {
      target: host,
      props: {
        session: stores.session.session!,
        sessionStore: stores.session,
        archive: stores.archive,
        node,
        wsConnected: true,
        summarySynced: true,
        writeEnabled: false,
      },
    });
    try {
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="session-header-regenerate-title-btn"]'),
      ).toBeNull();
    } finally {
      unmount(readOnlyHeader);
    }

    // Active header: loading feedback -> success closes menu -> error keeps menu open and displays alert.
    const header = mount(SessionHeader, {
      target: host,
      props: {
        session: stores.session.session!,
        sessionStore: stores.session,
        archive: stores.archive,
        node,
        wsConnected: true,
        summarySynced: true,
        writeEnabled: true,
      },
    });
    try {
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();

      const btn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      expect(btn).not.toBeNull();
      expect(btn.textContent?.trim()).toBe("Перегенерировать название");

      btn.click();
      await flushAll();

      // While running: menu stays open, button disabled with loading copy.
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).not.toBeNull();
      expect(btn.disabled).toBe(true);
      expect(btn.textContent).toContain("Перегенерация…");

      resolveRegen(makeSession({ title: "Обновлённый заголовок" }));
      await flushAll();

      expect(stores.session.session?.title).toBe("Обновлённый заголовок");
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();

      // Reopen menu and verify error handling keeps menu open with alert.
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      const btn2 = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      btn2.click();
      await flushAll();

      rejectRegen(new ApiError(400, "bad_request", "Нет сообщений для генерации названия"));
      await flushAll();

      const menu = document.body.querySelector<HTMLElement>('[data-testid="session-title-menu"]');
      expect(menu).not.toBeNull();
      const alert = menu!.querySelector<HTMLElement>('[role="alert"]');
      expect(alert?.textContent).toContain("Нет сообщений для генерации названия");
      expect(btn2.disabled).toBe(false);
    } finally {
      unmount(header);
    }
  });

  it("registers nodes.autoRename in settingsCatalog for Russian and English queries", () => {
    for (const q of [
      "автопереименование",
      "перегенерировать",
      "заголовок",
      "auto-rename",
      "rename",
      "title",
    ]) {
      expect(
        findSettingsMatches(q, false).some(
          (field) => field.id === "nodes.autoRename" && field.sectionId === "nodes",
        ),
      ).toBe(true);
    }
  });

  it("SettingsModal AutoRenameSection configures local node via ComposerModelMenu, auto-picks ready harness, refreshes nodes, and flags incomplete state", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    let serverVersion = 1;
    let serverSettings: Schemas["NodeSettings"] = {
      busySubmitMode: "steer",
      actionGroupDefault: "collapsed",
      readingFont: "sans",
      feedColumnWidth: "wide",
      notificationsEnabled: false,
      notificationsSound: false,
      harnessDefaultModes: {},
      permissionRules: {},
    };
    const onLoadNodeSettings = vi.fn(async () => ({
      version: serverVersion,
      updatedAt: "2026-12-16T10:00:00Z",
      settings: serverSettings,
    }));
    const onSaveNodeSettings = vi.fn(
      async (_nodeId: string, body: Schemas["UpdateNodeSettingsRequest"]) => {
        expect(body.expectedVersion).toBe(serverVersion);
        serverVersion += 1;
        serverSettings = body.settings;
        return {
          version: serverVersion,
          updatedAt: "2026-12-16T10:01:00Z",
          settings: serverSettings,
        };
      },
    );
    const onRefreshNodes = vi.fn().mockResolvedValue(undefined);
    const node = makeNode();

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "nodes",
        initialFieldId: "nodes.autoRename",
        localNodeId: node.nodeId,
        activeNode: node,
        nodes: [node],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      expect(onLoadNodeSettings).toHaveBeenCalledWith("node-local");
      const section = document.querySelector<HTMLElement>(
        '[data-setting-field="nodes.autoRename"]',
      )!;
      expect(section).not.toBeNull();

      const toggle = document.querySelector<HTMLButtonElement>(
        '[data-testid="auto-rename-toggle"]',
      )!;
      expect(toggle.getAttribute("aria-checked")).toBe("false");

      // Enabling with empty harness/model auto-selects first ready harness with models (codex, skipping unauth agy) + default model & thinking.
      toggle.click();
      await flushMicrotasks();

      expect(toggle.getAttribute("aria-checked")).toBe("true");
      expect(onSaveNodeSettings).toHaveBeenCalledTimes(1);
      expect(serverSettings.readingFont).toBe("sans");
      expect(serverSettings.autoRename).toEqual({
        enabled: true,
        harness: "codex",
        modelId: "gpt-5.4-mini",
        thinkingLevel: "low",
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(1);
      expect(document.querySelector('[data-testid="auto-rename-incomplete-hint"]')).toBeNull();

      // Open ComposerModelMenu, verify popover renders above modal (--zavod-z-popover-top) and switch harness to pi.
      const trigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="auto-rename-model-trigger"]',
      )!;
      expect(trigger.textContent).toContain("GPT-5.4 Mini");
      trigger.click();
      await flushMicrotasks();

      const menu = document.body.querySelector<HTMLElement>(
        '[data-testid="auto-rename-model-menu"]',
      )!;
      expect(menu).not.toBeNull();
      expect(menu.getAttribute("style")).toContain(
        "z-index: var(--zavod-z-popover-top)",
      );
      expect(menu.parentElement?.getAttribute("style")).toContain(
        "z-index: var(--zavod-z-popover-top)",
      );

      const piHarnessBtn = menu.querySelector<HTMLButtonElement>(
        'aside[aria-label="Среда"] button[aria-label="pi"]',
      )!;
      piHarnessBtn.click();
      await flushMicrotasks();

      expect(serverSettings.autoRename).toEqual({
        enabled: true,
        harness: "pi",
        modelId: "claude-haiku-4-5",
        thinkingLevel: "off",
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(2);

      // Select another model and thinking level in pi.
      const sonnetBtn = Array.from(
        menu.querySelectorAll<HTMLButtonElement>('section[aria-label="Модель"] button'),
      ).find((b) => b.textContent?.includes("Claude Sonnet 4.5"))!;
      sonnetBtn.click();
      await flushMicrotasks();

      expect(serverSettings.autoRename).toEqual({
        enabled: true,
        harness: "pi",
        modelId: "claude-sonnet-4-5",
        thinkingLevel: "off",
      });

      const highDepthBtn = Array.from(
        menu.querySelectorAll<HTMLButtonElement>('section[aria-label="Глубина"] button'),
      ).find((b) => b.textContent?.trim() === "high")!;
      highDepthBtn.click();
      await flushAll();

      expect(serverSettings.autoRename).toEqual({
        enabled: true,
        harness: "pi",
        modelId: "claude-sonnet-4-5",
        thinkingLevel: "high",
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(4);
      expect(
        document.body.querySelector('[data-testid="auto-rename-model-menu"]'),
      ).toBeNull();

      // Switching to unauth agy (with empty models) surfaces incomplete hint explaining features remain inactive.
      trigger.click();
      await flushAll();
      const menu2 = document.body.querySelector<HTMLElement>(
        '[data-testid="auto-rename-model-menu"]',
      )!;
      expect(menu2).not.toBeNull();
      const agyBtn = menu2.querySelector<HTMLButtonElement>(
        'aside[aria-label="Среда"] button[aria-label^="agy"]',
      )!;
      agyBtn.click();
      await flushAll();

      const hint = document.querySelector<HTMLElement>(
        '[data-testid="auto-rename-incomplete-hint"]',
      );
      expect(hint).not.toBeNull();
      expect(hint!.textContent).toContain("Перегенерировать название");

      // Turning off keeps saved harness while disabling.
      toggle.click();
      await flushAll();
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      expect(serverSettings.autoRename?.enabled).toBe(false);

      // Rail search inside SettingsModal matches the node and highlights nodes.autoRename.
      const searchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-rail-search"]',
      )!;
      searchInput.value = "автопереименование";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="settings-node-tab-node-local"]'),
      ).not.toBeNull();
      expect(
        document
          .querySelector('[data-setting-field="nodes.autoRename"]')
          ?.classList.contains("arHit"),
      ).toBe(true);
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("SettingsModal AutoRenameSection edits remote node settings with CAS version, preserves unrelated remote fields, handles 409, and handles offline/legacy nodes", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.serverSyncNodeId = "node-local";

    const localNode = makeNode();
    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "Remote Linux",
      role: "node",
      state: "online",
      supportsNodeSettings: true,
      capabilities: [CAP_PI],
    });
    const offlineNode = makeNode({
      nodeId: "node-offline",
      name: "Offline Box",
      role: "node",
      state: "offline",
      supportsNodeSettings: true,
      capabilities: [CAP_PI],
    });
    const legacyNode = makeNode({
      nodeId: "node-legacy",
      name: "Legacy Box",
      role: "node",
      state: "online",
      supportsNodeSettings: false,
      capabilities: [CAP_PI],
    });

    let remoteVersion = 7;
    let remoteSettings: Schemas["NodeSettings"] = {
      busySubmitMode: "queue",
      readingFont: "mono",
      permissionRules: {
        codex: { allow: ["git status*"], deny: [] },
      },
    };
    let forceRemoteConflict = false;

    const onLoadNodeSettings = vi.fn(async (nodeId: string) => {
      expect(nodeId).toBe("node-remote");
      return {
        version: remoteVersion,
        updatedAt: "2026-12-16T10:00:00Z",
        settings: remoteSettings,
      };
    });
    const onSaveNodeSettings = vi.fn(
      async (nodeId: string, body: Schemas["UpdateNodeSettingsRequest"]) => {
        expect(nodeId).toBe("node-remote");
        if (forceRemoteConflict || body.expectedVersion !== remoteVersion) {
          throw new ApiError(409, "conflict", "version mismatch");
        }
        remoteVersion += 1;
        remoteSettings = body.settings;
        return {
          version: remoteVersion,
          updatedAt: "2026-12-16T10:01:00Z",
          settings: remoteSettings,
        };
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
        nodes: [localNode, remoteNode, offlineNode, legacyNode],
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes,
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      expect(onLoadNodeSettings).toHaveBeenCalledTimes(1);
      expect(onLoadNodeSettings).toHaveBeenCalledWith("node-remote");

      const toggle = document.querySelector<HTMLButtonElement>(
        '[data-testid="auto-rename-toggle"]',
      )!;
      toggle.click();
      await flushMicrotasks();

      // Saved with CAS version=7, preserving remote readingFont and permissionRules, without touching local preferences.
      expect(onSaveNodeSettings).toHaveBeenCalledWith("node-remote", {
        expectedVersion: 7,
        settings: {
          busySubmitMode: "queue",
          readingFont: "mono",
          permissionRules: {
            codex: { allow: ["git status*"], deny: [] },
          },
          autoRename: {
            enabled: true,
            harness: "pi",
            modelId: "claude-haiku-4-5",
            thinkingLevel: "off",
          },
        },
      });
      expect(onRefreshNodes).toHaveBeenCalledTimes(1);
      expect(prefs.autoRename).toBeUndefined();

      // Simulate 409 conflict on remote node -> surfaces reload button and recovers on click.
      forceRemoteConflict = true;
      toggle.click();
      await flushMicrotasks();

      const errBanner = document.querySelector<HTMLElement>(
        '[data-testid="auto-rename-error"]',
      );
      expect(errBanner).not.toBeNull();
      expect(errBanner!.textContent).toContain("другом браузере");

      forceRemoteConflict = false;
      const reloadBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="auto-rename-reload-btn"]',
      )!;
      reloadBtn.click();
      await flushMicrotasks();

      expect(document.querySelector('[data-testid="auto-rename-error"]')).toBeNull();

      // Switch to offline node -> renders offline notice without firing load.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-tab-node-offline"]')!
        .click();
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="auto-rename-offline-notice"]'),
      ).not.toBeNull();
      expect(document.querySelector('[data-testid="auto-rename-toggle"]')).toBeNull();

      // Switch to legacy node -> renders unsupported notice without firing load.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-tab-node-legacy"]')!
        .click();
      await flushMicrotasks();
      expect(
        document.querySelector('[data-testid="auto-rename-unsupported-notice"]'),
      ).not.toBeNull();
      expect(document.querySelector('[data-testid="auto-rename-toggle"]')).toBeNull();
      // Only node-remote triggered GETs (initial load + conflict reload).
      expect(onLoadNodeSettings).toHaveBeenCalledTimes(2);
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });
});
