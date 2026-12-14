import type {
  NodeInfo,
  NodeUpdateStatus,
  WSServerFrame,
} from "../gen/client.js";
import { ApiError, type ZavodApi } from "../lib/api.js";
import {
  isUpdateActionable,
  isUpdateAvailable,
  isUpdateBusy,
  normalizeCommit,
} from "../lib/updates.js";

export interface UpdatesStoreOptions {
  readonly getLocalNodeId?: () => string | null;
  readonly fetchHealth?: typeof fetch;
  readonly reload?: () => void;
  readonly setTimeoutFn?: typeof setTimeout;
  readonly clearTimeoutFn?: typeof clearTimeout;
  readonly healthPollIntervalMs?: number;
  readonly healthPollMaxAttempts?: number;
  readonly healthUrl?: string;
}

interface HealthPayload {
  readonly ok?: boolean;
  readonly commit?: string;
}

const DEFAULT_HEALTH_POLL_INTERVAL_MS = 1200;
const DEFAULT_HEALTH_POLL_MAX_ATTEMPTS = 75;

function formatActionError(err: unknown, fallback: string): string {
  if (err instanceof Error && err.message.trim().length > 0) {
    return err.message;
  }
  return fallback;
}

function isDefinitiveClientReject(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    !err.isUncertain &&
    err.status >= 400 &&
    err.status < 500
  );
}

function isStaleApplyResponse(
  current: NodeUpdateStatus | undefined,
  incoming: NodeUpdateStatus,
  wsChanged: boolean,
): boolean {
  if (!wsChanged || !current) return false;
  const curCommit = normalizeCommit(current.current.commit);
  const incCommit = normalizeCommit(incoming.current.commit);
  if (curCommit && incCommit && curCommit !== incCommit) return true;
  if (incoming.state === "downloading") {
    if (
      current.state === "verifying" ||
      current.state === "restarting" ||
      current.state === "error"
    ) {
      return true;
    }
    if (
      current.state === "downloading" &&
      (current.progress?.bytesDownloaded ?? 0) >=
        (incoming.progress?.bytesDownloaded ?? 0)
    ) {
      return true;
    }
  }
  return false;
}

function isStaleCheckResponse(
  current: NodeUpdateStatus | undefined,
  incoming: NodeUpdateStatus,
  wsChanged: boolean,
): boolean {
  if (!wsChanged || !current) return false;
  const curCommit = normalizeCommit(current.current.commit);
  const incCommit = normalizeCommit(incoming.current.commit);
  if (curCommit && incCommit && curCommit !== incCommit) return true;
  if (isUpdateBusy(current)) {
    if (!isUpdateBusy(incoming)) return true;
    if (
      incoming.state === "downloading" &&
      (current.state !== "downloading" ||
        (current.progress?.bytesDownloaded ?? 0) >=
          (incoming.progress?.bytesDownloaded ?? 0))
    ) {
      return true;
    }
  }
  if (current.lastCheckedAt && incoming.lastCheckedAt) {
    const curTime = Date.parse(current.lastCheckedAt);
    const incTime = Date.parse(incoming.lastCheckedAt);
    if (!Number.isNaN(curTime) && !Number.isNaN(incTime) && curTime > incTime) {
      return true;
    }
  }
  return false;
}

/**
 * Per-node software update status, on-demand checks, Hub-last apply orchestration,
 * and automatic browser reload after the local/Hub node restarts onto a new commit.
 */
export class UpdatesStore {
  statusByNode = $state<Record<string, NodeUpdateStatus>>({});
  loadingByNode = $state<Record<string, boolean>>({});
  checkingByNode = $state<Record<string, boolean>>({});
  switchingChannelByNode = $state<Record<string, boolean>>({});
  applyingByNode = $state<Record<string, boolean>>({});
  errorByNode = $state<Record<string, string>>({});
  checkingAll = $state(false);
  applyingAll = $state(false);
  reloadingLocal = $state(false);

  private readonly api: ZavodApi;
  private readonly getLocalNodeId: () => string | null;
  private readonly fetchHealth?: typeof fetch;
  private readonly reload: () => void;
  private readonly setTimeoutFn: typeof setTimeout;
  private readonly clearTimeoutFn: typeof clearTimeout;
  private readonly healthPollIntervalMs: number;
  private readonly healthPollMaxAttempts: number;
  private readonly healthUrl: string;

