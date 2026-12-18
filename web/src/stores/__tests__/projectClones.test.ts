import { describe, expect, it, vi } from "vitest";
import type { NodeInfo, ProjectCloneJob, Schemas } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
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
    expect(store.wasAutoAttached("job-started")).toBe(true);
    expect(store.wasAutoAttached("job-other-device")).toBe(false);

    store.destroy();
  });

  it("falls back cleanly to sync cloneProject on legacy nodes and supports cancellation", async () => {
    let capturedSignal: AbortSignal | undefined;
    let resolveSync!: (res: Schemas["CloneProjectResponse"]) => void;
    const syncClone = vi.fn(
      (_nodeId: string, _req: Schemas["CloneProjectRequest"], opts?: { signal?: AbortSignal }) => {
        capturedSignal = opts?.signal;
        return new Promise<Schemas["CloneProjectResponse"]>((resolve) => {
          resolveSync = resolve;
        });
      },
    );

    const store = new ProjectClonesStore(
      makeStubApi({ cloneProject: syncClone }),
      {
        getNode: () => makeNode({ supportsProjectCloneJobs: false }),
      },
    );

    const started = await store.startClone("node-1", {
      url: "https://github.com/stablyai/orca.git",
      targetDir: "/srv/workspace/repos",
    });
    expect(started.id.startsWith("legacy:")).toBe(true);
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

    store.destroy();
  });
});
