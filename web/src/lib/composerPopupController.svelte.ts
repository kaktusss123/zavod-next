import {
  findCursorTrigger,
  type ComposerPopupItem,
  type ComposerTriggerChar,
  type CursorTriggerMatch,
} from "./composerTriggers.js";
import { restoreFocusWithoutTooltip } from "./focus.js";

export type ComposerPopupSource = "closed" | "button" | "trigger";

/**
 * Extracts files from a ClipboardEvent without touching ordinary text pastes.
 * Returns whether the clipboard also carries non-empty plain text so the caller
 * avoids calling `preventDefault()` when text must be preserved.
 */
export function extractClipboardFiles(event: ClipboardEvent): {
  readonly files: File[];
  readonly hasPlainText: boolean;
} {
  const dt = event.clipboardData;
  if (!dt) return { files: [], hasPlainText: false };
  const direct = dt.files ? Array.from(dt.files) : [];
  const files =
    direct.length > 0
      ? direct
      : Array.from(dt.items ?? []).flatMap((item) => {
          if (item.kind !== "file") return [];
          const file = item.getAsFile();
          return file ? [file] : [];
        });
  return {
    files,
    hasPlainText: dt.getData("text/plain").length > 0,
  };
}

export function hasDraggedFiles(event: DragEvent): boolean {
  const types = event.dataTransfer?.types;
  return Boolean(types && Array.from(types).includes("Files"));
}

/**
 * Tracks nested dragenter/dragleave depth for file drag-and-drop on a composer
 * container so dragging over child nodes never flickers the drop state.
 */
export class FileDropTracker {
  dragging = $state(false);
  private depth = 0;

  reset(): void {
    this.depth = 0;
    this.dragging = false;
  }

  onDragEnter(event: DragEvent, disabled: boolean): void {
    if (disabled || !hasDraggedFiles(event)) return;
    event.preventDefault();
    this.depth += 1;
    this.dragging = true;
  }

  onDragOver(event: DragEvent, disabled: boolean): void {
    if (disabled || !hasDraggedFiles(event)) return;
    event.preventDefault();
    if (event.dataTransfer) event.dataTransfer.dropEffect = "copy";
  }

  onDragLeave(event: DragEvent): void {
    if (!this.dragging) return;
    event.preventDefault();
    this.depth = Math.max(0, this.depth - 1);
    if (this.depth === 0) this.dragging = false;
  }

  onDrop(event: DragEvent, onFiles: (files: File[]) => void): void {
    this.reset();
    const dropped = event.dataTransfer?.files ? Array.from(event.dataTransfer.files) : [];
    if (dropped.length === 0) return;
    event.preventDefault();
    onFiles(dropped);
  }
}

/**
 * Shared stateful controller for composer suggestion/material popups (`+`, `@`,
 * and future `/` commands). Owns trigger matching, active index navigation,
 * Escape dismissal, and focus restoration without duplicating logic in Composer.
 */
export class ComposerPopupController {
  source = $state<ComposerPopupSource>("closed");
  triggerMatch = $state<CursorTriggerMatch | null>(null);
  activeIndex = $state(0);

  private dismissedTriggerKey: string | null = null;
  private readonly triggers: readonly ComposerTriggerChar[];

  constructor(triggers: readonly ComposerTriggerChar[] = ["@"]) {
    this.triggers = triggers;
  }

  isOpen(items: readonly ComposerPopupItem[]): boolean {
    return this.source === "button" || (this.source === "trigger" && items.length > 0);
  }

  get query(): string {
    return this.source === "trigger" ? (this.triggerMatch?.query ?? "") : "";
  }

  get activeTrigger(): ComposerTriggerChar | null {
    return this.source === "trigger" ? (this.triggerMatch?.trigger ?? null) : null;
  }

  syncActiveIndex(items: readonly ComposerPopupItem[]): void {
    if (!this.isOpen(items) || items.length === 0) {
      this.activeIndex = 0;
      return;
    }
    if (this.activeIndex >= items.length || items[this.activeIndex]?.disabled) {
      const firstEnabled = items.findIndex((item) => !item.disabled);
      this.activeIndex = firstEnabled >= 0 ? firstEnabled : 0;
    }
  }

  reset(): void {
    this.source = "closed";
    this.triggerMatch = null;
    this.activeIndex = 0;
    this.dismissedTriggerKey = null;
  }

