export const UNDO_DURATION_MS = 6500;
const UNDO_TICK_MS = 50;
const DEFAULT_PAUSE_OWNER = Symbol("undo-pause-default");

export interface UndoToastState {
  readonly id: number;
  readonly requestSeq: number;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly completedAction: "hide" | "restore";
  readonly undoAction: "hide" | "restore";
  readonly expectedRevision: number;
  readonly nodeEpoch: string | undefined;
  readonly undoRequiresConfirmation?: boolean;
  readonly remainingMs: number;
  readonly durationMs: number;
  readonly paused: boolean;
  readonly busy: boolean;
}

export interface OpenUndoToastParams {
  readonly requestSeq: number;
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly completedAction: "hide" | "restore";
  readonly undoAction: "hide" | "restore";
  readonly expectedRevision: number;
  readonly nodeEpoch: string | undefined;
  readonly undoRequiresConfirmation?: boolean;
}

/**
 * Manages the visible-time undo toast countdown with pause on hover, focus,
 * and hidden document visibility. Rejects late responses from older mutations
 * so they never replace a fresher undo opportunity.
 */
export class UndoTimerStore {
  toast = $state<UndoToastState | null>(null);

  private nextToastId = 0;
  private latestShownSeq = 0;
  private hoverOwner: symbol | null = null;
  private focusOwner: symbol | null = null;
  private pageHidden =
    typeof document !== "undefined" ? document.visibilityState === "hidden" : false;
  private timer: ReturnType<typeof setInterval> | null = null;
  private lastTickAt = 0;
  private visibilityAttached = false;

  private readonly handleVisibilityChange = (): void => {
    this.pageHidden =
      typeof document !== "undefined" && document.visibilityState === "hidden";
    this.syncPauseState();
  };

  open(params: OpenUndoToastParams): boolean {
    if (params.requestSeq < this.latestShownSeq) {
      return false;
    }
    this.latestShownSeq = params.requestSeq;
    this.stopTimer();
    this.hoverOwner = null;
    this.focusOwner = null;
    this.pageHidden =
      typeof document !== "undefined" && document.visibilityState === "hidden";

    this.toast = {
      id: ++this.nextToastId,
      ...params,
      remainingMs: UNDO_DURATION_MS,
      durationMs: UNDO_DURATION_MS,
      paused: this.computePaused(false),
      busy: false,
    };
    this.startTimer();
    return true;
  }

  setHover(hovered: boolean, owner: symbol = DEFAULT_PAUSE_OWNER): void {
    if (hovered) {
      if (!this.toast || this.hoverOwner === owner) return;
      this.hoverOwner = owner;
    } else {
      if (this.hoverOwner !== owner) return;
      this.hoverOwner = null;
    }
    this.syncPauseState();
  }

  setFocus(focused: boolean, owner: symbol = DEFAULT_PAUSE_OWNER): void {
    if (focused) {
      if (!this.toast || this.focusOwner === owner) return;
      this.focusOwner = owner;
    } else {
      if (this.focusOwner !== owner) return;
      this.focusOwner = null;
    }
    this.syncPauseState();
  }

  setBusy(toastId: number, busy: boolean): void {
    if (!this.toast || this.toast.id !== toastId) return;
    const paused = this.computePaused(busy);
    if (this.toast.paused !== paused) {
      this.lastTickAt = Date.now();
    }
    this.toast = {
      ...this.toast,
      busy,
      paused,
    };
  }

  dismiss(expectedId?: number): void {
    if (expectedId !== undefined && this.toast?.id !== expectedId) {
      return;
    }
    this.stopTimer();
    this.hoverOwner = null;
    this.focusOwner = null;
    this.toast = null;
  }

  destroy(): void {
    this.stopTimer();
    this.hoverOwner = null;
    this.focusOwner = null;
  }

  private computePaused(busy: boolean): boolean {
    return (
      busy ||
      this.hoverOwner !== null ||
      this.focusOwner !== null ||
      this.pageHidden
    );
  }

  private syncPauseState(): void {
    if (!this.toast) return;
    const paused = this.computePaused(this.toast.busy);
    if (this.toast.paused !== paused) {
      this.lastTickAt = Date.now();
      this.toast = { ...this.toast, paused };
    }
  }

  private startTimer(): void {
    this.lastTickAt = Date.now();
    if (typeof document !== "undefined" && !this.visibilityAttached) {
      document.addEventListener("visibilitychange", this.handleVisibilityChange);
      this.visibilityAttached = true;
    }
    this.timer = setInterval(() => {
      const current = this.toast;
      if (!current) {
        this.stopTimer();
        return;
      }
      const now = Date.now();
      const delta = Math.max(0, now - this.lastTickAt);
      this.lastTickAt = now;
      if (this.computePaused(current.busy)) {
        return;
      }
      const nextRemaining = Math.max(0, current.remainingMs - delta);
      if (nextRemaining <= 0) {
        this.dismiss();
        return;
      }
      this.toast = { ...current, remainingMs: nextRemaining };
    }, UNDO_TICK_MS);
  }

  private stopTimer(): void {
    if (this.timer !== null) {
      clearInterval(this.timer);
      this.timer = null;
    }
    if (typeof document !== "undefined" && this.visibilityAttached) {
      document.removeEventListener(
        "visibilitychange",
        this.handleVisibilityChange,
      );
      this.visibilityAttached = false;
    }
  }
}
