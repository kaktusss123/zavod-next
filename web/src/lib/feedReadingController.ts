import { FeedInteractionTracker } from "./feedInteractionTracker.js";
import {
  captureReadingAnchor,
  computeAnchorScrollDelta,
  findAnchorElement,
} from "./feedReadingAnchor.js";
import {
  captureFocusTargetInFeed,
  captureSelectionInFeed,
  restoreFocusTargetInFeed,
  restoreSelectionInFeed,
} from "./feedReadingSelection.js";
import type { XRayTurn } from "./xray.js";
import type {
  FeedFocusTarget,
  ReadingAnchor,
  ReadingSnapshot,
  ReadingStateStore,
  ReadingStreamAddress,
} from "../stores/readingState.svelte.js";

const MAX_RESTORE_ATTEMPTS = 24;
const MAX_LIVE_ANCHOR_RETRIES = 6;
const SETTLED_DELTA_TOLERANCE_PX = 1.5;

function scheduleFrame(cb: () => void): () => void {
  if (typeof requestAnimationFrame === "function") {
    const id = requestAnimationFrame(cb);
    return () => {
      if (typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(id);
      }
    };
  }
  const id = setTimeout(cb, 0);
  return () => clearTimeout(id);
}

export interface VirtualListHandle {
  getScrollElement(): HTMLDivElement | null;
  isPinnedToBottom(): boolean;
  setPinnedToBottom(next: boolean): void;
  setRestoring(active: boolean): void;
  scrollToIndex(
    index: number,
    options?: { align?: "auto" | "start" | "center" | "end" },
  ): void;
  smoothScrollToIndex?(
    index: number,
    options?: {
      align?: "auto" | "start" | "center" | "end";
      targetSelector?: string;
      onDone?: () => void;
    },
  ): void;
  smoothScrollToTop?(
    top: number,
    options?: {
      onDone?: () => void;
    },
  ): void;
  setProgrammaticScrollTop(top: number): void;
}

export interface FeedRestoreContext {
  readonly turns: readonly XRayTurn[];
  readonly loading: boolean;
  readonly resyncing: boolean;
  readonly nodeEpoch: string | null;
  readonly scrollEl: HTMLDivElement | null;
  readonly virtualList: VirtualListHandle | null;
}

/**
 * Coordinates reading-position capture and multi-frame restoration for a single
 * StreamFeed instance, handling virtualized row mounting, post-mount height
 * changes, late snapshot loading, and immediate user cancellation.
 */
export class FeedReadingController {
  readonly tracker = new FeedInteractionTracker();

  private readonly onNoticeChange: (notice: string | null) => void;
  private restoreToken = 0;
  private cancelRestoreFrame: (() => void) | null = null;
  private cancelLiveAnchorFrame: (() => void) | null = null;
  private pendingSnapshot: ReadingSnapshot | null = null;
  private liveAnchor: ReadingAnchor | "awaiting-render" | null = null;
  private adjustingLiveAnchor = false;
  private liveAnchorRetries = 0;
  private adjustAttempts = 0;
  private stableFrames = 0;
  private currentNotice: string | null = null;
  private context: FeedRestoreContext = {
    turns: [],
    loading: false,
    resyncing: false,
    nodeEpoch: null,
    scrollEl: null,
    virtualList: null,
  };

  constructor(onNoticeChange: (notice: string | null) => void) {
    this.onNoticeChange = onNoticeChange;
  }

  isRestoring(): boolean {
    return this.pendingSnapshot !== null;
  }

  updateContext(next: FeedRestoreContext): void {
    const listChanged = next.virtualList !== this.context.virtualList;
    this.context = next;
    if (
      listChanged &&
      next.virtualList &&
      this.pendingSnapshot &&
      !this.pendingSnapshot.followBottom
    ) {
      next.virtualList.setPinnedToBottom(false);
      next.virtualList.setRestoring(true);
    }
    if (this.pendingSnapshot && next.scrollEl && next.virtualList) {
      this.attemptRestore(this.restoreToken);
    }
  }

  onLayoutChange(): void {
    if (this.pendingSnapshot) {
      this.scheduleTick(this.restoreToken);
      return;
    }
    if (this.adjustingLiveAnchor || !this.liveAnchor) {
      return;
    }
    this.reconcileLiveAnchor();
  }

