import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type {
  FileContent,
  NodeInfo,
  ProjectRef,
  Schemas,
  WorkspaceDiff,
  WorkspaceView,
} from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import type { AppStores } from "../../../stores/app.svelte.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import {
  createTestStores,
  flushAll,
  makeSession,
} from "../../__tests__/shellFixtures.js";

function makeNode(nodeId: string, name: string): NodeInfo {
  return { nodeId, name, role: "local", state: "online", capabilities: [] };
}

function makeProject(name: string, canonicalPath: string): ProjectRef {
  return { name, canonicalPath, kind: "repo", addedAt: "2026-01-01T00:00:00Z" };
}

function makeDiffFile(path: string, patch: string): Schemas["DiffFile"] {
  return {
    projectName: "repo-a",
    path,
    status: "modified",
    staged: false,
    additions: 1,
    deletions: 0,
    binary: false,
    truncated: false,
    patch,
  };
}

function openSession(
  stores: AppStores,
  nodeId: string,
  sessionId: string,
  projects: ProjectRef[] = [],
): string {
  const subId = stores.session.open(nodeId, sessionId);
  stores.session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId,
    nodeEpoch: "epoch-1",
    seq: 1,
    state: {
      session: makeSession({ id: sessionId, title: `Task ${sessionId}` }),
      streams: [],
      events: [],
      queue: [],
      dialogs: [],
      projects,
      sandboxRestartRequired: false,
    },
  });
  return subId;
}

