import { describe, expect, it, vi } from "vitest";
import type { NodeInfo, ProjectCloneJob, Schemas } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import {
  CLONE_STALL_WARNING_MS,
  ProjectClonesStore,
  type CloneAttachIntent,
} from "../projectClones.svelte.js";

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "node-1",
    name: "dev-box",
    role: "node",
    state: "online",
    supportsProjectDiscovery: true,
    supportsProjectCloneJobs: true,
    capabilities: [],
    ...overrides,
  };
}

function makeJob(overrides: Partial<ProjectCloneJob> = {}): ProjectCloneJob {
  return {
    id: "job-1",
    url: "git@github.com:stablyai/orca.git",
    destination: "/srv/workspace/repos/orca",
    folderName: "orca",
    state: "running",
    progress: {
      phase: "receiving",
      percent: 42,
      objectsDone: 420,
      objectsTotal: 1000,
      bytesReceived: "18.40 MiB",
      transferRate: "2.15 MiB/s",
    },
    startedAt: "2026-12-18T12:00:00.000Z",
    updatedAt: "2026-12-18T12:00:10.000Z",
    lastActivityAt: "2026-12-18T12:00:10.000Z",
    ...overrides,
  };
}

function makeStubApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  return {
    ...overrides,
  } as unknown as ZavodApi;
}