  private readonly fetchInFlight: Record<
    string,
    Promise<NodeUpdateStatus | null>
  > = Object.create(null);
  private readonly stateSeqByNode: Record<string, number> = Object.create(null);
  private readonly wsSeqByNode: Record<string, number> = Object.create(null);
  private knownLocalNodeId: string | null = null;
  private bootedLocalCommit: string | null = null;
  private reloadTriggered = false;
  private healthWatcherActive = false;
  private healthPollAttempts = 0;
  private healthPollTimer: ReturnType<typeof setTimeout> | null = null;
  private destroyed = false;

  constructor(api: ZavodApi, options: UpdatesStoreOptions = {}) {
    this.api = api;
    this.getLocalNodeId = options.getLocalNodeId ?? (() => this.knownLocalNodeId);
    this.fetchHealth =
      options.fetchHealth ??
      (typeof globalThis.fetch === "function"
        ? globalThis.fetch.bind(globalThis)
        : undefined);
    this.reload =
      options.reload ??
      (() => {
        if (typeof window !== "undefined") {
          window.location.reload();
        }
      });
    this.setTimeoutFn =
      options.setTimeoutFn ?? ((fn, ms) => globalThis.setTimeout(fn, ms));
    this.clearTimeoutFn =
      options.clearTimeoutFn ?? ((id) => globalThis.clearTimeout(id));
    this.healthPollIntervalMs =
      options.healthPollIntervalMs ?? DEFAULT_HEALTH_POLL_INTERVAL_MS;
    this.healthPollMaxAttempts =
      options.healthPollMaxAttempts ?? DEFAULT_HEALTH_POLL_MAX_ATTEMPTS;
    this.healthUrl = options.healthUrl ?? "/api/health";
  }

  availableNodeIds = $derived.by<string[]>(() =>
    Object.entries(this.statusByNode)
      .filter(([, status]) => isUpdateAvailable(status))
      .map(([nodeId]) => nodeId),
  );

  busyNodeIds = $derived.by<string[]>(() =>
    Object.entries(this.statusByNode)
      .filter(([, status]) => isUpdateBusy(status))
      .map(([nodeId]) => nodeId),
  );

  isAvailable(status?: NodeUpdateStatus | null): boolean {
    return isUpdateAvailable(status);
  }

  isBusy(status?: NodeUpdateStatus | null): boolean {
    return isUpdateBusy(status);
  }

  getBootedLocalCommit(): string | null {
    return this.bootedLocalCommit;
  }

  handleFrame(frame: WSServerFrame): void {
    if (frame.type !== "node.update" || this.destroyed) return;
    this.bumpNodeSeq(frame.nodeId);
    this.wsSeqByNode[frame.nodeId] = (this.wsSeqByNode[frame.nodeId] ?? 0) + 1;
    if (frame.status.state !== "error" && frame.nodeId in this.errorByNode) {
      delete this.errorByNode[frame.nodeId];
    }
    this.recordStatus(frame.nodeId, frame.status);
  }

  syncNodes(nodes: readonly NodeInfo[], localNodeId: string | null): void {
    if (this.destroyed) return;
    if (localNodeId) {
      this.knownLocalNodeId = localNodeId;
      const localStatus = this.statusByNode[localNodeId];
      if (localStatus) {
        this.observeLocalStatus(localStatus);
      }
    }
    if (nodes.length === 0) return;

    const known: Record<string, true> = Object.create(null);
    for (const node of nodes) {
      known[node.nodeId] = true;
    }
    for (const nodeId of Object.keys(this.statusByNode)) {
      if (nodeId !== "local" && !known[nodeId]) {
        delete this.statusByNode[nodeId];
        delete this.loadingByNode[nodeId];
        delete this.checkingByNode[nodeId];
        delete this.switchingChannelByNode[nodeId];
        delete this.applyingByNode[nodeId];
        delete this.errorByNode[nodeId];
        delete this.stateSeqByNode[nodeId];
        delete this.wsSeqByNode[nodeId];
      }
    }
  }

  async captureBootedCommitFromHealth(): Promise<void> {
    if (this.destroyed || this.bootedLocalCommit !== null || !this.fetchHealth) {
      return;
    }
    try {
      const response = await this.fetchHealth(this.healthUrl, {
        cache: "no-store",
      });
      if (!response.ok || this.destroyed || this.bootedLocalCommit !== null) {
        return;
      }
      const data = (await response.json()) as HealthPayload;
      if (data?.ok === true) {
        const commit = normalizeCommit(data.commit);
        if (commit && this.bootedLocalCommit === null) {
          this.bootedLocalCommit = commit;
        }
      }
    } catch {
      // Initial health probe is best-effort; WS node.update also populates bootedLocalCommit.
    }
  }