describe("Adaptive inspector regressions (1204<->1203, phone, close/reopen, nested modal)", () => {
  let mounted: ReturnType<typeof mount> | null = null;
  let stores: AppStores | null = null;

  beforeEach(() => {
    window.location.hash = "";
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

  afterEach(async () => {
    if (mounted) {
      await unmount(mounted);
      mounted = null;
    }
    stores?.destroy();
    stores = null;
    document.body.innerHTML = "";
    window.location.hash = "";
    vi.restoreAllMocks();
  });

  async function mountShell(
    apiOverrides: Partial<ZavodApi> = {},
    viewportWidth = 1204,
  ): Promise<{ stores: AppStores; layout: LayoutStore }> {
    const appStores = createTestStores({
      inspectWorkspace: async (_nodeId, sessionId) => ({
        sessionDir: `/tmp/${sessionId}`,
        projects: [],
        sandboxRestartRequired: false,
      }),
      getLocalDiff: async (): Promise<WorkspaceDiff> => ({
        files: [],
        truncated: false,
      }),
      ...apiOverrides,
    });
    appStores.shell.localNodeId = "node-A";
    appStores.shell.nodes = {
      "node-A": makeNode("node-A", "Mac"),
      "node-B": makeNode("node-B", "VM"),
    };
    vi.spyOn(appStores.ws, "send").mockReturnValue(true);

    const layout = new LayoutStore({ viewportWidth, storage: null });
    layout.openRight();

    const target = document.createElement("div");
    document.body.appendChild(target);
    mounted = mount(App, {
      target,
      props: { stores: appStores, layout, autoStart: false },
    });
    stores = appStores;
    await flushAll();
    return { stores: appStores, layout };
  }

  it("preserves pending attach protection and late rejection across 1204<->1203, phone, and Details close/reopen using shared ProjectPickerPopover", async () => {
    let rejectAttach!: (error: Error) => void;
    const attachProject = vi.fn<ZavodApi["attachProject"]>().mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectAttach = reject;
        }),
    );
    const project = makeProject("existing", "/repo/existing");
    const { stores: app, layout } = await mountShell(
      {
        attachProject,
        listKnownProjects: async () => ({ paths: ["/repo/existing", "/repo/new-proj"] }),
        inspectWorkspace: async (_nodeId, sessionId) => ({
          sessionDir: `/tmp/${sessionId}`,
          projects: [
            {
              project,
              dirty: false,
              stagedCount: 0,
              unstagedCount: 0,
              untrackedCount: 0,
            },
          ],
          sandboxRestartRequired: false,
        }),
      },
      1204,
    );

    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    const openPicker = async () => {
      if (!document.body.querySelector('[data-testid="workspace-projects-menu"]')) {
        document
          .querySelector<HTMLButtonElement>('[data-testid="workspace-attach-toggle"]')!
          .click();
        await flushAll();
      }
      return document.body.querySelector<HTMLElement>('[data-testid="workspace-projects-menu"]')!;
    };
    // Open shared picker at 1204 (pinned) and click /repo/new-proj -> starts pending attach.
    const menuPinned = await openPicker();
    const newProjBtn = menuPinned.querySelector<HTMLButtonElement>(
      'button[data-project-path="/repo/new-proj"]',
    )!;
    expect(newProjBtn).not.toBeNull();
    newProjBtn.click();
    await flushAll();
    expect(attachProject).toHaveBeenCalledTimes(1);
    expect(attachProject).toHaveBeenCalledWith("node-A", "sess-A", "/repo/new-proj");
    expect(app.inspector.getPendingProjectPaths("node-A", "sess-A")).toEqual(["/repo/new-proj"]);
    expect(newProjBtn.disabled).toBe(true);

    // Duplicate click on pending path across 1204 -> 1203 -> 390 -> 1204 does not re-send attach.
    layout.setViewportWidth(1203);
    await flushAll();
    layout.openRight();
    await flushAll();
    layout.setViewportWidth(390);
    await flushAll();
    expect(document.querySelector('[data-testid="details-sheet"]')).not.toBeNull();
    layout.setViewportWidth(1204);
    await flushAll();
    const reopenedMenu = await openPicker();
    const pendingBtn = reopenedMenu.querySelector<HTMLButtonElement>(
      'button[data-project-path="/repo/new-proj"]',
    )!;
    expect(pendingBtn.disabled).toBe(true);
    pendingBtn.click();
    await flushAll();
    expect(attachProject).toHaveBeenCalledTimes(1);

    // Close Details, then let attach reject late.
    layout.closeRight();
    await flushAll();
    rejectAttach(new Error("Project path is not readable"));
    await flushAll();

    // Reopen Details at 1204 and switch to 1203: late error is surfaced cleanly.
    layout.openRight();
    await flushAll();
    expect(document.body.textContent).toContain("Project path is not readable");
    expect(app.inspector.getPendingProjectPaths("node-A", "sess-A")).toEqual([]);

    layout.setViewportWidth(1203);
    await flushAll();
    layout.openRight();
    await flushAll();
    expect(document.body.textContent).toContain("Project path is not readable");
  });

  it("isolates workspace picker pending state and late rejection across session and node switches", async () => {
    let rejectNodeA!: (error: Error) => void;
    const attachProject = vi.fn<ZavodApi["attachProject"]>().mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectNodeA = reject;
        }),
    );

    const { stores: app } = await mountShell(
      {
        attachProject,
        listKnownProjects: async () => ({ paths: ["/repo/only-node-a"] }),
      },
      1204,
    );
    openSession(app, "node-A", "shared-id");
    await flushAll();

    const openPicker = async () => {
      document
        .querySelector<HTMLButtonElement>('[data-testid="workspace-attach-toggle"]')!
        .click();
      await flushAll();
      return document.body.querySelector<HTMLElement>('[data-testid="workspace-projects-menu"]')!;
    };

    const menuA = await openPicker();
    menuA
      .querySelector<HTMLButtonElement>('button[data-project-path="/repo/only-node-a"]')!
      .click();
    await flushAll();
    expect(app.inspector.getPendingProjectPaths("node-A", "shared-id")).toEqual([
      "/repo/only-node-a",
    ]);

    // Switch to same sessionId on node-B: completely isolated pending state.
    openSession(app, "node-B", "shared-id");
    await flushAll();
    expect(app.inspector.getPendingProjectPaths("node-B", "shared-id")).toEqual([]);

    // Return to node-A/shared-id while still pending: duplicate click is ignored.
    openSession(app, "node-A", "shared-id");
    await flushAll();
    const menuAReturn = await openPicker();
    const btnAReturn = menuAReturn.querySelector<HTMLButtonElement>(
      'button[data-project-path="/repo/only-node-a"]',
    )!;
    expect(btnAReturn.disabled).toBe(true);
    btnAReturn.click();
    await flushAll();
    expect(attachProject).toHaveBeenCalledTimes(1);

    // Leave to node-A/sess-B before rejection arrives: sess-B stays clean.
    openSession(app, "node-A", "sess-B");
    await flushAll();
    rejectNodeA(new Error("Denied on node-A"));
    await flushAll();
    expect(document.body.textContent).not.toContain("Denied on node-A");

    // Return to node-A/shared-id: late rejection is shown on its owning session.
    openSession(app, "node-A", "shared-id");
    await flushAll();
    expect(document.body.textContent).toContain("Denied on node-A");
  });

  it("keeps FileViewerModal open across 1204<->1203 and phone, handles nested overlay Escape, and restores focus cleanly", async () => {
    const project = makeProject("repo-a", "/repo/a");
    const diffFile = makeDiffFile("src/main.ts", "@@ -1 +1,2 @@\n-old\n+new\n+line");
    const fileContent: FileContent = {
      path: "/repo/a/src/main.ts",
      content: "export const value = 42;\n",
      sizeBytes: 25,
      truncated: false,
      binary: false,
    };

    let resolveLateRead!: (file: FileContent) => void;
    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockResolvedValueOnce(fileContent)
      .mockResolvedValueOnce(fileContent)
      .mockResolvedValueOnce(fileContent)
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveLateRead = resolve;
          }),
      );

    const { stores: app, layout } = await mountShell(
      {
        getLocalDiff: async () => ({ files: [diffFile], truncated: false }),
        readSessionFile,
      },
      1204,
    );

    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    const openChangesBtn = document.querySelector<HTMLButtonElement>(
      '[data-testid="workspace-open-changes-btn"]',
    );
    expect(openChangesBtn).not.toBeNull();
    openChangesBtn!.click();
    await flushAll();

    const getFileBtn = () =>
      document.querySelector<HTMLButtonElement>(
        'button[aria-label="Открыть файл src/main.ts"]',
      );
    const getViewer = () =>
      document.querySelector<HTMLElement>('[data-testid="file-viewer-modal"]');

    // Open file viewer in pinned mode (1204).
    expect(getFileBtn()).not.toBeNull();
    getFileBtn()!.click();
    await flushAll();
    expect(getViewer()).not.toBeNull();
    expect(getViewer()?.textContent).toContain("export const value = 42;");

    // Resize 1204 -> 1203 -> 390: FileViewerModal stays open.
    layout.setViewportWidth(1203);
    await flushAll();
    expect(getViewer()).not.toBeNull();

    layout.setViewportWidth(390);
    await flushAll();
    expect(getViewer()).not.toBeNull();

    // Close viewer at 390 while Details overlay is closed -> focus returns to Details toggle.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Close file viewer"]')!
      .click();
    await flushAll();
    expect(getViewer()).toBeNull();
    expect(document.activeElement).toBe(
      document.querySelector('[data-testid="details-toggle-btn"]'),
    );

    // Open Details sheet at 390, then open file viewer nested on top of sheet.
    layout.openRight();
    await flushAll();
    expect(document.querySelector('[data-testid="details-sheet"]')).not.toBeNull();
    getFileBtn()!.click();
    await flushAll();
    expect(getViewer()).not.toBeNull();

    // Resize 390 -> 1203 (sheet -> side overlay): both drawer and viewer stay open.
    layout.setViewportWidth(1203);
    await flushAll();
    expect(document.querySelector('[data-testid="right-drawer"]')).not.toBeNull();
    expect(getViewer()).not.toBeNull();

    // Escape closes ONLY FileViewerModal; right-drawer stays open and focus returns to file button.
    document.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
    );
    await flushAll();
    expect(getViewer()).toBeNull();
    expect(layout.rightOpen).toBe(true);
    expect(document.querySelector('[data-testid="right-drawer"]')).not.toBeNull();
    expect(document.activeElement).toBe(getFileBtn());

    // Open viewer from overlay drawer at 1203, resize 1203 -> 1204 (pinned open), close viewer ->
    // focus returns to the matching file button inside pinned Details.
    getFileBtn()!.click();
    await flushAll();
    expect(getViewer()).not.toBeNull();

    layout.setViewportWidth(1204);
    await flushAll();
    expect(getViewer()).not.toBeNull();
    expect(document.querySelector('[data-testid="floating-details"]')).not.toBeNull();

    document
      .querySelector<HTMLButtonElement>('button[aria-label="Close file viewer"]')!
      .click();
    await flushAll();
    expect(getViewer()).toBeNull();
    expect(document.activeElement).toBe(getFileBtn());

    // Open viewer with pending read, then switch session -> closes viewer and drops late response.
    getFileBtn()!.click();
    await flushAll();
    expect(getViewer()).not.toBeNull();

    openSession(app, "node-B", "shared-id");
    await flushAll();
    expect(getViewer()).toBeNull();

    resolveLateRead(fileContent);
    await flushAll();
    expect(getViewer()).toBeNull();
    expect(app.inspector.viewer.file).toBeNull();
  });

  it("drops stale ChangesTab diff responses when workspaceRevision advances before resolution", async () => {
    const project = makeProject("repo-a", "/repo/a");
    let resolveStaleDiff!: (diff: WorkspaceDiff) => void;
    const staleDiff: WorkspaceDiff = {
      files: [makeDiffFile("src/stale.ts", "@@ -1 +1 @@\n+stale")],
      truncated: false,
    };
    const freshDiff: WorkspaceDiff = {
      files: [makeDiffFile("src/fresh.ts", "@@ -1 +1 @@\n+fresh")],
      truncated: false,
    };
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveStaleDiff = resolve;
          }),
      )
      .mockResolvedValueOnce(freshDiff);

    const { stores: app } = await mountShell({ getLocalDiff }, 1204);
    const subId = openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    const openChangesBtn = document.querySelector<HTMLButtonElement>(
      '[data-testid="workspace-open-changes-btn"]',
    )!;
    expect(openChangesBtn).not.toBeNull();
    openChangesBtn.click();
    await flushAll();
    expect(getLocalDiff).toHaveBeenCalledTimes(1);

    // Advance workspaceRevision while the rev-0 diff request is still pending.
    app.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-A",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-A",
          streamId: "stream-root",
          createdAt: "2026-01-01T00:01:00Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-1",
            name: "edit_file",
            category: "edit",
            status: "completed",
          },
        },
      ],
    });
    await flushAll();

    // Resolve stale rev-0 response before debounced rev-1 fetch runs: must be dropped.
    resolveStaleDiff(staleDiff);
    await flushAll();
    expect(document.body.textContent).not.toContain("src/stale.ts");

    // Manual refresh fetches rev-1 immediately and renders only the fresh diff.
    const refreshBtn = document.querySelector<HTMLButtonElement>(
      'button[aria-label="Обновить изменения"]',
    );
    expect(refreshBtn).not.toBeNull();
    refreshBtn!.click();
    await flushAll();
    expect(document.body.textContent).toContain("src/fresh.ts");
    expect(document.body.textContent).not.toContain("src/stale.ts");
  });

  it(
    "preserves page-2 diff depth, expansions, scroll position, and viewer focus return across 1204->1203, phone, close/reopen, refreshes both pages on deliberate tab return, and recovers focus with notice when viewed file disappears",
    { timeout: 15_000 },
    async () => {
    const project = makeProject("repo-a", "/repo/a");
    const page1Files = Array.from({ length: 50 }, (_, idx) =>
      makeDiffFile(`src/file-${idx + 1}.ts`, `@@ -1 +1 @@\n+line-${idx + 1}`),
    );
    const page2Files = [
      makeDiffFile("src/file-51.ts", "@@ -1 +1 @@\n+page2-expand-marker"),
      makeDiffFile("src/file-52.ts", "@@ -1 +1 @@\n+page2-viewer-target"),
      makeDiffFile("src/file-53.ts", "@@ -1 +1 @@\n+page2-neighbor"),
    ];
    const diskUpdatedPage2 = [
      makeDiffFile("src/file-51.ts", "@@ -1 +1 @@\n+page2-expand-marker"),
      makeDiffFile("src/file-52.ts", "@@ -1 +1 @@\n+page2-viewer-target"),
      makeDiffFile("src/file-53.ts", "@@ -1 +1 @@\n+external-disk-edit"),
    ];
    const afterDeletePage2 = [
      makeDiffFile("src/file-51.ts", "@@ -1 +1 @@\n+page2-expand-marker"),
      makeDiffFile("src/file-53.ts", "@@ -1 +1 @@\n+external-disk-edit"),
    ];
    const fileContent: FileContent = {
      path: "/repo/a/src/file-52.ts",
      content: "export const pageTwo = 52;\n",
      sizeBytes: 27,
      truncated: false,
      binary: false,
    };

    let phase: "initial" | "diskUpdated" | "afterDelete" = "initial";
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockImplementation(async (_nodeId, _sessionId, opts) => {
        if (!opts?.cursor) {
          const nextCursor =
            phase === "initial"
              ? "50"
              : phase === "diskUpdated"
                ? "50-disk"
                : "50-del";
          return { files: page1Files, nextCursor, truncated: false };
        }
        if (phase === "diskUpdated") {
          return { files: diskUpdatedPage2, truncated: false };
        }
        if (phase === "afterDelete") {
          return { files: afterDeletePage2, truncated: false };
        }
        return { files: page2Files, truncated: false };
      });
    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockResolvedValue(fileContent);

    const { stores: app, layout } = await mountShell(
      { getLocalDiff, readSessionFile },
      1204,
    );
    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    const openChanges = () => {
      const btn = document.querySelector<HTMLButtonElement>(
        '[data-testid="workspace-open-changes-btn"]',
      );
      expect(btn).not.toBeNull();
      btn!.click();
    };
    const closeChanges = () => {
      const btn = document.querySelector<HTMLButtonElement>(
        '[data-testid="changes-back-btn"]',
      );
      expect(btn).not.toBeNull();
      btn!.click();
    };

    openChanges();
    await flushAll();
    expect(getLocalDiff).toHaveBeenCalledTimes(1);

    // Load page 2 (files 51..53).
    document
      .querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!
      .click();
    await flushAll();
    expect(getLocalDiff).toHaveBeenCalledTimes(2);
    expect(document.body.textContent).toContain("src/file-52.ts");

    // Expand file-51 on page 2 and scroll down.
    const file51Btn = document.querySelector<HTMLButtonElement>(
      'button[aria-label="Открыть файл src/file-51.ts"]',
    )!;
    file51Btn
      .closest("div")!
      .querySelector<HTMLButtonElement>('button[data-testid="changes-card-toggle-btn"]')!
      .click();
    await flushAll();
    expect(document.body.textContent).toContain("+page2-expand-marker");

    const scrollList = document.querySelector<HTMLDivElement>(
      '[data-testid="changes-scroll-list"]',
    )!;
    scrollList.scrollTop = 860;
    scrollList.dispatchEvent(new Event("scroll"));
    await flushAll();

    // Open FileViewerModal on page-2 file-52.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Открыть файл src/file-52.ts"]')!
      .click();
    await flushAll();
    expect(document.querySelector('[data-testid="file-viewer-modal"]')).not.toBeNull();

    // Cross 1204 -> 1203 -> open overlay -> phone 390 -> close/reopen -> 1204 pinned:
    // page-2 depth, expansion, and scrollTop are preserved across remounts.
    layout.setViewportWidth(1203);
    await flushAll();
    layout.openRight();
    await flushAll();
    layout.setViewportWidth(390);
    await flushAll();
    layout.closeRight();
    await flushAll();
    layout.openRight();
    await flushAll();
    layout.setViewportWidth(1204);
    await flushAll();

    expect(document.body.textContent).toContain("src/file-52.ts");
    expect(document.body.textContent).toContain("+page2-expand-marker");
    expect(
      document.querySelector<HTMLDivElement>('[data-testid="changes-scroll-list"]')
        ?.scrollTop,
    ).toBe(860);

    // Close FileViewerModal -> focus returns to exact surviving page-2 file button.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Close file viewer"]')!
      .click();
    await flushAll();
    expect(document.activeElement).toBe(
      document.querySelector('button[aria-label="Открыть файл src/file-52.ts"]'),
    );

    // Deliberate overlay return (Work -> Changes) refreshes both pages from disk without WS events.
    phase = "diskUpdated";
    const callsBeforeTabReturn = getLocalDiff.mock.calls.length;
    closeChanges();
    await flushAll();
    openChanges();
    await flushAll();
    expect(getLocalDiff.mock.calls.length).toBe(callsBeforeTabReturn + 2);
    expect(document.body.textContent).toContain("src/file-52.ts");
    expect(document.body.textContent).toContain("+page2-expand-marker");

    // Open file-52, then delete it via a diff refresh while viewer is open ->
    // closing FileViewerModal recovers focus to panel parent control with explicit loss notice.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Открыть файл src/file-52.ts"]')!
      .click();
    await flushAll();
    phase = "afterDelete";
    document
      .querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!
      .click();
    await flushAll();
    const changesList = document.querySelector<HTMLElement>(
      '[data-testid="changes-scroll-list"]',
    )!;
    expect(
      changesList.querySelector('button[aria-label="Открыть файл src/file-52.ts"]'),
    ).toBeNull();
    expect(changesList.textContent).not.toContain("src/file-52.ts");
    expect(document.querySelector('[data-testid="file-viewer-modal"]')).not.toBeNull();

    document
      .querySelector<HTMLButtonElement>('button[aria-label="Close file viewer"]')!
      .click();
    await flushAll();
    expect(document.activeElement).toBe(
      document.querySelector('[data-testid="changes-refresh-btn"]'),
    );
    const lossNotice = document.querySelector<HTMLElement>(
      '[data-testid="changes-focus-loss-notice"]',
    );
    expect(lossNotice).not.toBeNull();
    expect(lossNotice?.textContent).toContain("src/file-52.ts");
  });

  it(
    "preserves expanded page-2 patch scrollTop and scrollLeft across 1204->390 remount and Details reopen, isolates by session, and resets on collapse",
    { timeout: 15_000 },
    async () => {
    const project = makeProject("repo-a", "/repo/a");
    const longWidePatch = [
      "@@ -1,2 +1,120 @@",
      ...Array.from(
        { length: 120 },
        (_, idx) => `+const line_${idx + 1} = "${"x".repeat(160)}";`,
      ),
    ].join("\n");
    const page1Files = Array.from({ length: 50 }, (_, idx) =>
      makeDiffFile(`src/file-${idx + 1}.ts`, `@@ -1 +1 @@\n+line-${idx + 1}`),
    );
    const page2Files = [
      makeDiffFile("src/wide-page2.ts", longWidePatch),
      makeDiffFile("src/other-page2.ts", "@@ -1 +1 @@\n+other"),
    ];

    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockImplementation(async (_nodeId, sessionId, opts) => {
        if (sessionId === "sess-B") {
          return {
            files: [makeDiffFile("src/wide-page2.ts", longWidePatch)],
            truncated: false,
          };
        }
        if (!opts?.cursor) {
          return { files: page1Files, nextCursor: "50", truncated: false };
        }
        return { files: page2Files, truncated: false };
      });

    const { stores: app, layout } = await mountShell({ getLocalDiff }, 1204);
    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    const clickChangesTab = () => {
      const btn = document.querySelector<HTMLButtonElement>(
        '[data-testid="workspace-open-changes-btn"]',
      );
      expect(btn).not.toBeNull();
      btn!.click();
    };
    const getToggleBtn = (path: string) =>
      document
        .querySelector<HTMLButtonElement>(`button[aria-label="Открыть файл ${path}"]`)!
        .closest("div")!
        .querySelector<HTMLButtonElement>('button[data-testid="changes-card-toggle-btn"]')!;
    const getPatchPre = () =>
      document.querySelector<HTMLPreElement>('[data-testid="changes-patch-pre"]');

    clickChangesTab();
    await flushAll();

    // Load page 2, expand the long and wide patch, and scroll both list and patch pre.
    document
      .querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!
      .click();
    await flushAll();

    getToggleBtn("src/wide-page2.ts").click();
    await flushAll();

    const listBefore = document.querySelector<HTMLDivElement>(
      '[data-testid="changes-scroll-list"]',
    )!;
    listBefore.scrollTop = 720;
    listBefore.dispatchEvent(new Event("scroll"));

    const preBefore = getPatchPre()!;
    expect(preBefore).not.toBeNull();
    preBefore.scrollTop = 1100;
    preBefore.scrollLeft = 210;
    preBefore.dispatchEvent(new Event("scroll"));
    await flushAll();

    // Resize 1204 -> 390 (closes pinned Details and unmounts ChangesTab) and reopen Details sheet.
    layout.setViewportWidth(390);
    await flushAll();
    // A late zero-scroll event on the detached pre must not overwrite saved offsets.
    preBefore.scrollTop = 0;
    preBefore.scrollLeft = 0;
    preBefore.dispatchEvent(new Event("scroll"));

    layout.openRight();
    await flushAll();

    expect(
      document.querySelector<HTMLDivElement>('[data-testid="changes-scroll-list"]')
        ?.scrollTop,
    ).toBe(720);
    const prePhone = getPatchPre()!;
    expect(prePhone).not.toBeNull();
    expect(prePhone.scrollTop).toBe(1100);
    expect(prePhone.scrollLeft).toBe(210);

    // Returning to 1204 pinned preserves both axes as well.
    layout.setViewportWidth(1204);
    await flushAll();
    const prePinned = getPatchPre()!;
    expect(prePinned.scrollTop).toBe(1100);
    expect(prePinned.scrollLeft).toBe(210);

    // Switching to another session with the same file path starts isolated at [0, 0],
    // and returning to sess-A restores [1100, 210] once page 2 is loaded.
    openSession(app, "node-A", "sess-B", [project]);
    await flushAll();
    getToggleBtn("src/wide-page2.ts").click();
    await flushAll();
    const preSessionB = getPatchPre()!;
    expect(preSessionB.scrollTop).toBe(0);
    expect(preSessionB.scrollLeft).toBe(0);

    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();
    document
      .querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!
      .click();
    await flushAll();
    const preReturned = getPatchPre()!;
    expect(preReturned.scrollTop).toBe(1100);
    expect(preReturned.scrollLeft).toBe(210);

    // Collapsing and re-expanding discards stored scroll offsets and starts at [0, 0].
    getToggleBtn("src/wide-page2.ts").click();
    await flushAll();
    expect(getPatchPre()).toBeNull();
    getToggleBtn("src/wide-page2.ts").click();
    await flushAll();
    const preReexpanded = getPatchPre()!;
    expect(preReexpanded.scrollTop).toBe(0);
    expect(preReexpanded.scrollLeft).toBe(0);
  });

  it("preserves WorkspaceTab scrollTop across remounts, loading scrolls, and session returns without leaking across nodes", async () => {
    const projects = Array.from({ length: 16 }, (_, idx) =>
      makeProject(`repo-${idx + 1}`, `/repo/project-${idx + 1}`),
    );
    const makeWorkspaceView = (sessionId: string): WorkspaceView => ({
      sessionDir: `/tmp/${sessionId}`,
      projects: projects.map((project) => ({
        project,
        dirty: false,
        stagedCount: 0,
        unstagedCount: 0,
        untrackedCount: 0,
      })),
      sandboxRestartRequired: false,
    });

    const pendingResolvers: Array<() => void> = [];
    const inspectWorkspace = vi
      .fn<ZavodApi["inspectWorkspace"]>()
      .mockImplementation(
        (_nodeId, sessionId) =>
          new Promise<WorkspaceView>((resolve) => {
            pendingResolvers.push(() => resolve(makeWorkspaceView(sessionId)));
          }),
      );
    const resolveAllPending = async () => {
      while (pendingResolvers.length > 0) {
        pendingResolvers.shift()!();
      }
      await flushAll();
    };

    const { stores: app, layout } = await mountShell({ inspectWorkspace }, 1204);
    openSession(app, "node-A", "shared-id", projects);
    await flushAll();
    await resolveAllPending();

    const getList = () =>
      document.querySelector<HTMLDivElement>('[data-testid="workspace-scroll-list"]')!;

    const pinnedList = getList();
    pinnedList.scrollTop = 540;
    pinnedList.dispatchEvent(new Event("scroll"));
    await flushAll();

    // Unmount at 1203 and fire late detached zero-scroll -> must not erase saved scrollTop.
    layout.setViewportWidth(1203);
    await flushAll();
    pinnedList.scrollTop = 0;
    pinnedList.dispatchEvent(new Event("scroll"));

    // Reopen at 1203: restores 540, and user scroll during async load (220) survives resolution.
    layout.openRight();
    await flushAll();
    expect(getList().scrollTop).toBe(540);
    getList().scrollTop = 220;
    getList().dispatchEvent(new Event("scroll"));
    await resolveAllPending();
    expect(getList().scrollTop).toBe(220);

    // Return to 1204 pinned -> keeps 220; same sessionId on node-B starts at 0; return to node-A restores 220.
    layout.setViewportWidth(1204);
    await flushAll();
    await resolveAllPending();
    expect(getList().scrollTop).toBe(220);

    openSession(app, "node-B", "shared-id", projects);
    await flushAll();
    await resolveAllPending();
    expect(getList().scrollTop).toBe(0);

    openSession(app, "node-A", "shared-id", projects);
    await flushAll();
    await resolveAllPending();
    expect(getList().scrollTop).toBe(220);
  });

  it("renders 3 inspector tabs without Changes tab, toggles inline attach input via +, opens wide Changes overlay from project row, and strips root prefix in FileViewerModal", async () => {
    const project = makeProject("zavod", "/private/var/tmp/work/zavod");
    const diffFile = {
      ...makeDiffFile("src/stores/composer.ts", "@@ -1 +1 @@\n-old\n+new"),
      projectName: "zavod",
    };
    const fileContent: FileContent = {
      path: "/private/var/tmp/work/zavod/src/stores/composer.ts",
      content: "export const draft = 1;\n",
      sizeBytes: 24,
      truncated: false,
      binary: false,
    };

    const { stores: app, layout } = await mountShell(
      {
        getLocalDiff: async () => ({ files: [diffFile], truncated: false }),
        readSessionFile: async () => fileContent,
      },
      1365,
    );
    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    // Wide desktop floats workspace cards directly on canvas (no 3-tab strip).
    expect(document.querySelector('[data-testid="floating-details"]')).not.toBeNull();
    expect(document.querySelectorAll('#zavod-details [role="tab"]')).toHaveLength(0);

    // Compact overlay drawer keeps exactly 3 Russian tabs: В работе, Агенты, Ресурсы (no Changes tab).
    layout.setViewportWidth(1180);
    await flushAll();
    layout.openRight();
    await flushAll();
    const tabs = Array.from(
      document.querySelectorAll<HTMLButtonElement>('#zavod-details [role="tab"]'),
    ).map((el) => el.textContent?.trim());
    expect(tabs).toEqual(["В работе", "Агенты", "Ресурсы"]);

    // Return to wide floating mode and verify + picker, Changes overlay, and FileViewerModal path stripping.
    layout.setViewportWidth(1365);
    await flushAll();

    // Project picker popover opens via + toggle button.
    expect(document.body.querySelector('[data-testid="workspace-projects-menu"]')).toBeNull();
    document
      .querySelector<HTMLButtonElement>('[data-testid="workspace-attach-toggle"]')!
      .click();
    await flushAll();
    const pickerMenu = document.body.querySelector<HTMLElement>(
      '[data-testid="workspace-projects-menu"]',
    )!;
    expect(pickerMenu).not.toBeNull();
    pickerMenu.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();

    // Clicking the git project row opens the wide Changes overlay.
    document
      .querySelector<HTMLButtonElement>('[data-testid="workspace-open-changes-btn"]')!
      .click();
    await flushAll();
    expect(document.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();

    // Opening a file strips the system root prefix and displays the clean relative path.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Открыть файл src/stores/composer.ts"]')!
      .click();
    await flushAll();
    const modal = document.querySelector<HTMLElement>('[data-testid="file-viewer-modal"]')!;
    expect(modal).not.toBeNull();
    const titleEl = modal.querySelector<HTMLElement>("[data-dialog-title]")!;
    expect(titleEl).not.toBeNull();
    expect(titleEl.textContent?.replace(/\s+/g, "")).toBe("src/stores/composer.ts");
    expect(titleEl.textContent).not.toContain("/private/var/tmp/work/zavod/");

    // Closing file viewer and clicking Changes back button returns to Work.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Close file viewer"]')!
      .click();
    await flushAll();
    document
      .querySelector<HTMLButtonElement>('[data-testid="changes-back-btn"]')!
      .click();
    await flushAll();
    expect(document.querySelector('[data-testid="changes-overlay"]')).toBeNull();
  });

  it("portals Changes overlay outside SidePanel drawer/sheet and closes only Changes on Escape", async () => {
    const project = makeProject("zavod", "/repo/zavod");
    const diffFile = {
      ...makeDiffFile("src/app.ts", "@@ -1 +1 @@\n-old\n+new"),
      projectName: "zavod",
    };
    const fileContent: FileContent = {
      path: "/repo/zavod/src/app.ts",
      content: "export const ok = true;\n",
      sizeBytes: 24,
      truncated: false,
      binary: false,
    };

    const { stores: app, layout } = await mountShell(
      {
        getLocalDiff: async () => ({ files: [diffFile], truncated: false }),
        readSessionFile: async () => fileContent,
      },
      1204,
    );
    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    // Switch to overlay drawer width (1040px) and open right drawer (pinned right stays remembered for 1204 return).
    layout.setViewportWidth(1040);
    await flushAll();
    layout.openRight();
    await flushAll();

    // Open Changes from overlay drawer (1040px): overlay must portal outside right-drawer and #zavod-details.
    const drawer = document.querySelector<HTMLElement>('[data-testid="right-drawer"]')!;
    expect(drawer).not.toBeNull();
    document
      .querySelector<HTMLButtonElement>('[data-testid="workspace-open-changes-btn"]')!
      .click();
    await flushAll();

    const overlay = document.querySelector<HTMLElement>('[data-testid="changes-overlay"]')!;
    expect(overlay).not.toBeNull();
    expect(overlay.classList.contains("zavod-changes-drawer")).toBe(true);
    expect(overlay.getAttribute("data-state")).toBe("open");
    expect(overlay.getAttribute("aria-modal")).toBe("true");
    expect(overlay.hasAttribute("inert")).toBe(false);
    const backdrop = document.querySelector<HTMLElement>('[data-testid="changes-overlay-backdrop"]')!;
    expect(backdrop).not.toBeNull();
    expect(backdrop.classList.contains("zavod-changes-scrim")).toBe(true);
    expect(drawer.contains(overlay)).toBe(false);
    expect(document.getElementById("zavod-details")?.contains(overlay)).toBe(false);

    // Open FileViewerModal on top of Changes, then resize 1040 -> 1204 (remounts RightInspector/Changes under open FileViewerModal):
    // Escape must still defer to FileViewerModal and leave Changes open underneath.
    document
      .querySelector<HTMLButtonElement>('button[aria-label="Открыть файл src/app.ts"]')!
      .click();
    await flushAll();
    expect(document.querySelector('[data-testid="file-viewer-modal"]')).not.toBeNull();

    layout.setViewportWidth(1204);
    await flushAll();
    expect(document.querySelector('[data-testid="file-viewer-modal"]')).not.toBeNull();
    expect(document.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();

    document.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
    );
    await flushAll();
    expect(document.querySelector('[data-testid="file-viewer-modal"]')).toBeNull();
    expect(document.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();

    // Switch back to overlay width (1040) and verify Escape closes ONLY Changes back to Work, leaving the right drawer open.
    layout.setViewportWidth(1040);
    await flushAll();
    layout.openRight();
    await flushAll();
    expect(document.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();

    document.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
    );
    await flushAll();
    expect(document.querySelector('[data-testid="changes-overlay"]')).toBeNull();
    expect(layout.rightOpen).toBe(true);
    expect(document.querySelector('[data-testid="right-drawer"]')).not.toBeNull();

    // Phone bottom sheet (390px): Changes also portals outside details-sheet.
    layout.setViewportWidth(390);
    await flushAll();
    layout.openRight();
    await flushAll();
    const sheet = document.querySelector<HTMLElement>('[data-testid="details-sheet"]')!;
    expect(sheet).not.toBeNull();
    document
      .querySelector<HTMLButtonElement>('[data-testid="workspace-open-changes-btn"]')!
      .click();
    await flushAll();
    const phoneOverlay = document.querySelector<HTMLElement>('[data-testid="changes-overlay"]')!;
    expect(phoneOverlay).not.toBeNull();
    expect(sheet.contains(phoneOverlay)).toBe(false);
  });

  it("marks closing Changes overlay inert without aria-modal and avoids stealing external focus on animationend", async () => {
    const project = makeProject("zavod", "/repo/zavod");
    const diffFile = {
      ...makeDiffFile("src/app.ts", "@@ -1 +1 @@\n-old\n+new"),
      projectName: "zavod",
    };
    const { stores: app } = await mountShell(
      {
        getLocalDiff: async () => ({ files: [diffFile], truncated: false }),
      },
      1204,
    );
    openSession(app, "node-A", "sess-A", [project]);
    await flushAll();

    // Simulate active enter/exit CSS animations so bits-ui PresenceLayer enters unmountSuspended.
    const realGetComputedStyle = window.getComputedStyle.bind(window);
    const computedStyleSpy = vi.spyOn(window, "getComputedStyle").mockImplementation((el, pseudo) => {
      const style = realGetComputedStyle(el, pseudo);
      if (el instanceof HTMLElement && el.getAttribute("data-testid") === "changes-overlay") {
        const animName =
          el.getAttribute("data-state") === "closed"
            ? "zavod-changes-exit"
            : "zavod-changes-enter";
        return new Proxy(style, {
          get(target, prop, receiver) {
            if (prop === "animationName") return animName;
            const val = Reflect.get(target, prop, receiver);
            return typeof val === "function" ? val.bind(target) : val;
          },
        });
      }
      return style;
    });

    try {
      const openBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="workspace-open-changes-btn"]',
      )!;
      openBtn.focus();
      openBtn.click();
      await flushAll();

      const overlay = document.querySelector<HTMLElement>('[data-testid="changes-overlay"]')!;
      expect(overlay).not.toBeNull();
      expect(overlay.getAttribute("data-state")).toBe("open");
      expect(overlay.getAttribute("aria-modal")).toBe("true");
      expect(overlay.hasAttribute("inert")).toBe(false);

      // Trigger close via back button: during exit animation, overlay stays mounted as closing,
      // but must be inert and non-modal immediately.
      document.querySelector<HTMLButtonElement>('[data-testid="changes-back-btn"]')!.click();
      await flushAll();

      const closingOverlay = document.querySelector<HTMLElement>('[data-testid="changes-overlay"]')!;
      expect(closingOverlay).not.toBeNull();
      expect(closingOverlay.getAttribute("data-state")).toBe("closed");
      expect(closingOverlay.getAttribute("aria-modal")).toBeNull();
      expect(closingOverlay.hasAttribute("inert")).toBe(true);

      // Focus an unrelated control outside the closing overlay before animationend.
      const externalBtn = document.createElement("button");
      externalBtn.type = "button";
      externalBtn.textContent = "External";
      document.body.appendChild(externalBtn);
      externalBtn.focus();
      expect(document.activeElement).toBe(externalBtn);

      const animEnd = new Event("animationend", { bubbles: false });
      Object.defineProperty(animEnd, "animationName", { value: "zavod-changes-exit" });
      closingOverlay.dispatchEvent(animEnd);
      await flushAll();

      expect(document.querySelector('[data-testid="changes-overlay"]')).toBeNull();
      // Delayed unmount must not steal focus away from externalBtn back to openBtn.
      expect(document.activeElement).toBe(externalBtn);
      externalBtn.remove();
    } finally {
      computedStyleSpy.mockRestore();
    }
  });

  it("preserves subagent search state across compact inspector tab switches and opens SubagentDrawer on wide desktop", async () => {
    // Compact overlay mode (1180px): RightInspector hosts 3 tabs and preserves subagent search state across tab switches.
    const { stores: app, layout } = await mountShell({}, 1180);
    openSession(app, "node-A", "sess-A");
    const subStream = {
      id: "sess-A:sub-1",
      sessionId: "sess-A",
      role: "subagent" as const,
      title: "Worker 1",
      harness: "agy" as const,
      status: "completed" as const,
      startedAt: "2026-12-14T10:00:00Z",
      finishedAt: "2026-12-14T10:01:00Z",
    };
    app.session.streams = [...app.session.streams, subStream];
    app.session.events = [
      {
        seq: 1,
        sessionId: "sess-A",
        streamId: "sess-A:sub-1",
        turnId: "st-1",
        createdAt: "2026-12-14T10:00:01Z",
        payload: { kind: "message", role: "assistant", text: "Needle token found here" },
      },
      {
        seq: 2,
        sessionId: "sess-A",
        streamId: "sess-A:sub-1",
        turnId: "st-1",
        createdAt: "2026-12-14T10:00:02Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];
    app.session.selectSubagent("sess-A:sub-1");
    layout.openRight();
    await flushAll();

    const clickInspectorTab = async (label: string) => {
      const tab = Array.from(document.querySelectorAll<HTMLButtonElement>('[role="tab"]')).find(
        (el) => el.textContent?.includes(label),
      );
      expect(tab).toBeDefined();
      tab!.click();
      await flushAll();
    };

    await clickInspectorTab("Агенты");

    // Open subagent scoped search and type a query.
    const searchToggle = document.querySelector<HTMLButtonElement>(
      '[data-testid="subagent-search-toggle"]',
    )!;
    expect(searchToggle).not.toBeNull();
    searchToggle.click();
    await flushAll();
    const searchInput = document.querySelector<HTMLInputElement>(
      '[data-testid="subagent-search-input"]',
    )!;
    expect(searchInput).not.toBeNull();
    searchInput.value = "Needle";
    searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(
      document.querySelector('[data-testid="subagent-search-counter"]')?.textContent?.trim(),
    ).toBe("1 / 1");

    // Switch inspector tab away and back: search state stays intact.
    await clickInspectorTab("В работе");
    await clickInspectorTab("Агенты");
    expect(
      document.querySelector<HTMLInputElement>('[data-testid="subagent-search-input"]')?.value,
    ).toBe("Needle");
    expect(
      document.querySelector('[data-testid="subagent-search-counter"]')?.textContent?.trim(),
    ).toBe("1 / 1");

    // Widening to floating mode (1204px) closes the compact drawer and lets SubagentDrawer host the transcript.
    layout.setViewportWidth(1204);
    await flushAll();
    expect(document.querySelector('[data-testid="floating-details"]')).not.toBeNull();
    document.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!.click();
    await flushAll();
    document
      .querySelector<HTMLButtonElement>('[data-testid="floating-agents-popover"] [data-testid="agent-row"]')!
      .click();
    await flushAll();
    expect(document.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();
    expect(document.querySelector('[data-testid="subagent-search-toggle"]')).not.toBeNull();
  });

  it("opens chat HTML links in preview mode while opening unstaged HTML files from Changes diff in code mode", async () => {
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
    const project = makeProject("repo-a", "/repo/a");
    const htmlContent: FileContent = {
      path: "/repo/a/report.html",
      content: "<!doctype html><html><body><h1>Report</h1></body></html>",
      sizeBytes: 56,
      binary: false,
      truncated: false,
    };
    const { stores: app } = await mountShell({
      inspectWorkspace: async (): Promise<WorkspaceView> => ({
        sessionDir: "/tmp/sess-html",
        projects: [
          {
            project,
            dirty: true,
            stagedCount: 0,
            unstagedCount: 1,
            untrackedCount: 0,
          },
        ],
        sandboxRestartRequired: false,
      }),
      readSessionFile: async () => htmlContent,
      getLocalDiff: async (): Promise<WorkspaceDiff> => ({
        files: [makeDiffFile("report.html", "@@ -1 +1 @@\n-old\n+<h1>Report</h1>")],
        truncated: false,
      }),
    });

    const subId = app.session.open("node-A", "sess-html");
    app.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-A",
      sessionId: "sess-html",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-html", title: "HTML Preview Wiring" }),
        streams: [
          {
            id: "root-html",
            sessionId: "sess-html",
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
            sessionId: "sess-html",
            streamId: "root-html",
            turnId: "t1",
            createdAt: "2026-04-10T10:00:00Z",
            payload: {
              kind: "message",
              role: "assistant",
              text: "Готово: [report.html](/repo/a/report.html)",
            },
          },
        ],
        queue: [],
        dialogs: [],
        projects: [project],
        sandboxRestartRequired: false,
      },
    });
    await flushAll();

    // 1. Clicking an HTML link in chat opens FileViewerModal in preview mode (preferCode === false).
    const chatLink = document.querySelector<HTMLAnchorElement>(
      'a[data-zavod-file-href="/repo/a/report.html"]',
    )!;
    expect(chatLink).not.toBeNull();
    chatLink.click();
    await flushAll();
    expect(app.inspector.viewer.open).toBe(true);
    expect(app.inspector.viewer.preferCode).toBe(false);
    expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).not.toBeNull();
    expect(
      document
        .querySelector('[data-testid="file-viewer-mode-preview"]')
        ?.getAttribute("aria-selected"),
    ).toBe("true");

    // Close viewer and open the same unstaged HTML file from Changes overlay -> defaults to code mode.
    app.inspector.closeFile({ clearFocusTarget: true });
    await flushAll();

    const changesBtn = document.querySelector<HTMLButtonElement>(
      '[data-testid="workspace-open-changes-btn"]',
    )!;
    expect(changesBtn).not.toBeNull();
    changesBtn.click();
    await flushAll();

    const openFileBtn = document.querySelector<HTMLButtonElement>(
      'button[aria-label="Открыть файл report.html"]',
    )!;
    expect(openFileBtn).not.toBeNull();
    openFileBtn.click();
    await flushAll();

    expect(app.inspector.viewer.open).toBe(true);
    expect(app.inspector.viewer.preferCode).toBe(true);
    expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).toBeNull();
    expect(
      document
        .querySelector('[data-testid="file-viewer-mode-code"]')
        ?.getAttribute("aria-selected"),
    ).toBe("true");
  });
});
