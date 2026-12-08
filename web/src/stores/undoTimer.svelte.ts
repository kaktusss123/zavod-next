export const UNDO_DURATION_MS = 6500;
const UNDO_TICK_MS = 50;
const DEFAULT_PAUSE_OWNER = Symbol("undo-pause-default");

export interface VisibleUndoEntry<TPayload> {
  readonly id: number;
  readonly payload: TPayload;
  readonly remainingMs: number;
  readonly durationMs: number;
  readonly paused: boolean;
  readonly busy: boolean;
}

/**
 * Generic visible-time undo countdown timer with independent pause tracking
 * for pointer hover, keyboard focus, busy state, and hidden document visibility.
 */
export class VisibleUndoTimer<TPayload> {
  entry = $state<VisibleUndoEntry<TPayload> | null>(null);

  private nextId = 0;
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

  open(payload: TPayload, durationMs = UNDO_DURATION_MS): number {
    this.stopTimer();
    this.hoverOwner = null;
    this.focusOwner = null;
    this.pageHidden =
      typeof document !== "undefined" && document.visibilityState === "hidden";

    const id = ++this.nextId;
    this.entry = {
      id,
      payload,
      remainingMs: durationMs,
      durationMs,
      paused: this.computePaused(false),
      busy: false,
    };
    this.startTimer();
    return id;
  }

  setHover(hovered: boolean, owner: symbol = DEFAULT_PAUSE_OWNER): void {
    if (hovered) {
      if (!this.entry || this.hoverOwner === owner) return;
      this.hoverOwner = owner;
    } else {
      if (this.hoverOwner !== owner) return;
      this.hoverOwner = null;
    }
    this.syncPauseState();
  }

  setFocus(focused: boolean, owner: symbol = DEFAULT_PAUSE_OWNER): void {
    if (focused) {
      if (!this.entry || this.focusOwner === owner) return;
      this.focusOwner = owner;
    } else {
      if (this.focusOwner !== owner) return;
      this.focusOwner = null;
    }
    this.syncPauseState();
  }

  setBusy(entryId: number, busy: boolean): void {
    if (!this.entry || this.entry.id !== entryId) return;
    const paused = this.computePaused(busy);
    if (this.entry.paused !== paused) {
      this.lastTickAt = Date.now();
    }
    this.entry = {
      ...this.entry,
      busy,
      paused,
    };
  }

  dismiss(expectedId?: number): void {
    if (expectedId !== undefined && this.entry?.id !== expectedId) {
      return;
    }
    this.stopTimer();
    this.hoverOwner = null;
    this.focusOwner = null;
    this.entry = null;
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
    if (!this.entry) return;
    const paused = this.computePaused(this.entry.busy);
    if (this.entry.paused !== paused) {
      this.lastTickAt = Date.now();
      this.entry = { ...this.entry, paused };
    }
  }

  private startTimer(): void {
    this.lastTickAt = Date.now();
    if (typeof document !== "undefined" && !this.visibilityAttached) {
      document.addEventListener("visibilitychange", this.handleVisibilityChange);
      this.visibilityAttached = true;
    }
    this.timer = setInterval(() => {
      const current = this.entry;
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
      this.entry = { ...current, remainingMs: nextRemaining };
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
 * Manages the archive undo toast countdown with monotonic requestSeq ordering
 * on top of VisibleUndoTimer.
 */
export class UndoTimerStore {
  private readonly timer = new VisibleUndoTimer<OpenUndoToastParams>();
  private latestShownSeq = 0;

  get toast(): UndoToastState | null {
    const current = this.timer.entry;
    if (!current) return null;
    return {
      id: current.id,
      ...current.payload,
      remainingMs: current.remainingMs,
      durationMs: current.durationMs,
      paused: current.paused,
      busy: current.busy,
    };
  }

  open(params: OpenUndoToastParams): boolean {
    if (params.requestSeq < this.latestShownSeq) {
      return false;
    }
    this.latestShownSeq = params.requestSeq;
    this.timer.open(params, UNDO_DURATION_MS);
    return true;
  }

  setHover(hovered: boolean, owner: symbol = DEFAULT_PAUSE_OWNER): void {
    this.timer.setHover(hovered, owner);
  }

  setFocus(focused: boolean, owner: symbol = DEFAULT_PAUSE_OWNER): void {
    this.timer.setFocus(focused, owner);
  }

  setBusy(toastId: number, busy: boolean): void {
    this.timer.setBusy(toastId, busy);
  }

  dismiss(expectedId?: number): void {
    this.timer.dismiss(expectedId);
  }

  destroy(): void {
    this.timer.destroy();
  }
}
