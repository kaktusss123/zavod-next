import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

describe("Responsive shell interaction and geometry", () => {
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

  it("protects horizontal scrolling inside drawer node filters while keeping swipe-to-close elsewhere", async () => {
    const stores = createTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote-1": {
        nodeId: "node-remote-1",
        name: "home-vm-long-name",
        role: "node",
        state: "online",
        nodeEpoch: "epoch-2",
        capabilities: [],
      },
      "node-remote-2": {
        nodeId: "node-remote-2",
        name: "office-workstation-long-name",
        role: "node",
        state: "online",
        nodeEpoch: "epoch-3",
        capabilities: [],
      },
    };
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();

      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(leftDrawer).not.toBeNull();

      const nodeFilters = leftDrawer.querySelector<HTMLElement>(
        '[data-testid="sidebar-node-filters"]',
      )!;
      expect(nodeFilters).not.toBeNull();
      expect(nodeFilters.hasAttribute("data-horizontal-scroll")).toBe(true);

      // Simulate horizontal overflow in the node filter strip
      Object.defineProperty(nodeFilters, "scrollWidth", {
        value: 420,
        configurable: true,
      });
      Object.defineProperty(nodeFilters, "clientWidth", {
        value: 200,
        configurable: true,
      });

      const filterBtn = nodeFilters.querySelector<HTMLButtonElement>("button")!;
      filterBtn.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, clientX: 200, clientY: 120 }),
      );
      filterBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 90, clientY: 120 }),
      );
      filterBtn.dispatchEvent(
        new MouseEvent("pointerup", { bubbles: true, clientX: 90, clientY: 120 }),
      );
      await flushAll();

      // Horizontal swipe inside the overflowing filter strip must NOT close the drawer
      expect(document.body.querySelector('[data-testid="left-drawer"]')).not.toBeNull();

      // Swiping left on the vertical session list outside the horizontal scroller still closes it
      const sessionBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '#zavod-sidebar button[aria-current="true"]',
      )!;
      sessionBtn.dispatchEvent(
        new MouseEvent("pointerdown", { bubbles: true, clientX: 205, clientY: 220 }),
      );
      sessionBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 80, clientY: 220 }),
      );
      sessionBtn.dispatchEvent(
        new MouseEvent("pointerup", { bubbles: true, clientX: 80, clientY: 220 }),
      );
      await flushAll();

      expect(document.body.querySelector('[data-testid="left-drawer"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps empty forms safely centered without top-clipping, omits ZAVOD wordmark on 320px phone sidebar, and exposes disabled submit reasons", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Empty conversation scroller must not apply justify-center (which clips overflowed top content)
      const emptyCard = host.querySelector<HTMLElement>(
        '[data-testid="empty-conversation-column"]',
      )!;
      expect(emptyCard.parentElement?.classList.contains("justify-center")).toBe(false);

      // Phone sidebar header omits ZAVOD wordmark so connection badge cannot collide with search button
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!
        .click();
      await flushAll();
      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      const wsBadge = leftDrawer.querySelector<HTMLElement>(
        '[data-testid="ws-status-badge"]',
      )!;
      const searchBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-search-btn"]',
      )!;
      expect(wsBadge).not.toBeNull();
      expect(searchBtn).not.toBeNull();
      expect(leftDrawer.textContent).not.toContain("ZAVOD");

      // Active empty session keeps composer centered without justify-center on the scrolling container
      activateSession(stores, []);
      layout.closeOverlay();
      await flushAll();

      const composerRegion = host.querySelector<HTMLElement>(
        '[data-testid="composer-region"]',
      )!;
      expect(composerRegion.classList.contains("justify-center")).toBe(false);
      expect(
        host.querySelector<HTMLElement>('[data-testid="composer-footer"]')?.dataset
          .centered,
      ).toBe("true");

      // Disabled submit button exposes its blocking reason via aria-describedby without hover
      const submitBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Send message"]',
      )!;
      expect(submitBtn.disabled).toBe(true);
      const descId = submitBtn.getAttribute("aria-describedby");
      expect(descId).toBeTruthy();
      expect(document.getElementById(descId!)?.textContent).toContain(
        "Enter a message or attach a file",
      );

      // Desktop sidebar still displays both ZAVOD wordmark and connection badge
      layout.setViewportWidth(1365);
      await flushAll();
      const desktopSidebar = host.querySelector<HTMLElement>("#zavod-sidebar")!;
      expect(desktopSidebar.textContent).toContain("ZAVOD");
      expect(
        desktopSidebar.querySelector('[data-testid="ws-status-badge"]'),
      ).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("restores focus to overlay toggle when opened from body or another field and after closing nested modals via Escape", async () => {
    const stores = createTestStores({
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: "node-local", name: "work-mac", role: "local" },
        outbound: [],
        inbound: [],
      }),
    });
    activateSession(stores, []);
    const layout = new LayoutStore({ viewportWidth: 961, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Simulate Safari/WebKit click where document.activeElement stays on document.body
      const sidebarOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-open-btn"]',
      )!;
      (document.activeElement as HTMLElement | null)?.blur?.();
      expect(document.activeElement).toBe(document.body);
      sidebarOpenBtn.click();
      await flushAll();

      const leftDrawer = document.body.querySelector<HTMLElement>(
        '[data-testid="left-drawer"]',
      )!;
      expect(leftDrawer).not.toBeNull();

      leftDrawer.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.activeElement).toBe(sidebarOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Opening drawer via button click while focus is on composer textarea still returns to sidebarOpenBtn
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.focus();
      expect(document.activeElement).toBe(textarea);
      sidebarOpenBtn.click();
      await flushAll();
      document.body
        .querySelector<HTMLElement>('[data-testid="left-drawer"]')!
        .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(document.activeElement).toBe(sidebarOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Open left drawer -> open Create Session modal -> Escape restores sidebar-open-btn
      sidebarOpenBtn.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-new-session-btn"]')!
        .click();
      await flushAll();

      expect(document.body.querySelector('[data-testid="left-drawer"]')).toBeNull();
      const createDialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(createDialog).not.toBeNull();
      createDialog.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[role="dialog"]')).toBeNull();
      expect(document.activeElement).toBe(sidebarOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Open left drawer -> open Peers modal -> Escape closes modal and restores sidebar-open-btn
      sidebarOpenBtn.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-peers-btn"]')!
        .click();
      await flushAll();

      const peersDialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(peersDialog).not.toBeNull();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
      peersDialog.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[role="dialog"]')).toBeNull();
      expect(document.activeElement).toBe(sidebarOpenBtn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("reserves classic scrollbar width across empty/short/long history, reacts to dynamic width changes, and avoids gutter reservation when scrollbar width is 0", async () => {
    const stores = createTestStores();
    const layout = new LayoutStore({
      viewportWidth: 1365,
      scrollbarWidth: 0,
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

      // Overlay / --hide-scrollbars (0px): constant 729px and no gutter reservation on first turn
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("729px");
      expect(shell.style.getPropertyValue("--zavod-scrollbar-reserve")).toBe("0px");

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

      const feedScroll = host.querySelector<HTMLElement>(
        '[data-testid="stream-feed"] .overflow-y-auto',
      )!;
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("729px");
      expect(feedScroll.classList.contains("[scrollbar-gutter:stable]")).toBe(false);

      // Classic 6px scrollbar: reserves 6px -> 723px and enables gutter reservation
      layout.setScrollbarWidth(6);
      await flushAll();
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("723px");
      expect(shell.style.getPropertyValue("--zavod-scrollbar-reserve")).toBe("6px");
      expect(feedScroll.classList.contains("[scrollbar-gutter:stable]")).toBe(true);

      // Dynamic change to 10px classic scrollbar -> 719px
      layout.setScrollbarWidth(10);
      await flushAll();
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("719px");
      expect(shell.style.getPropertyValue("--zavod-scrollbar-reserve")).toBe("10px");

      // Returning to an empty session preserves the measured 10px classic scrollbar width
      stores.session.events = [];
      await flushAll();
      expect(host.querySelector('[data-testid="stream-feed"]')).toBeNull();
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("719px");
      expect(shell.style.getPropertyValue("--zavod-scrollbar-reserve")).toBe("10px");

      // Dynamic change back to 0px overlay -> 729px with zero reserve
      layout.setScrollbarWidth(0);
      await flushAll();
      expect(shell.style.getPropertyValue("--zavod-col-width")).toBe("729px");
      expect(shell.style.getPropertyValue("--zavod-scrollbar-reserve")).toBe("0px");
    } finally {
      unmount(component);
    }
  });
});
