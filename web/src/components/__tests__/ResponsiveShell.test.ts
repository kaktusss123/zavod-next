import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import appCss from "../../app.css?raw";
import {
  LEFT_DEFAULT_WIDTH,
  LayoutStore,
  RIGHT_DEFAULT_WIDTH,
} from "../../stores/layout.svelte.js";
import {
  installReadingGeometryMock,
  settleFrames,
} from "./readingFixtures.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

describe("Responsive shell, breakpoints, focus restoration, gestures, and composer continuity", () => {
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

  it("allows the shell to grow past the layout viewport and shrink for the keyboard", async () => {
    host.id = "app";
    const style = document.createElement("style");
    style.textContent = appCss;
    document.head.appendChild(style);
    const viewport = Object.assign(new EventTarget(), { height: 720 });
    vi.stubGlobal("visualViewport", viewport);
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const shell = host.querySelector<HTMLElement>('[data-testid="app-shell"]')!;
      // jsdom has no layout engine. Check the actual clipping rules and the
      // height fed into the shell as the browser bars and keyboard move.
      for (const ancestor of [document.documentElement, document.body, host]) {
        const css = getComputedStyle(ancestor);
        expect(css.overflow).toBe("hidden");
        expect(css.height).not.toBe("100%");
      }
      for (const height of [844, 355, 844, 720]) {
        viewport.height = height;
        viewport.dispatchEvent(new Event("resize"));
        await flushAll();
        expect(shell.style.getPropertyValue("--zavod-viewport-height")).toBe(`${height}px`);
      }
    } finally {
      unmount(component);
      vi.unstubAllGlobals();
      style.remove();
    }
  });

  it("enforces 1203/1204 and 960/961 transitions, bottom sheet swipe, and 44px phone controls", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({
      viewportWidth: 1204,
      scrollbarWidth: 6,
      storage: null,
    });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const shell = host.querySelector<HTMLElement>('[data-testid="app-shell"]')!;
      expect(shell.dataset.layoutMode).toBe("pinned");
      expect(shell.dataset.detailsMode).toBe("side");
      expect(host.querySelector('[data-testid="pinned-left-pane"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="pinned-right-pane"]')).not.toBeNull();
      expect(host.querySelectorAll("[title]").length).toBe(0);

      // 1203 -> overlay mode
      layout.setViewportWidth(1203);
      await flushAll();
      expect(shell.dataset.layoutMode).toBe("overlay");
      expect(host.querySelector('[data-testid="pinned-left-pane"]')).toBeNull();

      // 961 -> side overlay Details, icon not rotated
      layout.setViewportWidth(961);
      await flushAll();
      expect(shell.dataset.layoutMode).toBe("overlay");
      expect(shell.dataset.detailsMode).toBe("side");

      const detailsBtn961 = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      expect(detailsBtn961.querySelector("svg")?.getAttribute("data-rotate")).toBeNull();
      detailsBtn961.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="right-drawer"]')).not.toBeNull();
      expect(document.body.querySelector('[data-testid="details-sheet"]')).toBeNull();

      // 960 -> phone bottom sheet, icon rotated 90 deg, 44x44 controls (h-11 w-11 at 16px root)
      layout.setViewportWidth(960);
      await flushAll();
      expect(shell.dataset.layoutMode).toBe("phone");
      expect(shell.dataset.detailsMode).toBe("sheet");
      expect(document.body.querySelector('[data-testid="details-sheet"]')).not.toBeNull();
      expect(document.body.querySelector('[data-testid="right-drawer"]')).toBeNull();

      const detailsBtn960 = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      expect(detailsBtn960.querySelector("svg")?.getAttribute("data-rotate")).toBe("90");
      expect(detailsBtn960.className).toContain("h-11");
      expect(detailsBtn960.className).toContain("w-11");

      // Drag down on sheet handle closes bottom sheet without popping a tooltip
      const dragHandle = document.body.querySelector<HTMLElement>(
        '[data-testid="sheet-drag-handle"]',
      )!;
      dragHandle.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, clientX: 180, clientY: 300 }),
      );
      dragHandle.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 180, clientY: 420 }),
      );
      dragHandle.dispatchEvent(
        new MouseEvent("pointerup", { bubbles: true, clientX: 180, clientY: 420 }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="details-sheet"]')).toBeNull();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("restores focus to live toggle buttons on Escape at 961/1147 and on pinned keyboard toggles without tooltip", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 961, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Open Details at 961 -> focus enters close button without tooltip, Escape restores details-toggle-btn
      const detailsBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      detailsBtn.focus();
      detailsBtn.click();
      await flushAll();
      const rightDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="right-drawer"]',
      )!;
      expect(rightDrawer).not.toBeNull();
      const rightDrawerCloseBtn = rightDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="details-close-btn"]',
      )!;
      expect(document.activeElement).toBe(rightDrawerCloseBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      rightDrawer.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="right-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(detailsBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Open left drawer at 1147 -> focus enters collapse button without tooltip, Escape restores sidebar-open-btn
      layout.setViewportWidth(1147);
      await flushAll();
      const sidebarOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-open-btn"]',
      )!;
      sidebarOpenBtn.focus();
      sidebarOpenBtn.click();
      await flushAll();
      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(leftDrawer).not.toBeNull();
      const leftDrawerCloseBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-collapse-btn"]',
      )!;
      expect(document.activeElement).toBe(leftDrawerCloseBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      leftDrawer.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="left-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(sidebarOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Open bottom sheet at 960 -> focus enters close button without tooltip, Escape restores details-toggle-btn
      layout.setViewportWidth(960);
      await flushAll();
      const sheetOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      sheetOpenBtn.focus();
      sheetOpenBtn.click();
      await flushAll();
      const detailsSheet = document.body.querySelector<HTMLElement>(
        '[data-testid="details-sheet"]',
      )!;
      expect(detailsSheet).not.toBeNull();
      const sheetCloseBtn = detailsSheet.querySelector<HTMLButtonElement>(
        '[data-testid="details-close-btn"]',
      )!;
      expect(document.activeElement).toBe(sheetCloseBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      detailsSheet.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="details-sheet"]')).toBeNull();
      expect(document.activeElement).toBe(sheetOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Switch to pinned mode (1365) and toggle Details -> focus tracks close/open toggle without tooltip
      layout.setViewportWidth(1365);
      await flushAll();

      const pinnedCloseBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-close-btn"]',
      )!;
      pinnedCloseBtn.click();
      await flushAll();
      const pinnedOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="details-toggle-btn"]',
      )!;
      expect(document.activeElement).toBe(pinnedOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      pinnedOpenBtn.click();
      await flushAll();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="details-close-btn"]'),
      );
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Pinned left sidebar collapse/open also restores focus via DOM refs without tooltip
      const pinnedLeftCollapseBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-collapse-btn"]',
      )!;
      pinnedLeftCollapseBtn.click();
      await flushAll();
      const pinnedLeftOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-open-btn"]',
      )!;
      expect(document.activeElement).toBe(pinnedLeftOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      pinnedLeftOpenBtn.click();
      await flushAll();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="sidebar-collapse-btn"]'),
      );
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("resizes pinned panels, resets on double-click/Enter, and clears isResizing if handle unmounts at threshold", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 1400, storage: null });
    layout.openRight();

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const leftHandle = host.querySelector<HTMLElement>(
        '[data-testid="left-resize-handle"]',
      )!;
      leftHandle.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, button: 0, clientX: 272 }),
      );
      expect(layout.isResizing).toBe(true);
      leftHandle.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 324 }),
      );
      leftHandle.dispatchEvent(
        new MouseEvent("pointerup", { bubbles: true, clientX: 324 }),
      );
      await flushAll();
      expect(layout.leftWidth).toBe(324);
      expect(layout.isResizing).toBe(false);

      // Double-click resets to default width
      leftHandle.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
      await flushAll();
      expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);

      // Dropping below pinning threshold mid-drag must clear isResizing
      leftHandle.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, button: 0, clientX: 272 }),
      );
      expect(layout.isResizing).toBe(true);
      layout.setViewportWidth(1203);
      await flushAll();
      expect(layout.isResizing).toBe(false);

      // Keyboard resize + Enter reset on right handle
      layout.setViewportWidth(1400);
      await flushAll();
      const rightHandle = host.querySelector<HTMLElement>(
        '[data-testid="right-resize-handle"]',
      )!;
      rightHandle.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowLeft", shiftKey: true, bubbles: true }),
      );
      await flushAll();
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH + 24);

      rightHandle.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
      );
      await flushAll();
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    } finally {
      unmount(component);
    }
  });

  it("keeps composer centered on service session events and preserves textarea identity, focus, and selection when first real turn arrives", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({
      viewportWidth: 1365,
      scrollbarWidth: 6,
      storage: null,
    });
    layout.openRight();

    // Real newly created session already has a non-visible service session event
    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        createdAt: "2026-12-06T00:00:00Z",
        payload: {
          kind: "session",
          action: "updated",
        },
      },
    ]);

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const shell = host.querySelector<HTMLElement>('[data-testid="app-shell"]')!;
      const footerBefore = host.querySelector<HTMLElement>(
        '[data-testid="composer-footer"]',
      )!;
      expect(footerBefore.dataset.centered).toBe("true");
      expect(host.querySelector('[data-testid="stream-feed"]')).toBeNull();
      // Classic scrollbar width (6px) is reserved before history arrives so column edges never jump
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("663px");
      expect(shell.style.getPropertyValue("--zavod-scrollbar-reserve")).toBe("6px");

      // Focus textarea, enter draft, set selection range
      const textareaBefore = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textareaBefore.focus();
      stores.composer.setDraftText("node-local", "sess-1", "Keep this draft selected");
      await flushAll();
      textareaBefore.setSelectionRange(5, 15);

      // First visible turn arrives -> composer moves to bottom without remounting textarea
      stores.session.events = [
        ...stores.session.events,
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:02Z",
          payload: {
            kind: "turn",
            status: "completed",
          },
        },
      ];
      await flushAll();

      const footerAfter = host.querySelector<HTMLElement>(
        '[data-testid="composer-footer"]',
      )!;
      const textareaAfter = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;

      expect(footerAfter.dataset.centered).toBe("false");
      expect(host.querySelector('[data-testid="stream-feed"]')).not.toBeNull();
      expect(textareaAfter).toBe(textareaBefore);
      expect(document.activeElement).toBe(textareaBefore);
      expect(textareaAfter.selectionStart).toBe(5);
      expect(textareaAfter.selectionEnd).toBe(15);

      // Column width matches 1365 (663px) and stays constant when toggling pinned Details
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("663px");
      layout.closeRight();
      await flushAll();
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("663px");

      // Wide 2048px with both panels open caps reading/input column at 832px
      layout.setViewportWidth(2048);
      layout.openRight();
      await flushAll();
      expect(layout.centerWidth).toBe(1404);
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("832px");

      // Project selection remains accessible from the unified home draft form
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-new-session-btn"]')!
        .click();
      await flushAll();
      expect(
        host.querySelector<HTMLElement>('[data-testid="composer-footer"]')?.dataset
          .mode,
      ).toBe("draft");
      const projectsTrigger = host.querySelector<HTMLButtonElement>(
        '[data-testid="draft-projects"]',
      )!;
      expect(projectsTrigger).not.toBeNull();
      projectsTrigger.click();
      await flushAll();
      const projectsMenu = document.body.querySelector<HTMLElement>(
        '[data-testid="draft-projects-menu"]',
      )!;
      expect(projectsMenu).not.toBeNull();
      expect(
        projectsMenu.querySelector('input[aria-label="Поиск проекта по имени или пути"]'),
      ).not.toBeNull();
      projectsMenu.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[data-testid="draft-projects-menu"]')).toBeNull();
      expect(document.activeElement).toBe(projectsTrigger);
    } finally {
      unmount(component);
    }
  });

  it("shows a historical not_sent user message without deliveryAttemptId in the feed", async () => {
    const geometry = installReadingGeometryMock();
    const stores = createTestStores();
    const layout = new LayoutStore({
      viewportWidth: 1365,
      scrollbarWidth: 6,
      storage: null,
    });

    activateSession(stores, [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        createdAt: "2026-12-06T00:00:00Z",
        payload: {
          kind: "session",
          action: "updated",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        createdAt: "2026-12-06T00:00:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Failed historical send",
          deliveryState: "not_sent",
        },
      },
    ]);

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      await settleFrames();

      const footer = host.querySelector<HTMLElement>(
        '[data-testid="composer-footer"]',
      )!;
      expect(footer.dataset.centered).toBe("false");
      expect(host.querySelector('[data-testid="stream-feed"]')).not.toBeNull();

      const msgEl = host.querySelector<HTMLElement>('[data-message-id="msg-2"]')!;
      expect(msgEl).not.toBeNull();
      expect(msgEl.dataset.deliveryAttemptId).toBeUndefined();
      expect(msgEl.dataset.deliveryOutcome).toBe("not_sent");
      expect(msgEl.textContent).toContain("Failed historical send");

      const notice = msgEl.querySelector<HTMLElement>(
        '[data-delivery-notice="true"]',
      )!;
      expect(notice).not.toBeNull();
      expect(notice.getAttribute("role")).toBe("alert");
      expect(notice.textContent).toContain("Сообщение не принято");
    } finally {
      unmount(component);
      geometry.restore();
    }
  });

  it("keeps textarea focused and blocks duplicate Ctrl+Enter during in-flight first submission", async () => {
    const stores = createTestStores();
    activateSession(stores, []);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    let resolveSubmit!: (value: {
      commandId: string;
      mode: "send" | "queue" | "steer";
      accepted: boolean;
      replayed: boolean;
    }) => void;
    const submitSpy = vi.spyOn(stores.api, "submitInput").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveSubmit = resolve;
        }),
    );

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.focus();
      stores.composer.setDraftText("node-local", "sess-1", "First prompt");
      await flushAll();

      // Trigger first submission with Ctrl+Enter
      textarea.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          ctrlKey: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushAll();

      // While submitting: editable (not disabled or readonly), aria-busy set, focus preserved, duplicate blocked
      expect(submitSpy).toHaveBeenCalledTimes(1);
      expect(textarea.disabled).toBe(false);
      expect(textarea.readOnly).toBe(false);
      expect(textarea.getAttribute("aria-busy")).toBe("true");
      expect(document.activeElement).toBe(textarea);

      textarea.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          ctrlKey: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushAll();
      expect(submitSpy).toHaveBeenCalledTimes(1);

      // Complete submission and arrive first visible turn
      resolveSubmit({ commandId: "cmd-1", mode: "send", accepted: true, replayed: false });
      stores.session.events = [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:02Z",
          payload: { kind: "turn", status: "started" },
        },
      ];
      await flushAll();

      const textareaAfter = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(textareaAfter).toBe(textarea);
      expect(textareaAfter.readOnly).toBe(false);
      expect(textareaAfter.getAttribute("aria-busy")).toBeNull();
      expect(document.activeElement).toBe(textarea);
    } finally {
      unmount(component);
    }
  });

  it("closes left and right overlay drawers via horizontal touch swipe from scrollable content", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Open left drawer on phone (320px) and swipe left from inside scrollable session list
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();

      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(leftDrawer).not.toBeNull();
      const sessionBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '#zavod-sidebar button[aria-current="true"]',
      )!;
      expect(sessionBtn).not.toBeNull();

      sessionBtn.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, clientX: 205, clientY: 215 }),
      );
      sessionBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 165, clientY: 215 }),
      );
      sessionBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 65, clientY: 215 }),
      );
      sessionBtn.dispatchEvent(
        new MouseEvent("pointerup", { bubbles: true, clientX: 65, clientY: 215 }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="left-drawer"]')).toBeNull();

      // Switch to 961px side overlay and swipe right on right drawer
      layout.setViewportWidth(961);
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')!
        .click();
      await flushAll();

      const rightDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="right-drawer"]',
      )!;
      expect(rightDrawer).not.toBeNull();
      const detailsPane = rightDrawer.querySelector<HTMLElement>("#zavod-details")!;

      detailsPane.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, clientX: 700, clientY: 215 }),
      );
      detailsPane.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 760, clientY: 215 }),
      );
      detailsPane.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 840, clientY: 215 }),
      );
      detailsPane.dispatchEvent(
        new MouseEvent("pointerup", { bubbles: true, clientX: 840, clientY: 215 }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="right-drawer"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });
});
