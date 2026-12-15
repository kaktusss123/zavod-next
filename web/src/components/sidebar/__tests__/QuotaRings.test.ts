import { createRawSnippet, flushSync, mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, NodeQuotasResponse } from "../../../gen/client.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import { QuotasStore } from "../../../stores/quotas.svelte.js";
import {
  QUOTA_COLOR_CRITICAL,
  QUOTA_COLOR_NORMAL,
  QUOTA_COLOR_WARNING,
  QUOTA_ICON_NORMAL,
  QUOTA_TRACK_DEPLETED,
} from "../../../lib/quotas.js";
import {
  createMockApi,
  createTestStores,
} from "../../__tests__/shellFixtures.js";
import SidePanel from "../../ui/SidePanel.svelte";
import QuotaRings from "../QuotaRings.svelte";
import Sidebar from "../Sidebar.svelte";

const mounted: Array<{ comp: Record<string, unknown>; host: HTMLElement }> = [];

afterEach(() => {
  vi.useRealTimers();
  while (mounted.length > 0) {
    const item = mounted.pop()!;
    try {
      void unmount(item.comp);
    } catch {
      // Ignore already unmounted component.
    }
    item.host.remove();
  }
  document.body.innerHTML = "";
});

async function waitForBitsLayer(ms = 25): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, ms));
  flushSync();
  await tick();
}

function createPointerEvent(
  type: "pointerdown" | "pointerenter",
  init: { clientX?: number; clientY?: number; button?: number; pointerType?: string } = {},
): MouseEvent {
  const ev = new MouseEvent(type, {
    bubbles: true,
    cancelable: true,
    button: init.button ?? 0,
    clientX: init.clientX ?? 0,
    clientY: init.clientY ?? 0,
  });
  Object.defineProperty(ev, "pointerType", {
    value: init.pointerType ?? "mouse",
  });
  return ev;
}

function makeRect(left: number, top: number, width: number, height: number): DOMRect {
  return {
    x: left,
    y: top,
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
    toJSON: () => ({}),
  } as DOMRect;
}

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "work-mac",
    role: "local",
    state: "online",
    nodeEpoch: "ep-1",
    supportsQuotas: true,
    capabilities: [],
    ...overrides,
  };
}

function makeRichNodeQuotas(
  overrides?: Partial<NodeQuotasResponse>,
): NodeQuotasResponse {
  return {
    fetchedAt: "2026-12-15T04:00:00Z",
    harnesses: [
      {
        harness: "agy",
        status: "ok",
        fetchedAt: "2026-12-15T04:00:00Z",
        pools: [
          {
            id: "gemini",
            name: "Gemini Models",
            isPrimary: true,
            windows: [
              {
                kind: "5h",
                remainingPercent: 25,
                usedPercent: 75,
                durationMinutes: 300,
                resetAt: new Date(Date.now() + 2 * 3600_000 + 11 * 60_000).toISOString(),
              },
              {
                kind: "weekly",
                remainingPercent: 85,
                usedPercent: 15,
                durationMinutes: 10080,
                resetAt: new Date(Date.now() + 44 * 3600_000).toISOString(),
              },
            ],
          },
          {
            id: "3p",
            name: "Claude and GPT models",
            isPrimary: false,
            windows: [
              {
                kind: "5h",
                remainingPercent: 40,
                usedPercent: 60,
                durationMinutes: 300,
                disabled: true,
              },
              {
                kind: "weekly",
                remainingPercent: 0,
                usedPercent: 100,
                durationMinutes: 10080,
                resetAt: new Date(Date.now() + 20 * 3600_000).toISOString(),
              },
            ],
          },
        ],
      },
      {
        harness: "codex",
        status: "ok",
        planType: "pro",
        fetchedAt: "2026-12-15T04:00:00Z",
        pools: [
          {
            id: "codex",
            name: "Codex",
            isPrimary: true,
            windows: [
              {
                kind: "weekly",
                remainingPercent: 76,
                usedPercent: 24,
                durationMinutes: 10080,
                resetAt: new Date(Date.now() + 72 * 3600_000).toISOString(),
              },
            ],
          },
        ],
      },
    ],
    ...overrides,
  };
}

