import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  NodeInfo,
  NodeUpdateStatus,
  WSServerFrame,
} from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import {
  formatBuildLabel,
  formatDisabledReason,
  formatNodeUpdateSummary,
  formatProgressPercent,
  formatSidebarUpdateLabel,
  isDowngradeAvailable,
  isUpdateActionable,
  isUpdateAvailable,
  isUpdateBusy,
  safeReleaseUrl,
} from "../../lib/updates.js";
import { createAppStores } from "../app.svelte.js";
import { UpdatesStore } from "../updates.svelte.js";
import { createMockApi } from "../../components/__tests__/shellFixtures.js";

function makeStatus(
  overrides: Partial<NodeUpdateStatus> = {},
): NodeUpdateStatus {
  return {
    channel: "edge",
    state: "idle",
    canSelfUpdate: true,
    current: {
      version: "edge",
      commit: "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      os: "darwin",
      arch: "arm64",
    },
    activity: {
      runningSessions: 0,
      waitingInputSessions: 0,
      otherBlockingSessions: 0,
    },
    lastCheckedAt: "2026-12-14T14:00:00Z",
    nextCheckAt: "2026-12-14T14:30:00Z",
    ...overrides,
  };
}

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-local",
    name: "work-mac",
    role: "local",
    state: "online",
    supportsUpdates: true,
    capabilities: [],
    ...overrides,
  };
}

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

  emitFrame(frame: WSServerFrame): void {
    this.onmessage?.(new MessageEvent("message", { data: JSON.stringify(frame) }));
  }
}

describe("update formatting helpers", () => {
  it("classifies availability, busy states, build labels, progress, disabled reasons, and https links", () => {
    const idle = makeStatus({ state: "idle" });
    const avail = makeStatus({
      state: "available",
      available: {
        tag: "edge",
        version: "edge",
        commit: "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
        htmlUrl: "https://github.com/example/zavod/releases/tag/edge",
      },
    });
    const errorWithAvail = makeStatus({
      state: "error",
      lastError: "checksum mismatch",
      available: avail.available,
    });
    const downloading = makeStatus({
      state: "downloading",
      available: avail.available,
      progress: { phase: "download", bytesDownloaded: 420, bytesTotal: 1000 },
    });

    const downgrade = makeStatus({
      channel: "stable",
      state: "idle",
      available: {
        tag: "v1.0.0",
        version: "v1.0.0",
        commit: "3333333ccccccccccccccccccccccccccccccccc",
        isDowngrade: true,
      },
    });

    expect(isUpdateAvailable(idle)).toBe(false);
    expect(isUpdateAvailable(avail)).toBe(true);
    expect(isUpdateAvailable(errorWithAvail)).toBe(true);
    expect(isUpdateAvailable(downloading)).toBe(false);
    expect(isUpdateAvailable(downgrade)).toBe(false);
    expect(isDowngradeAvailable(downgrade)).toBe(true);
    expect(isDowngradeAvailable(avail)).toBe(false);
    expect(isDowngradeAvailable({ ...downgrade, state: "downloading" })).toBe(false);

    expect(isUpdateBusy(idle)).toBe(false);
    expect(isUpdateBusy(downloading)).toBe(true);
    expect(isUpdateBusy(makeStatus({ state: "verifying" }))).toBe(true);
    expect(isUpdateBusy(makeStatus({ state: "restarting" }))).toBe(true);

    expect(isUpdateActionable(avail, true)).toBe(true);
    expect(isUpdateActionable(avail, false)).toBe(false);
    expect(isUpdateActionable({ ...avail, canSelfUpdate: false }, true)).toBe(false);
    expect(isUpdateActionable(downgrade, true)).toBe(false);

    expect(formatBuildLabel(idle.current, "edge")).toBe("edge · 1111111");
    expect(formatBuildLabel(idle.current)).toBe("edge · 1111111");
    expect(
      formatBuildLabel({ version: "v1.2.3", commit: "abcdef1234567" }, "stable"),
    ).toBe("v1.2.3");
    expect(
      formatBuildLabel({ version: "v1.2.3", commit: "abcdef1234567" }),
    ).toBe("v1.2.3");
    expect(
      formatBuildLabel({ version: "dev", commit: "unknown" }, "dev"),
    ).toBe("dev");

    expect(formatProgressPercent(downloading.progress)).toBe(42);
    expect(formatProgressPercent({ phase: "download" })).toBeNull();

    expect(formatDisabledReason("dev_build", true)).toContain("dev-сборка");
    expect(formatDisabledReason("exec_dir_not_writable", true)).toContain("прав записи");
    expect(formatDisabledReason("exec_is_symlink", true)).toContain("симлинк");
    expect(formatDisabledReason("unsupported_platform", true)).toContain("Платформа");
    expect(formatDisabledReason("", false)).toBe("Узел не в сети");

    expect(safeReleaseUrl("https://github.com/org/repo/releases/tag/v1.0.0")).toBe(
      "https://github.com/org/repo/releases/tag/v1.0.0",
    );
    expect(safeReleaseUrl("http://github.com/org/repo")).toBeNull();
    expect(safeReleaseUrl("javascript:alert(1)")).toBeNull();

    expect(formatSidebarUpdateLabel(0, [])).toBe("Обновления");
    expect(formatSidebarUpdateLabel(1, [])).toBe("Доступно обновление");
    expect(formatSidebarUpdateLabel(2, [])).toBe("Обновления · 2");
    expect(formatSidebarUpdateLabel(1, ["downloading"])).toBe("Обновление…");
    expect(formatSidebarUpdateLabel(1, ["restarting"])).toBe("Перезапуск…");
  });
});

