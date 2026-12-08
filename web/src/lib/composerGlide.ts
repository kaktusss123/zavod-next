/**
 * Pure DOM helpers for the first-send vertical FLIP glide animation and
 * launch bar exit label capture.
 */

export function prefersReducedMotion(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );
}

export function captureLaunchBarLabels(
  columnEl: HTMLElement | null,
): readonly string[] | null {
  if (!columnEl) return null;
  const bar = columnEl.querySelector<HTMLElement>('[data-testid="draft-launch-bar"]');
  if (!bar) return null;
  return Array.from(bar.querySelectorAll("button"))
    .map((btn) => btn.textContent?.trim() ?? "")
    .filter(Boolean);
}

/**
 * Runs a 440ms vertical FLIP glide on `el` from `fromTop` to its current rect.
 * Returns a cleanup callback that cancels the animation immediately, or `null`
 * if no movement is needed.
 */
export function startColumnFlipGlide(
  el: HTMLElement,
  fromTop: number,
  onGlideStateChange?: (gliding: boolean) => void,
): (() => void) | null {
  const toTop = el.getBoundingClientRect().top;
  const deltaY = fromTop - toTop;
  if (Math.abs(deltaY) <= 1) return null;

  onGlideStateChange?.(true);
  el.style.transition = "none";
  el.style.transform = `translateY(${deltaY}px)`;
  void el.offsetHeight;
  el.style.transition = "transform 440ms cubic-bezier(0.22, 1, 0.36, 1)";
  el.style.transform = "translateY(0px)";

  let timer: ReturnType<typeof setTimeout> | null = null;
  let cleaned = false;

  const cleanup = (): void => {
    if (cleaned) return;
    cleaned = true;
    el.style.transition = "";
    el.style.transform = "";
    el.removeEventListener("transitionend", onTransitionEnd);
    if (timer) {
      clearTimeout(timer);
      timer = null;
    }
    onGlideStateChange?.(false);
  };

  const onTransitionEnd = (event: TransitionEvent): void => {
    if (event.target !== el || event.propertyName !== "transform") return;
    cleanup();
  };

  el.addEventListener("transitionend", onTransitionEnd);
  timer = setTimeout(cleanup, 500);
  return cleanup;
}
