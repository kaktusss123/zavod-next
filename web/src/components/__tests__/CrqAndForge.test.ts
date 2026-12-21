// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schemas, SessionSummary } from "../../gen/client.js";
import ForgeIntegrationsSection from "../sidebar/ForgeIntegrationsSection.svelte";
import SessionCard from "../sidebar/SessionCard.svelte";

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
});

async function flushMicrotasks(): Promise<void> {
  flushSync();
  await tick();
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

function makeSessionSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-crq-1",
    nodeId: "node-local",
    title: "Refactor forge status",
    harness: "agy",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    projectCount: 1,
    firstProjectName: "zavod-next",
    createdAt: "2026-12-11T10:00:00Z",
    updatedAt: "2026-12-11T10:05:00Z",
    ...overrides,
  };
}

describe("CRQ badges & Forge integrations UI", () => {
  it("renders aggregate CRQ badge on SessionCard and opens pinned popover on click", async () => {
    const onSelect = vi.fn();
    const item = makeSessionSummary({
      task: { source: "jira", key: "WEB-47", title: "Check builds", url: "https://jira.example/browse/WEB-47" },
      changeRequests: [
        {
          provider: "github",
          host: "github.com",
          repoPath: "kaktusss123/zavod-next",
          number: 47,
          projectName: "zavod-next",
          title: "Add CRQ badges",
          url: "https://github.com/kaktusss123/zavod-next/pull/47",
          state: "open",
          ciState: "passed",
          ciUrl: "https://github.com/kaktusss123/zavod-next/actions/runs/4718",
          ciRunId: "4718",
          source: "branch",
          updatedAt: "2026-12-11T10:05:00Z",
        },
        {
          provider: "gitlab",
          host: "gitlab.example.com",
          repoPath: "org/demo-kit",
          number: 93,
          projectName: "demo-kit",
          title: "Verify worktree recovery",
          url: "https://gitlab.example.com/org/demo-kit/-/merge_requests/93",
          state: "draft",
          ciState: "failed",
          ciUrl: "https://gitlab.example.com/org/demo-kit/-/pipelines/9307",
          ciRunId: "9307",
          source: "event",
          updatedAt: "2026-12-11T10:05:00Z",
        },
      ],
    });

    const host = document.createElement("div");
    document.body.appendChild(host);
    const component = mount(SessionCard, {
      target: host,
      props: {
        item,
        node: {
          nodeId: "node-local",
          name: "Mac",
          role: "local",
          state: "online",
          capabilities: [],
        },
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.now(),
        inFlight: false,
        reconciling: false,
        onSelect,
        onArchive: vi.fn(),
        onRestore: vi.fn(),
        onDismissError: vi.fn(),
      },
    });
    mounted.push({ component, host });
    await flushMicrotasks();

    const btn = host.querySelector<HTMLButtonElement>(
      '[data-testid="session-crq-btn-node-local-sess-crq-1"]',
    );
    expect(btn).not.toBeNull();
    expect(btn?.getAttribute("data-crq-state")).toBe("open");
    expect(btn?.getAttribute("data-crq-ci")).toBe("failed");
    expect(btn?.textContent?.trim()).toBe("+2");
    const task = host.querySelector<HTMLAnchorElement>('[data-testid="session-task-badge"]');
    expect(task?.href).toBe(item.task?.url);
    expect(task?.getAttribute("aria-label")).toContain("WEB-47");
    expect(task?.querySelector("svg")).not.toBeNull();

    btn?.click();
    await flushMicrotasks();
    expect(onSelect).not.toHaveBeenCalled();

    const popover = document.querySelector<HTMLElement>(
      '[data-testid="session-crq-popover-node-local-sess-crq-1"]',
    );
    expect(popover).not.toBeNull();
    expect(popover?.textContent).toContain("#47");
    expect(popover?.textContent).toContain("!93");
    expect(popover?.textContent).toContain("CI");
    expect(popover?.querySelector('a[href="https://jira.example/browse/WEB-47"]')?.textContent?.trim()).toBe("WEB-47");
  });

  it("shows passed CI badge on SessionCard when one PR passed and another repo has no CI (none), without rendering a CI chip on the none row", async () => {
    const item = makeSessionSummary({
      id: "sess-crq-none",
      changeRequests: [
        {
          provider: "github",
          host: "github.com",
          repoPath: "kaktusss123/zavod-next",
          number: 63,
          projectName: "zavod-next",
          title: "Fix Pi steering",
          url: "https://github.com/kaktusss123/zavod-next/pull/63",
          state: "merged",
          ciState: "passed",
          ciUrl: "https://github.com/kaktusss123/zavod-next/actions/runs/49328749484",
          ciRunId: "49328749484",
          source: "branch",
          updatedAt: "2026-12-14T16:13:00Z",
        },
        {
          provider: "github",
          host: "github.com",
          repoPath: "example/demo-kit",
          number: 113,
          projectName: "demo-kit",
          title: "Remove review screen",
          url: "https://github.com/example/demo-kit/pull/113",
          state: "merged",
          ciState: "none",
          source: "branch",
          updatedAt: "2026-12-14T15:52:00Z",
        },
      ],
    });

    const host = document.createElement("div");
    document.body.appendChild(host);
    const component = mount(SessionCard, {
      target: host,
      props: {
        item,
        node: {
          nodeId: "node-local",
          name: "Mac",
          role: "local",
          state: "online",
          capabilities: [],
        },
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.now(),
        inFlight: false,
        reconciling: false,
        onSelect: vi.fn(),
        onArchive: vi.fn(),
        onRestore: vi.fn(),
        onDismissError: vi.fn(),
      },
    });
    mounted.push({ component, host });
    await flushMicrotasks();

    const btn = host.querySelector<HTMLButtonElement>(
      '[data-testid="session-crq-btn-node-local-sess-crq-none"]',
    );
    expect(btn?.getAttribute("data-crq-state")).toBe("merged");
    expect(btn?.getAttribute("data-crq-ci")).toBe("passed");

    btn?.click();
    await flushMicrotasks();
    const rowWithCI = document.querySelector('[data-testid="crq-badge-github-63"]');
    const rowWithoutCI = document.querySelector('[data-testid="crq-badge-github-113"]');
    expect(rowWithCI?.textContent).toContain("CI");
    expect(rowWithoutCI?.textContent).not.toContain("CI");
  });

  it("loads per-host forge status and submits token login via guided form", async () => {
    const initialStatus: Schemas["NodeForgeStatusResponse"] = {
      checkedAt: "2026-12-11T10:00:00Z",
      providers: [
        {
          provider: "github",
          binary: "gh",
          installed: true,
          version: "gh version 2.67.0",
          resolvedPath: "/opt/homebrew/bin/gh",
          hosts: [
            {
              host: "github.com",
              status: "network_error",
              detectedFromRepos: true,
              message: "proxyconnect tcp: lookup http: no such host",
              tokenUrl:
                "https://github.com/settings/tokens/new?scopes=repo,read:org&description=ZAVOD",
            },
          ],
        },
        {
          provider: "gitlab",
          binary: "glab",
          installed: true,
          version: "glab version 1.53.0",
          resolvedPath: "/opt/homebrew/bin/glab",
          hosts: [
            {
              host: "gitlab.example.com",
              status: "unauthenticated",
              detectedFromRepos: true,
              message: "Вход на gitlab.example.com не выполнен",
              tokenUrl:
                "https://gitlab.example.com/-/user_settings/personal_access_tokens?name=ZAVOD&scopes=api,read_repository",
            },
          ],
        },
      ],
    };

    const loggedInStatus: Schemas["NodeForgeStatusResponse"] = {
      ...initialStatus,
      providers: [
        initialStatus.providers[0]!,
        {
          ...initialStatus.providers[1]!,
          hosts: [
            {
              host: "gitlab.example.com",
              status: "authenticated",
              username: "devuser",
              detectedFromRepos: true,
            },
          ],
        },
      ],
    };

    const onLoadStatus = vi.fn().mockResolvedValue(initialStatus);
    const onLoginHost = vi.fn().mockResolvedValue(loggedInStatus);

    const host = document.createElement("div");
    document.body.appendChild(host);
    const component = mount(ForgeIntegrationsSection, {
      target: host,
      props: {
        nodeId: "node-local",
        isOnline: true,
        onLoadStatus,
        onLoginHost,
        onLogoutHost: vi.fn(),
        onSaveConfig: vi.fn(),
      },
    });
    mounted.push({ component, host });
    await flushMicrotasks();

    const hostRow = host.querySelector<HTMLElement>(
      '[data-testid="forge-host-gitlab-gitlab.example.com"]',
    );
    expect(hostRow).not.toBeNull();

    const connectBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="forge-connect-host-gitlab-gitlab.example.com"]',
    );
    connectBtn?.click();
    await flushMicrotasks();

    const tokenInput = host.querySelector<HTMLInputElement>(
      '[data-testid="forge-login-token-input"]',
    );
    expect(tokenInput).not.toBeNull();
    tokenInput!.value = "glpat-test-token";
    tokenInput!.dispatchEvent(new Event("input", { bubbles: true }));
    await flushMicrotasks();

    const submitBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="forge-login-submit-btn"]',
    );
    submitBtn?.click();
    await flushMicrotasks();

    expect(onLoginHost).toHaveBeenCalledWith("node-local", {
      provider: "gitlab",
      host: "gitlab.example.com",
      token: "glpat-test-token",
      gitProtocol: "ssh",
    });

    const updatedHostRow = host.querySelector<HTMLElement>(
      '[data-testid="forge-host-gitlab-gitlab.example.com"]',
    );
    expect(updatedHostRow?.textContent).toContain("@devuser");
  });
});
