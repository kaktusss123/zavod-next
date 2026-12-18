import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type {
  NodeInfo,
  NodeProjectClonesFrame,
  ProjectCloneJob,
  Schemas,
} from "../gen/client.js";
import { ApiError, type ZavodApi } from "../lib/api.js";
import {
  deriveCloneFolderName,
  formatCloneProjectError,
  redactCloneUrlCredentials,
  toIsoTimestamp,
} from "../lib/cloneUrl.js";

export const CLONE_STALL_WARNING_MS = 15_000;

export type CloneAttachIntent =
  | { readonly mode: "draft"; readonly nodeId: string }
  | { readonly mode: "session"; readonly nodeId: string; readonly sessionId: string };

export interface ProjectClonesStoreOptions {
  readonly getNode: (nodeId: string) => NodeInfo | undefined;
  readonly onProjectCloned?: (
    nodeId: string,
    project: Schemas["ProjectCatalogEntry"],
  ) => void;
  readonly onAutoAttach?: (
    intent: CloneAttachIntent,
    project: Schemas["ProjectCatalogEntry"],
  ) => boolean | Promise<boolean>;
  readonly now?: () => number;
}

interface JobObservation {
  readonly lastActivityKey: string;
  readonly lastActivityObservedAt: number;
  readonly updatedKey: string;
  readonly updatedObservedAt: number;
  readonly baseElapsedMs: number;
}

const EMPTY_JOBS: readonly ProjectCloneJob[] = Object.freeze([]);

function parseTimestampMs(raw: string | undefined): number | null {
  if (!raw) return null;
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? parsed : null;
}

function buildFallbackDestination(
  request: Schemas["CloneProjectRequest"],
  folderName: string,
): string {
  const base = request.targetDir?.trim().replace(/\/+$/, "");
  if (!base) return folderName;
  return base === "/" ? `/${folderName}` : `${base}/${folderName}`;
}

/**
 * Owns live per-node git clone jobs hydrated via `node.project_clones` WebSocket frames
 * (with transparent sync fallback for legacy nodes). Survives popover dismissal, tracks
 * skew-free elapsed/stall timings, and applies scoped auto-attach intents on completion.
 */
export class ProjectClonesStore {
  private readonly jobsByNode = new SvelteMap<string, readonly ProjectCloneJob[]>();
  private readonly legacyJobsByNode = new SvelteMap<string, readonly ProjectCloneJob[]>();
  private readonly cancellingIds = new SvelteSet<string>();
  private nodeSeq: Record<string, number> = Object.create(null);
  private observations: Record<string, JobObservation> = Object.create(null);
  private attachIntents: Record<string, CloneAttachIntent> = Object.create(null);
  private promotedJobIds: Record<string, true> = Object.create(null);
  private legacyControllers: Record<string, AbortController> = Object.create(null);
  private readonly api: ZavodApi;
  private readonly options: ProjectClonesStoreOptions;
  private readonly nowFn: () => number;

  nowMs = $state(Date.now());
  private ticker: ReturnType<typeof setInterval> | null = null;
  private destroyed = false;
  private legacySeq = 0;

  constructor(api: ZavodApi, options: ProjectClonesStoreOptions) {
    this.api = api;
    this.options = options;
    this.nowFn = options.now ?? (() => Date.now());
    this.nowMs = this.nowFn();
  }

  getJobs(nodeId: string | null): readonly ProjectCloneJob[] {
    if (!nodeId) return EMPTY_JOBS;
    const serverJobs = this.jobsByNode.get(nodeId) ?? EMPTY_JOBS;
    const legacyJobs = this.legacyJobsByNode.get(nodeId) ?? EMPTY_JOBS;
    if (legacyJobs.length === 0) return serverJobs;
    if (serverJobs.length === 0) return legacyJobs;
    return [...legacyJobs, ...serverJobs];
  }

  getRunningJobs(nodeId: string | null): readonly ProjectCloneJob[] {
    return this.getJobs(nodeId).filter((job) => job.state === "running");
  }

  getPrimaryTriggerJob(nodeId: string | null): ProjectCloneJob | null {
    const jobs = this.getJobs(nodeId);
    if (jobs.length === 0) return null;
    const running = jobs.find((job) => job.state === "running");
    if (running) return running;
    const failed = jobs.find((job) => job.state === "failed");
    if (failed) return failed;
    return null;
  }

  isCancelling(jobId: string): boolean {
    return this.cancellingIds.has(jobId);
  }

  isNodeOffline(nodeId: string | null): boolean {
    if (!nodeId) return false;
    const node = this.options.getNode(nodeId);
    return Boolean(node && node.state !== "online");
  }