describe("ProjectClonesStore", () => {
  it("hydrates live WS frames, tracks skew-free elapsed/stall timings, and resets stall on new activity", () => {
    // Simulate browser clock 60 seconds ahead of remote server clock.
    let nowMs = Date.parse("2026-12-18T12:01:10.000Z");
    const store = new ProjectClonesStore(makeStubApi(), {
      getNode: () => makeNode(),
      now: () => nowMs,
    });

    const job = makeJob();
    store.handleFrame({
      type: "node.project_clones",
      nodeId: "node-1",
      jobs: [job],
    });

    expect(store.getJobs("node-1")).toHaveLength(1);
    expect(store.getPrimaryTriggerJob("node-1")?.id).toBe("job-1");
    // Server elapsed is 10s (updatedAt - startedAt); must NOT jump to 70s from clock skew!
    expect(store.getElapsedMs(job, nowMs)).toBe(10_000);
    expect(store.isStalled(job, nowMs)).toBe(false);

    // Advance browser clock by 16s with no new server activity -> stalled warning triggers.
    nowMs += CLONE_STALL_WARNING_MS + 1000;
    expect(store.getElapsedMs(job, nowMs)).toBe(26_000);
    expect(store.isStalled(job, nowMs)).toBe(true);

    // New server activity advances lastActivityAt -> stall clears immediately.
    const nextJob = makeJob({
      progress: {
        phase: "receiving",
        percent: 55,
        bytesReceived: "24.10 MiB",
        transferRate: "1.90 MiB/s",
      },
      updatedAt: "2026-12-18T12:00:26.000Z",
      lastActivityAt: "2026-12-18T12:00:26.000Z",
    });
    store.handleFrame({
      type: "node.project_clones",
      nodeId: "node-1",
      jobs: [nextJob],
    });
    expect(store.isStalled(nextJob, nowMs)).toBe(false);
    expect(store.getSilentMs(nextJob, nowMs)).toBe(0);

    store.destroy();
  });

  it("auto-attaches on completion only when started with matching intent, and never double-promotes", async () => {
    const clonedProjects: Array<{ nodeId: string; path: string }> = [];
    const attachedCalls: Array<{ intent: CloneAttachIntent; path: string }> = [];
    const startMock = vi.fn(async () => ({ job: makeJob({ id: "job-started" }) }));

    const store = new ProjectClonesStore(
      makeStubApi({
        startProjectClone: startMock,
        cancelProjectClone: vi.fn(),
      }),
      {
        getNode: () => makeNode(),
        onProjectCloned: (nodeId, project) => {
          clonedProjects.push({ nodeId, path: project.path });
        },
        onAutoAttach: (intent, project) => {
          attachedCalls.push({ intent, path: project.path });
          return true;
        },
      },
    );

    const intent: CloneAttachIntent = {
      mode: "session",
      nodeId: "node-1",
      sessionId: "sess-1",
    };
    await store.startClone(
      "node-1",
      { url: "git@github.com:stablyai/orca.git", targetDir: "/srv/workspace/repos" },
      intent,
    );

    const completedJob = makeJob({
      id: "job-started",
      state: "completed",
      progress: { phase: "finalizing", percent: 100 },
      project: {
        path: "/srv/workspace/repos/orca",
        name: "orca",
        kind: "repo",
        exists: true,
      },
      finishedAt: "2026-12-18T12:00:30.000Z",
    });
    // Also include a completed job from another device (no local attach intent).
    const foreignCompleted = makeJob({
      id: "job-other-device",
      destination: "/srv/workspace/repos/other",
      folderName: "other",
      state: "completed",
      project: {
        path: "/srv/workspace/repos/other",
        name: "other",
        kind: "repo",
        exists: true,
      },
      finishedAt: "2026-12-18T12:00:31.000Z",
    });

    store.handleFrame({
      type: "node.project_clones",
      nodeId: "node-1",
      jobs: [completedJob, foreignCompleted],
    });
    // Replaying the same frame (e.g. WS reconnect) must not duplicate promote or auto-attach.
    store.handleFrame({
      type: "node.project_clones",
      nodeId: "node-1",
      jobs: [completedJob, foreignCompleted],
    });
    await Promise.resolve();

    expect(clonedProjects).toEqual([
      { nodeId: "node-1", path: "/srv/workspace/repos/orca" },
      { nodeId: "node-1", path: "/srv/workspace/repos/other" },
    ]);
    expect(attachedCalls).toEqual([
      { intent, path: "/srv/workspace/repos/orca" },
    ]);

    store.destroy();
  });

  it("handles fast WS completion arriving before HTTP 202 startProjectClone resolves without clobbering state or dropping auto-attach", async () => {
    const attachedCalls: Array<{ intent: CloneAttachIntent; path: string }> = [];
    let resolveStart!: (res: { job: ProjectCloneJob }) => void;
    const startMock = vi.fn(
      () =>
        new Promise<{ job: ProjectCloneJob }>((resolve) => {
          resolveStart = resolve;
        }),
    );

    const store = new ProjectClonesStore(
      makeStubApi({
        startProjectClone: startMock,
        cancelProjectClone: vi.fn(),
      }),
      {
        getNode: () => makeNode(),
        onAutoAttach: (intent, project) => {
          attachedCalls.push({ intent, path: project.path });
          return true;
        },
      },
    );

    const intent: CloneAttachIntent = { mode: "draft", nodeId: "node-1" };
    const startPromise = store.startClone(
      "node-1",
      { url: "https://github.com/org/fast.git", targetDir: "/repos" },
      intent,
    );

    // WS delivers completed frame BEFORE HTTP 202 resolves!
    const completedFast = makeJob({
      id: "fast-job",
      destination: "/repos/fast",
      folderName: "fast",
      state: "completed",
      progress: { phase: "finalizing", percent: 100 },
      project: { path: "/repos/fast", name: "fast", kind: "repo", exists: true },
      updatedAt: "2026-12-18T12:00:02.000Z",
      finishedAt: "2026-12-18T12:00:02.000Z",
    });
    store.handleFrame({
      type: "node.project_clones",
      nodeId: "node-1",
      jobs: [completedFast],
    });

    // Now stale HTTP 202 resolves with initial running state.
    resolveStart({
      job: makeJob({
        id: "fast-job",
        destination: "/repos/fast",
        folderName: "fast",
        state: "running",
        progress: { phase: "connecting" },
        startedAt: "2026-12-18T12:00:00.000Z",
        updatedAt: "2026-12-18T12:00:00.000Z",
      }),
    });
    const returned = await startPromise;
    await Promise.resolve();

    expect(returned.state).toBe("completed");
    expect(store.getJobs("node-1")[0]?.state).toBe("completed");
    expect(attachedCalls).toEqual([{ intent, path: "/repos/fast" }]);

    store.destroy();
  });

  it("ignores stale refreshNode GET responses racing against startClone and cancelOrDismiss", async () => {
    let resolveList1!: (res: { jobs: ProjectCloneJob[] }) => void;
    let resolveList2!: (res: { jobs: ProjectCloneJob[] }) => void;
    let resolveList3!: (res: { jobs: ProjectCloneJob[] }) => void;
    let resolveList4!: (res: { jobs: ProjectCloneJob[] }) => void;
    const listMock = vi
      .fn<() => Promise<{ jobs: ProjectCloneJob[] }>>()
      .mockImplementationOnce(() => new Promise((r) => { resolveList1 = r; }))
      .mockImplementationOnce(() => new Promise((r) => { resolveList2 = r; }))
      .mockImplementationOnce(() => new Promise((r) => { resolveList3 = r; }))
      .mockImplementationOnce(() => new Promise((r) => { resolveList4 = r; }));
    const running = makeJob({ id: "race-job" });
    const startMock = vi.fn(async () => ({ job: running }));
    const cancelMock = vi.fn(async () => ({
      job: { ...running, state: "cancelled" as const },
    }));

    const store = new ProjectClonesStore(
      makeStubApi({
        listProjectClones: listMock,
        startProjectClone: startMock,
        cancelProjectClone: cancelMock,
      }),
      { getNode: () => makeNode() },
    );

    // 1. Stale GET [] must not wipe a newly started job.
    const refresh1 = store.refreshNode("node-1");
    await store.startClone("node-1", { url: running.url }, { mode: "draft", nodeId: "node-1" });
    resolveList1({ jobs: [] });
    await refresh1;
    expect(store.getJobs("node-1")).toHaveLength(1);

    // 2. Stale GET [running] must not resurrect a cancelled job.
    const refresh2 = store.refreshNode("node-1");
    await store.cancelOrDismiss("node-1", "race-job");
    resolveList2({ jobs: [running] });
    await refresh2;
    expect(store.getJobs("node-1")).toHaveLength(0);

    // 3. Overlapping refreshNode GETs: older GET resolving last must not overwrite newer GET.
    const refreshOld = store.refreshNode("node-1");
    const refreshNew = store.refreshNode("node-1");
    resolveList4({ jobs: [running] });
    await refreshNew;
    expect(store.getJobs("node-1")).toHaveLength(1);
    resolveList3({ jobs: [] });
    await refreshOld;
    expect(store.getJobs("node-1")).toHaveLength(1);

    store.destroy();
  });

  it("falls back cleanly to sync cloneProject on legacy nodes, redacts credentials, preserves Russian 403/503 errors, and supports cancellation", async () => {
    let capturedSignal: AbortSignal | undefined;
    let resolveSync!: (res: Schemas["CloneProjectResponse"]) => void;
    const syncClone = vi
      .fn<
        (
          nodeId: string,
          req: Schemas["CloneProjectRequest"],
          opts?: { signal?: AbortSignal },
        ) => Promise<Schemas["CloneProjectResponse"]>
      >()
      .mockImplementationOnce((_nodeId, _req, opts) => {
        capturedSignal = opts?.signal;
        return new Promise<Schemas["CloneProjectResponse"]>((resolve) => {
          resolveSync = resolve;
        });
      })
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "forbidden: secret storage"));

    const store = new ProjectClonesStore(
      makeStubApi({ cloneProject: syncClone }),
      {
        getNode: () => makeNode({ supportsProjectCloneJobs: false }),
      },
    );

    const started = await store.startClone("node-1", {
      url: "https://user:super-secret@github.com/stablyai/orca.git",
      targetDir: "/srv/workspace/repos",
    });
    expect(started.id.startsWith("legacy:")).toBe(true);
    expect(started.url).not.toContain("super-secret");
    expect(store.getRunningJobs("node-1")).toHaveLength(1);
    expect(capturedSignal?.aborted).toBe(false);

    // Cancelling aborts the legacy fetch and clears the synthetic card.
    const cancelled = await store.cancelOrDismiss("node-1", started.id);
    expect(cancelled?.state).toBe("cancelled");
    expect(capturedSignal?.aborted).toBe(true);
    expect(store.getJobs("node-1")).toHaveLength(0);

    // Late resolution after cancel is ignored cleanly.
    resolveSync({
      project: { path: "/srv/workspace/repos/orca", name: "orca", kind: "repo", exists: true },
    });
    await Promise.resolve();
    expect(store.getJobs("node-1")).toHaveLength(0);

    // 403 ApiError on legacy fallback preserves Russian localized message instead of raw English.
    await store.startClone("node-1", {
      url: "https://github.com/stablyai/private.git",
      targetDir: "/srv/workspace/repos",
    });
    await vi.waitFor(() => {
      const jobs = store.getJobs("node-1");
      expect(jobs[0]?.state).toBe("failed");
      expect(jobs[0]?.error).toContain("Нет доступа");
    });

    store.destroy();
  });
});