  onPinnedChange(pinned: boolean): void {
    if (pinned) {
      this.liveAnchor = null;
      this.clearLiveAnchorRaf();
      this.liveAnchorRetries = 0;
    }
  }

  onUserScroll(): void {
    if (this.pendingSnapshot || this.adjustingLiveAnchor) return;
    this.clearLiveAnchorRaf();
    this.liveAnchorRetries = 0;
    const { scrollEl: container, virtualList: list } = this.context;
    if (!container || !list || !container.isConnected) return;
    if (list.isPinnedToBottom()) {
      this.liveAnchor = null;
      return;
    }
    // A scroll can jump beyond all mounted turns. Capture the destination
    // after the virtual list renders, even if the gesture has already ended.
    this.liveAnchor = captureReadingAnchor(container, this.tracker.lastSelection) ?? "awaiting-render";
  }

  startForStream(saved: ReadingSnapshot | undefined): void {
    this.restoreToken += 1;
    const token = this.restoreToken;
    this.clearScheduledTick();
    this.clearLiveAnchorRaf();
    this.liveAnchor = null;
    this.liveAnchorRetries = 0;
    this.setNotice(null);
    this.tracker.reset();
    this.adjustAttempts = 0;
    this.stableFrames = 0;

    if (saved && !saved.followBottom) {
      this.pendingSnapshot = saved;
      this.context.virtualList?.setPinnedToBottom(false);
      this.context.virtualList?.setRestoring(true);
      this.scheduleTick(token);
      return;
    }

    this.context.virtualList?.setRestoring(false);
    this.context.virtualList?.setPinnedToBottom(true);

    if (saved && (saved.selection || saved.focus)) {
      this.pendingSnapshot = saved;
      this.scheduleTick(token);
      return;
    }

    this.pendingSnapshot = null;
  }

  cancel(options?: { readonly captureAnchor?: boolean }): void {
    this.restoreToken += 1;
    this.clearScheduledTick();
    this.clearLiveAnchorRaf();
    this.liveAnchorRetries = 0;
    this.pendingSnapshot = null;
    this.tracker.markCancelled();
    this.context.virtualList?.setRestoring(false);
    const shouldCapture = options?.captureAnchor ?? true;
    const { scrollEl: container, virtualList: list } = this.context;
    if (
      shouldCapture &&
      container &&
      list &&
      container.isConnected &&
      !list.isPinnedToBottom()
    ) {
      this.liveAnchor = captureReadingAnchor(container, this.tracker.lastSelection);
    } else {
      this.liveAnchor = null;
    }
  }

  teardownStream(): void {
    this.restoreToken += 1;
    this.clearScheduledTick();
    this.clearLiveAnchorRaf();
    this.pendingSnapshot = null;
    this.liveAnchor = null;
    this.liveAnchorRetries = 0;
    this.context.virtualList?.setRestoring(false);
  }

  captureSnapshot(
    readingState: ReadingStateStore,
    targetAddress: ReadingStreamAddress,
  ): void {
    // Never overwrite a valid saved snapshot if we leave while restoration is
    // still pending and the user has not interacted with the feed.
    if (this.pendingSnapshot && !this.tracker.userInteracted) {
      return;
    }
    const { scrollEl: container, virtualList: list, nodeEpoch } = this.context;
    if (!container || !list || !container.isConnected) return;
    const rect = container.getBoundingClientRect();
    if (rect.height <= 0 && container.clientHeight <= 0) return;

    const followBottom = list.isPinnedToBottom();
    const liveSelection = captureSelectionInFeed(container);
    const selection = liveSelection ?? this.tracker.lastSelection;
    const liveFocus = captureFocusTargetInFeed(container, document.activeElement);
    const focus = liveFocus ?? this.tracker.lastFocus;
    const anchor = followBottom
      ? null
      : captureReadingAnchor(container, selection);

    readingState.saveSnapshot(targetAddress, {
      followBottom,
      anchor,
      selection,
      focus,
      nodeEpoch: nodeEpoch ?? null,
      capturedAt: Date.now(),
    });
  }

  private setNotice(notice: string | null): void {
    this.currentNotice = notice;
    this.onNoticeChange(notice);
  }