function mountQuotaRings(props: {
  quotas: QuotasStore;
  nodes: NodeInfo[];
  contextNodeId: string | null;
  isPhone?: boolean;
}) {
  const host = document.createElement("div");
  document.body.appendChild(host);
  const nodesById = Object.fromEntries(props.nodes.map((n) => [n.nodeId, n]));
  const comp = mount(QuotaRings, {
    target: host,
    props: {
      quotas: props.quotas,
      nodes: props.nodes,
      nodesById,
      contextNodeId: props.contextNodeId,
      isPhone: props.isPhone ?? false,
    },
  });
  flushSync();
  mounted.push({ comp, host });
  return { comp, host };
}

describe("QuotaRings component", () => {
  it("renders 1:2 split ring for agy (Gemini ONLY, no Claude alert dot) and continuous single ring for codex Pro", () => {
    const api = createMockApi({ getNodeQuotas: vi.fn(async () => makeRichNodeQuotas()) });
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = makeRichNodeQuotas();
    const localNode = makeNode();

    const { host } = mountQuotaRings({
      quotas,
      nodes: [localNode],
      contextNodeId: "node-local",
    });

    const agyBtn = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-agy"]');
    const codexBtn = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-codex"]');
    expect(agyBtn).not.toBeNull();
    expect(codexBtn).not.toBeNull();

    // agy ring: split 1:2 geometry, independent arc colors (5h amber, weekly calm chalk), NO red dot for Claude exhaustion.
    expect(agyBtn!.dataset.ringKind).toBe("split");
    expect(agyBtn!.getAttribute("aria-label")).toContain("Gemini Models");
    expect(agyBtn!.getAttribute("aria-label")).not.toContain("Claude");
    expect(agyBtn!.querySelector('[data-quota-arc="upper-fill"]')?.getAttribute("stroke")).toBe(QUOTA_COLOR_WARNING);
    expect(agyBtn!.querySelector('[data-quota-arc="lower-fill"]')?.getAttribute("stroke")).toBe(QUOTA_COLOR_NORMAL);
    expect(agyBtn!.querySelector('[data-quota-icon="agy"]')?.getAttribute("style")).toContain(
      "rgb(236, 235, 230)", // #ecebe6 — NOT red even though Claude weekly is 0%!
    );
    // Ensure there are zero alert-dot elements inside the ring button.
    expect(agyBtn!.querySelectorAll("circle")).toHaveLength(0);

    // codex Pro ring: continuous single ring (<circle>), calm chalk fill.
    expect(codexBtn!.dataset.ringKind).toBe("single");
    expect(codexBtn!.querySelector('[data-quota-arc="single-track"]')).not.toBeNull();
    expect(codexBtn!.querySelector('[data-quota-arc="single-fill"]')?.getAttribute("stroke")).toBe(QUOTA_COLOR_NORMAL);
  });

  it("renders depleted 0% primary ring with subtle red track and red center icon", () => {
    const api = createMockApi();
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = {
      fetchedAt: "2026-12-15T04:00:00Z",
      harnesses: [
        {
          harness: "codex",
          status: "ok",
          planType: "pro",
          fetchedAt: "2026-12-15T04:00:00Z",
          pools: [
            {
              id: "codex",
              name: "Codex",
              isPrimary: true,
              windows: [{ kind: "weekly", remainingPercent: 0, usedPercent: 100, durationMinutes: 10080 }],
            },
          ],
        },
      ],
    };

    const { host } = mountQuotaRings({
      quotas,
      nodes: [makeNode()],
      contextNodeId: "node-local",
    });

    const codexBtn = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-codex"]')!;
    expect(codexBtn.querySelector('[data-quota-arc="single-fill"]')).toBeNull();
    expect(codexBtn.querySelector('[data-quota-arc="single-track"]')?.getAttribute("stroke")).toBe(
      QUOTA_TRACK_DEPLETED,
    );
    expect(codexBtn.querySelector('[data-quota-icon="codex"]')?.getAttribute("style")).toContain(
      "rgb(255, 118, 110)", // #ff766e
    );
    expect(QUOTA_COLOR_CRITICAL).toBe("#ff766e");
    expect(QUOTA_ICON_NORMAL).toBe("#ecebe6");
  });

  it("opens popover immediately with cached data, shows Claude & disabled 5h honestly, auto-refreshes with NO refresh button, and restores focus on Escape", async () => {
    let resolveFresh!: (v: NodeQuotasResponse) => void;
    const getNodeQuotas = vi.fn(
      () =>
        new Promise<NodeQuotasResponse>((resolve) => {
          resolveFresh = resolve;
        }),
    );
    const api = createMockApi({ getNodeQuotas });
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = makeRichNodeQuotas();

    const { host } = mountQuotaRings({
      quotas,
      nodes: [makeNode()],
      contextNodeId: "node-local",
    });

    const agyBtn = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-agy"]')!;
    expect(agyBtn.getAttribute("aria-expanded")).toBe("false");

    agyBtn.click();
    flushSync();
    await tick();

    // Popover opens immediately with cached data AND triggers force=true refresh.
    expect(agyBtn.getAttribute("aria-expanded")).toBe("true");
    expect(getNodeQuotas).toHaveBeenCalledTimes(1);
    expect(getNodeQuotas).toHaveBeenCalledWith("node-local", true);

    const popover = document.body.querySelector<HTMLElement>('[data-testid="quota-popover"]');
    expect(popover).not.toBeNull();
    expect(agyBtn.getAttribute("aria-controls")).toBe(popover!.id);

    // Single node -> no node switcher rendered.
    expect(popover!.querySelector('[data-testid="quota-popover-nodes"]')).toBeNull();

    // Subtle "Обновление…" status visible while request is in flight.
    const refreshStatus = popover!.querySelector('[data-testid="quota-popover-refreshing"]');
    expect(refreshStatus?.textContent?.trim()).toBe("Обновление…");

    // ZERO manual force-refresh button anywhere in the popover!
    const buttons = Array.from(popover!.querySelectorAll("button"));
    expect(buttons.map((b) => b.dataset.testid)).toEqual(["quota-popover-close-btn"]);

    // Both Gemini Models AND Claude and GPT models appear inside the popover.
    expect(popover!.querySelector('[data-testid="quota-pool-agy-gemini"]')).not.toBeNull();
    expect(popover!.querySelector('[data-testid="quota-pool-agy-3p"]')).not.toBeNull();

    // Disabled 3p-5h window renders honestly as "не применяется" (NOT "40%") with no fill bar.
    const disabledWin = popover!.querySelector('[data-testid="quota-window-agy-3p-5h"]')!;
    expect(disabledWin.getAttribute("data-disabled")).toBe("true");
    expect(disabledWin.textContent).toContain("не применяется");
    expect(disabledWin.textContent).not.toContain("40%");

    // Resolve fresh data -> popover updates in place and clears "Обновление…".
    const updated = makeRichNodeQuotas();
    resolveFresh({
      ...updated,
      fetchedAt: "2026-12-15T04:01:00Z",
      harnesses: [
        updated.harnesses[0]!,
        {
          harness: "codex",
          status: "ok",
          planType: "pro",
          fetchedAt: "2026-12-15T04:01:00Z",
          pools: [
            {
              id: "codex",
              name: "Codex",
              isPrimary: true,
              windows: [{ kind: "weekly", remainingPercent: 61, usedPercent: 39, durationMinutes: 10080 }],
            },
          ],
        },
      ],
    });
    await tick();
    await Promise.resolve();
    flushSync();

    expect(refreshStatus?.textContent?.trim()).toBe("");
    expect(popover!.textContent).toContain("61%");

    // Escape closes popover and restores focus to trigger ring via restoreFocusWithoutTooltip.
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    flushSync();
    await tick();
    await Promise.resolve();

    expect(document.body.querySelector('[data-testid="quota-popover"]')).toBeNull();
    expect(agyBtn.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(agyBtn);
  });

  it("supports multi-node popover tabs with live refresh for capable online peers and honest offline/legacy messages", async () => {
    const peerSnapshot: NodeQuotasResponse = {
      fetchedAt: "2026-12-15T04:00:00Z",
      harnesses: [
        {
          harness: "codex",
          status: "ok",
          planType: "plus",
          fetchedAt: "2026-12-15T04:00:00Z",
          pools: [
            {
              id: "codex",
              name: "Codex",
              isPrimary: true,
              windows: [
                { kind: "5h", remainingPercent: 92, usedPercent: 8, durationMinutes: 300 },
                { kind: "weekly", remainingPercent: 55, usedPercent: 45, durationMinutes: 10080 },
              ],
            },
          ],
        },
      ],
    };

    const getNodeQuotas = vi.fn(async (nodeId: string) =>
      nodeId === "node-peer" ? peerSnapshot : makeRichNodeQuotas(),
    );
    const api = createMockApi({ getNodeQuotas });
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = makeRichNodeQuotas();

    const nodes = [
      makeNode({ nodeId: "node-local", name: "MacBook", state: "online", supportsQuotas: true }),
      makeNode({ nodeId: "node-peer", name: "GPU Box", role: "node", state: "online", supportsQuotas: true }),
      makeNode({ nodeId: "node-offline", name: "Laptop", role: "node", state: "offline", supportsQuotas: true }),
      makeNode({ nodeId: "node-legacy", name: "Old Node", role: "node", state: "online", supportsQuotas: undefined }),
    ];

    const { host } = mountQuotaRings({
      quotas,
      nodes,
      contextNodeId: "node-local",
      isPhone: true,
    });

    const ring = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-codex"]')!;
    expect(ring.classList.contains("is-phone")).toBe(true);
    expect(ring.getAttribute("aria-label")).toContain("MacBook");

    ring.click();
    flushSync();
    await tick();

    const popover = document.body.querySelector<HTMLElement>('[data-testid="quota-popover"]')!;
    expect(popover.querySelector('[data-testid="quota-popover-nodes"]')).not.toBeNull();
    expect(getNodeQuotas).toHaveBeenCalledWith("node-local", true);

    // Switch to remote online peer -> triggers live refresh and renders its Plus plan.
    popover.querySelector<HTMLButtonElement>('[data-testid="quota-node-tab-node-peer"]')!.click();
    flushSync();
    await tick();
    await Promise.resolve();
    flushSync();

    expect(getNodeQuotas).toHaveBeenCalledWith("node-peer", true);
    expect(popover.textContent).toContain("92%");
    expect(popover.textContent).toContain("55%");

    // Switch to offline node -> honest offline message, NO API call.
    const callsBeforeOffline = getNodeQuotas.mock.calls.length;
    popover.querySelector<HTMLButtonElement>('[data-testid="quota-node-tab-node-offline"]')!.click();
    flushSync();
    await tick();
    expect(getNodeQuotas.mock.calls.length).toBe(callsBeforeOffline);
    expect(popover.querySelector('[data-testid="quota-popover-offline"]')).not.toBeNull();

    // Switch to legacy peer without supportsQuotas -> honest unsupported message, NO API call.
    popover.querySelector<HTMLButtonElement>('[data-testid="quota-node-tab-node-legacy"]')!.click();
    flushSync();
    await tick();
    expect(getNodeQuotas.mock.calls.length).toBe(callsBeforeOffline);
    expect(popover.querySelector('[data-testid="quota-popover-unsupported"]')).not.toBeNull();
  });

  it("renders QuotaRings in Sidebar footer right slot and tracks context node priority", () => {
    const stores = createTestStores();
    const localNode = makeNode({ nodeId: "node-local", name: "Local Mac", role: "local" });
    const peerNode = makeNode({ nodeId: "node-peer", name: "Remote Box", role: "node" });
    stores.shell.localNodeId = "node-local";
    stores.shell.nodes = { "node-local": localNode, "node-peer": peerNode };

    stores.quotas.byNode["node-local"] = makeRichNodeQuotas();
    stores.quotas.byNode["node-peer"] = {
      fetchedAt: "2026-12-15T04:00:00Z",
      harnesses: [
        {
          harness: "codex",
          status: "ok",
          planType: "plus",
          fetchedAt: "2026-12-15T04:00:00Z",
          pools: [
            {
              id: "codex",
              name: "Codex",
              isPrimary: true,
              windows: [
                { kind: "5h", remainingPercent: 50, usedPercent: 50, durationMinutes: 300 },
                { kind: "weekly", remainingPercent: 80, usedPercent: 20, durationMinutes: 10080 },
              ],
            },
          ],
        },
      ],
    };

    const host = document.createElement("div");
    document.body.appendChild(host);
    const comp = mount(Sidebar, {
      target: host,
      props: {
        ws: stores.ws,
        shell: stores.shell,
        session: stores.session,
        archive: stores.archive,
        quotas: stores.quotas,
        draftNodeId: "node-local",
        onOpenCreate: () => {},
        onOpenSettings: () => {},
        onSelectSession: () => {},
      },
    });
    flushSync();
    mounted.push({ comp, host });

    const rightSlot = host.querySelector('[data-testid="sidebar-footer-right"]')!;
    expect(rightSlot.querySelector('[data-testid="quota-ring-agy"]')).not.toBeNull();
    expect(rightSlot.querySelector('[data-testid="quota-ring-codex"]')?.getAttribute("data-ring-kind")).toBe("single");

    // Switching sidebar node filter switches footer rings immediately to node-peer (codex Plus split ring, no agy).
    stores.archive.selectedNodeFilter = "node-peer";
    flushSync();
    expect(rightSlot.querySelector('[data-testid="quota-ring-agy"]')).toBeNull();
    expect(rightSlot.querySelector('[data-testid="quota-ring-codex"]')?.getAttribute("data-ring-kind")).toBe("split");
    expect(rightSlot.querySelector('[data-testid="quota-rings"]')?.getAttribute("data-context-node")).toBe("node-peer");

    // Reset filter to "all" with open session on node-peer -> stays on node-peer.
    stores.session.activeNodeId = "node-peer";
    stores.archive.selectedNodeFilter = "all";
    flushSync();
    expect(rightSlot.querySelector('[data-testid="quota-rings"]')?.getAttribute("data-context-node")).toBe("node-peer");

    // Closing session falls back to draftNodeId / localNodeId ("node-local").
    stores.session.activeNodeId = null;
    flushSync();
    expect(rightSlot.querySelector('[data-testid="quota-rings"]')?.getAttribute("data-context-node")).toBe("node-local");
    expect(rightSlot.querySelector('[data-testid="quota-ring-agy"]')).not.toBeNull();
  });

  it("closes open popover on outside pointerdown and restores focus to trigger ring cleanly", async () => {
    const api = createMockApi({ getNodeQuotas: vi.fn(async () => makeRichNodeQuotas()) });
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = makeRichNodeQuotas();

    const outside = document.createElement("div");
    outside.dataset.testid = "outside-canvas";
    document.body.appendChild(outside);

    const { host } = mountQuotaRings({
      quotas,
      nodes: [makeNode()],
      contextNodeId: "node-local",
    });

    const agyBtn = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-agy"]')!;
    agyBtn.click();
    flushSync();
    await waitForBitsLayer();

    const popover = document.body.querySelector<HTMLElement>('[data-testid="quota-popover"]');
    expect(popover).not.toBeNull();
    expect(popover!.id).toBe(agyBtn.getAttribute("aria-controls"));
    expect(document.activeElement).toBe(popover);

    // Give popover a concrete rect distinct from the outside click coordinates.
    vi.spyOn(popover!, "getBoundingClientRect").mockReturnValue(
      makeRect(10, 10, 300, 260),
    );

    outside.dispatchEvent(
      createPointerEvent("pointerdown", {
        pointerType: "mouse",
        button: 0,
        clientX: 500,
        clientY: 500,
      }),
    );
    await waitForBitsLayer(30);

    expect(document.body.querySelector('[data-testid="quota-popover"]')).toBeNull();
    expect(agyBtn.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(agyBtn);
    expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
  });

  it("layers cleanly inside an open overlay SidePanel drawer for interior clicks, focus, and Escape", async () => {
    const peerSnapshot: NodeQuotasResponse = {
      fetchedAt: "2026-12-15T04:00:00Z",
      harnesses: [
        {
          harness: "codex",
          status: "ok",
          planType: "plus",
          fetchedAt: "2026-12-15T04:00:00Z",
          pools: [
            {
              id: "codex",
              name: "Codex",
              isPrimary: true,
              windows: [
                { kind: "5h", remainingPercent: 88, usedPercent: 12, durationMinutes: 300 },
                { kind: "weekly", remainingPercent: 64, usedPercent: 36, durationMinutes: 10080 },
              ],
            },
          ],
        },
      ],
    };

    const getNodeQuotas = vi.fn(async (nodeId: string) =>
      nodeId === "node-peer" ? peerSnapshot : makeRichNodeQuotas(),
    );
    const api = createMockApi({ getNodeQuotas });
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = makeRichNodeQuotas();

    const nodes = [
      makeNode({ nodeId: "node-local", name: "MacBook", state: "online", supportsQuotas: true }),
      makeNode({ nodeId: "node-peer", name: "GPU Box", role: "node", state: "online", supportsQuotas: true }),
    ];
    const nodesById = Object.fromEntries(nodes.map((n) => [n.nodeId, n]));

    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    layout.openLeft();

    const host = document.createElement("div");
    document.body.appendChild(host);
    const panelChildren = createRawSnippet(() => ({
      render: () => `<div data-testid="drawer-inner"></div>`,
      setup: (el) => {
        const inner = mount(QuotaRings, {
          target: el,
          props: {
            quotas,
            nodes,
            nodesById,
            contextNodeId: "node-local",
            isPhone: true,
          },
        });
        return () => {
          void unmount(inner);
        };
      },
    }));

    const comp = mount(SidePanel, {
      target: host,
      props: {
        side: "left",
        layout,
        children: panelChildren,
      },
    });
    mounted.push({ comp, host });
    flushSync();
    await waitForBitsLayer();

    const drawer = document.body.querySelector<HTMLElement>('[data-testid="left-drawer"]');
    expect(drawer).not.toBeNull();
    expect(layout.leftOpen).toBe(true);

    const agyBtn = drawer!.querySelector<HTMLButtonElement>('[data-testid="quota-ring-agy"]')!;
    expect(agyBtn).not.toBeNull();
    agyBtn.focus();
    agyBtn.click();
    flushSync();
    await waitForBitsLayer();

    const popover = document.body.querySelector<HTMLElement>('[data-testid="quota-popover"]');
    expect(popover).not.toBeNull();
    expect(drawer!.contains(popover)).toBe(false);
    expect(layout.leftOpen).toBe(true);
    // Focus must remain inside the portaled popover (SidePanel FocusScope paused).
    expect(popover!.contains(document.activeElement)).toBe(true);

    // Position drawer on the left and portaled popover extending outside drawer bounds
    // so a click inside the popover would hit outside the drawer if layering were broken.
    vi.spyOn(drawer!, "getBoundingClientRect").mockReturnValue(
      makeRect(0, 0, 260, 844),
    );
    vi.spyOn(popover!, "getBoundingClientRect").mockReturnValue(
      makeRect(20, 300, 312, 360),
    );

    const peerTab = popover!.querySelector<HTMLButtonElement>('[data-testid="quota-node-tab-node-peer"]')!;
    peerTab.dispatchEvent(
      createPointerEvent("pointerdown", {
        pointerType: "mouse",
        button: 0,
        clientX: 300,
        clientY: 360,
      }),
    );
    peerTab.focus();
    peerTab.click();
    await waitForBitsLayer(30);

    // Both SidePanel and quota popover must stay open, node switched, and keyboard focus kept inside popover.
    expect(layout.leftOpen).toBe(true);
    expect(document.body.querySelector('[data-testid="left-drawer"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="quota-popover"]')).not.toBeNull();
    expect(popover!.getAttribute("data-selected-node")).toBe("node-peer");
    expect(popover!.textContent).toContain("88%");
    expect(document.activeElement).toBe(peerTab);

    // Escape must close ONLY the quota popover while leaving SidePanel open and restoring focus to the ring.
    document.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
    );
    await waitForBitsLayer();

    expect(document.body.querySelector('[data-testid="quota-popover"]')).toBeNull();
    expect(layout.leftOpen).toBe(true);
    expect(document.body.querySelector('[data-testid="left-drawer"]')).not.toBeNull();
    expect(document.activeElement).toBe(agyBtn);
  });

  it("refreshes ring tooltip countdowns on hover and focus before the popover is ever opened", async () => {
    vi.useFakeTimers();
    const baseMs = Date.parse("2026-12-15T10:00:00Z");
    vi.setSystemTime(baseMs);

    const api = createMockApi();
    const quotas = new QuotasStore(api);
    quotas.byNode["node-local"] = {
      fetchedAt: "2026-12-15T10:00:00Z",
      harnesses: [
        {
          harness: "agy",
          status: "ok",
          fetchedAt: "2026-12-15T10:00:00Z",
          pools: [
            {
              id: "gemini",
              name: "Gemini Models",
              isPrimary: true,
              windows: [
                {
                  kind: "5h",
                  remainingPercent: 70,
                  usedPercent: 30,
                  durationMinutes: 300,
                  resetAt: "2026-12-15T12:11:30Z",
                },
                {
                  kind: "weekly",
                  remainingPercent: 90,
                  usedPercent: 10,
                  durationMinutes: 10080,
                  resetAt: "2026-12-17T06:00:00Z",
                },
              ],
            },
          ],
        },
      ],
    };

    const { host } = mountQuotaRings({
      quotas,
      nodes: [makeNode()],
      contextNodeId: "node-local",
    });

    const agyBtn = host.querySelector<HTMLButtonElement>('[data-testid="quota-ring-agy"]')!;
    const describedById = agyBtn.getAttribute("aria-describedby")!;
    const descEl = document.getElementById(describedById)!;
    expect(agyBtn.getAttribute("aria-label")).toContain("через 2ч 11м");
    expect(descEl.textContent).toContain("через 2ч 11м");

    // Advance clock by 10 minutes without opening popover; hover updates countdown immediately.
    vi.setSystemTime(baseMs + 10 * 60_000);
    agyBtn.dispatchEvent(createPointerEvent("pointerenter", { pointerType: "mouse" }));
    flushSync();

    expect(agyBtn.getAttribute("aria-label")).toContain("через 2ч 1м");
    expect(descEl.textContent).toContain("через 2ч 1м");

    // Advance clock by another 10 minutes; focus updates countdown and renders fresh tooltip text.
    vi.setSystemTime(baseMs + 20 * 60_000);
    agyBtn.focus();
    flushSync();
    await tick();

    expect(agyBtn.getAttribute("aria-label")).toContain("через 1ч 51м");
    expect(descEl.textContent).toContain("через 1ч 51м");
    const tooltipEl = document.body.querySelector<HTMLElement>('[role="tooltip"]');
    expect(tooltipEl?.textContent).toContain("через 1ч 51м");
    expect(document.body.querySelector('[data-testid="quota-popover"]')).toBeNull();
  });
});
