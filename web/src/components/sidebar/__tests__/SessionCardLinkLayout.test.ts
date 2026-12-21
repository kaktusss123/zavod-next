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

const sampleGitLabCrq = {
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

const sampleGitHubCrq = {
  provider: "github" as const,
  host: "github.com",
  repoPath: "kaktusss123/zavod-next",
  number: 133,
  projectName: "zavod-next",
  title: "Move phone header task controls",
  url: "https://github.com/kaktusss123/zavod-next/pull/133",
  state: "merged" as const,
  ciState: "passed" as const,
  source: "action" as const,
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

describe("SessionCard unified footer link layout", () => {
  it("shows expanded task key and formatted CRQ number (!N / #N) on active cards", async () => {
    const gitlabHost = mountCard(
      makeSummary({
        id: "sess-gl",
        status: "running",
        task: sampleTask,
        changeRequests: [sampleGitLabCrq],
      }),
    );
    const githubHost = mountCard(
      makeSummary({
        id: "sess-gh",
        status: "running",
        changeRequests: [sampleGitHubCrq],
      }),
    );
    await flushMicrotasks();

    const glCard = gitlabHost.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-gl"]');
    expect(glCard?.getAttribute("data-links-layout")).toBe("footer");
    expect(glCard?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("false");

    const taskChip = glCard?.querySelector<HTMLAnchorElement>('[data-testid="session-task-badge"]');
    expect(taskChip?.getAttribute("data-task-badge-mode")).toBe("chip");
    expect(taskChip?.textContent).toContain("DP-4812");
    expect(taskChip?.href).toBe(sampleTask.url);

    const glCrqBtn = glCard?.querySelector<HTMLButtonElement>('[data-testid="session-crq-btn-node-local-sess-gl"]');
    expect(glCrqBtn?.textContent?.trim()).toBe("!92");

    const ghCard = githubHost.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-gh"]');
    expect(ghCard?.getAttribute("data-links-layout")).toBe("footer");
    expect(ghCard?.querySelector('[data-testid="session-task-badge"]')).toBeNull();
    const ghCrqBtn = ghCard?.querySelector<HTMLButtonElement>('[data-testid="session-crq-btn-node-local-sess-gh"]');
    expect(ghCrqBtn?.textContent?.trim()).toBe("#133");
  });

  it("shows +N label when a session has multiple change requests", async () => {
    const fiveCrqs = Array.from({ length: 5 }, (_, idx) => ({
      ...sampleGitLabCrq,
      number: 90 + idx,
      url: `https://gitlab.example.com/org/nessie-instance/-/merge_requests/${90 + idx}`,
    }));
    const host = mountCard(
      makeSummary({
        id: "sess-multi",
        status: "running",
        task: sampleTask,
        changeRequests: fiveCrqs,
      }),
    );
    await flushMicrotasks();

    const crqBtn = host.querySelector<HTMLButtonElement>('[data-testid="session-crq-btn-node-local-sess-multi"]');
    expect(crqBtn?.textContent?.trim()).toBe("+5");
  });

  it("clamps preview to 1 line and uses the same expanded footer row on finished cards (desktop and phone)", async () => {
    const fiveCrqs = Array.from({ length: 5 }, (_, idx) => ({
      ...sampleGitLabCrq,
      number: 100 + idx,
      url: `https://gitlab.example.com/org/nessie-instance/-/merge_requests/${100 + idx}`,
    }));
    const summary = makeSummary({
      id: "sess-done",
      status: "idle",
      task: sampleTask,
      changeRequests: fiveCrqs,
      result: {
        turnId: "t-1",
        status: "completed",
        text: "Готово: Jira переведена, MR в argo-deploy опубликован",
      },
    });

    for (const isPhone of [false, true]) {
      const host = mountCard(summary, { isPhone });
      await flushMicrotasks();

      const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-done"]');
      expect(card?.getAttribute("data-links-layout")).toBe("footer");
      expect(card?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("false");

      const preview = card?.querySelector<HTMLElement>(".zavod-card-preview");
      expect(preview?.getAttribute("data-preview-lines")).toBe("1");
      expect(preview?.classList.contains("is-single-line")).toBe(true);

      const taskBadge = card?.querySelector<HTMLElement>('[data-testid="session-task-badge"]');
      expect(taskBadge?.getAttribute("data-task-badge-mode")).toBe("chip");
      expect(taskBadge?.textContent).toContain("DP-4812");

      const crqBtn = card?.querySelector<HTMLButtonElement>('[data-testid="session-crq-btn-node-local-sess-done"]');
      expect(crqBtn?.textContent?.trim()).toBe("+5");
    }
  });

  it("keeps 2-line preview on finished cards without links and multiline title on plain running cards", async () => {
    const donePlainHost = mountCard(
      makeSummary({
        id: "sess-done-plain",
        status: "idle",
        result: {
          turnId: "t-1",
          status: "completed",
          text: "Готово: две строки предпросмотра, когда нет задачи и CRQ",
        },
      }),
    );
    const runPlainHost = mountCard(
      makeSummary({
        id: "sess-run-plain",
        status: "running",
      }),
    );
    await flushMicrotasks();

    const doneCard = donePlainHost.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-done-plain"]');
    expect(doneCard?.getAttribute("data-links-layout")).toBeNull();
    const preview = doneCard?.querySelector<HTMLElement>(".zavod-card-preview");
    expect(preview?.getAttribute("data-preview-lines")).toBe("2");
    expect(preview?.classList.contains("is-single-line")).toBe(false);

    const runCard = runPlainHost.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-run-plain"]');
    expect(runCard?.getAttribute("data-links-layout")).toBeNull();
    expect(runCard?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("true");
  });

  it("uses the same expanded footer row on snoozed cards with links", async () => {
    const snooze = new SnoozeStore();
    try {
      snooze.snoozeTimed("node-local", "sess-snoozed", Date.parse("2026-12-22T10:00:00Z"));
      const host = mountCard(
        makeSummary({
          id: "sess-snoozed",
          status: "idle",
          task: sampleTask,
          changeRequests: [sampleGitLabCrq],
        }),
        { snooze },
      );
      await flushMicrotasks();

      const card = host.querySelector<HTMLElement>('[data-testid="session-card-node-local-sess-snoozed"]');
      expect(card?.getAttribute("data-links-layout")).toBe("footer");
      expect(card?.querySelector(".zavod-animated-title")?.getAttribute("data-multiline")).toBe("false");
      expect(card?.querySelector('[data-testid="card-snooze-until"]')).not.toBeNull();

      const taskBadge = card?.querySelector<HTMLElement>('[data-testid="session-task-badge"]');
      expect(taskBadge?.getAttribute("data-task-badge-mode")).toBe("chip");
      expect(taskBadge?.textContent).toContain("DP-4812");

      const crqBtn = card?.querySelector<HTMLButtonElement>('[data-testid="session-crq-btn-node-local-sess-snoozed"]');
      expect(crqBtn?.textContent?.trim()).toBe("!92");
    } finally {
      snooze.destroy();
    }
  });
});