  private clearScheduledTick(): void {
    this.cancelRestoreFrame?.();
    this.cancelRestoreFrame = null;
  }

  private clearLiveAnchorRaf(): void {
    this.cancelLiveAnchorFrame?.();
    this.cancelLiveAnchorFrame = null;
  }

  private scheduleLiveAnchorRaf(): void {
    if (this.cancelLiveAnchorFrame !== null) return;
    const token = this.restoreToken;
    this.cancelLiveAnchorFrame = scheduleFrame(() => {
      this.cancelLiveAnchorFrame = null;
      if (token === this.restoreToken) {
        this.reconcileLiveAnchor();
      }
    });
  }

  private reconcileLiveAnchor(): void {
    if (
      this.pendingSnapshot ||
      this.adjustingLiveAnchor ||
      !this.liveAnchor
    ) {
      return;
    }
    const { turns, scrollEl: container, virtualList: list } = this.context;
    if (!container || !list || !container.isConnected) return;
    if (list.isPinnedToBottom()) {
      this.liveAnchor = null;
      this.clearLiveAnchorRaf();
      this.liveAnchorRetries = 0;
      return;
    }
    if (
      container.clientHeight <= 0 &&
      container.getBoundingClientRect().height <= 0
    ) {
      return;
    }

    const anchor = this.liveAnchor;
    if (anchor === "awaiting-render") {
      this.onUserScroll();
      return;
    }
    const resolved = findAnchorElement(container, anchor);
    if (!resolved) {
      const turnIndex = turns.findIndex((t) => t.id === anchor.turnId);
      if (turnIndex < 0) {
        this.liveAnchor = null;
        this.clearLiveAnchorRaf();
        this.liveAnchorRetries = 0;
        return;
      }
      if (this.liveAnchorRetries >= MAX_LIVE_ANCHOR_RETRIES) {
        return;
      }
      this.liveAnchorRetries += 1;
      this.adjustingLiveAnchor = true;
      try {
        list.scrollToIndex(turnIndex, { align: "start" });
      } finally {
        this.adjustingLiveAnchor = false;
      }
      this.scheduleLiveAnchorRaf();
      return;
    }

    this.liveAnchorRetries = 0;
    const delta = computeAnchorScrollDelta(container, resolved, anchor);
    if (Math.abs(delta) <= SETTLED_DELTA_TOLERANCE_PX) {
      return;
    }

    const nextTop = Math.max(0, container.scrollTop + delta);
    this.adjustingLiveAnchor = true;
    try {
      list.setProgrammaticScrollTop(nextTop);
    } finally {
      this.adjustingLiveAnchor = false;
    }
  }

  private settle(settledAnchor: ReadingAnchor | null = null): void {
    this.clearScheduledTick();
    this.pendingSnapshot = null;
    this.context.virtualList?.setRestoring(false);
    this.liveAnchor = settledAnchor;
    this.liveAnchorRetries = 0;
  }

  private scheduleTick(token: number): void {
    if (token !== this.restoreToken || this.cancelRestoreFrame !== null) return;
    this.cancelRestoreFrame = scheduleFrame(() => {
      this.cancelRestoreFrame = null;
      this.attemptRestore(token);
    });
  }

  private restoreFeedFallbackFocus(container: HTMLElement): void {
    if (!this.tracker.canRestoreFocus(container)) return;
    this.tracker.withFocusApply(() => {
      restoreFocusTargetInFeed(container, { kind: "feed" });
    });
  }

  private applySavedSelectionAndFocus(
    container: HTMLElement,
    saved: ReadingSnapshot,
  ): void {
    // Restore focus before selection: focusing a container or control can clear
    // an existing DOM range, whereas adding a range preserves focus.
    if (saved.focus && this.tracker.canRestoreFocus(container)) {
      const target = saved.focus;
      const restored = this.tracker.withFocusApply((): FeedFocusTarget | null => {
        if (restoreFocusTargetInFeed(container, target)) return target;
        if (target.kind !== "feed" && restoreFocusTargetInFeed(container, { kind: "feed" })) {
          return { kind: "feed" };
        }
        return null;
      });
      if (restored) this.tracker.setRestoredFocus(restored);
    }

    if (saved.selection && this.tracker.canRestoreSelection(container)) {
      const result = this.tracker.withSelectionApply(() =>
        restoreSelectionInFeed(container, saved.selection!),
      );
      if (result === "restored") {
        this.tracker.setRestoredSelection(saved.selection);
      } else if (!this.currentNotice) {
        this.setNotice(
          "Прежнее выделение текста не удалось восстановить: фрагмент изменился или отсутствует.",
        );
      }
    }
  }

