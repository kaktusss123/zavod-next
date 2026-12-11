import {
  captureLaunchBarLabels,
  prefersReducedMotion,
  startColumnFlipGlide,
} from "./composerGlide.js";

interface LayoutSnapshot {
  readonly centered: boolean;
  readonly mode: "draft" | "session";
  readonly key: string;
}

/**
 * Owns the composer's vertical FLIP glide animation and exiting draft launch
 * bar label fade across centered-draft to bottom-session transitions.
 */
export class ComposerTransitionController {
  fadingLaunchLabels = $state<readonly string[] | null>(null);

  private prevLayout: LayoutSnapshot | null = null;
  private pendingTop: number | null = null;
  private pendingFadeLabels: readonly string[] | null = null;
  private fadeTimer: ReturnType<typeof setTimeout> | null = null;
  private activeGlideCleanup: (() => void) | null = null;

  captureBeforeUpdate(
    columnEl: HTMLElement | null,
    centered: boolean,
    mode: "draft" | "session",
  ): void {
    this.pendingTop =
      this.prevLayout && this.prevLayout.centered !== centered && columnEl
        ? columnEl.getBoundingClientRect().top
        : null;
    this.pendingFadeLabels =
      (this.prevLayout?.mode === "draft" && mode !== "draft") ||
      (this.prevLayout?.mode === "draft" &&
        this.prevLayout.centered === true &&
        !centered)
        ? captureLaunchBarLabels(columnEl)
        : null;
  }

  runAfterUpdate(
    columnEl: HTMLElement | null,
    centered: boolean,
    mode: "draft" | "session",
    targetKey: string,
    animateFirstSendGlide: boolean,
    onGlideStateChange?: (gliding: boolean) => void,
  ): void {
    const prev = this.prevLayout;
    const fromTop = this.pendingTop;
    const fadeLabels = this.pendingFadeLabels;
    this.prevLayout = { centered, mode, key: targetKey };
    this.pendingTop = null;
    this.pendingFadeLabels = null;

    const exitedCenteredDraft =
      prev?.mode === "draft" &&
      ((mode !== "draft") || (prev.centered === true && !centered));
    if (
      exitedCenteredDraft &&
      animateFirstSendGlide &&
      fadeLabels &&
      fadeLabels.length > 0 &&
      !prefersReducedMotion()
    ) {
      this.clearFade();
      this.fadingLaunchLabels = fadeLabels;
      this.fadeTimer = setTimeout(() => this.clearFade(), 180);
    } else if (centered || (mode === "draft" && !animateFirstSendGlide)) {
      this.clearFade();
    }

    const allowGlide = animateFirstSendGlide || prev?.key === targetKey;
    if (
      prev?.centered === true &&
      !centered &&
      allowGlide &&
      fromTop !== null &&
      columnEl &&
      !prefersReducedMotion()
    ) {
      this.clearGlide(columnEl, onGlideStateChange);
      this.activeGlideCleanup = startColumnFlipGlide(
        columnEl,
        fromTop,
        onGlideStateChange,
      );
    } else if (prev && prev.centered !== centered) {
      this.clearGlide(columnEl, onGlideStateChange);
    }
  }

  clearFade(): void {
    if (this.fadeTimer) {
      clearTimeout(this.fadeTimer);
      this.fadeTimer = null;
    }
    this.fadingLaunchLabels = null;
  }

  clearGlide(
    columnEl: HTMLElement | null,
    onGlideStateChange?: (gliding: boolean) => void,
  ): void {
    const cleanup = this.activeGlideCleanup;
    this.activeGlideCleanup = null;
    if (cleanup) {
      cleanup();
    } else if (columnEl) {
      columnEl.style.transition = "";
      columnEl.style.transform = "";
      onGlideStateChange?.(false);
    }
  }

  destroy(
    columnEl: HTMLElement | null,
    onGlideStateChange?: (gliding: boolean) => void,
  ): void {
    this.clearGlide(columnEl, onGlideStateChange);
    this.clearFade();
  }
}
