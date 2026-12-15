import type { NodeInfo, NodeQuotasResponse } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";

export interface QuotasStoreOptions {
  readonly turnRefreshCooldownMs?: number;
  readonly turnRefreshDelayMs?: number;
  readonly now?: () => number;
  readonly setTimeoutFn?: typeof setTimeout;
  readonly clearTimeoutFn?: typeof clearTimeout;
}

const DEFAULT_TURN_REFRESH_COOLDOWN_MS = 30_000;
const DEFAULT_TURN_REFRESH_DELAY_MS = 400;
const QUOTA_HARNESSES = new Set(["agy", "codex"]);

function formatQuotaError(err: unknown): string {
  if (err instanceof Error && err.message.trim().length > 0) {
    return err.message.trim();
  }
  return "Не удалось загрузить квоты";
}

/**
 * Per-node subscription quota store with stale-while-revalidate refreshes,
 * background initial fetch for online quota-capable nodes, and throttled
 * post-turn revalidation.
 */
export class QuotasStore {
  byNode = $state<Record<string, NodeQuotasResponse>>({});
  loadingByNode = $state<Record<string, boolean>>({});
  refreshingByNode = $state<Record<string, boolean>>({});
  errorByNode = $state<Record<string, string>>({});

  private readonly api: ZavodApi;
  private readonly turnRefreshCooldownMs: number;
  private readonly turnRefreshDelayMs: number;
  private readonly now: () => number;
  private readonly setTimeoutFn: typeof setTimeout;
  private readonly clearTimeoutFn: typeof clearTimeout;

  private readonly reqSeqByNode: Record<string, number> = Object.create(null);
  private readonly inFlightByNode: Record<
    string,
    {
      readonly seq: number;
      readonly force: boolean;
      readonly promise: Promise<NodeQuotasResponse | null>;
    }
  > = Object.create(null);
  private readonly attemptedInitialByNode: Record<string, string> = Object.create(null);
  private readonly lastTurnRefreshMsByNode: Record<string, number> = Object.create(null);
  private readonly pendingTurnTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  private destroyed = false;

  constructor(api: ZavodApi, options: QuotasStoreOptions = {}) {
    this.api = api;
    this.turnRefreshCooldownMs =
      options.turnRefreshCooldownMs ?? DEFAULT_TURN_REFRESH_COOLDOWN_MS;
    this.turnRefreshDelayMs =
      options.turnRefreshDelayMs ?? DEFAULT_TURN_REFRESH_DELAY_MS;
    this.now = options.now ?? (() => Date.now());
    this.setTimeoutFn =
      options.setTimeoutFn ?? ((fn, ms) => globalThis.setTimeout(fn, ms));
    this.clearTimeoutFn =
      options.clearTimeoutFn ?? ((id) => globalThis.clearTimeout(id));
  }

  /**
   * Prunes cached state for nodes no longer present in the shell catalog.
   */
  syncNodes(nodes: readonly NodeInfo[]): void {
    const present: Record<string, true> = Object.create(null);
    for (const node of nodes) {
      present[node.nodeId] = true;
    }
    for (const nodeId of Object.keys(this.byNode)) {
      if (!present[nodeId]) {
        delete this.byNode[nodeId];
      }
    }
    for (const nodeId of Object.keys(this.loadingByNode)) {
      if (!present[nodeId]) {
        delete this.loadingByNode[nodeId];
      }
    }
    for (const nodeId of Object.keys(this.refreshingByNode)) {
      if (!present[nodeId]) {
        delete this.refreshingByNode[nodeId];
      }
    }
    for (const nodeId of Object.keys(this.errorByNode)) {
      if (!present[nodeId]) {
        delete this.errorByNode[nodeId];
      }
    }
    for (const nodeId of Object.keys(this.attemptedInitialByNode)) {
      if (!present[nodeId]) {
        delete this.attemptedInitialByNode[nodeId];
        delete this.lastTurnRefreshMsByNode[nodeId];
        this.clearTurnTimer(nodeId);
      }
    }
  }

