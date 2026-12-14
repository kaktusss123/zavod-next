// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { syncWaveAnimation } from "../waveSync.js";

describe("syncWaveAnimation", () => {
  afterEach(() => {
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  function installSyncRAF(): () => void {
    const origRAF = globalThis.requestAnimationFrame;
    const origCancelRAF = globalThis.cancelAnimationFrame;
    globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    }) as typeof requestAnimationFrame;
    globalThis.cancelAnimationFrame = vi.fn();
    return () => {
      globalThis.requestAnimationFrame = origRAF;
      globalThis.cancelAnimationFrame = origCancelRAF;
    };
  }

  it("aligns matching CSS animations to startTime = 0 on mount and update while preserving unrelated animations", () => {
    const restoreRAF = installSyncRAF();
    const container = document.createElement("span");
    document.body.appendChild(container);

    const bar0 = { animationName: "zavod-activity-wave", startTime: 1200 };
    const bar1 = { animationName: "zavod-activity-wave", startTime: 3750 };
    const otherAnim = { animationName: "other-wave", startTime: 2400 };
    const transition = { startTime: 900 };
    const anims: unknown[] = [bar0, otherAnim, transition];

    container.getAnimations = vi.fn(() => anims as Animation[]);

    const action = syncWaveAnimation(container, {
      active: true,
      animationName: "zavod-activity-wave",
      count: 1,
    });

    try {
      expect(bar0.startTime).toBe(0);
      expect(otherAnim.startTime).toBe(2400);
      expect(transition.startTime).toBe(900);

      // A second bar mounts later with a drifted startTime; updating count re-aligns all matching bars.
      anims.push(bar1);
      action.update({
        active: true,
        animationName: "zavod-activity-wave",
        count: 2,
      });

      expect(bar0.startTime).toBe(0);
      expect(bar1.startTime).toBe(0);
      expect(otherAnim.startTime).toBe(2400);
      expect(transition.startTime).toBe(900);
    } finally {
      action.destroy();
      restoreRAF();
    }
  });

  it("re-aligns immediately on bubbling animationstart for the target animation and stops after destroy", () => {
    const restoreRAF = installSyncRAF();
    const container = document.createElement("span");
    const child = document.createElement("span");
    container.appendChild(child);
    document.body.appendChild(container);

    const barAnim = { animationName: "zavod-activity-wave", startTime: 5100 };
    container.getAnimations = vi.fn(() => [barAnim] as unknown as Animation[]);

    const action = syncWaveAnimation(container, {
      active: true,
      animationName: "zavod-activity-wave",
      count: 1,
    });

    try {
      expect(barAnim.startTime).toBe(0);

      // Simulate browser restarting CSS animation after DOM move (list reorder).
      barAnim.startTime = 8400;
      const otherEvent = new Event("animationstart", { bubbles: true });
      Object.defineProperty(otherEvent, "animationName", { value: "unrelated" });
      child.dispatchEvent(otherEvent);
      expect(barAnim.startTime).toBe(8400);

      const waveEvent = new Event("animationstart", { bubbles: true });
      Object.defineProperty(waveEvent, "animationName", { value: "zavod-activity-wave" });
      child.dispatchEvent(waveEvent);
      expect(barAnim.startTime).toBe(0);

      // Inactive mode and destroyed action must not touch animations.
      action.update({
        active: false,
        animationName: "zavod-activity-wave",
        count: 1,
      });
      barAnim.startTime = 9100;
      child.dispatchEvent(waveEvent);
      expect(barAnim.startTime).toBe(9100);

      action.update({
        active: true,
        animationName: "zavod-activity-wave",
        count: 1,
      });
      expect(barAnim.startTime).toBe(0);

      action.destroy();
      barAnim.startTime = 9500;
      child.dispatchEvent(waveEvent);
      expect(barAnim.startTime).toBe(9500);
    } finally {
      restoreRAF();
    }
  });
});
