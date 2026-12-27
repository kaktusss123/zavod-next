import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { SessionSummary } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Verify draft persistence",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 3, requiresConfirmation: false },
    projectCount: 1,
    firstProjectName: "zavod",
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeArchivedBatch(count: number): SessionSummary[] {
  const archived: SessionSummary[] = [];
  for (let i = 1; i <= count; i++) {
    const archivedAt =
      i <= 50
        ? new Date(Date.UTC(2026, 11, 6, 12, 0) - i * 60_000).toISOString()
        : new Date(Date.UTC(2026, 11, 4, 12, 0) - (i - 50) * 60_000).toISOString();
    archived.push(
      makeSummary({
        id: `arch-${i}`,
        title: i === count ? "Needle deep in archive" : `Archived task ${i}`,
        archivedAt,
        updatedAt: "2026-12-06T00:00:00Z",
      }),
    );
  }
  return archived;
}

function setScrollGeometry(
  el: HTMLElement,
  clientHeight: number,
  scrollHeight: number,
): void {
  Object.defineProperty(el, "clientHeight", {
    configurable: true,
    value: clientHeight,
  });
  Object.defineProperty(el, "scrollHeight", {
    configurable: true,
    value: scrollHeight,
  });
}

interface MountedScrolledArchive {
  stores: AppStores;
  cleanup: () => void;
}

async function mountScrolledArchive(
  target: HTMLDivElement,
): Promise<MountedScrolledArchive> {
  const stores = createTestStores();
  stores.shell.sessionsByNode = {
    "node-local": [
      makeSummary({ id: "active-1", title: "Active work" }),
      ...makeArchivedBatch(95),
    ],
  };

  const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
  const component = mount(App, {
    target,
    props: { stores, layout, autoStart: false },
  });

  try {
    await flushAll();
    target.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
    await flushAll();

    target.querySelector<HTMLButtonElement>('[data-testid="archive-load-more-btn"]')!.click();
    await flushAll();
    expect(stores.archive.archiveVisibleLimit).toBe(80);

    const scrollList = target.querySelector<HTMLDivElement>(
      '[data-testid="archive-scroll-list"]',
    )!;
    setScrollGeometry(scrollList, 300, 2400);
    scrollList.scrollTop = 650;
    scrollList.dispatchEvent(new Event("scroll"));
    await flushAll();
  } catch (error) {
    unmount(component);
    throw error;
  }

  return {
    stores,
    cleanup: () => {
      unmount(component);
    },
  };
}

function expectRestoredArchiveState(
  target: HTMLDivElement,
  stores: AppStores,
): void {
  expect(stores.archive.archiveVisibleLimit).toBe(80);
  expect(
    target.querySelector<HTMLDivElement>('[data-testid="archive-scroll-list"]')?.scrollTop,
  ).toBe(650);
}

