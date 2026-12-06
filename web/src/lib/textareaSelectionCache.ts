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
 * preserving caret placement across draft/session switches on a persistent
 * physical textarea.
 */
export class TextareaSelectionCache {
  private readonly entries = new Map<string, CachedTextareaViewport>();

  get(targetKey: string): CachedTextareaViewport | undefined {
    return this.entries.get(targetKey);
  }

  capture(
    targetKey: string,
    textareaEl: HTMLTextAreaElement | null,
  ): TextSelection | null {
    if (!textareaEl) return null;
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
  ): void {
    const cached = this.entries.get(targetKey);
    const savedSelection = preferredSelection ?? cached ?? null;
    const savedScrollTop = cached?.scrollTop ?? 0;

    void tick().then(() => {
      const textareaEl = getActiveTextarea(targetKey);
      if (!textareaEl?.isConnected) return;
      if (savedSelection) {
        applyClampedRange(textareaEl, savedSelection.start, savedSelection.end);
      }
      textareaEl.scrollTop = savedScrollTop;
    });
  }

  restoreCursor(
    targetKey: string,
    getActiveTextarea: (targetKey: string) => HTMLTextAreaElement | null,
    cursor: number,
    refocus: boolean,
    onApplied?: () => void,
  ): void {
    void tick().then(() => {
      const textareaEl = getActiveTextarea(targetKey);
      if (!textareaEl?.isConnected) return;
      if (refocus) restoreFocusWithoutTooltip(textareaEl);
      applyClampedRange(textareaEl, cursor, cursor);
      if (onApplied) {
        onApplied();
      } else {
        this.capture(targetKey, textareaEl);
      }
    });
  }

  clear(): void {
    this.entries.clear();
  }
}
