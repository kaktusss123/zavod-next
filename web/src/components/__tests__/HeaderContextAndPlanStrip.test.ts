import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { XRayPlan } from "../../lib/xray.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import FeedPlanStrip from "../feed/FeedPlanStrip.svelte";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

describe("Header context transfer and single-line FeedPlanStrip polish", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    window.sessionStorage.clear();
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    window.sessionStorage.clear();
    vi.restoreAllMocks();
  });

  it("keeps task badge permanently in the center header and transfers node subtitle when left sidebar closes", async () => {
    const stores = createTestStores();
    activateSession(stores);
    stores.session.projects = [
      {
        name: "zavod-next",
        canonicalPath: "/work/zavod-next",
        kind: "repo",
        addedAt: "2026-12-06T00:00:00Z",
        agentKitTaskRef: "FEAT-42",
      },
    ];
    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Floating mode open: node badge stays hidden (left is open), task badge is always visible in center header.
      expect(layout.leftOpen).toBe(true);
      expect(layout.rightOpen).toBe(true);
      expect(host.querySelector('[data-testid="header-node-badge"]')).toBeNull();
      const openTaskBadge = host.querySelector<HTMLElement>('[data-testid="header-task-badge"]');
      expect(openTaskBadge?.textContent?.trim()).toBe("FEAT-42");

      // Close left panel: muted node subtitle stacks directly under session title trigger so the title keeps full width.
      layout.closeLeft();
      await flushAll();
      const desktopTitleTrigger = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-title-menu-trigger"]',
      )!;
      const desktopNodeBadges = host.querySelectorAll<HTMLElement>(
        '[data-testid="header-node-badge"]',
      );
      expect(desktopNodeBadges.length).toBe(1);
      expect(desktopTitleTrigger.classList.contains("is-stacked")).toBe(true);
      expect(desktopTitleTrigger.contains(desktopNodeBadges[0])).toBe(true);
      expect(desktopNodeBadges[0].textContent?.trim()).toBe("work-mac");
      expect(desktopNodeBadges[0].getAttribute("title")).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')?.textContent?.trim()).toBe("FEAT-42");

      // Enter Zen mode (hide floating details): task badge remains immediately to the left of details-toggle-btn.
      layout.closeRight();
      await flushAll();
      const taskBadge = host.querySelector<HTMLElement>('[data-testid="header-task-badge"]');
      const detailsBtn = host.querySelector<HTMLElement>('[data-testid="details-toggle-btn"]');
      expect(taskBadge).not.toBeNull();
      expect(taskBadge?.textContent?.trim()).toBe("FEAT-42");
      expect(taskBadge?.getAttribute("title")).toBeNull();
      expect(detailsBtn).not.toBeNull();
      expect(
        Boolean(
          taskBadge!.compareDocumentPosition(detailsBtn!) &
            Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);

      // No native title attributes anywhere in center header.
      const header = host.querySelector<HTMLElement>('[data-testid="center-header"]')!;
      expect(header.querySelectorAll("[title]").length).toBe(0);

      // On phone width, stack the node name as a subtitle under the title so the title keeps full width,
      // and hide header-task-badge so narrow phones do not crush the title.
      layout.setViewportWidth(390);
      await flushAll();
      expect(host.querySelector('[data-testid="header-task-badge"]')).toBeNull();
      const phoneDetailsBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      expect(phoneDetailsBtn.classList.contains("is-phone")).toBe(true);
      expect(phoneDetailsBtn.dataset.keyboardFocus).toBe("false");
      const phoneTitleTrigger = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-title-menu-trigger"]',
      )!;
      const phoneNodeBadges = host.querySelectorAll<HTMLElement>(
        '[data-testid="header-node-badge"]',
      );
      expect(phoneNodeBadges.length).toBe(1);
      expect(phoneTitleTrigger.classList.contains("is-stacked")).toBe(true);
      expect(phoneTitleTrigger.contains(phoneNodeBadges[0])).toBe(true);
      expect(phoneNodeBadges[0].textContent?.trim()).toBe("work-mac");
      expect(phoneNodeBadges[0].getAttribute("title")).toBeNull();
      expect(
        host.querySelector('[data-testid="session-title"]')?.textContent?.trim(),
      ).toBe("Verify draft persistence with a deliberately long conversation title");

      // Tapping the stacked mobile trigger opens the session title menu normally.
      phoneTitleTrigger.click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="session-title-menu"]'),
      ).not.toBeNull();
      phoneTitleTrigger.click();
      await flushAll();

      // Opening the left drawer on phone hides the stacked node subtitle cleanly.
      layout.openLeft();
      await flushAll();
      expect(host.querySelector('[data-testid="header-node-badge"]')).toBeNull();
      expect(phoneTitleTrigger.classList.contains("is-stacked")).toBe(false);

      // Return to desktop and reopen both sides: node badge disappears while header task badge persists.
      layout.setViewportWidth(1440);
      layout.openLeft();
      layout.openRight();
      await flushAll();
      expect(host.querySelector('[data-testid="header-node-badge"]')).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')?.textContent?.trim()).toBe("FEAT-42");

      // details-toggle-btn only marks keyboard focus after Tab, never on pointer/resize transitions.
      const desktopDetailsBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      window.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
      desktopDetailsBtn.focus();
      await flushAll();
      expect(desktopDetailsBtn.dataset.keyboardFocus).toBe("false");
      desktopDetailsBtn.blur();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true }));
      desktopDetailsBtn.focus();
      await flushAll();
      expect(desktopDetailsBtn.dataset.keyboardFocus).toBe("true");
      layout.setViewportWidth(390);
      await flushAll();
      expect(
        host.querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')?.dataset
          .keyboardFocus,
      ).toBe("false");
      layout.setViewportWidth(1440);
      await flushAll();

      // On Home draft (no active session) with both sides closed: neither badge renders.
      layout.closeLeft();
      layout.closeRight();
      stores.session.close();
      await flushAll();
      expect(host.querySelector('[data-testid="header-node-badge"]')).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("shows regenerate-title in SessionHeader only when autoRenameEnabled is true on the owning node and calls regenerateSessionTitle", async () => {
    const regenerateSessionTitle = vi.fn().mockResolvedValue({
      id: "sess-1",
      title: "Фикс подписи материалов при загрузке",
      harness: "codex",
      workspaceDir: "/tmp/session",
      status: "idle",
      hasUncertain: false,
      queuePaused: false,
      sandboxRestartRequired: false,
      updatedAt: "2026-12-06T00:05:00Z",
      createdAt: "2026-12-06T00:00:00Z",
      modelId: "gpt-5.4",
      thinkingLevel: "high",
      permissionMode: "workspace-write",
    });
    const stores = createTestStores({ regenerateSessionTitle });
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-06T00:00:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Привет! При добавлении файла у меня залипает подпись добавить материалы.",
        },
      },
    ]);
    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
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

      // Enabling autoRenameEnabled on the owning node exposes the action.
      stores.shell.nodes = {
        ...stores.shell.nodes,
        "node-local": {
          ...stores.shell.nodes["node-local"]!,
          autoRenameEnabled: true,
        },
      };
      await flushAll();

      const regenBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-regenerate-title-btn"]',
      );
      expect(regenBtn).not.toBeNull();
      regenBtn!.click();
      await flushAll();

      expect(regenerateSessionTitle).toHaveBeenCalledWith("node-local", "sess-1");
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();
      // Unordered HTTP responses do not overwrite authoritative WS session state directly.
      expect(stores.session.session?.title).toBe(
        "Verify draft persistence with a deliberately long conversation title",
      );
    } finally {
      unmount(component);
    }
  });

  it("renders FeedPlanStrip on a single desktop line with non-truncating counter, blocked count, and +M parallel active pill", () => {
    const plan: XRayPlan = {
      streamId: "stream-root",
      explanation: "Release plan",
      turnId: "turn-1",
      seq: 5,
      updatedAt: "2026-12-06T00:00:00Z",
      isFromPreviousTurn: false,
      totalCount: 6,
      completedCount: 1,
      cancelledCount: 1,
      closedCount: 2,
      inProgressEntry: {
        index: 2,
        stepId: "p2",
        text: "Very long active step description that should be the only truncating element",
        status: "in_progress",
      },
      entries: [
        { index: 0, stepId: "p1", text: "Done", status: "completed" },
        { index: 1, stepId: "p0", text: "Skipped", status: "cancelled" },
        {
          index: 2,
          stepId: "p2",
          text: "Very long active step description that should be the only truncating element",
          status: "in_progress",
        },
        { index: 3, stepId: "p3", text: "Parallel active A", status: "in_progress" },
        { index: 4, stepId: "p4", text: "Parallel active B", status: "in_progress" },
        { index: 5, stepId: "p5", text: "Blocked step", status: "blocked" as never },
      ],
    };

    const comp = mount(FeedPlanStrip, {
      target: host,
      props: { plan },
    });

    try {
      flushSync();
      const strip = host.querySelector<HTMLElement>('[data-testid="feed-plan-strip"]')!;
      expect(strip).not.toBeNull();
      expect(strip.className).toContain("sm:flex-nowrap");

      const counter = host.querySelector<HTMLElement>('[data-testid="feed-plan-counter"]')!;
      expect(counter.textContent?.trim()).toBe("2/6");
      expect(counter.className).toContain("shrink-0");

      const blocked = host.querySelector<HTMLElement>('[data-testid="feed-plan-blocked-count"]')!;
      expect(blocked.textContent?.trim()).toBe("· Заблокировано 1");
      expect(blocked.className).toContain("shrink-0");

      const current = host.querySelector<HTMLElement>('[data-testid="feed-plan-current"]')!;
      expect(current.className).toContain("min-w-0");
      expect(current.className).toContain("truncate");

      const extra = host.querySelector<HTMLElement>('[data-testid="feed-plan-extra-active"]')!;
      expect(extra.textContent?.trim()).toBe("+2");
      expect(extra.className).toContain("shrink-0");
    } finally {
      unmount(comp);
    }

    // Priority fallback: pending before blocked, then blocked, then hidden when all closed.
    const pendingComp = mount(FeedPlanStrip, {
      target: host,
      props: {
        plan: {
          ...plan,
          inProgressEntry: null,
          entries: [
            { index: 0, stepId: "p1", text: "Done", status: "completed" },
            { index: 1, stepId: "p2", text: "Next pending step", status: "pending" },
            { index: 2, stepId: "p3", text: "Blocked step", status: "blocked" as never },
          ],
          totalCount: 3,
          completedCount: 1,
          cancelledCount: 0,
          closedCount: 1,
        },
      },
    });
    try {
      flushSync();
      expect(host.querySelector('[data-testid="feed-plan-label"]')?.textContent?.trim()).toBe("Далее");
      expect(host.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Next pending step");
      expect(host.querySelector('[data-testid="feed-plan-extra-active"]')).toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-blocked-count"]')?.textContent?.trim()).toBe("· Заблокировано 1");
    } finally {
      unmount(pendingComp);
    }

    const blockedOnlyComp = mount(FeedPlanStrip, {
      target: host,
      props: {
        plan: {
          ...plan,
          inProgressEntry: null,
          entries: [
            { index: 0, stepId: "p1", text: "Done", status: "completed" },
            { index: 1, stepId: "p2", text: "Blocked step only", status: "blocked" as never },
          ],
          totalCount: 2,
          completedCount: 1,
          cancelledCount: 0,
          closedCount: 1,
        },
      },
    });
    try {
      flushSync();
      expect(host.querySelector('[data-testid="feed-plan-label"]')?.textContent?.trim()).toBe("Заблокировано");
      expect(host.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Blocked step only");
    } finally {
      unmount(blockedOnlyComp);
    }

    const closedComp = mount(FeedPlanStrip, {
      target: host,
      props: {
        plan: {
          ...plan,
          inProgressEntry: null,
          entries: [
            { index: 0, stepId: "p1", text: "Done", status: "completed" },
            { index: 1, stepId: "p2", text: "Cancelled", status: "cancelled" },
          ],
          totalCount: 2,
          completedCount: 1,
          cancelledCount: 1,
          closedCount: 2,
        },
      },
    });
    try {
      flushSync();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();
    } finally {
      unmount(closedComp);
    }
  });

  it("avoids duplicate task badges during right panel close and routes Cmd+F into subagent history with focus restore", async () => {
    const stores = createTestStores();
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-sub-1",
        turnId: "turn-sub-1",
        createdAt: "2026-12-06T00:00:00Z",
        payload: { kind: "message", role: "assistant", text: "Subagent needle match" },
      },
    ]);
    stores.session.projects = [
      {
        bindingId: "b-1",
        name: "zavod",
        canonicalPath: "/srv/zavod",
        kind: "worktree",
        agentKitTaskRef: "WEB-47",
        addedAt: "2026-12-06T00:00:00Z",
      },
    ];
    stores.session.streams = [
      ...stores.session.streams,
      {
        id: "stream-sub-1",
        sessionId: "sess-1",
        role: "subagent",
        title: "Investigator",
        harness: "codex",
        status: "running",
        startedAt: "2026-12-06T00:00:00Z",
      },
    ];

    const layout = new LayoutStore({ viewportWidth: 1400, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    try {
      await flushAll();
      expect(host.querySelector('[data-testid="inspector-task-badge"]')).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')?.textContent?.trim()).toBe("WEB-47");

      // Toggling Zen mode keeps header-task-badge cleanly in place without duplication
      layout.closeRight();
      await flushAll();
      expect(host.querySelector('[data-testid="inspector-task-badge"]')).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')?.textContent?.trim()).toBe("WEB-47");

      // Reopen floating details, open subagent drawer from Agents dock popover, focus back button,
      // press Cmd+F -> opens subagent search, Esc closes search first and restores prior focus
      layout.openRight();
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!.click();
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-popover"] [data-testid="agent-row"]')!.click();
      await flushAll();

      const drawer = document.body.querySelector<HTMLElement>('[data-testid="subagent-drawer"]')!;
      expect(drawer).not.toBeNull();
      const backBtn = drawer.querySelector<HTMLButtonElement>('[data-testid="subagent-back-btn"]')!;
      backBtn.focus();
      expect(document.activeElement).toBe(backBtn);

      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      const subSearch = drawer.querySelector<HTMLInputElement>('[data-testid="subagent-search-input"]');
      expect(subSearch).not.toBeNull();
      expect(document.activeElement).toBe(subSearch);
      expect(host.querySelector('[data-testid="session-search-bar"]')).toBeNull();

      subSearch!.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(drawer.querySelector('[data-testid="subagent-search-input"]')).toBeNull();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();
      expect(document.activeElement).toBe(backBtn);
    } finally {
      unmount(component);
    }
  });
});
