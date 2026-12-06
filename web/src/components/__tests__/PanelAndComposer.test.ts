import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import {
  LEFT_DEFAULT_WIDTH,
  LayoutStore,
  RIGHT_DEFAULT_WIDTH,
} from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function deliverSnapshot(
  stores: ReturnType<typeof createTestStores>,
  session: ReturnType<typeof makeSession>,
): void {
  stores.session.handleFrame({
    type: "session.snapshot",
    subId: stores.session.activeSubId!,
    nodeId: "node-local",
    sessionId: session.id,
    nodeEpoch: "epoch-1",
    seq: 1,
    state: {
      session,
      streams: [makeRootStream({ sessionId: session.id })],
      events: [],
      queue: [],
      dialogs: [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
}

function pointerEvent(
  el: Element,
  type: "pointerdown" | "pointermove" | "pointerup" | "lostpointercapture",
  coords?: { clientX: number; clientY: number },
): void {
  el.dispatchEvent(new MouseEvent(type, { bubbles: true, ...coords }));
}

describe("Shell panel reset, creation focus, scrollbar alignment, and swipe gestures", () => {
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

  it("resets custom widths from overlay drawers to restore pinning without widening the window", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 1148, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Default overlay at 1147 must not show the custom-width reset bar
      layout.setViewportWidth(1147);
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="overlay-width-reset-bar"]'),
      ).toBeNull();
      layout.closeOverlay();

      // Return to 1148 (pinned) and widen left panel via ArrowRight -> 256, threshold 1156 -> overlay
      layout.setViewportWidth(1148);
      await flushAll();
      const leftHandle = host.querySelector<HTMLElement>(
        '[data-testid="left-resize-handle"]',
      )!;
      leftHandle.focus();
      leftHandle.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }),
      );
      await flushAll();

      expect(layout.leftWidth).toBe(256);
      expect(layout.pinThreshold).toBe(1156);
      expect(layout.mode).toBe("overlay");
      expect(host.querySelector('[data-testid="left-resize-handle"]')).toBeNull();

      // Focus moves to the live sidebar toggle button instead of dropping to body
      const sidebarOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-open-btn"]',
      )!;
      expect(document.activeElement).toBe(sidebarOpenBtn);

      // Open overlay sidebar -> reset widths button appears and restores pinning at 1148
      sidebarOpenBtn.click();
      await flushAll();
      const resetBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="reset-panel-widths-btn"]',
      )!;
      expect(resetBtn).not.toBeNull();
      resetBtn.click();
      await flushAll();

      expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
      expect(layout.mode).toBe("pinned");
      expect(host.querySelector('[data-testid="left-resize-handle"]')).not.toBeNull();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="sidebar-collapse-btn"]'),
      );
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Widening the right panel at 1148 also unpins; resetting from the left drawer resets both sides
      layout.openRight();
      await flushAll();
      const rightHandle = host.querySelector<HTMLElement>(
        '[data-testid="right-resize-handle"]',
      )!;
      rightHandle.focus();
      rightHandle.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }),
      );
      await flushAll();
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH + 8);
      expect(layout.mode).toBe("overlay");
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]'),
      );

      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="reset-panel-widths-btn"]')!
        .click();
      await flushAll();
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
      expect(layout.mode).toBe("pinned");

      // On phone (960px) with custom width, reset keeps drawer open and focus inside drawer
      layout.setLeftWidth(300);
      layout.setViewportWidth(960);
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      const phoneResetBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="reset-panel-widths-btn"]',
      )!;
      expect(phoneResetBtn.className).toContain("min-h-[44px]");
      phoneResetBtn.click();
      await flushAll();
      expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
      expect(layout.mode).toBe("phone");
      expect(
        document.body.querySelector('[data-testid="overlay-width-reset-bar"]'),
      ).toBeNull();
      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(leftDrawer.contains(document.activeElement)).toBe(true);
    } finally {
      unmount(component);
    }
  });

  it("focuses the new session composer after async creation, restores focus on cancel, avoids stealing focus on late snapshots, and keeps the create modal scrollable", async () => {
    const firstSession = makeSession({ id: "sess-created-1", title: "Fresh task" });
    const secondSession = makeSession({ id: "sess-created-2", title: "Second task" });
    const createSessionMock = vi
      .fn()
      .mockResolvedValueOnce({
        commandId: "cmd-create-1",
        created: true,
        session: firstSession,
      })
      .mockResolvedValueOnce({
        commandId: "cmd-create-2",
        created: true,
        session: secondSession,
      });
    const stores = createTestStores({ createSession: createSessionMock });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const canvasCreateBtn = Array.from(
        host.querySelectorAll<HTMLButtonElement>(
          '[data-testid="empty-conversation-column"] button',
        ),
      ).find((b) => b.textContent?.includes("New task session"))!;
      expect(canvasCreateBtn).not.toBeNull();

      // Cancelling via Escape restores focus to the canvas button and modal supports scrolling
      canvasCreateBtn.focus();
      canvasCreateBtn.click();
      await flushAll();
      const dialogCancel = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(dialogCancel).not.toBeNull();
      expect(dialogCancel.className).toContain("overflow-y-auto");
      expect(dialogCancel.className).toContain("max-h-");
      dialogCancel.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.activeElement).toBe(canvasCreateBtn);

      // Re-open from empty canvas and submit to create a new session
      canvasCreateBtn.click();
      await flushAll();
      const form = document.body.querySelector<HTMLFormElement>('[role="dialog"] form')!;
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushAll();

      // Modal closed, empty canvas destroyed, session snapshot still loading asynchronously
      expect(document.body.querySelector('[role="dialog"]')).toBeNull();
      expect(host.querySelector('[data-testid="empty-conversation-column"]')).toBeNull();
      expect(stores.session.activeSessionId).toBe("sess-created-1");
      expect(stores.session.session).toBeNull();
      const firstSubId = stores.session.activeSubId!;
      expect(firstSubId).toBeTruthy();

      // Deliver async session.snapshot -> focus lands in the new session's composer textarea
      deliverSnapshot(stores, firstSession);
      await flushAll();

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(textarea).not.toBeNull();
      expect(document.activeElement).toBe(textarea);

      // Late snapshot must not steal focus if the user already moved focus to another control
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-new-session-btn"]')!
        .click();
      await flushAll();
      const secondForm = document.body.querySelector<HTMLFormElement>('[role="dialog"] form')!;
      secondForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-search-btn"]')!
        .click();
      await flushAll();
      const searchInput = host.querySelector<HTMLInputElement>(
        'input[aria-label="Filter sessions"]',
      )!;
      searchInput.focus();
      expect(document.activeElement).toBe(searchInput);

      deliverSnapshot(stores, secondSession);
      await flushAll();
      expect(document.activeElement).toBe(searchInput);
    } finally {
      unmount(component);
    }
  });

  it("avoids double scrollbar reservation on composer and empty regions across classic and overlay scrollbars", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({
      viewportWidth: 1365,
      scrollbarWidth: 6,
      storage: null,
    });
    layout.openRight();

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const shell = host.querySelector<HTMLElement>('[data-testid="app-shell"]')!;
      const emptyRegion = host.querySelector<HTMLElement>(
        '[data-testid="empty-conversation-region"]',
      )!;

      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("723px");
      expect(emptyRegion.classList.contains("zavod-scroll-region")).toBe(true);

      activateSession(stores, []);
      await flushAll();
      const composerRegion = host.querySelector<HTMLElement>(
        '[data-testid="composer-region"]',
      )!;
      expect(composerRegion.classList.contains("zavod-scroll-region")).toBe(true);
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("723px");

      stores.session.events = [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "turn", status: "completed" },
        },
      ];
      stores.session.queue = [
        {
          id: "q-1",
          sessionId: "sess-1",
          position: 1,
          intakeCommandId: "cmd-q-1",
          state: "queued",
          text: "Queued follow-up",
          version: 1,
          createdAt: "2026-12-06T00:00:01Z",
          updatedAt: "2026-12-06T00:00:01Z",
        },
      ];
      await flushAll();
      expect(composerRegion.classList.contains("zavod-scroll-region")).toBe(true);
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("723px");

      layout.setScrollbarWidth(0);
      await flushAll();
      expect(composerRegion.classList.contains("zavod-scroll-region")).toBe(false);
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("729px");
    } finally {
      unmount(component);
    }
  });

  it("ignores child lostpointercapture during swipe, preserves release offset on close, smoothly resets on cancel or interruption, and resets on reopen", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 961, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Left drawer: bubbling lostpointercapture from a child element must not cancel the swipe,
      // while direct lostpointercapture on the drawer cancels and returns to 0px.
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      const childEl = leftDrawer.querySelector<HTMLElement>("#zavod-sidebar")!;
      expect(leftDrawer.dataset.swiping).toBe("false");

      pointerEvent(childEl, "pointerdown", { clientX: 200, clientY: 160 });
      pointerEvent(childEl, "pointermove", { clientX: 160, clientY: 160 });
      await flushAll();
      expect(leftDrawer.dataset.swiping).toBe("true");
      expect(leftDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("-40px");

      // Child loses implicit capture when drawer takes capture -> must be ignored
      pointerEvent(childEl, "lostpointercapture");
      await flushAll();
      expect(leftDrawer.dataset.swiping).toBe("true");
      expect(leftDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("-40px");

      // Genuine lostpointercapture on the drawer itself cancels and resets offset to 0px
      pointerEvent(leftDrawer, "lostpointercapture");
      await flushAll();
      expect(document.body.querySelector('[data-testid="left-drawer"]')).not.toBeNull();
      expect(leftDrawer.dataset.swiping).toBe("false");
      expect(leftDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("0px");

      // Interruption during return transition continues from the computed translate offset
      const origGetComputedStyle = window.getComputedStyle.bind(window);
      const styleSpy = vi
        .spyOn(window, "getComputedStyle")
        .mockImplementation((el: Element, pseudo?: string | null) => {
          const style = origGetComputedStyle(el, pseudo);
          if (el === leftDrawer) {
            return new Proxy(style, {
              get(target, prop) {
                if (prop === "translate") return "-24px 0px";
                const value = Reflect.get(target, prop);
                return typeof value === "function" ? value.bind(target) : value;
              },
            });
          }
          return style;
        });

      pointerEvent(leftDrawer, "pointerdown", { clientX: 200, clientY: 160 });
      await flushAll();
      expect(leftDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("-24px");
      pointerEvent(leftDrawer, "pointermove", { clientX: 120, clientY: 160 });
      await flushAll();
      expect(leftDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("-104px");
      styleSpy.mockRestore();

      // Releasing past threshold preserves --zavod-swipe-x so exit continues from current point
      pointerEvent(leftDrawer, "pointerup", { clientX: 120, clientY: 160 });
      expect(leftDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("-104px");
      await flushAll();
      expect(document.body.querySelector('[data-testid="left-drawer"]')).toBeNull();

      // Re-opening resets offset cleanly to 0px
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      const reopenedLeft = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(reopenedLeft.style.getPropertyValue("--zavod-swipe-x")).toBe("0px");
      layout.closeOverlay();
      await flushAll();

      // Right drawer: swipe past threshold preserves positive --zavod-swipe-x on release
      host
        .querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')!
        .click();
      await flushAll();
      const rightDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="right-drawer"]',
      )!;
      pointerEvent(rightDrawer, "pointerdown", { clientX: 700, clientY: 160 });
      pointerEvent(rightDrawer, "pointermove", { clientX: 800, clientY: 160 });
      await flushAll();
      expect(rightDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("100px");
      pointerEvent(rightDrawer, "pointerup", { clientX: 800, clientY: 160 });
      expect(rightDrawer.style.getPropertyValue("--zavod-swipe-x")).toBe("100px");
      await flushAll();
      expect(document.body.querySelector('[data-testid="right-drawer"]')).toBeNull();

      // Bottom sheet at 960px: cancel returns to 0px; release past 80px preserves --zavod-swipe-y
      layout.setViewportWidth(960);
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]')!
        .click();
      await flushAll();
      const sheet = document.body.querySelector<HTMLElement>(
        '[data-testid="details-sheet"]',
      )!;
      const handle = sheet.querySelector<HTMLElement>(
        '[data-testid="sheet-drag-handle"]',
      )!;

      pointerEvent(handle, "pointerdown", { clientX: 180, clientY: 300 });
      pointerEvent(handle, "pointermove", { clientX: 180, clientY: 350 });
      await flushAll();
      expect(sheet.style.getPropertyValue("--zavod-swipe-y")).toBe("50px");
      pointerEvent(handle, "pointerup", { clientX: 180, clientY: 350 });
      await flushAll();
      expect(document.body.querySelector('[data-testid="details-sheet"]')).not.toBeNull();
      expect(sheet.style.getPropertyValue("--zavod-swipe-y")).toBe("0px");

      pointerEvent(handle, "pointerdown", { clientX: 180, clientY: 300 });
      pointerEvent(handle, "pointermove", { clientX: 180, clientY: 420 });
      await flushAll();
      expect(sheet.style.getPropertyValue("--zavod-swipe-y")).toBe("120px");
      pointerEvent(handle, "pointerup", { clientX: 180, clientY: 420 });
      expect(sheet.style.getPropertyValue("--zavod-swipe-y")).toBe("120px");
      await flushAll();
      expect(document.body.querySelector('[data-testid="details-sheet"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });
});
