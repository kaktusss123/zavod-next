import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type { Stream, StreamEvent } from "../../../gen/client.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
} from "../../__tests__/shellFixtures.js";

function makeSubagent(overrides: Partial<Stream> & { id: string }): Stream {
  return {
    sessionId: "sess-1",
    role: "subagent",
    title: "Reviewer",
    harness: "codex",
    status: "completed",
    startedAt: "2026-12-10T10:00:00Z",
    finishedAt: "2026-12-10T10:01:30Z",
    ...overrides,
  };
}

describe("FloatingDetails, SubagentDrawer, Zen mode, and icon-only sidebar footer", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("switches cleanly between floating (1728 centered, 1440 shifted), Zen mode, compact overlay (1180), full width, phone (390), and draft", async () => {
    const stores = createTestStores({
      inspectWorkspace: async () => ({
        sessionDir: "/tmp/s",
        sandboxRestartRequired: false,
        projects: [
          {
            project: {
              bindingId: "b-1",
              name: "zavod-next",
              canonicalPath: "/work/zavod-next",
              kind: "repo",
              addedAt: "2026-12-10T10:00:00Z",
              agentKitTaskRef: "FEAT-77",
            },
            branch: "feat/floating",
            dirty: true,
            stagedCount: 0,
            unstagedCount: 2,
            untrackedCount: 0,
            headSha: "abcdef1234567",
          },
        ],
      }),
    });

    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: { kind: "message", role: "user", text: "Implement floating details" },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:02Z",
        payload: {
          kind: "plan",
          entries: [
            { stepId: "s1", text: "Wire LayoutStore", status: "completed" },
            { stepId: "s2", text: "Build FloatingDetails", status: "in_progress" },
            { stepId: "s3", text: "Verify visually", status: "pending" },
          ],
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:03Z",
        payload: {
          kind: "turn",
          status: "completed",
          usage: {
            contextUsed: 136_000,
            contextLimit: 200_000,
            inputTokens: 40_000,
            outputTokens: 6_000,
            costUsd: 0.42,
            usageScope: "session",
          },
        },
      },
    ];

    const layout = new LayoutStore({ viewportWidth: 1728, scrollbarWidth: 0, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Draft at 1728px: nothing floats on the right and details toggle is hidden
      const shell = host.querySelector<HTMLElement>('[data-testid="app-shell"]')!;
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(host.querySelector('[data-testid="details-toggle-btn"]')).toBeNull();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("0px");

      // Activate session at 1728px: floating details visible, optically centered (shift = 0)
      activateSession(stores, events);
      stores.session.projects = [
        {
          bindingId: "b-1",
          name: "zavod-next",
          canonicalPath: "/work/zavod-next",
          kind: "repo",
          addedAt: "2026-12-10T10:00:00Z",
          agentKitTaskRef: "FEAT-77",
        },
      ];
      await flushAll();

      expect(shell.dataset.detailsMode).toBe("floating");
      expect(host.querySelector('[data-testid="floating-details"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="floating-dock"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="pinned-right-pane"]')).toBeNull();
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("832px");
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("0px");
      // Floating Plan card hides FeedPlanStrip above composer to avoid duplication
      expect(host.querySelector('[data-testid="work-plan-section"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')).toBeNull();

      // 1440px: asymmetric shift balances gutters without shrinking 832px reading column
      layout.setViewportWidth(1440);
      await flushAll();
      expect(shell.dataset.detailsMode).toBe("floating");
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("832px");
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");
      expect(shell.style.getPropertyValue("--zavod-float-right-extra")).toBe("280px");

      // Zen mode (click header details-toggle-btn): hides ALL floating cards + dock, re-centers with zero reflow, restores FeedPlanStrip
      const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')!;
      expect(toggleBtn.getAttribute("aria-label")).toBe("Скрыть детали сессии");
      toggleBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(host.querySelector('[data-testid="floating-dock"]')).toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')?.textContent?.trim()).toBe("FEAT-77");
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("832px");
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("0px");
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).not.toBeNull();
      expect(toggleBtn.getAttribute("aria-label")).toBe("Показать детали сессии");
      expect(document.activeElement).toBe(toggleBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Re-exit Zen mode
      toggleBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-details"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="header-task-badge"]')).toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();

      // feedColumnWidth === "full" at 1440px: never floats over full-width feed; uses right overlay drawer
      stores.preferences.setFeedColumnWidth("full");
      await flushAll();
      expect(shell.dataset.detailsMode).toBe("side");
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).not.toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')!.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="right-drawer"]')).not.toBeNull();
      layout.closeOverlay();
      stores.preferences.setFeedColumnWidth("normal");
      await flushAll();

      // Compact desktop (1180px): overlay drawer fallback, never floats over text
      layout.setViewportWidth(1180);
      await flushAll();
      expect(shell.dataset.detailsMode).toBe("side");
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).not.toBeNull();

      // Phone (390px): bottom sheet fallback
      layout.setViewportWidth(390);
      await flushAll();
      expect(shell.dataset.detailsMode).toBe("sheet");
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("orders cards Проекты -> План -> Активные агенты, supports Plan collapse, omits manual PR/MR button, and wires Command Palette link action", async () => {
    const setSessionChangeRequestLink = vi.fn().mockResolvedValue({ changeRequests: [] });
    const stores = createTestStores({
      setSessionChangeRequestLink,
      inspectWorkspace: async () => ({
        sessionDir: "/tmp/s",
        sandboxRestartRequired: false,
        projects: [
          {
            project: {
              bindingId: "b-1",
              name: "zavod-next",
              canonicalPath: "/work/zavod-next",
              kind: "repo",
              addedAt: "2026-12-10T10:00:00Z",
            },
            branch: "main",
            dirty: false,
            stagedCount: 0,
            unstagedCount: 0,
            untrackedCount: 0,
          },
        ],
      }),
    });

    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: {
          kind: "plan",
          entries: [
            { stepId: "s1", text: "Step one", status: "completed" },
            { stepId: "s2", text: "Step two", status: "in_progress" },
          ],
        },
      },
    ]);
    stores.session.projects = [
      {
        bindingId: "b-1",
        name: "zavod-next",
        canonicalPath: "/work/zavod-next",
        kind: "repo",
        addedAt: "2026-12-10T10:00:00Z",
      },
    ];
    stores.session.streams = [
      makeRootStream(),
      makeSubagent({ id: "sub-active", title: "Live Worker", status: "running", finishedAt: undefined }),
      makeSubagent({ id: "sub-done", title: "Finished Worker", status: "completed" }),
    ];

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Exact vertical order: Проекты -> План -> Активные агенты
      const titles = Array.from(
        host.querySelectorAll('#zavod-details [data-testid="workspace-scroll-list"] .zavod-rl-sec-title'),
      ).map((el) => el.textContent?.trim());
      expect(titles).toEqual(["Проекты", "План", "Активные агенты"]);

      // Manual PR/MR link button is removed from Projects card
      expect(host.querySelector('[data-testid="workspace-crq-link-btn"]')).toBeNull();

      // Plan header collapses step list while preserving title, counter, and segmented bar
      const collapseBtn = host.querySelector<HTMLButtonElement>('[data-testid="work-plan-collapse-btn"]')!;
      expect(collapseBtn.getAttribute("aria-expanded")).toBe("true");
      expect(host.querySelectorAll("[data-work-plan-step]")).toHaveLength(2);

      collapseBtn.click();
      await flushAll();
      expect(collapseBtn.getAttribute("aria-expanded")).toBe("false");
      expect(host.querySelector('[data-testid="work-plan-counter"]')?.textContent?.trim()).toBe("1/2");
      expect(host.querySelectorAll("[data-work-plan-tick]")).toHaveLength(2);
      expect(host.querySelectorAll("[data-work-plan-step]")).toHaveLength(0);

      // Clicking a segment tick while collapsed auto-expands the step list
      host.querySelector<HTMLButtonElement>('[data-work-plan-tick="1"]')!.click();
      await flushAll();
      expect(collapseBtn.getAttribute("aria-expanded")).toBe("true");
      expect(host.querySelectorAll("[data-work-plan-step]")).toHaveLength(2);

      // Активные агенты card exposes "Все N" trigger opening floating Agents popover
      const allAgentsBtn = host.querySelector<HTMLButtonElement>('[data-testid="work-all-agents-btn"]')!;
      expect(allAgentsBtn.textContent?.replace(/\s+/g, " ").trim()).toBe("Все 2");
      allAgentsBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).not.toBeNull();

      // Escape closes popover and restores focus to triggering control without tooltip
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).toBeNull();
      expect(document.activeElement).toBe(allAgentsBtn);

      // Command Palette surfaces "Связать PR или MR с сессией" when session is writable
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      const linkCmd = document.body.querySelector<HTMLButtonElement>(
        '[data-palette-command="link_change_request"] button[role="option"]',
      );
      expect(linkCmd?.textContent).toContain("Связать PR или MR с сессией");
      linkCmd!.click();
      await flushAll();
      expect(document.body.querySelector('[role="dialog"] input[type="url"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("renders Context ring states (normal, >90% danger, unknown limit dashed '—', stale dimmed) and mutually exclusive popovers with focus restore", async () => {
    const stores = createTestStores();
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: {
          kind: "turn",
          status: "completed",
          usage: {
            contextUsed: 180_200,
            contextLimit: 200_000, // 90.1% -> unrounded > 90% danger!
            inputTokens: 120_000,
            outputTokens: 10_000,
            costUsd: 1.35,
            usageScope: "session",
          },
        },
      },
    ]);
    stores.session.streams = [
      makeRootStream(),
      makeSubagent({ id: "sub-fail", title: "Security check", status: "failed" }),
    ];

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Agents dock pill shows red error dot when no active runs and a finished run failed
      const agentsBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!;
      expect(agentsBtn.dataset.agentsStatus).toBe("error");
      expect(host.querySelector<HTMLElement>('[data-testid="floating-agents-dot"]')?.dataset.status).toBe("error");

      // Usage ring shows >90% danger band with red text, cost NOT permanently shown beside ring
      const usageBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-usage-btn"]')!;
      expect(usageBtn.dataset.contextKnown).toBe("true");
      expect(usageBtn.dataset.contextBand).toBe("danger");
      expect(usageBtn.textContent?.trim()).toBe("90%");
      expect(usageBtn.textContent).not.toContain("$1.35");
      expect(
        host.querySelector<HTMLElement>('[data-testid="floating-usage-percent"]')?.className,
      ).toContain("text-status-danger-text");

      // Mutual exclusivity: opening Usage popover, then Agents popover swaps cleanly
      usageBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-usage-popover"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="floating-usage-popover"]')?.textContent).toContain("$1.35");
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).toBeNull();

      agentsBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="floating-usage-popover"]')).toBeNull();

      // Outside pointerdown on dead canvas closes popover and restores focus to trigger
      host.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).toBeNull();
      expect(document.activeElement).toBe(agentsBtn);

      // Unknown context limit (only tokens/cost): dashed track + '—' (never fake '0%')
      stores.session.events = [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-10T10:00:01Z",
          payload: {
            kind: "turn",
            status: "completed",
            usage: {
              inputTokens: 12_000,
              outputTokens: 3_000,
              costUsd: 0.18,
              usageScope: "turn",
            },
          },
        },
      ];
      await flushAll();
      expect(usageBtn.dataset.contextKnown).toBe("false");
      expect(host.querySelector('[data-testid="floating-usage-dashed-track"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="floating-usage-percent"]')?.textContent?.trim()).toBe("—");

      // Offline / stale dims context ring
      stores.session.subscriptionError = "node_offline";
      await flushAll();
      expect(usageBtn.dataset.contextStale).toBe("true");
      expect(usageBtn.classList.contains("is-stale")).toBe(true);
    } finally {
      unmount(component);
    }
  });

  it("updates Context ring live during an active turn on compaction and context events", async () => {
    const stores = createTestStores();
    const initial: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: {
          kind: "turn",
          status: "completed",
          usage: {
            contextUsed: 244_867,
            contextLimit: 258_400,
            inputTokens: 120_000,
            outputTokens: 10_000,
            usageScope: "turn",
          },
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-2",
        createdAt: "2026-12-10T10:00:02Z",
        payload: { kind: "turn", status: "started" },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-2",
        createdAt: "2026-12-10T10:00:03Z",
        payload: { kind: "compaction", phase: "started", tokensBefore: 244_867 },
      },
    ];
    activateSession(stores, initial);

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const usageBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-usage-btn"]')!;
      expect(usageBtn.dataset.contextBand).toBe("danger");
      expect(usageBtn.dataset.contextCompacting).toBe("true");
      expect(usageBtn.textContent?.trim()).toBe("95%");

      // Compaction completes mid-turn with estimatedTokensAfter (Pi path) -> drops immediately with ≈
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 4,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-2",
          createdAt: "2026-12-10T10:00:04Z",
          payload: {
            kind: "compaction",
            phase: "completed",
            tokensBefore: 244_867,
            estimatedTokensAfter: 48_477,
          },
        },
      ];
      await flushAll();
      expect(usageBtn.dataset.contextCompacting).toBeUndefined();
      expect(usageBtn.dataset.contextEstimated).toBe("true");
      expect(usageBtn.dataset.contextBand).toBe("normal");
      expect(usageBtn.dataset.contextStale).toBe("false");
      expect(usageBtn.textContent?.trim()).toBe("≈19%");

      // Live context event arrives mid-turn -> replaces estimate with exact measurement
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 5,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-2",
          createdAt: "2026-12-10T10:00:05Z",
          payload: {
            kind: "context",
            contextUsed: 64_600,
            contextLimit: 258_400,
          },
        },
      ];
      await flushAll();
      expect(usageBtn.dataset.contextEstimated).toBeUndefined();
      expect(usageBtn.dataset.contextBand).toBe("normal");
      expect(usageBtn.textContent?.trim()).toBe("25%");
    } finally {
      unmount(component);
    }
  });

  it("opens SubagentDrawer from Agents popover, preserves '← Все запуски', and closes scoped search before drawer on Escape", async () => {
    const stores = createTestStores();
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "sub-1",
        turnId: "t-sub-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: { kind: "message", role: "assistant", text: "**PASS — looks solid**\nAlpha token found." },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "sub-1",
        turnId: "t-sub-1",
        createdAt: "2026-12-10T10:00:02Z",
        payload: { kind: "turn", status: "completed" },
      },
    ]);
    stores.session.streams = [
      makeRootStream(),
      makeSubagent({ id: "sub-1", title: "Code Reviewer", status: "completed" }),
      makeSubagent({ id: "sub-2", title: "Test Runner", status: "running", finishedAt: undefined }),
    ];

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Active dot is green when at least one subagent is running
      const agentsBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!;
      expect(agentsBtn.dataset.agentsStatus).toBe("active");

      agentsBtn.click();
      await flushAll();
      const dock = host.querySelector<HTMLElement>('[data-testid="floating-dock"]')!;
      const popover = host.querySelector<HTMLElement>('[data-testid="floating-agents-popover"]')!;
      // Popover follows dock in DOM order and receives focus on open so Tab steps straight into it
      expect(
        Boolean(dock.compareDocumentPosition(popover) & Node.DOCUMENT_POSITION_FOLLOWING),
      ).toBe(true);
      expect(popover.contains(document.activeElement)).toBe(true);
      expect(popover.querySelector('[data-testid="agents-active-group"]')?.textContent).toContain("Test Runner");
      expect(popover.querySelector('[data-testid="agents-finished-group"]')?.textContent).toContain("PASS");

      // Clicking finished agent row (focused inside popover before unmount) closes popover and opens SubagentDrawer directly on sub-1
      const finishedRow = popover.querySelector<HTMLButtonElement>('[data-stream-id="sub-1"]')!;
      finishedRow.focus();
      finishedRow.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).toBeNull();
      const drawer = document.body.querySelector<HTMLElement>('[data-testid="subagent-drawer"]')!;
      expect(drawer).not.toBeNull();
      expect(stores.session.selectedSubagentStreamId).toBe("sub-1");

      // Open scoped search via Cmd+F, move focus off input to toggle button, press Escape -> closes search FIRST, keeps drawer open
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(drawer.querySelector('[data-testid="subagent-search-input"]')).not.toBeNull();
      const searchToggle = drawer.querySelector<HTMLButtonElement>('[data-testid="subagent-search-toggle"]')!;
      searchToggle.focus();
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();
      expect(drawer.querySelector('[data-testid="subagent-search-input"]')).toBeNull();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();

      // Clicking "← Все запуски" switches to runs list inside SubagentDrawer without closing the drawer
      drawer.querySelector<HTMLButtonElement>('[data-testid="subagent-back-btn"]')!.click();
      await flushAll();
      expect(stores.session.selectedSubagentStreamId).toBeNull();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();
      expect(drawer.querySelector('[data-testid="agents-list"]')).not.toBeNull();

      // Cmd+F while viewing "← Все запуски" inside modal SubagentDrawer must NOT leak to SessionSearchBar behind it
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(host.querySelector('[data-testid="session-search-bar"]')).toBeNull();

      // Second Escape closes SubagentDrawer and restores focus to floating-agents-btn without tooltip
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(agentsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("renders taller left sidebar footer with icon-only Settings & Updates grouped on left and blue dot when update available", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"]!,
      supportsUpdates: true,
    };
    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const footer = host.querySelector<HTMLElement>('[data-testid="sidebar-nodes-footer"]')!;
      const leftGroup = footer.querySelector<HTMLElement>('[data-testid="sidebar-footer-actions"]')!;
      const rightSlot = footer.querySelector<HTMLElement>('[data-testid="sidebar-footer-right"]')!;
      const settingsBtn = leftGroup.querySelector<HTMLButtonElement>('[data-testid="sidebar-settings-btn"]')!;
      const updatesBtn = leftGroup.querySelector<HTMLButtonElement>('[data-testid="sidebar-updates-btn"]')!;

      expect(leftGroup).not.toBeNull();
      expect(rightSlot).not.toBeNull();
      expect(settingsBtn.textContent?.trim()).toBe("");
      expect(settingsBtn.getAttribute("aria-label")).toBe("Настройки");
      expect(updatesBtn.textContent?.trim()).toBe("");
      // Updates button sits immediately after Settings inside left group
      expect(
        Boolean(settingsBtn.compareDocumentPosition(updatesBtn) & Node.DOCUMENT_POSITION_FOLLOWING),
      ).toBe(true);
      expect(updatesBtn.querySelector('[data-testid="sidebar-updates-dot"]')).toBeNull();

      // Available update highlights Updates button and shows subtle blue dot
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: {
          channel: "stable",
          state: "available",
          canSelfUpdate: true,
          current: { version: "0.1.0", commit: "1111111", os: "darwin", arch: "arm64" },
          activity: {
            runningSessions: 0,
            waitingInputSessions: 0,
            otherBlockingSessions: 0,
          },
          available: { version: "0.2.0", tag: "v0.2.0", commit: "2222222", isDowngrade: false },
        },
      });
      await flushAll();
      expect(updatesBtn.dataset.hasUpdate).toBe("true");
      expect(updatesBtn.querySelector('[data-testid="sidebar-updates-dot"]')).not.toBeNull();

      // Phone mode applies 44x44 touch sizing class
      layout.setViewportWidth(390);
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      const phoneSettings = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="left-drawer"] [data-testid="sidebar-settings-btn"]',
      )!;
      const phoneUpdates = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="left-drawer"] [data-testid="sidebar-updates-btn"]',
      )!;
      expect(phoneSettings.classList.contains("is-phone")).toBe(true);
      expect(phoneUpdates.classList.contains("is-phone")).toBe(true);
    } finally {
      unmount(component);
    }
  });

  it("restores focus cleanly when an active agent finishes while SubagentDrawer is open and keeps SubagentDrawer mutually exclusive with ChangesTab", async () => {
    const stores = createTestStores({
      inspectWorkspace: async () => ({
        sessionDir: "/tmp/s",
        sandboxRestartRequired: false,
        projects: [
          {
            project: {
              bindingId: "b-1",
              name: "zavod-next",
              canonicalPath: "/work/zavod-next",
              kind: "repo",
              addedAt: "2026-12-10T10:00:00Z",
            },
            branch: "main",
            dirty: true,
            stagedCount: 0,
            unstagedCount: 1,
            untrackedCount: 0,
            headSha: "abcdef1234567",
          },
        ],
      }),
      getLocalDiff: async () => ({
        files: [
          {
            projectName: "zavod-next",
            path: "src/app.ts",
            status: "modified",
            staged: false,
            additions: 2,
            deletions: 1,
            binary: false,
            truncated: false,
            patch: "@@ -1 +1 @@\n-a\n+b",
          },
        ],
        truncated: false,
      }),
    });
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: { kind: "message", role: "user", text: "Check active agents and changes" },
      },
    ]);
    stores.session.projects = [
      {
        bindingId: "b-1",
        name: "zavod-next",
        canonicalPath: "/work/zavod-next",
        kind: "repo",
        addedAt: "2026-12-10T10:00:00Z",
      },
    ];
    stores.session.streams = [
      makeRootStream(),
      makeSubagent({ id: "sub-live", title: "Live Worker", status: "running", finishedAt: undefined }),
    ];

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Open SubagentDrawer from the active-agent row in WorkspaceTab
      const activeRow = host.querySelector<HTMLButtonElement>(
        '#zavod-details [data-testid="work-running-agent-row"]',
      )!;
      expect(activeRow).not.toBeNull();
      activeRow.focus();
      activeRow.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();

      // Active agent finishes while SubagentDrawer is open -> row unmounts from WorkspaceTab
      stores.session.streams = [
        makeRootStream(),
        makeSubagent({ id: "sub-live", title: "Live Worker", status: "completed" }),
      ];
      await flushAll();
      expect(activeRow.isConnected).toBe(false);

      // Closing SubagentDrawer falls back to floating-agents-btn without tooltip
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();
      const agentsBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!;
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(agentsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Mutual exclusion: open ChangesTab, then open SubagentDrawer -> ChangesTab closes
      host.querySelector<HTMLButtonElement>('[data-testid="workspace-open-changes-btn"]')!.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).toBeNull();

      stores.session.selectSubagent("sub-live");
      await flushAll();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();
      expect(document.body.querySelector('[data-testid="changes-overlay"]')).toBeNull();

      // Opening ChangesTab while SubagentDrawer is open closes SubagentDrawer and clears selection
      host.querySelector<HTMLButtonElement>('[data-testid="workspace-open-changes-btn"]')!.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).toBeNull();
      expect(stores.session.selectedSubagentStreamId).toBeNull();
      const changesStepState = window.history.state;
      const changesStepHref = window.location.href;

      // Close ChangesTab, advance history with Command Palette, reopen SubagentDrawer,
      // then simulate browser Back (popstate -> onRestoreStep) to restore ChangesTab
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="changes-overlay"]')).toBeNull();

      window.dispatchEvent(new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();

      stores.session.selectSubagent("sub-live");
      await flushAll();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).not.toBeNull();

      window.history.replaceState(changesStepState, "", changesStepHref);
      window.dispatchEvent(new PopStateEvent("popstate"));
      await flushAll();
      expect(document.body.querySelector('[data-testid="changes-overlay"]')).not.toBeNull();
      expect(document.body.querySelector('[data-testid="subagent-drawer"]')).toBeNull();
      expect(stores.session.selectedSubagentStreamId).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("closes dock popovers on Cmd+F so Escape closes SessionSearchBar without hijacking focus back to dock", async () => {
    const stores = createTestStores();
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: { kind: "message", role: "user", text: "Searchable message text" },
      },
    ]);
    stores.session.streams = [
      makeRootStream(),
      makeSubagent({ id: "sub-1", title: "Worker", status: "completed" }),
    ];

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const agentsBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!;
      agentsBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).not.toBeNull();

      // Cmd+F closes the dock popover and opens SessionSearchBar
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(host.querySelector('[data-testid="floating-agents-popover"]')).toBeNull();
      const searchInput = host.querySelector<HTMLInputElement>('[data-testid="session-search-input"]')!;
      expect(searchInput).not.toBeNull();
      expect(document.activeElement).toBe(searchInput);

      // Escape closes SessionSearchBar and returns focus to composer without hijacking back to dock
      searchInput.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(host.querySelector('[data-testid="session-search-bar"]')).toBeNull();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      expect(document.activeElement).toBe(textarea);
      expect(document.activeElement).not.toBe(agentsBtn);
    } finally {
      unmount(component);
    }
  });

  it("recovers focus to details-toggle-btn across canFloatDetails transitions (1365<->1180, normal<->full) and guards right overlay drawer in full mode", async () => {
    const stopSpy = vi.fn().mockResolvedValue({ ok: true });
    const stores = createTestStores({
      stopSession: stopSpy,
    });
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-10T10:00:01Z",
        payload: { kind: "turn", status: "started" },
      },
    ]);
    stores.session.session = {
      ...stores.session.session!,
      status: "running",
    };
    stores.session.streams = [
      makeRootStream(),
      makeSubagent({ id: "sub-1", title: "Worker", status: "completed" }),
    ];

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const detailsBtn = host.querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')!;

      // 1365 -> 1180 while focused inside floating-details recovers to details-toggle-btn without tooltip
      const agentsBtn = host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!;
      agentsBtn.focus();
      expect(document.activeElement).toBe(agentsBtn);
      layout.setViewportWidth(1180);
      await flushAll();
      expect(document.activeElement).toBe(detailsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // 1180 -> 1365 while right-drawer is open & focused recovers to details-toggle-btn without tooltip
      detailsBtn.click();
      await flushAll();
      const rightDrawer1180 = document.body.querySelector<HTMLElement>('[data-testid="right-drawer"]')!;
      expect(rightDrawer1180).not.toBeNull();
      expect(rightDrawer1180.contains(document.activeElement)).toBe(true);
      layout.setViewportWidth(1365);
      await flushAll();
      expect(document.body.querySelector('[data-testid="right-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(detailsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // 1440 normal -> full while focused inside floating-details recovers to details-toggle-btn without tooltip
      layout.setViewportWidth(1440);
      await flushAll();
      const agentsBtn1440 = host.querySelector<HTMLButtonElement>('[data-testid="floating-agents-btn"]')!;
      agentsBtn1440.focus();
      expect(document.activeElement).toBe(agentsBtn1440);
      stores.preferences.setFeedColumnWidth("full");
      await flushAll();
      expect(document.activeElement).toBe(detailsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // In full mode on desktop (isPinned === true, isOverlay === false), opening right-drawer sets hasOpenOverlayDrawer,
      // blocks Cmd+. stop shortcut, and stops disappearing permission dialogs from stealing focus to the composer
      stores.session.dialogs = [
        {
          requestId: "perm-full-1",
          sessionId: "sess-1",
          streamId: "stream-root",
          kind: "confirm",
          schemaJson: {
            type: "object",
            required: ["decision"],
            properties: {
              decision: {
                anyOf: [
                  { const: "accept", "x-zavod-option": { kind: "allow_once" } },
                  { const: "decline", "x-zavod-option": { kind: "deny_once" } },
                ],
              },
            },
            "x-zavod-permission": {
              command: "git status",
              summary: "Allow git status?",
            },
          },
          payloadJson: { availableDecisions: ["accept", "decline"] },
          state: "pending",
          createdAt: "2026-12-10T10:00:02Z",
        },
      ];
      await flushAll();

      detailsBtn.click();
      await flushAll();
      const rightDrawerFull = document.body.querySelector<HTMLElement>('[data-testid="right-drawer"]')!;
      expect(rightDrawerFull).not.toBeNull();
      expect(layout.isPinned).toBe(true);
      expect(layout.isOverlay).toBe(false);
      expect(layout.overlayPanel).toBe("right");
      expect(layout.hasOpenOverlayDrawer).toBe(true);

      (document.activeElement as HTMLElement | null)?.blur?.();
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: ".", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(stopSpy).not.toHaveBeenCalled();

      // Permission disappears while right-drawer is open in full mode -> must NOT steal focus into composer
      const composerTextarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      stores.session.dialogs = [];
      await flushAll();
      expect(document.activeElement).not.toBe(composerTextarea);

      // 1440 full -> normal while right-drawer is open & focused recovers to details-toggle-btn without tooltip
      const rightClose = rightDrawerFull.querySelector<HTMLButtonElement>('[data-testid="details-close-btn"]')!;
      rightClose.focus();
      expect(document.activeElement).toBe(rightClose);
      stores.preferences.setFeedColumnWidth("normal");
      await flushAll();
      expect(document.body.querySelector('[data-testid="right-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(detailsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps the floating column axis steady across draft, first send, session activation, session switching, and return to draft", async () => {
    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 1440, scrollbarWidth: 0, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const shell = host.querySelector<HTMLElement>('[data-testid="app-shell"]')!;

      // Empty draft at 1440px: right floating track is reserved on the shell axis, no floating cards rendered
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(host.querySelector('[data-testid="details-toggle-btn"]')).toBeNull();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");
      expect(shell.style.getPropertyValue("--zavod-float-right-extra")).toBe("280px");

      // Optimistic first send in flight: horizontal axis does not move
      stores.firstSend.setText("Launch new session");
      stores.firstSend.activity = "submitting";
      await flushAll();
      expect(host.querySelector('[data-testid="optimistic-first-send-feed"]')).not.toBeNull();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");
      expect(shell.style.getPropertyValue("--zavod-float-right-extra")).toBe("280px");

      // Session snapshot arrives: floating details appear in the reserved track with zero column shift
      stores.firstSend.activity = "idle";
      activateSession(stores, [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-10T10:00:01Z",
          payload: { kind: "message", role: "user", text: "Launch new session" },
        },
      ]);
      await flushAll();
      expect(host.querySelector('[data-testid="floating-details"]')).not.toBeNull();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");
      expect(shell.style.getPropertyValue("--zavod-float-right-extra")).toBe("280px");

      // Switching to another session (session === null while loading): axis stays locked at 140px
      stores.session.open("node-local", "sess-2");
      await flushAll();
      expect(stores.session.session).toBeNull();
      expect(host.querySelector('[data-testid="floating-details"]')).toBeNull();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");
      expect(shell.style.getPropertyValue("--zavod-float-right-extra")).toBe("280px");

      // Returning to draft: axis stays locked at 140px
      stores.session.close();
      await flushAll();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");

      // Header left-edge clearance respects layout.floatingShiftPx on draft too when sidebar is collapsed
      layout.setViewportWidth(1204);
      stores.preferences.setFeedColumnWidth("wide");
      layout.closeLeft();
      await flushAll();
      const headerTrack = host.querySelector<HTMLElement>(
        '[data-testid="center-header"] .zavod-column-track',
      )!;
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("140px");
      expect(headerTrack.style.paddingLeft).toBe("46px");

      // Only explicit Zen mode releases the horizontal shift
      layout.closeRight();
      await flushAll();
      expect(shell.style.getPropertyValue("--zavod-float-shift")).toBe("0px");
      expect(shell.style.getPropertyValue("--zavod-float-right-extra")).toBe("0px");
    } finally {
      unmount(component);
    }
  });
});
