// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, SessionSummary } from "../../../gen/client.js";
import { SnoozeStore } from "../../../stores/snooze.svelte.js";
import SessionCard from "../SessionCard.svelte";

const mounted: Array<{ component: Record<string, unknown>; host: HTMLElement }> = [];

afterEach(() => {
  while (mounted.length > 0) {
    const entry = mounted.pop();
    if (!entry) continue;
    try {
      void unmount(entry.component);
    } catch {
      // already unmounted
    }
    entry.host.remove();
  }
  document.body.innerHTML = "";
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function flushMicrotasks(): Promise<void> {
  flushSync();
  await tick();
  for (let i = 0; i < 4; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

const localNode: NodeInfo = {
  nodeId: "node-local",
  name: "Mac",
  role: "local",
  state: "online",
  capabilities: [],
};

const sampleTask = {
  source: "jira" as const,
  key: "DP-4812",
  title: "Обновление базовых Python-зависимостей",
  url: "https://jira.example/browse/DP-4812",
};

const sampleCrq = {
  provider: "gitlab" as const,
  host: "gitlab.example.com",
  repoPath: "org/nessie-instance",
  number: 92,
  projectName: "nessie-instance",
  title: "Update base Python packages",
  url: "https://gitlab.example.com/org/nessie-instance/-/merge_requests/92",
  state: "open" as const,
  ciState: "running" as const,
  source: "branch" as const,
  updatedAt: "2026-12-21T12:00:00Z",
};

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-local",
    title: "Обновление базовых Python-зависимостей и проверка сборки",
    harness: "agy",
    status: "running",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    projectCount: 3,
    firstProjectName: "nessie-instance",
    createdAt: "2026-12-21T11:55:00Z",
    updatedAt: "2026-12-21T12:00:00Z",
    statusChangedAt: "2026-12-21T12:00:00Z",
    ...overrides,
  };
}

function mountCard(
  item: SessionSummary,
  opts: {
    isPhone?: boolean;
    snooze?: SnoozeStore;
    onSelect?: (nodeId: string, sessionId: string) => void;
  } = {},
): HTMLElement {
  const host = document.createElement("div");
  document.body.appendChild(host);
  const component = mount(SessionCard, {
    target: host,
    props: {
      item,
      node: localNode,
      isLocalNode: true,
      active: false,
      wsConnected: true,
      summarySynced: true,
      isPhone: opts.isPhone ?? false,
      openSessionStreams: null,
      openSessionProjects: null,
      nowMs: Date.parse("2026-12-21T12:00:30Z"),
      inFlight: false,
      reconciling: false,
      snooze: opts.snooze,
      onSelect: opts.onSelect ?? vi.fn(),
      onArchive: vi.fn(),
      onRestore: vi.fn(),
      onDismissError: vi.fn(),
    },
  });
  mounted.push({ component, host });
  return host;
}

describe("SessionCard link layout (footer row + split preview)", () => {
  it("uses single-line full-width title and footer chip row on active cards with task and CRQ", async () => {
    const host = mountCard(
      makeSummary({
        status: "running",
        task: sampleTask,
        changeRequests: [sampleCrq],
      }),
    );
    await flushMicrotasks();

    const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-1"]');
    expect(card?.getAttribute("data-links-layout")).toBe("footer");

    const title = card?.querySelector<HTMLElement>(".zavod-animated-title");
    expect(title?.getAttribute("data-multiline")).toBe("false");

    const taskChip = card?.querySelector<HTMLAnchorElement>('[data-testid="session-task-badge"]');
    expect(taskChip?.getAttribute("data-task-badge-mode")).toBe("chip");
    expect(taskChip?.textContent).toContain("DP-4812");
    expect(taskChip?.href).toBe(sampleTask.url);

    const crqBtn = card?.querySelector<HTMLButtonElement>('[data-testid="session-crq-btn-node-local-sess-1"]');
    expect(crqBtn).not.toBeNull();
  });

  it("uses footer row for waiting and calm cards without preview, and keeps multiline title when no links exist", async () => {
    const waitingHost = mountCard(
      makeSummary({
        id: "sess-wait",
        status: "waiting_input",
        pendingDialogsCount: 1,
        changeRequests: [sampleCrq],
      }),
    );
    const plainHost = mountCard(
      makeSummary({
        id: "sess-plain",
        status: "running",
      }),
    );
    await flushMicrotasks();

    const waitingCard = waitingHost.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-wait"]');
    expect(waitingCard?.getAttribute("data-links-layout")).toBe("footer");
    expect(waitingCard?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("false");
    expect(waitingCard?.querySelector('[data-testid="session-task-badge"]')).toBeNull();
    expect(waitingCard?.querySelector('[data-testid="session-crq-btn-node-local-sess-wait"]')).not.toBeNull();

    const plainCard = plainHost.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-plain"]');
    expect(plainCard?.getAttribute("data-links-layout")).toBeNull();
    expect(plainCard?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("true");
  });

  it("keeps snoozed cards on multiline title and corner icon-only links so snooze schedule fits", async () => {
    const snooze = new SnoozeStore();
    try {
      snooze.snoozeTimed("node-local", "sess-snoozed", Date.parse("2026-12-22T10:00:00Z"));
      const host = mountCard(
        makeSummary({
          id: "sess-snoozed",
          status: "idle",
          task: sampleTask,
          changeRequests: [sampleCrq],
        }),
        { snooze },
      );
      await flushMicrotasks();

      const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-snoozed"]');
      expect(card?.getAttribute("data-links-layout")).toBe("corner");
      expect(card?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("true");
      expect(card?.querySelector('[data-testid="card-snooze-until"]')).not.toBeNull();

      const taskIcon = card?.querySelector<HTMLElement>('[data-testid="session-task-badge"]');
      expect(taskIcon?.getAttribute("data-task-badge-mode")).toBe("icon");
      expect(taskIcon?.textContent?.trim()).toBe("");
    } finally {
      snooze.destroy();
    }
  });

  it("splits desktop preview into full-width line 1 and corner-sharing line 2, re-splitting on resize", async () => {
    const resizeCallbacks: ResizeObserverCallback[] = [];
    class FakeResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        resizeCallbacks.push(cb);
      }
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    }
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);

    let titleWidth = 230;
    const linksWidth = 80;
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(() => {
      return {
        font: "",
        measureText: (value: string) => ({ width: Array.from(value).length * 10 }),
      } as unknown as CanvasRenderingContext2D;
    });
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(function (this: HTMLElement) {
      return this.classList.contains("zavod-card-title-row") ? titleWidth : 0;
    });
    vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
      return this.classList.contains("zavod-card-links") ? linksWidth : 0;
    });
    const origGetComputedStyle = window.getComputedStyle.bind(window);
    vi.spyOn(window, "getComputedStyle").mockImplementation((el: Element) => {
      const base = origGetComputedStyle(el);
      if (el instanceof HTMLElement && el.classList.contains("zavod-card-preview")) {
        return {
          ...base,
          fontStyle: "normal",
          fontWeight: "400",
          fontSize: "14.625px",
          fontFamily: "system-ui, sans-serif",
        } as CSSStyleDeclaration;
      }
      return base;
    });

    const previewText = "nessie-instance !92 (6b2e06a8): кодсканирование упало";
    const host = mountCard(
      makeSummary({
        id: "sess-done",
        status: "idle",
        task: sampleTask,
        changeRequests: [sampleCrq],
        result: { turnId: "t-1", status: "completed", text: previewText },
      }),
    );
    await flushMicrotasks();

    const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-done"]');
    expect(card?.getAttribute("data-links-layout")).toBe("corner");
    expect(card?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("false");
    expect(card?.querySelector('[data-testid="session-task-badge"]')?.getAttribute("data-task-badge-mode")).toBe("icon");

    const preview = card?.querySelector<HTMLElement>(".zavod-card-preview");
    expect(preview?.getAttribute("data-preview-split")).toBe("true");
    expect(preview?.querySelector(".zavod-card-preview-l1")?.textContent).toBe("nessie-instance !92");
    expect(preview?.querySelector(".zavod-card-preview-l2")?.textContent).toBe("(6b2e06a8): кодсканирование упало");
    expect(preview?.textContent?.replace(/\s+/g, " ").trim()).toBe(previewText);

    // Narrow sidebar triggers re-split via ResizeObserver
    titleWidth = 170;
    for (const cb of resizeCallbacks) {
      cb([], {} as ResizeObserver);
    }
    await flushMicrotasks();
    expect(preview?.querySelector(".zavod-card-preview-l1")?.textContent).toBe("nessie-instance");
    expect(preview?.querySelector(".zavod-card-preview-l2")?.textContent).toBe("!92 (6b2e06a8): кодсканирование упало");
  });

  it("keeps phone preview unsplit so 44px corner targets never collide with line 1", async () => {
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(() => {
      return {
        font: "",
        measureText: (value: string) => ({ width: Array.from(value).length * 10 }),
      } as unknown as CanvasRenderingContext2D;
    });
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(260);
    vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(96);

    const host = mountCard(
      makeSummary({
        id: "sess-phone",
        status: "idle",
        task: sampleTask,
        changeRequests: [sampleCrq],
        result: { turnId: "t-1", status: "completed", text: "nessie-instance !92 (6b2e06a8): кодсканирование упало" },
      }),
      { isPhone: true },
    );
    await flushMicrotasks();

    const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-phone"]');
    expect(card?.getAttribute("data-links-layout")).toBe("corner");
    const preview = card?.querySelector<HTMLElement>(".zavod-card-preview");
    expect(preview?.getAttribute("data-preview-split")).toBeNull();
    expect(preview?.querySelector(".zavod-card-preview-l1")).toBeNull();
  });
});
