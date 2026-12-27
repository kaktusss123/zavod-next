import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { FileContent, NodeInfo, StreamEvent } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import { CommandIntake, type IntakeAddress } from "../../lib/commandIntake.svelte.js";
import { resolveTargetLine } from "../../lib/diffFiles.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  BUSY_SUBMIT_PREFERENCE_STORAGE_KEY,
  PreferencesStore,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";
import { buildSearchPaletteResults } from "../../lib/searchPalette.js";
import { projectStreamTurns } from "../../lib/xray.js";
import FileViewerModal from "../inspector/FileViewerModal.svelte";
import CommandPalette from "../search/CommandPalette.svelte";
import SettingsModal from "../settings/SettingsModal.svelte";
import SidebarFilterBar from "../sidebar/SidebarFilterBar.svelte";
import CommandIntakeStatus from "../ui/CommandIntakeStatus.svelte";
import { installReadingGeometryMock, settleFrames } from "./readingFixtures.js";
import { activateSession, createTestStores, flushAll, makeSession } from "./shellFixtures.js";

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

  it("opens Cmd/Ctrl+K palette with sidebar closed, intercepts plain Cmd/Ctrl+F with Esc focus restore, skips modal search hijack, and keeps Cmd/Ctrl+Shift+F expanding hidden tool groups", async () => {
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

      // Plain Cmd/Ctrl+F intercepts and opens local in-session search, remembering focus for Esc restore.
      const detailsToggle = document.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      );
      const focusOrigin =
        detailsToggle ??
        document.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      focusOrigin.focus();
      expect(document.activeElement).toBe(focusOrigin);

      const plainFind = new KeyboardEvent("keydown", {
        key: "f",
        metaKey: true,
        cancelable: true,
      });
      window.dispatchEvent(plainFind);
      await flushAll();
      expect(plainFind.defaultPrevented).toBe(true);
      const plainSearchInput = document.querySelector<HTMLInputElement>(
        '[data-testid="session-search-input"]',
      )!;
      expect(plainSearchInput).not.toBeNull();
      expect(document.activeElement).toBe(plainSearchInput);

      // Escape closes local search and restores focus to the element focused before Cmd+F.
      plainSearchInput.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(document.querySelector('[data-testid="session-search-bar"]')).toBeNull();
      expect(document.activeElement).toBe(focusOrigin);

      // Ctrl+F also opens local search on non-macOS keyboards.
      const ctrlFind = new KeyboardEvent("keydown", {
        key: "f",
        ctrlKey: true,
        cancelable: true,
      });
      window.dispatchEvent(ctrlFind);
      await flushAll();
      expect(ctrlFind.defaultPrevented).toBe(true);
      expect(document.querySelector('[data-testid="session-search-bar"]')).not.toBeNull();
      document
        .querySelector<HTMLInputElement>('[data-testid="session-search-input"]')!
        .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.querySelector('[data-testid="session-search-bar"]')).toBeNull();

      // Cmd/Ctrl+K opens global command palette even though sidebar is closed;
      // plain Cmd+F must NOT hijack search while CommandPalette is open.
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

      const findInPalette = new KeyboardEvent("keydown", {
        key: "f",
        metaKey: true,
        cancelable: true,
      });
      window.dispatchEvent(findInPalette);
      await flushAll();
      expect(findInPalette.defaultPrevented).toBe(false);
      expect(document.querySelector('[data-testid="session-search-bar"]')).toBeNull();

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
      ).toBe("1 / 1");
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

  it("restores saved scrollTop in FileViewerModal when no explicit target line takes precedence", async () => {
    const lines = Array.from({ length: 120 }, (_, i) => `line ${i + 1}`);
    const file: FileContent = {
      path: "/repo/a/src/long.ts",
      content: lines.join("\n"),
      sizeBytes: 1200,
      binary: false,
      truncated: false,
    };

    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file,
        requestedPath: "/repo/a/src/long.ts",
        scrollTop: 340,
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const modal = document.querySelector<HTMLElement>('[data-testid="file-viewer-modal"]')!;
      const scrollContainer = modal.querySelector<HTMLDivElement>(".overflow-auto")!;
      expect(scrollContainer.scrollTop).toBe(340);

      // Plain Cmd+F inside FileViewerModal opens in-file search and Esc restores focus inside modal.
      const searchBtn = modal.querySelector<HTMLButtonElement>('[data-testid="file-viewer-search-btn"]')!;
      searchBtn.focus();
      expect(document.activeElement).toBe(searchBtn);
      const findEv = new KeyboardEvent("keydown", {
        key: "f",
        metaKey: true,
        bubbles: true,
        cancelable: true,
      });
      modal.dispatchEvent(findEv);
      await flushAll();
      expect(findEv.defaultPrevented).toBe(true);
      const inFileInput = modal.querySelector<HTMLInputElement>('[data-testid="file-viewer-search-input"]')!;
      expect(inFileInput).not.toBeNull();
      expect(document.activeElement).toBe(inFileInput);

      inFileInput.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(modal.querySelector('[data-testid="file-viewer-search-bar"]')).toBeNull();
      expect(document.activeElement).toBe(searchBtn);
    } finally {
      await unmount(mounted);
    }
  });

  it("allows free scrolling after opening a file at a target line or stepping an in-file search match", async () => {
    const geometry = installReadingGeometryMock();
    const lines = Array.from({ length: 160 }, (_, i) =>
      i + 1 === 15 ? "const unique_needle = true;" : `const line_${i + 1} = ${i + 1};`,
    );
    const readSessionFile = vi.fn().mockResolvedValue({
      path: "/tmp/session/journal.go",
      content: lines.join("\n"),
      binary: false,
      sizeBytes: lines.join("\n").length,
      truncated: false,
    });
    const stores = createTestStores({ readSessionFile });
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-04-10T10:00:00Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Inspect [journal.go](/tmp/session/journal.go#L102).",
        },
      },
    ]);

    const scrolledLines: string[] = [];
    const origScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function (this: HTMLElement) {
      const lineNum = this.dataset?.lineNumber;
      if (lineNum) {
        scrolledLines.push(lineNum);
        const scroller = this.closest<HTMLDivElement>(".zavod-file-scroll");
        if (scroller) {
          scroller.scrollTop = Number(lineNum) * 20;
        }
      }
    };

    const component = mount(App, {
      target: host,
      props: { stores, autoStart: false },
    });
    try {
      await flushAll();
      await settleFrames();

      const link = host.querySelector<HTMLAnchorElement>(".markdown-body a")!;
      expect(link).not.toBeNull();
      link.click();
      await flushAll();

      const modal = document.querySelector<HTMLElement>('[data-testid="file-viewer-modal"]')!;
      const scrollContainer = modal.querySelector<HTMLDivElement>(".zavod-file-scroll")!;
      expect(scrolledLines).toEqual(["102"]);
      expect(scrollContainer.scrollTop).toBe(2040);

      // Scrolling away from the target line must not snap back to line 102.
      scrollContainer.scrollTop = 3200;
      scrollContainer.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(scrolledLines).toEqual(["102"]);
      expect(scrollContainer.scrollTop).toBe(3200);

      // Unrelated viewer updates (e.g. stale banner on disconnect) must not snap back either.
      stores.inspector.syncActiveSession(
        stores.session.activeNodeId,
        stores.session.activeSessionId,
        stores.session.openGeneration,
        true,
        { nodeOnline: false },
      );
      await flushAll();
      expect(scrolledLines).toEqual(["102"]);
      expect(scrollContainer.scrollTop).toBe(3200);

      // Searching inside the file jumps once to the active match, then allows scrolling away.
      const searchBtn = modal.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-search-btn"]',
      )!;
      searchBtn.click();
      await flushAll();
      const searchInput = modal.querySelector<HTMLInputElement>(
        '[data-testid="file-viewer-search-input"]',
      )!;
      searchInput.value = "unique_needle";
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(scrolledLines).toEqual(["102", "15"]);

      scrollContainer.scrollTop = 2600;
      scrollContainer.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(scrolledLines).toEqual(["102", "15"]);
      expect(scrollContainer.scrollTop).toBe(2600);

      // Explicitly stepping the single match with Enter jumps back to line 15.
      searchInput.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(scrolledLines).toEqual(["102", "15", "15"]);
      expect(scrollContainer.scrollTop).toBe(300);
    } finally {
      HTMLElement.prototype.scrollIntoView = origScrollIntoView;
      await unmount(component);
      stores.destroy();
      geometry.restore();
    }
  });

  it("routes agent artifact links and outside absolute local paths through the session viewer", async () => {
    const geometry = installReadingGeometryMock();
    const readSessionFile = vi.fn().mockImplementation((_nodeId, _sessionId, path: string) =>
      Promise.resolve({
        path,
        content: path === "/other/notes.txt" ? "Outside note" : "Demo",
        binary: false,
        sizeBytes: path === "/other/notes.txt" ? 12 : 4,
        truncated: false,
      }),
    );
    const stores = createTestStores({ readSessionFile });
    activateSession(stores, [{
      seq: 1,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId: "t1",
      createdAt: "2026-04-10T10:00:00Z",
      payload: {
        kind: "message",
        role: "assistant",
        text: "[**Demo**](sandbox:/tmp/session/demo.html) · [Other](file:///other/notes.txt)",
      },
    }]);
    const component = mount(App, {
      target: host,
      props: { stores, autoStart: false },
    });
    try {
      await flushAll();
      await settleFrames();
      const links = host.querySelectorAll<HTMLAnchorElement>(".markdown-body a");
      expect(links).toHaveLength(2);
      links[1].click();
      await flushAll();
      expect(stores.inspector.viewer.open).toBe(true);
      expect(stores.inspector.viewer.requestedPath).toBe("/other/notes.txt");
      expect(stores.inspector.viewer.root?.rootKind).toBe("host");
      expect(host.querySelector('[data-testid="navigation-notice"]')).toBeNull();
      expect(readSessionFile).toHaveBeenCalledWith("node-local", "sess-1", "/other/notes.txt");
      links[0].querySelector("strong")!.click();
      await flushAll();
      expect(stores.inspector.viewer.open).toBe(true);
      expect(stores.inspector.viewer.requestedPath).toBe("/tmp/session/demo.html");
      expect(stores.inspector.viewer.root?.rootKind).toBe("session");
      expect(readSessionFile).toHaveBeenCalledTimes(2);
      expect(readSessionFile).toHaveBeenLastCalledWith("node-local", "sess-1", "/tmp/session/demo.html");
    } finally {
      unmount(component);
      geometry.restore();
    }
  });

  it("resolves relative markdown links via server: opens unique match directly, filters picker to existing files, handles missing files, works with 1 project + sessionDir, and falls back on 501", async () => {
    const geometry = installReadingGeometryMock();
    const resolveSessionFile = vi.fn().mockImplementation(
      async (_nodeId: string, _sessionId: string, path: string) => {
        if (path === "tfvalidator-531.md") {
          return {
            path,
            candidates: [
              {
                rootKind: "session" as const,
                canonicalPath: "/tmp/session",
                fullPath: "/tmp/session/tfvalidator-531.md",
                relativePath: "tfvalidator-531.md",
              },
            ],
          };
        }
        if (path === "README.md") {
          return {
            path,
            candidates: [
              {
                rootKind: "project" as const,
                projectName: "trino-instance",
                bindingId: "bind-a",
                canonicalPath: "/repos/trino-instance",
                fullPath: "/repos/trino-instance/README.md",
                relativePath: "README.md",
              },
              {
                rootKind: "session" as const,
                canonicalPath: "/tmp/session",
                fullPath: "/tmp/session/README.md",
                relativePath: "README.md",
              },
            ],
          };
        }
        if (path === "legacy.md") {
          throw new ApiError(501, "bad_request", "unsupported capability: legacy peer");
        }
        return { path, candidates: [] };
      },
    );
    const readSessionFile = vi.fn().mockImplementation((_nodeId, _sessionId, path: string) =>
      Promise.resolve({
        path,
        content: `content of ${path}`,
        binary: false,
        sizeBytes: 32,
        truncated: false,
      }),
    );
    const stores = createTestStores({ readSessionFile, resolveSessionFile });
    activateSession(stores, [{
      seq: 1,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId: "t1",
      createdAt: "2026-04-10T10:00:00Z",
      payload: {
        kind: "message",
        role: "assistant",
        text: "[Report](tfvalidator-531.md) · [Readme](README.md) · [Missing](missing.md) · [Legacy](legacy.md)",
      },
    }]);
    stores.session.projects = [
      {
        name: "trino-instance",
        canonicalPath: "/repos/trino-instance",
        kind: "repo",
        bindingId: "bind-a",
        addedAt: "2026-01-01T00:00:00Z",
      },
      {
        name: "trino-lib",
        canonicalPath: "/repos/trino-lib",
        kind: "repo",
        bindingId: "bind-b",
        addedAt: "2026-01-01T00:00:00Z",
      },
    ];
    const component = mount(App, {
      target: host,
      props: { stores, autoStart: false },
    });
    try {
      await flushAll();
      await settleFrames();
      const links = host.querySelectorAll<HTMLAnchorElement>(".markdown-body a");
      expect(links).toHaveLength(4);

      // 1. Unique match in sessionDir -> opens directly without picker.
      links[0].click();
      await flushAll();
      expect(resolveSessionFile).toHaveBeenCalledWith(
        "node-local",
        "sess-1",
        "tfvalidator-531.md",
        expect.any(AbortSignal),
      );
      expect(document.querySelector('[data-testid="file-viewer-ambiguous-picker"]')).toBeNull();
      expect(stores.inspector.viewer.open).toBe(true);
      expect(stores.inspector.viewer.requestedPath).toBe("/tmp/session/tfvalidator-531.md");
      expect(stores.inspector.viewer.root?.rootKind).toBe("session");
      expect(readSessionFile).toHaveBeenCalledWith(
        "node-local",
        "sess-1",
        "/tmp/session/tfvalidator-531.md",
      );

      // 2. Multiple existing matches -> picker lists ONLY the 2 existing roots (not trino-lib).
      stores.inspector.closeFile();
      await flushAll();
      links[1].click();
      await flushAll();
      const picker = document.querySelector('[data-testid="file-viewer-ambiguous-picker"]');
      expect(picker).not.toBeNull();
      expect(picker?.textContent).toContain("найден в нескольких корнях");
      const candidateButtons = picker!.querySelectorAll<HTMLButtonElement>(
        '[data-testid="file-viewer-candidate-btn"]',
      );
      expect(candidateButtons).toHaveLength(2);
      expect(candidateButtons[0].textContent).toContain("/repos/trino-instance/README.md");
      expect(candidateButtons[1].textContent).toContain("/tmp/session/README.md");
      candidateButtons[0].click();
      await flushAll();
      expect(readSessionFile).toHaveBeenLastCalledWith(
        "node-local",
        "sess-1",
        "/repos/trino-instance/README.md",
      );

      // 3. Missing file -> shows honest error instead of picker.
      stores.inspector.closeFile();
      await flushAll();
      links[2].click();
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-ambiguous-picker"]')).toBeNull();
      expect(stores.inspector.viewer.error).toContain("missing.md");

      // 4. Legacy 501 -> falls back to client picker with all 3 roots and legacy wording.
      stores.inspector.closeFile();
      await flushAll();
      links[3].click();
      await flushAll();
      const legacyPicker = document.querySelector('[data-testid="file-viewer-ambiguous-picker"]');
      expect(legacyPicker).not.toBeNull();
      expect(legacyPicker?.textContent).toContain("соответствует нескольким разрешённым корням");
      expect(
        legacyPicker!.querySelectorAll('[data-testid="file-viewer-candidate-btn"]'),
      ).toHaveLength(3);

      // 5. Single project + sessionDir still resolves on the server so session-only files work.
      stores.inspector.closeFile();
      stores.session.projects = [stores.session.projects[0]!];
      await flushAll();
      links[0].click();
      await flushAll();
      expect(stores.inspector.viewer.requestedPath).toBe("/tmp/session/tfvalidator-531.md");
      expect(stores.inspector.viewer.root?.rootKind).toBe("session");
    } finally {
      await unmount(component);
      stores.destroy();
      geometry.restore();
    }
  });

  it("preserves session A file step across A -> B -> Back to A and waits for session A snapshot before authorizing root", async () => {
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(600);
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(600);
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
      height: 600,
      width: 800,
      top: 0,
      left: 0,
      right: 800,
      bottom: 600,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    } as DOMRect);
    const readSessionFile = vi.fn().mockResolvedValue({
      path: "/repo/a/src/index.ts",
      content: "export const ok = true;\n".repeat(40),
      sizeBytes: 960,
      binary: false,
      truncated: false,
    });
    const stores = createTestStores({ readSessionFile });
    const sentFrames: Array<{ type: string; subId?: string; sessionId?: string }> = [];
    vi.spyOn(stores.ws, "send").mockImplementation((frame) => {
      sentFrames.push(frame as { type: string; subId?: string; sessionId?: string });
      return true;
    });
    stores.ws.status = "connected";
    stores.shell.nodes = {
      "node-mac": {
        nodeId: "node-mac",
        nodeEpoch: "ep-1",
        name: "Mac",
        role: "hub",
        state: "online",
        capabilities: [],
      },
    };
    stores.shell.sessionsByNode = {
      "node-mac": [
        {
          id: "sess-a",
          nodeId: "node-mac",
          title: "Session A",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:00:00Z",
        },
        {
          id: "sess-b",
          nodeId: "node-mac",
          title: "Session B",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:01:00Z",
          updatedAt: "2026-04-10T10:01:00Z",
        },
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1440 });
    const mounted = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    const projA = {
      name: "repo-a",
      canonicalPath: "/repo/a",
      kind: "repo" as const,
      bindingId: "bind-a",
      addedAt: "2026-01-01T00:00:00Z",
    };

    try {
      await flushAll();

      // Open Session A and deliver its snapshot with repo-a attached.
      const cardA = Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
        b.textContent?.includes("Session A"),
      )!;
      cardA.click();
      await flushAll();

      const subA1 = [...sentFrames]
        .reverse()
        .find((f) => f.type === "subscribe.session" && f.sessionId === "sess-a")!;
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subA1.subId!,
        nodeId: "node-mac",
        sessionId: "sess-a",
        nodeEpoch: "ep-1",
        seq: 1,
        state: {
          session: makeSession({ id: "sess-a", title: "Session A", status: "idle" }),
          streams: [
            {
              id: "root-a",
              sessionId: "sess-a",
              role: "root",
              title: "Main",
              harness: "codex",
              status: "completed",
              startedAt: "2026-04-10T10:00:00Z",
            },
          ],
          events: [
            {
              seq: 1,
              sessionId: "sess-a",
              streamId: "root-a",
              turnId: "t1",
              createdAt: "2026-04-10T10:00:00Z",
              payload: {
                kind: "message",
                role: "assistant",
                text: "See [index.ts](/repo/a/src/index.ts) for details.",
              },
            },
          ],
          queue: [],
          dialogs: [],
          projects: [projA],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      // Click markdown file link in Session A -> opens FileViewerModal and pushes file history step.
      const fileLink = document.querySelector<HTMLAnchorElement>(
        'a[data-zavod-file-href="/repo/a/src/index.ts"]',
      )!;
      expect(fileLink).not.toBeNull();
      fileLink.click();
      await flushAll();
      expect(stores.inspector.viewer.open).toBe(true);
      expect(stores.inspector.viewer.requestedPath).toBe("/repo/a/src/index.ts");
      const fileStepState = window.history.state;
      const fileStepHash = window.location.hash;

      // Switch directly to Session B via Cmd+K while FileViewerModal is open ->
      // viewer closes WITHOUT revoking Session A's file step or showing revocation notice.
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "k", metaKey: true, cancelable: true }),
      );
      await flushAll();
      const paletteSessionB = Array.from(
        document.querySelectorAll<HTMLButtonElement>('[data-testid="command-palette"] button'),
      ).find((b) => b.textContent?.includes("Session B"))!;
      expect(paletteSessionB).not.toBeNull();
      paletteSessionB.click();
      await flushAll();
      expect(stores.session.activeSessionId).toBe("sess-b");
      expect(stores.inspector.viewer.open).toBe(false);
      expect(document.querySelector('[data-testid="navigation-notice"]')).toBeNull();

      // Simulate browser Back to Session A's file step BEFORE Session A's snapshot arrives.
      window.history.replaceState(fileStepState, "", fileStepHash);
      window.dispatchEvent(new PopStateEvent("popstate"));
      await flushAll();

      // While Session A is still loading, must NOT reject the file root as detached.
      expect(stores.session.activeSessionId).toBe("sess-a");
      expect(stores.session.loading).toBe(true);
      expect(document.querySelector('[data-testid="navigation-notice"]')).toBeNull();

      // Deliver Session A's snapshot with repo-a still attached -> file viewer reopens cleanly!
      const subA2 = [...sentFrames]
        .reverse()
        .find((f) => f.type === "subscribe.session" && f.sessionId === "sess-a")!;
      expect(subA2.subId).not.toBe(subA1.subId);
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subA2.subId!,
        nodeId: "node-mac",
        sessionId: "sess-a",
        nodeEpoch: "ep-1",
        seq: 1,
        state: {
          session: makeSession({ id: "sess-a", title: "Session A", status: "idle" }),
          streams: [
            {
              id: "root-a",
              sessionId: "sess-a",
              role: "root",
              title: "Main",
              harness: "codex",
              status: "completed",
              startedAt: "2026-04-10T10:00:00Z",
            },
          ],
          events: [],
          queue: [],
          dialogs: [],
          projects: [projA],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      expect(document.querySelector('[data-testid="navigation-notice"]')).toBeNull();
      expect(stores.inspector.viewer.open).toBe(true);
      expect(stores.inspector.viewer.requestedPath).toBe("/repo/a/src/index.ts");
    } finally {
      await unmount(mounted);
      stores.destroy();
    }
  });

  it("disables composer secret-files trigger when offline and isolates in-flight secret creation across session switches", async () => {
    let resolveCreate!: (receipt: {
      nodeId: string;
      nodeEpoch: string;
      commandId: string;
      operation: "create_secret_file";
      state: "applied";
      replayed: boolean;
      sessionId: string;
      resultId: string;
    }) => void;
    const stores = createTestStores({
      listSecretFiles: vi.fn().mockResolvedValue([]),
      createSecretFile: vi.fn().mockImplementation(
        () =>
          new Promise((resolve) => {
            resolveCreate = resolve;
          }),
      ),
    });
    const sentFrames: Array<{ type: string; subId?: string; sessionId?: string }> = [];
    vi.spyOn(stores.ws, "send").mockImplementation((frame) => {
      sentFrames.push(frame as { type: string; subId?: string; sessionId?: string });
      return true;
    });
    stores.ws.status = "connected";
    stores.shell.nodes = {
      "node-mac": {
        nodeId: "node-mac",
        nodeEpoch: "ep-1",
        name: "Mac",
        role: "hub",
        state: "online",
        capabilities: [],
      },
    };
    stores.shell.sessionsByNode = {
      "node-mac": [
        {
          id: "sess-a",
          nodeId: "node-mac",
          title: "Session A",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:00:00Z",
        },
        {
          id: "sess-b",
          nodeId: "node-mac",
          title: "Session B",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:01:00Z",
          updatedAt: "2026-04-10T10:01:00Z",
        },
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1440 });
    const mounted = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Open Session A and deliver snapshot.
      Array.from(document.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.includes("Session A"))!
        .click();
      await flushAll();
      const subA = [...sentFrames]
        .reverse()
        .find((f) => f.type === "subscribe.session" && f.sessionId === "sess-a")!;
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: subA.subId!,
        nodeId: "node-mac",
        sessionId: "sess-a",
        nodeEpoch: "ep-1",
        seq: 1,
        state: {
          session: makeSession({ id: "sess-a", title: "Session A", status: "idle" }),
          streams: [
            {
              id: "root-a",
              sessionId: "sess-a",
              role: "root",
              title: "Main",
              harness: "codex",
              status: "completed",
              startedAt: "2026-04-10T10:00:00Z",
            },
          ],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      // When a session has no secrets yet, the padlock stays out of the bottom bar and lives in the `+` menu.
      expect(document.querySelector('[data-testid="composer-secrets-btn"]')).toBeNull();

      const addBtn = document.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!;
      addBtn.click();
      await flushAll();
      const secretMenuItem = document.querySelector<HTMLButtonElement>(
        '[data-testid="composer-popup-item"][data-item-kind="secret-files"]',
      )!;
      expect(secretMenuItem.disabled).toBe(false);

      // Open secret panel from `+` menu, fill form, and start async create on Session A.
      secretMenuItem.click();
      await flushAll();
      Array.from(document.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.includes("Добавить секрет"))!
        .click();
      await flushAll();

      const nameInput = document.querySelector<HTMLInputElement>(
        '[data-testid="secret-name-input"]',
      )!;
      const valueInput = document.querySelector<HTMLInputElement>(
        '[data-testid="secret-value-input"]',
      )!;
      nameInput.value = "sess-a-key";
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
      valueInput.value = "top-secret";
      valueInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      document
        .querySelector<HTMLFormElement>('[data-testid="add-secret-file-form"]')!
        .dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushAll();

      // Switch to Session B BEFORE createSecretFile settles!
      Array.from(document.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.includes("Session B"))!
        .click();
      await flushAll();

      resolveCreate({
        nodeId: "node-mac",
        nodeEpoch: "ep-1",
        commandId: "cmd-sec-a",
        operation: "create_secret_file",
        state: "applied",
        replayed: false,
        sessionId: "sess-a",
        resultId: "sec-created-in-a",
      });
      await flushAll();

      // Newly created secret MUST be selected ONLY on Session A, NEVER on Session B!
      expect(stores.composer.getDraft("node-mac", "sess-a").selectedSecretFileIds).toEqual([
        "sec-created-in-a",
      ]);
      expect(stores.composer.getDraft("node-mac", "sess-b").selectedSecretFileIds).toEqual([]);

      // Switch back to Session A (which owns the selected secret) and take node offline -> padlock badge becomes disabled.
      Array.from(document.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.includes("Session A"))!
        .click();
      await flushAll();
      stores.shell.nodes = {
        "node-mac": {
          nodeId: "node-mac",
          nodeEpoch: "ep-1",
          name: "Mac",
          role: "hub",
          state: "offline",
          capabilities: [],
        },
      };
      await flushAll();
      expect(
        document.querySelector<HTMLButtonElement>('[data-testid="composer-secrets-btn"]')?.disabled,
      ).toBe(true);
    } finally {
      await unmount(mounted);
      stores.destroy();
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
        initialSectionId: "delivery",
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

      // Two-column settings rail uses <nav> (no <aside>), shows feed preview in Оформление reacting to actionGroupDefault, and supports '/' rail search.
      const modal = document.querySelector<HTMLElement>('[data-testid="settings-modal"]')!;
      expect(modal.querySelector("aside")).toBeNull();
      expect(modal.querySelector('[data-testid="settings-nav-rail"]')?.tagName).toBe("NAV");
      modal
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-display"]')!
        .click();
      await flushAll();
      const feedPreview = modal.querySelector<HTMLElement>('[data-testid="pref-feed-preview"]');
      expect(feedPreview).not.toBeNull();
      expect(feedPreview?.dataset.groupMode).toBe("expanded");

      modal.dispatchEvent(new KeyboardEvent("keydown", { key: "/", bubbles: true, cancelable: true }));
      await flushAll();
      const railSearch = modal.querySelector<HTMLInputElement>('[data-testid="settings-rail-search"]')!;
      expect(document.activeElement).toBe(railSearch);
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
        expect(chip.className).toContain("min-h-[44px]");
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

  it("renders CommandPalette with valid ARIA combobox/listbox semantics, executor icons, activity bars, green match highlights, and no verbose footer", async () => {
    const nodes: NodeInfo[] = [
      { nodeId: "node-mac", name: "Рабочий Мак", role: "local", state: "online", capabilities: [] },
    ];
    const result = buildSearchPaletteResults({
      query: "во в",
      nodeFilter: "all",
      nodes,
      sessionsByNode: {
        "node-mac": [
          {
            id: "sess-run",
            nodeId: "node-mac",
            title: "Доставка уточнений во время длинного хода",
            harness: "codex",
            status: "running",
            runningSubagentCount: 3,
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            firstProjectName: "zavod",
            projectCount: 2,
            createdAt: "2026-01-01T00:00:00Z",
            updatedAt: "2026-01-02T00:00:00Z",
          },
        ],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      activeSession: {
        nodeId: "node-mac",
        sessionId: "sess-run",
        rootStreamId: "root",
        rootTurns: projectStreamTurns(
          [
            {
              seq: 1,
              sessionId: "sess-run",
              streamId: "root",
              createdAt: "2026-01-01T00:00:00Z",
              payload: { kind: "message", role: "user", text: "Проверь" },
            },
            {
              seq: 2,
              sessionId: "sess-run",
              streamId: "root",
              createdAt: "2026-01-01T00:00:01Z",
              payload: {
                kind: "message",
                role: "assistant",
                text: "Во всех прогонах текст сохранился.",
              },
            },
          ],
          "root",
        ),
        projects: [],
        diffFiles: [],
      },
    });

    const onJumpToPhrase = vi.fn();
    const mounted = mount(CommandPalette, {
      target: host,
      props: {
        open: true,
        query: "во в",
        selectedIndex: 0,
        result,
        onQueryChange: vi.fn(),
        onSelectedIndexChange: vi.fn(),
        onClearNodeFilter: vi.fn(),
        onSelectItem: vi.fn(),
        onJumpToPhrase,
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const palette = document.querySelector<HTMLElement>('[data-testid="command-palette"]')!;
      const input = palette.querySelector<HTMLInputElement>('[data-testid="command-palette-input"]')!;
      const listbox = palette.querySelector<HTMLElement>('[data-testid="command-palette-list"]')!;
      expect(input.getAttribute("role")).toBe("combobox");
      expect(input.getAttribute("aria-controls")).toBe(listbox.id);
      const activeDesc = input.getAttribute("aria-activedescendant");
      expect(activeDesc).toBeTruthy();
      expect(document.getElementById(activeDesc!)?.getAttribute("role")).toBe("option");

      // No nested interactive <button> inside any role="option".
      const options = Array.from(palette.querySelectorAll<HTMLElement>('[role="option"]'));
      expect(options.length).toBeGreaterThanOrEqual(2);
      for (const opt of options) {
        expect(opt.querySelector("button")).toBeNull();
      }

      // Executor icon, activity ticks, green highlight marks, and К фразе button outside option.
      expect(palette.querySelector('[data-executor-icon="codex"]')).not.toBeNull();
      expect(palette.querySelector('[data-testid="palette-activity-bars"]')).not.toBeNull();
      expect(palette.querySelectorAll("mark").length).toBeGreaterThanOrEqual(2);
      expect(palette.querySelector('[data-testid="command-palette-scope"]')).toBeNull();

      const phraseBtn = palette.querySelector<HTMLButtonElement>('[data-testid="command-palette-phrase-btn"]')!;
      expect(phraseBtn).not.toBeNull();
      expect(phraseBtn.closest('[role="option"]')).toBeNull();
      phraseBtn.click();
      expect(onJumpToPhrase).toHaveBeenCalledTimes(1);
    } finally {
      await unmount(mounted);
    }
  });

  it("keeps selected scope node active across node-scoped pages without snapping back", async () => {
    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    const localNode: NodeInfo = {
      nodeId: "node-local",
      name: "Mac Studio",
      role: "local",
      state: "online",
      capabilities: [],
    };
    const remoteNode: NodeInfo = {
      nodeId: "node-remote",
      name: "agent-dev",
      role: "node",
      state: "online",
      capabilities: [],
    };

    const mounted = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "delivery",
        activeNode: localNode,
        nodes: [localNode, remoteNode],
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const modal = document.querySelector<HTMLElement>('[data-testid="settings-modal"]')!;
      expect(modal).not.toBeNull();

      // Open Агенты and switch scope chip to the second (non-default) node.
      modal
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-agents"]')!
        .click();
      await flushAll();

      const remoteBtn = modal.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-scope-node-remote"]',
      )!;
      expect(remoteBtn).not.toBeNull();
      remoteBtn.click();
      await flushAll();

      expect(remoteBtn.getAttribute("aria-pressed")).toBe("true");
      expect(
        modal
          .querySelector('[data-testid="settings-section-tab-agents"]')
          ?.getAttribute("aria-current"),
      ).toBe("page");
      const title = modal.querySelector<HTMLElement>("[data-dialog-title]")!;
      expect(title.textContent).toContain("agent-dev");
      expect(title.textContent).not.toContain("Ввод");

      // Navigating to Интеграции preserves the selected scope node.
      modal
        .querySelector<HTMLButtonElement>('[data-testid="settings-section-tab-integrations"]')!
        .click();
      await flushAll();
      expect(title.textContent).toContain("agent-dev");
      expect(
        modal
          .querySelector('[data-testid="settings-node-scope-node-remote"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("true");

      // Switch to the first node and verify it stays active.
      const localBtn = modal.querySelector<HTMLButtonElement>(
        '[data-testid="settings-node-scope-node-local"]',
      )!;
      localBtn.click();
      await flushAll();
      expect(localBtn.getAttribute("aria-pressed")).toBe("true");
      expect(title.textContent).toContain("Mac Studio");
    } finally {
      await unmount(mounted);
      prefs.destroy();
    }
  });

  it("keeps CommandPalette keyboard navigation from snapping back to a stationary pointer on scroll", async () => {
    const geometry = installReadingGeometryMock();
    const stores = createTestStores();
    const nodeA: NodeInfo = {
      nodeId: "node-a",
      name: "Mac",
      role: "local",
      state: "online",
      capabilities: [],
    };
    stores.shell.localNodeId = "node-a";
    stores.shell.nodes = { "node-a": nodeA };
    stores.shell.sessionsByNode = {
      "node-a": [
        {
          id: "sess-1",
          nodeId: "node-a",
          title: "First Session",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:05:00Z",
        },
        {
          id: "sess-2",
          nodeId: "node-a",
          title: "Second Session",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:04:00Z",
        },
        {
          id: "sess-3",
          nodeId: "node-a",
          title: "Third Session",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:03:00Z",
        },
        {
          id: "sess-4",
          nodeId: "node-a",
          title: "Fourth Session",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:02:00Z",
        },
        {
          id: "sess-5",
          nodeId: "node-a",
          title: "Fifth Session",
          harness: "codex",
          status: "idle",
          queuePaused: false,
          hasUncertain: false,
          pendingDialogsCount: 0,
          queuedCount: 0,
          createdAt: "2026-04-10T10:00:00Z",
          updatedAt: "2026-04-10T10:01:00Z",
        },
      ],
    };
    vi.spyOn(stores.ws, "send").mockReturnValue(true);

    const scrolledIndices: string[] = [];
    const origScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function (this: HTMLElement) {
      if (this.dataset?.paletteIndex !== undefined) {
        scrolledIndices.push(this.dataset.paletteIndex);
      }
    };

    const component = mount(App, {
      target: host,
      props: { stores, autoStart: false },
    });

    try {
      await flushAll();
      await settleFrames();

      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "k", metaKey: true, cancelable: true }),
      );
      await flushAll();

      const palette = document.querySelector<HTMLElement>('[data-testid="command-palette"]')!;
      const input = palette.querySelector<HTMLInputElement>('[data-testid="command-palette-input"]')!;
      const listbox = palette.querySelector<HTMLElement>('[data-testid="command-palette-list"]')!;
      const options = Array.from(palette.querySelectorAll<HTMLButtonElement>('[role="option"]'));
      expect(options.length).toBeGreaterThanOrEqual(5);
      expect(listbox.classList.contains("isKeyboardNav")).toBe(true);
      expect(options[0]?.getAttribute("aria-selected")).toBe("true");

      // Arrow down past several rows while the browser fires mouseenter and synthetic
      // stationary pointermove events on rows sliding under the motionless cursor.
      for (const expectedIdx of [1, 2, 3, 4]) {
        input.dispatchEvent(
          new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }),
        );
        await flushAll();
        options[1]!.dispatchEvent(
          new MouseEvent("mouseenter", { bubbles: false, clientX: 300, clientY: 260 }),
        );
        options[1]!.dispatchEvent(
          new MouseEvent("pointermove", { bubbles: true, clientX: 300, clientY: 260 }),
        );
        await flushAll();
        expect(options[expectedIdx]?.getAttribute("aria-selected")).toBe("true");
        if (expectedIdx !== 1) {
          expect(options[1]?.getAttribute("aria-selected")).toBe("false");
        }
      }
      expect(scrolledIndices).toContain("4");
      expect(listbox.classList.contains("isKeyboardNav")).toBe(true);

      // Touch pointermove must not exit keyboard mode or steal selection.
      const touchMove = new MouseEvent("pointermove", {
        bubbles: true,
        clientX: 315,
        clientY: 280,
      });
      Object.defineProperty(touchMove, "pointerType", { value: "touch" });
      options[2]!.dispatchEvent(touchMove);
      await flushAll();
      expect(options[4]?.getAttribute("aria-selected")).toBe("true");
      expect(listbox.classList.contains("isKeyboardNav")).toBe(true);

      // Real mouse movement (changed coordinates) switches to pointer mode and selects
      // the hovered option without triggering scrollIntoView.
      const scrollCountBeforeHover = scrolledIndices.length;
      options[2]!.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 308, clientY: 264 }),
      );
      await flushAll();
      expect(options[2]?.getAttribute("aria-selected")).toBe("true");
      expect(listbox.classList.contains("isKeyboardNav")).toBe(false);
      expect(scrolledIndices.length).toBe(scrollCountBeforeHover);

      // Resuming keyboard navigation re-enables scrollIntoView and ignores stationary pointermove
      // at the last pointer position.
      input.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(options[3]?.getAttribute("aria-selected")).toBe("true");
      expect(listbox.classList.contains("isKeyboardNav")).toBe(true);
      expect(scrolledIndices.at(-1)).toBe("3");

      options[2]!.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 308, clientY: 264 }),
      );
      await flushAll();
      expect(options[3]?.getAttribute("aria-selected")).toBe("true");
      expect(listbox.classList.contains("isKeyboardNav")).toBe(true);

      // Clicking a row directly while still in keyboard mode must still activate it.
      options[1]!.click();
      await flushAll();
      expect(document.querySelector('[data-testid="command-palette"]')).toBeNull();
      expect(stores.session.activeSessionId).toBe("sess-2");
    } finally {
      HTMLElement.prototype.scrollIntoView = origScrollIntoView;
      await unmount(component);
      stores.destroy();
      geometry.restore();
    }
  });
});
