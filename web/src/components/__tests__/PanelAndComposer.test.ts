import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { ZavodApi } from "../../lib/api.js";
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

  it("resets custom widths from overlay drawers to restore pinning without widening the window", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 1204, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Default overlay at 1203 must not show the custom-width reset bar
      layout.setViewportWidth(1203);
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="overlay-width-reset-bar"]'),
      ).toBeNull();
      layout.closeOverlay();

      // Return to 1204 (pinned) and widen left panel via ArrowRight -> 280, threshold 1212 -> overlay
      layout.setViewportWidth(1204);
      await flushAll();
      const leftHandle = host.querySelector<HTMLElement>(
        '[data-testid="left-resize-handle"]',
      )!;
      leftHandle.focus();
      leftHandle.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }),
      );
      await flushAll();

      expect(layout.leftWidth).toBe(280);
      expect(layout.pinThreshold).toBe(1212);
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

      // Custom rightWidth also raises pinThreshold into overlay mode; resetting from left drawer resets both sides
      layout.setRightWidth(RIGHT_DEFAULT_WIDTH + 8);
      await flushAll();
      expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH + 8);
      expect(layout.mode).toBe("overlay");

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

  it("keeps the same physical textarea from home draft through snapshot wait and first turn, and avoids stealing focus on late snapshots", async () => {
    const firstSession = makeSession({ id: "sess-created-1", title: "Fresh task" });
    const createSessionMock = vi.fn(async (_nodeId, commandId) => ({
      commandId,
      created: true,
      session: firstSession,
    }));
    const submitInputMock = vi.fn(async (_nodeId, _sessionId, commandId) => ({
      commandId,
      mode: "send" as const,
      accepted: true,
      replayed: false,
      deliveryAttemptId: "del-1",
      deliveryState: "delivered" as const,
    }));
    const stores = createTestStores({
      createSession: createSessionMock,
      submitInput: submitInputMock,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(textarea).not.toBeNull();
      expect(
        host.querySelector<HTMLElement>('[data-testid="composer-footer"]')?.dataset
          .centered,
      ).toBe("true");

      // Submit first message directly from the unified home draft
      textarea.focus();
      textarea.value = "First prompt from home";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!
        .click();
      await flushAll();

      // Navigated to new session while snapshot is still loading; same textarea stays mounted at bottom
      expect(stores.session.activeSessionId).toBe("sess-created-1");
      expect(stores.session.session).toBeNull();
      const textareaWhileLoading = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(textareaWhileLoading).toBe(textarea);
      expect(
        host.querySelector<HTMLElement>('[data-testid="composer-footer"]')?.dataset
          .centered,
      ).toBe("false");

      // Move focus to sidebar command palette input before snapshot arrives -> late snapshot must not steal focus
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-search-btn"]')!
        .click();
      await flushAll();
      const searchInput = document.body.querySelector<HTMLInputElement>(
        '[data-testid="command-palette"] input',
      )!;
      searchInput.focus();
      expect(document.activeElement).toBe(searchInput);

      deliverSnapshot(stores, firstSession);
      await flushAll();
      expect(
        host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]'),
      ).toBe(textarea);
      expect(document.activeElement).toBe(searchInput);
    } finally {
      unmount(component);
    }
  });

  it("avoids double scrollbar reservation on composer regions across classic and overlay scrollbars", async () => {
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
      const composerRegion = host.querySelector<HTMLElement>(
        '[data-testid="composer-region"]',
      )!;

      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("757px");
      expect(composerRegion.classList.contains("zavod-scroll-region")).toBe(true);

      activateSession(stores, []);
      await flushAll();
      expect(composerRegion.classList.contains("zavod-scroll-region")).toBe(true);
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("757px");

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
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("757px");

      layout.setScrollbarWidth(0);
      await flushAll();
      expect(composerRegion.classList.contains("zavod-scroll-region")).toBe(false);
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("757px");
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

  it("opens all four composer/draft popovers with Escape focus return, keeps draft header unclipped, and skips first-send glide on ordinary session switch", async () => {
    const stores = createTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote": {
        nodeId: "node-remote",
        name: "build-box",
        role: "node",
        state: "online",
        nodeEpoch: "epoch-2",
        capabilities: stores.shell.nodes["node-local"].capabilities,
      },
    };
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Draft title button uses semibold weight and avoids negative-margin shrink inside Tooltip wrapper
      const draftTitleBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="draft-title"]',
      )!;
      const draftTitleHeading = host.querySelector<HTMLElement>(
        '[data-testid="new-session-title"]',
      )!;
      expect(draftTitleBtn.className).not.toContain("-ml-[9px]");
      expect(draftTitleHeading.className).toContain("font-semibold");

      // All four popovers open cleanly and restore focus to their trigger on Escape
      for (const [triggerId, menuId] of [
        ["draft-node", "draft-node-menu"],
        ["draft-projects", "draft-projects-menu"],
        ["composer-access", "composer-access-menu"],
        ["composer-model", "composer-model-menu"],
      ] as const) {
        const trigger = host.querySelector<HTMLButtonElement>(
          `[data-testid="${triggerId}"]`,
        )!;
        expect(trigger).not.toBeNull();
        trigger.click();
        await flushAll();

        const menu = document.body.querySelector<HTMLElement>(
          `[data-testid="${menuId}"]`,
        )!;
        expect(menu).not.toBeNull();
        menu.dispatchEvent(
          new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
        );
        await flushAll();
        expect(document.body.querySelector(`[data-testid="${menuId}"]`)).toBeNull();
        expect(document.activeElement).toBe(trigger);
      }

      // Ordinary session switch from home draft to an existing session with history
      // must not trigger the first-send glide or retain interactive launch bar controls
      const columnEl = host.querySelector<HTMLElement>('[data-testid="composer-column"]')!;
      const footerEl = host.querySelector<HTMLElement>('[data-testid="composer-footer"]')!;
      vi.spyOn(columnEl, "getBoundingClientRect").mockImplementation(() => {
        const top = footerEl.dataset.centered === "true" ? 395 : 783;
        return {
          x: 272,
          y: top,
          top,
          bottom: top + 117,
          left: 272,
          right: 995,
          width: 723,
          height: 117,
          toJSON: () => ({}),
        };
      });

      activateSession(stores, [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "turn", status: "completed" },
        },
      ]);
      await flushAll();

      const region = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
      expect(region.dataset.gliding).toBe("false");
      expect(columnEl.style.transform).toBe("");
      expect(host.querySelector('[data-testid="draft-launch-bar"]')).toBeNull();
      expect(host.querySelector('[data-testid="draft-node"]')).toBeNull();
      expect(host.querySelector('[data-testid="draft-projects"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("restores focus to composer after first-send click without stealing external focus", async () => {
    const created = makeSession({ id: "sess-click-focus", title: "Click focus task" });
    const stores = createTestStores({
      createSession: vi.fn<ZavodApi["createSession"]>(async (_nodeId, commandId) => ({
        commandId,
        created: true,
        session: created,
      })),
      submitInput: vi.fn<ZavodApi["submitInput"]>(async (_nodeId, _sessionId, commandId) => ({
        commandId,
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered",
      })),
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      textarea.focus();
      textarea.value = "Prompt via click";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      const sendBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!;
      sendBtn.focus();
      sendBtn.click();
      sendBtn.blur();
      expect(document.activeElement).toBe(document.body);
      await flushAll();

      expect(stores.session.activeSessionId).toBe(created.id);
      expect(document.activeElement).toBe(textarea);

      deliverSnapshot(stores, created);
      await flushAll();
      expect(document.activeElement).toBe(textarea);
      expect(textarea.readOnly).toBe(false);
    } finally {
      unmount(component);
    }

    // Explicit URL reset: previous mount navigated to the created session route
    window.history.replaceState(null, "", "/");

    type SubmitInputRes = Awaited<ReturnType<ZavodApi["submitInput"]>>;
    let resolveInput!: (value: SubmitInputRes) => void;
    const delayed = makeSession({ id: "sess-ext-focus", title: "External focus task" });
    const extStores = createTestStores({
      createSession: vi.fn<ZavodApi["createSession"]>(async (_nodeId, commandId) => ({
        commandId,
        created: true,
        session: delayed,
      })),
      submitInput: vi.fn<ZavodApi["submitInput"]>(
        (_nodeId, _sessionId, commandId) =>
          new Promise<SubmitInputRes>((resolve) => {
            resolveInput = (val) => resolve({ ...val, commandId });
          }),
      ),
    });
    vi.spyOn(extStores.ws, "send").mockReturnValue(true);
    const extComponent = mount(App, {
      target: host,
      props: { stores: extStores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      textarea.value = "Prompt with external focus";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!.click();
      await flushAll();

      const externalBtn = host.querySelector<HTMLButtonElement>('[data-testid="sidebar-collapse-btn"]')!;
      externalBtn.focus();
      expect(document.activeElement).toBe(externalBtn);

      resolveInput({
        commandId: "",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-ext",
        deliveryState: "delivered",
      });
      await flushAll();
      deliverSnapshot(extStores, delayed);
      await flushAll();

      expect(extStores.session.activeSessionId).toBe(delayed.id);
      expect(document.activeElement).toBe(externalBtn);
    } finally {
      unmount(extComponent);
    }
  });

  it("hides draft recovery panel during normal first-send and shows error panel on failure", async () => {
    type CreateSessionRes = Awaited<ReturnType<ZavodApi["createSession"]>>;
    type SubmitInputRes = Awaited<ReturnType<ZavodApi["submitInput"]>>;
    let resolveCreate!: (value: CreateSessionRes) => void;
    let resolveInput!: (value: SubmitInputRes) => void;
    const created = makeSession({ id: "sess-normal-1", title: "Normal first send" });
    const stores = createTestStores({
      createSession: vi.fn<ZavodApi["createSession"]>(
        (_nodeId, commandId) =>
          new Promise<CreateSessionRes>((resolve) => {
            resolveCreate = (val) => resolve({ ...val, commandId });
          }),
      ),
      submitInput: vi.fn<ZavodApi["submitInput"]>(
        (_nodeId, _sessionId, commandId) =>
          new Promise<SubmitInputRes>((resolve) => {
            resolveInput = (val) => resolve({ ...val, commandId });
          }),
      ),
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      textarea.value = "Simple message";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!.click();
      await flushAll();

      expect(host.querySelector('[data-testid="draft-attempt-panel"]')).toBeNull();
      expect(host.querySelector('[data-testid="composer-busy-status"]')?.textContent).toContain(
        "Создание сессии",
      );
      expect(textarea.getAttribute("aria-busy")).toBe("true");

      resolveCreate({ commandId: "", created: true, session: created });
      await flushAll();
      expect(host.querySelector('[data-testid="draft-attempt-panel"]')).toBeNull();

      resolveInput({
        commandId: "",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-ok",
        deliveryState: "delivered",
      });
      await flushAll();
      expect(stores.session.activeSessionId).toBe(created.id);
      expect(host.querySelector('[data-testid="draft-attempt-panel"]')).toBeNull();
    } finally {
      unmount(component);
    }

    // Explicit URL reset before mounting the failure case on home route
    window.history.replaceState(null, "", "/");

    const failedStores = createTestStores({
      createSession: vi.fn<ZavodApi["createSession"]>(async (_nodeId, commandId) => ({
        commandId,
        created: true,
        session: makeSession({ id: "sess-fail-1" }),
      })),
      submitInput: vi.fn<ZavodApi["submitInput"]>(async () => {
        throw new Error("Network down");
      }),
    });
    vi.spyOn(failedStores.ws, "send").mockReturnValue(true);
    const failedComponent = mount(App, {
      target: host,
      props: {
        stores: failedStores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      textarea.value = "Will fail";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!.click();
      await flushAll();

      const panel = host.querySelector<HTMLElement>('[data-testid="draft-attempt-panel"]');
      expect(panel).not.toBeNull();
      expect(failedStores.firstSend.attempt?.issue).not.toBeNull();

      const openCreatedBtn = panel!.querySelector<HTMLButtonElement>(
        '[data-testid="draft-open-created"]',
      );
      expect(openCreatedBtn).not.toBeNull();
      openCreatedBtn!.click();
      await flushAll();
      expect(failedStores.session.activeNodeId).toBe("node-local");
      expect(failedStores.session.activeSessionId).toBe("sess-fail-1");
    } finally {
      unmount(failedComponent);
    }
  });

  it("mounts the composer runline only while the session is actively running", async () => {
    const stores = createTestStores();
    activateSession(stores, [], {
      id: "sess-runline-1",
      status: "running",
    });
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const fieldBox = host.querySelector<HTMLElement>(
        '[data-testid="composer-field-box"]',
      )!;
      expect(fieldBox.querySelector(".zavod-composer-runline")).not.toBeNull();

      stores.session.session = makeSession({
        id: "sess-runline-1",
        status: "idle",
      });
      await flushAll();
      expect(fieldBox.querySelector(".zavod-composer-runline")).toBeNull();
    } finally {
      unmount(component);
    }
  });
});
