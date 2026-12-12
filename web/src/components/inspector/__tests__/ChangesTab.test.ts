import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceDiff } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "../../__tests__/shellFixtures.js";
import ChangesTab from "../ChangesTab.svelte";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<T>((r, rej) => {
    resolve = r;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeDiff(
  files: Array<{ path: string; projectName?: string; patch?: string }>,
  nextCursor?: string,
): WorkspaceDiff {
  return {
    files: files.map(({ path, projectName = "zavod-next", patch = "@@ -1 +1 @@\n+x" }) => ({
      projectName,
      path,
      status: "modified",
      staged: false,
      additions: 1,
      deletions: 0,
      binary: false,
      truncated: false,
      patch,
    })),
    ...(nextCursor ? { nextCursor } : {}),
    truncated: false,
  };
}

async function flushMicrotasks(): Promise<void> {
  flushSync();
  for (let i = 0; i < 6; i++) {
    await Promise.resolve();
  }
  flushSync();
}

describe("ChangesTab request lifecycle, stale retention, pagination, and focus recovery", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("starts a fresh request on remount while initial request is pending and ignores delayed responses or errors from superseded requests", async () => {
    const firstReq = deferred<WorkspaceDiff>();
    const remountFresh = deferred<WorkspaceDiff>();
    const lateFailure = deferred<WorkspaceDiff>();
    const finalFresh = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockReturnValueOnce(firstReq.promise)
      .mockReturnValueOnce(remountFresh.promise)
      .mockReturnValueOnce(lateFailure.promise)
      .mockReturnValueOnce(finalFresh.promise);

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);

    const firstDiff = makeDiff([{ path: "src/first.ts" }]);
    const freshDiff = makeDiff([{ path: "src/fresh.ts" }]);
    const finalDiff = makeDiff([{ path: "src/final.ts" }]);
    const scopeKey = JSON.stringify(["node-local", "sess-1", "", "[]"]);

    let activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(1);

      // Remounting while the initial request is still pending starts a new request and supersedes the first.
      unmount(activeMount);
      activeMount = mount(ChangesTab, {
        target: host,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
        },
      });
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(2);

      // Newer request resolves first; delayed older response must be ignored.
      remountFresh.resolve(freshDiff);
      await flushAll();
      expect(
        stores.inspector.changes.getView({
          nodeId: "node-local",
          sessionId: "sess-1",
          openGeneration: stores.session.openGeneration,
          scopeKey,
          project: "",
          revision: stores.session.workspaceRevision,
        }).data,
      ).toEqual(freshDiff);
      expect(host.textContent).toContain("src/fresh.ts");

      firstReq.resolve(firstDiff);
      await flushAll();
      expect(host.textContent).toContain("src/fresh.ts");
      expect(host.textContent).not.toContain("src/first.ts");

      // A late rejection from a superseded request must also be ignored.
      host.querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(3);

      unmount(activeMount);
      activeMount = mount(ChangesTab, {
        target: host,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
        },
      });
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(4);

      finalFresh.resolve(finalDiff);
      await flushAll();
      lateFailure.reject(new Error("Stale network error"));
      await flushAll();

      expect(host.textContent).toContain("src/final.ts");
      expect(host.textContent).not.toContain("Stale network error");
      expect(host.querySelector('[data-testid="changes-error-banner"]')).toBeNull();
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("keeps visible diff marked stale across debounce, frequent updates, and refresh failure with retry, without mixing pagination revisions", async () => {
    vi.useFakeTimers();

    const rev0Page1 = makeDiff([{ path: "src/rev0.ts" }], "50");
    const rev1Failed = deferred<WorkspaceDiff>();
    const rev2Success = deferred<WorkspaceDiff>();
    const rev2Page2 = makeDiff([{ path: "src/rev2-p2.ts" }]);
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce(rev0Page1)
      .mockReturnValueOnce(rev1Failed.promise)
      .mockReturnValueOnce(rev2Success.promise)
      .mockResolvedValueOnce(rev2Page2);

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushMicrotasks();
      expect(host.textContent).toContain("src/rev0.ts");
      expect(host.querySelector('[data-testid="changes-stale-banner"]')).toBeNull();

      // Advance revision: previous diff stays visible during debounce with stale indicator, and Load more is disabled.
      stores.session.workspaceRevision = 1;
      await flushMicrotasks();
      expect(host.textContent).toContain("src/rev0.ts");
      const staleDebounce = host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')!;
      expect(staleDebounce).not.toBeNull();
      expect(staleDebounce.dataset.staleReason).toBe("pending_refresh");
      expect(
        host.querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')?.disabled,
      ).toBe(true);

      // Fire debounce -> refresh in flight; previous diff still stays visible.
      vi.advanceTimersByTime(250);
      await flushMicrotasks();
      expect(getLocalDiff).toHaveBeenCalledTimes(2);
      expect(host.textContent).toContain("src/rev0.ts");
      expect(
        host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')?.dataset.staleReason,
      ).toBe("refreshing");

      // Refresh fails -> previous diff stays visible with error and Retry button.
      rev1Failed.reject(new Error("Temporary git lock"));
      await flushMicrotasks();
      expect(host.textContent).toContain("src/rev0.ts");
      expect(host.textContent).toContain("Temporary git lock");
      const failedBanner = host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')!;
      expect(failedBanner.dataset.staleReason).toBe("refresh_failed");

      // Another rapid revision bump during failure -> still keeps rev0 visible,
      // background sync stays inline in the header (no layout-shifting banner), and Refresh fetches rev2 immediately.
      stores.session.workspaceRevision = 2;
      await flushMicrotasks();
      expect(host.textContent).toContain("src/rev0.ts");
      expect(host.querySelector('[data-testid="changes-status-region"]')).toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!.click();
      await flushMicrotasks();
      expect(getLocalDiff).toHaveBeenCalledTimes(3);

      rev2Success.resolve(makeDiff([{ path: "src/rev2-p1.ts" }], "50"));
      await flushMicrotasks();
      expect(host.textContent).toContain("src/rev2-p1.ts");
      expect(host.textContent).not.toContain("src/rev0.ts");
      expect(host.querySelector('[data-testid="changes-stale-banner"]')).toBeNull();

      // Now pagination for matching revision 2 works and appends page 2.
      const loadMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!;
      expect(loadMoreBtn.disabled).toBe(false);
      loadMoreBtn.click();
      await flushMicrotasks();
      expect(host.textContent).toContain("src/rev2-p1.ts");
      expect(host.textContent).toContain("src/rev2-p2.ts");
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("hides foreign diff immediately on project filter change and recovers focus to panel control with explicit notice when a focused file disappears", async () => {
    const allDiff = makeDiff([
      { path: "src/a.ts", projectName: "repo-a" },
      { path: "src/b.ts", projectName: "repo-a" },
      { path: "src/c.ts", projectName: "repo-a" },
    ]);
    const repoBDeferred = deferred<WorkspaceDiff>();
    const afterDelete = makeDiff([
      { path: "src/a.ts", projectName: "repo-a" },
      { path: "src/c.ts", projectName: "repo-a" },
    ]);

    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce(allDiff)
      .mockResolvedValueOnce(afterDelete)
      .mockReturnValueOnce(repoBDeferred.promise);

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);
    stores.session.projects = [
      { name: "repo-a", canonicalPath: "/repo/a", kind: "repo", addedAt: "2026-01-01T00:00:00Z" },
      { name: "repo-b", canonicalPath: "/repo/b", kind: "repo", addedAt: "2026-01-01T00:00:00Z" },
    ];

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      const fileBBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Open file src/b.ts"]',
      )!;
      fileBBtn.focus();
      expect(document.activeElement).toBe(fileBBtn);

      // Refresh removes src/b.ts -> focus recovers to panel parent control and explains loss.
      host.querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('button[aria-label="Open file src/b.ts"]')).toBeNull();
      const filter = host.querySelector<HTMLSelectElement>(
        '[data-testid="changes-project-filter"]',
      )!;
      expect(document.activeElement).toBe(filter);
      const notice = host.querySelector<HTMLElement>('[data-testid="changes-focus-loss-notice"]');
      expect(notice).not.toBeNull();
      expect(notice?.textContent).toContain("src/b.ts");

      // Switching project filter to repo-b immediately clears repo-a files and notice while repo-b loads.
      filter.value = "repo-b";
      filter.dispatchEvent(new Event("change", { bubbles: true }));
      await flushAll();

      expect(host.textContent).not.toContain("src/a.ts");
      expect(host.textContent).not.toContain("src/c.ts");
      expect(host.querySelector('[data-testid="changes-focus-loss-notice"]')).toBeNull();

      repoBDeferred.resolve(makeDiff([{ path: "src/only-b.ts", projectName: "repo-b" }]));
      await flushAll();
      expect(host.textContent).toContain("src/only-b.ts");
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("preserves in-flight loadMore across remount, blocks duplicate keys on cursor shift with reload action, and keeps both pages on page-2 refresh 503", async () => {
    const loadMoreDeferred = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      // Initial page 1
      .mockResolvedValueOnce(makeDiff([{ path: "src/file-50.ts" }], "50"))
      // Load more returns overlapping key src/file-50.ts
      .mockReturnValueOnce(loadMoreDeferred.promise)
      // Reload from start after cursor shift
      .mockResolvedValueOnce(
        makeDiff([{ path: "src/file-0.ts" }, { path: "src/file-50.ts" }], "50-fresh"),
      )
      // Load more page 2 cleanly
      .mockResolvedValueOnce(makeDiff([{ path: "src/file-51.ts" }]))
      // Manual refresh of 2 pages: page 1 succeeds, page 2 fails with 503
      .mockResolvedValueOnce(
        makeDiff([{ path: "src/file-0-new.ts" }], "50-v3"),
      )
      .mockRejectedValueOnce(new Error("503 Service Unavailable"));

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);

    let activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      expect(host.textContent).toContain("src/file-50.ts");

      // Start loadMore and remount mid-flight: must preserve the in-flight page load.
      host.querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(2);

      unmount(activeMount);
      activeMount = mount(ChangesTab, {
        target: host,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
        },
      });
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(2);

      // Overlapping key from shifted cursor must NOT crash Svelte or publish duplicates.
      loadMoreDeferred.resolve(
        makeDiff([{ path: "src/file-50.ts" }, { path: "src/file-51.ts" }]),
      );
      await flushAll();

      const shiftedBanner = host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')!;
      expect(shiftedBanner).not.toBeNull();
      expect(shiftedBanner.dataset.staleReason).toBe("refresh_failed");
      expect(shiftedBanner.dataset.cursorShifted).toBe("true");
      expect(
        host.querySelector<HTMLButtonElement>('[data-testid="changes-retry-btn"]')?.textContent,
      ).toContain("Reload from start");
      expect(
        host.querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')?.disabled,
      ).toBe(true);
      expect(
        host.querySelectorAll('button[aria-label="Open file src/file-50.ts"]').length,
      ).toBe(1);

      // Reload from start succeeds and allows loading page 2.
      host.querySelector<HTMLButtonElement>('[data-testid="changes-retry-btn"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="changes-stale-banner"]')).toBeNull();
      expect(host.querySelector('[data-testid="changes-error-banner"]')).toBeNull();
      expect(host.textContent).toContain("src/file-0.ts");

      host.querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!.click();
      await flushAll();
      expect(host.textContent).toContain("src/file-51.ts");

      // Refreshing 2 pages with 503 on page 2 keeps both previous pages intact with Retry outside scroll list.
      host.querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!.click();
      await flushAll();
      const statusRegion = host.querySelector<HTMLElement>('[data-testid="changes-status-region"]')!;
      const scrollList = host.querySelector<HTMLElement>('[data-testid="changes-scroll-list"]')!;
      const failedBanner = host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')!;
      expect(failedBanner).not.toBeNull();
      expect(failedBanner.dataset.staleReason).toBe("refresh_failed");
      expect(statusRegion.contains(failedBanner)).toBe(true);
      expect(scrollList.contains(failedBanner)).toBe(false);
      expect(host.textContent).toContain("503 Service Unavailable");
      expect(host.textContent).toContain("src/file-0.ts");
      expect(host.textContent).toContain("src/file-51.ts");
      expect(host.textContent).not.toContain("src/file-0-new.ts");
      expect(host.querySelector('[data-testid="changes-retry-btn"]')).not.toBeNull();
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("resets selected project filter when that project is detached externally, fetches remaining projects without forbidden project param, and ignores late responses", async () => {
    const lateDetachedRefresh = deferred<WorkspaceDiff>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      // Initial all-projects diff
      .mockResolvedValueOnce(
        makeDiff([
          { path: "src/a.ts", projectName: "repo-a" },
          { path: "src/b.ts", projectName: "repo-b" },
        ]),
      )
      // Filtered to repo-b
      .mockResolvedValueOnce(makeDiff([{ path: "src/b.ts", projectName: "repo-b" }]))
      // Manual refresh of repo-b in flight when repo-b is detached remotely
      .mockReturnValueOnce(lateDetachedRefresh.promise)
      // Automatic reload for remaining attached projects (no project filter)
      .mockResolvedValueOnce(makeDiff([{ path: "src/a.ts", projectName: "repo-a" }]));

    const stores = createTestStores({ getLocalDiff });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const subId = stores.session.open("node-local", "sess-1");
    stores.session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      state: {
        session: {
          id: "sess-1",
          title: "Two projects",
          harness: "codex",
          workspaceDir: "/tmp/session",
          status: "idle",
          hasUncertain: false,
          queuePaused: false,
          sandboxRestartRequired: false,
          updatedAt: "2026-12-06T00:00:00Z",
          createdAt: "2026-12-06T00:00:00Z",
          modelId: "gpt-5.4",
          thinkingLevel: "high",
          permissionMode: "workspace-write",
        },
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [
          { name: "repo-a", canonicalPath: "/repo/a", kind: "repo", addedAt: "2026-01-01T00:00:00Z" },
          { name: "repo-b", canonicalPath: "/repo/b", kind: "repo", addedAt: "2026-01-01T00:00:00Z" },
        ],
        sandboxRestartRequired: false,
      },
    });

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      const filter = host.querySelector<HTMLSelectElement>(
        '[data-testid="changes-project-filter"]',
      )!;
      filter.value = "repo-b";
      filter.dispatchEvent(new Event("change", { bubbles: true }));
      await flushAll();

      expect(getLocalDiff).toHaveBeenLastCalledWith("node-local", "sess-1", {
        project: "repo-b",
        limit: 50,
      });
      expect(host.textContent).toContain("src/b.ts");

      // Trigger a refresh for repo-b, then detach repo-b from another machine.
      host.querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(3);

      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:01:00Z",
            payload: {
              kind: "session",
              action: "project_detached",
              projectName: "repo-b",
            },
          },
        ],
      });
      await flushAll();

      expect(filter.value).toBe("");
      expect(getLocalDiff).toHaveBeenCalledTimes(4);
      expect(getLocalDiff).toHaveBeenLastCalledWith("node-local", "sess-1", {
        limit: 50,
      });
      expect(host.textContent).toContain("src/a.ts");
      expect(host.textContent).not.toContain("src/b.ts");

      // Late response for detached repo-b must not overwrite remaining projects' diff.
      lateDetachedRefresh.resolve(
        makeDiff([{ path: "src/stale-b.ts", projectName: "repo-b" }]),
      );
      await flushAll();
      expect(host.textContent).toContain("src/a.ts");
      expect(host.textContent).not.toContain("src/stale-b.ts");
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("renders focus-loss notice outside the scroll container and reloads when the same session reopens with a new openGeneration", async () => {
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce(
        makeDiff([{ path: "src/keep.ts" }, { path: "src/vanish.ts" }]),
      )
      .mockResolvedValueOnce(makeDiff([{ path: "src/keep.ts" }]))
      .mockResolvedValueOnce(makeDiff([{ path: "src/reopened.ts" }]));

    const stores = createTestStores({ getLocalDiff });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    activateSession(stores);

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      const scrollList = host.querySelector<HTMLDivElement>(
        '[data-testid="changes-scroll-list"]',
      )!;
      scrollList.scrollTop = 640;
      scrollList.dispatchEvent(new Event("scroll"));

      const vanishBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Open file src/vanish.ts"]',
      )!;
      vanishBtn.focus();
      host.querySelector<HTMLButtonElement>('[data-testid="changes-refresh-btn"]')!.click();
      await flushAll();

      const notice = host.querySelector<HTMLElement>('[data-testid="changes-focus-loss-notice"]')!;
      const statusRegion = host.querySelector<HTMLElement>('[data-testid="changes-status-region"]')!;
      expect(notice).not.toBeNull();
      expect(statusRegion.contains(notice)).toBe(true);
      expect(scrollList.contains(notice)).toBe(false);
      expect(scrollList.scrollTop).toBe(640);

      // Reopen the exact same (nodeId, sessionId) with a new openGeneration and same workspaceRevision=0.
      const prevGen = stores.session.openGeneration;
      stores.session.close();
      const subId = stores.session.open("node-local", "sess-1");
      stores.session.handleFrame({
        type: "session.snapshot",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session: {
            id: "sess-1",
            title: "Reopened",
            harness: "codex",
            workspaceDir: "/tmp/session",
            status: "idle",
            hasUncertain: false,
            queuePaused: false,
            sandboxRestartRequired: false,
            updatedAt: "2026-12-06T00:00:00Z",
            createdAt: "2026-12-06T00:00:00Z",
            modelId: "gpt-5.4",
            thinkingLevel: "high",
            permissionMode: "workspace-write",
          },
          streams: [],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      expect(stores.session.openGeneration).toBeGreaterThan(prevGen);
      await flushAll();

      expect(getLocalDiff).toHaveBeenCalledTimes(3);
      expect(host.textContent).toContain("src/reopened.ts");
      expect(host.querySelector('[data-testid="changes-focus-loss-notice"]')).toBeNull();
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("reconciles all loaded pages after reopening during in-flight loadMore, preserves expansion/scroll without false freshness, and keeps Refresh changes focusable without duplicate reload button", async () => {
    const page2Deferred = deferred<WorkspaceDiff>();
    const reconcileP1Deferred = deferred<WorkspaceDiff>();
    const reconcileP2Deferred = deferred<WorkspaceDiff>();
    const manualReloadDeferred = deferred<WorkspaceDiff>();

    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      // Initial page 1
      .mockResolvedValueOnce(makeDiff([{ path: "src/p1.ts", patch: "@@ -1 +1 @@\n+old" }], "50"))
      // In-flight loadMore page 2
      .mockReturnValueOnce(page2Deferred.promise)
      // Follow-up atomic reconciliation of pages 1..2 after panel reopen
      .mockReturnValueOnce(reconcileP1Deferred.promise)
      .mockReturnValueOnce(reconcileP2Deferred.promise)
      // Explicit reload from pagination boundary note
      .mockReturnValueOnce(manualReloadDeferred.promise);

    const stores = createTestStores({ getLocalDiff });
    activateSession(stores);

    let activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      expect(host.textContent).toContain("src/p1.ts");
      expect(
        host.querySelector('[data-testid="changes-pagination-note"]')?.textContent,
      ).toContain(
        "Files can be missed if the list changes between pages. Use Refresh changes above to reload from the start.",
      );
      expect(host.querySelector('[data-testid="changes-reload-all-btn"]')).toBeNull();

      // Expand page-1 file and record scroll offset before closing during loadMore.
      host.querySelector<HTMLButtonElement>('button[aria-label="Toggle diff patch"]')!.click();
      const scrollList = host.querySelector<HTMLDivElement>('[data-testid="changes-scroll-list"]')!;
      scrollList.scrollTop = 180;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();

      host.querySelector<HTMLButtonElement>('[data-testid="changes-load-more-btn"]')!.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(2);

      // Close and reopen panel while page 2 is still in flight (external edit on page 1, no WS event).
      unmount(activeMount);
      activeMount = mount(ChangesTab, {
        target: host,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
        },
      });
      await flushAll();

      // Still waiting on page 2: no duplicate request yet, and freshness is marked unconfirmed (stale).
      expect(getLocalDiff).toHaveBeenCalledTimes(2);
      expect(
        host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')?.dataset.staleReason,
      ).toBe("refreshing");

      // Page 2 resolves -> depth=2 and appended file are kept, still stale while full 2-page reconcile runs.
      page2Deferred.resolve(makeDiff([{ path: "src/p2.ts" }]));
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(3);
      expect(host.textContent).toContain("src/p2.ts");
      expect(
        host.querySelector<HTMLElement>('[data-testid="changes-stale-banner"]')?.dataset.staleReason,
      ).toBe("refreshing");

      // Page 1 of reconciliation arrives -> does not publish partial 1-page list before page 2 finishes.
      reconcileP1Deferred.resolve(
        makeDiff([{ path: "src/p1.ts", patch: "@@ -1 +1 @@\n+updated-on-disk" }], "50-v2"),
      );
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(4);
      expect(host.textContent).toContain("src/p2.ts");
      expect(host.textContent).toContain("+old");

      // While reconciliation is in flight, Refresh changes stays focusable (aria-disabled) and ignores clicks.
      const refreshBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="changes-refresh-btn"]',
      )!;
      refreshBtn.focus();
      expect(document.activeElement).toBe(refreshBtn);
      expect(refreshBtn.disabled).toBe(false);
      expect(refreshBtn.getAttribute("aria-disabled")).toBe("true");
      refreshBtn.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(4);
      expect(document.activeElement).toBe(refreshBtn);

      // Page 2 of reconciliation arrives -> publishes fresh pages 1..2 atomically, preserves expansion & scroll.
      reconcileP2Deferred.resolve(makeDiff([{ path: "src/p2-v2.ts" }]));
      await flushAll();
      expect(host.querySelector('[data-testid="changes-stale-banner"]')).toBeNull();
      expect(host.textContent).toContain("+updated-on-disk");
      expect(host.textContent).toContain("src/p2-v2.ts");
      expect(
        host.querySelector<HTMLDivElement>('[data-testid="changes-scroll-list"]')?.scrollTop,
      ).toBe(180);

      // After reconciliation finishes, Refresh changes can be pressed again, ignores in-flight repeats, and keeps focus even when the list shrinks.
      expect(host.querySelector('[data-testid="changes-pagination-note"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="changes-reload-all-btn"]')).toBeNull();
      expect(refreshBtn.getAttribute("aria-disabled")).toBeNull();
      expect(document.activeElement).toBe(refreshBtn);
      refreshBtn.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(5);
      expect(refreshBtn.getAttribute("aria-disabled")).toBe("true");
      expect(document.activeElement).toBe(refreshBtn);
      refreshBtn.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(5);

      manualReloadDeferred.resolve(makeDiff([{ path: "src/p1-clean.ts" }]));
      await flushAll();
      expect(host.textContent).toContain("src/p1-clean.ts");
      expect(host.querySelector('[data-testid="changes-pagination-note"]')).toBeNull();
      expect(refreshBtn.getAttribute("aria-disabled")).toBeNull();
      expect(document.activeElement).toBe(refreshBtn);
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("refuses silent fallback to session root when project disappears, blocks opening deleted files, and distinguishes non-git dir from clean empty diff", async () => {
    const readSessionFile = vi.fn<ZavodApi["readSessionFile"]>();
    const getLocalDiff = vi
      .fn<ZavodApi["getLocalDiff"]>()
      .mockResolvedValueOnce({
        files: [
          {
            projectName: "missing-repo",
            path: "src/secret.ts",
            status: "modified",
            staged: false,
            additions: 1,
            deletions: 0,
            binary: false,
            truncated: false,
            patch: "@@ -1 +1 @@\n+x",
          },
          {
            projectName: "repo-a",
            path: "src/removed.ts",
            status: "deleted",
            staged: false,
            additions: 0,
            deletions: 2,
            binary: false,
            truncated: false,
            patch: "@@ -1,2 +0,0 @@\n-a\n-b",
          },
        ],
        truncated: false,
      })
      .mockResolvedValueOnce({ files: [], truncated: false });

    const stores = createTestStores({ getLocalDiff, readSessionFile });
    activateSession(stores);
    stores.session.projects = [
      { name: "repo-a", canonicalPath: "/repo/a", kind: "repo", addedAt: "2026-01-01T00:00:00Z" },
    ];

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();

      // Clicking a file whose project is missing must NOT call readSessionFile with bare file.path.
      host.querySelector<HTMLButtonElement>('button[aria-label="Open file src/secret.ts"]')!.click();
      await flushAll();
      expect(readSessionFile).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="changes-focus-loss-notice"]')?.textContent).toContain(
        "missing-repo",
      );

      // Clicking a deleted file must NOT silently open a same-named current file on disk.
      host.querySelector<HTMLButtonElement>('button[aria-label="Open file src/removed.ts"]')!.click();
      await flushAll();
      expect(readSessionFile).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="changes-focus-loss-notice"]')?.textContent).toContain(
        "deleted",
      );

      // Switching attached projects to a plain non-git directory shows Git unavailable instead of clean empty.
      stores.session.projects = [
        { name: "plain-dir", canonicalPath: "/tmp/plain", kind: "dir", addedAt: "2026-01-01T00:00:00Z" },
      ];
      await flushAll();
      expect(host.querySelector('[data-testid="changes-git-unavailable"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="changes-empty-clean"]')).toBeNull();
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });
});
