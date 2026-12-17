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
import { LayoutStore } from "../../stores/layout.svelte.js";
import App from "../../App.svelte";
import AppHeader from "../ui/AppHeader.svelte";
import SessionHeader from "../feed/SessionHeader.svelte";
import AutoRenameSection from "../sidebar/AutoRenameSection.svelte";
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
      serviceTiers: [{ id: "priority", name: "Fast", description: "2x speed" }],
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

  it("PreferencesStore.setAutoRename drains overlapping reloads and rolls back to latest confirmed lastSyncedAutoRename", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });

    let serverVersion = 1;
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
      },
    };

    const loadResolvers: Array<{
      resolve: (res: Schemas["NodeSettingsResponse"]) => void;
      reject: (err: Error) => void;
    }> = [];
    const putResolvers: Array<{
      body: Schemas["UpdateNodeSettingsRequest"];
      resolve: (res: Schemas["NodeSettingsResponse"]) => void;
      reject: (err: Error) => void;
    }> = [];

    const api: NodeSettingsSyncApi = {
      getNodeSettings: vi.fn(
        () =>
          new Promise<Schemas["NodeSettingsResponse"]>((resolve, reject) => {
            loadResolvers.push({ resolve, reject });
          }),
      ),
      updateNodeSettings: vi.fn(
        (_nodeId, body) =>
          new Promise<Schemas["NodeSettingsResponse"]>((resolve, reject) => {
            putResolvers.push({ body, resolve, reject });
          }),
      ),
    };

    // Overlapping reloadNodeSettings while setAutoRename is waiting on Load 1:
    // setAutoRename must drain Load 2 before sending PUT (never returning { ok: true } without PUT).
    const load1 = prefs.loadNodeSettings("node-local", api);
    const saveAfterLoads = prefs.setAutoRename({
      enabled: true,
      harness: "pi",
      modelId: "claude-haiku-4-5",
    });
    const load2 = prefs.reloadNodeSettings();
    expect(loadResolvers).toHaveLength(2);

    // Resolve stale Load 1 first; Load 2 is still in flight so no PUT may be sent yet.
    loadResolvers[0]!.resolve({
      version: 1,
      updatedAt: "2026-12-16T10:00:00Z",
      settings: serverSettings,
    });
    await load1;
    await Promise.resolve();
    expect(putResolvers).toHaveLength(0);

    // Resolve Load 2 with version=5; now setAutoRename sends PUT with expectedVersion=5.
    serverVersion = 5;
    loadResolvers[1]!.resolve({
      version: serverVersion,
      updatedAt: "2026-12-16T10:01:00Z",
      settings: serverSettings,
    });
    await load2;
    await vi.waitFor(() => {
      expect(putResolvers).toHaveLength(1);
    });
    expect(putResolvers[0]!.body.expectedVersion).toBe(5);
    expect(putResolvers[0]!.body.settings.autoRename).toEqual({
      enabled: true,
      harness: "pi",
      modelId: "claude-haiku-4-5",
    });

    serverVersion = 6;
    serverSettings = putResolvers[0]!.body.settings;
    putResolvers[0]!.resolve({
      version: serverVersion,
      updatedAt: "2026-12-16T10:02:00Z",
      settings: serverSettings,
    });
    expect(await saveAfterLoads).toEqual({ ok: true });

    // If an overlapping reload fails, setAutoRename must report ok:false instead of falsely succeeding.
    const load3 = prefs.reloadNodeSettings();
    const saveAfterFailedReload = prefs.setAutoRename({
      enabled: false,
      harness: "pi",
      modelId: "claude-haiku-4-5",
    });
    loadResolvers[2]!.reject(new Error("reload network failure"));
    expect(await load3).toBe(false);
    const failedReloadRes = await saveAfterFailedReload;
    expect(failedReloadRes.ok).toBe(false);
    expect(putResolvers).toHaveLength(1);

    // Recover with a clean reload, then test queued saves where PUT #1 commits B and PUT #2 fails with 409:
    // rollback must restore B (latest confirmed lastSyncedAutoRename), NOT stale pre-await A.
    const load4 = prefs.reloadNodeSettings();
    loadResolvers[3]!.resolve({
      version: serverVersion,
      updatedAt: "2026-12-16T10:03:00Z",
      settings: serverSettings, // currently pi / claude-haiku-4-5 (A)
    });
    expect(await load4).toBe(true);

    const saveB = prefs.setAutoRename({
      enabled: true,
      harness: "codex",
      modelId: "gpt-5.4",
    });
    await vi.waitFor(() => {
      expect(putResolvers).toHaveLength(2);
    });
    // While PUT for B is still in flight, queue C.
    const saveC = prefs.setAutoRename({
      enabled: true,
      harness: "pi",
      modelId: "claude-sonnet-4-5",
    });

    // Confirm PUT for B -> server now holds B at version 7.
    serverVersion = 7;
    serverSettings = putResolvers[1]!.body.settings;
    putResolvers[1]!.resolve({
      version: serverVersion,
      updatedAt: "2026-12-16T10:04:00Z",
      settings: serverSettings,
    });

    // Next queued PUT for C fails with 409 conflict.
    await vi.waitFor(() => {
      expect(putResolvers).toHaveLength(3);
    });
    expect(putResolvers[2]!.body.expectedVersion).toBe(7);
    putResolvers[2]!.reject(new ApiError(409, "conflict", "version mismatch"));

    const resC = await saveC;
    await saveB;
    expect(resC.ok).toBe(false);
    expect(resC.conflict).toBe(true);
    expect(prefs.autoRename).toEqual({
      enabled: true,
      harness: "codex",
      modelId: "gpt-5.4",
    });

    prefs.destroy();
  });

  it("SessionStore.regenerateTitle leaves authoritative title updates to ordered WS events and guards against session switches", async () => {
    let resolveRegen!: (s: Schemas["Session"]) => void;
    const regenerateSessionTitle = vi.fn(
      () =>
        new Promise<Schemas["Session"]>((resolve) => {
          resolveRegen = resolve;
        }),
    );
    const api = createMockApi({ regenerateSessionTitle });
    let lastSubId = "";
    const store = new SessionStore(
      {
        send: (frame) => {
          if (frame.type === "subscribe.session") {
            lastSubId = frame.subId;
          }
          return true;
        },
      },
      api,
    );
    store.open("node-local", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId: lastSubId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({
          id: "sess-1",
          title: "Исходное название",
          status: "running",
          queuePaused: true,
        }),
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const p1 = store.regenerateTitle();
    expect(regenerateSessionTitle).toHaveBeenCalledWith("node-local", "sess-1");

    // Newer WS session event arrives before HTTP response resolves.
    store.handleFrame({
      type: "session.events",
      subId: lastSubId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-12-16T11:01:00Z",
          payload: {
            kind: "session",
            action: "updated",
            session: makeSession({
              id: "sess-1",
              title: "Новое название из WS",
              status: "running",
              queuePaused: true,
              updatedAt: "2026-12-16T11:01:00Z",
            }),
          },
        },
      ],
    });
    expect(store.session?.title).toBe("Новое название из WS");

    // Unordered HTTP response resolves afterwards and must NOT revert the newer WS title.
    resolveRegen(
      makeSession({
        id: "sess-1",
        title: "Устаревший HTTP-ответ",
        status: "idle",
        queuePaused: false,
        updatedAt: "2026-12-16T11:00:00Z",
      }),
    );
    const updated = await p1;
    expect(updated?.title).toBe("Устаревший HTTP-ответ");
    expect(store.session?.title).toBe("Новое название из WS");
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

  it("SessionHeader hides regenerate button when disabled/read-only, closes popover immediately on click, animates title, and recovers silently on error", async () => {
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

    // Active header: click closes popover immediately -> shimmer runs -> silent recovery on failure.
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
      const trigger = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-title-menu-trigger"]',
      )!;
      const titleEl = host.querySelector<HTMLElement>('[data-testid="session-title"]')!;
      expect(titleEl.getAttribute("data-title-generating")).toBe("false");

      trigger.click();
      await flushAll();

      const btn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      expect(btn).not.toBeNull();
      expect(btn.textContent?.trim()).toBe("Перегенерировать название");

      btn.click();
      await flushAll();

      // Popover closes immediately on click, restores focus to trigger, and header enters shimmer.
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();
      expect(document.activeElement).toBe(trigger);
      expect(titleEl.getAttribute("data-title-generating")).toBe("true");
      expect(titleEl.getAttribute("aria-busy")).toBe("true");
      expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(true);

      resolveRegen(makeSession({ title: "Обновлённый заголовок" }));
      await flushAll();

      expect(regenerateSessionTitle).toHaveBeenCalledTimes(1);
      expect(titleEl.getAttribute("data-title-generating")).toBe("false");
      expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

      // Failure closes popover immediately, stops shimmer silently with NO error alert, and re-enables button.
      trigger.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-header-regenerate-title-btn"]',
        )!
        .click();
      await flushAll();

      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();
      expect(titleEl.getAttribute("data-title-generating")).toBe("true");

      rejectRegen(new ApiError(400, "bad_request", "Нет сообщений для генерации названия"));
      await flushAll();

      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();
      expect(titleEl.getAttribute("data-title-generating")).toBe("false");
      expect(document.body.querySelector('[role="alert"]')).toBeNull();

      trigger.click();
      await flushAll();
      const menu = document.body.querySelector<HTMLElement>('[data-testid="session-title-menu"]')!;
      expect(menu.querySelector('[role="alert"]')).toBeNull();
      const btn2 = menu.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      expect(btn2.disabled).toBe(false);
    } finally {
      unmount(header);
    }
  });

  it("SessionHeader keeps regeneration in-flight state across menu reopen without duplicate requests and keeps manual rename enabled during initial auto-rename", async () => {
    let rejectFirst!: (err: Error) => void;
    let resolveSecond!: (s: Schemas["Session"]) => void;
    const regenerateSessionTitle = vi
      .fn<NonNullable<ZavodApi["regenerateSessionTitle"]>>()
      .mockImplementationOnce(
        () =>
          new Promise<Schemas["Session"]>((_resolve, reject) => {
            rejectFirst = reject;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise<Schemas["Session"]>((resolve) => {
            resolveSecond = resolve;
          }),
      );

    const stores = createTestStores({ regenerateSessionTitle });
    activateSession(stores, [], { title: "Старое название" });
    const node = makeNode({ autoRenameEnabled: true });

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
      const trigger = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-title-menu-trigger"]',
      )!;

      // Background initial auto-rename (via server session.title_state) activates shimmer,
      // disables regenerate, but keeps manual "Переименовать…" available.
      stores.session.handleFrame({
        type: "session.title_state",
        nodeId: "node-local",
        sessionId: "sess-1",
        generating: true,
      });
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-title"]')?.getAttribute("data-title-generating"),
      ).toBe("true");
      trigger.click();
      await flushAll();
      expect(
        document.body.querySelector<HTMLButtonElement>('[data-testid="session-header-rename-btn"]')!
          .disabled,
      ).toBe(false);
      expect(
        document.body.querySelector<HTMLButtonElement>(
          '[data-testid="session-header-regenerate-title-btn"]',
        )!.disabled,
      ).toBe(true);
      trigger.click();
      await flushAll();

      // Clear background initial auto-rename.
      stores.session.handleFrame({
        type: "session.title_state",
        nodeId: "node-local",
        sessionId: "sess-1",
        generating: false,
      });
      await flushAll();

      // Open menu and start manual regeneration -> popover closes immediately.
      trigger.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-header-regenerate-title-btn"]',
        )!
        .click();
      await flushAll();
      expect(regenerateSessionTitle).toHaveBeenCalledTimes(1);
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();

      // Reopen popover while manual regeneration is in flight: stable label, spinner icon, disabled, ignores clicks.
      trigger.click();
      await flushAll();
      const reopenedBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      expect(reopenedBtn.disabled).toBe(true);
      expect(reopenedBtn.textContent?.trim()).toBe("Перегенерировать название");
      expect(reopenedBtn.querySelector("svg.animate-spin")).not.toBeNull();
      expect(
        document.body.querySelector<HTMLButtonElement>('[data-testid="session-header-rename-btn"]')!
          .disabled,
      ).toBe(true);
      reopenedBtn.click();
      await flushAll();
      expect(regenerateSessionTitle).toHaveBeenCalledTimes(1);

      // Close popover and fail first request -> silent recovery, no alert, button re-enabled.
      trigger.click();
      await flushAll();
      rejectFirst(new ApiError(502, "internal_error", "Ошибка модели"));
      await flushAll();
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();

      trigger.click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="session-title-menu"] [role="alert"]'),
      ).toBeNull();
      const retryBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      expect(retryBtn.disabled).toBe(false);

      // Second attempt closes popover and succeeds cleanly.
      retryBtn.click();
      await flushAll();
      expect(regenerateSessionTitle).toHaveBeenCalledTimes(2);
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();

      resolveSecond(makeSession({ title: "Готовое название" }));
      await flushAll();

      trigger.click();
      await flushAll();
      const finalBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      )!;
      expect(finalBtn.disabled).toBe(false);
      expect(finalBtn.textContent?.trim()).toBe("Перегенерировать название");
    } finally {
      unmount(header);
    }
  });

  it("synchronizes title-generation shimmer and blur-slide swap across SessionHeader and sidebar SessionCard, survives session switches, and respects reduced motion", async () => {
    let resolveRegen!: (s: Schemas["Session"]) => void;
    const regenerateSessionTitle = vi.fn(
      () =>
        new Promise<Schemas["Session"]>((resolve) => {
          resolveRegen = resolve;
        }),
    );
    const stores = createTestStores({ regenerateSessionTitle });
    const emit = (frame: Parameters<typeof stores.shell.handleFrame>[0]) => {
      stores.shell.handleFrame(frame);
      stores.session.handleFrame(frame);
    };

    const sess1 = makeSession({
      id: "sess-1",
      title: "Разобраться почему падает анимация названия",
      status: "running",
    });
    const sess2 = makeSession({
      id: "sess-2",
      title: "Другая активная задача",
      status: "idle",
    });
    const summary1: Schemas["SessionSummary"] = {
      id: "sess-1",
      nodeId: "node-local",
      title: sess1.title,
      harness: "codex",
      status: "running",
      queuePaused: false,
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      createdAt: sess1.createdAt,
      updatedAt: "2026-12-16T11:00:00Z",
    };
    const summary2: Schemas["SessionSummary"] = {
      id: "sess-2",
      nodeId: "node-local",
      title: sess2.title,
      harness: "codex",
      status: "idle",
      queuePaused: false,
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      createdAt: sess2.createdAt,
      updatedAt: "2026-12-16T10:00:00Z",
    };

    stores.ws.status = "connected";
    stores.shell.nodes = {
      "node-local": makeNode({ nodeId: "node-local", autoRenameEnabled: true }),
    };
    emit({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 1,
      items: [summary1, summary2],
    });
    activateSession(stores, [], sess1);

    // Mock WAAPI animate so we observe the real blur-slide swap animations deterministically.
    const animateCalls: Array<{ el: HTMLElement; keyframes: Keyframe[]; options: KeyframeAnimationOptions }> = [];
    const finishQueue: Array<() => void> = [];
    const origAnimate = HTMLElement.prototype.animate;
    HTMLElement.prototype.animate = function (
      keyframes: Keyframe[] | PropertyIndexedKeyframes | null,
      options?: number | KeyframeAnimationOptions,
    ): Animation {
      const anim = {
        onfinish: null as ((this: Animation, ev: AnimationPlaybackEvent) => unknown) | null,
        oncancel: null as ((this: Animation, ev: AnimationPlaybackEvent) => unknown) | null,
        cancel: vi.fn(() => {
          anim.oncancel?.call(anim as unknown as Animation, {} as AnimationPlaybackEvent);
        }),
      };
      if (Array.isArray(keyframes) && options && typeof options === "object") {
        animateCalls.push({ el: this, keyframes, options });
      }
      finishQueue.push(() => {
        anim.onfinish?.call(anim as unknown as Animation, {} as AnimationPlaybackEvent);
      });
      return anim as unknown as Animation;
    };

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const appMount = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const getHeaderTitle = () =>
        host.querySelector<HTMLElement>('[data-testid="session-title"]')!;
      const getCard1Title = () =>
        host.querySelector<HTMLElement>(
          '[data-testid="session-card-node-local-sess-1"] .zavod-card-title',
        )!;

      // 1. Initial auto-rename via session.title_state shimmers BOTH header and card,
      // and concurrent same-title shell deltas (e.g. first-turn status updates) do not clear it prematurely.
      emit({
        type: "session.title_state",
        nodeId: "node-local",
        sessionId: "sess-1",
        generating: true,
      });
      await flushAll();
      expect(getHeaderTitle().getAttribute("data-title-generating")).toBe("true");
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("true");
      expect(animateCalls.length).toBe(0);

      emit({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 2,
        upserts: [{ ...summary1, updatedAt: "2026-12-16T11:00:30Z" }],
        removedIds: [],
      });
      await flushAll();
      expect(getHeaderTitle().getAttribute("data-title-generating")).toBe("true");
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("true");

      // 2. Initial auto-rename commits new title in real engine order (session.events BEFORE shell.delta).
      // Header must clear shimmer and remove .zavod-title-generating BEFORE shell.delta arrives so the
      // WAAPI reveal swap never renders with transparent shimmer fill.
      const renamed1 = "Анимация генерации названия сессии";
      emit({
        type: "session.events",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-16T11:01:00Z",
            payload: {
              kind: "session",
              action: "updated",
              session: { ...sess1, title: renamed1, updatedAt: "2026-12-16T11:01:00Z" },
            },
          },
        ],
      });
      await flushAll();

      expect(getHeaderTitle().getAttribute("data-title-generating")).toBe("false");
      expect(getHeaderTitle().querySelector(".zavod-title-generating")).toBeNull();
      expect(getHeaderTitle().getAttribute("data-title-swapping")).toBe("true");
      expect(animateCalls.length).toBe(2);

      // Now shell.delta arrives for the sidebar card -> card also clears shimmer and plays its swap.
      emit({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 3,
        upserts: [{ ...summary1, title: renamed1, updatedAt: "2026-12-16T11:01:00Z" }],
        removedIds: [],
      });
      await flushAll();

      expect(getHeaderTitle().getAttribute("data-title-generating")).toBe("false");
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("false");
      // Both header and card created outgoing + incoming WAAPI animations (4 calls total).
      expect(animateCalls.length).toBe(4);
      expect(animateCalls.some((c) => c.options.duration === 170 && c.keyframes[1]?.filter === "blur(2px)")).toBe(true);
      expect(animateCalls.some((c) => c.options.duration === 340 && c.keyframes[0]?.transform === "translateY(6px)")).toBe(true);

      // Finish swap animations and verify clean settled text.
      while (finishQueue.length > 0) finishQueue.shift()!();
      await flushAll();
      expect(getHeaderTitle().textContent?.trim()).toBe(renamed1);
      expect(getCard1Title().textContent?.trim()).toBe(renamed1);
      expect(getHeaderTitle().getAttribute("data-title-swapping")).toBe("false");

      // 3. Manual regeneration from popover closes popover immediately & shimmers BOTH header and card.
      animateCalls.length = 0;
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="session-header-regenerate-title-btn"]')!
        .click();
      await flushAll();

      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();
      expect(getHeaderTitle().getAttribute("data-title-generating")).toBe("true");
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("true");

      // 4. Switching to sess-2 mid-flight keeps sess-1 card shimmering without firing a false swap on header.
      activateSession(stores, [], sess2);
      await flushAll();
      expect(animateCalls.length).toBe(0);
      expect(getHeaderTitle().getAttribute("data-title-generating")).toBe("false");
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("true");

      // sess-1 finishes regeneration while user is on sess-2 -> sess-1 card swaps smoothly!
      const renamed2 = "Синхронный шиммер заголовка";
      emit({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 4,
        upserts: [{ ...summary1, title: renamed2, updatedAt: "2026-12-16T11:02:00Z" }],
        removedIds: [],
      });
      resolveRegen({ ...sess1, title: renamed2 });
      await flushAll();

      expect(getCard1Title().getAttribute("data-title-generating")).toBe("false");
      expect(animateCalls.length).toBe(2); // Card outgoing + incoming only.
      while (finishQueue.length > 0) finishQueue.shift()!();
      await flushAll();
      expect(getCard1Title().textContent?.trim()).toBe(renamed2);

      // 5. Stale/offline node suppresses live shimmer on cards.
      emit({
        type: "session.title_state",
        nodeId: "node-local",
        sessionId: "sess-1",
        generating: true,
      });
      await flushAll();
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("true");
      stores.ws.status = "disconnected";
      await flushAll();
      expect(getCard1Title().getAttribute("data-title-generating")).toBe("false");

      // 6. Reduced motion skips WAAPI swap on live title updates.
      stores.ws.status = "connected";
      const origMatchMedia = window.matchMedia;
      window.matchMedia = vi.fn().mockImplementation((query: string) => ({
        matches: query.includes("prefers-reduced-motion: reduce"),
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })) as unknown as typeof window.matchMedia;
      try {
        animateCalls.length = 0;
        emit({
          type: "shell.delta",
          nodeId: "node-local",
          nodeEpoch: "epoch-1",
          seq: 5,
          upserts: [{ ...summary1, title: "Мгновенная смена", updatedAt: "2026-12-16T11:03:00Z" }],
          removedIds: [],
        });
        await flushAll();
        expect(animateCalls.length).toBe(0);
        expect(getCard1Title().textContent?.trim()).toBe("Мгновенная смена");
      } finally {
        window.matchMedia = origMatchMedia;
      }
    } finally {
      HTMLElement.prototype.animate = origAnimate;
      unmount(appMount);
    }
  });

  it("SessionStore treats shell.snapshot + session.title_state as sole writers, ignores stale unordered deltas/snapshots/history, clears on reconnect, and AppHeader gates pending title shimmer", async () => {
    const stores = createTestStores();
    stores.ws.status = "connected";
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const sess1 = makeSession({
      id: "sess-1",
      title: "Черновик",
      status: "running",
      titleGenerating: true,
    });
    const baseSummary1: Schemas["SessionSummary"] = {
      id: "sess-1",
      nodeId: "node-local",
      title: "Черновик",
      harness: "codex",
      status: "running",
      queuePaused: false,
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      createdAt: sess1.createdAt,
      updatedAt: sess1.updatedAt,
    };

    // 1. Live shell.snapshot hydrates generating state; session.snapshot strips ephemeral
    // titleGenerating from offline cache and never mutates live serverTitleGeneratingKeys.
    stores.session.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 5,
      items: [{ ...baseSummary1, titleGenerating: true }],
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(true);

    stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 5,
      state: {
        session: sess1,
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    expect(
      stores.session.getOfflineSnapshot("node-local", "sess-1")?.session.titleGenerating,
    ).toBeUndefined();

    // Unordered late shell.delta(titleGenerating: true) arriving AFTER session.title_state(false)
    // (e.g. failed generation) must NOT re-enable or strand shimmer ON.
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-1",
      generating: false,
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);
    stores.session.handleFrame({
      type: "shell.delta",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 6,
      upserts: [{ ...baseSummary1, titleGenerating: true }],
      removedIds: [],
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

    // Late session.snapshot with stale titleGenerating: true arriving after session.title_state(false)
    // must NOT strand shimmer ON.
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 7,
      state: {
        session: { ...sess1, titleGenerating: true },
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

    // Conversely, live session.title_state(true) arriving ahead of a session.snapshot with
    // titleGenerating: false (initial auto-rename racing session open) must NOT be wiped out.
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-1",
      generating: true,
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(true);
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 8,
      state: {
        session: { ...sess1, titleGenerating: false },
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(true);

    // node.status(offline) clears server titleGenerating state for that node.
    stores.session.handleFrame({
      type: "node.status",
      nodeId: "node-local",
      state: "offline",
      nodeEpoch: "epoch-1",
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

    // Reconnect (handleConnectionOpen) clears pre-disconnect server shimmer until shell.snapshot arrives.
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-1",
      generating: true,
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(true);
    stores.session.handleConnectionOpen();
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

    // Reopen via cached incremental resume after server shell.snapshot reports titleGenerating=false:
    // cached offline snapshot must NOT resurrect stale titleGenerating=true.
    stores.session.close();
    stores.session.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 9,
      items: [baseSummary1],
    });
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

    stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.events",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [],
    });
    expect(stores.session.session?.id).toBe("sess-1");
    expect(stores.session.isTitleGenerating("node-local", "sess-1")).toBe(false);

    // 2. Paged session.history arriving after live session.title_state(true) OR session.title_state(false)
    // must preserve the live state in both directions.
    stores.session.close();
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-hist-on",
      generating: true,
    });
    stores.session.open("node-local", "sess-hist-on");
    const histOnSubId = stores.session.activeSubId!;
    stores.session.handleFrame({
      type: "session.history",
      subId: histOnSubId,
      nodeId: "node-local",
      sessionId: "sess-hist-on",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 2,
      index: 0,
      done: false,
      session: makeSession({
        id: "sess-hist-on",
        title: "Новая задача",
        titleGenerating: false,
      }),
    });
    stores.session.handleFrame({
      type: "session.history",
      subId: histOnSubId,
      nodeId: "node-local",
      sessionId: "sess-hist-on",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 2,
      index: 1,
      done: true,
    });
    expect(stores.session.session?.id).toBe("sess-hist-on");
    expect(stores.session.isTitleGenerating("node-local", "sess-hist-on")).toBe(true);

    stores.session.close();
    stores.session.open("node-local", "sess-hist-off");
    const histOffSubId = stores.session.activeSubId!;
    stores.session.handleFrame({
      type: "session.history",
      subId: histOffSubId,
      nodeId: "node-local",
      sessionId: "sess-hist-off",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 2,
      index: 0,
      done: false,
      session: makeSession({
        id: "sess-hist-off",
        title: "Длинная история",
        titleGenerating: true,
      }),
    });
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-hist-off",
      generating: false,
    });
    stores.session.handleFrame({
      type: "session.history",
      subId: histOffSubId,
      nodeId: "node-local",
      sessionId: "sess-hist-off",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 2,
      index: 1,
      done: true,
    });
    expect(stores.session.session?.id).toBe("sess-hist-off");
    expect(stores.session.isTitleGenerating("node-local", "sess-hist-off")).toBe(false);

    // 3. AppHeader pending-session-title gates shimmer on wsConnected, online node, and SessionStore state.
    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const emptySignals = {
      waiting: 0,
      running: 0,
      result: 0,
      error: 0,
      uncertain: 0,
      active: 0,
      archived: 0,
      byNode: {},
      offlineNodeCount: 0,
      awaitingSyncNodeCount: 0,
      wsDisconnected: false,
    };
    const summary: Schemas["SessionSummary"] = {
      id: "sess-pending",
      nodeId: "node-local",
      title: "Ожидающая сессия",
      harness: "codex",
      status: "running",
      queuePaused: false,
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      createdAt: sess1.createdAt,
      updatedAt: sess1.updatedAt,
      titleGenerating: true,
    };
    stores.session.open("node-local", "sess-pending");
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-pending",
      generating: true,
    });

    const onlineHeader = mount(AppHeader, {
      target: host,
      props: {
        layout,
        session: null,
        sessionStore: stores.session,
        archive: stores.archive,
        summary,
        signals: emptySignals,
        wsConnected: true,
        summarySynced: true,
        openGeneration: 1,
        node: makeNode({ nodeId: "node-local", state: "online" }),
        writeEnabled: true,
        hasActiveSession: false,
        isSessionRoute: true,
        onToggleLeft: vi.fn(),
        onToggleRight: vi.fn(),
      },
    });
    try {
      await flushAll();
      const pendingEl = host.querySelector<HTMLElement>('[data-testid="pending-session-title"]')!;
      expect(pendingEl.getAttribute("data-title-generating")).toBe("true");
      expect(pendingEl.classList.contains("zavod-title-generating")).toBe(true);

      stores.session.handleFrame({
        type: "session.title_state",
        nodeId: "node-local",
        sessionId: "sess-pending",
        generating: false,
      });
      await flushAll();
      expect(pendingEl.getAttribute("data-title-generating")).toBe("false");
      expect(pendingEl.classList.contains("zavod-title-generating")).toBe(false);
    } finally {
      unmount(onlineHeader);
    }

    // Disconnected WS suppresses pending-session-title shimmer even when SessionStore still tracks true.
    stores.session.handleFrame({
      type: "session.title_state",
      nodeId: "node-local",
      sessionId: "sess-pending",
      generating: true,
    });
    const offlineHeader = mount(AppHeader, {
      target: host,
      props: {
        layout,
        session: null,
        sessionStore: stores.session,
        archive: stores.archive,
        summary,
        signals: { ...emptySignals, wsDisconnected: true },
        wsConnected: false,
        summarySynced: true,
        openGeneration: 2,
        node: makeNode({ nodeId: "node-local", state: "online" }),
        writeEnabled: false,
        hasActiveSession: false,
        isSessionRoute: true,
        onToggleLeft: vi.fn(),
        onToggleRight: vi.fn(),
      },
    });
    try {
      await flushAll();
      const pendingEl = host.querySelector<HTMLElement>('[data-testid="pending-session-title"]')!;
      expect(pendingEl.getAttribute("data-title-generating")).toBe("false");
      expect(pendingEl.classList.contains("zavod-title-generating")).toBe(false);
    } finally {
      unmount(offlineHeader);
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
      // Opening ComposerModelMenu triggers a non-blocking SWR catalog check (without force refresh)
      // and hides speed-tier controls since auto-rename only configures harness, model, and depth.
      expect(onRefreshNodes).toHaveBeenCalledTimes(2);
      expect(onRefreshNodes).toHaveBeenLastCalledWith(undefined);
      expect(menu.querySelector('[data-testid="composer-speed-section"]')).toBeNull();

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
      expect(onRefreshNodes).toHaveBeenCalledTimes(3);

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
      expect(onRefreshNodes).toHaveBeenCalledTimes(5);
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

      // Rail search inside SettingsModal finds nodes.autoRename and highlights it on selection.
      const searchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-rail-search"]',
      )!;
      searchInput.value = "автопереименование";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      const searchHit = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-search-hit-nodes.autoRename"]',
      );
      expect(searchHit).not.toBeNull();
      searchHit!.click();
      await flushMicrotasks();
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

      // Navigate to the remote node's "Запуск сред" sub-screen where AutoRename lives.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-sub-node-remote-launch"]')!
        .click();
      await flushMicrotasks();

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

  it("AutoRenameSection survives NodeInfo object refreshes during in-flight remote GET and PUT without hanging or dropping version updates", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const stores = createTestStores();
    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "Remote Linux",
      role: "node",
      state: "online",
      supportsNodeSettings: true,
      capabilities: [CAP_PI],
    });
    stores.shell.nodes = { "node-remote": remoteNode };

    let resolveGet!: (res: Schemas["NodeSettingsResponse"]) => void;
    const putCalls: Array<{
      body: Schemas["UpdateNodeSettingsRequest"];
      resolve: (res: Schemas["NodeSettingsResponse"]) => void;
    }> = [];

    const onLoadNodeSettings = vi.fn(
      () =>
        new Promise<Schemas["NodeSettingsResponse"]>((resolve) => {
          resolveGet = resolve;
        }),
    );
    const onSaveNodeSettings = vi.fn(
      (_nodeId: string, body: Schemas["UpdateNodeSettingsRequest"]) =>
        new Promise<Schemas["NodeSettingsResponse"]>((resolve) => {
          putCalls.push({ body, resolve });
        }),
    );
    const onRefreshNodes = vi.fn(() => {
      // Simulate ShellStore.loadNodes() replacing NodeInfo object references with fresh copies.
      stores.shell.nodes = { "node-remote": { ...stores.shell.nodes["node-remote"]! } };
    });

    const comp = mount(AutoRenameSection, {
      target: host,
      props: {
        get node() {
          return stores.shell.nodes["node-remote"]!;
        },
        isLocal: false,
        preferences: prefs,
        onLoadNodeSettings,
        onSaveNodeSettings,
        onRefreshNodes,
      },
    });

    try {
      await flushMicrotasks();
      expect(onLoadNodeSettings).toHaveBeenCalledTimes(1);
      expect(document.querySelector('[data-testid="auto-rename-loading"]')).not.toBeNull();

      // Replace node object while GET is in flight.
      stores.shell.nodes = { "node-remote": { ...remoteNode, name: "Remote Linux" } };
      await flushMicrotasks();
      expect(onLoadNodeSettings).toHaveBeenCalledTimes(1);

      resolveGet({
        version: 1,
        updatedAt: "2026-12-16T10:00:00Z",
        settings: {},
      });
      await flushMicrotasks();

      // Spinner cleared and toggle rendered.
      expect(document.querySelector('[data-testid="auto-rename-loading"]')).toBeNull();
      const toggle = document.querySelector<HTMLButtonElement>(
        '[data-testid="auto-rename-toggle"]',
      )!;
      expect(toggle).not.toBeNull();
      expect(toggle.getAttribute("aria-checked")).toBe("false");

      // Click toggle -> PUT v1 in flight; replace node object mid-flight.
      toggle.click();
      await flushMicrotasks();
      expect(putCalls).toHaveLength(1);
      expect(putCalls[0]!.body.expectedVersion).toBe(1);

      stores.shell.nodes = { "node-remote": { ...remoteNode, autoRenameEnabled: true } };
      await flushMicrotasks();

      // Confirm PUT v1 -> v2; state must keep version=2 instead of dropping response.
      putCalls[0]!.resolve({
        version: 2,
        updatedAt: "2026-12-16T10:01:00Z",
        settings: putCalls[0]!.body.settings,
      });
      await flushMicrotasks();
      expect(toggle.getAttribute("aria-checked")).toBe("true");
      expect(toggle.disabled).toBe(false);

      // Next edit must send expectedVersion=2 (not stale 1).
      toggle.click();
      await flushMicrotasks();
      expect(putCalls).toHaveLength(2);
      expect(putCalls[1]!.body.expectedVersion).toBe(2);
      putCalls[1]!.resolve({
        version: 3,
        updatedAt: "2026-12-16T10:02:00Z",
        settings: putCalls[1]!.body.settings,
      });
      await flushMicrotasks();
      expect(toggle.getAttribute("aria-checked")).toBe("false");
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("SettingsModal shares remote node settings version between Access and Nodes tabs without stale 409 conflicts", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.serverSyncNodeId = "node-local";

    const localNode = makeNode();
    const remoteNode = makeNode({
      nodeId: "node-remote",
      name: "Remote Box",
      role: "node",
      state: "online",
      supportsNodeSettings: true,
      capabilities: [CAP_CODEX, CAP_PI],
    });

    let remoteVersion = 1;
    let remoteSettings: Schemas["NodeSettings"] = {
      permissionRules: {
        codex: { allow: ["git status*"], deny: [] },
      },
    };
    const putExpectedVersions: number[] = [];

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
        putExpectedVersions.push(body.expectedVersion);
        if (body.expectedVersion !== remoteVersion) {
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

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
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
      // Loaded v1 on Access tab.
      expect(onLoadNodeSettings).toHaveBeenCalledTimes(1);

      // Switch to Launch sub-screen (node-remote) and enable auto-rename -> PUT expectedVersion=1 -> v2.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-sub-node-remote-launch"]')!
        .click();
      await flushMicrotasks();

      const toggle = document.querySelector<HTMLButtonElement>(
        '[data-testid="auto-rename-toggle"]',
      )!;
      toggle.click();
      await flushMicrotasks();
      expect(putExpectedVersions).toEqual([1]);
      expect(remoteVersion).toBe(2);
      expect(remoteSettings.autoRename?.enabled).toBe(true);

      // Switch back to Access sub-screen and add a permission rule -> must send expectedVersion=2 (not stale 1).
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-sub-node-remote-access"]')!
        .click();
      await flushMicrotasks();

      const ruleInput = document.querySelector<HTMLInputElement>(
        '[data-testid="settings-permission-rule-input"]',
      )!;
      ruleInput.value = "npm test*";
      ruleInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-permission-rule-add-btn"]')!
        .click();
      await flushMicrotasks();

      expect(putExpectedVersions).toEqual([1, 2]);
      expect(remoteVersion).toBe(3);
      expect(remoteSettings.permissionRules?.codex?.allow).toContain("npm test*");
      expect(remoteSettings.autoRename?.enabled).toBe(true);

      // Switch back to Launch sub-screen and toggle auto-rename off -> must send expectedVersion=3 and preserve the new rule.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-node-sub-node-remote-launch"]')!
        .click();
      await flushMicrotasks();
      document
        .querySelector<HTMLButtonElement>('[data-testid="auto-rename-toggle"]')!
        .click();
      await flushMicrotasks();

      expect(putExpectedVersions).toEqual([1, 2, 3]);
      expect(remoteVersion).toBe(4);
      expect(remoteSettings.permissionRules?.codex?.allow).toContain("npm test*");
      expect(remoteSettings.autoRename?.enabled).toBe(false);
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });

  it("AutoRenameSection differentiates incomplete config warnings from enabled-but-failing harness or model warnings", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });

    const renderWithConfig = async (
      node: NodeInfo,
      autoRename: Schemas["AutoRenameSettings"],
    ): Promise<string> => {
      const comp = mount(AutoRenameSection, {
        target: host,
        props: {
          node,
          isLocal: false,
          preferences: prefs,
          externalRemoteSettings: {
            version: 1,
            updatedAt: "2026-12-16T10:00:00Z",
            settings: { autoRename },
          },
          onLoadNodeSettings: vi.fn(),
          onSaveNodeSettings: vi.fn(),
        },
      });
      try {
        await flushMicrotasks();
        const hint = document.querySelector<HTMLElement>(
          '[data-testid="auto-rename-incomplete-hint"]',
        );
        expect(hint).not.toBeNull();
        return hint!.textContent ?? "";
      } finally {
        unmount(comp);
      }
    };

    try {
      const node = makeNode({
        nodeId: "node-remote",
        role: "node",
        autoRenameEnabled: true,
        capabilities: [CAP_AGY_UNAUTH, CAP_CODEX],
      });

      // Incomplete config (missing modelId): button stays hidden / inactive.
      const incompleteText = await renderWithConfig(node, {
        enabled: true,
        harness: "codex",
      });
      expect(incompleteText).toContain("Перегенерировать название");
      expect(incompleteText).toContain("скрыта");

      // Configured harness + modelId, but harness is auth_required: enabled, requests will fail.
      const unauthText = await renderWithConfig(node, {
        enabled: true,
        harness: "agy",
        modelId: "gemini-2.5-pro",
      });
      expect(unauthText).toContain("Автопереименование включено");
      expect(unauthText).toContain("ошибкой");
      expect(unauthText).not.toContain("останутся неактивными");

      // Configured harness + modelId, but modelId is absent from current catalog: enabled, requests will fail.
      const staleModelText = await renderWithConfig(node, {
        enabled: true,
        harness: "codex",
        modelId: "retired-model-id",
      });
      expect(staleModelText).toContain("Автопереименование включено");
      expect(staleModelText).toContain("ошибкой");
      expect(staleModelText).not.toContain("останутся неактивными");
    } finally {
      prefs.destroy();
    }
  });
});