  supportsAsyncJobs(nodeId: string | null): boolean {
    if (!nodeId || !this.api.startProjectClone || !this.api.cancelProjectClone) {
      return false;
    }
    const node = this.options.getNode(nodeId);
    return node?.supportsProjectCloneJobs === true;
  }

  getElapsedMs(job: ProjectCloneJob, nowMs = this.nowMs): number {
    const startedMs = parseTimestampMs(job.startedAt);
    if (job.state !== "running") {
      const endMs = parseTimestampMs(job.finishedAt) ?? parseTimestampMs(job.updatedAt);
      if (startedMs !== null && endMs !== null) {
        return Math.max(0, endMs - startedMs);
      }
      return 0;
    }
    const obs = this.observations[job.id];
    if (obs) {
      return Math.max(0, obs.baseElapsedMs + Math.max(0, nowMs - obs.updatedObservedAt));
    }
    if (startedMs !== null) {
      return Math.max(0, nowMs - startedMs);
    }
    return 0;
  }

  getSilentMs(job: ProjectCloneJob, nowMs = this.nowMs): number {
    if (job.state !== "running") return 0;
    const obs = this.observations[job.id];
    if (!obs) return 0;
    return Math.max(0, nowMs - obs.lastActivityObservedAt);
  }

  isStalled(job: ProjectCloneJob, nowMs = this.nowMs): boolean {
    return job.state === "running" && this.getSilentMs(job, nowMs) >= CLONE_STALL_WARNING_MS;
  }

  handleFrame(frame: NodeProjectClonesFrame): void {
    if (this.destroyed || frame.type !== "node.project_clones") return;
    this.bumpNodeSeq(frame.nodeId);
    this.applyNodeJobs(frame.nodeId, frame.jobs ?? []);
  }

  async refreshNode(nodeId: string | null): Promise<void> {
    if (this.destroyed || !nodeId || !this.api.listProjectClones) return;
    if (!this.supportsAsyncJobs(nodeId)) return;
    const startSeq = this.bumpNodeSeq(nodeId);
    try {
      const res = await this.api.listProjectClones(nodeId);
      if (this.destroyed || (this.nodeSeq[nodeId] ?? 0) !== startSeq) return;
      this.applyNodeJobs(nodeId, res.jobs ?? []);
    } catch {
      // Best-effort hydration; WS frames remain authoritative.
    }
  }

  async startClone(
    nodeId: string,
    request: Schemas["CloneProjectRequest"],
    intent?: CloneAttachIntent,
  ): Promise<ProjectCloneJob> {
    if (this.supportsAsyncJobs(nodeId) && this.api.startProjectClone) {
      const res = await this.api.startProjectClone(nodeId, request);
      const job = res.job;
      if (intent) {
        this.attachIntents[job.id] = intent;
      }
      return this.upsertServerJob(nodeId, job);
    }
    return this.startLegacySyncClone(nodeId, request, intent);
  }

  async cancelOrDismiss(nodeId: string, jobId: string): Promise<ProjectCloneJob | null> {
    if (jobId.startsWith("legacy:")) {
      return this.cancelLegacyJob(nodeId, jobId);
    }
    if (!this.api.cancelProjectClone) return null;
    if (this.cancellingIds.has(jobId)) return null;
    this.cancellingIds.add(jobId);
    try {
      const res = await this.api.cancelProjectClone(nodeId, jobId);
      delete this.attachIntents[jobId];
      this.removeServerJob(nodeId, jobId);
      return res.job;
    } finally {
      this.cancellingIds.delete(jobId);
    }
  }

  destroy(): void {
    this.destroyed = true;
    this.stopTicker();
    for (const controller of Object.values(this.legacyControllers)) {
      controller.abort();
    }
    this.legacyControllers = Object.create(null);
    this.attachIntents = Object.create(null);
    this.observations = Object.create(null);
    this.promotedJobIds = Object.create(null);
    this.nodeSeq = Object.create(null);
    this.jobsByNode.clear();
    this.legacyJobsByNode.clear();
    this.cancellingIds.clear();
  }

  private bumpNodeSeq(nodeId: string): number {
    const next = (this.nodeSeq[nodeId] ?? 0) + 1;
    this.nodeSeq[nodeId] = next;
    return next;
  }

  private applyNodeJobs(nodeId: string, jobs: readonly ProjectCloneJob[]): void {
    const now = this.nowFn();
    const activeIds: Record<string, true> = Object.create(null);
    for (const job of jobs) {
      activeIds[job.id] = true;
      this.recordObservation(job, now);
    }
    const prev = this.jobsByNode.get(nodeId) ?? EMPTY_JOBS;
    for (const old of prev) {
      if (!activeIds[old.id]) {
        delete this.observations[old.id];
        delete this.attachIntents[old.id];
      }
    }
    this.jobsByNode.set(nodeId, [...jobs]);
    this.reconcileTicker();

    for (const job of jobs) {
      this.handleJobTransition(nodeId, job);
    }
  }

