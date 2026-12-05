/**
 * Focus management helpers for overlay drawers, bottom sheets, and tooltips.
 * Restoring focus to a trigger element suppresses its focus-triggered tooltip
 * so closing a layer never pops up a spurious tooltip on return.
 */

const suppressedTooltipTargets = new WeakSet<HTMLElement>();

export function isTooltipFocusSuppressed(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (suppressedTooltipTargets.has(target)) return true;
  const closest = target.closest<HTMLElement>("[data-suppress-tooltip-focus]");
  return closest !== null && suppressedTooltipTargets.has(closest);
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
