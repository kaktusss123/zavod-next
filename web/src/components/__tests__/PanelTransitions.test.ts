import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import {
  endDrawerSwipe,
  moveDrawerSwipe,
  startDrawerSwipe,
} from "../../lib/drawerSwipe.js";
import {
  LEFT_DEFAULT_WIDTH,
  LayoutStore,
  RIGHT_DEFAULT_WIDTH,
} from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

function deferredVoid(): { promise: Promise<void>; resolve: () => void } {
  let resolve!: () => void;
  const promise = new Promise<void>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

describe("Side panel focus recovery and collapse transitions", () => {
  let host: HTMLDivElement;
  let origMatchMedia: typeof window.matchMedia | undefined;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    origMatchMedia = window.matchMedia;
  });

  afterEach(() => {
    host.remove();
    if (origMatchMedia === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = origMatchMedia;
    }
    vi.restoreAllMocks();
  });

  it("recovers toggle focus on width resets and viewport mode switches without stealing composer focus", async () => {
    const stores = createTestStores();
    activateSession(stores, []);
    const layout = new LayoutStore({ viewportWidth: 1180, storage: null });
    layout.setLeftWidth(220);
    layout.setRightWidth(400);

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      expect(layout.mode).toBe("pinned");

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;

      // Keyboard resets (Enter, 0) and double-click on the left handle unpin and focus sidebar-open-btn
      for (const trigger of ["Enter", "0", "dblclick"] as const) {
        layout.setLeftWidth(220);
        await flushAll();
        const handle = host.querySelector<HTMLElement>(
          '[data-testid="left-resize-handle"]',
        )!;
        if (trigger === "dblclick") {
          (document.activeElement as HTMLElement | null)?.blur?.();
          handle.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
        } else {
          handle.focus();
          handle.dispatchEvent(
            new KeyboardEvent("keydown", { key: trigger, bubbles: true }),
          );
        }
        await flushAll();
        expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
        expect(layout.mode).toBe("overlay");
        expect(document.activeElement).toBe(
          host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]'),
        );
        expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
      }

      // Double-click while composer is focused must keep focus in composer
      layout.setLeftWidth(220);
      await flushAll();
      textarea.focus();
      host
        .querySelector<HTMLElement>('[data-testid="left-resize-handle"]')!
        .dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
      await flushAll();
      expect(layout.mode).toBe("overlay");
      expect(document.activeElement).toBe(textarea);

      // Right handle reset at 1180px unpins and focuses details-toggle-btn
      layout.setRightWidth(280);
      layout.openRight();
      await flushAll();
      const rightHandle = host.querySelector<HTMLElement>(
        '[data-testid="right-resize-handle"]',
      )!;
      rightHandle.focus();
      rightHandle.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
      );
      await flushAll();
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
      expect(layout.mode).toBe("overlay");
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="details-toggle-btn"]'),
      );

      // Viewport shrink 1365 -> 980 recovers toggle focus when focus was inside the sidebar
      layout.setViewportWidth(1365);
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-collapse-btn"]')!
        .focus();
      layout.setViewportWidth(980);
      await flushAll();
      expect(layout.mode).toBe("overlay");
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]'),
      );

      // Viewport widen 980 -> 1365 while left overlay drawer is focused recovers sidebar-collapse-btn
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      expect(
        document.body
          .querySelector<HTMLElement>('[data-testid="left-drawer"]')!
          .contains(document.activeElement),
      ).toBe(true);
      layout.setViewportWidth(1365);
      await flushAll();
      expect(layout.mode).toBe("pinned");
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="sidebar-collapse-btn"]'),
      );
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Viewport resize in either direction preserves composer focus
      textarea.focus();
      layout.setViewportWidth(980);
      await flushAll();
      expect(document.activeElement).toBe(textarea);
      layout.setViewportWidth(1365);
      await flushAll();
      expect(document.activeElement).toBe(textarea);
    } finally {
      unmount(component);
    }
  });

  it("keeps collapsing pinned content inert until width transition completes, reverses on reopen, and skips animation under reduced motion", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const pinnedLeft = host.querySelector<HTMLElement>(
        '[data-testid="pinned-left-pane"]',
      )!;
      const firstClose = deferredVoid();
      Object.defineProperty(pinnedLeft, "getAnimations", {
        configurable: true,
        value: () => [{ finished: firstClose.promise }],
      });

      layout.closeLeft();
      await flushAll();

      // Content stays mounted during collapse, but is inert and handle is removed
      expect(pinnedLeft.dataset.state).toBe("closing");
      const sidebar = pinnedLeft.querySelector<HTMLElement>("#zavod-sidebar")!;
      expect(sidebar).not.toBeNull();
      const inertWrapper = sidebar.parentElement!;
      expect(inertWrapper.inert).toBe(true);
      expect(inertWrapper.getAttribute("aria-hidden")).toBe("true");
      expect(host.querySelector('[data-testid="left-resize-handle"]')).toBeNull();

      // Reopening mid-collapse reuses the same DOM subtree, restores interactivity,
      // and ignores late completion of the superseded collapse transition
      layout.openLeft();
      await flushAll();
      expect(pinnedLeft.dataset.state).toBe("open");
      expect(pinnedLeft.querySelector("#zavod-sidebar")).toBe(sidebar);
      expect(inertWrapper.inert).toBe(false);
      expect(inertWrapper.getAttribute("aria-hidden")).toBeNull();
      expect(host.querySelector('[data-testid="left-resize-handle"]')).not.toBeNull();

      firstClose.resolve();
      await flushAll();
      expect(pinnedLeft.dataset.state).toBe("open");
      expect(pinnedLeft.querySelector("#zavod-sidebar")).toBe(sidebar);

      // Completing the collapse unmounts the inner content
      const secondClose = deferredVoid();
      Object.defineProperty(pinnedLeft, "getAnimations", {
        configurable: true,
        value: () => [{ finished: secondClose.promise }],
      });
      layout.closeLeft();
      await flushAll();
      expect(pinnedLeft.dataset.state).toBe("closing");

      secondClose.resolve();
      await flushAll();
      expect(pinnedLeft.dataset.state).toBe("closed");
      expect(pinnedLeft.querySelector("#zavod-sidebar")).toBeNull();

      // Reduced motion unmounts immediately without waiting for transitions
      window.matchMedia = vi.fn().mockImplementation((query: string) => ({
        matches: query.includes("prefers-reduced-motion: reduce"),
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })) as unknown as typeof window.matchMedia;

      layout.openLeft();
      flushSync();
      layout.closeLeft();
      await flushAll();
      expect(pinnedLeft.dataset.state).toBe("closed");
      expect(pinnedLeft.querySelector("#zavod-sidebar")).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("measures mid-open drawer offset from viewport rect and closes only on sufficient closing drag delta", () => {
    const mkPointer = (
      type: "pointerdown" | "pointermove" | "pointerup" | "pointercancel",
      clientX: number,
      clientY: number,
    ): PointerEvent =>
      Object.assign(
        new MouseEvent(type, { bubbles: true, cancelable: true, clientX, clientY }),
        { pointerType: "touch", pointerId: 1 },
      ) as unknown as PointerEvent;

    const mockRect = (el: HTMLElement, rect: Partial<DOMRect>) => {
      vi.spyOn(el, "getBoundingClientRect").mockReturnValue({
        x: 0,
        y: 0,
        width: 0,
        height: 0,
        top: 0,
        right: 0,
        bottom: 0,
        left: 0,
        toJSON: () => ({}),
        ...rect,
      });
    };

    // Left drawer at ~30% open (width 248, left = -173): 14px close drag stays continuous and does not close
    const leftDrawer = document.createElement("div");
    Object.defineProperty(leftDrawer, "offsetWidth", { value: 248 });
    mockRect(leftDrawer, { width: 248, left: -173, right: 75 });

    const leftStart = startDrawerSwipe(mkPointer("pointerdown", 60, 120), {
      left: true,
      sheet: false,
      drawerEl: leftDrawer,
      sheetHandleEl: null,
    })!;
    expect(leftStart.offset).toBe(-173);

    // Small 14px drag toward close moves from -173 to -187 without jumping and returns to open on release
    const leftSmallMove = moveDrawerSwipe(
      mkPointer("pointermove", 46, 120),
      leftStart.swipe,
      { left: true, sheet: false, drawerEl: leftDrawer },
    )!;
    expect(leftSmallMove.offset).toBe(-187);
    const leftSmallEnd = endDrawerSwipe(
      mkPointer("pointerup", 46, 120),
      leftSmallMove.swipe,
      leftSmallMove.offset,
      false,
    )!;
    expect(leftSmallEnd.shouldClose).toBe(false);
    expect(leftSmallEnd.offset).toBe(0);

    // Dragging toward open or tapping must not close a partially open drawer
    const leftOpenMove = moveDrawerSwipe(
      mkPointer("pointermove", 110, 120),
      leftStart.swipe,
      { left: true, sheet: false, drawerEl: leftDrawer },
    )!;
    expect(leftOpenMove.offset).toBe(-123);
    expect(
      endDrawerSwipe(
        mkPointer("pointerup", 110, 120),
        leftOpenMove.swipe,
        leftOpenMove.offset,
        false,
      )!.shouldClose,
    ).toBe(false);

    // Dragging >= 60px past initial offset toward close closes from the current offset
    const leftCloseMove = moveDrawerSwipe(
      mkPointer("pointermove", -5, 120),
      leftStart.swipe,
      { left: true, sheet: false, drawerEl: leftDrawer },
    )!;
    expect(leftCloseMove.offset).toBe(-238);
    const leftCloseEnd = endDrawerSwipe(
      mkPointer("pointerup", -5, 120),
      leftCloseMove.swipe,
      leftCloseMove.offset,
      false,
    )!;
    expect(leftCloseEnd.shouldClose).toBe(true);
    expect(leftCloseEnd.offset).toBe(-238);

    // Right drawer at ~30% open (viewport 980, width 340, right = 980 + 238 = 1218)
    vi.spyOn(window, "innerWidth", "get").mockReturnValue(980);
    const rightDrawer = document.createElement("div");
    Object.defineProperty(rightDrawer, "offsetWidth", { value: 340 });
    mockRect(rightDrawer, { width: 340, left: 878, right: 1218 });

    const rightStart = startDrawerSwipe(mkPointer("pointerdown", 920, 120), {
      left: false,
      sheet: false,
      drawerEl: rightDrawer,
      sheetHandleEl: null,
    })!;
    expect(rightStart.offset).toBe(238);
    expect(
      endDrawerSwipe(
        mkPointer("pointerup", 920, 120),
        rightStart.swipe,
        rightStart.offset,
        false,
      )!.shouldClose,
    ).toBe(false);

    // Bottom sheet at ~30% open (viewport 844, height 600, bottom = 844 + 420 = 1264)
    vi.spyOn(window, "innerHeight", "get").mockReturnValue(844);
    const sheetEl = document.createElement("div");
    const handleEl = document.createElement("div");
    sheetEl.appendChild(handleEl);
    Object.defineProperty(sheetEl, "offsetHeight", { value: 600 });
    mockRect(sheetEl, { height: 600, top: 664, bottom: 1264 });

    const sheetDown = mkPointer("pointerdown", 180, 680);
    Object.defineProperty(sheetDown, "target", { value: handleEl });
    const sheetStart = startDrawerSwipe(sheetDown, {
      left: false,
      sheet: true,
      drawerEl: sheetEl,
      sheetHandleEl: handleEl,
    })!;
    expect(sheetStart.offset).toBe(420);
    const sheetCancel = endDrawerSwipe(
      mkPointer("pointercancel", 180, 694),
      sheetStart.swipe,
      434,
      true,
    )!;
    expect(sheetCancel.shouldClose).toBe(false);
    expect(sheetCancel.offset).toBe(0);
  });
});
