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
  ): ActiveSeriesDisplay {
    if (!latestActive) {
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
