// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo, ProjectCloneJob, Schemas } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import type { KnownProjectsEntry } from "../../lib/knownProjectsCatalog.svelte.js";
import {
  CLONE_STALL_WARNING_MS,
  ProjectClonesStore,
} from "../../stores/projectClones.svelte.js";
import ProjectCloneTriggerIndicator from "../feed/ProjectCloneTriggerIndicator.svelte";
import ProjectPickerPopover from "../feed/ProjectPickerPopover.svelte";

function makeCatalog(): KnownProjectsEntry {
  return {
    paths: ["/srv/workspace/repos/zavod-next"],
    recent: [
      {
        path: "/srv/workspace/repos/zavod-next",
        name: "zavod-next",
        kind: "repo",
        exists: true,
      },
    ],
    discovered: [],
    roots: [
      { path: "/home/vlad", label: "~" },
      { path: "/srv/workspace/repos", label: "/srv/workspace/repos" },
    ],
    homeDir: "/home/vlad",
    supportsFsBrowse: true,
    loaded: true,
    loading: false,
    error: null,
  };
}

function makeRunningJob(overrides: Partial<ProjectCloneJob> = {}): ProjectCloneJob {
  return {
    id: "clone-orca",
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
    updatedAt: "2026-12-18T12:00:16.000Z",
    lastActivityAt: "2026-12-18T12:00:16.000Z",
    ...overrides,
  };
}

