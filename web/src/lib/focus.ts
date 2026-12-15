/**
 * Focus management helpers for overlay drawers, bottom sheets, and tooltips.
 * Restoring focus to a trigger element suppresses its focus-triggered tooltip
 * so closing a layer never pops up a spurious tooltip on return.
 */

const suppressedTooltipTargets = new WeakSet<HTMLElement>();
let windowReturnSuppressedEl: HTMLElement | null = null;
let windowReturnClearTimer: ReturnType<typeof setTimeout> | null = null;
let windowReturnListenersInstalled = false;
const windowBlurListeners = new Set<() => void>();

function clearWindowReturnSuppression(): void {
  if (windowReturnClearTimer !== null) {
    clearTimeout(windowReturnClearTimer);
    windowReturnClearTimer = null;
  }
  windowReturnSuppressedEl = null;
}

function captureWindowBlurTarget(): void {
  if (windowReturnClearTimer !== null) {
    clearTimeout(windowReturnClearTimer);
    windowReturnClearTimer = null;
  }
  const active = document.activeElement;
  if (isUsableFocusTarget(active)) {
    windowReturnSuppressedEl = active;
  }
  for (const listener of windowBlurListeners) {
    listener();
  }
}

/**
 * Installs shared window/document listeners once so returning focus to the
 * browser tab (for example after an OS file picker or app switch) never pops
 * open a stuck focus-triggered tooltip on the previously active control.
 */
export function ensureTooltipWindowFocusGuard(): void {
  if (windowReturnListenersInstalled || typeof window === "undefined") return;
  windowReturnListenersInstalled = true;

  window.addEventListener("blur", () => {
    captureWindowBlurTarget();
  });

  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") {
      captureWindowBlurTarget();
    }
  });

  window.addEventListener("focus", () => {
    if (windowReturnSuppressedEl !== null) {
      if (windowReturnClearTimer !== null) clearTimeout(windowReturnClearTimer);
      windowReturnClearTimer = setTimeout(clearWindowReturnSuppression, 0);
    }
  });

  window.addEventListener("keydown", clearWindowReturnSuppression, true);
  window.addEventListener("pointerdown", clearWindowReturnSuppression, true);
  document.addEventListener(
    "focusin",
    (event) => {
      if (
        windowReturnSuppressedEl !== null &&
        event.target instanceof HTMLElement &&
        event.target !== windowReturnSuppressedEl &&
        !windowReturnSuppressedEl.contains(event.target)
      ) {
        clearWindowReturnSuppression();
      }
    },
    true,
  );
}

export function subscribeTooltipWindowBlur(onBlur: () => void): () => void {
  ensureTooltipWindowFocusGuard();
  windowBlurListeners.add(onBlur);
  return () => {
    windowBlurListeners.delete(onBlur);
  };
}

export function dismissOpenTooltips(): void {
  for (const listener of windowBlurListeners) {
    listener();
  }
}

export function isProgrammaticTooltipFocusSuppressed(
  target: EventTarget | null,
): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (suppressedTooltipTargets.has(target)) return true;
  const closest = target.closest<HTMLElement>("[data-suppress-tooltip-focus]");
  return closest !== null && suppressedTooltipTargets.has(closest);
}

export function isTooltipFocusSuppressed(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (windowReturnSuppressedEl !== null) {
    if (!windowReturnSuppressedEl.isConnected) {
      clearWindowReturnSuppression();
    } else if (
      target === windowReturnSuppressedEl ||
      windowReturnSuppressedEl.contains(target)
    ) {
      return true;
    }
  }
  return isProgrammaticTooltipFocusSuppressed(target);
}

export function isUsableFocusTarget(el: Element | null): el is HTMLElement {
  return (
    el instanceof HTMLElement &&
    el.isConnected &&
    el !== document.body &&
    el !== document.documentElement
  );
}

export function isDisabledControl(el: Element | null): boolean {
  return (
    el instanceof HTMLElement &&
    el.matches(':disabled, [disabled], [aria-disabled="true"]')
  );
}

