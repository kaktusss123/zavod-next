import { tick } from "svelte";
import type { ArchiveActionOutcome, ArchiveStore } from "../stores/archive.svelte.js";
import type { InspectorStore } from "../stores/inspector.svelte.js";
import type { LayoutStore } from "../stores/layout.svelte.js";
import {
  dismissOpenTooltips,
  findAdjacentSessionCardSelectButton,
  findSessionCardSelectButton,
  isDisabledControl,
  isUsableFocusTarget,
  restoreFocusWithoutTooltip,
  ShellFocusManager,
} from "./focus.js";
import { sessionAddressKey } from "./sessionList.js";

export interface ShellFocusContext {
  readonly layout: LayoutStore;
  readonly archive: ArchiveStore;
  readonly inspector: InspectorStore;
  readonly hasOpenModal: () => boolean;
  readonly getLeftOpenBtn: () => HTMLButtonElement | null;
  readonly getLeftCollapseBtn: () => HTMLButtonElement | null;
  readonly getLeftCreateBtn: () => HTMLButtonElement | null;
  readonly getLeftPeersBtn: () => HTMLButtonElement | null;
  readonly getLeftSettingsBtn?: () => HTMLButtonElement | null;
  readonly getLeftUpdatesBtn?: () => HTMLButtonElement | null;
  readonly getRightOpenBtn: () => HTMLButtonElement | null;
  readonly getRightCloseBtn: () => HTMLButtonElement | null;
}

function isVisibleFocusTarget(el: Element | null): el is HTMLElement {
  return isUsableFocusTarget(el) && el.closest("[hidden]") === null;
}

function getChangesContainers(): HTMLElement[] {
  if (typeof document === "undefined") return [];
  const containers: HTMLElement[] = [];
  const overlay = document.querySelector<HTMLElement>('[data-testid="changes-overlay"]');
  if (overlay) containers.push(overlay);
  const details = document.getElementById("zavod-details");
  if (details) containers.push(details);
  return containers;
}

function findFileViewerTrigger(fileKey: string | null): HTMLElement | null {
  if (!fileKey || typeof document === "undefined") return null;
  for (const root of getChangesContainers()) {
    for (const el of root.querySelectorAll<HTMLElement>("[data-file-viewer-key]")) {
      if (el.dataset.fileViewerKey === fileKey && isVisibleFocusTarget(el)) {
        return el;
      }
    }
  }
  return null;
}

function findChangesPanelFallback(): HTMLElement | null {
  if (typeof document === "undefined") return null;
  for (const root of getChangesContainers()) {
    for (const el of root.querySelectorAll<HTMLElement>(
      "[data-changes-focus-fallback]",
    )) {
      if (isVisibleFocusTarget(el) && !isDisabledControl(el)) {
        return el;
      }
    }
  }
  return null;
}
function getSidebarRoot(): HTMLElement | null {
  return typeof document === "undefined"
    ? null
    : document.getElementById("zavod-sidebar");
}

function isFocusInsideUndoToast(): boolean {
  if (typeof document === "undefined") return false;
  const active = document.activeElement;
  return (
    active instanceof HTMLElement &&
    active.closest('[data-testid="archive-undo-toast"]') !== null
  );
}

/**
 * Coordinates shell-level focus across pinned/overlay transitions, modals,
 * archive confirmations, and undo toasts without stealing late-moved focus.
 */
export class ShellFocusController {
  private readonly ctx: ShellFocusContext;
  private readonly manager = new ShellFocusManager();
  private wasPinned: boolean | null = null;

  private archiveConfirmReturnEl: HTMLElement | null = null;
  private archiveConfirmTargetKey: string | null = null;
  private archiveConfirmSubmitted = false;
  private prevArchiveConfirmOpen = false;

  constructor(ctx: ShellFocusContext) {
    this.ctx = ctx;
  }

  toggleRef(side: "left" | "right", openNow: boolean): HTMLButtonElement | null {
    if (side === "left") {
      return openNow
        ? this.ctx.getLeftCollapseBtn()
        : this.ctx.getLeftOpenBtn();
    }
    return openNow
      ? (this.ctx.getRightCloseBtn() ?? this.ctx.getRightOpenBtn())
      : this.ctx.getRightOpenBtn();
  }

