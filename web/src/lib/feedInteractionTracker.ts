import {
  captureFocusTargetInFeed,
  captureSelectionInFeed,
} from "./feedReadingSelection.js";
import { isUsableFocusTarget } from "./focus.js";
import type {
  FeedFocusTarget,
  TextSelectionSnapshot,
} from "../stores/readingState.svelte.js";

const SCROLL_KEYS = new Set([
  "ArrowUp",
  "ArrowDown",
  "PageUp",
  "PageDown",
  "Home",
  "End",
  " ",
]);

const OUTSIDE_POINTER_GRACE_MS = 1000;

function isEditableElement(el: Element | null): el is HTMLElement {
  if (!(el instanceof HTMLElement)) return false;
  if (el.isContentEditable) return true;
  return el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement;
}

function hasLiveDocumentSelection(): boolean {
  if (typeof window === "undefined") return false;
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0 || sel.isCollapsed) return false;
  const range = sel.getRangeAt(0);
  return range.startContainer.isConnected && range.endContainer.isConnected;
}

export interface FeedInteractionCallbacks {
  isRestoring(): boolean;
  onUserScrollIntent(): void;
}

/**
 * Tracks live text selection, focus target, and user scroll/pointer cancellation
 * for a single StreamFeed container so pre-navigation capture preserves selection
 * and focus even when clicking an external navigation control clears them first.
 */
export class FeedInteractionTracker {
  private lastFeedSelection: TextSelectionSnapshot | null = null;
  private lastFeedFocus: FeedFocusTarget | null = null;
  private interacted = false;
  private focusRestoreCancelled = false;
  private selectionRestoreCancelled = false;
  private applyingSelection = false;
  private applyingFocus = false;
  private outsidePointerDownAt = 0;

  get lastSelection(): TextSelectionSnapshot | null {
    return this.lastFeedSelection;
  }

  get lastFocus(): FeedFocusTarget | null {
    return this.lastFeedFocus;
  }

  get userInteracted(): boolean {
    return this.interacted;
  }

  get selectionCancelled(): boolean {
    return this.selectionRestoreCancelled;
  }

  reset(): void {
    this.lastFeedSelection = null;
    this.lastFeedFocus = null;
    this.interacted = false;
    this.focusRestoreCancelled = false;
    this.selectionRestoreCancelled = false;
    this.outsidePointerDownAt = 0;
  }

  markCancelled(): void {
    this.focusRestoreCancelled = true;
    this.selectionRestoreCancelled = true;
  }

  setRestoredSelection(selection: TextSelectionSnapshot): void {
    this.lastFeedSelection = selection;
  }

  setRestoredFocus(focus: FeedFocusTarget): void {
    this.lastFeedFocus = focus;
  }

  withSelectionApply<T>(fn: () => T): T {
    this.applyingSelection = true;
    try {
      return fn();
    } finally {
      this.applyingSelection = false;
    }
  }

  withFocusApply<T>(fn: () => T): T {
    this.applyingFocus = true;
    try {
      return fn();
    } finally {
      this.applyingFocus = false;
    }
  }

  canRestoreFocus(container: HTMLElement): boolean {
    if (this.focusRestoreCancelled || this.interacted) return false;
    const active = document.activeElement;
    if (!isUsableFocusTarget(active)) return true;
    if (container.contains(active)) return true;
    if (active.closest('[data-session-select-btn="true"]')) return true;
    return false;
  }

  canRestoreSelection(container: HTMLElement): boolean {
    if (this.selectionRestoreCancelled || this.focusRestoreCancelled) {
      return false;
    }
    const active = document.activeElement;
    if (isEditableElement(active) && !container.contains(active)) {
      return false;
    }
    if (hasLiveDocumentSelection()) {
      return false;
    }
    return true;
  }

  attach(
    container: HTMLElement,
    callbacks: FeedInteractionCallbacks,
  ): () => void {
    if (typeof document === "undefined") {
      return () => {};
    }

    const handlePointerDown = (e: Event): void => {
      const target = e.target;
      if (target instanceof Node && container.contains(target)) {
        this.outsidePointerDownAt = 0;
        this.interacted = true;
        if (callbacks.isRestoring()) {
          callbacks.onUserScrollIntent();
        }
        return;
      }
      const liveSel = captureSelectionInFeed(container);
      if (liveSel) {
        this.lastFeedSelection = liveSel;
      }
      const liveFocus = captureFocusTargetInFeed(
        container,
        document.activeElement,
      );
      if (liveFocus) {
        this.lastFeedFocus = liveFocus;
      }
      this.outsidePointerDownAt = Date.now();
    };

    const handleSelectionChange = (): void => {
      if (this.applyingSelection || this.applyingFocus) return;
      const liveSel = captureSelectionInFeed(container);
      if (liveSel) {
        this.lastFeedSelection = liveSel;
        this.interacted = true;
        if (callbacks.isRestoring()) {
          this.selectionRestoreCancelled = true;
        }
        return;
      }
      if (callbacks.isRestoring()) {
        if (hasLiveDocumentSelection()) {
          this.selectionRestoreCancelled = true;
        }
        return;
      }
      if (Date.now() - this.outsidePointerDownAt > OUTSIDE_POINTER_GRACE_MS) {
        this.lastFeedSelection = null;
      }
    };

    const handleFocusIn = (e: FocusEvent): void => {
      if (this.applyingFocus || this.applyingSelection) return;
      const target = e.target;
      if (!(target instanceof HTMLElement)) return;
      if (container.contains(target)) {
        this.lastFeedFocus = captureFocusTargetInFeed(container, target);
        if (callbacks.isRestoring()) {
          this.focusRestoreCancelled = true;
        }
        return;
      }
      if (callbacks.isRestoring()) {
        this.focusRestoreCancelled = true;
      }
      if (!target.closest('[data-session-select-btn="true"]')) {
        if (
          Date.now() - this.outsidePointerDownAt > OUTSIDE_POINTER_GRACE_MS ||
          !target.closest("#zavod-sidebar")
        ) {
          this.lastFeedFocus = null;
        }
      }
    };

    const handleUserScrollIntent = (): void => {
      this.interacted = true;
      if (callbacks.isRestoring()) {
        callbacks.onUserScrollIntent();
      }
    };

    const handleKeyDown = (e: KeyboardEvent): void => {
      if (SCROLL_KEYS.has(e.key)) {
        handleUserScrollIntent();
      }
    };

    document.addEventListener("pointerdown", handlePointerDown, true);
    document.addEventListener("mousedown", handlePointerDown, true);
    document.addEventListener("selectionchange", handleSelectionChange);
    document.addEventListener("focusin", handleFocusIn);
    container.addEventListener("wheel", handleUserScrollIntent, { passive: true });
    container.addEventListener("touchstart", handleUserScrollIntent, {
      passive: true,
    });
    container.addEventListener("keydown", handleKeyDown);

    return () => {
      document.removeEventListener("pointerdown", handlePointerDown, true);
      document.removeEventListener("mousedown", handlePointerDown, true);
      document.removeEventListener("selectionchange", handleSelectionChange);
      document.removeEventListener("focusin", handleFocusIn);
      container.removeEventListener("wheel", handleUserScrollIntent);
      container.removeEventListener("touchstart", handleUserScrollIntent);
      container.removeEventListener("keydown", handleKeyDown);
    };
  }
}