export function isFocusableElement(el: Element | null): el is HTMLElement {
  return (
    el instanceof HTMLElement &&
    el.isConnected &&
    !isDisabledControl(el) &&
    !el.closest("[hidden], [inert]") &&
    el.getAttribute("aria-hidden") !== "true"
  );
}

export function hasExternalTextSelection(container: Node | null): boolean {
  if (typeof window === "undefined") return false;
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0 || sel.isCollapsed) return false;
  if (!container) return true;
  const anchorInside = sel.anchorNode !== null && container.contains(sel.anchorNode);
  const focusInside = sel.focusNode !== null && container.contains(sel.focusNode);
  return !(anchorInside && focusInside);
}

export function findSessionCard(
  root: ParentNode | null,
  key: string | null,
): HTMLElement | null {
  if (!root || !key) return null;
  for (const card of root.querySelectorAll<HTMLElement>("[data-session-card-key]")) {
    if (card.dataset.sessionCardKey === key) return card;
  }
  return null;
}

export function getSessionCardSelectButton(
  card: Element | null,
): HTMLButtonElement | null {
  if (!card) return null;
  const btn = card.querySelector<HTMLButtonElement>(
    'button[data-session-select-btn="true"]',
  );
  return isUsableFocusTarget(btn) ? btn : null;
}

export function findSessionCardSelectButton(
  root: ParentNode | null,
  key: string | null,
): HTMLButtonElement | null {
  return getSessionCardSelectButton(findSessionCard(root, key));
}

export function findAdjacentSessionCardSelectButton(
  root: ParentNode | null,
  key: string | null,
): HTMLButtonElement | null {
  const card = findSessionCard(root, key);
  if (!card) return null;
  return (
    getSessionCardSelectButton(card.nextElementSibling) ??
    getSessionCardSelectButton(card.previousElementSibling)
  );
}

/**
 * Tracks focus return targets across overlay panels and modals launched from
 * inside drawers or the main canvas.
 */
export class ShellFocusManager {
  private overlayTarget: HTMLElement | null = null;
  private modalTarget: HTMLElement | null = null;
  private modalFallback: (() => HTMLElement | null) | null = null;

  rememberOverlay(target: HTMLElement | null): void {
    this.overlayTarget = isUsableFocusTarget(target) ? target : null;
  }

  getOverlayTarget(): HTMLElement | null {
    return isUsableFocusTarget(this.overlayTarget) ? this.overlayTarget : null;
  }

  restoreOverlay(
    fallback: () => HTMLElement | null,
    suppressed: boolean,
  ): void {
    const target = this.overlayTarget;
    this.overlayTarget = null;
    if (suppressed) return;
    const active = document.activeElement;
    if (isUsableFocusTarget(active) && !active.closest("[inert]")) return;
    restoreFocusWithoutTooltip(
      isUsableFocusTarget(target) ? target : fallback(),
    );
  }

  rememberModal(
    target: HTMLElement | null,
    fallback?: () => HTMLElement | null,
  ): void {
    this.modalTarget = isUsableFocusTarget(target) ? target : null;
    this.modalFallback = fallback ?? null;
  }

  restoreModal(): void {
    const target = this.modalTarget;
    const fallback = this.modalFallback;
    this.modalTarget = null;
    this.modalFallback = null;
    if (isUsableFocusTarget(document.activeElement)) return;
    const next = isUsableFocusTarget(target) ? target : (fallback?.() ?? null);
    restoreFocusWithoutTooltip(next);
  }

  clearModal(): void {
    this.modalTarget = null;
    this.modalFallback = null;
  }
}

export function restoreFocusWithoutTooltip(
  element: HTMLElement | null | undefined,
): void {
  if (!element || !element.isConnected) return;
  suppressedTooltipTargets.add(element);
  element.setAttribute("data-suppress-tooltip-focus", "true");
  try {
    element.focus({ preventScroll: true });
  } catch {
    element.focus();
  }
  const clear = () => {
    suppressedTooltipTargets.delete(element);
    element.removeAttribute("data-suppress-tooltip-focus");
  };
  queueMicrotask(clear);
}
