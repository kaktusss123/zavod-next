import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

type SidebarModalBtn = "sidebar-settings-btn";
type CloseMode = "escape" | "close-btn";

describe("Modal focus retention and restoration across breakpoint transitions", () => {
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

  function setupApp(viewportWidth: number, apiOverrides: Parameters<typeof createTestStores>[0] = {}) {
    const stores = createTestStores({
      listPeers: vi.fn<ZavodApi["listPeers"]>().mockResolvedValue({
        localNode: { nodeId: "node-local", name: "work-mac", role: "local" },
        outbound: [],
        inbound: [],
      }),
      ...apiOverrides,
    });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    activateSession(stores, []);
    const layout = new LayoutStore({ viewportWidth, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    return { stores, layout, component };
  }

  async function openFromNarrowDrawer(btnTestId: SidebarModalBtn): Promise<HTMLElement> {
    host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
    await flushAll();
    document.body.querySelector<HTMLButtonElement>(`[data-testid="${btnTestId}"]`)!.click();
    await flushAll();
    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
    expect(dialog).not.toBeNull();
    return dialog;
  }

  async function closeDialog(dialog: HTMLElement, mode: CloseMode): Promise<void> {
    if (mode === "escape") {
      dialog.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    } else {
      dialog
        .querySelector<HTMLButtonElement>(
          'button[aria-label="Закрыть настройки"], button[aria-label="Close"]',
        )!
        .click();
    }
    await flushAll();
  }

  it.each<[SidebarModalBtn, CloseMode]>([
    ["sidebar-settings-btn", "escape"],
    ["sidebar-settings-btn", "close-btn"],
  ])(
    "restores focus to pinned %s on %s after widening 390 -> 1365 without tooltip",
    async (btnTestId, closeMode) => {
      const { layout, component } = setupApp(390);
      try {
        await flushAll();
        const dialog = await openFromNarrowDrawer(btnTestId);
        expect(dialog.contains(document.activeElement)).toBe(true);
        expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

        layout.setViewportWidth(1365);
        await flushAll();
        expect(host.querySelector('[data-testid="sidebar-open-btn"]')).toBeNull();
        expect(dialog.contains(document.activeElement)).toBe(true);

        await closeDialog(dialog, closeMode);
        expect(document.body.querySelector('[role="dialog"]')).toBeNull();
        expect(document.activeElement).toBe(
          host.querySelector<HTMLButtonElement>(`[data-testid="${btnTestId}"]`),
        );
        expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
      } finally {
        unmount(component);
      }
    },
  );

  it("restores sidebar-open-btn on 390 -> 1365 when the pinned sidebar is closed", async () => {
    const { layout, component } = setupApp(1365);
    try {
      layout.closeLeft();
      layout.setViewportWidth(390);
      await flushAll();

      const dialog = await openFromNarrowDrawer("sidebar-settings-btn");
      layout.setViewportWidth(1365);
      await flushAll();
      await closeDialog(dialog, "escape");

      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]'),
      );
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it.each<SidebarModalBtn>(["sidebar-settings-btn"])(
    "restores sidebar-open-btn on reverse transition 1365 -> 390 for %s",
    async (btnTestId) => {
      const { layout, component } = setupApp(1365);
      try {
        await flushAll();
        host.querySelector<HTMLButtonElement>(`[data-testid="${btnTestId}"]`)!.click();
        await flushAll();
        const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
        expect(dialog.contains(document.activeElement)).toBe(true);

        layout.setViewportWidth(390);
        await flushAll();
        expect(dialog.contains(document.activeElement)).toBe(true);

        await closeDialog(dialog, "escape");
        expect(document.activeElement).toBe(
          host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]'),
        );
        expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
      } finally {
        unmount(component);
      }
    },
  );

  it("navigates to home draft and focuses composer when clicking sidebar-new-session-btn from narrow drawer across 390 -> 1365", async () => {
    const { stores, layout, component } = setupApp(390);

    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-new-session-btn"]')!
        .click();
      await flushAll();

      expect(document.body.querySelector('[data-testid="left-drawer"]')).toBeNull();
      expect(stores.session.activeSessionId).toBeNull();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(document.activeElement).toBe(textarea);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      layout.setViewportWidth(1365);
      await flushAll();
      expect(document.activeElement).toBe(textarea);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it.each<[string, string, string | null]>([
    ["left", "sidebar-open-btn", "sidebar-collapse-btn"],
    ["right", "details-toggle-btn", null],
  ])(
    "preserves or transfers %s header toggle focus on 390 -> 1365 without tooltip",
    async (side, openTestId, closeTestId) => {
      const { layout, component } = setupApp(1365);
      try {
        layout.openLeft();
        layout.openRight();
        layout.setViewportWidth(390);
        await flushAll();

        const headerToggle = host.querySelector<HTMLButtonElement>(`[data-testid="${openTestId}"]`)!;
        headerToggle.focus();
        expect(document.activeElement).toBe(headerToggle);

        layout.setViewportWidth(1365);
        await flushAll();

        if (closeTestId) {
          expect(host.querySelector(`[data-testid="${openTestId}"]`)).toBeNull();
          expect(document.activeElement).toBe(
            host.querySelector<HTMLButtonElement>(`[data-testid="${closeTestId}"]`),
          );
        } else {
          // Floating Details keeps details-toggle-btn in header (Zen toggle) and preserves focus on it
          expect(document.activeElement).toBe(
            host.querySelector<HTMLButtonElement>(`[data-testid="${openTestId}"]`),
          );
        }
        expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

        // When the same side is closed in desktop mode, widening keeps focus on its header toggle.
        if (side === "left") layout.closeLeft();
        else layout.closeRight();
        layout.setViewportWidth(390);
        await flushAll();
        const closedSideToggle = host.querySelector<HTMLButtonElement>(`[data-testid="${openTestId}"]`)!;
        closedSideToggle.focus();

        layout.setViewportWidth(1365);
        await flushAll();
        expect(document.activeElement).toBe(closedSideToggle);
      } finally {
        unmount(component);
      }
    },
  );

  it.each<SidebarModalBtn>(["sidebar-settings-btn"])(
    "preserves focus when Escape closes %s right before 390 -> 1365 resize",
    async (btnTestId) => {
      const { layout, component } = setupApp(390);
      try {
        await flushAll();
        const dialog = await openFromNarrowDrawer(btnTestId);

        // Escape lands at 390 (restoring sidebar-open-btn), then resize arrives on the next frame.
        await closeDialog(dialog, "escape");
        expect(document.activeElement).toBe(
          host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]'),
        );

        layout.setViewportWidth(1365);
        await flushAll();
        expect(document.activeElement).toBe(
          host.querySelector<HTMLButtonElement>('[data-testid="sidebar-collapse-btn"]'),
        );
        expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
      } finally {
        unmount(component);
      }
    },
  );
});