  private upsertServerJob(nodeId: string, job: ProjectCloneJob): ProjectCloneJob {
    this.bumpNodeSeq(nodeId);
    const current = this.jobsByNode.get(nodeId) ?? EMPTY_JOBS;
    const existing = current.find((item) => item.id === job.id);
    if (existing) {
      const existingTerminal = existing.state !== "running";
      const existingUpdated = parseTimestampMs(existing.updatedAt);
      const incomingUpdated = parseTimestampMs(job.updatedAt);
      const existingIsNewer =
        existingTerminal ||
        (job.state === "running" &&
          existingUpdated !== null &&
          incomingUpdated !== null &&
          existingUpdated >= incomingUpdated);
      if (existingIsNewer) {
        // A live WS frame already advanced or completed this job before HTTP 202 returned.
        // Keep the fresher server state and run transition checks for any newly registered intent.
        this.handleJobTransition(nodeId, existing);
        return existing;
      }
    }

    const now = this.nowFn();
    this.recordObservation(job, now);
    const filtered = current.filter(
      (item) =>
        item.id !== job.id &&
        !(item.destination === job.destination && item.state !== "running"),
    );
    this.jobsByNode.set(nodeId, [job, ...filtered]);
    this.reconcileTicker();
    this.handleJobTransition(nodeId, job);
    return job;
  }

  private removeServerJob(nodeId: string, jobId: string): void {
    this.bumpNodeSeq(nodeId);
    const current = this.jobsByNode.get(nodeId);
    if (!current) return;
    const next = current.filter((item) => item.id !== jobId);
    delete this.observations[jobId];
    this.jobsByNode.set(nodeId, next);
    this.reconcileTicker();
  }

  private recordObservation(job: ProjectCloneJob, now: number): void {
    const startedMs = parseTimestampMs(job.startedAt);
    const updatedMs = parseTimestampMs(job.updatedAt);
    const serverElapsed =
      startedMs !== null && updatedMs !== null ? Math.max(0, updatedMs - startedMs) : 0;

    const existing = this.observations[job.id];
    if (!existing) {
      this.observations[job.id] = {
        lastActivityKey: job.lastActivityAt,
        lastActivityObservedAt: now,
        updatedKey: job.updatedAt,
        updatedObservedAt: now,
        baseElapsedMs: serverElapsed,
      };
      return;
    }

    const activityChanged = existing.lastActivityKey !== job.lastActivityAt;
    const updatedChanged = existing.updatedKey !== job.updatedAt;
    if (!activityChanged && !updatedChanged) {
      return;
    }

    this.observations[job.id] = {
      lastActivityKey: job.lastActivityAt,
      lastActivityObservedAt: activityChanged ? now : existing.lastActivityObservedAt,
      updatedKey: job.updatedAt,
      updatedObservedAt: updatedChanged ? now : existing.updatedObservedAt,
      baseElapsedMs: updatedChanged
        ? Math.max(serverElapsed, existing.baseElapsedMs)
        : existing.baseElapsedMs,
    };
  }

  private handleJobTransition(nodeId: string, job: ProjectCloneJob): void {
    if (job.state === "completed" && job.project) {
      if (!this.promotedJobIds[job.id]) {
        this.promotedJobIds[job.id] = true;
        this.options.onProjectCloned?.(nodeId, job.project);
      }
      const intent = this.attachIntents[job.id];
      if (intent) {
        delete this.attachIntents[job.id];
        void Promise.resolve(this.options.onAutoAttach?.(intent, job.project));
      }
      return;
    }
    if (job.state === "failed" || job.state === "cancelled") {
      delete this.attachIntents[job.id];
    }
  }

