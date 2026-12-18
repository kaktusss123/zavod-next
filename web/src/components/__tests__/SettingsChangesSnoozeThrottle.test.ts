// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type {
  NodeInfo,
  SessionSummary,
  Stream,
  StreamEvent,
  WorkspaceDiff,
} from "../../gen/client.js";
import {
  SubagentSeriesThrottleMap,
  type ThrottledSeriesItem,
} from "../../lib/activeToolSeries.js";
import { findSessionCardSelectButton } from "../../lib/focus.js";
import { sessionAddressKey } from "../../lib/sessionList.js";
import { findSettingsMatches, SETTINGS_FIELDS } from "../../lib/settingsCatalog.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  BUSY_SUBMIT_PREFERENCE_STORAGE_KEY,
  DEFAULT_ACCESS_MODES_STORAGE_KEY,
  PreferencesStore,
  READING_FONT_STORAGE_KEY,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import ChangesTab from "../inspector/ChangesTab.svelte";
import RightInspector from "../inspector/RightInspector.svelte";
import SubagentTab from "../inspector/SubagentTab.svelte";
import SettingsModal from "../sidebar/SettingsModal.svelte";
import Sidebar from "../sidebar/Sidebar.svelte";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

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

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Task",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 1, requiresConfirmation: false },
    projectCount: 1,
    firstProjectName: "zavod",
    createdAt: "2026-12-10T00:00:00Z",
    updatedAt: "2026-12-10T00:00:00Z",
    ...overrides,
  };
}