describe("Sidebar list, closed signals, archive grouping, and focus recovery", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("opens task details on mobile without selecting the session and drops unsafe or removed links", async () => {
    const stores = createTestStores();
    const task = {
      key: "WEB-31",
      title: "Check builds",
      url: "https://jira.example/browse/WEB-31",
      source: "jira",
    } as const;
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    layout.openLeft();
    const node = { nodeId: "node-local", nodeEpoch: "epoch-1" };
    stores.shell.handleFrame({ type: "shell.snapshot", ...node, seq: 1, items: [makeSummary({ task })] });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const badge = () => document.querySelector<HTMLButtonElement>('button[data-testid="session-task-badge"]');
      badge()!.click();
      await flushAll();
      const details = () => document.querySelector('[role="dialog"][aria-label="Jira WEB-31"]');
      expect(details()?.textContent).toContain(task.title);
      expect(details()?.querySelector("a")?.href).toBe(task.url);
      expect(stores.session.activeSessionId).toBeNull();

      stores.shell.handleFrame({
        type: "shell.delta", ...node, seq: 2, removedIds: [],
        upserts: [makeSummary({ task: { ...task, url: "javascript:alert(1)" } })],
      });
      await flushAll();
      expect(details()?.textContent).toContain(task.key);
      expect(details()?.querySelector("a")).toBeNull();

      stores.shell.handleFrame({
        type: "shell.delta", ...node, seq: 3, removedIds: [], upserts: [makeSummary()],
      });
      await flushAll();
      expect(badge()).toBeNull();
      expect(details()).toBeNull();
    } finally {
      await unmount(component);
      stores.destroy();
    }
  });

  it("shows waiting, schedule failure and offline indicators together and keeps state across layout switches", async () => {
    const stores = createTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-vm": {
        nodeId: "node-vm",
        name: "Домашняя VM",
        role: "node",
        state: "offline",
        nodeEpoch: "epoch-vm",
        capabilities: [],
      },
    };
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({
          id: "sess-1",
          title: "Needs answer",
          status: "waiting_input",
          pendingDialogsCount: 1,
          scheduleAlert: "work_failed",
        }),
        makeSummary({
          id: "sess-2",
          title: "Archived item",
          archivedAt: "2026-12-06T01:00:00Z",
        }),
      ],
      "node-vm": [
        makeSummary({
          id: "sess-1",
          nodeId: "node-vm",
          title: "Needs answer",
          result: { turnId: "t-1", status: "completed", text: "Done on VM" },
        }),
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Closed phone toggle displays waiting counter anchored on the icon + distinct offline sign
      const openBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-open-btn"]',
      )!;
      const waitingBadge = host.querySelector<HTMLElement>(
        '[data-testid="sidebar-signal-waiting"]',
      )!;
      expect(waitingBadge.textContent?.trim()).toBe("1");
      expect(waitingBadge.parentElement).not.toBe(openBtn);
      expect(openBtn.querySelector('[data-testid="sidebar-signal-schedules"] [data-icon="triangle-alert"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).not.toBeNull();

      // Open drawer, expand archive, then switch to pinned desktop -> state persists
      openBtn.click();
      await flushAll();

      const drawer = document.body.querySelector<HTMLElement>('[data-testid="left-drawer"]')!;
      expect(
        drawer.querySelector('[data-testid="session-card-node-local-sess-1"]'),
      ).not.toBeNull();
      expect(
        drawer.querySelector('[data-testid="session-card-node-vm-sess-1"]'),
      ).not.toBeNull();
      expect(
        drawer.querySelector('[data-testid="offline-node-banner-node-vm"]')?.textContent,
      ).toContain("Домашняя VM · Нет связи");

      drawer.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushAll();
      expect(drawer.querySelector('[data-testid="archive-panel"]')).not.toBeNull();

      // Switch to pinned desktop -> archive stays open
      layout.setViewportWidth(1365);
      await flushAll();
      expect(host.querySelector('[data-testid="archive-panel"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("supports keyboard load-more with focus recovery, ignores zero-geometry scroll, and paginates on real near-bottom scroll", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "active-1", title: "Active work" }),
        ...makeArchivedBatch(95),
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushAll();

      // Initial render shows 40 items + load-more button for remaining 55
      const loadMoreBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="archive-load-more-btn"]',
      )!;
      expect(loadMoreBtn.textContent).toContain("55");

      // Scroll with zero jsdom geometry must NOT spuriously auto-paginate
      const scrollList = host.querySelector<HTMLDivElement>(
        '[data-testid="archive-scroll-list"]',
      )!;
      scrollList.scrollTop = 180;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(stores.archive.archiveVisibleLimit).toBe(40);
      expect(host.querySelector('[data-testid="archive-load-more-btn"]')).not.toBeNull();

      // Keyboard load-more reveals page 2 (80 items) and moves focus to first newly revealed card
      loadMoreBtn.focus();
      loadMoreBtn.click();
      await flushAll();
      expect(stores.archive.archiveVisibleLimit).toBe(80);
      const firstNewBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-41"] button[data-session-select-btn="true"]',
      )!;
      expect(document.activeElement).toBe(firstNewBtn);

      // Real scroll near bottom loads the remaining 15 items
      setScrollGeometry(scrollList, 300, 2400);
      scrollList.scrollTop = 2000;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(host.querySelector('[data-testid="archive-load-more-btn"]')).toBeNull();
      expect(
        host.querySelector('[data-testid="session-card-node-local-arch-95"]'),
      ).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("preserves archive scroll position and loaded depth across archive expand/collapse and sidebar hide/reopen", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "active-1", title: "Active work" }),
        ...makeArchivedBatch(95),
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushAll();

      host.querySelector<HTMLButtonElement>('[data-testid="archive-load-more-btn"]')!.click();
      await flushAll();
      expect(stores.archive.archiveVisibleLimit).toBe(80);

      // Scroll to 650px with realistic geometry (far from bottom), expand & collapse -> preserves 650px
      const scrollList = host.querySelector<HTMLDivElement>(
        '[data-testid="archive-scroll-list"]',
      )!;
      setScrollGeometry(scrollList, 300, 2400);
      scrollList.scrollTop = 650;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(stores.archive.archiveScrollTop).toBe(650);
      expect(stores.archive.archiveVisibleLimit).toBe(80);

      host.querySelector<HTMLButtonElement>('[data-testid="archive-expand-toggle"]')!.click();
      await flushAll();
      expect(
        host.querySelector<HTMLElement>('[data-testid="archive-section"]')?.dataset.expanded,
      ).toBe("true");
      expect(
        host.querySelector<HTMLDivElement>('[data-testid="archive-scroll-list"]')?.scrollTop,
      ).toBe(650);

      host.querySelector<HTMLButtonElement>('[data-testid="archive-expand-toggle"]')!.click();
      await flushAll();
      expect(
        host.querySelector<HTMLDivElement>('[data-testid="archive-scroll-list"]')?.scrollTop,
      ).toBe(650);

      // Hiding/reopening sidebar preserves archive open state, depth, and scrollTop
      layout.closeLeft();
      await flushAll();
      layout.openLeft();
      await flushAll();
      expect(stores.archive.archiveVisibleLimit).toBe(80);
      expect(
        host.querySelector<HTMLDivElement>('[data-testid="archive-scroll-list"]')?.scrollTop,
      ).toBe(650);
    } finally {
      unmount(component);
    }
  });

  it("preserves archive scroll position and loaded depth across local archive search", async () => {
    const { stores, cleanup } = await mountScrolledArchive(host);

    try {
      // Local archive search finds item #95, shows empty state on miss, then restores depth (80) and scrollTop (650)
      const filterInput = host.querySelector<HTMLInputElement>(
        '[data-testid="archive-filter-input"]',
      )!;
      filterInput.value = "Needle";
      filterInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(
        host.querySelector('[data-testid="session-card-node-local-arch-95"]'),
      ).not.toBeNull();

      filterInput.value = "no-such-task-xyz";
      filterInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="archive-empty-filter"]')).not.toBeNull();

      host.querySelector<HTMLButtonElement>('[data-testid="archive-filter-clear"]')!.click();
      await flushAll();
      expectRestoredArchiveState(host, stores);
    } finally {
      cleanup();
    }
  });

  it("preserves archive scroll position and loaded depth across global sidebar search", async () => {
    const { stores, cleanup } = await mountScrolledArchive(host);

    try {
      // Global search hides archive section, then clearing restores archive depth (80) and scrollTop (650)
      stores.archive.searchOpen = true;
      await flushAll();
      const globalInput = host.querySelector<HTMLInputElement>(
        'input[aria-label="Filter sessions"]',
      )!;
      globalInput.value = "Needle";
      globalInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="archive-section"]')).toBeNull();

      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-filter-clear"]')!.click();
      await flushAll();
      expectRestoredArchiveState(host, stores);
    } finally {
      cleanup();
    }
  });

  it("does not report false activity for idle sessions with default running root stream and preserves result preview after opening", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({
          id: "sess-empty",
          title: "QA route",
          status: "idle",
          projectCount: 0,
          firstProjectName: undefined,
        }),
        makeSummary({
          id: "sess-done",
          title: "Completed check",
          status: "idle",
          result: {
            turnId: "turn-1",
            status: "completed",
            text: "All checks passed cleanly.",
          },
        }),
      ],
    };

    // Open idle empty session whose root Stream has default status="running"
    activateSession(stores, [], { id: "sess-empty", title: "QA route", status: "idle" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const emptyCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-empty"]',
      )!;
      expect(emptyCard.dataset.tone).toBe("calm");
      expect(emptyCard.querySelector('[data-testid="card-activity-bars"]')).toBeNull();
      expect(emptyCard.textContent).not.toContain("Выполняется основной ход");

      // Open idle session with result -> root stream status="running" must not hide result or show activity
      activateSession(stores, [], {
        id: "sess-done",
        title: "Completed check",
        status: "idle",
      });
      await flushAll();
      const doneCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-done"]',
      )!;
      expect(doneCard.dataset.tone).toBe("result");
      expect(doneCard.textContent).toContain("All checks passed cleanly.");
      expect(doneCard.querySelector('[data-testid="card-activity-bars"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("places undo toast in flow above archive without overlapping archive toggle, keeps open conversation intact, recovers focus, and surfaces 409 conflicts", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(
        makeSession({
          id: "sess-1",
          archivedAt: "2026-12-06T02:00:00Z",
          archiveRevision: 4,
        }),
      )
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Changed on node"));

    const stores = createTestStores({ patchSession });
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 3,
      items: [
        makeSummary({ id: "sess-1", title: "First task", updatedAt: "2026-12-06T02:00:00Z" }),
        makeSummary({ id: "sess-2", title: "Second task", updatedAt: "2026-12-06T01:00:00Z" }),
      ],
    });
    activateSession(stores, [], { id: "sess-1", title: "First task" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Focus and click archive button on sess-1
      const archiveBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-archive-btn-node-local-sess-1"]',
      )!;
      archiveBtn.focus();
      archiveBtn.click();
      await flushAll();

      // Undo toast appears in normal flow (not absolute overlay), and archiving the active session
      // immediately advances away from it (to home when no inbox session remains)
      const undoSlot = host.querySelector<HTMLElement>('[data-testid="sidebar-undo-slot"]')!;
      expect(undoSlot).not.toBeNull();
      expect(undoSlot.className).not.toContain("absolute");
      expect(host.querySelector('[data-testid="archive-undo-toast"]')).not.toBeNull();
      expect(stores.session.activeSessionId).toBeNull();

      // Authoritative WS delta confirms sess-1 in archive -> undo slot sits above archive section
      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 4,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            title: "First task",
            archivedAt: "2026-12-06T02:00:00Z",
            archive: { revision: 4, requiresConfirmation: false },
          }),
        ],
      });
      await flushAll();

      // Undo slot sits in flow before archive section so archive toggle is directly clickable
      const archiveSection = host.querySelector<HTMLElement>('[data-testid="archive-section"]')!;
      expect(
        Boolean(
          undoSlot.compareDocumentPosition(archiveSection) &
            Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);

      // Focus landed in the new-session composer after advancing away from archived active sess-1
      const composerTa = host.querySelector<HTMLTextAreaElement>(
        '[data-testid="composer-region"] textarea',
      )!;
      expect(document.activeElement).toBe(composerTa);

      // 409 conflict on sess-2 calls subscribe.shell and renders scoped error on sess-2 only
      sendSpy.mockClear();
      host
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-archive-btn-node-local-sess-2"]',
        )!
        .click();
      await flushAll();

      expect(
        sendSpy.mock.calls.some(([frame]) => frame.type === "subscribe.shell"),
      ).toBe(true);
      expect(
        host.querySelector('[data-testid="session-archive-error-node-local-sess-2"]'),
      ).not.toBeNull();
      expect(
        host.querySelector('[data-testid="session-archive-error-node-local-sess-1"]'),
      ).toBeNull();

      // Re-open archived sess-1 so title menu exposes Restore action
      activateSession(stores, [], { id: "sess-1", archivedAt: "2026-12-06T02:00:00Z" });
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      const menu = document.body.querySelector<HTMLElement>(
        '[data-testid="session-title-menu"]',
      )!;
      expect(
        menu.querySelector('[data-testid="session-header-archive-btn"]')?.textContent,
      ).toContain("Восстановить из архива");
      expect(menu.textContent).toContain("Переименовать…");
    } finally {
      unmount(component);
    }
  });

  it("cancels the pending summary tooltip when selecting the active card", () => {
    vi.useFakeTimers();
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    try {
      flushSync();
      const button = host.querySelector<HTMLButtonElement>(
        '[data-session-select-btn][aria-current="true"]',
      )!;
      const tooltip = () => document.querySelector('[data-testid="session-card-summary-tooltip"]');
      button.dispatchEvent(new MouseEvent("pointermove", { bubbles: true }));
      button.click();
      vi.advanceTimersByTime(500);
      flushSync();
      expect(tooltip()).toBeNull();

      button.dispatchEvent(new MouseEvent("pointerleave"));
      button.dispatchEvent(new MouseEvent("pointermove", { bubbles: true }));
      vi.advanceTimersByTime(500);
      flushSync();
      expect(tooltip()).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("shows open-session projects and honest sync age in hoverable tooltip without opening background subscriptions", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-06T12:00:00Z"));

    const stores = createTestStores();
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);

    // Sync node-local via authoritative shell.snapshot at 12:00:00Z
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 5,
      items: [
        makeSummary({
          id: "sess-open",
          nodeId: "node-local",
          title: "Open task with multiple projects",
          harness: "codex",
          projectCount: 3,
          firstProjectName: "zavod",
          result: {
            turnId: "t-1",
            status: "completed",
            text: "Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7 readable",
          },
          updatedAt: "2026-12-06T10:00:00Z",
        }),
        makeSummary({
          id: "sess-bg",
          nodeId: "node-local",
          title: "Background task",
          task: { source: "jira", key: "WEB-31", url: "https://jira.example/browse/WEB-31" },
          harness: "unknown-runner",
          projectCount: 4,
          firstProjectName: "fleet",
          updatedAt: "2026-12-06T09:00:00Z",
        }),
      ],
    });

    // Second node has NO snapshot sync timestamp (populated without shell.snapshot)
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-unsynced": {
        nodeId: "node-unsynced",
        name: "Unsynced VM",
        role: "node",
        state: "offline",
        capabilities: [],
      },
    };
    stores.shell.sessionsByNode = {
      ...stores.shell.sessionsByNode,
      "node-unsynced": [
        makeSummary({
          id: "sess-u1",
          nodeId: "node-unsynced",
          title: "Unsynced task",
          updatedAt: "2026-12-06T11:55:00Z",
        }),
      ],
    };

    activateSession(stores, [], {
      id: "sess-open",
      title: "Open task with multiple projects",
    });
    stores.session.projects = [
      {
        name: "zavod",
        canonicalPath: "/srv/zavod",
        kind: "repo",
        addedAt: "2026-12-06T00:00:00Z",
      },
      {
        name: "editor-demo",
        canonicalPath: "/srv/editor-demo",
        kind: "repo",
        addedAt: "2026-12-06T00:00:00Z",
      },
      {
        name: "docs",
        canonicalPath: "/srv/docs",
        kind: "dir",
        addedAt: "2026-12-06T00:00:00Z",
      },
    ];

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      flushSync();
      vi.advanceTimersByTime(10);
      flushSync();

      // Known executor uses CSS mask mark; unknown executor falls back to terminal icon
      const openCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-open"]',
      )!;
      const bgCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-bg"]',
      )!;
      expect(openCard.querySelector('[data-executor-icon="codex"]')).not.toBeNull();
      expect(bgCard.querySelector('[data-icon="terminal"]')).not.toBeNull();
      expect(openCard.querySelector('[data-testid="session-task-badge"]')).toBeNull();
      expect(bgCard.querySelector('[data-testid="session-task-badge"]')).not.toBeNull();

      // Main card remains compact ("zavod +2")
      expect(openCard.textContent).toContain("zavod +2");
      expect(openCard.textContent).not.toContain("editor-demo");

      // Advance 5 minutes and disconnect WS -> honest sync age for synced node only
      vi.advanceTimersByTime(5 * 60_000);
      stores.ws.status = "disconnected";
      flushSync();

      // Open card tooltip shows all confirmed attached project names and honest sync age (5 мин назад, NOT 2h from updatedAt)
      const openBtn = openCard.querySelector<HTMLButtonElement>(
        'button[data-session-select-btn="true"]',
      )!;
      openBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 20, clientY: 20 }),
      );
      vi.advanceTimersByTime(500);
      flushSync();

      const openTooltip = document.body.querySelector<HTMLElement>(
        '[data-testid="session-card-summary-tooltip"]',
      )!;
      expect(openTooltip).not.toBeNull();
      expect(
        openTooltip.querySelector('[data-testid="session-card-tooltip-projects"]')?.textContent,
      ).toContain("zavod, editor-demo, docs");
      expect(
        openTooltip.querySelector('[data-testid="session-card-sync-age"]')?.textContent,
      ).toContain("5 мин назад");
      expect(openTooltip.textContent).toContain("Line 7 readable");

      // Pointer can move into tooltip without closing it
      openBtn.dispatchEvent(new MouseEvent("pointerleave", { bubbles: true }));
      openTooltip.dispatchEvent(new MouseEvent("pointerenter", { bubbles: true }));
      vi.advanceTimersByTime(300);
      flushSync();
      expect(
        document.body.querySelector('[data-testid="session-card-summary-tooltip"]'),
      ).not.toBeNull();

      // Dismiss and check background card: only firstProject + count, zero subscribe.session calls
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      flushSync();
      sendSpy.mockClear();

      const bgBtn = bgCard.querySelector<HTMLButtonElement>(
        'button[data-session-select-btn="true"]',
      )!;
      bgBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 20, clientY: 60 }),
      );
      vi.advanceTimersByTime(500);
      flushSync();

      const bgTooltip = document.body.querySelector<HTMLElement>(
        '[data-testid="session-card-summary-tooltip"]',
      )!;
      expect(
        bgTooltip.querySelector('[data-testid="session-card-tooltip-projects"]')?.textContent,
      ).toContain("fleet +3");
      const issue = bgTooltip.querySelector("a");
      expect(issue?.textContent?.trim()).toBe("WEB-31");
      expect(issue?.href).toBe("https://jira.example/browse/WEB-31");
      expect(issue?.target).toBe("_blank");
      expect(issue?.rel).toContain("noopener");
      expect(
        sendSpy.mock.calls.some(([frame]) => frame.type === "subscribe.session"),
      ).toBe(false);

      // Unsynced offline node MUST NOT fabricate sync age from updatedAt
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      flushSync();

      const unsyncedBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-unsynced-sess-u1"] button[data-session-select-btn="true"]',
      )!;
      unsyncedBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 20, clientY: 120 }),
      );
      vi.advanceTimersByTime(500);
      flushSync();

      const unsyncedTooltip = document.body.querySelector<HTMLElement>(
        '[data-testid="session-card-summary-tooltip"]',
      )!;
      expect(
        unsyncedTooltip.querySelector('[data-testid="session-card-sync-age"]'),
      ).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps undo 409 conflict visible when archive group is collapsed, updates context after resync, avoids duplication on expand, and allows dismiss", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(
        makeSession({
          id: "sess-1",
          title: "Original task",
          archivedAt: "2026-12-06T02:00:00Z",
          archiveRevision: 4,
        }),
      )
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Revision mismatch"));

    const stores = createTestStores({ patchSession });
    const sendSpy = vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 3,
      items: [
        makeSummary({
          id: "sess-1",
          title: "Original task",
          archive: { revision: 3, requiresConfirmation: false },
        }),
      ],
    });
    activateSession(stores, [], { id: "sess-1", title: "Original task" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Hide the only active task while archive is collapsed
      host
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-archive-btn-node-local-sess-1"]',
        )!
        .click();
      await flushAll();

      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 4,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            title: "Original task",
            archivedAt: "2026-12-06T02:00:00Z",
            archive: { revision: 4, requiresConfirmation: false },
          }),
        ],
      });
      await flushAll();

      expect(stores.archive.archiveOpen).toBe(false);
      expect(host.querySelector('[data-testid="archive-undo-toast"]')).not.toBeNull();

      // Second client renames the archived task and bumps revision; clicking Undo fails with 409
      sendSpy.mockClear();
      host
        .querySelector<HTMLButtonElement>('[data-testid="archive-undo-btn"]')!
        .click();
      await flushAll();

      // Toast is dismissed, fresh snapshot is requested, and no automatic retry is sent
      expect(host.querySelector('[data-testid="archive-undo-toast"]')).toBeNull();
      expect(patchSession).toHaveBeenCalledTimes(2);
      expect(
        sendSpy.mock.calls.some(([frame]) => frame.type === "subscribe.shell"),
      ).toBe(true);

      // Active view already advanced to home when sess-1 was archived, and collapsed archive group stays closed
      expect(stores.session.activeSessionId).toBeNull();
      expect(stores.archive.archiveOpen).toBe(false);

      // Error remains visible in-flow above the archive section with exact address and task/node context
      const errorSlot = host.querySelector<HTMLElement>(
        '[data-testid="sidebar-archive-errors"]',
      )!;
      const archiveSection = host.querySelector<HTMLElement>(
        '[data-testid="archive-section"]',
      )!;
      expect(errorSlot).not.toBeNull();
      expect(
        Boolean(
          errorSlot.compareDocumentPosition(archiveSection) &
            Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);

      const detachedAlert = errorSlot.querySelector<HTMLElement>(
        '[data-testid="archive-detached-error-node-local-sess-1"]',
      )!;
      expect(detachedAlert).not.toBeNull();
      expect(detachedAlert.dataset.nodeId).toBe("node-local");
      expect(detachedAlert.dataset.sessionId).toBe("sess-1");
      expect(detachedAlert.textContent).toContain("Original task · work-mac");
      expect(detachedAlert.textContent).toContain("Не удалось отменить");
      expect(detachedAlert.textContent).toContain("Сверка сводки с узлом...");

      // Fresh snapshot arrives with renamed title -> reconciling clears, error stays with updated title
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 5,
        items: [
          makeSummary({
            id: "sess-1",
            title: "Renamed by second client",
            archivedAt: "2026-12-06T02:00:00Z",
            archive: { revision: 5, requiresConfirmation: false },
          }),
        ],
      });
      await flushAll();

      expect(stores.archive.isReconciling("node-local", "sess-1")).toBe(false);
      expect(detachedAlert.textContent).toContain("Renamed by second client · work-mac");
      expect(detachedAlert.textContent).not.toContain("Сверка сводки с узлом...");

      // Expanding archive moves visibility to the card without duplicating the detached banner
      host
        .querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!
        .click();
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-archive-errors"]')).toBeNull();
      expect(
        host.querySelector('[data-testid="session-archive-error-node-local-sess-1"]'),
      ).not.toBeNull();

      // Collapsing archive again brings back the detached banner until dismissed
      host
        .querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!
        .click();
      await flushAll();
      expect(
        host.querySelector('[data-testid="archive-detached-error-node-local-sess-1"]'),
      ).not.toBeNull();

      host
        .querySelector<HTMLButtonElement>(
          '[data-testid="archive-error-dismiss-node-local-sess-1"]',
        )!
        .click();
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-archive-errors"]')).toBeNull();
      expect(stores.archive.getError("node-local", "sess-1")).toBeUndefined();
    } finally {
      unmount(component);
    }
  });

  it("keeps archive undo error visible when sidebar is closed and across desktop/phone layout mode switches", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(
        makeSession({
          id: "sess-1",
          title: "Closed sidebar task",
          archivedAt: "2026-12-06T02:00:00Z",
          archiveRevision: 4,
        }),
      )
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Revision mismatch"));

    const stores = createTestStores({ patchSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 3,
      items: [
        makeSummary({
          id: "sess-1",
          title: "Closed sidebar task",
          archive: { revision: 3, requiresConfirmation: false },
        }),
      ],
    });
    activateSession(stores, [], { id: "sess-1", title: "Closed sidebar task" });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    layout.closeLeft();
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Hide from title menu while sidebar is closed
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="session-header-archive-btn"]')!
        .click();
      await flushAll();

      stores.shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 4,
        removedIds: [],
        upserts: [
          makeSummary({
            id: "sess-1",
            title: "Closed sidebar task",
            archivedAt: "2026-12-06T02:00:00Z",
            archive: { revision: 4, requiresConfirmation: false },
          }),
        ],
      });
      await flushAll();

      // Floating undo toast appears; clicking Undo hits 409
      expect(host.querySelector('[data-testid="archive-undo-toast"]')).not.toBeNull();
      host
        .querySelector<HTMLButtonElement>('[data-testid="archive-undo-btn"]')!
        .click();
      await flushAll();

      expect(host.querySelector('[data-testid="archive-undo-toast"]')).toBeNull();

      // Error is surfaced in-flow in center pane outside closed sidebar and closed title menu
      const closedSlot = host.querySelector<HTMLElement>(
        '[data-testid="closed-sidebar-archive-errors"]',
      )!;
      expect(closedSlot).not.toBeNull();
      const alert = closedSlot.querySelector<HTMLElement>(
        '[data-testid="archive-detached-error-node-local-sess-1"]',
      )!;
      expect(alert).not.toBeNull();
      expect(alert.textContent).toContain("Closed sidebar task · work-mac");
      expect(alert.textContent).toContain("Не удалось отменить");

      // Switching to narrow phone width preserves the error in flow without losing it
      layout.setViewportWidth(320);
      await flushAll();
      expect(
        host.querySelector(
          '[data-testid="closed-sidebar-archive-errors"] [data-testid="archive-detached-error-node-local-sess-1"]',
        ),
      ).not.toBeNull();

      // Opening the phone drawer moves the error into the drawer's detached slot (no duplicate in center pane)
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      expect(
        host.querySelector('[data-testid="closed-sidebar-archive-errors"]'),
      ).toBeNull();
      const drawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(
        drawer.querySelector(
          '[data-testid="sidebar-archive-errors"] [data-testid="archive-detached-error-node-local-sess-1"]',
        ),
      ).not.toBeNull();

      // Dismiss clears the error everywhere
      drawer
        .querySelector<HTMLButtonElement>('button[aria-label="Скрыть ошибку"]')!
        .click();
      await flushAll();
      expect(stores.archive.errorList).toHaveLength(0);
    } finally {
      unmount(component);
    }
  });

  it("preserves meaningful focus when auto-pagination removes or shifts a focused load-more button across 41-item, large, and filtered archives without stealing focus", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "active-1", title: "Active work" }),
        ...makeArchivedBatch(41),
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushAll();

      // 41-item archive: focusing load-more (e.g. Shift+Tab from Settings button) triggers near-bottom scroll
      // that auto-loads item #41 and unmounts load-more -> focus must land on card #41 instead of body.
      const settingsBtn = host.querySelector<HTMLButtonElement>('[data-testid="sidebar-settings-btn"]')!;
      settingsBtn.focus();
      const loadMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="archive-load-more-btn"]')!;
      const scrollList = host.querySelector<HTMLDivElement>('[data-testid="archive-scroll-list"]')!;
      setScrollGeometry(scrollList, 300, 1400);
      loadMoreBtn.focus();
      scrollList.scrollTop = 1080;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();

      expect(host.querySelector('[data-testid="archive-load-more-btn"]')).toBeNull();
      const card41Btn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-41"] button[data-session-select-btn="true"]',
      )!;
      expect(document.activeElement).toBe(card41Btn);

      // Large archive (95 items) + local filter (41 matching items): auto-load keeps focus on first new row,
      // and never steals focus if user already moved away before tick.
      stores.archive.archiveVisibleLimit = 40;
      stores.shell.sessionsByNode = {
        "node-local": [
          makeSummary({ id: "active-1", title: "Active work" }),
          ...makeArchivedBatch(95),
        ],
      };
      await flushAll();

      const largeLoadMore = host.querySelector<HTMLButtonElement>('[data-testid="archive-load-more-btn"]')!;
      largeLoadMore.focus();
      setScrollGeometry(scrollList, 300, 1400);
      scrollList.scrollTop = 1080;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>(
          '[data-testid="session-card-node-local-arch-41"] button[data-session-select-btn="true"]',
        ),
      );

      // If focus moves away (e.g. back to Settings) before DOM tick, auto-pagination must not steal it.
      const secondLoadMore = host.querySelector<HTMLButtonElement>('[data-testid="archive-load-more-btn"]')!;
      secondLoadMore.focus();
      setScrollGeometry(scrollList, 300, 2400);
      scrollList.scrollTop = 2050;
      scrollList.dispatchEvent(new Event("scroll"));
      settingsBtn.focus();
      await flushAll();
      expect(document.activeElement).toBe(settingsBtn);

      // Filtered archive also recovers focus on auto-pagination when load-more is focused.
      const filterInput = host.querySelector<HTMLInputElement>('[data-testid="archive-filter-input"]')!;
      filterInput.value = "Archived task";
      filterInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      const filteredLoadMore = host.querySelector<HTMLButtonElement>('[data-testid="archive-load-more-btn"]')!;
      filteredLoadMore.focus();
      setScrollGeometry(scrollList, 300, 1400);
      scrollList.scrollTop = 1080;
      scrollList.dispatchEvent(new Event("scroll"));
      await flushAll();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>(
          '[data-testid="session-card-node-local-arch-41"] button[data-session-select-btn="true"]',
        ),
      );
    } finally {
      unmount(component);
    }
  });

  it("updates local archive day labels across local midnight, tab wake, backward clock correction on focus, and pageshow without losing keyboard focus", async () => {
    vi.useFakeTimers();
    const beforeMidnight = new Date(2026, 11, 6, 23, 59, 55, 0);
    vi.setSystemTime(beforeMidnight);

    const todayLocalIso = new Date(2026, 11, 6, 14, 0, 0, 0).toISOString();
    const yesterdayLocalIso = new Date(2026, 11, 5, 14, 0, 0, 0).toISOString();

    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "arch-today", title: "Today task", archivedAt: todayLocalIso }),
        makeSummary({ id: "arch-yday", title: "Yesterday task", archivedAt: yesterdayLocalIso }),
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    const flushMicro = async () => {
      flushSync();
      await Promise.resolve();
      flushSync();
    };

    try {
      await flushMicro();
      host.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!.click();
      await flushMicro();

      const todayGroup = host.querySelector<HTMLElement>('[data-testid="archive-day-group-2026-12-06"]')!;
      const ydayGroup = host.querySelector<HTMLElement>('[data-testid="archive-day-group-2026-12-05"]')!;
      expect(todayGroup.textContent).toContain("Сегодня");
      expect(ydayGroup.textContent).toContain("Вчера");

      const focusedCardBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-card-node-local-arch-today"] button[data-session-select-btn="true"]',
      )!;
      focusedCardBtn.focus();
      expect(document.activeElement).toBe(focusedCardBtn);

      // Advance past local midnight -> "Сегодня" becomes "Вчера", "Вчера" becomes formatted date, focus stays on the same button.
      await vi.advanceTimersByTimeAsync(6_000);
      await flushMicro();

      expect(todayGroup.textContent).toContain("Вчера");
      expect(todayGroup.textContent).not.toContain("Сегодня");
      expect(ydayGroup.textContent).not.toContain("Вчера");
      expect(document.activeElement).toBe(focusedCardBtn);

      // Simulate sleep across another day + tab wake via visibilitychange, and advance Sidebar's connection clock into the future.
      vi.setSystemTime(new Date(2026, 11, 8, 9, 0, 0, 0));
      stores.ws.status = "disconnected";
      await flushMicro();
      stores.ws.status = "connected";
      document.dispatchEvent(new Event("visibilitychange"));
      await flushMicro();

      expect(todayGroup.textContent).not.toContain("Вчера");
      expect(document.activeElement).toBe(focusedCardBtn);

      // Step system clock back while Sidebar's staleNowMs remains in the future; focus must restore "Сегодня"/"Вчера".
      vi.setSystemTime(new Date(2026, 11, 7, 10, 0, 0, 0));
      window.dispatchEvent(new Event("pageshow"));
      await flushMicro();
      expect(todayGroup.textContent).toContain("Вчера");

      vi.setSystemTime(new Date(2026, 11, 6, 15, 0, 0, 0));
      window.dispatchEvent(new Event("focus"));
      await flushMicro();
      expect(todayGroup.textContent).toContain("Сегодня");
      expect(ydayGroup.textContent).toContain("Вчера");
      expect(document.activeElement).toBe(focusedCardBtn);
    } finally {
      unmount(component);
      stores.destroy();
    }
  });
});