  private startLegacySyncClone(
    nodeId: string,
    request: Schemas["CloneProjectRequest"],
    intent?: CloneAttachIntent,
  ): ProjectCloneJob {
    if (!this.api.cloneProject) {
      throw new Error("Клонирование репозиториев не поддерживается на этом узле.");
    }
    const now = this.nowFn();
    const iso = toIsoTimestamp(now);
    const folderName =
      request.folderName?.trim() || deriveCloneFolderName(request.url) || "repo";
    const destination = buildFallbackDestination(request, folderName);
    const prev = this.legacyJobsByNode.get(nodeId) ?? EMPTY_JOBS;
    const existingRunning = prev.find(
      (item) => item.destination === destination && item.state === "running",
    );
    if (existingRunning) {
      return existingRunning;
    }
    const id = `legacy:${++this.legacySeq}`;
    const controller = new AbortController();
    this.legacyControllers[id] = controller;

    const synthetic: ProjectCloneJob = {
      id,
      url: redactCloneUrlCredentials(request.url.trim()),
      destination,
      folderName,
      state: "running",
      progress: { phase: "connecting" },
      startedAt: iso,
      updatedAt: iso,
      lastActivityAt: iso,
    };
    if (intent) {
      this.attachIntents[id] = intent;
    }
    this.recordObservation(synthetic, now);
    this.legacyJobsByNode.set(nodeId, [
      synthetic,
      ...prev.filter((item) => !(item.destination === destination && item.state !== "running")),
    ]);
    this.reconcileTicker();

    void this.api
      .cloneProject(nodeId, request, { signal: controller.signal })
      .then((res) => {
        delete this.legacyControllers[id];
        if (this.destroyed || controller.signal.aborted) return;
        const doneIso = toIsoTimestamp(this.nowFn());
        const completed: ProjectCloneJob = {
          ...synthetic,
          destination: res.project.path,
          folderName: res.project.name,
          state: "completed",
          progress: { phase: "finalizing", percent: 100 },
          project: res.project,
          updatedAt: doneIso,
          lastActivityAt: doneIso,
          finishedAt: doneIso,
        };
        this.replaceLegacyJob(nodeId, completed);
        this.handleJobTransition(nodeId, completed);
      })
      .catch((err) => {
        delete this.legacyControllers[id];
        if (this.destroyed || controller.signal.aborted) return;
        const failIso = toIsoTimestamp(this.nowFn());
        const formatted = formatCloneProjectError(err, destination);
        const preserveStatusMessage =
          err instanceof ApiError &&
          (err.status === 403 ||
            err.status === 404 ||
            err.status === 503 ||
            err.code === "forbidden" ||
            err.code === "not_found" ||
            err.code === "node_offline");
        const errorText = preserveStatusMessage
          ? formatted.message
          : err instanceof Error && err.message
            ? err.message
            : formatted.message;
        const failed: ProjectCloneJob = {
          ...synthetic,
          state: "failed",
          error: errorText,
          updatedAt: failIso,
          finishedAt: failIso,
        };
        this.replaceLegacyJob(nodeId, failed);
        this.handleJobTransition(nodeId, failed);
      });

    return synthetic;
  }

  private replaceLegacyJob(nodeId: string, nextJob: ProjectCloneJob): void {
    const current = this.legacyJobsByNode.get(nodeId) ?? EMPTY_JOBS;
    const updated = current.map((item) => (item.id === nextJob.id ? nextJob : item));
    this.recordObservation(nextJob, this.nowFn());
    this.legacyJobsByNode.set(nodeId, updated);
    this.reconcileTicker();
  }

  private cancelLegacyJob(nodeId: string, jobId: string): ProjectCloneJob | null {
    const controller = this.legacyControllers[jobId];
    if (controller) {
      delete this.legacyControllers[jobId];
      controller.abort();
    }
    delete this.attachIntents[jobId];
    delete this.observations[jobId];
    const current = this.legacyJobsByNode.get(nodeId) ?? EMPTY_JOBS;
    const found = current.find((item) => item.id === jobId) ?? null;
    this.legacyJobsByNode.set(
      nodeId,
      current.filter((item) => item.id !== jobId),
    );
    this.reconcileTicker();
    if (!found) return null;
    return {
      ...found,
      state: found.state === "running" ? "cancelled" : found.state,
    };
  }

  private hasAnyRunningJobs(): boolean {
    for (const jobs of this.jobsByNode.values()) {
      if (jobs.some((job) => job.state === "running")) return true;
    }
    for (const jobs of this.legacyJobsByNode.values()) {
      if (jobs.some((job) => job.state === "running")) return true;
    }
    return false;
  }

  private reconcileTicker(): void {
    if (this.destroyed) {
      this.stopTicker();
      return;
    }
    const running = this.hasAnyRunningJobs();
    if (running && this.ticker === null) {
      this.nowMs = this.nowFn();
      this.ticker = setInterval(() => {
        if (this.destroyed) {
          this.stopTicker();
          return;
        }
        this.nowMs = this.nowFn();
      }, 1000);
    } else if (!running && this.ticker !== null) {
      this.stopTicker();
    }
  }

  private stopTicker(): void {
    if (this.ticker !== null) {
      clearInterval(this.ticker);
      this.ticker = null;
    }
  }
}
