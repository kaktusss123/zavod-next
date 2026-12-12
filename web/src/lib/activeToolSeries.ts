export const ACTIVE_SERIES_HOLD_MS = 5000;

export interface ActiveSeriesToolRef {
  readonly id: string;
  readonly label: string;
  readonly startedAt?: string;
}

export interface ActiveSeriesDisplay {
  readonly tool: ActiveSeriesToolRef | null;
  readonly pendingNext: boolean;
  readonly nextSwitchAtMs: number | null;
}

/**
 * Deterministic bar height in `[7, 14]` px derived from the full toolCallId so
 * adding new bars never redraws heights of existing bars.
 */
export function toolBarHeightPx(toolId: string): number {
  let hash = 2166136261;
  for (let i = 0; i < toolId.length; i += 1) {
    hash ^= toolId.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  return 7 + ((hash >>> 0) % 8);
}

/**
 * Holds the displayed active-series label for `holdMs` (default 5s) from first
 * display without shifting the deadline on each delta or intermediate tool.
 * Immediately clears when the series finishes or goes stale/offline.
 */
export class ActiveSeriesLabelTracker {
  private displayed: ActiveSeriesToolRef | null = null;
  private holdUntilMs = 0;
  private readonly holdMs: number;

  constructor(holdMs = ACTIVE_SERIES_HOLD_MS) {
    this.holdMs = holdMs;
  }

  reset(): void {
    this.displayed = null;
    this.holdUntilMs = 0;
  }

  sync(
    latestActive: ActiveSeriesToolRef | null,
    nowMs: number,
    holdAcrossEmpty = false,
  ): ActiveSeriesDisplay {
    if (!latestActive) {
      if (holdAcrossEmpty && this.displayed && nowMs < this.holdUntilMs) {
        return {
          tool: this.displayed,
          pendingNext: true,
          nextSwitchAtMs: this.holdUntilMs,
        };
      }
      this.reset();
      return { tool: null, pendingNext: false, nextSwitchAtMs: null };
    }

    if (!this.displayed) {
      this.displayed = latestActive;
      this.holdUntilMs = nowMs + this.holdMs;
      return { tool: this.displayed, pendingNext: false, nextSwitchAtMs: null };
    }

    if (this.displayed.id === latestActive.id) {
      // Same tool still active: keep label and preserve original hold window
      // without shifting the deadline on streaming deltas.
      this.displayed = latestActive;
      return { tool: this.displayed, pendingNext: false, nextSwitchAtMs: null };
    }

    // A newer tool became active while holding an earlier tool's label.
    if (nowMs >= this.holdUntilMs) {
      this.displayed = latestActive;
      this.holdUntilMs = nowMs + this.holdMs;
      return { tool: this.displayed, pendingNext: false, nextSwitchAtMs: null };
    }

    return {
      tool: this.displayed,
      pendingNext: true,
      nextSwitchAtMs: this.holdUntilMs,
    };
  }
}

export interface RunningSubagentActionSource {
  readonly isConfirmedActive: boolean;
  readonly activeActionId?: string | null;
  readonly activeActionLabel?: string | null;
  readonly turns: readonly {
    readonly actions: readonly {
      readonly kind: string;
      readonly id: string;
      readonly status?: string;
      readonly startedAt?: string;
    }[];
  }[];
}

export interface ThrottledSeriesItem {
  readonly id: string;
  readonly tool: ActiveSeriesToolRef | null;
}

export interface SubagentSeriesThrottleOptions {
  readonly holdMs?: number;
  readonly now?: () => number;
  readonly onChange: (labels: Record<string, string>) => void;
}

export function extractLatestRunningToolRef(
  run: RunningSubagentActionSource,
): ActiveSeriesToolRef | null {
  if (!run.isConfirmedActive || !run.activeActionLabel) return null;
  const lastTurn = run.turns[run.turns.length - 1];
  if (lastTurn) {
    for (let i = lastTurn.actions.length - 1; i >= 0; i -= 1) {
      const act = lastTurn.actions[i]!;
      if (act.kind === "tool_call" && act.status === "running") {
        return {
          id: act.id,
          label: run.activeActionLabel,
          ...(act.startedAt ? { startedAt: act.startedAt } : {}),
        };
      }
    }
  }
  return {
    id: run.activeActionId ?? run.activeActionLabel,
    label: run.activeActionLabel,
  };
}

/**
 * Manages per-stream 5s active-action label throttling and timers for running
 * subagent lists. Reschedules automatically if a timer fires early before
 * `nextSwitchAtMs`, and clears all timers whenever disabled (hidden/stale).
 */
export class SubagentSeriesThrottleMap {
  private readonly trackers = new Map<string, ActiveSeriesLabelTracker>();
  private readonly timers = new Map<string, ReturnType<typeof setTimeout>>();
  private latestTools = new Map<string, ActiveSeriesToolRef | null>();
  private labels: Record<string, string> = {};
  private enabled = false;
  private readonly holdMs: number;
  private readonly now: () => number;
  private readonly onChange: (labels: Record<string, string>) => void;

  constructor(options: SubagentSeriesThrottleOptions) {
    this.holdMs = options.holdMs ?? ACTIVE_SERIES_HOLD_MS;
    this.now = options.now ?? (() => Date.now());
    this.onChange = options.onChange;
  }

  sync(
    items: readonly ThrottledSeriesItem[],
    enabled: boolean,
  ): Record<string, string> {
    this.enabled = enabled;
    if (!enabled || items.length === 0) {
      this.clearAll();
      if (Object.keys(this.labels).length > 0) {
        this.labels = {};
        this.onChange(this.labels);
      }
      return this.labels;
    }

    const nowMs = this.now();
    const activeIds = new Set<string>();
    const nextLatest = new Map<string, ActiveSeriesToolRef | null>();
    const nextLabels: Record<string, string> = {};

    for (const item of items) {
      activeIds.add(item.id);
      nextLatest.set(item.id, item.tool);
      let tracker = this.trackers.get(item.id);
      if (!item.tool && !tracker) {
        this.clearTimer(item.id);
        continue;
      }
      if (!tracker) {
        tracker = new ActiveSeriesLabelTracker(this.holdMs);
        this.trackers.set(item.id, tracker);
      }
      const res = tracker.sync(item.tool, nowMs, true);
      if (res.tool) {
        nextLabels[item.id] = res.tool.label;
      } else {
        this.trackers.delete(item.id);
      }
      this.clearTimer(item.id);
      if (res.pendingNext && res.nextSwitchAtMs !== null) {
        this.scheduleSwitch(item.id, res.nextSwitchAtMs, nowMs);
      }
    }

    for (const existingId of [...this.trackers.keys()]) {
      if (!activeIds.has(existingId)) {
        this.clearTimer(existingId);
        this.trackers.get(existingId)?.reset();
        this.trackers.delete(existingId);
      }
    }

    this.latestTools = nextLatest;
    this.labels = nextLabels;
    this.onChange(this.labels);
    return this.labels;
  }

  destroy(): void {
    this.enabled = false;
    this.clearAll();
    this.labels = {};
  }

  private scheduleSwitch(id: string, nextSwitchAtMs: number, nowMs: number): void {
    const delay = Math.max(1, nextSwitchAtMs - nowMs);
    const timer = setTimeout(() => {
      this.timers.delete(id);
      if (!this.enabled) return;
      const tracker = this.trackers.get(id);
      if (!tracker) return;
      const currentTool = this.latestTools.get(id) ?? null;
      const currentNow = this.now();
      const switched = tracker.sync(currentTool, currentNow, true);
      const updated = { ...this.labels };
      if (switched.tool) {
        updated[id] = switched.tool.label;
      } else {
        delete updated[id];
        this.trackers.delete(id);
      }
      this.labels = updated;
      this.onChange(this.labels);
      if (switched.pendingNext && switched.nextSwitchAtMs !== null) {
        this.scheduleSwitch(id, switched.nextSwitchAtMs, currentNow);
      }
    }, delay);
    this.timers.set(id, timer);
  }

  private clearTimer(id: string): void {
    const existing = this.timers.get(id);
    if (existing !== undefined) {
      clearTimeout(existing);
      this.timers.delete(id);
    }
  }

  private clearAll(): void {
    for (const timer of this.timers.values()) {
      clearTimeout(timer);
    }
    this.timers.clear();
    for (const tracker of this.trackers.values()) {
      tracker.reset();
    }
    this.trackers.clear();
    this.latestTools.clear();
  }
}
