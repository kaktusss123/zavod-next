import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import FeedMinimap from "../feed/FeedMinimap.svelte";
import type { MinimapMark } from "../../lib/minimap.js";

describe("FeedMinimap interaction, geometry, and keyboard navigation", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
  });

  const sampleMarks: readonly MinimapMark[] = [
    { turnId: "t1", turnIndex: 0, question: "First prompt", answer: "First answer" },
    { turnId: "t2", turnIndex: 1, question: "Second prompt", answer: "Second answer" },
    { turnId: "t3", turnIndex: 2, question: "Third prompt", answer: null },
  ];

  it("renders marks with 8px pitch, shows hover/focus preview, and jumps via mark click and prev/next buttons", () => {
    const onJump = vi.fn();
    const comp = mount(FeedMinimap, {
      target,
      props: {
        marks: sampleMarks,
        inViewTurnIds: new Set(["t2"]),
        gutterWidth: 64,
        availableHeight: 700,
        onJump,
      },
    });
    flushSync();

    const nav = target.querySelector<HTMLElement>('[data-testid="feed-minimap"]');
    expect(nav).not.toBeNull();
    expect(nav?.getAttribute("data-mode")).toBe("persistent");
    expect(nav?.style.getPropertyValue("--pitch")).toBe("8px");
    expect(nav?.style.getPropertyValue("--span")).toBe("16px");
    expect(nav?.style.getPropertyValue("--map-width")).toBe("40px");

    const markButtons = Array.from(
      target.querySelectorAll<HTMLButtonElement>('[data-testid="minimap-mark"]'),
    );
    expect(markButtons).toHaveLength(3);
    expect(markButtons[1]?.getAttribute("data-in-view")).toBe("true");

    // Focus first mark -> preview shows first turn and fisheye scales adjacent marks.
    markButtons[0]?.dispatchEvent(new FocusEvent("focus"));
    flushSync();
    const preview = target.querySelector('[data-testid="minimap-preview"]');
    expect(preview?.textContent).toContain("First prompt");
    expect(preview?.textContent).toContain("First answer");
    expect(markButtons[0]?.style.getPropertyValue("--mm-scale")).toBe("1");
    expect(markButtons[1]?.style.getPropertyValue("--mm-scale")).toBe("0.667");
    expect(markButtons[2]?.style.getPropertyValue("--mm-scale")).toBe("0.417");

    // Clicking mark jumps to that turn.
    markButtons[2]?.click();
    expect(onJump).toHaveBeenLastCalledWith(sampleMarks[2]);

    // Prev/Next buttons step relative to current in-view mark (t2 -> t1 / t3).
    target.querySelector<HTMLButtonElement>('[data-testid="minimap-prev"]')?.click();
    expect(onJump).toHaveBeenLastCalledWith(sampleMarks[0]);
    target.querySelector<HTMLButtonElement>('[data-testid="minimap-next"]')?.click();
    expect(onJump).toHaveBeenLastCalledWith(sampleMarks[2]);

    // ArrowDown / End / Home keyboard navigation.
    markButtons[0]?.focus();
    nav?.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    expect(document.activeElement).toBe(markButtons[1]);
    nav?.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
    expect(document.activeElement).toBe(markButtons[2]);
    nav?.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }));
    expect(document.activeElement).toBe(markButtons[0]);

    unmount(comp);
  });

  it("hides cleanly when gutterWidth is below 28px", () => {
    const comp = mount(FeedMinimap, {
      target,
      props: {
        marks: sampleMarks,
        inViewTurnIds: new Set(["t1"]),
        gutterWidth: 20,
        availableHeight: 700,
        onJump: vi.fn(),
      },
    });
    flushSync();

    expect(target.querySelector('[data-testid="feed-minimap"]')).toBeNull();
    unmount(comp);
  });
});