  async fetchNode(nodeId: string): Promise<NodeUpdateStatus | null> {
    if (this.destroyed || !this.api.getNodeUpdate) return null;
    const existing = this.fetchInFlight[nodeId];
    if (existing) return existing;

    const startSeq = this.stateSeqByNode[nodeId] ?? 0;
    this.loadingByNode[nodeId] = true;
    const promise = (async () => {
      try {
        const status = await this.api.getNodeUpdate!(nodeId);
        if (
          this.destroyed ||
          (this.stateSeqByNode[nodeId] ?? 0) !== startSeq ||
          this.checkingByNode[nodeId] ||
          this.switchingChannelByNode[nodeId] ||
          this.applyingByNode[nodeId]
        ) {
          return null;
        }
        delete this.errorByNode[nodeId];
        this.recordStatus(nodeId, status);
        return status;
      } catch (err) {
        if (
          !this.destroyed &&
          (this.stateSeqByNode[nodeId] ?? 0) === startSeq &&
          !this.checkingByNode[nodeId] &&
          !this.switchingChannelByNode[nodeId] &&
          !this.applyingByNode[nodeId]
        ) {
          this.errorByNode[nodeId] = formatActionError(
            err,
            "Не удалось получить статус обновлений.",
          );
        }
        return null;
      } finally {
        delete this.fetchInFlight[nodeId];
        if (!this.destroyed) {
          delete this.loadingByNode[nodeId];
        }
      }
    })();

    this.fetchInFlight[nodeId] = promise;
    return promise;
  }

  async ensureLoaded(nodes: readonly NodeInfo[]): Promise<void> {
    if (this.destroyed || !this.api.getNodeUpdate) return;
    const targets = nodes.filter(
      (node) =>
        node.state === "online" &&
        node.supportsUpdates === true &&
        !this.statusByNode[node.nodeId] &&
        !this.fetchInFlight[node.nodeId] &&
        !this.checkingByNode[node.nodeId] &&
        !this.switchingChannelByNode[node.nodeId] &&
        !this.applyingByNode[node.nodeId],
    );
    if (targets.length === 0) return;
    await Promise.allSettled(targets.map((node) => this.fetchNode(node.nodeId)));
  }

  async refreshStatuses(nodes: readonly NodeInfo[]): Promise<void> {
    if (this.destroyed || !this.api.getNodeUpdate) return;
    const targets = nodes.filter(
      (node) =>
        node.state === "online" &&
        node.supportsUpdates === true &&
        !this.checkingByNode[node.nodeId] &&
        !this.switchingChannelByNode[node.nodeId] &&
        !this.applyingByNode[node.nodeId],
    );
    if (targets.length === 0) return;
    await Promise.allSettled(targets.map((node) => this.fetchNode(node.nodeId)));
  }

  async checkNode(nodeId: string): Promise<NodeUpdateStatus | null> {
    if (this.destroyed || !this.api.checkNodeUpdate) return null;
    const startWsSeq = this.wsSeqByNode[nodeId] ?? 0;
    this.bumpNodeSeq(nodeId);
    this.checkingByNode[nodeId] = true;
    delete this.errorByNode[nodeId];
    try {
      const status = await this.api.checkNodeUpdate(nodeId);
      if (this.destroyed) return null;
      this.bumpNodeSeq(nodeId);
      const wsChanged = (this.wsSeqByNode[nodeId] ?? 0) !== startWsSeq;
      if (!isStaleCheckResponse(this.statusByNode[nodeId], status, wsChanged)) {
        this.recordStatus(nodeId, status);
      }
      return this.statusByNode[nodeId] ?? status;
    } catch (err) {
      if (!this.destroyed) {
        this.bumpNodeSeq(nodeId);
        this.errorByNode[nodeId] = formatActionError(
          err,
          "Не удалось проверить обновления.",
        );
      }
      return null;
    } finally {
      if (!this.destroyed) {
        delete this.checkingByNode[nodeId];
      }
    }
  }

