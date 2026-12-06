import { createRawSnippet, flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import Icon from "../ui/Icon.svelte";
import Tooltip from "../ui/Tooltip.svelte";
import {
  activateSession,
  createTestStores,
  flushAll,
} from "./shellFixtures.js";

describe("Shared icons, portaled tooltips, and narrow-screen session header menu", () => {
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

  it("renders shared Lucide icons as decorative SVGs with optional rotation and fill", () => {
    const rotated = mount(Icon, {
      target: host,
      props: { name: "panel-right-open", rotate: 90 },
    });
    const filled = mount(Icon, {
      target: host,
      props: { name: "square", filled: true },
    });

    try {
      flushSync();
      const svgs = host.querySelectorAll("svg");
      expect(svgs.length).toBe(2);
      expect(svgs[0].getAttribute("aria-hidden")).toBe("true");
      expect(svgs[0].getAttribute("focusable")).toBe("false");
      expect(svgs[0].getAttribute("data-icon")).toBe("panel-right-open");
      expect(svgs[0].getAttribute("data-rotate")).toBe("90");
      expect(svgs[1].getAttribute("data-icon")).toBe("square");
      expect(svgs[1].getAttribute("fill")).toBe("currentColor");
    } finally {
      unmount(rotated);
      unmount(filled);
    }
  });

  it("portals tooltips outside overflow-hidden containers, stays open when hovering tooltip, and suppresses on focus restore", async () => {
    vi.useFakeTimers();
    const clippedContainer = document.createElement("div");
    clippedContainer.style.overflow = "hidden";
    host.appendChild(clippedContainer);

    const triggerSnippet = createRawSnippet(() => ({
      render: () => `<button type="button" data-testid="tip-btn">Info</button>`,
    }));

    const component = mount(Tooltip, {
      target: clippedContainer,
      props: {
        text: "Hide session details",
        children: triggerSnippet,
      },
    });

    try {
      flushSync();
      const trigger = clippedContainer.querySelector<HTMLElement>("span")!;
      const btn = clippedContainer.querySelector<HTMLButtonElement>(
        '[data-testid="tip-btn"]',
      )!;

      // Pointer enter opens tooltip portaled outside clippedContainer
      trigger.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 10, clientY: 10 }),
      );
      vi.advanceTimersByTime(150);
      flushSync();

      const tip = document.body.querySelector<HTMLElement>('[role="tooltip"]');
      expect(tip).not.toBeNull();
      expect(tip?.textContent).toContain("Hide session details");
      expect(clippedContainer.contains(tip)).toBe(false);

      // Floating wrapper sits on the tooltip z-index layer above the pinned header
      const floatingWrapper = tip?.closest<HTMLElement>(
        "[data-bits-floating-content-wrapper]",
      );
      expect(floatingWrapper).not.toBeNull();
      expect(floatingWrapper?.style.zIndex).toBe("var(--zavod-z-tooltip)");

      // Moving pointer into tooltip keeps it open
      trigger.dispatchEvent(new MouseEvent("pointerleave", { bubbles: true }));
      tip!.dispatchEvent(new MouseEvent("pointerenter", { bubbles: true }));
      vi.advanceTimersByTime(250);
      flushSync();
      expect(document.body.querySelector('[role="tooltip"]')).not.toBeNull();

      // Escape dismisses tooltip
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      flushSync();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Keyboard focus on the wrapped child button opens the tooltip, and blur closes it
      btn.focus();
      flushSync();
      expect(document.activeElement).toBe(btn);
      expect(document.body.querySelector('[role="tooltip"]')).not.toBeNull();

      btn.blur();
      flushSync();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Programmatic focus restore must NOT reopen tooltip
      restoreFocusWithoutTooltip(btn);
      flushSync();
      expect(document.activeElement).toBe(btn);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Accessible description is attached directly to the enabled control, not only the wrapper
      const describedBy = btn.getAttribute("aria-describedby");
      expect(describedBy).toBeTruthy();
      expect(trigger.getAttribute("tabindex")).toBeNull();
      expect(trigger.getAttribute("aria-describedby")).toBeNull();
      const descEl = document.getElementById(describedBy!);
      expect(descEl?.textContent).toContain("Hide session details");
    } finally {
      unmount(component);
    }
  });

  it("makes non-interactive and disabled tooltip targets keyboard-focusable with accessible descriptions", async () => {
    const badgeSnippet = createRawSnippet(() => ({
      render: () => `<span data-testid="non-interactive-target">/tmp/workspace</span>`,
    }));

    const nonInteractive = mount(Tooltip, {
      target: host,
      props: {
        text: "/tmp/workspace/long-path",
        detail: "Session directory",
        children: badgeSnippet,
      },
    });

    try {
      await flushAll();
      const target = host.querySelector<HTMLElement>('[data-testid="non-interactive-target"]')!;
      const wrapper = target.parentElement!;

      expect(wrapper.getAttribute("tabindex")).toBe("0");
      const descId = wrapper.getAttribute("aria-describedby");
      expect(descId).toBeTruthy();
      expect(document.getElementById(descId!)?.textContent).toContain("/tmp/workspace/long-path");
      expect(document.getElementById(descId!)?.textContent).toContain("Session directory");

      wrapper.focus();
      await flushAll();
      const tip = document.body.querySelector<HTMLElement>('[role="tooltip"]');
      expect(tip).not.toBeNull();
      expect(tip?.textContent).toContain("/tmp/workspace/long-path");

      wrapper.blur();
      await flushAll();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(nonInteractive);
    }

    // Disabled button keeps aria-describedby on the button and makes the wrapper focusable;
    // when enabled, wrapper tabindex is removed automatically.
    const disabledHost = document.createElement("div");
    host.appendChild(disabledHost);
    const btnSnippet = createRawSnippet(() => ({
      render: () => `<button type="button" disabled data-testid="disabled-tip-btn">Send</button>`,
    }));
    const disabledTip = mount(Tooltip, {
      target: disabledHost,
      props: {
        text: "Send message",
        detail: "Unavailable while node is offline",
        children: btnSnippet,
      },
    });

    try {
      await flushAll();
      const btn = disabledHost.querySelector<HTMLButtonElement>('[data-testid="disabled-tip-btn"]')!;
      const wrapper = btn.parentElement!;

      expect(wrapper.getAttribute("tabindex")).toBe("0");
      const btnDescId = btn.getAttribute("aria-describedby");
      expect(btnDescId).toBeTruthy();
      expect(document.getElementById(btnDescId!)?.textContent).toContain(
        "Unavailable while node is offline",
      );

      wrapper.focus();
      await flushAll();
      expect(document.body.querySelector('[role="tooltip"]')?.textContent).toContain(
        "Unavailable while node is offline",
      );

      // Re-enabling a focused disabled control's wrapper moves focus to the button,
      // removes wrapper tabindex, and keeps aria-describedby on the button.
      btn.disabled = false;
      await flushAll();
      expect(wrapper.getAttribute("tabindex")).toBeNull();
      expect(btn.getAttribute("aria-describedby")).toBe(btnDescId);
      expect(document.activeElement).toBe(btn);
    } finally {
      unmount(disabledTip);
    }
  });

  it("reserves edge toggle space at 320px, keeps rename and delete in title popover without duplicate param selects, and exposes model/access in composer", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Header reserves space on both sides for 44px phone toggles
      const headerTrack = host.querySelector<HTMLElement>(
        '[data-testid="center-header"] .zavod-column-track',
      )!;
      expect(headerTrack.style.paddingLeft).toContain("58px");
      expect(headerTrack.style.paddingRight).toContain("56px");
      expect(host.querySelectorAll("[title]").length).toBe(0);

      // Composer exposes model and permission controls at 320px
      expect(host.querySelector('[data-testid="composer-model"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="composer-access"]')).not.toBeNull();

      // Open title popover menu -> rename, archive, and delete remain without duplicate selects
      const trigger = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-title-menu-trigger"]',
      )!;
      trigger.click();
      await flushAll();

      const menu = document.body.querySelector<HTMLElement>(
        '[data-testid="session-title-menu"]',
      )!;
      expect(menu).not.toBeNull();
      expect(menu.querySelector("select")).toBeNull();

      // Rename action opens inline input inside the reserved header column
      const renameBtn = Array.from(menu.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("Rename session"),
      )!;
      renameBtn.click();
      await flushAll();

      const renameInput = host.querySelector<HTMLInputElement>(
        'input[aria-label="Session title"]',
      )!;
      expect(renameInput).not.toBeNull();
      expect(document.activeElement).toBe(renameInput);

      // Escape cancels rename and returns focus to title trigger
      renameInput.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(host.querySelector('input[aria-label="Session title"]')).toBeNull();
      expect(document.activeElement).toBe(
        host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]'),
      );

      // Reopen menu and confirm delete works
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      const menuAgain = document.body.querySelector<HTMLElement>(
        '[data-testid="session-title-menu"]',
      )!;
      const deleteBtn = Array.from(menuAgain.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("Delete session"),
      )!;
      deleteBtn.click();
      await flushAll();

      const confirmDeleteBtn = Array.from(menuAgain.querySelectorAll("button")).find(
        (b) => b.textContent?.trim() === "Delete",
      )!;
      expect(confirmDeleteBtn).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps header column aligned with composer when toggling pinned Details at 1365px and reserves toggle clearance only when needed", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const layout = new LayoutStore({
      viewportWidth: 1365,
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
      const headerTrack = host.querySelector<HTMLElement>(
        '[data-testid="center-header"] .zavod-column-track',
      )!;

      // At 1365px with left open and Details closed, centered column already clears
      // the right toggle button, so header track must not add asymmetric padding.
      expect(layout.leftOpen).toBe(true);
      expect(layout.rightOpen).toBe(false);
      expect(headerTrack.style.paddingLeft).toBe("");
      expect(headerTrack.style.paddingRight).toBe("");

      // 40 pinned Details toggles keep column width constant and header track symmetric
      const initialColWidth = shell.style.getPropertyValue("--zavod-col-width");
      for (let i = 0; i < 40; i++) {
        layout.toggleRight();
        await flushAll();
        expect(shell.style.getPropertyValue("--zavod-col-width")).toBe(initialColWidth);
        expect(headerTrack.style.paddingLeft).toBe("");
        expect(headerTrack.style.paddingRight).toBe("");
      }

      // At 1148px with left closed and Details open, natural left edge is 31px < 46px,
      // so header reserves 46px on the left to avoid overlapping the sidebar toggle button.
      layout.setViewportWidth(1148);
      layout.closeLeft();
      layout.openRight();
      await flushAll();
      expect(headerTrack.style.paddingLeft).toBe("46px");
      expect(headerTrack.style.paddingRight).toBe("");
    } finally {
      unmount(component);
    }
  });

  it("preserves focus and button DOM identity when Tooltip disabled prop toggles dynamically", async () => {
    const { createTooltipToggleState } = await import(
      "./tooltipToggleState.svelte.js"
    );
    const state = createTooltipToggleState(false);

    const btnSnippet = createRawSnippet(() => ({
      render: () =>
        `<button type="button" disabled data-testid="dynamic-tip-btn">Action</button>`,
    }));
    const otherBtn = document.createElement("button");
    otherBtn.type = "button";
    otherBtn.textContent = "Other";
    host.appendChild(otherBtn);

    const tipHost = document.createElement("div");
    host.appendChild(tipHost);
    const component = mount(Tooltip, {
      target: tipHost,
      props: {
        text: "Action unavailable",
        detail: "Waiting for active turn",
        get disabled() {
          return state.disabled;
        },
        children: btnSnippet,
      },
    });

    try {
      await flushAll();

      // Initially button is disabled and wrapped in an active Tooltip (disabled={false})
      const btnBefore = tipHost.querySelector<HTMLButtonElement>(
        '[data-testid="dynamic-tip-btn"]',
      )!;
      expect(btnBefore).not.toBeNull();
      expect(btnBefore.disabled).toBe(true);

      const wrapper = btnBefore.parentElement!;
      expect(wrapper.getAttribute("tabindex")).toBe("0");

      // Focus the tooltip wrapper for the disabled button
      wrapper.focus();
      await flushAll();
      expect(document.activeElement).toBe(wrapper);

      // Enable button and disable Tooltip -> focus moves to the same button DOM node
      btnBefore.disabled = false;
      state.disabled = true;
      await flushAll();

      const btnAfter = tipHost.querySelector<HTMLButtonElement>(
        '[data-testid="dynamic-tip-btn"]',
      )!;
      expect(btnAfter).toBe(btnBefore);
      expect(btnAfter.disabled).toBe(false);
      expect(document.activeElement).toBe(btnAfter);
      expect(wrapper.getAttribute("tabindex")).toBeNull();
      expect(btnAfter.getAttribute("aria-describedby")).toBeNull();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Normal blur on an enabled button (e.g. clicking canvas) must not bounce focus onto wrapper
      btnAfter.blur();
      btnAfter.dispatchEvent(
        new FocusEvent("focusout", { bubbles: true, relatedTarget: null }),
      );
      await flushAll();
      expect(document.activeElement).toBe(document.body);

      // Re-focus enabled button, then disable button and re-enable Tooltip -> Chromium blurs
      // disabled button with relatedTarget === null; focus moves back to focusable tooltip wrapper.
      btnAfter.focus();
      expect(document.activeElement).toBe(btnAfter);
      btnAfter.disabled = true;
      state.disabled = false;
      await flushAll();
      expect(btnAfter.disabled).toBe(true);
      expect(wrapper.getAttribute("tabindex")).toBe("0");
      btnAfter.blur();
      btnAfter.dispatchEvent(
        new FocusEvent("focusout", { bubbles: true, relatedTarget: null }),
      );
      await flushAll();
      expect(document.activeElement).toBe(wrapper);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Moving focus away to another control (normal Tab) must not be intercepted
      otherBtn.focus();
      wrapper.dispatchEvent(
        new FocusEvent("focusout", { bubbles: true, relatedTarget: otherBtn }),
      );
      await flushAll();
      expect(document.activeElement).toBe(otherBtn);
    } finally {
      unmount(component);
    }
  });
});