describe("UpdatesStore", () => {
  afterEach(() => {
    FakeWebSocket.instances = [];
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("routes WS node.update frames without touching shellCursor or sessionCursor and tracks available/busy node sets accurately", () => {
    const api = createMockApi();
    const app = createAppStores({
      api,
      wsOptions: { WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket },
      preferencesStorage: null,
      firstSendStorage: null,
      updatesOptions: { fetchHealth: vi.fn(), reload: vi.fn() },
    });

    try {
      app.shell.localNodeId = "node-local";
      app.shell.shellCursor["node-local"] = { nodeEpoch: "e-1", seq: 42 };
      app.session.sessionCursor = {
        "node-local": { "sess-1": { nodeEpoch: "e-1", seq: 17 } },
      };

      app.ws.connect();
      const ws = FakeWebSocket.instances[0]!;
      ws.emitOpen();

      // Idle status keeps available and busy sets empty
      ws.emitFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({ state: "idle" }),
      });
      expect(app.updates.availableNodeIds).toEqual([]);
      expect(app.updates.busyNodeIds).toEqual([]);
      expect(app.shell.shellCursor["node-local"]).toEqual({ nodeEpoch: "e-1", seq: 42 });
      expect(app.session.sessionCursor).toEqual({
        "node-local": { "sess-1": { nodeEpoch: "e-1", seq: 17 } },
      });
      expect(app.updates.getBootedLocalCommit()).toBe(
        "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      );

      // Downgrade-only candidate does not enter availableNodeIds
      ws.emitFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeStatus({
          channel: "stable",
          state: "idle",
          available: {
            tag: "v1.0.0",
            version: "v1.0.0",
            commit: "3333333ccccccccccccccccccccccccccccccccc",
            isDowngrade: true,
          },
        }),
      });
      expect(app.updates.availableNodeIds).toEqual([]);
      expect(app.updates.busyNodeIds).toEqual([]);

      // Normal available update adds node to availableNodeIds
      ws.emitFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeStatus({
          state: "available",
          available: {
            tag: "edge",
            version: "edge",
            commit: "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
          },
        }),
      });
      expect(app.updates.availableNodeIds).toEqual(["node-peer"]);

      // Busy downloading moves node from availableNodeIds to busyNodeIds
      ws.emitFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeStatus({
          state: "downloading",
          progress: { phase: "download", bytesDownloaded: 50, bytesTotal: 100 },
        }),
      });
      expect(app.updates.availableNodeIds).toEqual([]);
      expect(app.updates.busyNodeIds).toEqual(["node-peer"]);

      // Back to idle clears both sets
      ws.emitFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeStatus({ state: "idle" }),
      });
      expect(app.updates.availableNodeIds).toEqual([]);
      expect(app.updates.busyNodeIds).toEqual([]);
      expect(app.shell.shellCursor["node-local"]).toEqual({ nodeEpoch: "e-1", seq: 42 });
      expect(app.session.sessionCursor).toEqual({
        "node-local": { "sess-1": { nodeEpoch: "e-1", seq: 17 } },
      });
    } finally {
      app.destroy();
    }
  });

  it("fetches GET status only for unpopulated online supportsUpdates nodes and checks all online updatable nodes in parallel", async () => {
    const getNodeUpdate = vi.fn(async (nodeId: string) =>
      makeStatus({
        current: {
          version: "edge",
          commit: nodeId === "node-local" ? "aaaaaaa" : "bbbbbbb",
          os: "linux",
          arch: "amd64",
        },
      }),
    );
    const checkNodeUpdate = vi.fn(async (nodeId: string) =>
      makeStatus({
        state: "idle",
        lastCheckedAt: "2026-12-14T14:12:00Z",
        nextCheckAt: "2026-12-14T14:30:00Z",
        current: {
          version: "edge",
          commit: nodeId === "node-local" ? "aaaaaaa" : "bbbbbbb",
          os: "linux",
          arch: "amd64",
        },
      }),
    );
    const api = createMockApi({ getNodeUpdate, checkNodeUpdate });
    const store = new UpdatesStore(api, {
      getLocalNodeId: () => "node-local",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });

    const nodes: NodeInfo[] = [
      makeNode({ nodeId: "node-local", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-peer", role: "node", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-offline", role: "node", state: "offline", supportsUpdates: true }),
      makeNode({ nodeId: "node-legacy", role: "node", state: "online", supportsUpdates: undefined }),
    ];

    try {
      await store.ensureLoaded(nodes);
      expect(getNodeUpdate).toHaveBeenCalledTimes(2);
      expect(getNodeUpdate).toHaveBeenCalledWith("node-local");
      expect(getNodeUpdate).toHaveBeenCalledWith("node-peer");

      // Second ensureLoaded skips already-populated nodes
      await store.ensureLoaded(nodes);
      expect(getNodeUpdate).toHaveBeenCalledTimes(2);

      // refreshStatuses always re-fetches live status/activity for online updatable nodes
      await store.refreshStatuses(nodes);
      expect(getNodeUpdate).toHaveBeenCalledTimes(4);

      // checkAll checks only online supportsUpdates nodes
      await store.checkAll(nodes);
      expect(checkNodeUpdate).toHaveBeenCalledTimes(2);
      expect(checkNodeUpdate).toHaveBeenCalledWith("node-local");
      expect(checkNodeUpdate).toHaveBeenCalledWith("node-peer");
      expect(store.statusByNode["node-local"]?.nextCheckAt).toBe(
        "2026-12-14T14:30:00Z",
      );
    } finally {
      store.destroy();
    }
  });

  it("applies remote online updatable peers FIRST and local/Hub node LAST in applyAll", async () => {
    const callOrder: string[] = [];
    let resolvePeer1!: (s: NodeUpdateStatus) => void;
    let resolvePeer2!: (s: NodeUpdateStatus) => void;

    const applyNodeUpdate = vi.fn((nodeId: string) => {
      callOrder.push(`start:${nodeId}`);
      if (nodeId === "node-peer-1") {
        return new Promise<NodeUpdateStatus>((resolve) => {
          resolvePeer1 = (s) => {
            callOrder.push("end:node-peer-1");
            resolve(s);
          };
        });
      }
      if (nodeId === "node-peer-2") {
        return new Promise<NodeUpdateStatus>((resolve) => {
          resolvePeer2 = (s) => {
            callOrder.push("end:node-peer-2");
            resolve(s);
          };
        });
      }
      callOrder.push(`end:${nodeId}`);
      return Promise.resolve(makeStatus({ state: "downloading" }));
    });

    const api = createMockApi({ applyNodeUpdate });
    const store = new UpdatesStore(api, {
      getLocalNodeId: () => "node-hub",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });

    const availableRelease = {
      tag: "edge",
      version: "edge",
      commit: "9999999ccccccccccccccccccccccccccccccccc",
    };
    const nodes: NodeInfo[] = [
      makeNode({ nodeId: "node-hub", role: "local", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-peer-1", role: "node", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-peer-2", role: "node", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-dev", role: "node", state: "online", supportsUpdates: true }),
    ];

    store.handleFrame({
      type: "node.update",
      nodeId: "node-hub",
      status: makeStatus({ state: "available", available: availableRelease }),
    });
    store.handleFrame({
      type: "node.update",
      nodeId: "node-peer-1",
      status: makeStatus({ state: "available", available: availableRelease }),
    });
    store.handleFrame({
      type: "node.update",
      nodeId: "node-peer-2",
      status: makeStatus({ state: "available", available: availableRelease }),
    });
    store.handleFrame({
      type: "node.update",
      nodeId: "node-dev",
      status: makeStatus({
        channel: "dev",
        state: "available",
        canSelfUpdate: false,
        disabledReason: "dev_build",
        available: availableRelease,
      }),
    });

    try {
      const applyPromise = store.applyAll(nodes, "node-hub");

      // Remote peers started immediately; local Hub has NOT started yet
      expect(callOrder).toEqual(["start:node-peer-1", "start:node-peer-2"]);

      resolvePeer1(makeStatus({ state: "downloading" }));
      await Promise.resolve();
      expect(callOrder).not.toContain("start:node-hub");

      resolvePeer2(makeStatus({ state: "downloading" }));
      await applyPromise;

      expect(callOrder).toEqual([
        "start:node-peer-1",
        "start:node-peer-2",
        "end:node-peer-1",
        "end:node-peer-2",
        "start:node-hub",
        "end:node-hub",
      ]);
      expect(applyNodeUpdate).not.toHaveBeenCalledWith("node-dev");
    } finally {
      store.destroy();
    }
  });

  it("polls /api/health after local restarting and triggers reload once when a new commit comes online", async () => {
    vi.useFakeTimers();

    const oldCommit = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    const newCommit = "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
    const healthResponses: Array<() => Promise<Response>> = [
      () =>
        Promise.resolve(
          new Response(JSON.stringify({ ok: true, commit: oldCommit }), { status: 200 }),
        ),
      () => Promise.reject(new TypeError("Failed to fetch")),
      () =>
        Promise.resolve(
          new Response(JSON.stringify({ ok: true, commit: newCommit }), { status: 200 }),
        ),
    ];
    const fetchHealth = vi.fn(() => {
      const next = healthResponses.shift();
      return next ? next() : Promise.reject(new Error("no more responses"));
    });
    const reload = vi.fn();

    const store = new UpdatesStore(createMockApi(), {
      getLocalNodeId: () => "node-local",
      fetchHealth: fetchHealth as unknown as typeof fetch,
      reload,
      healthPollIntervalMs: 500,
      healthPollMaxAttempts: 5,
    });

    try {
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "available",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
          available: { tag: "edge", version: "edge", commit: newCommit },
        }),
      });
      expect(store.getBootedLocalCommit()).toBe(oldCommit);
      expect(reload).not.toHaveBeenCalled();

      // Local enters restarting -> starts bounded health poll watcher
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "restarting",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      });

      // Poll 1: old commit -> no reload
      await vi.advanceTimersByTimeAsync(500);
      expect(fetchHealth).toHaveBeenCalledTimes(1);
      expect(reload).not.toHaveBeenCalled();

      // Poll 2: connection refused while restarting -> no reload
      await vi.advanceTimersByTimeAsync(500);
      expect(fetchHealth).toHaveBeenCalledTimes(2);
      expect(reload).not.toHaveBeenCalled();

      // Poll 3: new commit -> reload triggered once and polling stops
      await vi.advanceTimersByTimeAsync(500);
      expect(fetchHealth).toHaveBeenCalledTimes(3);
      expect(reload).toHaveBeenCalledTimes(1);

      await vi.advanceTimersByTimeAsync(2000);
      expect(fetchHealth).toHaveBeenCalledTimes(3);
      expect(reload).toHaveBeenCalledTimes(1);
    } finally {
      store.destroy();
    }
  });

  it("reloads on post-reconnect node.update with a new local commit and does not start reload watcher on HTTP 409 client rejection", async () => {
    vi.useFakeTimers();

    const oldCommit = "aaaaaaa111111111111111111111111111111111";
    const newCommit = "bbbbbbb222222222222222222222222222222222";
    const fetchHealth = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true, commit: oldCommit }), { status: 200 }),
    );
    const reload = vi.fn();
    const applyNodeUpdate = vi
      .fn()
      .mockRejectedValue(new ApiError(409, "conflict", "Update already in progress"));

    const store = new UpdatesStore(createMockApi({ applyNodeUpdate }), {
      getLocalNodeId: () => "node-local",
      fetchHealth: fetchHealth as unknown as typeof fetch,
      reload,
      healthPollIntervalMs: 500,
    });

    try {
      await store.captureBootedCommitFromHealth();
      expect(store.getBootedLocalCommit()).toBe(oldCommit);

      // 409 rejection must record error and NOT start polling for reload
      await store.applyNode("node-local");
      expect(store.errorByNode["node-local"]).toContain("Update already in progress");
      await vi.advanceTimersByTimeAsync(1500);
      expect(fetchHealth).toHaveBeenCalledTimes(1);
      expect(reload).not.toHaveBeenCalled();

      // Post-reconnect node.update reporting a new commit triggers reload cleanly
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "idle",
          current: { version: "edge", commit: newCommit, os: "linux", arch: "amd64" },
        }),
      });
      expect(reload).toHaveBeenCalledTimes(1);
    } finally {
      store.destroy();
    }
  });

  it("defers /api/health polling until restarting and stops it if local apply fails with error", async () => {
    vi.useFakeTimers();

    const oldCommit = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    const fetchHealth = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true, commit: oldCommit }), { status: 200 }),
    );
    const reload = vi.fn();
    const applyNodeUpdate = vi.fn().mockResolvedValue(
      makeStatus({
        state: "downloading",
        current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
      }),
    );

    const store = new UpdatesStore(createMockApi({ applyNodeUpdate }), {
      getLocalNodeId: () => "node-local",
      fetchHealth: fetchHealth as unknown as typeof fetch,
      reload,
      healthPollIntervalMs: 500,
    });

    try {
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "available",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
          available: { tag: "edge", version: "edge", commit: "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" },
        }),
      });

      // applyNode returns downloading -> must NOT start /api/health polling yet
      await store.applyNode("node-local");
      expect(store.reloadingLocal).toBe(false);
      await vi.advanceTimersByTimeAsync(1500);
      expect(fetchHealth).not.toHaveBeenCalled();

      // Transition to restarting starts the health watcher
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "restarting",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      });
      expect(store.reloadingLocal).toBe(true);
      await vi.advanceTimersByTimeAsync(500);
      expect(fetchHealth).toHaveBeenCalledTimes(1);

      // Failure back to error immediately cancels health polling and clears reloadingLocal
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "error",
          lastError: "checksum mismatch",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      });
      expect(store.reloadingLocal).toBe(false);
      await vi.advanceTimersByTimeAsync(2000);
      expect(fetchHealth).toHaveBeenCalledTimes(1);
      expect(reload).not.toHaveBeenCalled();
    } finally {
      store.destroy();
    }
  });

  it("discards stale GET /update responses that race with POST /check, POST /apply, or live WS node.update frames", async () => {
    vi.useFakeTimers();

    const oldCommit = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    const newCommit = "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
    let resolveGet1!: (status: NodeUpdateStatus) => void;
    let resolveGet2!: (status: NodeUpdateStatus) => void;
    let resolveCheck!: (status: NodeUpdateStatus) => void;
    let getCalls = 0;

    const getNodeUpdate = vi.fn(() => {
      getCalls += 1;
      if (getCalls === 1) {
        return new Promise<NodeUpdateStatus>((res) => {
          resolveGet1 = res;
        });
      }
      return new Promise<NodeUpdateStatus>((res) => {
        resolveGet2 = res;
      });
    });
    const checkNodeUpdate = vi.fn(
      () =>
        new Promise<NodeUpdateStatus>((res) => {
          resolveCheck = res;
        }),
    );
    const applyNodeUpdate = vi.fn().mockResolvedValue(
      makeStatus({
        state: "restarting",
        current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
      }),
    );
    const fetchHealth = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true, commit: oldCommit }), { status: 200 }),
    );

    const store = new UpdatesStore(
      createMockApi({ getNodeUpdate, checkNodeUpdate, applyNodeUpdate }),
      {
        getLocalNodeId: () => "node-local",
        fetchHealth: fetchHealth as unknown as typeof fetch,
        reload: vi.fn(),
        healthPollIntervalMs: 500,
      },
    );

    const nodes = [
      makeNode({ nodeId: "node-local", state: "online", supportsUpdates: true }),
    ];

    try {
      // 1) refreshStatuses skips nodes that are already running checkNode (⌘K flow)
      const checkPromise = store.checkNode("node-local");
      await store.refreshStatuses(nodes);
      expect(getNodeUpdate).not.toHaveBeenCalled();

      resolveCheck(
        makeStatus({
          state: "available",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
          available: { tag: "edge", version: "edge", commit: newCommit },
        }),
      );
      await checkPromise;
      expect(store.statusByNode["node-local"]?.state).toBe("available");

      // 2) Stale GET started before WS error push must NOT overwrite error or clear errorByNode
      const get1Promise = store.refreshStatuses(nodes);
      expect(getNodeUpdate).toHaveBeenCalledTimes(1);

      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "error",
          lastError: "rate limited",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      });
      resolveGet1(makeStatus({ state: "checking" }));
      await get1Promise;
      expect(store.statusByNode["node-local"]?.state).toBe("error");
      expect(store.statusByNode["node-local"]?.lastError).toBe("rate limited");

      // 3) Stale GET started before applyNode -> restarting must NOT overwrite restarting or cancel health poller
      const get2Promise = store.refreshStatuses(nodes);
      expect(getNodeUpdate).toHaveBeenCalledTimes(2);

      await store.applyNode("node-local");
      expect(store.statusByNode["node-local"]?.state).toBe("restarting");
      expect(store.reloadingLocal).toBe(true);

      resolveGet2(
        makeStatus({
          state: "available",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
          available: { tag: "edge", version: "edge", commit: newCommit },
        }),
      );
      await get2Promise;

      expect(store.statusByNode["node-local"]?.state).toBe("restarting");
      expect(store.reloadingLocal).toBe(true);
      await vi.advanceTimersByTimeAsync(500);
      expect(fetchHealth).toHaveBeenCalledTimes(1);
    } finally {
      store.destroy();
    }
  });

  it("does not let HTTP POST /apply or /check responses overwrite newer WS error/restarting states and skips busy nodes in checkAll", async () => {
    vi.useFakeTimers();

    const oldCommit = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    let resolveApply1!: (s: NodeUpdateStatus) => void;
    let resolveApply2!: (s: NodeUpdateStatus) => void;
    let resolveCheck!: (s: NodeUpdateStatus) => void;
    let applyCalls = 0;

    const applyNodeUpdate = vi.fn(() => {
      applyCalls += 1;
      return new Promise<NodeUpdateStatus>((res) => {
        if (applyCalls === 1) resolveApply1 = res;
        else resolveApply2 = res;
      });
    });
    const checkNodeUpdate = vi.fn(
      () =>
        new Promise<NodeUpdateStatus>((res) => {
          resolveCheck = res;
        }),
    );
    const fetchHealth = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true, commit: oldCommit }), { status: 200 }),
    );

    const store = new UpdatesStore(
      createMockApi({ applyNodeUpdate, checkNodeUpdate }),
      {
        getLocalNodeId: () => "node-local",
        fetchHealth: fetchHealth as unknown as typeof fetch,
        reload: vi.fn(),
        healthPollIntervalMs: 500,
      },
    );

    const nodes = [
      makeNode({ nodeId: "node-local", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-peer", role: "node", state: "online", supportsUpdates: true }),
    ];

    try {
      // 1) Fast WS terminal error arrives before POST /apply HTTP 200 {state: "downloading"}
      const apply1 = store.applyNode("node-peer");
      store.handleFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeStatus({
          state: "error",
          lastError: "another update is already in progress",
        }),
      });
      resolveApply1(makeStatus({ state: "downloading" }));
      await apply1;
      expect(store.statusByNode["node-peer"]?.state).toBe("error");
      expect(store.statusByNode["node-peer"]?.lastError).toBe(
        "another update is already in progress",
      );

      // 2) Fast WS restarting arrives before POST /apply HTTP 200 {state: "downloading"}
      const apply2 = store.applyNode("node-local");
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "restarting",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      });
      resolveApply2(
        makeStatus({
          state: "downloading",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      );
      await apply2;
      expect(store.statusByNode["node-local"]?.state).toBe("restarting");
      expect(store.reloadingLocal).toBe(true);

      // 3) checkAll skips busy (restarting) local node and only checks idle/error peer
      const checkAllPromise = store.checkAll(nodes);
      expect(checkNodeUpdate).toHaveBeenCalledTimes(1);
      expect(checkNodeUpdate).toHaveBeenCalledWith("node-peer");
      resolveCheck(makeStatus({ state: "idle" }));
      await checkAllPromise;

      // 4) Direct checkNode racing with WS restarting does not regress restarting or stop reload watcher
      let resolveDirectCheck!: (s: NodeUpdateStatus) => void;
      checkNodeUpdate.mockImplementationOnce(
        () =>
          new Promise<NodeUpdateStatus>((res) => {
            resolveDirectCheck = res;
          }),
      );
      const directCheck = store.checkNode("node-local");
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          state: "restarting",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      });
      resolveDirectCheck(
        makeStatus({
          state: "available",
          current: { version: "edge", commit: oldCommit, os: "darwin", arch: "arm64" },
        }),
      );
      await directCheck;
      expect(store.statusByNode["node-local"]?.state).toBe("restarting");
      expect(store.reloadingLocal).toBe(true);
      await vi.advanceTimersByTimeAsync(500);
      expect(fetchHealth).toHaveBeenCalledTimes(1);
    } finally {
      store.destroy();
    }
  });

  it("switches release channel via setChannel, excludes downgrades from applyAll, and forwards allowDowngrade on explicit applyNode", async () => {
    const setNodeUpdateChannel = vi.fn(async (_nodeId: string, channel: "edge" | "stable") =>
      makeStatus({
        channel,
        state: "idle",
        noStableReleases: channel === "stable",
      }),
    );
    const applyNodeUpdate = vi.fn(async () => makeStatus({ state: "downloading" }));
    const store = new UpdatesStore(
      createMockApi({ setNodeUpdateChannel, applyNodeUpdate }),
      {
        getLocalNodeId: () => "node-local",
        fetchHealth: vi.fn(),
        reload: vi.fn(),
      },
    );

    const nodes = [
      makeNode({ nodeId: "node-local", state: "online", supportsUpdates: true }),
      makeNode({ nodeId: "node-peer", role: "node", state: "online", supportsUpdates: true }),
    ];

    try {
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({ channel: "edge", state: "idle" }),
      });

      // Same-channel call is a no-op
      await store.setChannel("node-local", "edge");
      expect(setNodeUpdateChannel).not.toHaveBeenCalled();

      // Switch to stable
      const switched = await store.setChannel("node-local", "stable");
      expect(setNodeUpdateChannel).toHaveBeenCalledWith("node-local", "stable");
      expect(switched?.channel).toBe("stable");
      expect(store.statusByNode["node-local"]?.noStableReleases).toBe(true);

      // Error recorded on failure
      setNodeUpdateChannel.mockRejectedValueOnce(new Error("dev builds cannot switch"));
      const failed = await store.setChannel("node-local", "edge");
      expect(failed).toBeNull();
      expect(store.errorByNode["node-local"]).toBe("dev builds cannot switch");

      // Downgrade-only peer is excluded from availableNodeIds and applyAll
      store.handleFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeStatus({
          channel: "stable",
          state: "idle",
          available: {
            tag: "v1.0.0",
            version: "v1.0.0",
            commit: "3333333ccccccccccccccccccccccccccccccccc",
            isDowngrade: true,
          },
        }),
      });
      store.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeStatus({
          channel: "edge",
          state: "available",
          available: {
            tag: "edge",
            version: "edge",
            commit: "9999999ccccccccccccccccccccccccccccccccc",
          },
        }),
      });
      expect(store.availableNodeIds).toEqual(["node-local"]);

      await store.applyAll(nodes, "node-local");
      expect(applyNodeUpdate).toHaveBeenCalledTimes(1);
      expect(applyNodeUpdate).toHaveBeenCalledWith("node-local", undefined);

      // Explicit rollback forwards allowDowngrade: true
      await store.applyNode("node-peer", { allowDowngrade: true });
      expect(applyNodeUpdate).toHaveBeenCalledWith("node-peer", {
        allowDowngrade: true,
      });
    } finally {
      store.destroy();
    }
  });

  it("formatNodeUpdateSummary handles checking, noStableReleases, and downgrade states accurately", () => {
    expect(formatNodeUpdateSummary(undefined, true, true)).toBe(
      "Проверка обновлений…",
    );
    expect(formatNodeUpdateSummary(undefined, true, false)).toBe("Нет данных");
    expect(formatNodeUpdateSummary(undefined, false, true)).toBe("Не в сети");
    expect(
      formatNodeUpdateSummary(
        makeStatus({ channel: "stable", state: "idle", noStableReleases: true }),
        true,
        false,
      ),
    ).toBe("Стабильных релизов пока нет");
    expect(
      formatNodeUpdateSummary(
        makeStatus({
          channel: "stable",
          state: "idle",
          available: {
            tag: "v1.0.0",
            version: "v1.0.0",
            commit: "3333333",
            isDowngrade: true,
          },
        }),
        true,
        false,
      ),
    ).toBe("Ожидание нового стабильного релиза");
  });
});