  async checkAll(nodes: readonly NodeInfo[]): Promise<void> {
    if (this.destroyed || !this.api.checkNodeUpdate) return;
    const targets = nodes.filter(
      (node) =>
        node.state === "online" &&
        node.supportsUpdates === true &&
        !this.switchingChannelByNode[node.nodeId] &&
        !this.applyingByNode[node.nodeId] &&
        !isUpdateBusy(this.statusByNode[node.nodeId]),
    );
    if (targets.length === 0) return;
    this.checkingAll = true;
    try {
      await Promise.allSettled(targets.map((node) => this.checkNode(node.nodeId)));
    } finally {
      if (!this.destroyed) {
        this.checkingAll = false;
      }
    }
  }

  async setChannel(
    nodeId: string,
    channel: "edge" | "stable",
  ): Promise<NodeUpdateStatus | null> {
    if (
      this.destroyed ||
      !this.api.setNodeUpdateChannel ||
      this.checkingByNode[nodeId] ||
      this.switchingChannelByNode[nodeId] ||
      this.applyingByNode[nodeId] ||
      isUpdateBusy(this.statusByNode[nodeId])
    ) {
      return null;
    }
    if (this.statusByNode[nodeId]?.channel === channel) {
      return this.statusByNode[nodeId];
    }

    const startWsSeq = this.wsSeqByNode[nodeId] ?? 0;
    this.bumpNodeSeq(nodeId);
    this.switchingChannelByNode[nodeId] = true;
    delete this.errorByNode[nodeId];
    try {
      const status = await this.api.setNodeUpdateChannel(nodeId, channel);
      if (this.destroyed) return null;
      this.bumpNodeSeq(nodeId);
      const wsChanged = (this.wsSeqByNode[nodeId] ?? 0) !== startWsSeq;
      if (!isStaleCheckResponse(this.statusByNode[nodeId], status, wsChanged)) {
        this.recordStatus(nodeId, status);
      }
      return this.statusByNode[nodeId] ?? status;
    } catch (err) {
      if (!this.destroyed) {
        this.bumpNodeSeq(nodeId);
        this.errorByNode[nodeId] = formatActionError(
          err,
          "Не удалось переключить канал обновлений.",
        );
      }
      return null;
    } finally {
      if (!this.destroyed) {
        delete this.switchingChannelByNode[nodeId];
      }
    }
  }

  async applyNode(
    nodeId: string,
    options?: { readonly allowDowngrade?: boolean },
  ): Promise<NodeUpdateStatus | null> {
    if (this.destroyed || !this.api.applyNodeUpdate) return null;
    const isLocal = this.isLocalNode(nodeId);
    if (isLocal) {
      const currentCommit = normalizeCommit(
        this.statusByNode[nodeId]?.current.commit,
      );
      if (currentCommit && this.bootedLocalCommit === null) {
        this.bootedLocalCommit = currentCommit;
      }
    }

    const startWsSeq = this.wsSeqByNode[nodeId] ?? 0;
    this.bumpNodeSeq(nodeId);
    this.applyingByNode[nodeId] = true;
    delete this.errorByNode[nodeId];
    try {
      const status = await this.api.applyNodeUpdate(nodeId, options);
      if (this.destroyed) return null;
      this.bumpNodeSeq(nodeId);
      const wsChanged = (this.wsSeqByNode[nodeId] ?? 0) !== startWsSeq;
      if (!isStaleApplyResponse(this.statusByNode[nodeId], status, wsChanged)) {
        this.recordStatus(nodeId, status);
      }
      return this.statusByNode[nodeId] ?? status;
    } catch (err) {
      if (this.destroyed) return null;
      this.bumpNodeSeq(nodeId);
      if (isLocal && !isDefinitiveClientReject(err)) {
        // The local Hub may drop the HTTP connection mid-response while exec'ing the new binary.
        this.startLocalReloadWatcher();
        return null;
      }
      this.errorByNode[nodeId] = formatActionError(
        err,
        "Не удалось запустить обновление.",
      );
      return null;
    } finally {
      if (!this.destroyed) {
        delete this.applyingByNode[nodeId];
      }
    }
  }

  async applyAll(
    nodes: readonly NodeInfo[],
    localNodeId: string | null = this.resolveLocalNodeId(),
  ): Promise<void> {
    if (this.destroyed || !this.api.applyNodeUpdate) return;
    const eligible = nodes.filter(
      (node) =>
        node.state === "online" &&
        node.supportsUpdates === true &&
        isUpdateActionable(this.statusByNode[node.nodeId], true),
    );
    if (eligible.length === 0) return;

    const remoteNodes = eligible.filter((node) => node.nodeId !== localNodeId);
    const localNode = eligible.find((node) => node.nodeId === localNodeId);

    this.applyingAll = true;
    try {
      // Dispatch remote peers first so the Hub stays alive while forwarding apply RPCs.
      if (remoteNodes.length > 0) {
        await Promise.allSettled(
          remoteNodes.map((node) => this.applyNode(node.nodeId)),
        );
      }
      if (localNode && !this.destroyed) {
        await this.applyNode(localNode.nodeId);
      }
    } finally {
      if (!this.destroyed) {
        this.applyingAll = false;
      }
    }
  }

