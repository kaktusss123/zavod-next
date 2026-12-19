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

  it("renders status age on active running and waiting_input cards alongside subagent pips without legacy updatedAt fallback", async () => {
    const nowMs = Date.parse("2026-12-17T12:00:00Z");

    const mounted = [
      mount(SessionCard, {
        target: host,
        props: {
          item: makeSummary({
            id: "sess-running-solo",
            status: "running",
            result: undefined,
            runningSubagentCount: 0,
            statusChangedAt: "2026-12-17T11:53:00Z",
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
      }),
      mount(SessionCard, {
        target: host,
        props: {
          item: makeSummary({
            id: "sess-running-subagents",
            status: "running",
            result: undefined,
            runningSubagentCount: 3,
            statusChangedAt: "2026-12-17T11:46:00Z",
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
      }),
      mount(SessionCard, {
        target: host,
        props: {
          item: makeSummary({
            id: "sess-waiting-input",
            status: "waiting_input",
            pendingDialogsCount: 1,
            result: undefined,
            runningSubagentCount: 1,
            statusChangedAt: "2026-12-17T10:00:00Z",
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
      }),
      mount(SessionCard, {
        target: host,
        props: {
          item: makeSummary({
            id: "sess-running-legacy",
            status: "running",
            result: undefined,
            runningSubagentCount: 1,
            updatedAt: "2026-12-17T11:55:00Z",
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
      }),
    ];

    try {
      await flushAll();

      const soloCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-running-solo"]',
      );
      const soloAge = soloCard?.querySelector<HTMLTimeElement>(
        '[data-testid="card-status-age"]',
      );
      expect(soloAge?.textContent?.trim()).toBe("7m");
      expect(soloAge?.getAttribute("data-status-age-kind")).toBe("running");
      expect(soloAge?.getAttribute("datetime")).toBe("2026-12-17T11:53:00Z");
      expect(soloCard?.querySelector('[data-testid="card-activity-bars"]')).toBeNull();
      expect(soloCard?.querySelector(".sr-only")?.textContent?.trim()).toContain(
        "Выполняется 7 мин",
      );

      const subCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-running-subagents"]',
      );
      const subPips = subCard?.querySelector<HTMLElement>(
        '[data-testid="card-activity-bars"]',
      );
      const subAge = subCard?.querySelector<HTMLTimeElement>(
        '[data-testid="card-status-age"]',
      );
      expect(subPips).not.toBeNull();
      expect(subAge?.textContent?.trim()).toBe("14m");
      expect(subAge?.getAttribute("data-status-age-kind")).toBe("running");
      // Subagent pips precede the right-anchored status age.
      expect(
        Boolean(
          subPips &&
            subAge &&
            (subPips.compareDocumentPosition(subAge) & Node.DOCUMENT_POSITION_FOLLOWING),
        ),
      ).toBe(true);
      expect(subCard?.querySelector(".sr-only")?.textContent?.trim()).toContain(
        "Выполняется 14 мин",
      );

      const waitCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-waiting-input"]',
      );
      const waitPips = waitCard?.querySelector<HTMLElement>(
        '[data-testid="card-activity-bars"]',
      );
      const waitAge = waitCard?.querySelector<HTMLTimeElement>(
        '[data-testid="card-status-age"]',
      );
      expect(waitPips).not.toBeNull();
      expect(waitAge?.textContent?.trim()).toBe("2h");
      expect(waitAge?.getAttribute("data-status-age-kind")).toBe("waiting");
      expect(waitCard?.querySelector(".sr-only")?.textContent?.trim()).toContain(
        "Ждёт ответа 2 ч",
      );

      const legacyRunningCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-running-legacy"]',
      );
      expect(
        legacyRunningCard?.querySelector('[data-testid="card-activity-bars"]'),
      ).not.toBeNull();
      expect(
        legacyRunningCard?.querySelector('[data-testid="card-status-age"]'),
      ).toBeNull();
    } finally {
      for (const comp of mounted) {
        unmount(comp);
      }
    }
  });

  it("hides status age on stopping, mismatching attention, error, calm, archived, snoozed, stale, and completed subagent-active cards", async () => {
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
        id: "sess-stopping",
        item: makeSummary({ id: "sess-stopping", status: "stopping", result: undefined }),
      },
      {
        id: "sess-attention-mismatch",
        item: makeSummary({
          id: "sess-attention-mismatch",
          status: "running",
          pendingDialogsCount: 1,
          result: undefined,
        }),
      },
      {
        id: "sess-waiting-legacy",
        item: makeSummary({
          id: "sess-waiting-legacy",
          status: "waiting_input",
          pendingDialogsCount: 1,
          result: undefined,
          statusChangedAt: undefined,
        }),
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
        item: makeSummary({ id: "sess-stale", status: "running", result: undefined }),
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
      const subagentCard = host.querySelector<HTMLElement>(
        '[data-testid="session-card-node-local-sess-with-subagent"]',
      )!;
      expect(subagentCard.dataset.tone).toBe("running");
      expect(
        subagentCard.querySelector('[data-testid="card-activity-bars"]'),
      ).not.toBeNull();
      expect(
        subagentCard.querySelector(
          '[data-testid="session-snooze-btn-node-local-sess-with-subagent"]',
        ),
      ).toBeNull();
      expect(subagentCard.textContent).not.toContain("Implemented and verified.");
    } finally {
      for (const comp of mounted) {
        unmount(comp);
      }
      snooze.destroy();
    }
  });

  it("ticks completed, running, and waiting card status ages live in the sidebar while online and refreshes on tab visibility", async () => {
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
        makeSummary({
          id: "sess-live-running",
          status: "running",
          result: undefined,
          runningSubagentCount: 2,
          updatedAt: new Date(t0 - 120_000).toISOString(),
          statusChangedAt: new Date(t0 - 120_000).toISOString(),
        }),
        makeSummary({
          id: "sess-live-waiting",
          status: "waiting_input",
          pendingDialogsCount: 1,
          result: undefined,
          updatedAt: new Date(t0 - 300_000).toISOString(),
          statusChangedAt: new Date(t0 - 300_000).toISOString(),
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
      const getAgeText = (id: string) =>
        host
          .querySelector<HTMLElement>(
            `[data-testid="session-card-node-local-${id}"] [data-testid="card-status-age"]`,
          )
          ?.textContent?.trim();

      expect(getAgeText("sess-live-age")).toBe("3m");
      expect(getAgeText("sess-live-running")).toBe("2m");
      expect(getAgeText("sess-live-waiting")).toBe("5m");

      // After 60 seconds, the periodic sidebar clock updates all active/completed ages even when all nodes are online.
      await vi.advanceTimersByTimeAsync(60_000);
      flushSync();
      await tick();
      expect(getAgeText("sess-live-age")).toBe("4m");
      expect(getAgeText("sess-live-running")).toBe("3m");
      expect(getAgeText("sess-live-waiting")).toBe("6m");

      // After waking a sleeping tab 2 hours later, visibilitychange refreshes immediately.
      vi.setSystemTime(t0 + 2 * 60 * 60_000);
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "visible",
      });
      document.dispatchEvent(new Event("visibilitychange"));
      flushSync();
      await tick();
      expect(getAgeText("sess-live-age")).toBe("2h");
      expect(getAgeText("sess-live-running")).toBe("2h");
      expect(getAgeText("sess-live-waiting")).toBe("2h");
    } finally {
      unmount(component);
    }
  });

  it("activates the sidebar age clock when only running or waiting sessions exist", async () => {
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
          id: "sess-only-running",
          status: "running",
          result: undefined,
          updatedAt: new Date(t0 - 60_000).toISOString(),
          statusChangedAt: new Date(t0 - 60_000).toISOString(),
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
            '[data-testid="session-card-node-local-sess-only-running"] [data-testid="card-status-age"]',
          )
          ?.textContent?.trim();

      expect(getAgeText()).toBe("1m");
      await vi.advanceTimersByTimeAsync(60_000);
      flushSync();
      await tick();
      expect(getAgeText()).toBe("2m");
    } finally {
      unmount(component);
    }
  });

  it("activates the sidebar age clock when only waiting_input sessions exist", async () => {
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
          id: "sess-only-waiting",
          status: "waiting_input",
          pendingDialogsCount: 1,
          result: undefined,
          updatedAt: new Date(t0 - 120_000).toISOString(),
          statusChangedAt: new Date(t0 - 120_000).toISOString(),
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
            '[data-testid="session-card-node-local-sess-only-waiting"] [data-testid="card-status-age"]',
          )
          ?.textContent?.trim();

      expect(getAgeText()).toBe("2m");
      await vi.advanceTimersByTimeAsync(60_000);
      flushSync();
      await tick();
      expect(getAgeText()).toBe("3m");
    } finally {
      unmount(component);
    }
  });

  it("shows both subagent activity and elapsed age together in the summary popover for running sessions", async () => {
    const nowMs = Date.parse("2026-12-17T12:00:00Z");

    const comp = mount(SessionCard, {
      target: host,
      props: {
        item: makeSummary({
          id: "sess-running-popover",
          status: "running",
          result: undefined,
          runningSubagentCount: 2,
          statusChangedAt: "2026-12-17T11:46:00Z",
          changeRequests: [
            {
              provider: "github",
              host: "github.com",
              repoPath: "kaktusss123/zavod-next",
              number: 101,
              projectName: "zavod-next",
              url: "https://github.com/kaktusss123/zavod-next/pull/101",
              state: "open",
              ciState: "running",
              source: "branch",
              updatedAt: "2026-12-17T11:50:00Z",
            },
          ],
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
      const crqBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="session-crq-btn-node-local-sess-running-popover"]',
      );
      expect(crqBtn).not.toBeNull();
      crqBtn?.click();
      await flushAll();

      const popover = document.body.querySelector<HTMLElement>(
        '[data-testid="session-crq-popover-node-local-sess-running-popover"]',
      );
      expect(popover).not.toBeNull();
      expect(popover?.textContent).toContain("2 субагента работают");
      expect(popover?.textContent).toContain("Выполняется 14 мин");
    } finally {
      unmount(comp);
    }
  });
});
