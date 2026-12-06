import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type { NodeInfo, SessionSummary } from "../../../gen/client.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import { createTestStores, flushAll } from "../../__tests__/shellFixtures.js";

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
    vi.restoreAllMocks();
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

  it("exposes full nodeEpoch and seq on keyboard focus for a single local node and restores focus to peers button in pinned mode", async () => {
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
      // Single node hides node switcher; diagnostics live on the Nodes footer button
      expect(host.querySelector('[data-testid="node-switcher-region"]')).toBeNull();

      const peersBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-peers-btn"]',
      )!;
      expect(peersBtn).not.toBeNull();

      peersBtn.focus();
      await flushAll();

      const tooltip = document.body.querySelector<HTMLElement>('[role="tooltip"]');
      expect(tooltip).not.toBeNull();
      expect(tooltip?.textContent).toContain("WebSocket: connected");
      expect(tooltip?.textContent).toContain("work-mac (локальный)");
      expect(tooltip?.textContent).toContain(`nodeEpoch: ${longEpoch}`);
      expect(tooltip?.textContent).toContain("seq: 73");

      // Opening and closing PeersModal restores focus to the bound peersButtonEl
      peersBtn.click();
      await flushAll();
      const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(dialog).not.toBeNull();

      dialog.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[role="dialog"]')).toBeNull();
      expect(document.activeElement).toBe(peersBtn);
    } finally {
      unmount(component);
    }
  });

  it("keeps main list, archive content, expand toggle, and Nodes footer accessible with 2 nodes, 6 active tasks, and 65 archived tasks", async () => {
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

      // Open archive without full expand
      const archiveToggle = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="archive-group-toggle"]',
      )!;
      expect(archiveToggle.textContent).toContain("65");
      archiveToggle.click();
      await flushAll();

      const body = leftDrawer.querySelector<HTMLElement>('[data-testid="sidebar-body"]')!;
      const mainList = leftDrawer.querySelector<HTMLElement>(
        '[data-testid="sidebar-main-list"]',
      )!;
      const archiveScroll = leftDrawer.querySelector<HTMLElement>(
        '[data-testid="archive-scroll-list"]',
      )!;
      const expandBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="archive-expand-toggle"]',
      )!;
      const peersBtn = leftDrawer.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-peers-btn"]',
      )!;

      expect(body).not.toBeNull();
      expect(mainList).not.toBeNull();
      expect(mainList.classList.contains("zavod-sidebar-main-list")).toBe(true);
      expect(mainList.querySelectorAll('[data-session-select-btn="true"]').length).toBe(6);
      expect(archiveScroll).not.toBeNull();
      expect(archiveScroll.dataset.expanded).toBe("false");
      expect(expandBtn).not.toBeNull();
      expect(expandBtn.getAttribute("aria-pressed")).toBe("false");
      expect(peersBtn).not.toBeNull();

      // Expand archive -> hides main list, expands archive, keeps Nodes footer mounted
      expandBtn.click();
      await flushAll();
      expect(leftDrawer.querySelector('[data-testid="sidebar-main-list"]')).toBeNull();
      expect(
        leftDrawer.querySelector<HTMLElement>('[data-testid="archive-scroll-list"]')
          ?.dataset.expanded,
      ).toBe("true");
      expect(leftDrawer.querySelector('[data-testid="sidebar-peers-btn"]')).not.toBeNull();

      // Collapse archive back -> restores main list
      expandBtn.click();
      await flushAll();
      expect(
        leftDrawer.querySelector('[data-testid="sidebar-main-list"]'),
      ).not.toBeNull();
    } finally {
      unmount(component);
    }
  });
});
