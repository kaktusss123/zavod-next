import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type {
  NodeInfo,
  SessionSummary,
  WSServerFrame,
} from "../../../gen/client.js";
import { createAppStores } from "../../../stores/app.svelte.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import {
  activateSession,
  createMockApi,
  createTestStores,
  flushAll,
} from "../../__tests__/shellFixtures.js";

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  readyState = 0;
  sent: string[] = [];
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  onclose: ((ev: CloseEvent) => void) | null = null;

  constructor(_url: string) {
    FakeWebSocket.instances.push(this);
  }

  send(data: string): void {
    this.sent.push(data);
  }

  close(): void {
    this.readyState = 3;
  }

  emitOpen(): void {
    this.readyState = 1;
    this.onopen?.(new Event("open"));
  }

  emitMessage(frame: WSServerFrame): void {
    this.onmessage?.(new MessageEvent("message", { data: JSON.stringify(frame) }));
  }

  emitClose(): void {
    this.readyState = 3;
    this.onclose?.(new CloseEvent("close"));
  }
}

function makeRemoteNode(
  index: number,
  state: NodeInfo["state"] = "offline",
): NodeInfo {
  return {
    nodeId: `node-remote-${index}`,
    name: `remote-box-${index}`,
    role: "node",
    state,
    nodeEpoch: `epoch-remote-${index}-0194f0ab-7c1d-7a99-9a00-abcdef123456`,
    capabilities: [],
  };
}

