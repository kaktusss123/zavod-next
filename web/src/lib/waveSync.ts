export interface SyncWaveParams {
  readonly active: boolean;
  readonly animationName: string;
  readonly count: number;
}

/**
 * Aligns matching CSS animations inside `node` to document timeline epoch 0 so
 * bars/ticks mounted at different times or restarted after DOM reordering stay
 * phase-locked in one continuous wave.
 */
export function syncWaveAnimation(
  node: HTMLElement,
  params: SyncWaveParams,
): { update: (next: SyncWaveParams) => void; destroy: () => void } {
  let current = params;
  let rafId: number | null = null;
  let destroyed = false;

  const cancelPending = () => {
    if (rafId !== null && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(rafId);
      rafId = null;
    }
  };

  const alignNow = () => {
    rafId = null;
    if (
      destroyed ||
      !current.active ||
      !node.isConnected ||
      typeof node.getAnimations !== "function"
    ) {
      return;
    }
    for (const anim of node.getAnimations({ subtree: true })) {
      if (
        !("animationName" in anim) ||
        (anim as CSSAnimation).animationName !== current.animationName
      ) {
        continue;
      }
      try {
        if (anim.startTime !== 0) {
          anim.startTime = 0;
        }
      } catch {
        // Ignore read-only animations in synthetic environments.
      }
    }
  };

  const scheduleAlign = () => {
    cancelPending();
    if (destroyed || !current.active || typeof node.getAnimations !== "function") {
      return;
    }
    if (typeof requestAnimationFrame === "function") {
      let ranSync = false;
      const id = requestAnimationFrame(() => {
        ranSync = true;
        alignNow();
      });
      if (!ranSync) {
        rafId = id;
      }
    } else {
      queueMicrotask(alignNow);
    }
  };

  const handleAnimationStart = (event: AnimationEvent) => {
    if (destroyed || !current.active || event.animationName !== current.animationName) {
      return;
    }
    if (rafId === null) {
      scheduleAlign();
    }
  };

  node.addEventListener("animationstart", handleAnimationStart);
  scheduleAlign();

  return {
    update(next) {
      if (
        next.active === current.active &&
        next.animationName === current.animationName &&
        next.count === current.count
      ) {
        return;
      }
      current = next;
      scheduleAlign();
    },
    destroy() {
      destroyed = true;
      node.removeEventListener("animationstart", handleAnimationStart);
      cancelPending();
    },
  };
}
