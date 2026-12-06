import type { TextSelection } from "./firstSendState.js";

export interface CachedTextareaViewport {
  readonly start: number;
  readonly end: number;
  readonly scrollTop: number;
}

const MAX_CACHED_TARGETS = 32;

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

  clear(): void {
    this.entries.clear();
  }
}
