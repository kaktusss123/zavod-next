import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, SessionSummary } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import { buildSearchPaletteResults } from "../../lib/searchPalette.js";
import { SnoozeStore } from "../../stores/snooze.svelte.js";
import SessionHeader from "../feed/SessionHeader.svelte";
import CommandPalette from "../search/CommandPalette.svelte";
import NodeSwitcher from "../sidebar/NodeSwitcher.svelte";
import Sidebar from "../sidebar/Sidebar.svelte";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";
import { createMicrotaskFlusher } from "./flushMicrotasks.js";

const flushFake = createMicrotaskFlusher(4);

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Default session",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 1, requiresConfirmation: false },
    projectCount: 1,
    firstProjectName: "zavod",
    createdAt: "2026-12-10T00:00:00Z",
    updatedAt: "2026-12-10T00:00:00Z",
    ...overrides,
  };
}

function dispatchPointer(
  el: HTMLElement,
  type: "pointerenter" | "pointerleave",
  pointerType = "mouse",
): void {
  const event = new MouseEvent(type, { bubbles: false });
  Object.defineProperty(event, "pointerType", {
    configurable: true,
    value: pointerType,
  });
  el.dispatchEvent(event);
}

describe("SessionHeader, Sidebar drawers, Snooze, CommandPalette & NodeSwitcher", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.localStorage.clear();
  });

  afterEach(() => {
    host.remove();
    vi.useRealTimers();
    vi.restoreAllMocks();
    window.localStorage.clear();
  });

  it("renders full untruncated session title at the top of SessionHeader dropdown, supports snooze digit/arrow shortcuts and custom snooze input", async () => {
    vi.useFakeTimers();
    const now = new Date(2026, 11, 10, 12, 0, 0, 0).getTime();
    vi.setSystemTime(now);

    const stores = createTestStores();
    const longTitle =
      "Very long untruncated session title that cannot fit inside a narrow mobile header bar without wrapping cleanly";
    const session = makeSession({ id: "sess-long", title: longTitle });
    const summary = makeSummary({ id: "sess-long", title: longTitle });
    activateSession(stores, [], { id: "sess-long", title: longTitle });

    const mounted = mount(SessionHeader, {
      target: host,
      props: {
        session,
        sessionStore: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        summary,
        wsConnected: true,
        summarySynced: true,
        node: stores.shell.nodes["node-local"],
        writeEnabled: true,
      },
    });

    try {
      await flushFake();
      host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
      await flushFake();

      const fullTitleEl = document.body.querySelector<HTMLElement>(
        '[data-testid="session-header-full-title"]',
      )!;
      expect(fullTitleEl).not.toBeNull();
      expect(fullTitleEl.textContent?.trim()).toBe(longTitle);

      // Open snooze submenu -> presets have aria-keyshortcuts="1".."N"
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="session-header-snooze-btn"]')!
        .click();
      await flushFake();

      const snoozeMenu = document.body.querySelector<HTMLElement>(
        '[data-testid="session-header-snooze-menu"]',
      )!;
      const presetButtons = Array.from(
        snoozeMenu.querySelectorAll<HTMLButtonElement>("button[data-snooze-preset]"),
      );
      expect(presetButtons.length).toBeGreaterThanOrEqual(4);
      expect(presetButtons[0]?.getAttribute("aria-keyshortcuts")).toBe("1");
      expect(presetButtons[1]?.getAttribute("aria-keyshortcuts")).toBe("2");

      // ArrowDown / End / Home keyboard navigation across menu buttons
      const allMenuButtons = Array.from(
        snoozeMenu.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
      );
      allMenuButtons[0]!.focus();
      snoozeMenu.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
      expect(document.activeElement).toBe(allMenuButtons[1]);
      snoozeMenu.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
      expect(document.activeElement).toBe(allMenuButtons[allMenuButtons.length - 1]);
      snoozeMenu.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }));
      expect(document.activeElement).toBe(allMenuButtons[0]);

      // Meta+2 must NOT trigger preset shortcut
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "2", metaKey: true, bubbles: true }),
      );
      await flushFake();
      expect(stores.snooze.get("node-local", "sess-long")).toBeNull();

      // Plain digit "2" immediately selects 2nd preset (3h) and closes menu
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "2", bubbles: true }));
      await flushFake();
      expect(stores.snooze.get("node-local", "sess-long")).toEqual({
        kind: "timed",
        untilMs: now + 3 * 60 * 60 * 1000,
      });
      expect(document.body.querySelector('[data-testid="session-title-menu"]')).toBeNull();

      // Reopen -> Snooze -> Custom snooze input with live preview & validation
      host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
      await flushFake();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="session-header-snooze-btn"]')!
        .click();
      await flushFake();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="session-header-snooze-custom-btn"]')!
        .click();
      await flushFake();

      const customInput = document.body.querySelector<HTMLInputElement>(
        '[data-testid="session-header-snooze-custom-input"]',
      )!;
      const submitBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-snooze-custom-submit"]',
      )!;
      expect(customInput).not.toBeNull();

      // Typing digits inside the custom input must NOT trigger digit shortcuts
      customInput.value = "31.02";
      customInput.dispatchEvent(new Event("input", { bubbles: true }));
      customInput.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true }));
      await flushFake();
      expect(submitBtn.disabled).toBe(true);
      expect(
        document.body.querySelector('[data-testid="session-header-snooze-custom-error"]'),
      ).not.toBeNull();

      // Valid natural input "завтра 14:30" enables preview & submit
      customInput.value = "завтра 14:30";
      customInput.dispatchEvent(new Event("input", { bubbles: true }));
      await flushFake();
      expect(submitBtn.disabled).toBe(false);
      expect(
        document.body.querySelector('[data-testid="session-header-snooze-custom-preview"]')
          ?.textContent,
      ).toContain("14:30");

      document.body
        .querySelector<HTMLFormElement>('[data-testid="session-header-snooze-custom-form"]')!
        .dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await flushFake();
      expect(stores.snooze.get("node-local", "sess-long")).toEqual({
        kind: "timed",
        untilMs: new Date(2026, 11, 11, 14, 30, 0, 0).getTime(),
      });
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("opens one phone list with all waiting groups and keeps the archive separate", async () => {
    const stores = createTestStores();
    const node = "node-local";
    stores.shell.sessionsByNode = { [node]: [
      makeSummary({ id: "normal" }),
      makeSummary({ id: "timer" }),
      makeSummary({ id: "manual" }),
      makeSummary({ id: "watch", schedule: { kind: "review", count: 1, automatic: 0, waiting: true, target: "!125" } }),
      makeSummary({ id: "old", archivedAt: new Date().toISOString() }),
    ] };
    stores.snooze.snoozeForever(node, "manual", { silent: true });
    stores.snooze.snoozeForever(node, "watch", { silent: true });
    stores.snooze.snoozeTimed(node, "timer", Date.now() + 60000, { silent: true });
    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws, shell: stores.shell, session: stores.session, isPhone: true,
        archive: stores.archive, snooze: stores.snooze,
        onOpenCreate: vi.fn(), onSelectSession: vi.fn(),
      },
    });
    const button = (id: string) => host.querySelector<HTMLButtonElement>('[data-testid="' + id + '"]');
    try {
      await flushAll();
      expect(button("phone-waits-toggle")?.textContent).toMatch(/Отложенные\s*3/);
      expect(button("snoozed-events-toggle")).toBeNull();
      button("phone-waits-toggle")!.click();
      await flushAll();
      const list = button("phone-waits-list")!;
      expect([...list.querySelectorAll("section")].map(s => s.getAttribute("aria-label"))).toEqual(["По времени", "Ждут события", "Без срока"]);
      expect(list.querySelectorAll("[data-session-select-btn]")).toHaveLength(3);
      expect(button("archive-group-toggle")).toBeNull();
      button("phone-waits-back")!.click();
      await flushAll();
      expect(document.activeElement).toBe(button("phone-waits-toggle"));
      button("archive-group-toggle")!.click();
      await flushAll();
      expect(button("archive-panel")).not.toBeNull();
      expect(button("phone-waits-toggle")).toBeNull();
      expect(button("sidebar-main-list")).toBeNull();
      button("archive-group-toggle")!.click();
      await flushAll();
      expect(button("sidebar-main-list")).not.toBeNull();
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("groups only hidden sessions by wait and keeps active subscriptions visible", async () => {
    const stores = createTestStores();
    const nextAt = new Date(Date.now() + 86_400_000).toISOString();
    const watch = { kind: "review", target: "125", count: 2, automatic: 1, waiting: true, nextAt };
    const check = { ...watch, kind: "review_check", count: 1, automatic: 0 };
    const timer = { ...check, kind: "timer", dailyAt: "09:00:00", nextAt: new Date(Date.now() + 60_000).toISOString() };
    const discussion = { ...check, kind: "review", target: "!42", nextAt: undefined };
    const local = "node-local";
    for (const id of ["timer", "check", "review", "discussion", "manual"]) {
      stores.snooze.snoozeForever(local, id, { silent: true });
    }
    stores.shell.sessionsByNode = {
      [local]: [
        makeSummary({ id: "timer", schedule: timer }),
        makeSummary({ id: "check", schedule: check }),
        makeSummary({ id: "review", schedule: watch }),
        makeSummary({ id: "discussion", schedule: discussion }),
        makeSummary({ id: "manual", schedule: { ...watch, waiting: false } }),
        makeSummary({ id: "active", schedule: { ...timer, waiting: false, automatic: 1 } }),
      ],
    };
    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws, shell: stores.shell, session: stores.session,
        archive: stores.archive, snooze: stores.snooze,
        onOpenCreate: vi.fn(), onSelectSession: vi.fn(),
      },
    });
    const group = (key: string) => host.querySelector<HTMLElement>('[data-testid="snoozed-' + key + '-section"]');
    const toggle = (key: string) => group(key)!.querySelector("button")!.click();
    const label = (id: string) => host.querySelector('[data-testid="session-card-node-local-' + id + '"] [data-testid="card-schedule"]')?.textContent;
    try {
      await flushAll();
      expect(label("active")).toContain("Автозапуск");
      expect(group("timed")?.textContent).toMatch(/По времени\s*2/);
      expect(group("events")?.textContent).toMatch(/Ждут события\s*2/);
      expect(group("forever")?.textContent).toMatch(/Без срока\s*1/);
      toggle("events");
      await flushAll();
      expect(label("discussion")).toContain("Ждёт ответа в MR !42");
      expect(label("discussion")).not.toContain("напомнить");
      expect(label("review")).toMatch(/Ждёт ревью PR #125 · напомнить завтра в .*ещё 1 автоматизация · С автозапуском агента — 1/);
      const wait = group("events")!.querySelector('[data-testid="session-card-node-local-review"] [data-testid="card-snooze-until"]');
      expect(wait?.textContent).toContain("ещё 1 автоматизация");
      expect(wait?.textContent).not.toContain("автозапуск");
      toggle("timed");
      await flushAll();
      expect(group("timed")!.querySelector('[data-testid="card-schedule"]')?.textContent).toContain("Ежедневно в 09:00");
      expect(label("check")).toContain("Проверка ревью PR #125");
      expect(label("review")).toBeUndefined();
      stores.archive.searchQuery = "#125";
      await flushAll();
      expect(host.querySelectorAll("[data-session-select-btn]")).toHaveLength(3);
      expect(label("timer")).toBeUndefined();
      expect(label("review")).toBeDefined();
      host.querySelector<HTMLButtonElement>('[data-testid="session-unsnooze-btn-node-local-review"]')!.click();
      expect(stores.snooze.undoToast).toBeNull();
      await flushAll();
      expect(group("events")).toBeNull();
      expect(label("review")).toBeDefined();
      expect(host.querySelectorAll("[data-session-select-btn]")).toHaveLength(3);
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("enforces mutually exclusive bottom drawers, auto-opens matching drawers during search, and restores activeDrawer on clear", async () => {
    const stores = createTestStores();
    const until = Date.now() + 2 * 3_600_000;
    stores.snooze.snoozeTimed("node-local", "timed-1", until, { silent: true });
    stores.snooze.snoozeForever("node-local", "keep-1", { silent: true });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "active-1", title: "Active item" }),
        makeSummary({ id: "timed-1", title: "Timed alpha" }),
        makeSummary({ id: "keep-1", title: "Forever alpha" }),
        makeSummary({
          id: "arch-1",
          title: "Archived alpha",
          archivedAt: "2026-12-09T12:00:00Z",
        }),
      ],
    };

    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });

    try {
      await flushAll();
      const timedToggle = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="snoozed-timed-toggle"]')!;
      const keepToggle = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="snoozed-forever-toggle"]')!;
      const archToggle = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="archive-group-toggle"]')!;

      // Open timed -> only timed is open
      timedToggle().click();
      await flushAll();
      expect(timedToggle().getAttribute("aria-expanded")).toBe("true");
      expect(keepToggle().getAttribute("aria-expanded")).toBe("false");
      expect(archToggle().getAttribute("aria-expanded")).toBe("false");

      // Open forever -> timed closes automatically
      keepToggle().click();
      await flushAll();
      expect(timedToggle().getAttribute("aria-expanded")).toBe("false");
      expect(keepToggle().getAttribute("aria-expanded")).toBe("true");
      expect(archToggle().getAttribute("aria-expanded")).toBe("false");

      // Open archive -> forever closes automatically
      archToggle().click();
      await flushAll();
      expect(timedToggle().getAttribute("aria-expanded")).toBe("false");
      expect(keepToggle().getAttribute("aria-expanded")).toBe("false");
      expect(archToggle().getAttribute("aria-expanded")).toBe("true");

      // Switch active drawer back to "timed", then enter sidebar search "alpha"
      timedToggle().click();
      await flushAll();
      expect(timedToggle().getAttribute("aria-expanded")).toBe("true");

      stores.archive.searchOpen = true;
      stores.archive.searchQuery = "alpha";
      await flushAll();

      // Matching timed, forever, and archive search group auto-open
      expect(timedToggle().getAttribute("aria-expanded")).toBe("true");
      expect(keepToggle().getAttribute("aria-expanded")).toBe("true");
      expect(
        host
          .querySelector<HTMLButtonElement>('[data-testid="sidebar-search-archive-toggle"]')
          ?.getAttribute("aria-expanded"),
      ).toBe("true");

      // Manually collapse "keep" during search -> stays collapsed during search
      keepToggle().click();
      await flushAll();
      expect(keepToggle().getAttribute("aria-expanded")).toBe("false");
      expect(timedToggle().getAttribute("aria-expanded")).toBe("true");

      // Clearing search restores prior activeDrawer ("timed" open, "keep" & "archive" closed)
      stores.archive.searchQuery = "";
      await flushAll();
      expect(timedToggle().getAttribute("aria-expanded")).toBe("true");
      expect(keepToggle().getAttribute("aria-expanded")).toBe("false");
      expect(archToggle().getAttribute("aria-expanded")).toBe("false");

      // Clicking open drawer header again closes it
      timedToggle().click();
      await flushAll();
      expect(timedToggle().getAttribute("aria-expanded")).toBe("false");
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it.each([true, false])("places card snooze on the available axis and accepts a custom duration (phone=%s)", async (isPhone) => {
    vi.useFakeTimers();
    const now = new Date(2026, 11, 10, 12).getTime();
    vi.setSystemTime(now);
    const stores = createTestStores();
    stores.shell.sessionsByNode = { "node-local": [makeSummary()] };
    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        isPhone,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });
    try {
      await flushFake();
      host.querySelector<HTMLButtonElement>('[data-testid="session-snooze-btn-node-local-sess-1"]')!.click();
      await flushFake();
      const menu = document.body.querySelector<HTMLElement>('[data-testid="session-snooze-menu"]')!;
      expect(isPhone ? ["top", "bottom"] : ["left", "right"]).toContain(menu.dataset.side);
      const floatingWrapper = menu.closest<HTMLElement>("[data-bits-floating-content-wrapper]");
      expect(floatingWrapper).not.toBeNull();
      expect(floatingWrapper?.style.zIndex).toBe("var(--zavod-z-popover-top)");
      expect(menu.classList.contains("z-[var(--zavod-z-popover-top)]")).toBe(true);
      menu.querySelector<HTMLButtonElement>('[data-testid="session-card-snooze-custom-btn"]')!.click();
      await flushFake();
      const input = menu.querySelector<HTMLInputElement>('[data-testid="session-card-snooze-custom-input"]')!;
      input.value = "45м";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await flushFake();
      menu.querySelector<HTMLButtonElement>('[data-testid="session-card-snooze-custom-submit"]')!.click();
      await flushFake();
      expect(stores.snooze.get("node-local", "sess-1")).toEqual({
        kind: "timed",
        untilMs: now + 45 * 60_000,
      });
      expect(menu.isConnected).toBe(false);
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("auto-wakes snoozed sessions on waiting_input/error transitions, renders snooze undo toast with pause/reduced-motion/undo, and supports card digit shortcuts", async () => {
    vi.useFakeTimers();
    const start = new Date(2026, 11, 10, 12, 0, 0, 0).getTime();
    vi.setSystemTime(start);

    const stores = createTestStores();
    stores.snooze.snoozeTimed("node-local", "already-wait", start + 3_600_000, { silent: true });
    stores.snooze.snoozeTimed("node-local", "run-1", start + 3_600_000, { silent: true });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "already-wait", title: "Already waiting", status: "waiting_input" }),
        makeSummary({ id: "run-1", title: "Background run", status: "running" }),
        makeSummary({ id: "active-card", title: "Active card", status: "idle" }),
      ],
    };

    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });

    try {
      await flushFake();
      // First mount must NOT wake already-waiting snoozed session
      expect(stores.snooze.get("node-local", "already-wait")).not.toBeNull();
      expect(stores.snooze.get("node-local", "run-1")).not.toBeNull();

      // Transition run-1 from running -> waiting_input wakes it automatically
      stores.shell.sessionsByNode = {
        "node-local": [
          makeSummary({ id: "already-wait", title: "Already waiting", status: "waiting_input" }),
          makeSummary({ id: "run-1", title: "Background run", status: "waiting_input" }),
          makeSummary({ id: "active-card", title: "Active card", status: "idle" }),
        ],
      };
      await flushFake();
      expect(stores.snooze.get("node-local", "already-wait")).not.toBeNull();
      expect(stores.snooze.get("node-local", "run-1")).toBeNull();

      // Open SessionCard snooze popover and trigger preset 1 via keyboard digit "1"
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-snooze-btn-node-local-active-card"]')!
        .click();
      await flushFake();
      const cardMenu = document.body.querySelector<HTMLElement>(
        '[data-testid="session-snooze-menu"]',
      )!;
      expect(
        cardMenu.querySelector('button[data-snooze-preset]')?.getAttribute("aria-keyshortcuts"),
      ).toBe("1");

      window.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true }));
      await flushFake();
      expect(stores.snooze.get("node-local", "active-card")).toEqual({
        kind: "timed",
        untilMs: start + 3_600_000,
      });

      // Undo toast renders above the bottom snooze/archive drawers with "До ..." wording and pauses on hover
      const toast = host.querySelector<HTMLElement>('[data-testid="snooze-undo-toast"]')!;
      const timedSection = host.querySelector<HTMLElement>('[data-testid="snoozed-timed-section"]')!;
      expect(toast).not.toBeNull();
      expect(timedSection).not.toBeNull();
      expect(Boolean(toast.compareDocumentPosition(timedSection) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
      expect(
        toast.querySelector('[data-testid="snooze-undo-message"]')?.textContent?.trim(),
      ).toMatch(/^До /);

      dispatchPointer(toast, "pointerenter", "mouse");
      flushSync();
      expect(toast.dataset.paused).toBe("true");
      vi.advanceTimersByTime(3000);
      flushSync();
      expect(stores.snooze.undoToast?.remainingMs).toBe(6500);

      dispatchPointer(toast, "pointerleave", "mouse");
      flushSync();
      expect(toast.dataset.paused).toBe("false");

      // Under reduced motion, progress quantizes into 13 discrete steps
      vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
        matches: query === "(prefers-reduced-motion: reduce)",
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(),
      }));
      vi.advanceTimersByTime(250);
      flushSync();
      const progressBar = toast.querySelector<HTMLElement>('[data-testid="snooze-undo-progress"]')!;
      const remainingVar = Number.parseFloat(progressBar.style.getPropertyValue("--remaining"));
      expect(Math.round(remainingVar * 13) / 13).toBeCloseTo(remainingVar, 5);

      // Clicking "Отменить" restores exact unsnoozed state
      toast.querySelector<HTMLButtonElement>('[data-testid="snooze-undo-btn"]')!.click();
      await flushFake();
      expect(stores.snooze.get("node-local", "active-card")).toBeNull();
      expect(host.querySelector('[data-testid="snooze-undo-toast"]')).toBeNull();
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("renders forever and timed snooze states in CommandPalette with muted icons, aria-description, and remaining badge", async () => {
    vi.useFakeTimers();
    const now = new Date(2026, 11, 10, 12, 0, 0, 0).getTime();
    vi.setSystemTime(now);

    const snooze = new SnoozeStore();
    snooze.snoozeForever("node-mac", "sess-review", { silent: true });
    snooze.snoozeForever("node-mac", "sess-forever", { silent: true });
    snooze.snoozeTimed("node-mac", "sess-timed", now + 75 * 60_000, { silent: true });

    const nodes: NodeInfo[] = [
      { nodeId: "node-mac", name: "Mac", role: "local", state: "online", capabilities: [] },
    ];
    const result = buildSearchPaletteResults({
      query: "",
      nodeFilter: "all",
      nodes,
      sessionsByNode: {
        "node-mac": [
          makeSummary({
            id: "sess-review", nodeId: "node-mac", title: "Review task",
            schedule: { kind: "review", target: "125", count: 1, automatic: 0, waiting: true },
          }),
          makeSummary({ id: "sess-forever", nodeId: "node-mac", title: "Forever task", status: "waiting_input" }),
          makeSummary({ id: "sess-timed", nodeId: "node-mac", title: "Timed task", status: "running" }),
          makeSummary({ id: "sess-live", nodeId: "node-mac", title: "Live task", status: "running", scheduleAlert: "work_interrupted" }),
        ],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      getSnooze: (nodeId, sessionId) => snooze.get(nodeId, sessionId, now),
    });

    const mounted = mount(CommandPalette, {
      target: host,
      props: {
        open: true,
        query: "",
        selectedIndex: 0,
        result,
        snooze,
        onQueryChange: vi.fn(),
        onSelectedIndexChange: vi.fn(),
        onClearNodeFilter: vi.fn(),
        onSelectItem: vi.fn(),
        onJumpToPhrase: vi.fn(),
        onClose: vi.fn(),
      },
    });

    try {
      await flushFake();
      const rows = Array.from(
        document.body.querySelectorAll<HTMLElement>('[data-testid="command-palette-item"][data-palette-kind="session"]'),
      );
      const foreverRow = rows.find((r) => r.textContent?.includes("Forever task"))!;
      const timedRow = rows.find((r) => r.textContent?.includes("Timed task"))!;
      const liveRow = rows.find((r) => r.textContent?.includes("Live task"))!;

      const reviewRow = rows.find((r) => r.textContent?.includes("Review task"))!;
      expect(reviewRow.querySelector('[role="option"]')?.getAttribute("aria-description")).toBe(
        "Ждёт ревью PR #125",
      );

      // Forever-snoozed: muted icon box, no colored signal, aria-description="Отложено без срока"
      expect(foreverRow.dataset.st).toBe("idle");
      expect(foreverRow.dataset.snooze).toBe("forever");
      expect(foreverRow.querySelector(".palIconBoxL")?.classList.contains("palIconMutedL")).toBe(true);
      expect(foreverRow.querySelector('[role="option"]')?.getAttribute("aria-description")).toBe(
        "Отложено без срока",
      );
      expect(foreverRow.querySelector('[data-testid="palette-snooze-badge"]')).toBeNull();

      // Timed-snoozed: muted icon box, alarm icon + "1 ч 15 мин" badge + tooltip "До ..."
      expect(timedRow.dataset.st).toBe("idle");
      expect(timedRow.dataset.snooze).toBe("until");
      expect(timedRow.querySelector(".palIconBoxL")?.classList.contains("palIconMutedL")).toBe(true);
      const badge = timedRow.querySelector<HTMLElement>('[data-testid="palette-snooze-badge"]')!;
      expect(badge).not.toBeNull();
      expect(badge.textContent?.trim()).toBe("1 ч 15 мин");
      expect(badge.dataset.snoozeUntil).toMatch(/^До /);
      expect(badge.querySelector("svg")).not.toBeNull();

      // Hovering the timed-snooze badge opens its tooltip above the CommandPalette modal layer
      badge.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 10, clientY: 10 }),
      );
      vi.advanceTimersByTime(350);
      await flushFake();
      const paletteTip = document.body.querySelector<HTMLElement>(".zavod-palette-snooze-tip");
      expect(paletteTip).not.toBeNull();
      expect(paletteTip?.textContent?.trim()).toBe(badge.dataset.snoozeUntil);
      const paletteTipWrapper = paletteTip?.closest<HTMLElement>(
        "[data-bits-floating-content-wrapper]",
      );
      expect(paletteTipWrapper).not.toBeNull();
      expect(paletteTipWrapper?.style.zIndex).toBe("calc(var(--zavod-z-modal) + 20)");

      // Non-snoozed live session retains its colored running signal
      expect(liveRow.dataset.st).toBe("running");
      expect(liveRow.querySelector(".text-status-warning-text")?.textContent).toContain("Запуск прерван");
      expect(liveRow.querySelector(".palIconBoxL")?.classList.contains("palIconMutedL")).toBe(false);
    } finally {
      unmount(mounted);
      snooze.destroy();
    }
  });

  it("renders colored activity counters on expanded Все узлы option in NodeSwitcher matching the collapsed trigger", async () => {
    const nodes: NodeInfo[] = [
      { nodeId: "node-a", name: "Mac", role: "local", state: "online", capabilities: [] },
      { nodeId: "node-b", name: "VM", role: "node", state: "online", capabilities: [] },
    ];
    const mounted = mount(NodeSwitcher, {
      target: host,
      props: {
        nodes,
        localNodeId: "node-a",
        selectedNodeFilter: "all",
        open: true,
        signals: {
          waiting: 2,
          error: 1,
          result: 0,
          running: 3,
          uncertain: 0,
          active: 6,
          archived: 0,
          offlineNodeCount: 0,
          awaitingSyncNodeCount: 0,
          wsDisconnected: false,
          byNode: {
            "node-a": { waiting: 1, error: 1, result: 0, running: 2, uncertain: 0, active: 4, archived: 0 },
            "node-b": { waiting: 1, error: 0, result: 0, running: 1, uncertain: 0, active: 2, archived: 0 },
          },
        },
        nodeSummarySynced: { "node-a": true, "node-b": true },
        onSelectNode: vi.fn(),
        onToggleOpen: vi.fn(),
      },
    });

    try {
      await flushAll();
      const allOption = host.querySelector<HTMLElement>('[data-testid="node-option-all"]')!;
      const allCounters = allOption.querySelector<HTMLElement>('[data-testid="node-option-all-counters"]')!;
      expect(allCounters).not.toBeNull();
      expect(allCounters.querySelector('[data-signal="waiting"]')?.textContent).toContain("2");
      expect(allCounters.querySelector('[data-signal="error"]')?.textContent).toContain("1");
      expect(allCounters.querySelector('[data-signal="result"]')).toBeNull();
      expect(allCounters.querySelector('[data-signal="running"]')?.textContent).toContain("3");
      expect(allOption.textContent).toContain("6");
    } finally {
      unmount(mounted);
    }
  });

  it("shows a missed reminder on the first sidebar render and acknowledges it on selection", async () => {
    const stores = createTestStores();
    const persistSnooze = vi.fn(async () => ({ seq: 2, nodeEpoch: "ep" }));
    const snooze = new SnoozeStore({ persistSnooze });
    const until = new Date(Date.now() - 3_600_000).toISOString();
    const item = makeSummary({ snoozeWokenAt: until });
    stores.shell.sessionsByNode = { "node-local": [item] };
    snooze.syncNodeSnapshot("node-local", "ep", 1, [item]);
    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });
    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-1"]')!;
      expect(card.dataset.snoozeWoken).toBe("true");
      card.querySelector<HTMLButtonElement>('[data-session-select-btn="true"]')!.click();
      await flushAll();
      expect(card.dataset.snoozeWoken).toBeUndefined();
      expect(persistSnooze).toHaveBeenCalledExactlyOnceWith("node-local", "sess-1", { mode: "ack", until });
    } finally {
      unmount(mounted);
      snooze.destroy();
    }
  });

  it("keeps card actions visible with amber alarm icon and tooltip text when a timed snooze expires, and clears on card selection", async () => {
    vi.useFakeTimers();
    const start = new Date(2026, 11, 10, 16, 30, 0, 0).getTime();
    const wakeAt = new Date(2026, 11, 10, 19, 30, 0, 0).getTime();
    vi.setSystemTime(start);

    const stores = createTestStores();
    const onSelectSession = vi.fn();
    stores.snooze.snoozeTimed("node-local", "woken-card", wakeAt, { silent: true });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({
          id: "woken-card",
          title: "Snoozed for three hours",
          task: { key: "WEB-31", source: "jira", url: "https://jira.example/browse/WEB-31" },
          status: "idle",
          result: { turnId: "t1", status: "completed", text: "Done" },
        }),
      ],
    };

    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        onOpenCreate: vi.fn(),
        onSelectSession,
      },
    });

    try {
      await flushFake();
      // While snoozed, card lives in timed drawer (closed), not main active list
      expect(host.querySelector('[data-testid="session-card-node-local-woken-card"]')).toBeNull();

      // Advance 3 hours -> card returns to active list with woken amber state
      vi.advanceTimersByTime(3 * 60 * 60 * 1000 + 100);
      await flushFake();

      const card = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-woken-card"]',
      )!;
      expect(card).not.toBeNull();
      expect(card.dataset.snoozeWoken).toBe("true");

      const actionWrap = card.querySelector<HTMLElement>(".zavod-card-action")!;
      expect(actionWrap.className).toContain("opacity-100!");
      expect(actionWrap.className).toContain("pointer-events-auto!");

      const snoozeBtn = card.querySelector<HTMLButtonElement>(
        '[data-testid="session-snooze-btn-node-local-woken-card"]',
      )!;
      const archiveBtn = card.querySelector<HTMLButtonElement>(
        '[data-testid="session-archive-btn-node-local-woken-card"]',
      )!;
      expect(snoozeBtn.dataset.snoozeWoken).toBe("true");
      expect(snoozeBtn.classList.contains("zavod-card-action-btn-woken")).toBe(true);
      expect(archiveBtn).not.toBeNull();

      // Accessible tooltip description & rendered amber tooltip on the alarm button carry the exact copy
      const descId = snoozeBtn.getAttribute("aria-describedby");
      expect(descId).toBeTruthy();
      expect(document.getElementById(descId!)?.textContent).toContain(
        "Напоминание сработало в 19:30",
      );
      const tooltipWrapper = snoozeBtn.closest<HTMLElement>(".zavod-tooltip-trigger")!;
      tooltipWrapper.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 10, clientY: 10 }),
      );
      vi.advanceTimersByTime(200);
      await flushFake();
      const amberTooltipEl = Array.from(
        document.body.querySelectorAll<HTMLElement>('[role="tooltip"] span'),
      ).find((el) => el.textContent?.trim() === "Напоминание сработало в 19:30");
      expect(amberTooltipEl).toBeTruthy();
      expect(amberTooltipEl?.className).toContain("text-status-warning-text");
      tooltipWrapper.dispatchEvent(new MouseEvent("pointerleave", { bubbles: true }));
      await flushFake();

      // Summary hover tooltip shows the amber woken reminder line
      const selectBtn = card.querySelector<HTMLButtonElement>(
        'button[data-session-select-btn="true"]',
      )!;
      selectBtn.dispatchEvent(
        new MouseEvent("pointermove", { bubbles: true, clientX: 20, clientY: 20 }),
      );
      vi.advanceTimersByTime(500);
      await flushFake();
      const summaryTooltip = document.body.querySelector<HTMLElement>(
        '[data-testid="session-card-summary-tooltip"]',
      );
      const reminder = summaryTooltip?.querySelector('[data-testid="session-card-tooltip-woken"]');
      expect(reminder?.textContent?.trim()).toBe("Напоминание сработало в 19:30");
      expect(reminder?.previousElementSibling?.querySelector("a")?.textContent?.trim()).toBe("WEB-31");
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushFake();

      // Re-snoozing clears woken, and undo restores woken
      snoozeBtn.click();
      await flushFake();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true }));
      await flushFake();
      expect(stores.snooze.get("node-local", "woken-card")).not.toBeNull();
      expect(stores.snooze.getWokenAt("node-local", "woken-card")).toBeNull();

      host.querySelector<HTMLButtonElement>('[data-testid="snooze-undo-btn"]')!.click();
      await flushFake();
      expect(stores.snooze.getWokenAt("node-local", "woken-card")).toBe(wakeAt);

      const restoredCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-woken-card"]',
      )!;
      expect(restoredCard.dataset.snoozeWoken).toBe("true");
      const restoredSnoozeBtn = restoredCard.querySelector<HTMLButtonElement>(
        '[data-testid="session-snooze-btn-node-local-woken-card"]',
      )!;

      // Selecting the card clears the woken state without detaching the snooze popover trigger
      restoredCard.querySelector<HTMLButtonElement>('[data-session-select-btn="true"]')!.click();
      await flushFake();
      expect(onSelectSession).toHaveBeenCalledWith("node-local", "woken-card");
      expect(stores.snooze.getWokenAt("node-local", "woken-card")).toBeNull();
      expect(restoredCard.dataset.snoozeWoken).toBeUndefined();
      const clearedSnoozeBtn = restoredCard.querySelector<HTMLButtonElement>(
        '[data-testid="session-snooze-btn-node-local-woken-card"]',
      )!;
      expect(clearedSnoozeBtn).toBe(restoredSnoozeBtn);
      expect(clearedSnoozeBtn.classList.contains("zavod-card-action-btn-woken")).toBe(false);

      // Snooze popover still opens and closes cleanly on the same trigger after woken clears
      clearedSnoozeBtn.click();
      await flushFake();
      expect(document.body.querySelector('[data-testid="session-snooze-menu"]')).not.toBeNull();
      clearedSnoozeBtn.click();
      await flushFake();
      expect(document.body.querySelector('[data-testid="session-snooze-menu"]')).toBeNull();
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("hides snooze and archive actions on green running/stopping cards and disables snoozing running sessions in SessionHeader", async () => {
    const stores = createTestStores();
    const runningSummary = makeSummary({
      id: "sess-running",
      title: "Long running migration",
      status: "running",
      archive: { revision: 1, blockedBy: "running", requiresConfirmation: false },
    });
    const stoppingSummary = makeSummary({
      id: "sess-stopping",
      title: "Stopping turn",
      status: "stopping",
      archive: { revision: 1, blockedBy: "running", requiresConfirmation: false },
    });
    const runningDialogSummary = makeSummary({
      id: "sess-dialog",
      title: "Running but awaiting permission",
      status: "running",
      pendingDialogsCount: 1,
      archive: { revision: 1, blockedBy: "dialog", requiresConfirmation: false },
    });
    const idleSummary = makeSummary({
      id: "sess-idle",
      title: "Idle session",
      status: "idle",
    });
    stores.shell.sessionsByNode = {
      "node-local": [runningSummary, stoppingSummary, runningDialogSummary, idleSummary],
    };

    const sidebarMount = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });

    try {
      await flushAll();
      for (const id of ["sess-running", "sess-stopping"]) {
        const card = host.querySelector<HTMLElement>(
          `[data-testid="session-card-node-local-${id}"]`,
        )!;
        expect(card).not.toBeNull();
        expect(card.querySelector(".zavod-card-meta-row")?.getAttribute("data-action-count")).toBe(
          "0",
        );
        expect(card.querySelector(".zavod-card-title-row")?.getAttribute("data-action-count")).toBeNull();
        expect(card.querySelector(".zavod-card-action")).toBeNull();
        expect(card.querySelector(`[data-testid="session-snooze-btn-node-local-${id}"]`)).toBeNull();
        expect(card.querySelector(`[data-testid="session-archive-btn-node-local-${id}"]`)).toBeNull();
      }

      // Running session with a pending dialog has tone="attention" (not green running) and keeps actions
      const dialogCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-dialog"]',
      )!;
      expect(
        dialogCard.querySelector(".zavod-card-meta-row")?.getAttribute("data-action-count"),
      ).toBe("2");
      expect(
        dialogCard.querySelector(".zavod-card-title-row")?.getAttribute("data-action-count"),
      ).toBeNull();
      expect(
        dialogCard.querySelector('[data-testid="session-snooze-btn-node-local-sess-dialog"]'),
      ).not.toBeNull();

      // Open snooze menu on idle session, then transition it to running -> menu closes and actions disappear
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-snooze-btn-node-local-sess-idle"]')!
        .click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="session-snooze-menu"]')).not.toBeNull();

      stores.shell.sessionsByNode = {
        "node-local": [
          runningSummary,
          stoppingSummary,
          runningDialogSummary,
          { ...idleSummary, status: "running" },
        ],
      };
      await flushAll();
      expect(document.body.querySelector('[data-testid="session-snooze-menu"]')).toBeNull();
      expect(
        host.querySelector('[data-testid="session-snooze-btn-node-local-sess-idle"]'),
      ).toBeNull();
    } finally {
      unmount(sidebarMount);
    }

    // SessionHeader hides "Отложить…" for running sessions, but exposes direct unsnooze if already snoozed
    stores.session.activeNodeId = "node-local";
    const runningSession = makeSession({
      id: "sess-running",
      title: "Long running migration",
      status: "running",
    });
    const headerMount = mount(SessionHeader, {
      target: host,
      props: {
        session: runningSession,
        sessionStore: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        summary: runningSummary,
        wsConnected: true,
        summarySynced: true,
        node: stores.shell.nodes["node-local"],
        writeEnabled: true,
      },
    });

    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="session-header-snooze-btn"]')).toBeNull();
      expect(document.body.querySelector('[data-testid="session-header-unsnooze-btn"]')).toBeNull();

      // If a running session was somehow already snoozed, direct unsnooze is offered instead of re-snooze
      stores.snooze.snoozeForever("node-local", "sess-running", { silent: true });
      await flushAll();
      expect(document.body.querySelector('[data-testid="session-header-snooze-btn"]')).toBeNull();
      const unsnoozeBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="session-header-unsnooze-btn"]',
      )!;
      expect(unsnoozeBtn).not.toBeNull();
      unsnoozeBtn.click();
      await flushAll();
      expect(stores.snooze.get("node-local", "sess-running")).toBeNull();
    } finally {
      unmount(headerMount);
      stores.destroy();
    }
  });

  it("excludes snoozed sessions from NodeSwitcher counters, mutes their cards, and restores blue or green tone on return", async () => {
    const stores = createTestStores();
    stores.shell.nodes = {
      "node-local": {
        nodeId: "node-local",
        name: "Mac",
        role: "local",
        state: "online",
        capabilities: [],
      },
      "node-vm": {
        nodeId: "node-vm",
        name: "VM",
        role: "node",
        state: "online",
        capabilities: [],
      },
    };
    stores.shell.nodeSummarySynced = { "node-local": true, "node-vm": true };
    const until = Date.now() + 2 * 3_600_000;
    stores.snooze.snoozeForever("node-local", "res-forever", { silent: true });
    stores.snooze.snoozeTimed("node-local", "res-timed", until, { silent: true });
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary({ id: "run-1", title: "Running task 1", status: "running" }),
        makeSummary({ id: "run-2", title: "Running task 2", status: "running" }),
        makeSummary({
          id: "res-forever",
          title: "Indefinitely snoozed result",
          status: "idle",
          result: { turnId: "t1", status: "completed", text: "Completed" },
        }),
        makeSummary({
          id: "res-timed",
          title: "Timed snoozed result",
          status: "idle",
          result: { turnId: "t2", status: "completed", text: "Completed" },
        }),
      ],
      "node-vm": [],
    };

    const mounted = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        snooze: stores.snooze,
        onOpenCreate: vi.fn(),
        onSelectSession: vi.fn(),
      },
    });

    try {
      await flushAll();
      const counters = () =>
        host.querySelector<HTMLElement>('[data-testid="node-switcher-counters"]')!;

      // Only the 2 running sessions appear in NodeSwitcher counters; snoozed results are excluded
      expect(counters().querySelector('[data-signal="running"]')?.textContent).toContain("2");
      expect(counters().querySelector('[data-signal="result"]')).toBeNull();

      // Open "Без срока" drawer: card is marked data-snoozed="true" (muted gray) while keeping its underlying tone
      host.querySelector<HTMLButtonElement>('[data-testid="snoozed-forever-toggle"]')!.click();
      await flushAll();
      const foreverCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-res-forever"]',
      )!;
      expect(foreverCard).not.toBeNull();
      expect(foreverCard.dataset.snoozed).toBe("true");
      expect(foreverCard.dataset.tone).toBe("result");
      expect(foreverCard.querySelector('[data-testid="card-activity-bars"]')).toBeNull();

      // Returning via button moves it back to main list as blue ("result") and restores the blue counter
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-unsnooze-btn-node-local-res-forever"]')!
        .click();
      await flushAll();
      const restoredBlueCard = host.querySelector<HTMLElement>(
        '[data-testid="sidebar-main-list"] [data-testid="session-card-node-local-res-forever"]',
      )!;
      expect(restoredBlueCard).not.toBeNull();
      expect(restoredBlueCard.dataset.snoozed).toBe("false");
      expect(restoredBlueCard.dataset.tone).toBe("result");
      expect(counters().querySelector('[data-signal="result"]')?.textContent).toContain("1");
      expect(counters().querySelector('[data-signal="running"]')?.textContent).toContain("2");

      // Returning the timed-snoozed session via accepted user message moves it to main list as green ("running")
      stores.snooze.wakeOnAcceptedActivity("node-local", "res-timed");
      stores.shell.sessionsByNode = {
        ...stores.shell.sessionsByNode,
        "node-local": stores.shell.sessionsByNode["node-local"].map((item) =>
          item.id === "res-timed" ? { ...item, status: "running" } : item,
        ),
      };
      await flushAll();
      const wokenGreenCard = host.querySelector<HTMLElement>(
        '[data-testid="sidebar-main-list"] [data-testid="session-card-node-local-res-timed"]',
      )!;
      expect(wokenGreenCard).not.toBeNull();
      expect(wokenGreenCard.dataset.snoozed).toBe("false");
      expect(wokenGreenCard.dataset.tone).toBe("running");
      expect(counters().querySelector('[data-signal="running"]')?.textContent).toContain("3");
      expect(counters().querySelector('[data-signal="result"]')?.textContent).toContain("1");
    } finally {
      unmount(mounted);
      stores.destroy();
    }
  });

  it("clears legacy local snooze via createAppStores only when composer input is accepted", async () => {
    const submitInput = vi
      .fn()
      .mockResolvedValueOnce({
        accepted: false,
        commandId: "cmd-1",
        deliveryState: "not_sent",
      })
      .mockResolvedValueOnce({
        accepted: true,
        commandId: "cmd-2",
        deliveryState: "sent",
      });
    const stores = createTestStores({ submitInput });
    try {
      stores.shell.nodes = {
        "node-legacy": {
          nodeId: "node-legacy",
          name: "Legacy",
          role: "node",
          state: "online",
          capabilities: [],
          supportsServerSnooze: false,
        },
      };
      stores.snooze.snoozeForever("node-legacy", "sess-legacy", { silent: true });
      stores.composer.setDraftText("node-legacy", "sess-legacy", "wake up");

      // Rejected (not_sent) submission must keep snooze intact
      await stores.composer.submitInput("node-legacy", "sess-legacy", "send");
      expect(stores.snooze.get("node-legacy", "sess-legacy")).toEqual({ kind: "forever" });

      // Accepted submission clears local snooze on legacy node
      await stores.composer.submitInput("node-legacy", "sess-legacy", "send");
      expect(stores.snooze.get("node-legacy", "sess-legacy")).toBeNull();
    } finally {
      stores.destroy();
    }
  });

  it("clears legacy local snooze via createAppStores on queue resume/edit/promote and dialog answers (including WS-before-HTTP)", async () => {
    const resumeQueueGuarded = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "stale cursor"))
      .mockResolvedValueOnce(undefined);
    const updateQueuedMessageVersion = vi.fn().mockResolvedValue({
      commandId: "cmd-edit-1",
      state: "applied" as const,
      sessionId: "sess-edit",
      resultId: "msg-1",
      seq: 7,
    });
    const steerSession = vi.fn().mockResolvedValue({
      accepted: true,
      commandId: "cmd-promote",
      deliveryState: "sent",
    });
    let resolveDialogHttp!: (value: {
      accepted: boolean;
      commandId: string;
      requestId: string;
      deliveryState: "sent";
    }) => void;
    const respondDialog = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "dialog rejected"))
      .mockImplementationOnce(
        async (_nodeId: string, _sessionId: string, requestId: string, commandId: string) => ({
          accepted: true,
          commandId,
          requestId,
          deliveryState: "sent" as const,
        }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveDialogHttp = resolve;
          }),
      );

    const stores = createTestStores({
      resumeQueueGuarded,
      updateQueuedMessageVersion,
      steerSession,
      respondDialog,
    });
    try {
      stores.shell.nodes = {
        "node-legacy": {
          nodeId: "node-legacy",
          name: "Legacy",
          role: "node",
          state: "online",
          capabilities: [],
          supportsServerSnooze: false,
        },
      };

      // 1. Queue resume: failed resume keeps snooze, accepted resume clears it
      stores.snooze.snoozeForever("node-legacy", "sess-resume", { silent: true });
      await stores.queue.resumeQueue("node-legacy", "sess-resume", {
        nodeEpoch: "ep-1",
        seq: 5,
      });
      expect(stores.snooze.get("node-legacy", "sess-resume")).toEqual({ kind: "forever" });

      await stores.queue.resumeQueue("node-legacy", "sess-resume", {
        nodeEpoch: "ep-1",
        seq: 5,
      });
      expect(stores.snooze.get("node-legacy", "sess-resume")).toBeNull();

      // 2. Queue edit returning IntakeReceipt wakes on WS reconciliation even when item is already dispatching
      stores.snooze.snoozeForever("node-legacy", "sess-edit", { silent: true });
      stores.queue.startEdit("node-legacy", "sess-edit", {
        id: "msg-1",
        sessionId: "sess-edit",
        position: 0,
        intakeCommandId: "cmd-edit-1",
        version: 1,
        text: "oversized draft",
        attachments: [],
        state: "oversized",
        createdAt: "2026-12-10T00:00:00Z",
        updatedAt: "2026-12-10T00:00:00Z",
      });
      stores.queue.setEditText("node-legacy", "sess-edit", "msg-1", "now runnable");
      await stores.queue.saveEdit("node-legacy", "sess-edit", "msg-1");
      // IntakeReceipt alone does not reveal the resulting queue state; WS reconciliation wakes it
      expect(stores.snooze.get("node-legacy", "sess-edit")).toEqual({ kind: "forever" });
      stores.queue.reconcileWithSession(
        "node-legacy",
        "sess-edit",
        [
          {
            id: "msg-1",
            sessionId: "sess-edit",
            position: 0,
            intakeCommandId: "cmd-edit-1",
            version: 2,
            text: "now runnable",
            attachments: [],
            state: "dispatching",
            createdAt: "2026-12-10T00:00:00Z",
            updatedAt: "2026-12-10T00:01:00Z",
          },
        ],
        [],
        "sess-edit:root",
        false,
      );
      expect(stores.snooze.get("node-legacy", "sess-edit")).toBeNull();

      // 3. Queue promote-to-steer clears snooze
      stores.snooze.snoozeForever("node-legacy", "sess-promote", { silent: true });
      await stores.queue.promote.promote(
        "node-legacy",
        "sess-promote",
        { id: "msg-2", version: 1, text: "steer now" },
        "turn-1",
      );
      expect(stores.snooze.get("node-legacy", "sess-promote")).toBeNull();

      // 4. Dialog answer: rejected keeps snooze; HTTP-first accepted clears snooze
      stores.snooze.snoozeForever("node-legacy", "sess-dlg-http", { silent: true });
      await stores.dialogs.submitDialogAnswer("node-legacy", "sess-dlg-http", "req-http", {
        decision: "allow",
      });
      expect(stores.snooze.get("node-legacy", "sess-dlg-http")).toEqual({ kind: "forever" });

      await stores.dialogs.submitDialogAnswer("node-legacy", "sess-dlg-http", "req-http", {
        decision: "allow",
      });
      expect(stores.snooze.get("node-legacy", "sess-dlg-http")).toBeNull();

      // 5. Dialog answer: WS delivers answered BEFORE HTTP resolves
      stores.snooze.snoozeForever("node-legacy", "sess-dlg-ws", { silent: true });
      const wsFirstPromise = stores.dialogs.submitDialogAnswer(
        "node-legacy",
        "sess-dlg-ws",
        "req-ws",
        { decision: "allow" },
      );
      const wsCmdId = respondDialog.mock.calls[2]?.[3] as string;
      const answeredDialog = {
        requestId: "req-ws",
        sessionId: "sess-dlg-ws",
        streamId: "sess-dlg-ws:root",
        kind: "approval",
        schemaJson: {},
        payloadJson: {},
        state: "answered" as const,
        createdAt: "2026-12-10T00:00:00Z",
      };
      stores.dialogs.reconcileWithSession(
        "node-legacy",
        "sess-dlg-ws",
        [answeredDialog],
        [
          {
            seq: 10,
            sessionId: "sess-dlg-ws",
            streamId: "sess-dlg-ws:root",
            createdAt: "2026-12-10T00:00:01Z",
            payload: {
              kind: "dialog",
              commandId: wsCmdId,
              dialog: answeredDialog,
            },
          },
        ],
      );
      expect(stores.snooze.get("node-legacy", "sess-dlg-ws")).toBeNull();
      resolveDialogHttp({
        accepted: true,
        commandId: wsCmdId,
        requestId: "req-ws",
        deliveryState: "sent",
      });
      await wsFirstPromise;
      expect(stores.snooze.get("node-legacy", "sess-dlg-ws")).toBeNull();
    } finally {
      stores.destroy();
    }
  });
});