  destroy(): void {
    this.destroyed = true;
    this.stopLocalReloadWatcher();
    for (const key of Object.keys(this.fetchInFlight)) {
      delete this.fetchInFlight[key];
    }
  }

  private bumpNodeSeq(nodeId: string): number {
    const next = (this.stateSeqByNode[nodeId] ?? 0) + 1;
    this.stateSeqByNode[nodeId] = next;
    return next;
  }

  private resolveLocalNodeId(): string | null {
    return this.getLocalNodeId() ?? this.knownLocalNodeId;
  }

  private isLocalNode(nodeId: string): boolean {
    if (nodeId === "local") return true;
    const localId = this.resolveLocalNodeId();
    return localId !== null && nodeId === localId;
  }

  private recordStatus(nodeId: string, status: NodeUpdateStatus): void {
    this.statusByNode[nodeId] = status;
    if (this.isLocalNode(nodeId)) {
      this.observeLocalStatus(status);
    }
  }

  private observeLocalStatus(status: NodeUpdateStatus): void {
    const commit = normalizeCommit(status.current.commit);
    if (commit) {
      if (this.bootedLocalCommit === null) {
        this.bootedLocalCommit = commit;
      } else if (commit !== this.bootedLocalCommit) {
        this.triggerReload();
        return;
      }
    }

    if (status.state === "restarting") {
      this.startLocalReloadWatcher();
    } else if (
      status.state === "error" ||
      status.state === "idle" ||
      status.state === "available"
    ) {
      this.stopLocalReloadWatcher();
    }
  }

  private startLocalReloadWatcher(): void {
    if (
      this.destroyed ||
      this.reloadTriggered ||
      this.healthWatcherActive ||
      !this.fetchHealth
    ) {
      return;
    }
    this.healthWatcherActive = true;
    this.reloadingLocal = true;
    this.healthPollAttempts = 0;
    this.scheduleNextHealthPoll();
  }

  private stopLocalReloadWatcher(): void {
    this.healthWatcherActive = false;
    this.reloadingLocal = false;
    if (this.healthPollTimer !== null) {
      this.clearTimeoutFn(this.healthPollTimer);
      this.healthPollTimer = null;
    }
  }

  private scheduleNextHealthPoll(): void {
    if (!this.healthWatcherActive || this.destroyed || this.reloadTriggered) {
      return;
    }
    this.healthPollTimer = this.setTimeoutFn(() => {
      this.healthPollTimer = null;
      void this.pollHealthOnce();
    }, this.healthPollIntervalMs);
  }

  private async pollHealthOnce(): Promise<void> {
    if (
      !this.healthWatcherActive ||
      this.destroyed ||
      this.reloadTriggered ||
      !this.fetchHealth
    ) {
      return;
    }
    this.healthPollAttempts += 1;

    try {
      const response = await this.fetchHealth(this.healthUrl, {
        cache: "no-store",
      });
      if (response.ok) {
        const data = (await response.json()) as HealthPayload;
        if (data?.ok === true) {
          const commit = normalizeCommit(data.commit);
          if (commit) {
            if (
              this.bootedLocalCommit !== null &&
              commit !== this.bootedLocalCommit
            ) {
              this.triggerReload();
              return;
            }
            if (this.bootedLocalCommit === null) {
              this.bootedLocalCommit = commit;
            }
          }
        }
      }
    } catch {
      // Expected while the local server is restarting via exec.
    }

    if (
      this.healthWatcherActive &&
      !this.destroyed &&
      !this.reloadTriggered &&
      this.healthPollAttempts < this.healthPollMaxAttempts
    ) {
      this.scheduleNextHealthPoll();
    } else {
      this.stopLocalReloadWatcher();
    }
  }

  private triggerReload(): void {
    if (this.destroyed || this.reloadTriggered) return;
    this.reloadTriggered = true;
    this.stopLocalReloadWatcher();
    this.reload();
  }
}
