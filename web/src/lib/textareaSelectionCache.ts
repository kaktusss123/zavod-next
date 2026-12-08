import { tick } from "svelte";
import type { TextSelection } from "./firstSendState.js";
import { restoreFocusWithoutTooltip } from "./focus.js";

export interface CachedTextareaViewport {
  readonly start: number;
  readonly end: number;
  readonly scrollTop: number;
}

const MAX_CACHED_TARGETS = 32;

function applyClampedRange(
  textareaEl: HTMLTextAreaElement,
  start: number,
  end: number,
): void {
  const len = textareaEl.value.length;
  const clampedStart = Math.max(0, Math.min(len, start));
  const clampedEnd = Math.max(clampedStart, Math.min(len, end));
  try {
    textareaEl.setSelectionRange(clampedStart, clampedEnd);
  } catch {
    // Ignore selection errors in unsupported environments.
  }
}

/**
 * Bounded per-target cache for textarea selection range and scroll offset,
 * preserving caret placement across draft/session switches and snapshot loads
 * on a persistent physical textarea without stealing focus or clobbering a
 * saved range from transient empty/mismatched DOM events.
 */
export class TextareaSelectionCache {
  private readonly entries = new Map<string, CachedTextareaViewport>();
  private restoringKey: string | null = null;
  private restoreSeq = 0;

  get(targetKey: string): CachedTextareaViewport | undefined {
    return this.entries.get(targetKey);
  }

  delete(targetKey: string): void {
    this.entries.delete(targetKey);
  }

  capture(
    targetKey: string,
    textareaEl: HTMLTextAreaElement | null,
    expectedText?: string,
  ): TextSelection | null {
    if (!textareaEl) return null;
    if (this.restoringKey === targetKey) return null;
    if (expectedText !== undefined && textareaEl.value !== expectedText) {
      return null;
    }
    const start = textareaEl.selectionStart ?? textareaEl.value.length;
    const end = textareaEl.selectionEnd ?? textareaEl.value.length;
    this.entries.delete(targetKey);
    this.entries.set(targetKey, { start, end, scrollTop: textareaEl.scrollTop });
    if (this.entries.size > MAX_CACHED_TARGETS) {
      const oldest = this.entries.keys().next().value;
      if (oldest !== undefined) this.entries.delete(oldest);
    }
    return { start, end };
  }

  restoreViewport(
    targetKey: string,
    getActiveTextarea: (targetKey: string) => HTMLTextAreaElement | null,
    preferredSelection: TextSelection | null = null,
    expectedText?: string,
  ): void {
    const cached = this.entries.get(targetKey);
    const savedSelection = preferredSelection ?? cached ?? null;
    const savedScrollTop = cached?.scrollTop ?? 0;
    const seq = ++this.restoreSeq;
    this.restoringKey = targetKey;

    void tick().then(() => {
      if (this.restoreSeq !== seq) return;
      try {
        const textareaEl = getActiveTextarea(targetKey);
        if (!textareaEl?.isConnected) return;
        if (expectedText !== undefined && textareaEl.value !== expectedText) {
          return;
        }
        if (savedSelection) {
          applyClampedRange(textareaEl, savedSelection.start, savedSelection.end);
        }
        textareaEl.scrollTop = savedScrollTop;
      } finally {
        if (this.restoreSeq === seq && this.restoringKey === targetKey) {
          this.restoringKey = null;
        }
      }
    });
  }

  restoreCursor(
    targetKey: string,
    getActiveTextarea: (targetKey: string) => HTMLTextAreaElement | null,
    cursor: number,
    refocus: boolean,
    onApplied?: () => void,
  ): void {
    const seq = ++this.restoreSeq;
    this.restoringKey = targetKey;
    void tick().then(() => {
      if (this.restoreSeq !== seq) return;
      try {
        const textareaEl = getActiveTextarea(targetKey);
        if (!textareaEl?.isConnected) return;
        if (refocus) restoreFocusWithoutTooltip(textareaEl);
        applyClampedRange(textareaEl, cursor, cursor);
      } finally {
        if (this.restoreSeq === seq && this.restoringKey === targetKey) {
          this.restoringKey = null;
        }
      }
      const textareaEl = getActiveTextarea(targetKey);
      if (!textareaEl?.isConnected) return;
      if (onApplied) {
        onApplied();
      } else {
        this.capture(targetKey, textareaEl);
      }
    });
  }

  clear(): void {
    this.entries.clear();
    this.restoringKey = null;
    this.restoreSeq += 1;
  }
}