  async focusToggle(
    side: "left" | "right",
    openNow: boolean,
    onlyIfLost = false,
  ): Promise<void> {
    await tick();
    if (onlyIfLost && isUsableFocusTarget(document.activeElement)) return;
    restoreFocusWithoutTooltip(this.toggleRef(side, openNow));
  }

  syncPinnedTransition(isPinnedNow: boolean): void {
    const becamePinned = this.wasPinned === false && isPinnedNow;
    this.wasPinned = isPinnedNow;
    if (!becamePinned) return;
    const active = document.activeElement;
    if (active === this.ctx.getLeftOpenBtn() && this.ctx.layout.leftOpen) {
      void this.focusToggle("left", true, true);
    } else if (
      active === this.ctx.getRightOpenBtn() &&
      this.ctx.layout.rightOpen
    ) {
      dismissOpenTooltips();
      void this.focusToggle("right", true, true);
    }
  }

  rememberOverlay(target: HTMLElement | null): void {
    this.manager.rememberOverlay(target);
  }

  handleOverlayAfterClose(side: "left" | "right"): void {
    void tick().then(() => {
      this.manager.restoreOverlay(
        () => this.toggleRef(side, false),
        this.ctx.hasOpenModal(),
      );
    });
  }

  private sidebarModalFallback(
    kind: "peers" | "settings" | "updates" = "peers",
  ): HTMLElement | null {
    if (this.ctx.layout.isPinned && this.ctx.layout.leftOpen) {
      const preferred =
        kind === "settings"
          ? this.ctx.getLeftSettingsBtn?.()
          : kind === "updates"
            ? (this.ctx.getLeftUpdatesBtn?.() ?? this.ctx.getLeftSettingsBtn?.())
            : this.ctx.getLeftPeersBtn();
      return preferred ?? this.ctx.getLeftCollapseBtn();
    }
    return this.ctx.getLeftOpenBtn();
  }

  rememberModalOpen(
    source: "sidebar" | "canvas",
    triggerEl?: HTMLElement | null,
    sidebarKind: "peers" | "settings" | "updates" = "peers",
  ): void {
    if (source === "sidebar") {
      const target = this.ctx.layout.isOverlay
        ? (this.manager.getOverlayTarget() ?? this.ctx.getLeftOpenBtn())
        : (triggerEl ?? null);
      this.manager.rememberModal(target, () =>
        this.sidebarModalFallback(sidebarKind),
      );
    } else {
      this.manager.rememberModal(triggerEl ?? null);
    }
  }

  clearModal(): void {
    this.manager.clearModal();
  }

  handleModalAfterClose(onBeforeRestore?: () => void): void {
    void tick().then(() => {
      onBeforeRestore?.();
      this.manager.restoreModal();
    });
  }

  handleFileViewerAfterClose(): void {
    const { triggerEl, fileKey, filePath } =
      this.ctx.inspector.consumeViewerFocusTarget();
    if (!triggerEl && !fileKey) return;
    void tick().then(() => {
      if (isUsableFocusTarget(document.activeElement)) return;
      if (!this.ctx.layout.rightOpen && !this.ctx.layout.canFloatDetails) {
        restoreFocusWithoutTooltip(this.ctx.getRightOpenBtn());
        return;
      }
      const surviving =
        (isVisibleFocusTarget(triggerEl) ? triggerEl : null) ??
        findFileViewerTrigger(fileKey);
      if (surviving) {
        surviving.scrollIntoView?.({ block: "nearest" });
        restoreFocusWithoutTooltip(surviving);
        return;
      }
      this.ctx.inspector.changes.setNotice(
        filePath
          ? `File ${filePath} is no longer in the changes list.`
          : "Previously opened file is no longer in the changes list.",
      );
      restoreFocusWithoutTooltip(
        findChangesPanelFallback() ??
          this.ctx.getRightCloseBtn() ??
          this.ctx.getRightOpenBtn(),
      );
    });
  }