describe("ProjectPickerPopover live clone progress & reopen transparency", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
  });

  it("shows live progress, survives popover close/reopen without killing clone, prevents duplicate submit, and preserves fields on Stop", async () => {
    let nowMs = Date.parse("2026-12-18T12:00:16.000Z");
    let nodeState: NodeInfo["state"] = "online";
    const job = makeRunningJob();
    const startMock = vi.fn(
      async (_nodeId: string, _req: Schemas["CloneProjectRequest"]) => ({ job }),
    );
    const listMock = vi.fn(async () => ({ jobs: [job] }));
    const cancelMock = vi.fn(async () => ({
      job: { ...job, state: "cancelled" as const },
    }));

    const projectClones = new ProjectClonesStore(
      {
        startProjectClone: startMock,
        listProjectClones: listMock,
        cancelProjectClone: cancelMock,
      } as unknown as ZavodApi,
      {
        getNode: () => ({
          nodeId: "dev-box",
          name: "dev-box",
          role: "node",
          state: nodeState,
          supportsProjectDiscovery: true,
          supportsProjectCloneJobs: true,
          capabilities: [],
        }),
        now: () => nowMs,
      },
    );

    const comp = mount(ProjectPickerPopover, {
      target,
      props: {
        open: false,
        mode: "session",
        nodeId: "dev-box",
        sessionId: "sess-1",
        nodeDisplayName: "dev-box",
        selectedPaths: ["/srv/workspace/repos/zavod-next"],
        catalog: makeCatalog(),
        projectClones,
        disabled: false,
        onLoadCatalog: () => {},
        onTogglePath: () => {},
      },
    });
    flushSync();

    const trigger = target.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!;
    trigger.click();
    flushSync();

    // Open clone form and submit.
    document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-toggle"]')!.click();
    flushSync();
    const urlInput = document.querySelector<HTMLInputElement>('[data-testid="projects-clone-url-input"]')!;
    urlInput.value = "git@github.com:stablyai/orca.git";
    urlInput.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    document
      .querySelector<HTMLFormElement>('[data-testid="projects-clone-form"]')!
      .dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    await Promise.resolve();
    flushSync();

    expect(startMock).toHaveBeenCalledTimes(1);

    // Returns to Projects list with live progress bar and transfer telemetry visible.
    const progressBar = document.querySelector<HTMLElement>('[data-testid="project-clone-progressbar"]');
    expect(progressBar).not.toBeNull();
    expect(progressBar?.getAttribute("aria-valuenow")).toBe("42");
    expect(document.querySelector('[data-testid="project-clone-phase"]')?.textContent).toContain(
      "Загрузка объектов",
    );
    expect(document.querySelector('[data-testid="project-clone-telemetry"]')?.textContent).toContain(
      "18.40 MiB · 2.15 MiB/s",
    );

    // Close popover: MUST NOT cancel the clone job!
    document.querySelector<HTMLButtonElement>('button[aria-label="Закрыть выбор проектов"]')!.click();
    flushSync();
    expect(cancelMock).not.toHaveBeenCalled();
    expect(projectClones.getRunningJobs("dev-box")).toHaveLength(1);

    // Reopen popover: active clone card is immediately visible at top of Projects!
    trigger.click();
    flushSync();
    expect(document.querySelector('[data-testid="project-clone-job-card"]')).not.toBeNull();

    // Simulate >15s silence -> amber stall warning appears cleanly.
    nowMs += CLONE_STALL_WARNING_MS + 3000;
    projectClones.nowMs = nowMs;
    flushSync();
    expect(document.querySelector('[data-testid="project-clone-stalled-notice"]')?.textContent).toContain(
      "Нет новых данных",
    );

    // Switching into Clone view targeting the same folder shows inline hint instead of 409.
    document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-toggle"]')!.click();
    flushSync();
    const urlInput2 = document.querySelector<HTMLInputElement>('[data-testid="projects-clone-url-input"]')!;
    urlInput2.value = "git@github.com:stablyai/orca.git";
    urlInput2.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    expect(document.querySelector('[data-testid="projects-clone-already-running-hint"]')).not.toBeNull();
    expect(
      document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-submit"]')?.disabled,
    ).toBe(true);

    // Return to list view, then click Stop: must cancel and switch back to Clone form with URL & target preserved!
    document.querySelector<HTMLButtonElement>('[data-testid="projects-clone-back"]')!.click();
    flushSync();
    document.querySelector<HTMLButtonElement>('[data-testid="project-clone-stop"]')!.click();
    await vi.waitFor(() => {
      flushSync();
      expect(cancelMock).toHaveBeenCalledWith("dev-box", "clone-orca");
      expect(
        document.querySelector<HTMLInputElement>('[data-testid="projects-clone-url-input"]')?.value,
      ).toBe("git@github.com:stablyai/orca.git");
    });
    expect(
      document.querySelector<HTMLInputElement>('[data-testid="projects-clone-target-input"]')?.value,
    ).toBe("/srv/workspace/repos");
    expect(
      document.querySelector('[data-testid="projects-clone-preview"]')?.textContent?.trim(),
    ).toContain("/srv/workspace/repos/orca");

    nodeState = "offline";
    void nodeState;
    projectClones.destroy();
    unmount(comp);
  });

  it("renders failed clone recovery actions and trigger beacon indicator states", () => {
    const failedJob = makeRunningJob({
      state: "failed",
      error: "git clone: SSH authentication failed (Permission denied / publickey)",
      finishedAt: "2026-12-18T12:00:20.000Z",
    });

    const runningPill = mount(ProjectCloneTriggerIndicator, {
      target,
      props: { job: makeRunningJob(), stalled: false, nodeOffline: false },
    });
    flushSync();
    expect(target.querySelector('[data-testid="project-clone-trigger-pill"]')?.textContent).toContain(
      "orca · 42%",
    );
    unmount(runningPill);

    const failedPill = mount(ProjectCloneTriggerIndicator, {
      target,
      props: { job: failedJob, stalled: false, nodeOffline: false },
    });
    flushSync();
    expect(target.querySelector('[data-testid="project-clone-trigger-pill"]')?.textContent).toContain(
      "Сбой клона",
    );
    expect(
      target.querySelector('[data-testid="project-clone-trigger-pill"]')?.getAttribute(
        "data-clone-trigger-state",
      ),
    ).toBe("failed");
    unmount(failedPill);
  });

  it("shows Привязать for a completed job in another session where it is not selected, and surfaces stop errors in list view", async () => {
    const running = makeRunningJob({ id: "stop-fail-job" });
    const completed = makeRunningJob({
      id: "done-job",
      destination: "/srv/workspace/repos/other",
      folderName: "other",
      state: "completed",
      progress: { phase: "finalizing", percent: 100 },
      project: { path: "/srv/workspace/repos/other", name: "other", kind: "repo", exists: true },
      finishedAt: "2026-12-18T12:00:25.000Z",
    });
    const cancelMock = vi.fn(async () => {
      throw new Error("network timeout");
    });

    const projectClones = new ProjectClonesStore(
      {
        listProjectClones: vi.fn(async () => ({ jobs: [running, completed] })),
        startProjectClone: vi.fn(),
        cancelProjectClone: cancelMock,
      } as unknown as ZavodApi,
      {
        getNode: () => ({
          nodeId: "dev-box",
          name: "dev-box",
          role: "node",
          state: "online",
          supportsProjectDiscovery: true,
          supportsProjectCloneJobs: true,
          capabilities: [],
        }),
      },
    );
    projectClones.handleFrame({
      type: "node.project_clones",
      nodeId: "dev-box",
      jobs: [running, completed],
    });

    const comp = mount(ProjectPickerPopover, {
      target,
      props: {
        open: false,
        mode: "session",
        nodeId: "dev-box",
        sessionId: "sess-2",
        nodeDisplayName: "dev-box",
        selectedPaths: ["/srv/workspace/repos/zavod-next"],
        catalog: makeCatalog(),
        projectClones,
        disabled: false,
        onLoadCatalog: () => {},
        onTogglePath: () => {},
      },
    });
    flushSync();

    const trigger = target.querySelector<HTMLButtonElement>('[data-testid="draft-projects"]')!;
    trigger.click();
    flushSync();

    // Completed job not in selectedPaths must offer explicit Привязать button.
    expect(document.querySelector('[data-testid="project-clone-attach"]')).not.toBeNull();

    // Stop failure triggered from Projects list view must render inline action error.
    document.querySelector<HTMLButtonElement>('[data-testid="project-clone-stop"]')!.click();
    await vi.waitFor(() => {
      flushSync();
      expect(
        document.querySelector('[data-testid="projects-clone-action-error"]')?.textContent,
      ).toContain("network timeout");
    });

    projectClones.destroy();
    unmount(comp);
  });
});