  private attemptRestore(token: number): void {
    const saved = this.pendingSnapshot;
    if (token !== this.restoreToken || !saved) return;
    const {
      turns,
      loading,
      resyncing,
      nodeEpoch,
      scrollEl: container,
      virtualList: list,
    } = this.context;
    if (!container || !list) return;

    const anchor = saved.anchor;
    if (!anchor) {
      if (loading || resyncing) return;
      this.applySavedSelectionAndFocus(container, saved);
      this.settle();
      return;
    }

    const turnIndex = turns.findIndex((t) => t.id === anchor.turnId);
    if (turnIndex < 0) {
      if (loading || resyncing) return;
      const epochChanged = Boolean(
        saved.nodeEpoch && nodeEpoch && saved.nodeEpoch !== nodeEpoch,
      );
      this.setNotice(
        epochChanged
          ? "Прежнее место чтения недоступно: исходный ход отсутствует после смены эпохи узла."
          : "Прежнее место чтения недоступно: исходный ход отсутствует в загруженной истории.",
      );
      this.restoreFeedFallbackFocus(container);
      this.settle();
      return;
    }

    // Wait until the scroll viewport is laid out before spending adjustment attempts.
    if (
      container.clientHeight <= 0 &&
      container.getBoundingClientRect().height <= 0
    ) {
      return;
    }

    const resolved = findAnchorElement(container, anchor);
    if (!resolved) {
      list.scrollToIndex(turnIndex, { align: "start" });
      if (loading || resyncing) return;
      this.adjustAttempts += 1;
      if (this.adjustAttempts < MAX_RESTORE_ATTEMPTS) {
        this.scheduleTick(token);
      } else {
        this.setNotice(
          "Не удалось точно восстановить прежнее место чтения; показан ближайший доступный ход.",
        );
        this.restoreFeedFallbackFocus(container);
        this.settle();
      }
      return;
    }

    const delta = computeAnchorScrollDelta(container, resolved, anchor);
    if (
      Math.abs(delta) > SETTLED_DELTA_TOLERANCE_PX &&
      this.adjustAttempts < MAX_RESTORE_ATTEMPTS
    ) {
      const prevTop = container.scrollTop;
      const nextTop = Math.max(0, prevTop + delta);
      this.adjustAttempts += 1;
      this.stableFrames = 0;
      list.setProgrammaticScrollTop(nextTop);
      if (Math.abs(container.scrollTop - prevTop) >= 0.5) {
        this.scheduleTick(token);
        return;
      }
    }

    if (loading || resyncing) {
      return;
    }

    this.stableFrames += 1;
    if (this.stableFrames < 2 && this.adjustAttempts < MAX_RESTORE_ATTEMPTS) {
      this.scheduleTick(token);
      return;
    }

    if (!resolved.exact && !this.currentNotice) {
      this.setNotice(
        resolved.fallbackKind === "turn"
          ? "Точный абзац изменился; позиция восстановлена к ближайшему доступному ходу."
          : "Точный абзац изменился; позиция восстановлена к ближайшему доступному фрагменту.",
      );
    } else if (
      Math.abs(delta) > SETTLED_DELTA_TOLERANCE_PX &&
      this.adjustAttempts >= MAX_RESTORE_ATTEMPTS &&
      !this.currentNotice
    ) {
      this.setNotice(
        "Не удалось точно выровнять прежнее место чтения; показана ближайшая доступная позиция.",
      );
    }

    this.applySavedSelectionAndFocus(container, saved);
    const nextLiveAnchor = list.isPinnedToBottom()
      ? null
      : resolved.exact
        ? anchor
        : captureReadingAnchor(container, this.tracker.lastSelection);
    this.settle(nextLiveAnchor);
  }
}
