import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../../App.svelte";
import type { NodeInfo, SessionSummary } from "../../../gen/client.js";
import { LayoutStore } from "../../../stores/layout.svelte.js";
import { SnoozeStore } from "../../../stores/snooze.svelte.js";
import { createTestStores, flushAll } from "../../__tests__/shellFixtures.js";
import SessionCard from "../SessionCard.svelte";

const LOCAL_NODE: NodeInfo = {
  nodeId: "node-local",
  name: "work-mac",
  role: "local",
  state: "online",
  nodeEpoch: "epoch-1",
  capabilities: [],
};

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Completed task",
    harness: "antigravity",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    projectCount: 1,
    firstProjectName: "zavod-next",
    result: {
      turnId: "turn-1",
      status: "completed",
      text: "Implemented and verified.",
    },
    createdAt: "2026-12-16T00:00:00Z",
    updatedAt: "2026-12-17T11:59:00Z",
    statusChangedAt: "2026-12-17T03:00:00Z",
    ...overrides,
  };
}

describe("SessionCard completed status age", () => {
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

  it("renders compact statusChangedAt age on active completed cards and falls back to updatedAt for older nodes", async () => {
    const nowMs = Date.parse("2026-12-17T12:00:00Z");

    const modernComp = mount(SessionCard, {
      target: host,
      props: {
        item: makeSummary({
          id: "sess-modern",
          updatedAt: "2026-12-17T11:59:00Z",
          statusChangedAt: "2026-12-17T03:00:00Z",
        }),
        node: LOCAL_NODE,
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs,
        inFlight: false,
        reconciling: false,
        onSelect: () => {},
        onArchive: () => {},
        onRestore: () => {},
        onDismissError: () => {},
      },
    });

    const legacyComp = mount(SessionCard, {
      target: host,
      props: {
        item: makeSummary({
          id: "sess-legacy",
          updatedAt: "2026-12-16T12:00:00Z",
          statusChangedAt: undefined,
        }),
        node: LOCAL_NODE,
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs,
        inFlight: false,
        reconciling: false,
        onSelect: () => {},
        onArchive: () => {},
        onRestore: () => {},
        onDismissError: () => {},
      },
    });

    try {
      await flushAll();

      const modernCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-modern"]',
      );
      const modernAge = modernCard?.querySelector<HTMLTimeElement>(
        '[data-testid="card-status-age"]',
      );
      expect(modernAge).not.toBeNull();
      expect(modernAge?.tagName).toBe("TIME");
      expect(modernAge?.textContent?.trim()).toBe("9h");
      expect(modernAge?.getAttribute("datetime")).toBe("2026-12-17T03:00:00Z");
      expect(modernAge?.getAttribute("aria-hidden")).toBe("true");
      expect(modernCard?.querySelector(".sr-only")?.textContent?.trim()).toContain(
        "Завершена 9 ч назад",
      );

      const legacyAge = host.querySelector<HTMLTimeElement>(
        '[data-testid="session-card-node-local-sess-legacy"] [data-testid="card-status-age"]',
      );
      expect(legacyAge).not.toBeNull();
      expect(legacyAge?.textContent?.trim()).toBe("1d");
      expect(legacyAge?.getAttribute("datetime")).toBe("2026-12-16T12:00:00Z");
    } finally {
      unmount(modernComp);
      unmount(legacyComp);
    }
  });

  it("hides status age on non-completed, archived, snoozed, stale, and subagent-active cards", async () => {
    const nowMs = Date.parse("2026-12-17T12:00:00Z");
    const snooze = new SnoozeStore();
    snooze.snoozeForever("node-local", "sess-snoozed");

    const cases: Array<{
      id: string;
      item: SessionSummary;
      wsConnected?: boolean;
      summarySynced?: boolean;
    }> = [
      {
        id: "sess-running",
        item: makeSummary({ id: "sess-running", status: "running", runningSubagentCount: 2 }),
      },
      {
        id: "sess-attention",
        item: makeSummary({ id: "sess-attention", status: "waiting_input", pendingDialogsCount: 1 }),
      },
      {
        id: "sess-error",
        item: makeSummary({ id: "sess-error", status: "error" }),
      },
      {
        id: "sess-failed-result",
        item: makeSummary({
          id: "sess-failed-result",
          status: "idle",
          result: { turnId: "t-err", status: "failed", text: "Boom" },
        }),
      },
      {
        id: "sess-calm",
        item: makeSummary({ id: "sess-calm", status: "idle", result: undefined }),
      },
      {
        id: "sess-archived",
        item: makeSummary({ id: "sess-archived", archivedAt: "2026-12-17T10:00:00Z" }),
      },
      {
        id: "sess-snoozed",
        item: makeSummary({ id: "sess-snoozed" }),
      },
      {
        id: "sess-stale",
        item: makeSummary({ id: "sess-stale" }),
        wsConnected: false,
      },
      {
        id: "sess-with-subagent",
        item: makeSummary({ id: "sess-with-subagent", runningSubagentCount: 1 }),
      },
    ];

    const mounted = cases.map((tc) =>
      mount(SessionCard, {
        target: host,
        props: {
          item: tc.item,
          node: LOCAL_NODE,
          isLocalNode: true,
          active: false,
          wsConnected: tc.wsConnected ?? true,
          summarySynced: tc.summarySynced ?? true,
          isPhone: false,
          openSessionStreams: null,
          openSessionProjects: null,
          nowMs,
          inFlight: false,
          reconciling: false,
          snooze,
          onSelect: () => {},
          onArchive: () => {},
          onRestore: () => {},
          onDismissError: () => {},
        },
      }),
    );

    try {
      await flushAll();
      for (const tc of cases) {
        const card = host.querySelector(
          `[data-testid="session-card-node-local-${tc.id}"]`,
        );
        expect(card).not.toBeNull();
        expect(card?.querySelector('[data-testid="card-status-age"]')).toBeNull();
      }
      expect(
        host.querySelector(
          '[data-testid="session-card-node-local-sess-with-subagent"] [data-testid="card-activity-bars"]',
        ),
      ).not.toBeNull();
    } finally {
      for (const comp of mounted) {
        unmount(comp);
      }
      snooze.destroy();
    }
  });

  it("ticks completed card status age live in the sidebar while online and refreshes on tab visibility", async () => {
    vi.useFakeTimers();
    const t0 = Date.parse("2026-12-17T12:00:00Z");
    vi.setSystemTime(t0);

    const stores = createTestStores();
    stores.ws.status = "connected";
    stores.shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-local",
      nodeEpoch: "epoch-1",
      seq: 1,
      items: [
        makeSummary({
          id: "sess-live-age",
          updatedAt: new Date(t0 - 180_000).toISOString(),
          statusChangedAt: new Date(t0 - 180_000).toISOString(),
        }),
      ],
    });

    const layout = new LayoutStore({ viewportWidth: 1280, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      flushSync();
      await tick();
      const getAgeText = () =>
        host
          .querySelector<HTMLElement>(
            '[data-testid="session-card-node-local-sess-live-age"] [data-testid="card-status-age"]',
          )
          ?.textContent?.trim();

      expect(getAgeText()).toBe("3m");

      // After 60 seconds, the periodic sidebar clock updates 3m -> 4m even when all nodes are online.
      await vi.advanceTimersByTimeAsync(60_000);
      flushSync();
      await tick();
      expect(getAgeText()).toBe("4m");

      // After waking a sleeping tab 2 hours later, visibilitychange refreshes immediately.
      vi.setSystemTime(t0 + 2 * 60 * 60_000);
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "visible",
      });
      document.dispatchEvent(new Event("visibilitychange"));
      flushSync();
      await tick();
      expect(getAgeText()).toBe("2h");
    } finally {
      unmount(component);
    }
  });
});