async function flushFake(): Promise<void> {
  flushSync();
  await tick();
  for (let i = 0; i < 4; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

describe("SettingsModal, ChangesTab, Snooze auto-wake/focus & Subagent action throttle regressions", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    window.history.replaceState(null, "", "/");
    host = document.createElement("div");
    document.body.appendChild(host);
    window.localStorage.clear();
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
    window.history.replaceState(null, "", "/");
    window.localStorage.clear();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("clears VisibleUndoTimer, pause owners, and stale toast when SettingsModal closes and reopens", async () => {
    vi.useFakeTimers();
    const activeIntervals = new Set<ReturnType<typeof setInterval>>();
    const realSetInterval = globalThis.setInterval;
    const realClearInterval = globalThis.clearInterval;
    vi.spyOn(globalThis, "setInterval").mockImplementation(((...args: Parameters<typeof setInterval>) => {
      const handle = realSetInterval(...args);
      activeIntervals.add(handle);
      return handle;
    }) as typeof setInterval);
    vi.spyOn(globalThis, "clearInterval").mockImplementation(((handle?: ReturnType<typeof setInterval>) => {
      if (handle !== undefined) activeIntervals.delete(handle);
      realClearInterval(handle);
    }) as typeof clearInterval);

    const stores = createTestStores();
    stores.ws.status = "connected";
    stores.shell.nodeSummarySynced = { "node-local": true };
    const layout = new LayoutStore({ viewportWidth: 1280, storage: null });
    const comp = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushFake();
      const settingsBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-settings-btn"]',
      )!;
      settingsBtn.click();
      await flushFake();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushFake();

      const pickReadingFont = async (value: "system" | "sans" | "mono") => {
        const trigger = document.querySelector<HTMLButtonElement>(
          '[data-testid="pref-reading-font"]',
        )!;
        trigger.click();
        await flushFake();
        document
          .querySelector<HTMLButtonElement>(`[data-testid="pref-reading-font-opt-${value}"]`)!
          .click();
        await flushFake();
      };

      await pickReadingFont("sans");

      const toast = document.querySelector<HTMLElement>('[data-testid="settings-undo-toast"]')!;
      expect(toast).not.toBeNull();
      toast.dispatchEvent(new Event("pointerenter", { bubbles: true }));
      toast.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      await flushFake();
      expect(toast.dataset.paused).toBe("true");
      expect(activeIntervals.size).toBe(1);

      // Closing SettingsModal dismisses toast, stops the VisibleUndoTimer interval, and clears pause owners.
      document
        .querySelector<HTMLButtonElement>('button[aria-label="Закрыть настройки"]')!
        .click();
      await flushFake();
      expect(document.querySelector('[data-testid="settings-modal"]')).toBeNull();
      expect(activeIntervals.size).toBe(0);
      expect(document.querySelector('[data-testid="settings-undo-toast"]')).toBeNull();

      // Reopening shows no stale toast and new toasts count down unpaused.
      settingsBtn.click();
      await flushFake();
      expect(document.querySelector('[data-testid="settings-undo-toast"]')).toBeNull();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushFake();
      await pickReadingFont("mono");

      const freshToast = document.querySelector<HTMLElement>(
        '[data-testid="settings-undo-toast"]',
      )!;
      expect(freshToast).not.toBeNull();
      expect(freshToast.dataset.paused).toBe("false");
      expect(activeIntervals.size).toBe(1);

      vi.advanceTimersByTime(6600);
      await flushFake();
      expect(document.querySelector('[data-testid="settings-undo-toast"]')).toBeNull();
      expect(activeIntervals.size).toBe(0);
    } finally {
      await unmount(comp);
      stores.destroy();
    }
  });

  it("shows the agy launch default and reserves Zavod approval for an explicit preference", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    const node: NodeInfo = {
      nodeId: "n-1",
      name: "Mac",
      role: "local",
      state: "online",
      capabilities: [{
        harness: "agy",
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "written_to_stdin",
        permissionModes: ["default", "auto", "zavod-auto-approve"],
        permissionModeKinds: { default: "manual", auto: "automatic", "zavod-auto-approve": "zavod_auto_approve" },
        defaultPermissionMode: "auto",
        models: [],
      }],
    };
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();
      const modesTrigger = document.querySelector<HTMLButtonElement>(
        '[data-testid="pref-access-mode-agy"]',
      )!;
      expect(modesTrigger).not.toBeNull();
      expect(modesTrigger.textContent?.trim()).toBe("Авто");
      expect(prefs.harnessDefaultModes).toEqual({});

      modesTrigger.click();
      await flushAll();
      document
        .querySelector<HTMLButtonElement>(
          '[data-testid="pref-access-mode-agy-menu"] [data-permission-mode="zavod-auto-approve"]',
        )!
        .click();
      await flushAll();
      // Elevated mode requires explicit confirmation before saving.
      expect(prefs.harnessDefaultModes).toEqual({});
      const confirmBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-elevated-mode-confirm-btn"]',
      )!;
      expect(confirmBtn).not.toBeNull();
      confirmBtn.click();
      await flushAll();
      expect(prefs.harnessDefaultModes).toEqual({ agy: "zavod-auto-approve" });
      expect(modesTrigger.textContent?.trim()).toBe("Автоподтверждение");
      // Elevated mode surfaces AX warning dot on Агенты nav item.
      expect(
        document.querySelector('[data-testid="settings-section-tab-agents-warning-dot"]'),
      ).not.toBeNull();
    } finally {
      await unmount(comp);
    }
  });

  it("edits agy Shared on the active node without reviving Zavod allow templates", async () => {
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.addPermissionRule("agy", "allow", "git *");
    prefs.addPermissionRule("agy", "deny", "git clean*");
    const node: NodeInfo = {
      nodeId: "local", name: "Mac", role: "local", state: "online",
      supportsAgySharedPermissions: true, capabilities: [],
    };
    const profile = { version: "old", allow: [], ask: ["command(git push)"], deny: [] };
    const getAgySharedPermissions = vi.fn(async () => profile);
    const updateAgySharedPermissions = vi.fn(async () => ({
      ...profile, version: "new", allow: ["command(git status)"],
    }));
    const onRestartAgy = vi.fn();
    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        activeNode: node,
        session: makeSession({ harness: "agy", status: "idle" }),
        nodes: [node],
        agySharedApi: { getAgySharedPermissions, updateAgySharedPermissions },
        onRestartAgy,
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-harness-toggle-agy"]')!
        .click();
      await flushAll();
      expect(getAgySharedPermissions).toHaveBeenCalledWith("local");
      expect(document.querySelector('[data-testid="settings-permission-rule-input"]')).toBeNull();
      expect(document.body.textContent).toContain("Разрешающие шаблоны отключены");
      expect(document.body.textContent).toContain("git clean*");
      const input = document.querySelector<HTMLInputElement>('[aria-label="Правило Allow"]')!;
      input.value = "command(git status)";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      input.form!.requestSubmit();
      await flushAll();
      expect(updateAgySharedPermissions).toHaveBeenCalledWith("local", {
        expectedVersion: "old", allow: ["command(git status)"], ask: profile.ask, deny: [],
      });
      expect(prefs.permissionRules.agy).toEqual({ allow: ["git *"], deny: ["git clean*"] });
      expect(onRestartAgy).not.toHaveBeenCalled();
      const restart = Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Перезапустить agy");
      restart!.click();
      expect(onRestartAgy).toHaveBeenCalledWith("local", "sess-1");
    } finally {
      await unmount(comp);
    }
  });

  it("scopes single-harness undo to one harness and protects concurrent edits in SettingsModal", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    prefs.setHarnessDefaultModes({ codex: "default", claude: "plan" });

    const node: NodeInfo = {
      nodeId: "n-1",
      name: "Mac",
      role: "local",
      state: "online",
      capabilities: [
        {
          harness: "codex",
          supportsSteer: true,
          supportsThinking: true,
          supportsNativeResume: true,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          permissionModes: ["default", "full-auto", "on-request"],
          models: [],
        },
        {
          harness: "claude",
          supportsSteer: true,
          supportsThinking: true,
          supportsNativeResume: true,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          permissionModes: ["plan", "auto"],
          models: [],
        },
      ],
    };

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "session",
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const pickMenuOption = async (testId: string, value: string) => {
        document.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)!.click();
        await flushAll();
        const opt =
          document.querySelector<HTMLButtonElement>(`[data-testid="${testId}-opt-${value}"]`) ??
          document.querySelector<HTMLButtonElement>(
            `[data-testid="${testId}-menu"] [data-permission-mode="${value}"]`,
          );
        opt!.click();
        await flushAll();
      };

      await pickMenuOption("pref-access-mode-codex", "full-auto");
      expect(prefs.harnessDefaultModes).toEqual({ codex: "full-auto", claude: "plan" });

      // Another tab updates claude concurrently while codex remains full-auto.
      storage.setItem(
        DEFAULT_ACCESS_MODES_STORAGE_KEY,
        JSON.stringify({ codex: "full-auto", claude: "auto" }),
      );

      document.querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!.click();
      await flushAll();

      // Only codex reverts; claude's concurrent edit is preserved.
      expect(prefs.harnessDefaultModes).toEqual({ codex: "default", claude: "auto" });
      expect(document.querySelector('[data-testid="settings-undo-conflict-alert"]')).toBeNull();

      // Now edit codex again, then simulate another tab overwriting codex itself.
      await pickMenuOption("pref-access-mode-codex", "full-auto");
      storage.setItem(
        DEFAULT_ACCESS_MODES_STORAGE_KEY,
        JSON.stringify({ codex: "on-request", claude: "auto" }),
      );

      document.querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!.click();
      await flushAll();
      expect(prefs.harnessDefaultModes).toEqual({ codex: "on-request", claude: "auto" });
      expect(document.querySelector('[data-testid="settings-undo-conflict-alert"]')).not.toBeNull();

      // Scalar single-change undo (busySubmitMode & readingFont) also guards concurrent edits.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-delivery"]')!
        .click();
      await flushAll();
      document
        .querySelector<HTMLButtonElement>('[data-testid="pref-busy-queue"]')!
        .click();
      await flushAll();
      storage.setItem(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, "steer");

      document.querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!.click();
      await flushAll();
      expect(prefs.busySubmitMode).toBe("steer");
      expect(document.querySelector('[data-testid="settings-undo-conflict-alert"]')).not.toBeNull();

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushAll();
      await pickMenuOption("pref-reading-font", "mono");
      storage.setItem(READING_FONT_STORAGE_KEY, "sans");

      document.querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!.click();
      await flushAll();
      expect(prefs.readingFont).toBe("sans");
      expect(document.querySelector('[data-testid="settings-undo-conflict-alert"]')).not.toBeNull();
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("scopes Лента reset strictly to actionGroupDefault and indexes mono keywords in settingsCatalog", async () => {
    const readingFontEntry = SETTINGS_FIELDS.find((f) => f.id === "readingFont")!;
    expect(readingFontEntry.description).toContain("Моноширинный");
    expect(findSettingsMatches("mono", false).some((f) => f.id === "readingFont")).toBe(true);
    expect(findSettingsMatches("моноширинный", false).some((f) => f.id === "readingFont")).toBe(
      true,
    );

    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    prefs.setReadingFont("mono");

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
      await flushAll();
      // Only readingFont changed: Лента section must NOT show its reset button.
      expect(document.querySelector('[data-testid="settings-reset-display-btn"]')).toBeNull();

      // Modify actionGroupDefault as well -> Лента reset previews & resets ONLY actionGroupDefault.
      prefs.setActionGroupDefault("expanded");
      await flushAll();
      const feedResetBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="settings-reset-display-btn"]',
      )!;
      expect(feedResetBtn).not.toBeNull();
      feedResetBtn.click();
      await flushAll();

      const preview = document.querySelector<HTMLElement>(
        '[data-testid="settings-reset-preview"]',
      )!;
      expect(preview.textContent).toContain("Раскрытие групп действий");
      expect(preview.textContent).not.toContain("Шрифт ответов");

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-confirm-btn"]')!
        .click();
      await flushAll();

      expect(prefs.actionGroupDefault).toBe("collapsed");
      expect(prefs.readingFont).toBe("mono");

      // Typography reset resets ONLY readingFont/readingFontSize/feedColumnWidth, preserving actionGroupDefault.
      prefs.setActionGroupDefault("expanded");
      await flushAll();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-reading-btn"]')!
        .click();
      await flushAll();
      const fontPreview = document.querySelector<HTMLElement>(
        '[data-testid="settings-reset-preview"]',
      )!;
      expect(fontPreview.textContent).toContain("Шрифт ответов");
      expect(fontPreview.textContent).not.toContain("Раскрытие групп действий");

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-confirm-btn"]')!
        .click();
      await flushAll();
      expect(prefs.readingFont).toBe("system");
      expect(prefs.actionGroupDefault).toBe("expanded");
    } finally {
      await unmount(comp);
      prefs.destroy();
    }
  });

  it("does not hijack Escape from higher external modals or when files are empty in ChangesTab", async () => {
    const roRef: { cb: ResizeObserverCallback | null } = { cb: null };
    const OriginalRO = globalThis.ResizeObserver;
    globalThis.ResizeObserver = class {
      constructor(cb: ResizeObserverCallback) {
        roRef.cb = cb;
      }
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    } as unknown as typeof ResizeObserver;

    const nonEmptyDiff: WorkspaceDiff = {
      files: [
        {
          projectName: "zavod-next",
          path: "web/src/App.svelte",
          status: "modified",
          staged: false,
          additions: 2,
          deletions: 1,
          binary: false,
          truncated: false,
          patch: "@@ -1 +1 @@\n+hi",
        },
      ],
      truncated: false,
    };
    const emptyDiff: WorkspaceDiff = { files: [], truncated: false };
    const getLocalDiff = vi
      .fn()
      .mockResolvedValueOnce(nonEmptyDiff)
      .mockResolvedValueOnce(emptyDiff);

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);

    // Wrap ChangesTab inside its own host role="dialog" (mirrors overlayMode in App.svelte).
    const hostDialog = document.createElement("div");
    hostDialog.setAttribute("role", "dialog");
    host.appendChild(hostDialog);

    const comp = mount(ChangesTab, {
      target: hostDialog,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
        overlayMode: true,
      },
    });

    try {
      await flushAll();
      roRef.cb?.(
        [{ contentRect: { width: 520 } } as unknown as ResizeObserverEntry],
        {} as ResizeObserver,
      );
      await flushAll();

      const toggleBtn = hostDialog.querySelector<HTMLButtonElement>(
        '[data-testid="changes-tree-toggle-btn"]',
      )!;
      toggleBtn.click();
      await flushAll();
      expect(hostDialog.querySelector('[data-testid="changes-file-tree"]')).not.toBeNull();

      // Mount a higher external modal (e.g. CommandPalette) outside ChangesTab.
      const higherModal = document.createElement("div");
      higherModal.setAttribute("role", "dialog");
      higherModal.setAttribute("data-testid", "command-palette");
      const higherInput = document.createElement("input");
      higherModal.appendChild(higherInput);
      document.body.appendChild(higherModal);
      higherInput.focus();

      const higherModalEscape = vi.fn();
      higherModal.addEventListener("keydown", (e) => {
        if (e.key === "Escape") higherModalEscape();
      });

      const escOnModal = new KeyboardEvent("keydown", {
        key: "Escape",
        bubbles: true,
        cancelable: true,
      });
      higherInput.dispatchEvent(escOnModal);
      await flushAll();

      // ChangesTab MUST yield Escape to the higher modal and keep its own tree untouched.
      expect(higherModalEscape).toHaveBeenCalledTimes(1);
      expect(escOnModal.defaultPrevented).toBe(false);
      expect(hostDialog.querySelector('[data-testid="changes-file-tree"]')).not.toBeNull();

      // Remove higher modal, keep a lower SidePanel details-sheet dialog open in body
      // (mirrors App.svelte on <1148px/mobile where SidePanel remains mounted beneath changes-overlay).
      higherModal.remove();
      const lowerSheet = document.createElement("div");
      lowerSheet.setAttribute("role", "dialog");
      lowerSheet.setAttribute("data-testid", "details-sheet");
      document.body.appendChild(lowerSheet);
      const preview = document.createElement("dialog");
      preview.open = true;
      preview.setAttribute("aria-modal", "false");
      lowerSheet.appendChild(preview);

      const escOnTree = new KeyboardEvent("keydown", {
        key: "Escape",
        bubbles: true,
        cancelable: true,
      });
      window.dispatchEvent(escOnTree);
      await flushAll();
      lowerSheet.remove();
      expect(escOnTree.defaultPrevented).toBe(true);
      expect(hostDialog.querySelector('[data-testid="changes-file-tree"]')).toBeNull();
      expect(document.activeElement).toBe(toggleBtn);

      // Reopen narrow tree, then refresh to empty files -> Escape MUST NOT be intercepted.
      toggleBtn.click();
      await flushAll();
      hostDialog
        .querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!
        .click();
      await flushAll();

      const escOnEmpty = new KeyboardEvent("keydown", {
        key: "Escape",
        bubbles: true,
        cancelable: true,
      });
      window.dispatchEvent(escOnEmpty);
      expect(escOnEmpty.defaultPrevented).toBe(false);
    } finally {
      await unmount(comp);
      stores.destroy();
      globalThis.ResizeObserver = OriginalRO;
    }
  });

  it("auto-wakes snoozed sessions in App while sidebar is collapsed and recovers Sidebar focus on snooze", async () => {
    const now = Date.now();
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 1280, storage: null });
    layout.closeLeft();

    stores.snooze.snoozeTimed("node-local", "already-wait", now + 3_600_000, { silent: true });
    stores.snooze.snoozeTimed("node-local", "run-wait", now + 3_600_000, { silent: true });
    stores.snooze.snoozeForever("node-local", "run-err", { silent: true });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "already-wait", title: "Already waiting", status: "waiting_input" }),
        makeSummary({ id: "run-wait", title: "Running to wait", status: "running" }),
        makeSummary({ id: "run-err", title: "Running to error", status: "running" }),
      ],
    };

    const appMount = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      // Sidebar is collapsed (unmounted).
      expect(document.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
      expect(stores.snooze.get("node-local", "already-wait")).not.toBeNull();
      expect(stores.snooze.get("node-local", "run-wait")).not.toBeNull();
      expect(stores.snooze.get("node-local", "run-err")).not.toBeNull();

      // Transition running sessions into waiting_input / error while sidebar remains collapsed.
      stores.shell.sessionsByNode = {
        "node-local": [
          makeSummary({ id: "already-wait", title: "Already waiting", status: "waiting_input" }),
          makeSummary({ id: "run-wait", title: "Running to wait", status: "waiting_input" }),
          makeSummary({ id: "run-err", title: "Running to error", status: "error" }),
        ],
      };
      await flushAll();

      expect(stores.snooze.get("node-local", "run-wait")).toBeNull();
      expect(stores.snooze.get("node-local", "run-err")).toBeNull();
      expect(stores.snooze.get("node-local", "already-wait")).not.toBeNull();
    } finally {
      await unmount(appMount);
      stores.destroy();
    }

    // Verify Sidebar focus recovery when snoozing a focused session card.
    const sidebarStores = createTestStores();
    sidebarStores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "card-1", title: "First card", status: "idle" }),
        makeSummary({ id: "card-2", title: "Second card", status: "idle" }),
      ],
    };
    const sidebarHost = document.createElement("div");
    host.appendChild(sidebarHost);

    const sidebarMount = mount(Sidebar, {
      target: sidebarHost,
      props: {
        ws: sidebarStores.ws,
        shell: sidebarStores.shell,
        session: sidebarStores.session,
        archive: sidebarStores.archive,
        snooze: sidebarStores.snooze,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });

    try {
      await flushAll();
      const card1Key = sessionAddressKey("node-local", "card-1");
      const card2Key = sessionAddressKey("node-local", "card-2");
      const firstCardBtn = findSessionCardSelectButton(sidebarHost, card1Key)!;
      const secondCardBtn = findSessionCardSelectButton(sidebarHost, card2Key)!;
      expect(firstCardBtn).not.toBeNull();
      expect(secondCardBtn).not.toBeNull();
      firstCardBtn.focus();
      expect(document.activeElement).toBe(firstCardBtn);

      // Snooze the focused card -> focus must recover to neighbor card, never document.body.
      sidebarStores.snooze.snoozeTimed("node-local", "card-1", Date.now() + 3_600_000, {
        silent: true,
      });
      await flushAll();

      expect(findSessionCardSelectButton(sidebarHost, card1Key)).toBeNull();
      expect(document.activeElement).toBe(secondCardBtn);
      expect(document.activeElement).not.toBe(document.body);
    } finally {
      await unmount(sidebarMount);
      sidebarStores.destroy();
    }
  });

  it("reschedules SubagentSeriesThrottleMap on early timer wake and pauses SubagentTab list timers in detail view", async () => {
    vi.useFakeTimers();

    // 1. Simulate a 1ms-early setTimeout wakeup: must reschedule instead of stalling.
    let fakeNow = 1000;
    const observed: Record<string, string>[] = [];
    const throttle = new SubagentSeriesThrottleMap({
      holdMs: 5000,
      now: () => fakeNow,
      onChange: (labels) => observed.push({ ...labels }),
    });

    const itemA: ThrottledSeriesItem = {
      id: "sub-1",
      tool: { id: "t1", label: "read a.ts" },
    };
    const itemB: ThrottledSeriesItem = {
      id: "sub-1",
      tool: { id: "t2", label: "edit b.ts" },
    };

    throttle.sync([itemA], true);
    expect(observed[observed.length - 1]).toEqual({ "sub-1": "read a.ts" });

    fakeNow = 3000;
    throttle.sync([itemB], true);
    expect(observed[observed.length - 1]).toEqual({ "sub-1": "read a.ts" });

    // Timer fires after 3000ms while wall clock is 1ms early (5999 < 6000).
    fakeNow = 5999;
    vi.advanceTimersByTime(3000);
    expect(observed[observed.length - 1]).toEqual({ "sub-1": "read a.ts" });
    // Follow-up timer MUST be scheduled instead of stalling!
    expect(vi.getTimerCount()).toBe(1);

    fakeNow = 6000;
    vi.advanceTimersByTime(1);
    expect(observed[observed.length - 1]).toEqual({ "sub-1": "edit b.ts" });
    expect(vi.getTimerCount()).toBe(0);
    throttle.destroy();

    // 2. SubagentTab pauses all list throttle & duration timers when detail view hides the list.
    const activeTimeouts = new Map<ReturnType<typeof setTimeout>, number | undefined>();
    const activeIntervals = new Map<ReturnType<typeof setInterval>, number | undefined>();
    const realSetTimeout = globalThis.setTimeout;
    const realClearTimeout = globalThis.clearTimeout;
    const realSetInterval = globalThis.setInterval;
    const realClearInterval = globalThis.clearInterval;
    vi.spyOn(globalThis, "setTimeout").mockImplementation(((
      fn: (...a: unknown[]) => void,
      ms?: number,
      ...rest: unknown[]
    ) => {
      const handle = realSetTimeout(
        (...cbArgs: unknown[]) => {
          activeTimeouts.delete(handle);
          fn(...cbArgs);
        },
        ms,
        ...rest,
      );
      activeTimeouts.set(handle, ms);
      return handle;
    }) as typeof setTimeout);
    vi.spyOn(globalThis, "clearTimeout").mockImplementation(((
      handle?: ReturnType<typeof setTimeout>,
    ) => {
      if (handle !== undefined) activeTimeouts.delete(handle);
      realClearTimeout(handle);
    }) as typeof clearTimeout);
    vi.spyOn(globalThis, "setInterval").mockImplementation(((
      fn: (...a: unknown[]) => void,
      ms?: number,
      ...rest: unknown[]
    ) => {
      const handle = realSetInterval(fn, ms, ...rest);
      activeIntervals.set(handle, ms);
      return handle;
    }) as typeof setInterval);
    vi.spyOn(globalThis, "clearInterval").mockImplementation(((
      handle?: ReturnType<typeof setInterval>,
    ) => {
      if (handle !== undefined) activeIntervals.delete(handle);
      realClearInterval(handle);
    }) as typeof clearInterval);

    vi.setSystemTime(new Date("2026-12-10T10:00:00.000Z"));
    const stores = createTestStores();
    const root: Stream = {
      id: "sess-1:root",
      sessionId: "sess-1",
      role: "root",
      title: "root",
      harness: "codex",
      status: "running",
      startedAt: "2026-12-10T10:00:00.000Z",
    };
    const sub: Stream = {
      id: "sess-1:sub-1",
      sessionId: "sess-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "worker",
      harness: "codex",
      status: "running",
      startedAt: "2026-12-10T10:00:00.000Z",
    };
    const finishedSub: Stream = {
      id: "sess-1:sub-done",
      sessionId: "sess-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      harness: "codex",
      status: "completed",
      startedAt: "2026-12-10T09:59:00.000Z",
      finishedAt: "2026-12-10T09:59:30.000Z",
    };
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: sub.id,
        turnId: "t1",
        createdAt: "2026-12-10T10:00:00.000Z",
        payload: { kind: "turn", status: "started" },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: sub.id,
        turnId: "t1",
        createdAt: "2026-12-10T10:00:00.000Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "read",
          category: "read",
          status: "running",
          summary: "read first.ts",
        },
      },
    ];
    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 2,
      state: {
        session: makeSession({ status: "running" }),
        streams: [root, sub, finishedSub],
        events,
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const comp = mount(SubagentTab, {
      target: host,
      props: { session: stores.session },
    });

    try {
      await flushFake();
      // Start a second tool at t=1s so a 5s throttle timer + 1s duration interval are active.
      vi.advanceTimersByTime(1000);
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: sub.id,
          turnId: "t1",
          createdAt: "2026-12-10T10:00:01.000Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-2",
            name: "bash",
            category: "bash",
            status: "running",
            summary: "npm test",
          },
        },
      ];
      await flushFake();
      expect([...activeTimeouts.values()]).toEqual([4000]);
      expect([...activeIntervals.values()]).toEqual([1000]);

      // Opening detail view hides the list and immediately clears both the 4000ms throttle timer and 1000ms interval.
      stores.session.selectSubagent(finishedSub.id);
      await flushFake();
      expect([...activeTimeouts.values()]).not.toContain(4000);
      expect([...activeIntervals.values()]).toEqual([]);
      // Flush bits-ui Tooltip's one-shot 300ms skip-delay timer; no list timers remain or reschedule.
      vi.advanceTimersByTime(350);
      await flushFake();
      expect([...activeTimeouts.values()]).toEqual([]);
      expect([...activeIntervals.values()]).toEqual([]);

      // Returning to list immediately restores the current active action caption.
      stores.session.selectSubagent(null);
      await flushFake();
      expect(
        host.querySelector('[data-testid="subagent-running-action"]')?.textContent?.trim(),
      ).toBe("Выполняю npm · test");
    } finally {
      await unmount(comp);
      stores.destroy();
    }

    // 3. RightInspector passes active={activeTab === "subagent"} so SubagentTab keeps
    // zero timers running when mounted hidden inside another inspector tab.
    activeTimeouts.clear();
    activeIntervals.clear();
    const inspectorStores = createTestStores();
    const inspSubId = inspectorStores.session.open("node-local", "sess-1");
    inspectorStores.session.handleFrame({
      type: "session.snapshot",
      subId: inspSubId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 2,
      state: {
        session: makeSession({ status: "running" }),
        streams: [root, sub],
        events,
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    const inspHost = document.createElement("div");
    host.appendChild(inspHost);
    const inactiveInspComp = mount(RightInspector, {
      target: inspHost,
      props: {
        session: inspectorStores.session,
        inspector: inspectorStores.inspector,
        writeDisabledReason: null,
        hasActiveSession: true,
        activeTab: "usage",
        onTabChange: () => {},
        onClose: () => {},
      },
    });
    try {
      await flushFake();
      expect([...activeIntervals.values()]).toEqual([]);
      expect([...activeTimeouts.values()]).not.toContain(4000);
    } finally {
      await unmount(inactiveInspComp);
    }
    const activeInspComp = mount(RightInspector, {
      target: inspHost,
      props: {
        session: inspectorStores.session,
        inspector: inspectorStores.inspector,
        writeDisabledReason: null,
        hasActiveSession: true,
        activeTab: "subagent",
        onTabChange: () => {},
        onClose: () => {},
      },
    });
    try {
      await flushFake();
      expect([...activeIntervals.values()]).toContain(1000);
    } finally {
      await unmount(activeInspComp);
      inspectorStores.destroy();
    }
  });
});
