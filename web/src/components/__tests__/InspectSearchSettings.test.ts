import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { FileContent, NodeInfo, StreamEvent } from "../../gen/client.js";
import { CommandIntake, type IntakeAddress } from "../../lib/commandIntake.svelte.js";
import { resolveTargetLine } from "../../lib/diffFiles.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  BUSY_SUBMIT_PREFERENCE_STORAGE_KEY,
  PreferencesStore,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import FileViewerModal from "../inspector/FileViewerModal.svelte";
import SettingsModal from "../sidebar/SettingsModal.svelte";
import SidebarFilterBar from "../sidebar/SidebarFilterBar.svelte";
import CommandIntakeStatus from "../ui/CommandIntakeStatus.svelte";
import { createTestStores, flushAll, makeSession } from "./shellFixtures.js";

function createMemoryStorage(): PreferencesStorage & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (k) => data.get(k) ?? null,
    setItem: (k, v) => {
      data.set(k, v);
    },
  };
}

describe("Inspector, search palette, local search, settings reset, filter touch targets, and intake focus recovery", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    window.history.replaceState(null, "", "/");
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
    if (typeof globalThis.ResizeObserver === "undefined") {
      globalThis.ResizeObserver = class {
        observe(): void {}
        unobserve(): void {}
        disconnect(): void {}
      } as unknown as typeof ResizeObserver;
    }
  });

  afterEach(() => {
    host.remove();
    document.body.innerHTML = "";
    window.history.replaceState(null, "", "/");
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("opens Cmd/Ctrl+K palette with sidebar closed, leaves plain Cmd/Ctrl+F untouched, and opens Cmd/Ctrl+Shift+F local search expanding hidden tool groups", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 1280, storage: null });
    layout.closeLeft();

    const macNode: NodeInfo = {
      nodeId: "node-mac",
      name: "Mac",
      role: "local",
      state: "online",
      capabilities: [],
    };
    stores.shell.localNodeId = "node-mac";
    stores.shell.nodes = { "node-mac": macNode };
    stores.shell.sessionsByNode = {
      "node-mac": [
        {
          id: "sess-1",
          nodeId: "node-mac",
          title: "Alpha session",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-01-01T00:00:00Z",
          updatedAt: "2026-01-01T00:00:00Z",
        },
        {
          id: "sess-arch",
          nodeId: "node-mac",
          title: "Archived Bravo",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          archivedAt: "2026-01-01T01:00:00Z",
          createdAt: "2026-01-01T00:00:00Z",
          updatedAt: "2026-01-01T01:00:00Z",
        },
      ],
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Inspect alpha keyword",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:01Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-hidden",
          name: "bash",
          category: "bash",
          status: "completed",
          summary: "run grep",
          output: "HIDDEN_TOOL_MATCH_TOKEN",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "root",
        createdAt: "2026-01-01T00:00:02Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Answer with alpha keyword",
        },
      },
    ];

    const subId = stores.session.open("node-mac", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-mac",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 3,
      state: {
        session: makeSession({ id: "sess-1", title: "Alpha session" }),
        streams: [
          {
            id: "root",
            sessionId: "sess-1",
            role: "root",
            title: "Main",
            harness: "codex",
            status: "completed",
            startedAt: "2026-01-01T00:00:00Z",
          },
        ],
        events,
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const mounted = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Plain Cmd/Ctrl+F MUST NOT be intercepted (reserved for browser native find).
      const plainFind = new KeyboardEvent("keydown", {
        key: "f",
        metaKey: true,
        cancelable: true,
      });
      window.dispatchEvent(plainFind);
      expect(plainFind.defaultPrevented).toBe(false);
      expect(document.querySelector('[data-testid="session-search-bar"]')).toBeNull();

      // Cmd/Ctrl+K opens global command palette even though sidebar is closed.
      const cmdK = new KeyboardEvent("keydown", {
        key: "k",
        metaKey: true,
        cancelable: true,
      });
      window.dispatchEvent(cmdK);
      await flushAll();
      expect(cmdK.defaultPrevented).toBe(true);
      const palette = document.querySelector('[data-testid="command-palette"]');
      expect(palette).not.toBeNull();
      expect(palette?.textContent).toContain("Archived Bravo");

      // Close palette via Cmd+K toggle.
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "k", metaKey: true, cancelable: true }),
      );
      await flushAll();
      expect(document.querySelector('[data-testid="command-palette"]')).toBeNull();

      // Cmd/Ctrl+Shift+F opens local in-session search.
      const cmdShiftF = new KeyboardEvent("keydown", {
        key: "F",
        metaKey: true,
        shiftKey: true,
        cancelable: true,
      });
      window.dispatchEvent(cmdShiftF);
      await flushAll();
      expect(cmdShiftF.defaultPrevented).toBe(true);
      const searchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="session-search-input"]',
      )!;
      expect(searchInput).not.toBeNull();

      // Type query matching hidden tool output -> 0 until tools toggle is enabled.
      searchInput.value = "HIDDEN_TOOL_MATCH_TOKEN";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(
        document.querySelector('[data-testid="session-search-counter"]')?.textContent?.trim(),
      ).toBe("0");

      // Enable commands/outputs toggle -> finds match and auto-expands the collapsed action group!
      document
        .querySelector<HTMLButtonElement>('[data-testid="session-search-tools-toggle"]')!
        .click();
      await flushAll();
      expect(
        document.querySelector('[data-testid="session-search-counter"]')?.textContent?.trim(),
      ).toBe("1 из 1");
      const addr = { nodeId: "node-mac", sessionId: "sess-1", streamId: "root" };
      expect(Object.keys(stores.readingState.getDisclosures(addr).expandedGroups).length).toBe(1);
    } finally {
      await unmount(mounted);
      stores.destroy();
    }
  });

  it("renders line 146 shifted-line warning and confirmed target line highlight in FileViewerModal", async () => {
    const lines = Array.from({ length: 150 }, (_, i) => `const line_${i + 1} = ${i + 1};`);
    lines.splice(9, 1); // shift line 146 -> 145
    const file: FileContent = {
      path: "/repo/a/src/target.ts",
      content: lines.join("\n"),
      sizeBytes: 2400,
      binary: false,
      truncated: false,
    };
    const resolution = resolveTargetLine(
      lines,
      {
        line: 146,
        expectedText: "const line_146 = 146;",
        contextBefore: "const line_145 = 145;",
        contextAfter: "const line_147 = 147;",
      },
      false,
    );

    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file,
        requestedPath: "/repo/a/src/target.ts",
        lineResolution: resolution,
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const warning = document.querySelector('[data-testid="file-viewer-line-warning"]');
      expect(warning).not.toBeNull();
      expect(warning?.textContent).toContain("146");
      expect(warning?.textContent).toContain("145");

      const targetRow = document.querySelector<HTMLElement>(
        '[data-testid="file-viewer-target-line"]',
      );
      expect(targetRow?.dataset.lineNumber).toBe("145");
    } finally {
      await unmount(mounted);
    }
  });

  it("previews and resets local settings section with 6.5s undo toast and preserves concurrent tab edits on undo", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    prefs.setBusySubmitMode("queue");
    prefs.setActionGroupDefault("expanded");

    const mounted = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();

      // Trigger reset preview -> shows old -> default.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-section-btn"]')!
        .click();
      await flushAll();
      const preview = document.querySelector('[data-testid="settings-reset-preview"]');
      expect(preview).not.toBeNull();
      expect(preview?.textContent).toContain("Поставить в очередь");
      expect(preview?.textContent).toContain("Уточнить сейчас");

      // Cancel preview leaves setting untouched.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-cancel-btn"]')!
        .click();
      await flushAll();
      expect(prefs.busySubmitMode).toBe("queue");

      // Confirm reset -> resets delivery only, keeps display section, opens undo toast.
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-section-btn"]')!
        .click();
      await flushAll();
      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-confirm-btn"]')!
        .click();
      await flushAll();
      expect(prefs.busySubmitMode).toBe("steer");
      expect(prefs.actionGroupDefault).toBe("expanded");
      expect(document.querySelector('[data-testid="settings-reset-undo-toast"]')).not.toBeNull();

      // Simulate concurrent edit in another tab before clicking Undo.
      storage.setItem(BUSY_SUBMIT_PREFERENCE_STORAGE_KEY, "queue");

      document
        .querySelector<HTMLButtonElement>('[data-testid="settings-reset-undo-btn"]')!
        .click();
      await flushAll();

      // Conflict alert stays visible after undo toast disappears, and concurrent value is preserved.
      expect(document.querySelector('[data-testid="settings-reset-undo-toast"]')).toBeNull();
      expect(document.querySelector('[data-testid="settings-undo-conflict-alert"]')).not.toBeNull();
      expect(prefs.busySubmitMode).toBe("queue");
    } finally {
      await unmount(mounted);
      prefs.destroy();
    }
  });

  it("enlarges SidebarFilterBar clear touch target and right input padding on phone widths (320/390px)", async () => {
    const mounted = mount(SidebarFilterBar, {
      target: host,
      props: {
        query: "alpha",
        statusFilter: "all",
        isFiltering: true,
        isPhone: true,
        onQueryChange: vi.fn(),
        onStatusChange: vi.fn(),
        onClear: vi.fn(),
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const clearBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-filter-clear"]',
      )!;
      expect(clearBtn).not.toBeNull();
      expect(clearBtn.className).toContain("h-11");
      expect(clearBtn.className).toContain("w-11");
      expect(clearBtn.className).toContain("min-h-[44px]");
      expect(clearBtn.className).toContain("min-w-[44px]");

      const input = host.querySelector<HTMLInputElement>("input")!;
      expect(input.className).toContain("pr-11");
      expect(input.className).toContain("min-h-[44px]");

      const chips = Array.from(
        host.querySelectorAll<HTMLButtonElement>('[data-testid="sidebar-status-filters"] button'),
      );
      expect(chips.length).toBeGreaterThanOrEqual(6);
      for (const chip of chips) {
        expect(chip.className).toContain("min-h-[36px]");
      }
    } finally {
      await unmount(mounted);
    }
  });

  it("moves focus to a logical fallback element instead of document.body when closing the last CommandIntakeStatus notice via keyboard", async () => {
    const fallbackBtn = document.createElement("button");
    fallbackBtn.textContent = "Composer fallback";
    host.appendChild(fallbackBtn);

    const node: NodeInfo = {
      nodeId: "work",
      nodeEpoch: "epoch-1",
      supportsCommandIntake: true,
      role: "node",
      state: "online",
      name: "Work",
      capabilities: [],
    };
    const addr: IntakeAddress = {
      nodeId: "work",
      nodeEpoch: "epoch-1",
      commandId: "d8177e29-4f67-4bd7-aef8-0e9a745b6099",
    };

    const intake = new CommandIntake(() => node, () => "Alpha task");
    intake.configure({
      submit: vi.fn().mockRejectedValueOnce(new Error("offline")),
      lookup: vi.fn(),
      errorStatus: () => 0,
    });
    await expect(
      intake.submit("work", { operation: "stop_session", sessionId: "sess-1" }, addr.commandId),
    ).rejects.toThrow("offline");

    const mountTarget = document.createElement("div");
    host.appendChild(mountTarget);
    const mounted = mount(CommandIntakeStatus, {
      target: mountTarget,
      props: {
        intake,
        onOpenSession: vi.fn(),
        onFocusFallback: () => fallbackBtn,
      },
    });

    try {
      await flushAll();
      const toggle = mountTarget.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
      toggle.click();
      await flushAll();

      const closeBtn = Array.from(
        mountTarget.querySelectorAll<HTMLButtonElement>("#command-intake-panel button"),
      ).find((b) => b.textContent?.includes("Скрыть") || b.textContent?.includes("Закрыть"))!;
      closeBtn.focus();
      expect(document.activeElement).toBe(closeBtn);

      // Activate dismiss button as keyboard Enter/Space does -> entire status section unmounts.
      closeBtn.click();
      await flushAll();

      expect(mountTarget.querySelector('[data-testid="command-intake-status"]')).toBeNull();
      expect(document.activeElement).toBe(fallbackBtn);
      expect(document.activeElement).not.toBe(document.body);
    } finally {
      await unmount(mounted);
      intake.destroy();
    }
  });
});
