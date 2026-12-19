import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Stream, StreamEvent } from "../../gen/client.js";
import FeedMinimap from "../feed/FeedMinimap.svelte";
import StreamFeed from "../feed/StreamFeed.svelte";
import type { MinimapMark } from "../../lib/minimap.js";
import { ReadingStateStore } from "../../stores/readingState.svelte.js";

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

  it("hides cleanly when gutterWidth is below 28px and supports reveal mode and long-history clipping", () => {
    const hiddenComp = mount(FeedMinimap, {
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
    unmount(hiddenComp);

    const manyMarks: MinimapMark[] = Array.from({ length: 60 }, (_, idx) => ({
      turnId: `t-${idx}`,
      turnIndex: idx,
      question: `Question ${idx}`,
      answer: `Answer ${idx}`,
    }));
    const clippedComp = mount(FeedMinimap, {
      target,
      props: {
        marks: manyMarks,
        inViewTurnIds: new Set(["t-30"]),
        gutterWidth: 36,
        availableHeight: 240,
        onJump: vi.fn(),
      },
    });
    flushSync();

    const nav = target.querySelector<HTMLElement>('[data-testid="feed-minimap"]');
    expect(nav?.getAttribute("data-mode")).toBe("reveal");
    expect(nav?.style.getPropertyValue("--map-width")).toBe("34px");
    expect(target.querySelector('[data-mm-clip="before"]')).not.toBeNull();
    expect(target.querySelector('[data-mm-clip="after"]')).not.toBeNull();
    expect(
      target.querySelectorAll('[data-testid="minimap-mark"]').length,
    ).toBeLessThan(manyMarks.length);
    unmount(clippedComp);
  });

  it("jumps across >overscan history from pinned and unpinned states inside StreamFeed without anchor snap-back or ResizeObserver churn", async () => {
    const originalResizeObserver = globalThis.ResizeObserver;
    const originalMatchMedia = window.matchMedia;
    const originalGetBCR = HTMLElement.prototype.getBoundingClientRect;
    const originalClientHeight = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      "clientHeight",
    );
    const originalClientWidth = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      "clientWidth",
    );
    const originalScrollHeight = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      "scrollHeight",
    );

    let observerConstructCount = 0;
    class CountingResizeObserver {
      constructor(_cb: ResizeObserverCallback) {
        observerConstructCount += 1;
      }
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    }

    globalThis.ResizeObserver = CountingResizeObserver as unknown as typeof ResizeObserver;
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(prefers-reduced-motion: reduce)",
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }));

    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get() {
        return 400;
      },
    });
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get() {
        return 1200;
      },
    });
    Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
      configurable: true,
      get() {
        return 25 * 240;
      },
    });

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement,
    ) {
      if (this.dataset?.testid === "stream-feed" || this.classList.contains("overflow-y-auto")) {
        return {
          top: 0,
          left: 0,
          right: 1200,
          bottom: 400,
          width: 1200,
          height: 400,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        };
      }
      if (this.classList.contains("zavod-column-shell")) {
        return {
          top: 0,
          left: 230,
          right: 970,
          bottom: 25 * 240,
          width: 740,
          height: 25 * 240,
          x: 230,
          y: 0,
          toJSON: () => ({}),
        };
      }
      if (this.dataset?.index !== undefined) {
        const idx = Number(this.dataset.index);
        const scroller = this.closest<HTMLElement>(".overflow-y-auto");
        const scrollTop = scroller?.scrollTop ?? 0;
        const top = idx * 240 - scrollTop;
        return {
          top,
          left: 230,
          right: 970,
          bottom: top + 240,
          width: 740,
          height: 240,
          x: 230,
          y: top,
          toJSON: () => ({}),
        };
      }
      const turnId = this.dataset?.turnId;
      if (turnId?.startsWith("turn-")) {
        const idx = Number(turnId.slice("turn-".length));
        const scroller = this.closest<HTMLElement>(".overflow-y-auto");
        const scrollTop = scroller?.scrollTop ?? 0;
        const top = idx * 240 - scrollTop;
        return {
          top,
          left: 230,
          right: 970,
          bottom: top + 240,
          width: 740,
          height: 240,
          x: 230,
          y: top,
          toJSON: () => ({}),
        };
      }
      return originalGetBCR.call(this);
    });

    const stream: Stream = {
      id: "sess-mm:root",
      sessionId: "sess-mm",
      role: "root",
      title: "root",
      harness: "codex",
      status: "completed",
      startedAt: "2026-12-08T10:00:00.000Z",
    };

    const events: StreamEvent[] = [];
    let seq = 1;
    for (let i = 0; i < 25; i += 1) {
      const turnId = `turn-${i}`;
      events.push(
        {
          seq: seq++,
          sessionId: stream.sessionId,
          streamId: stream.id,
          turnId,
          createdAt: "2026-12-08T10:00:00.000Z",
          payload: { kind: "turn", status: "started" },
        },
        {
          seq: seq++,
          sessionId: stream.sessionId,
          streamId: stream.id,
          turnId,
          createdAt: "2026-12-08T10:00:01.000Z",
          payload: { kind: "message", role: "user", text: `Prompt ${i}` },
        },
        {
          seq: seq++,
          sessionId: stream.sessionId,
          streamId: stream.id,
          turnId,
          createdAt: "2026-12-08T10:00:02.000Z",
          payload: { kind: "message", role: "assistant", text: `Reply ${i}` },
        },
        {
          seq: seq++,
          sessionId: stream.sessionId,
          streamId: stream.id,
          turnId,
          createdAt: "2026-12-08T10:00:03.000Z",
          payload: { kind: "turn", status: "completed" },
        },
      );
    }

    const readingState = new ReadingStateStore();
    const comp = mount(StreamFeed, {
      target,
      props: {
        nodeId: "local",
        sessionId: stream.sessionId,
        streamId: stream.id,
        streams: [stream],
        events,
        readingState,
        sessionStatus: "idle",
      },
    });

    try {
      flushSync();
      const scroller = target.querySelector<HTMLElement>(".overflow-y-auto")!;
      const marks = Array.from(
        target.querySelectorAll<HTMLButtonElement>('[data-testid="minimap-mark"]'),
      );
      expect(marks).toHaveLength(25);
      const observersAfterMount = observerConstructCount;

      // Jump 1: from pinned-to-bottom (turn 24) across >overscan up to turn 0.
      marks[0]!.click();
      flushSync();
      await tick();
      flushSync();
      expect(scroller.scrollTop).toBeLessThan(100);
      expect(scroller.querySelector('[data-turn-id="turn-0"]')).not.toBeNull();

      // Jump 2: from already-unpinned state across >overscan to turn 14 — must stay at turn 14
      // (14 * 140px estimated height when initial bottom-pinned mount skips rows 0..7).
      marks[14]!.click();
      flushSync();
      await tick();
      flushSync();
      expect(scroller.scrollTop).toBeGreaterThanOrEqual(1900);
      expect(scroller.querySelector('[data-turn-id="turn-14"]')).not.toBeNull();
      // Scroll listener / ResizeObserver must NOT be recreated when inViewTurnIds updates.
      expect(observerConstructCount).toBe(observersAfterMount);
    } finally {
      unmount(comp);
      vi.restoreAllMocks();
      globalThis.ResizeObserver = originalResizeObserver;
      window.matchMedia = originalMatchMedia;
      if (originalClientHeight) {
        Object.defineProperty(HTMLElement.prototype, "clientHeight", originalClientHeight);
      }
      if (originalClientWidth) {
        Object.defineProperty(HTMLElement.prototype, "clientWidth", originalClientWidth);
      }
      if (originalScrollHeight) {
        Object.defineProperty(HTMLElement.prototype, "scrollHeight", originalScrollHeight);
      }
    }
  });
});