  /**
   * Triggers a non-forced background initial fetch for online nodes advertising
   * `supportsQuotas === true` that have not been loaded for their current epoch.
   */
  async ensureLoaded(nodes: readonly NodeInfo[]): Promise<void> {
    if (this.destroyed || !this.api.getNodeQuotas) return;
    const pending: Promise<NodeQuotasResponse | null>[] = [];
    for (const node of nodes) {
      if (node.state !== "online" || node.supportsQuotas !== true) {
        continue;
      }
      const epochKey = node.nodeEpoch ?? "online";
      if (
        this.attemptedInitialByNode[node.nodeId] === epochKey &&
        (this.byNode[node.nodeId] !== undefined ||
          this.inFlightByNode[node.nodeId] !== undefined)
      ) {
        continue;
      }
      this.attemptedInitialByNode[node.nodeId] = epochKey;
      pending.push(this.refresh(node.nodeId, false));
    }
    if (pending.length > 0) {
      await Promise.allSettled(pending);
    }
  }

  /**
   * Fetches subscription quotas for a single node using stale-while-revalidate:
   * existing cached data remains visible while refreshing.
   *
   * Concurrent calls coalesce when an equal-or-stronger request is already in flight
   * (`force=true` supersedes an in-flight `force=false` request via sequence guards).
   */
  refresh(nodeId: string, force = true): Promise<NodeQuotasResponse | null> {
    if (this.destroyed || !nodeId || !this.api.getNodeQuotas) {
      return Promise.resolve(null);
    }
    const existing = this.inFlightByNode[nodeId];
    if (existing && (!force || existing.force)) {
      return existing.promise;
    }

    const seq = (this.reqSeqByNode[nodeId] ?? 0) + 1;
    this.reqSeqByNode[nodeId] = seq;
    const hasCached = this.byNode[nodeId] !== undefined;
    if (!hasCached) {
      this.loadingByNode[nodeId] = true;
    }
    this.refreshingByNode[nodeId] = true;

    const promise = (async (): Promise<NodeQuotasResponse | null> => {
      try {
        const res = await this.api.getNodeQuotas!(nodeId, force);
        if (this.destroyed || this.reqSeqByNode[nodeId] !== seq) {
          return null;
        }
        this.byNode[nodeId] = res;
        delete this.errorByNode[nodeId];
        return res;
      } catch (err) {
        if (!this.destroyed && this.reqSeqByNode[nodeId] === seq) {
          this.errorByNode[nodeId] = formatQuotaError(err);
        }
        return null;
      } finally {
        if (!this.destroyed && this.reqSeqByNode[nodeId] === seq) {
          this.loadingByNode[nodeId] = false;
          this.refreshingByNode[nodeId] = false;
        }
        if (this.inFlightByNode[nodeId]?.seq === seq) {
          delete this.inFlightByNode[nodeId];
        }
      }
    })();

    this.inFlightByNode[nodeId] = { seq, force, promise };
    return promise;
  }

  /**
   * Schedules a throttled background quota refresh after an `agy` or `codex` turn
   * settles on an online quota-capable node so footer rings stay fresh during work.
   */
  notifyTurnSettled(
    nodeId: string,
    harness: string | null | undefined,
    node?: NodeInfo,
  ): void {
    if (this.destroyed || !nodeId || !this.api.getNodeQuotas) return;
    if (!harness || !QUOTA_HARNESSES.has(harness.trim().toLowerCase())) return;
    if (node && (node.state !== "online" || node.supportsQuotas !== true)) return;
    if (this.pendingTurnTimers[nodeId] !== undefined) return;

    const nowMs = this.now();
    const lastMs = this.lastTurnRefreshMsByNode[nodeId];
    if (lastMs !== undefined && nowMs - lastMs < this.turnRefreshCooldownMs) {
      return;
    }

    this.pendingTurnTimers[nodeId] = this.setTimeoutFn(() => {
      delete this.pendingTurnTimers[nodeId];
      if (this.destroyed) return;
      this.lastTurnRefreshMsByNode[nodeId] = this.now();
      void this.refresh(nodeId, false);
    }, this.turnRefreshDelayMs);
  }

  private clearTurnTimer(nodeId: string): void {
    const timer = this.pendingTurnTimers[nodeId];
    if (timer !== undefined) {
      this.clearTimeoutFn(timer);
      delete this.pendingTurnTimers[nodeId];
    }
  }

  destroy(): void {
    this.destroyed = true;
    for (const nodeId of Object.keys(this.pendingTurnTimers)) {
      this.clearTurnTimer(nodeId);
    }
  }
}