  /**
   * Closes the popup and suppresses immediate re-opening if the caret remains
   * inside a trigger token at `cursor` (for example after inserting `$skill`
   * before punctuation or an existing space). Editing the token changes its
   * key and re-enables suggestions naturally.
   */
  dismissAt(text: string, cursor: number): void {
    const match = findCursorTrigger(text, cursor, this.triggers);
    this.source = "closed";
    this.triggerMatch = null;
    this.activeIndex = 0;
    this.dismissedTriggerKey = match
      ? `${match.trigger}:${match.start}:${match.query}`
      : null;
  }

  toggleButton(): boolean {
    if (this.source === "button") {
      this.close();
      return false;
    }
    this.triggerMatch = null;
    this.dismissedTriggerKey = null;
    this.activeIndex = 0;
    this.source = "button";
    return true;
  }

  close(restoreTargets?: {
    readonly buttonEl?: HTMLElement | null;
    readonly textareaEl?: HTMLElement | null;
  }): void {
    const prevSource = this.source;
    const prevMatch = this.triggerMatch;
    this.source = "closed";
    this.triggerMatch = null;
    if (prevSource === "trigger" && prevMatch) {
      this.dismissedTriggerKey = `${prevMatch.trigger}:${prevMatch.start}:${prevMatch.query}`;
    }
    if (restoreTargets) {
      if (prevSource === "button") {
        restoreFocusWithoutTooltip(restoreTargets.buttonEl);
      } else if (prevSource === "trigger") {
        restoreFocusWithoutTooltip(restoreTargets.textareaEl);
      }
    }
  }

  syncCursor(textareaEl: HTMLTextAreaElement | null, readonly: boolean): void {
    if (!textareaEl || readonly) {
      if (this.source === "trigger") {
        this.source = "closed";
        this.triggerMatch = null;
      }
      return;
    }
    const start = textareaEl.selectionStart ?? textareaEl.value.length;
    const end = textareaEl.selectionEnd ?? textareaEl.value.length;
    if (start !== end) {
      if (this.source === "trigger") {
        this.source = "closed";
        this.triggerMatch = null;
      }
      return;
    }
    const match = findCursorTrigger(textareaEl.value, start, this.triggers);
    if (!match) {
      this.dismissedTriggerKey = null;
      this.triggerMatch = null;
      if (this.source === "trigger") {
        this.source = "closed";
      }
      return;
    }
    const key = `${match.trigger}:${match.start}:${match.query}`;
    if (this.dismissedTriggerKey === key) return;
    this.dismissedTriggerKey = null;
    this.triggerMatch = match;
    this.source = "trigger";
  }

  moveActive(items: readonly ComposerPopupItem[], delta: number): void {
    if (items.length === 0) return;
    for (let step = 1; step <= items.length; step += 1) {
      const idx = (this.activeIndex + delta * step + items.length) % items.length;
      if (!items[idx]?.disabled) {
        this.activeIndex = idx;
        return;
      }
    }
  }

  handleKeydown(
    event: KeyboardEvent,
    items: readonly ComposerPopupItem[],
    options: {
      readonly isTouchPhone: boolean;
      readonly isOpenOverride?: boolean;
      readonly onSelect: (item: ComposerPopupItem) => void;
      readonly onDisabledEnter?: (item: ComposerPopupItem | undefined) => void;
      readonly buttonEl?: HTMLElement | null;
      readonly textareaEl?: HTMLElement | null;
    },
  ): boolean {
    const popupOpen = options.isOpenOverride ?? this.isOpen(items);
    if (!popupOpen || event.isComposing || event.keyCode === 229) return false;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      this.moveActive(items, 1);
      return true;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      this.moveActive(items, -1);
      return true;
    }
    if (event.key === "Escape") {
      event.preventDefault();
      this.close({
        buttonEl: options.buttonEl,
        textareaEl: options.textareaEl,
      });
      return true;
    }
    if (event.key === "Tab") {
      if (event.ctrlKey || event.metaKey || event.altKey) {
        return false;
      }
      if (event.shiftKey) {
        this.close();
        return false;
      }
      if (event.repeat) {
        event.preventDefault();
        return true;
      }
      if (items.length === 0) {
        event.preventDefault();
        return true;
      }
      const selected = items[this.activeIndex];
      if (selected && !selected.disabled) {
        event.preventDefault();
        options.onSelect(selected);
        return true;
      }
      this.close();
      return false;
    }
    if (
      event.key === "Enter" &&
      !options.isTouchPhone &&
      !event.shiftKey &&
      !event.ctrlKey &&
      !event.metaKey &&
      !event.altKey
    ) {
      event.preventDefault();
      if (event.repeat || items.length === 0) {
        return true;
      }
      const selected = items[this.activeIndex];
      if (selected && !selected.disabled) {
        options.onSelect(selected);
      } else {
        options.onDisabledEnter?.(selected);
      }
      return true;
    }
    return false;
  }
}