function makeSummary(
  nodeId: string,
  id: string,
  overrides: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    nodeId,
    title: `Task ${id}`,
    harness: "codex",
    status: "idle",
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    queuePaused: false,
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

describe("Sidebar compact-height accessibility, node switcher keyboard/focus, and diagnostics", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    FakeWebSocket.instances = [];
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("uses the same neutral label in the list and header for an unfamiliar schedule signal", async () => {
    const stores = createTestStores();
    activateSession(stores);
    stores.shell.sessionsByNode["node-local"][0].scheduleAlert = "future_signal";
    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      expect(host.querySelector('[data-testid="card-schedule-alert"]')?.textContent).toContain("Сигнал автоматизации");
      expect(host.querySelector('[data-testid="sidebar-schedule-filter"] [data-icon="bell"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="session-schedules"]')?.getAttribute("aria-label")).toBe("Автоматизации. Сигнал автоматизации");
    } finally {
      await unmount(component);
    }
  });

  it("distinguishes an uncertain run from blocked future runs on the phone", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const node = { nodeId: "node-local", nodeEpoch: "epoch-1" };
    const item = stores.shell.sessionsByNode["node-local"][0];
    stores.shell.handleFrame({
      type: "shell.snapshot", ...node, seq: 1, items: [{ ...item, scheduleAlert: "work_uncertain" }],
    });
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const marker = () => host.querySelector<HTMLElement>('[data-testid="sidebar-signal-schedules"]');
      expect(marker()?.classList.contains("text-status-warning")).toBe(true);
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      const drawer = document.querySelector<HTMLElement>('[data-testid="left-drawer"]')!;
      const bell = drawer.querySelector<HTMLButtonElement>('[data-testid="card-schedule"]')!;
      const visible = () => drawer.querySelector("[data-session-select-btn]")?.textContent;
      expect(bell.classList.contains("text-status-warning")).toBe(true);
      expect(visible()).toContain("Неизвестно, начал ли агент работу");
      const schedule = { kind: "timer", automatic: 1, count: 1, waiting: false };
      stores.shell.handleFrame({
        type: "shell.delta", ...node, seq: 2, upserts: [{ ...item, schedule, queuePaused: true }], removedIds: [],
      });
      await flushAll();
      expect(bell.classList.contains("text-status-danger")).toBe(true);
      expect(visible()).toContain("Автозапуски приостановлены");
      expect(visible()).not.toContain("Неизвестно");
      stores.shell.handleFrame({
        type: "shell.delta", ...node, seq: 3, upserts: [{ ...item, schedule }], removedIds: [],
      });
      await flushAll();
      expect(visible()).not.toContain("Автозапуски приостановлены");
      expect(drawer.querySelector('[data-testid="sidebar-schedule-filter"]')).toBeNull();
    } finally {
      await unmount(component);
    }
  });

  it("keeps ordinary phone signals in the drawer and returns focus when the list empties", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const node = { nodeId: "node-local", nodeEpoch: "epoch-1" };
    const item = stores.shell.sessionsByNode["node-local"][0];
    stores.shell.handleFrame({
      type: "shell.snapshot", ...node, seq: 1, items: [{ ...item, scheduleAlert: "work_completed" }],
    });
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const menu = host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!;
      expect(menu.querySelector('[data-icon="menu"]')).not.toBeNull();
      expect(menu.querySelector('[data-testid="sidebar-signal-schedules"]')).toBeNull();
      expect(host.querySelector('[data-testid="session-schedules"] [data-icon="bell"]')).not.toBeNull();
      menu.click();
      await flushAll();
      const drawer = document.querySelector<HTMLElement>('[data-testid="left-drawer"]')!;
      const filter = drawer.querySelector<HTMLButtonElement>('[data-testid="sidebar-schedule-filter"]')!;
      expect(filter.closest(".zavod-sidebar-header")).not.toBeNull();
      expect(filter.textContent).toContain("1");
      expect(filter.querySelector("svg")).toBeNull();
      expect(filter.classList.contains("text-accent")).toBe(false);
      filter.focus();
      filter.click();
      await flushAll();
      expect(document.activeElement).toBe(filter);
      expect(filter.querySelector('[data-icon="arrow-left"]')).not.toBeNull();
      expect(drawer.querySelector('[data-testid="card-schedule"]')?.classList.contains("text-text-secondary")).toBe(true);
      stores.shell.handleFrame({
        type: "shell.delta", ...node, seq: 2, upserts: [item], removedIds: [],
      });
      await flushAll();
      expect(drawer.textContent).toContain("На доступных машинах нет сигналов");
      filter.click();
      await flushAll();
      expect(filter.isConnected).toBe(false);
      expect(document.activeElement).toBe(drawer.querySelector('[data-testid="sidebar-collapse-btn"]'));
    } finally {
      await unmount(component);
    }
  });

  it("clears the error color on recovery without removing the watch shortcut", async () => {
    const stores = createTestStores();
    activateSession(stores);
    const node = { nodeId: "node-local", nodeEpoch: "epoch-1" };
    const item: SessionSummary = {
      ...stores.shell.sessionsByNode["node-local"][0],
      schedule: { count: 1, automatic: 0, waiting: false, kind: "review", target: "!125" },
    };
    stores.shell.handleFrame({
      type: "shell.snapshot", ...node, seq: 1, items: [{ ...item, scheduleAlert: "unavailable" }],
    });
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      const bell = document.querySelector<HTMLButtonElement>('[data-testid="card-schedule"]')!;
      expect(bell.classList.contains("text-status-danger")).toBe(true);
      expect(bell.getAttribute("aria-label")).toContain("Сбой проверки");
      stores.shell.handleFrame({
        type: "shell.delta", ...node, seq: 2, upserts: [item], removedIds: [],
      });
      await flushAll();
      expect(bell.classList.contains("text-text-secondary")).toBe(true);
      expect(bell.getAttribute("aria-label")).toContain("MR !125");
      expect(bell.getAttribute("aria-label")).not.toContain("Сбой проверки");
    } finally {
      await unmount(component);
    }
  });

  it("shows schedule signals across 12 sessions including snoozed ones and restores the manual list", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode["node-local"] = Array.from({ length: 12 }, (_, i) =>
      makeSummary("node-local", "s" + i, { scheduleAlert: i === 11 ? "unavailable" : i > 9 ? "missing" : undefined }),
    );
    stores.snooze.snoozeForever("node-local", "s11", { silent: true });
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      const drawer = document.querySelector<HTMLElement>('[data-testid="left-drawer"]')!;
      const filter = drawer.querySelector<HTMLButtonElement>('[data-testid="sidebar-schedule-filter"]')!;
      const items = () => [...drawer.querySelectorAll("[data-session-select-btn]")].map((el) => el.textContent);
      const before = items();
      expect(before).toHaveLength(11);
      expect(filter.textContent).toContain("2");
      expect(filter.getAttribute("aria-label")).toContain("Сбой проверки");
      expect(filter.querySelector('[data-icon="triangle-alert"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-schedules"] [data-icon="triangle-alert"]')).not.toBeNull();
      filter.click();
      await flushAll();
      expect(items()).toHaveLength(2);
      expect(items().join(" ")).toContain("Task s11");
      expect(items().join(" ")).toContain("Сбой проверки");
      expect(drawer.querySelector('[data-testid="card-schedule"] [data-icon="triangle-alert"]')).not.toBeNull();
      filter.click();
      await flushAll();
      expect(items()).toEqual(before);
      expect(stores.snooze.get("node-local", "s11")?.kind).toBe("forever");
    } finally {
      await unmount(component);
    }
  });

  it("collapses 10 offline nodes into one summary banner, scrolls the node list, and supports keyboard navigation and Escape focus return", async () => {
    const stores = createTestStores({
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: "node-local", name: "work-mac", role: "local" },
        outbound: [],
        inbound: [],
      }),
    });
    for (let i = 1; i <= 10; i++) {
      const node = makeRemoteNode(i, "offline");
      stores.shell.nodes[node.nodeId] = node;
      stores.shell.shellCursor[node.nodeId] = {
        nodeEpoch: node.nodeEpoch!,
        seq: i * 10,
      };
    }
    stores.shell.shellCursor["node-local"] = {
      nodeEpoch: "epoch-1",
      seq: 5,
    };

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

      // 10 offline nodes collapse into one summary banner instead of 10 separate rows
      expect(
        leftDrawer.querySelectorAll('[data-testid^="offline-node-banner-"]').length,
      ).toBe(0);
      const offlineSummary = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="offline-nodes-summary"]',
      )!;
      expect(offlineSummary).not.toBeNull();
      expect(offlineSummary.textContent).toContain("10");
      expect(offlineSummary.className).toContain("min-h-[44px]");

      // Focus on offline summary exposes per-node offline details via tooltip
      offlineSummary.focus();
      await flushAll();
      const summaryTip = document.body.querySelector<HTMLElement>('[role="tooltip"]');
      expect(summaryTip).not.toBeNull();
      expect(summaryTip?.textContent).toContain("remote-box-1");
      expect(summaryTip?.textContent).toContain("remote-box-10");

      // Expand node switcher -> bounded scrollable container with 44px touch targets
      const toggleBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="node-switcher-toggle"]',
      )!;
      toggleBtn.click();
      await flushAll();

      const list = leftDrawer.querySelector<HTMLElement>(
        '[data-testid="node-switcher-list"]',
      )!;
      expect(list).not.toBeNull();
      expect(list.getAttribute("role")).toBe("group");
      expect(list.className).toContain("overflow-y-auto");
      expect(list.className).toContain("max-h-");

      const allOption = list.querySelector<HTMLButtonElement>(
        '[data-testid="node-option-all"]',
      )!;
      const lastOption = list.querySelector<HTMLButtonElement>(
        '[data-testid="node-option-node-remote-10"]',
      )!;
      expect(allOption.getAttribute("aria-pressed")).toBe("true");
      expect(allOption.className).toContain("min-h-[44px]");
      expect(lastOption.className).toContain("min-h-[44px]");

      // Keyboard navigation: ArrowDown, End, Home move focus across buttons
      allOption.focus();
      allOption.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }),
      );
      await flushAll();
      expect(document.activeElement).toBe(
        list.querySelector('[data-testid="node-option-node-local"]'),
      );

      document.activeElement!.dispatchEvent(
        new KeyboardEvent("keydown", { key: "End", bubbles: true }),
      );
      await flushAll();
      expect(document.activeElement).toBe(lastOption);

      // Focused remote node button exposes its own nodeEpoch and seq in a tooltip
      const nodeTip = document.body.querySelector<HTMLElement>('[role="tooltip"]');
      expect(nodeTip).not.toBeNull();
      expect(nodeTip?.textContent).toContain(
        "nodeEpoch: epoch-remote-10-0194f0ab-7c1d-7a99-9a00-abcdef123456",
      );
      expect(nodeTip?.textContent).toContain("seq: 100");

      // Escape inside the list closes only the switcher and returns focus to toggleBtn
      lastOption.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(leftDrawer.querySelector('[data-testid="node-switcher-list"]')).toBeNull();
      expect(document.body.querySelector('[data-testid="left-drawer"]')).not.toBeNull();
      expect(document.activeElement).toBe(toggleBtn);

      // Reopen, select a node -> closes list, applies filter, and returns focus to toggleBtn
      toggleBtn.click();
      await flushAll();
      const localOpt = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="node-option-node-local"]',
      )!;
      localOpt.focus();
      localOpt.click();
      await flushAll();
      expect(stores.archive.selectedNodeFilter).toBe("node-local");
      expect(leftDrawer.querySelector('[data-testid="node-switcher-list"]')).toBeNull();
      expect(document.activeElement).toBe(toggleBtn);
    } finally {
      unmount(component);
    }
  });

  it("keeps explicit reason, sync age, and peers action for a single offline node", async () => {
    const stores = createTestStores({
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: "node-local", name: "work-mac", role: "local" },
        outbound: [],
        inbound: [],
      }),
    });
    const offline = makeRemoteNode(1, "offline");
    stores.shell.nodes[offline.nodeId] = offline;
    stores.shell.nodeLastSyncedAt[offline.nodeId] = Date.now() - 120_000;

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
      expect(leftDrawer.querySelector('[data-testid="offline-nodes-summary"]')).toBeNull();

      const singleBanner = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="offline-node-banner-node-remote-1"]',
      )!;
      expect(singleBanner).not.toBeNull();
      expect(singleBanner.textContent).toContain("remote-box-1 · Нет связи");
      expect(singleBanner.textContent).toContain("сверка");
      expect(singleBanner.className).toContain("min-h-[44px]");

      // Clicking the banner opens the Peers modal
      singleBanner.click();
      await flushAll();
      expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("hides node switcher for a single local node, renders clean Settings footer, and restores focus to settings button in pinned mode", async () => {
    const longEpoch =
      "epoch-local-0194f0ab-7c1d-7a99-9a00-superlongidentifier1234567890";
    const stores = createTestStores({
      listPeers: vi.fn().mockResolvedValue({
        localNode: { nodeId: "node-local", name: "work-mac", role: "local" },
        outbound: [],
        inbound: [],
      }),
    });
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      nodeEpoch: longEpoch,
    };
    stores.shell.shellCursor["node-local"] = {
      nodeEpoch: longEpoch,
      seq: 73,
    };

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      // Single node hides node switcher; bottom footer shows clean single Settings button without duplicate Nodes row
      expect(host.querySelector('[data-testid="node-switcher-region"]')).toBeNull();
      expect(host.querySelector('[data-testid="sidebar-peers-btn"]')).toBeNull();

      const settingsBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-settings-btn"]',
      )!;
      expect(settingsBtn).not.toBeNull();

      // Opening and closing SettingsModal restores focus to the bound settingsButtonEl
      settingsBtn.click();
      await flushAll();
      const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(dialog).not.toBeNull();

      dialog.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[role="dialog"]')).toBeNull();
      expect(document.activeElement).toBe(settingsBtn);
    } finally {
      unmount(component);
    }
  });

  it("opens the phone archive in place of the main list and keeps the footer accessible with 2 nodes, 6 active tasks, and 65 archived tasks", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-remote-1"] = makeRemoteNode(1, "online");
    const activeItems = Array.from({ length: 6 }, (_, i) =>
      makeSummary("node-local", `active-${i + 1}`, {
        updatedAt: new Date(Date.UTC(2026, 11, 6, 12, 0, 60 - i)).toISOString(),
      }),
    );
    const archivedItems = Array.from({ length: 65 }, (_, i) =>
      makeSummary(i % 2 === 0 ? "node-local" : "node-remote-1", `arch-${i + 1}`, {
        archivedAt: new Date(Date.UTC(2026, 11, 5, 12, 0, 65 - i)).toISOString(),
        updatedAt: new Date(Date.UTC(2026, 11, 5, 12, 0, 65 - i)).toISOString(),
      }),
    );
    stores.shell.sessionsByNode = {
      "node-local": [
        ...activeItems,
        ...archivedItems.filter((s) => s.nodeId === "node-local"),
      ],
      "node-remote-1": archivedItems.filter((s) => s.nodeId === "node-remote-1"),
    };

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

      // The phone uses a single list at a time.
      const archiveToggle = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="archive-group-toggle"]',
      )!;
      expect(archiveToggle.textContent).toContain("65");
      archiveToggle.click();
      await flushAll();

      const body = leftDrawer.querySelector<HTMLElement>('[data-testid="sidebar-body"]')!;
      const archiveScroll = leftDrawer.querySelector<HTMLElement>(
        '[data-testid="archive-scroll-list"]',
      )!;
      const expandBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="archive-expand-toggle"]',
      )!;
      const settingsBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-settings-btn"]',
      )!;

      expect(body).not.toBeNull();
      expect(leftDrawer.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
      expect(archiveScroll.dataset.expanded).toBe("true");
      expect(expandBtn).toBeNull();
      expect(settingsBtn).not.toBeNull();
      archiveToggle.click();
      await flushAll();
      const restored = leftDrawer.querySelector('[data-testid="sidebar-main-list"]')!;
      expect(restored.classList.contains("zavod-sidebar-main-list")).toBe(true);
      expect(restored.querySelectorAll('[data-session-select-btn="true"]')).toHaveLength(6);
    } finally {
      unmount(component);
    }
  });

  it("drops stale colored signals for offline nodes and WS disconnects across node switcher and phone toggle, keeping cards, filter, errors, and recovery intact", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-vm"] = {
      nodeId: "node-vm",
      name: "Домашняя VM",
      role: "node",
      state: "online",
      nodeEpoch: "epoch-vm",
      capabilities: [],
    };
    const localItems = [
      makeSummary("node-local", "mac-run-1", { status: "running" }),
      makeSummary("node-local", "mac-run-2", { status: "running" }),
      makeSummary("node-local", "mac-err", { status: "error" }),
      makeSummary("node-local", "mac-arch", { archivedAt: "2026-12-05T10:00:00Z" }),
    ];
    const vmItems = [
      makeSummary("node-vm", "vm-wait", { status: "waiting_input", pendingDialogsCount: 1 }),
      makeSummary("node-vm", "vm-run", { status: "running" }),
      makeSummary("node-vm", "vm-res-1", { result: { turnId: "t-1", status: "completed", text: "Done 1" } }),
      makeSummary("node-vm", "vm-res-2", { result: { turnId: "t-2", status: "completed", text: "Done 2" } }),
      makeSummary("node-vm", "vm-arch", { archivedAt: "2026-12-05T11:00:00Z" }),
    ];
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 1,
      items: localItems,
    });
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-vm",
      nodeEpoch: "epoch-vm",
      seq: 1,
      items: vmItems,
    });

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });

    try {
      await flushAll();
      const counters = () => host.querySelector<HTMLElement>('[data-testid="node-switcher-counters"]')!;
      const cardCount = () =>
        host.querySelectorAll('[data-testid="sidebar-main-list"] [data-session-select-btn="true"]').length;

      // Both online & reconciled: collapsed "Все узлы" exposes counts and unambiguous sr-only labels
      expect(counters().querySelector('[data-signal="waiting"]')?.textContent?.trim()).toBe("1");
      expect(counters().querySelector('[data-signal="error"]')?.textContent?.trim()).toBe("1");
      expect(counters().querySelector('[data-signal="result"]')?.textContent?.trim()).toBe("2");
      expect(counters().querySelector('[data-signal="running"]')?.textContent?.trim()).toBe("3");
      const collapsedSrTexts = Array.from(counters().querySelectorAll(".sr-only")).map((el) =>
        el.textContent?.trim(),
      );
      expect(collapsedSrTexts).toEqual([
        "Ждут ответа: 1",
        "Ошибки: 1",
        "Есть результат: 2",
        "В работе: 3",
      ]);

      host.querySelector<HTMLButtonElement>('[data-testid="node-switcher-toggle"]')!.click();
      await flushAll();
      const localOpt = host.querySelector<HTMLButtonElement>('[data-testid="node-option-node-local"]')!;
      const vmOpt = host.querySelector<HTMLButtonElement>('[data-testid="node-option-node-vm"]')!;
      expect(localOpt.querySelector('[data-signal="error"]')?.textContent).toContain("Ошибки: 1");
      expect(localOpt.querySelector('[data-signal="running"]')?.textContent).toContain("В работе: 2");
      expect(vmOpt.querySelector('[data-signal="waiting"]')?.textContent).toContain("Ждут ответа: 1");
      expect(vmOpt.querySelector('[data-signal="result"]')?.textContent).toContain("Есть результат: 2");
      expect(vmOpt.querySelector('[data-signal="running"]')?.textContent).toContain("В работе: 1");
      expect(host.querySelector('[data-testid="node-option-all"]')?.textContent).toContain("7");

      // VM goes offline: cards and archive stay, collapsed switcher leaves only online Mac signals
      stores.shell.handleFrame({
        type: "node.status",
        nodeId: "node-vm",
        state: "offline",
        nodeEpoch: "epoch-vm",
      });
      await flushAll();

      expect(cardCount()).toBe(7);
      expect(host.querySelector('[data-testid="archive-group-toggle"]')?.textContent).toContain("2");
      expect(counters().querySelector('[data-signal="waiting"]')).toBeNull();
      expect(counters().querySelector('[data-signal="result"]')).toBeNull();
      expect(counters().querySelector('[data-signal="error"]')?.textContent?.trim()).toBe("1");
      expect(counters().querySelector('[data-signal="running"]')?.textContent?.trim()).toBe("2");
      expect(host.querySelector('[data-testid="node-option-node-vm"]')?.textContent).toContain("нет связи");

      // Selecting offline VM keeps filter & greyed cards without showing stale counters
      host.querySelector<HTMLButtonElement>('[data-testid="node-option-node-vm"]')!.click();
      await flushAll();
      expect(stores.archive.selectedNodeFilter).toBe("node-vm");
      expect(counters().querySelectorAll("[data-signal]").length).toBe(0);
      expect(cardCount()).toBe(4);

      // Phone closed sidebar: offline VM's stale waiting is suppressed, online Mac error + offline icon remain
      layout.setViewportWidth(390);
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')).toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-error"]')?.textContent?.trim()).toBe("1");
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).not.toBeNull();

      // WS disconnect suppresses all live signals everywhere while keeping offline sign and filter
      stores.ws.status = "disconnected";
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-signal-error"]')).toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).not.toBeNull();
      expect(stores.archive.selectedNodeFilter).toBe("node-vm");

      // Recovery: WS reconnects and VM receives fresh snapshot -> waiting signal returns on phone & switcher
      stores.ws.status = "connected";
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-1",
        seq: 2,
        items: localItems,
      });
      stores.shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-vm",
        nodeEpoch: "epoch-vm",
        seq: 2,
        items: vmItems,
      });
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')?.textContent?.trim()).toBe("1");
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("suppresses stale remote signals, activity bars, and archive actions after WS reconnect or single-node tunnel recovery until shell.snapshot arrives", async () => {
    const localNode: NodeInfo = {
      nodeId: "node-local",
      name: "work-mac",
      role: "local",
      state: "online",
      nodeEpoch: "epoch-local-1",
      capabilities: [],
    };
    const vmNode: NodeInfo = {
      nodeId: "node-vm",
      name: "Домашняя VM",
      role: "node",
      state: "online",
      nodeEpoch: "epoch-vm-1",
      capabilities: [],
    };
    const api = createMockApi({
      listNodes: vi.fn().mockResolvedValue({
        localNodeId: "node-local",
        nodes: [localNode, vmNode],
      }),
    });
    const stores = createAppStores({
      api,
      wsOptions: {
        url: "ws://localhost/api/ws",
        WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket,
        baseDelayMs: 50,
        maxDelayMs: 50,
        jitterRatio: 0,
      },
    });
    activateSession(stores, [], { id: "local-open", title: "Local conversation" });

    const localItems = [
      makeSummary("node-local", "local-open", {
        title: "Local conversation",
        status: "idle",
        archive: { revision: 2, requiresConfirmation: false },
      }),
      makeSummary("node-local", "local-err", {
        title: "Local failure",
        status: "error",
        archive: { revision: 3, requiresConfirmation: false },
      }),
    ];
    const vmItems = [
      makeSummary("node-vm", "vm-wait", {
        title: "Remote permission request",
        status: "waiting_input",
        pendingDialogsCount: 1,
        archive: { revision: 5, requiresConfirmation: false, blockedBy: "dialog" },
      }),
      makeSummary("node-vm", "vm-run", {
        title: "Remote running turn",
        status: "running",
        runningSubagentCount: 1,
        archive: { revision: 6, requiresConfirmation: false, blockedBy: "running" },
      }),
      makeSummary("node-vm", "vm-idle", {
        title: "Remote archiveable",
        status: "idle",
        archive: { revision: 7, requiresConfirmation: false },
      }),
    ];

    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });

    try {
      stores.ws.connect();
      const sock1 = FakeWebSocket.instances[0];
      sock1.emitOpen();
      await flushAll();

      sock1.emitMessage({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-local-1",
        seq: 10,
        items: localItems,
      });
      sock1.emitMessage({
        type: "shell.snapshot",
        nodeId: "node-vm",
        nodeEpoch: "epoch-vm-1",
        seq: 20,
        items: vmItems,
      });
      await flushAll();

      // Baseline on phone: remote waiting amber counter is visible
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')?.textContent?.trim()).toBe("1");
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).toBeNull();

      // Close browser WS -> reconnecting suppresses live signals and shows offline sign
      sock1.emitClose();
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')).toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).not.toBeNull();

      // Reconnect opens sock2; delay ONLY node-vm's shell.snapshot while REST, local snapshot, node.status online, and a stray delta arrive
      await new Promise((resolve) => setTimeout(resolve, 60));
      const sock2 = FakeWebSocket.instances[1];
      expect(sock2).toBeDefined();
      sock2.emitOpen();
      await flushAll();

      sock2.emitMessage({
        type: "shell.snapshot",
        nodeId: "node-local",
        nodeEpoch: "epoch-local-1",
        seq: 11,
        items: localItems,
      });
      sock2.emitMessage({
        type: "node.status",
        nodeId: "node-vm",
        state: "online",
        nodeEpoch: "epoch-vm-1",
      });
      sock2.emitMessage({
        type: "shell.delta",
        nodeId: "node-vm",
        nodeEpoch: "epoch-vm-1",
        seq: 21,
        upserts: [vmItems[0]],
        removedIds: [],
      });
      await flushAll();

      // Phone toggle: no stale amber counter from node-vm, no false offline badge, local error signal works independently
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')).toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-error"]')?.textContent?.trim()).toBe("1");
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).toBeNull();

      // Voluntary subscribe() on live socket does not reset already-reconciled node-local
      expect(stores.shell.subscribe()).toBe(true);
      await flushAll();
      expect(host.querySelector('[data-testid="sidebar-signal-error"]')?.textContent?.trim()).toBe("1");

      // Open drawer: VM cards stay accessible with awaiting-sync marker (not offline), no activity bars, archive disabled on VM only
      host.querySelector<HTMLButtonElement>('[data-testid="sidebar-open-btn"]')!.click();
      await flushAll();
      const drawer = document.body.querySelector<HTMLElement>('[data-testid="left-drawer"]')!;

      const vmWaitCard = drawer.querySelector<HTMLElement>('[data-testid="session-card-node-vm-vm-wait"]')!;
      const vmRunCard = drawer.querySelector<HTMLElement>('[data-testid="session-card-node-vm-vm-run"]')!;
      const vmArchiveBtn = drawer.querySelector<HTMLButtonElement>('[data-testid="session-archive-btn-node-vm-vm-idle"]')!;
      const localArchiveBtn = drawer.querySelector<HTMLButtonElement>('[data-testid="session-archive-btn-node-local-local-open"]')!;

      expect(vmWaitCard.dataset.stale).toBe("true");
      expect(vmWaitCard.dataset.freshness).toBe("awaiting_sync");
      expect(vmWaitCard.querySelector('[data-testid="card-awaiting-sync"]')?.textContent).toContain("Сверка");
      expect(vmWaitCard.textContent).not.toContain("Нет связи");
      expect(vmRunCard.querySelector('[data-testid="card-activity-bars"]')).toBeNull();
      expect(vmArchiveBtn.disabled).toBe(true);
      expect(localArchiveBtn.disabled).toBe(false);

      drawer.querySelector<HTMLButtonElement>('[data-testid="node-switcher-toggle"]')!.click();
      await flushAll();
      const vmOption = drawer.querySelector<HTMLElement>('[data-testid="node-option-node-vm"]')!;
      expect(vmOption.querySelector('[data-testid="node-option-awaiting-sync-node-vm"]')?.textContent).toContain("сверка");
      expect(vmOption.textContent).not.toContain("нет связи");

      // Delayed shell.snapshot for node-vm arrives -> signals, bars, and archive action return
      sock2.emitMessage({
        type: "shell.snapshot",
        nodeId: "node-vm",
        nodeEpoch: "epoch-vm-1",
        seq: 22,
        items: vmItems,
      });
      await flushAll();

      expect(vmWaitCard.dataset.stale).toBe("false");
      expect(vmWaitCard.dataset.freshness).toBe("fresh");
      expect(vmRunCard.querySelector('[data-testid="card-activity-bars"]')).not.toBeNull();
      expect(vmArchiveBtn.disabled).toBe(false);
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')?.textContent?.trim()).toBe("1");

      // Single-node tunnel drop -> node.status online before snapshot keeps ONLY node-vm awaiting sync
      sock2.emitMessage({
        type: "node.status",
        nodeId: "node-vm",
        state: "offline",
        nodeEpoch: "epoch-vm-1",
      });
      sock2.emitMessage({
        type: "node.status",
        nodeId: "node-vm",
        state: "online",
        nodeEpoch: "epoch-vm-2",
      });
      await flushAll();

      expect(vmWaitCard.dataset.freshness).toBe("awaiting_sync");
      expect(vmArchiveBtn.disabled).toBe(true);
      expect(localArchiveBtn.disabled).toBe(false);
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')).toBeNull();
      expect(host.querySelector('[data-testid="sidebar-signal-error"]')?.textContent?.trim()).toBe("1");
      expect(host.querySelector('[data-testid="sidebar-signal-offline"]')).toBeNull();

      // Snapshot for node-vm on new epoch reconciles it cleanly
      sock2.emitMessage({
        type: "shell.snapshot",
        nodeId: "node-vm",
        nodeEpoch: "epoch-vm-2",
        seq: 1,
        items: vmItems,
      });
      await flushAll();
      expect(vmWaitCard.dataset.freshness).toBe("fresh");
      expect(vmArchiveBtn.disabled).toBe(false);
      expect(host.querySelector('[data-testid="sidebar-signal-waiting"]')?.textContent?.trim()).toBe("1");
    } finally {
      unmount(component);
      stores.destroy();
    }
  });

  it("translates only the generic Pi error in failed result previews", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": (["failed", "completed"] as const).map((status) => makeSummary("node-local", status, {
        title: "Preview", status: "idle",
        result: { turnId: "t-1", status, text: "Pi reported a failed turn" },
      })),
    };
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const preview = (id: string) => host.querySelector(`[data-testid="session-card-node-local-${id}"] p`)?.textContent;
      expect(preview("failed")).toContain("Не удалось получить ответ модели");
      expect(preview("completed")).toContain("Pi reported a failed turn");
    } finally {
      await unmount(component);
    }
  });

  it("sanitizes markdown links and inline code in SessionCard result preview", async () => {
    const stores = createTestStores();
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSummary("node-local", "sess-md", {
          title: "Preview check",
          status: "idle",
          result: {
            turnId: "t-1",
            status: "completed",
            text: "Updated [src/stores/composer.ts](/private/var/folders/xx/composer.ts) and `saveDraft()` in **Composer**.",
          },
        }),
      ],
    };

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const card = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-md"]',
      )!;
      const preview = card.querySelector("p");
      expect(preview?.textContent?.trim()).toBe(
        "Updated src/stores/composer.ts and saveDraft() in Composer.",
      );
      expect(preview?.textContent).not.toContain("/private/var/folders");
      expect(preview?.textContent).not.toContain("`");
    } finally {
      unmount(component);
    }
  });
});