  syncArchiveConfirmOpen(): void {
    const pending = this.ctx.archive.pendingConfirm;
    const isOpen = pending !== null;
    if (isOpen && !this.prevArchiveConfirmOpen) {
      this.archiveConfirmReturnEl = isUsableFocusTarget(document.activeElement)
        ? document.activeElement
        : null;
      this.archiveConfirmTargetKey = sessionAddressKey(
        pending.nodeId,
        pending.sessionId,
      );
      this.archiveConfirmSubmitted = false;
    }
    this.prevArchiveConfirmOpen = isOpen;
  }

  markArchiveConfirmSubmitted(): void {
    this.archiveConfirmSubmitted = true;
  }

  private stableSidebarFallback(): HTMLElement | null {
    const candidates = this.ctx.layout.leftOpen
      ? [
          this.ctx.getLeftCollapseBtn(),
          this.ctx.getLeftCreateBtn(),
          getSidebarRoot()?.querySelector<HTMLElement>('[data-testid="phone-waits-back"], [data-testid="archive-group-toggle"][aria-expanded="true"]') ?? null,
          this.ctx.getLeftOpenBtn(),
        ]
      : [this.ctx.getLeftOpenBtn(), this.ctx.getLeftCollapseBtn()];
    return candidates.find((el) => isUsableFocusTarget(el)) ?? null;
  }

  private stableTargetForDisappearingCard(
    targetKey: string | null,
  ): HTMLElement | null {
    if (this.ctx.layout.leftOpen) {
      const adjacent = findAdjacentSessionCardSelectButton(
        getSidebarRoot(),
        targetKey,
      );
      if (adjacent) return adjacent;
    }
    return this.stableSidebarFallback();
  }

  handleArchiveConfirmAfterClose(): void {
    const returnEl = this.archiveConfirmReturnEl;
    const targetKey = this.archiveConfirmTargetKey;
    const submitted = this.archiveConfirmSubmitted;
    this.archiveConfirmReturnEl = null;
    this.archiveConfirmTargetKey = null;
    this.archiveConfirmSubmitted = false;

    void tick().then(() => {
      if (this.ctx.hasOpenModal()) return;
      if (isUsableFocusTarget(document.activeElement)) return;

      if (submitted) {
        restoreFocusWithoutTooltip(
          this.stableTargetForDisappearingCard(targetKey),
        );
        return;
      }

      const target =
        (isUsableFocusTarget(returnEl) && !isDisabledControl(returnEl)
          ? returnEl
          : null) ??
        (this.ctx.layout.leftOpen
          ? findSessionCardSelectButton(getSidebarRoot(), targetKey)
          : null) ??
        this.stableSidebarFallback();
      restoreFocusWithoutTooltip(target);
    });
  }

  private async recoverFocusIfLost(
    pickTarget: () => HTMLElement | null,
  ): Promise<void> {
    await tick();
    if (this.ctx.hasOpenModal()) return;
    const active = document.activeElement;
    if (isUsableFocusTarget(active) && !isDisabledControl(active)) return;
    restoreFocusWithoutTooltip(pickTarget());
  }

  async runUndoAction(): Promise<ArchiveActionOutcome> {
    const wasInToast = isFocusInsideUndoToast();
    const toast = this.ctx.archive.undoToast;
    const targetKey = toast
      ? sessionAddressKey(toast.nodeId, toast.sessionId)
      : null;

    const pendingOutcome = this.ctx.archive.executeUndo();
    if (wasInToast) {
      void this.recoverFocusIfLost(() =>
        this.stableTargetForDisappearingCard(targetKey),
      );
    }
    const outcome = await pendingOutcome;
    if (wasInToast) {
      await this.recoverFocusIfLost(() =>
        this.stableTargetForDisappearingCard(targetKey),
      );
    }
    return outcome;
  }

  dismissUndoToast(): void {
    const wasInToast = isFocusInsideUndoToast();
    this.ctx.archive.dismissUndoToast();
    if (wasInToast) {
      void this.recoverFocusIfLost(() => this.stableSidebarFallback());
    }
  }
}
