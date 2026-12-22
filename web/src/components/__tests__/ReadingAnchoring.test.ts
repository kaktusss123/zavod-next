import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { formatSessionHash } from "../../lib/sessionRoute.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import StreamFeed from "../feed/StreamFeed.svelte";
import {
  buildSixtyParagraphEvents,
  clickSessionCard,
  createConnectedTestStores,
  deliverSnapshot,
  getFeedScroll,
  installReadingGeometryMock,
  makeMultiTurnEvents,
  makeSessionSummary,
  scrollElementToOffset,
  selectTextInElement,
  settleFrames,
  type ReadingGeometryMock,
} from "./readingFixtures.js";
import { flushAll, makeSession } from "./shellFixtures.js";

describe("Reading stability on same-address metadata updates and live viewport reflow", () => {
  let host: HTMLDivElement;
  let geometry: ReadingGeometryMock;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    geometry = installReadingGeometryMock();
  });

  afterEach(() => {
    host.remove();
    window.getSelection()?.removeAllRanges();
    geometry.restore();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function getVirtualFeed() {
    flushSync();
    const feed = getFeedScroll(host);
    const content = feed.firstElementChild as HTMLElement;
    Object.defineProperty(feed, "scrollHeight", {
      get: () => parseFloat(content.style.height),
    });
    return feed;
  }

  function jumpTo(feed: HTMLElement, top: number) {
    feed.scrollTop = top;
    feed.dispatchEvent(new Event("scroll"));
    flushSync();
  }

  it("does not scroll back to unmounted turns after jumping straight to the top", async () => {
    const component = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "stream-root",
        events: makeMultiTurnEvents("s", "stream-root", 40),
        streams: [],
      },
    });
    try {
      const feed = getVirtualFeed();
      expect(feed.querySelector('[data-turn-id="turn-1"]')).toBeNull();
      const scrollTo = vi.fn();
      feed.scrollTo = scrollTo;
      jumpTo(feed, 0);
      expect(feed.querySelector('[data-turn-id="turn-1"]')).not.toBeNull();
      expect(scrollTo).not.toHaveBeenCalled();
      expect(feed.scrollTop).toBe(0);
    } finally {
      await unmount(component);
    }
  });

  it("lands on the clicked minimap turn across unmeasured tall turns without reconcileLiveAnchor yanking scroll back", async () => {
    const tallBody = Array.from(
      { length: 22 },
      (_, idx) => `Paragraph ${idx + 1} with realistic tall turn height.`,
    ).join("\n\n");
    const events = Array.from({ length: 45 }, (_, idx) => {
      const n = idx + 1;
      const baseSeq = idx * 3 + 1;
      return [
        {
          seq: baseSeq,
          sessionId: "s-mm",
          streamId: "stream-root",
          turnId: `turn-${n}`,
          createdAt: "2026-12-06T00:00:00Z",
          payload: {
            kind: "message" as const,
            role: "user" as const,
            text: `Prompt ${n}`,
            delta: false,
          },
        },
        {
          seq: baseSeq + 1,
          sessionId: "s-mm",
          streamId: "stream-root",
          turnId: `turn-${n}`,
          createdAt: "2026-12-06T00:00:01Z",
          payload: {
            kind: "message" as const,
            role: "assistant" as const,
            text: `Answer ${n}\n\n${tallBody}`,
            delta: false,
          },
        },
        {
          seq: baseSeq + 2,
          sessionId: "s-mm",
          streamId: "stream-root",
          turnId: `turn-${n}`,
          createdAt: "2026-12-06T00:00:02Z",
          payload: {
            kind: "turn" as const,
            status: "completed" as const,
          },
        },
      ];
    }).flat();

    const resize = new Map<Element, (height: number) => void>();
    const pendingInitialObservations = new Set<Element>();
    vi.stubGlobal("ResizeObserver", class {
      constructor(private callback: ResizeObserverCallback) {}
      observe(target: Element) {
        resize.set(target, (blockSize) => {
          const entry = { target, borderBoxSize: [{ blockSize }] };
          this.callback([entry as unknown as ResizeObserverEntry], this);
        });
        pendingInitialObservations.add(target);
      }
      unobserve(target: Element) {
        resize.delete(target);
        pendingInitialObservations.delete(target);
      }
      disconnect() {}
    });

    const flushInitialRowMeasures = (): void => {
      const queued = Array.from(pendingInitialObservations);
      pendingInitialObservations.clear();
      for (const target of queued) {
        if (
          !(target instanceof HTMLElement) ||
          !target.isConnected ||
          target.dataset.index === undefined
        ) {
          continue;
        }
        const height = Math.round(target.getBoundingClientRect().height);
        if (height > 0) {
          resize.get(target)?.(height);
        }
      }
    };

    const frames = new Map<number, FrameRequestCallback>();
    let nextRafId = 1;
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb: FrameRequestCallback) => {
      const id = nextRafId++;
      frames.set(id, cb);
      return id;
    });
    vi.spyOn(window, "cancelAnimationFrame").mockImplementation((id: number) => {
      frames.delete(id);
    });

    const component = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "stream-root",
        events,
        streams: [],
      },
    });

    try {
      const feed = getVirtualFeed();
      const pendingScrolls: Array<() => void> = [];
      let top = feed.scrollTop;
      Object.defineProperty(feed, "scrollTop", {
        configurable: true,
        get: () => top,
        set: (value: number) => {
          const maxTop = Math.max(0, feed.scrollHeight - feed.clientHeight);
          const next = Math.max(0, Math.min(value, maxTop));
          if (next !== top) {
            top = next;
            pendingScrolls.push(() => feed.dispatchEvent(new Event("scroll")));
          }
        },
      });
      feed.scrollTo = ((arg: ScrollToOptions | number, y?: number) => {
        const reqTop = typeof arg === "number" ? (y ?? 0) : (arg.top ?? 0);
        feed.scrollTop = reqTop;
      }) as typeof feed.scrollTo;

      // Give the feed wrapper enough width for the persistent minimap to render.
      const wrapper = host.querySelector<HTMLElement>('[data-testid="stream-feed"]')!;
      const col = feed.querySelector<HTMLElement>(".zavod-column-shell");
      vi.spyOn(wrapper, "getBoundingClientRect").mockImplementation(
        () => new DOMRect(0, 50, 1200, 700),
      );
      if (col) {
        vi.spyOn(col, "getBoundingClientRect").mockImplementation(
          () => new DOMRect(120, 50, 960, 700),
        );
      }
      resize.get(wrapper)?.(700);
      flushSync();

      const marks = Array.from(
        host.querySelectorAll<HTMLButtonElement>('[data-testid="minimap-mark"]'),
      );
      const targetMark = marks.find((m) => m.dataset.entryId === "turn-10");
      expect(targetMark).toBeDefined();

      frames.clear();
      pendingScrolls.length = 0;
      flushInitialRowMeasures();
      flushSync();
      const initialHeight = feed.scrollHeight;
      targetMark!.click();
      flushSync();

      let ts = 1000;
      for (let step = 0; step < 80 && frames.size > 0; step += 1) {
        flushInitialRowMeasures();
        flushSync();
        while (pendingScrolls.length > 0) {
          pendingScrolls.shift()!();
        }
        const next = frames.entries().next();
        if (next.done) break;
        const [id, cb] = next.value;
        frames.delete(id);
        cb(ts);
        flushSync();
        ts += 24;
      }
      flushInitialRowMeasures();
      flushSync();
      while (pendingScrolls.length > 0) {
        pendingScrolls.shift()!();
      }
      await tick();
      flushSync();

      // Confirm intermediate unmeasured rows actually reported real heights
      // (>1200px vs 140px estimate) via ResizeObserver during the jump, and
      // finalizeJump updated in-view minimap highlights.
      expect(feed.scrollHeight).toBeGreaterThan(initialHeight + 10_000);
      expect(targetMark!.dataset.inView).toBe("true");

      const turn10 = feed.querySelector<HTMLElement>('[data-turn-id="turn-10"]');
      expect(turn10).not.toBeNull();
      const turn10Offset =
        turn10!.getBoundingClientRect().top - feed.getBoundingClientRect().top;
      expect(Math.abs(turn10Offset - 12)).toBeLessThanOrEqual(4);

      // Post-jump reading anchoring (#139) still holds: resizing an earlier turn
      // strictly above the viewport keeps turn-10 steady in place.
      const earlierRow = feed.querySelector<HTMLElement>('[data-index="7"]');
      expect(earlierRow).not.toBeNull();
      const prevHeight = earlierRow!.getBoundingClientRect().height;
      resize.get(earlierRow!)?.(prevHeight + 240);
      flushSync();
      const afterResizeOffset =
        turn10!.getBoundingClientRect().top - feed.getBoundingClientRect().top;
      expect(Math.abs(afterResizeOffset - turn10Offset)).toBeLessThanOrEqual(2);
    } finally {
      await unmount(component);
    }
  });

  it.each([8, 40])("keeps the visible turn steady when an earlier row resizes in a feed of %i turns", async (count) => {
    const resize = new Map<Element, (height: number) => void>();
    vi.stubGlobal("ResizeObserver", class {
      constructor(private callback: ResizeObserverCallback) {}
      observe(target: Element) {
        resize.set(target, (blockSize) => {
          const entry = { target, borderBoxSize: [{ blockSize }] };
          this.callback([entry as unknown as ResizeObserverEntry], this);
        });
      }
      unobserve(target: Element) { resize.delete(target); }
      disconnect() {}
    });
    const component = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "stream-root",
        events: makeMultiTurnEvents("s", "stream-root", count),
        streams: [],
        isPhone: true,
      },
    });
    try {
      const feed = getVirtualFeed();
      const target = () => feed.querySelector<HTMLElement>('[data-turn-id="turn-5"]')!;
      const earlierRow = () => feed.querySelector<HTMLElement>('[data-index="2"]')!;
      if (count === 40) {
        // Measure the row before it leaves the virtual range.
        jumpTo(feed, 0);
        const row = earlierRow();
        resize.get(row)!(row.getBoundingClientRect().height);
        flushSync();
        const top = target().getBoundingClientRect().top - feed.getBoundingClientRect().top;
        jumpTo(feed, feed.scrollHeight - feed.clientHeight);
        expect(target()).toBeNull();
        jumpTo(feed, top + 20);
      } else {
        scrollElementToOffset(feed, target(), -20);
        flushSync();
      }
      const turn = target();
      const above = earlierRow();
      const offset = () =>
        turn.getBoundingClientRect().top - feed.getBoundingClientRect().top;
      expect(offset()).toBe(-20);
      // A remounted visualization first shows a loader, then the frame and its measured content.
      const initialHeight = feed.scrollHeight;
      const rowHeight = above.getBoundingClientRect().height;
      for (const height of [120, 360, 540]) {
        resize.get(above)!(height);
        flushSync();
        expect(feed.scrollHeight).toBe(initialHeight - rowHeight + height);
        expect(offset()).toBe(-20);
      }
      scrollElementToOffset(feed, turn, 30);
      flushSync();
      expect(offset()).toBe(30);
    } finally {
      await unmount(component);
    }
  });

  it("keeps unpinned state, button, selection, focus, and exact -12.59px offset when archiving an open remote task and returning at narrower width", async () => {
    const stores = createConnectedTestStores();
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-remote": {
        nodeId: "node-remote",
        name: "home-vm",
        role: "node",
        state: "online",
        nodeEpoch: "epoch-r1",
        capabilities: [],
      },
    };
    stores.shell.sessionsByNode = {
      "node-local": [
        makeSessionSummary({
          id: "sess-local",
          nodeId: "node-local",
          title: "Local task",
        }),
      ],
      "node-remote": [
        makeSessionSummary({
          id: "sess-remote",
          nodeId: "node-remote",
          title: "Completed remote task",
          updatedAt: "2026-12-06T00:02:00Z",
        }),
      ],
    };

    const remoteEvents = buildSixtyParagraphEvents("sess-remote");
    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-remote", "sess-remote"),
    );

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-remote",
        sessionId: "sess-remote",
        title: "Completed remote task",
        nodeEpoch: "epoch-r1",
        events: remoteEvents,
      });
      await settleFrames();

      const feedScroll = getFeedScroll(host);
      const p27 = Array.from(host.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("marker27."),
      )!;
      expect(p27).toBeDefined();

      // Scroll up so paragraph 27 sits at -12.59px from the top edge
      const desiredOffset = -12.59;
      scrollElementToOffset(feedScroll, p27, desiredOffset);
      await settleFrames();

      expect(
        p27.getBoundingClientRect().top -
          feedScroll.getBoundingClientRect().top,
      ).toBeCloseTo(desiredOffset, 1);
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();
      const scrollBeforeArchive = feedScroll.scrollTop;

      // Focus feed and select a token inside paragraph 27
      feedScroll.focus();
      selectTextInElement(p27, "marker27");
      expect(window.getSelection()?.toString()).toBe("marker27");

      // Archive the currently open remote task + emit metadata/status update at the same address
      const archivedAt = "2026-12-06T00:05:00Z";
      stores.session.handleFrame({
        type: "session.events",
        subId: stores.session.activeSubId!,
        nodeId: "node-remote",
        sessionId: "sess-remote",
        nodeEpoch: "epoch-r1",
        events: [
          {
            seq: 4,
            sessionId: "sess-remote",
            streamId: "stream-root",
            createdAt: archivedAt,
            payload: {
              kind: "session",
              action: "updated",
              session: makeSession({
                id: "sess-remote",
                title: "Completed remote task",
                archivedAt,
              }),
            },
          },
        ],
      });
      stores.shell.sessionsByNode = {
        ...stores.shell.sessionsByNode,
        "node-remote": [
          {
            ...stores.shell.sessionsByNode["node-remote"][0],
            archivedAt,
          },
        ],
      };
      await settleFrames();

      // Must stay unpinned, keep button visible, keep scrollTop, selection, and focus intact
      expect(feedScroll.scrollTop).toBe(scrollBeforeArchive);
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();
      expect(window.getSelection()?.toString()).toBe("marker27");
      expect(document.activeElement).toBe(feedScroll);

      // Navigate away to local task
      clickSessionCard(host, "node-local", "sess-local");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-local",
        title: "Local task",
        nodeEpoch: "epoch-1",
        events: buildSixtyParagraphEvents("sess-local").slice(0, 1),
      });
      await settleFrames();

      // Narrow viewport to 1180 while away
      geometry.setViewportWidthScale(1.43);
      layout.setViewportWidth(1180);
      await flushAll();

      // Return to the archived remote task via browser navigation
      window.history.replaceState(
        null,
        "",
        formatSessionHash("node-remote", "sess-remote"),
      );
      window.dispatchEvent(new PopStateEvent("popstate"));
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-remote",
        sessionId: "sess-remote",
        title: "Completed remote task",
        nodeEpoch: "epoch-r1",
        archivedAt,
        events: remoteEvents,
      });
      await settleFrames(10);

      const restoredScroll = getFeedScroll(host);
      const restoredP27 = Array.from(host.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("marker27."),
      )!;
      expect(restoredP27).toBeDefined();

      // Paragraph 27 returns to -12.59px with both focus and text selection intact
      const restoredOffset =
        restoredP27.getBoundingClientRect().top -
        restoredScroll.getBoundingClientRect().top;
      expect(Math.abs(restoredOffset - desiredOffset)).toBeLessThanOrEqual(1.5);
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();
      expect(document.activeElement).toBe(restoredScroll);
      expect(window.getSelection()?.toString()).toBe("marker27");
    } finally {
      unmount(component);
    }
  });

  it("holds the visible paragraph in place across live width narrowing, stepped panel animation, and height growth without breaking manual scroll or follow-bottom", async () => {
    const stores = createConnectedTestStores();
    const events = buildSixtyParagraphEvents("sess-1");
    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-local", "sess-1"),
    );

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Long task",
        nodeEpoch: "epoch-1",
        events,
      });
      await settleFrames();

      const feedScroll = getFeedScroll(host);
      const p27 = Array.from(host.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("marker27."),
      )!;
      expect(p27).toBeDefined();

      // Scroll up to paragraph 27 at -12.59px without any selection or navigation
      const desiredOffset = -12.59;
      scrollElementToOffset(feedScroll, p27, desiredOffset);
      await settleFrames();

      const scrollAt1365 = feedScroll.scrollTop;
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();

      // Narrow open task window from 1365 to 1180 -> scrollTop compensates so p27 stays at -12.59px
      geometry.setViewportWidthScale(1.43);
      layout.setViewportWidth(1180);
      window.dispatchEvent(new Event("resize"));
      await settleFrames();

      expect(feedScroll.scrollTop).toBeGreaterThan(scrollAt1365 + 400);
      expect(
        Math.abs(
          p27.getBoundingClientRect().top -
            feedScroll.getBoundingClientRect().top -
            desiredOffset,
        ),
      ).toBeLessThanOrEqual(1.5);
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).not.toBeNull();

      // Stepped panel animation (5 intermediate width steps) must not accumulate drift
      for (const scale of [1.35, 1.28, 1.2, 1.12, 1.05]) {
        geometry.setViewportWidthScale(scale);
        window.dispatchEvent(new Event("resize"));
        await settleFrames(2);
        const stepOffset =
          p27.getBoundingClientRect().top -
          feedScroll.getBoundingClientRect().top;
        expect(Math.abs(stepOffset - desiredOffset)).toBeLessThanOrEqual(1.5);
      }

      // Dynamic height growth above paragraph 27 preserves the same -12.59px anchor
      geometry.setExtraHeaderHeight(180);
      window.dispatchEvent(new Event("resize"));
      await settleFrames(2);
      expect(
        Math.abs(
          p27.getBoundingClientRect().top -
            feedScroll.getBoundingClientRect().top -
            desiredOffset,
        ),
      ).toBeLessThanOrEqual(1.5);

      // Manual scroll updates the live anchor to paragraph 10 and does not fight the user
      const p10 = Array.from(host.querySelectorAll("p")).find((p) =>
        p.textContent?.includes("marker10."),
      )!;
      scrollElementToOffset(feedScroll, p10, 0);
      await settleFrames();

      geometry.setViewportWidthScale(1.3);
      window.dispatchEvent(new Event("resize"));
      await settleFrames();
      expect(
        Math.abs(
          p10.getBoundingClientRect().top -
            feedScroll.getBoundingClientRect().top,
        ),
      ).toBeLessThanOrEqual(1.5);

      // Clicking "К свежему тексту" re-pins and lets width reflow keep following bottom
      host
        .querySelector<HTMLButtonElement>(
          'button[aria-label="К свежему тексту"]',
        )!
        .click();
      await settleFrames();
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).toBeNull();

      geometry.setViewportWidthScale(1.45);
      window.dispatchEvent(new Event("resize"));
      await settleFrames();
      expect(
        host.querySelector('button[aria-label="К свежему тексту"]'),
      ).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps feed keyboard-focusable without hiding outline, preserves non-overlapping segment geometry, and does not steal new user focus during restore", async () => {
    const stores = createConnectedTestStores();
    stores.shell.sessionsByNode["node-local"] = [
      ...stores.shell.sessionsByNode["node-local"],
      makeSessionSummary({
        id: "sess-2",
        nodeId: "node-local",
        title: "Second task",
      }),
    ];

    const events = makeMultiTurnEvents("sess-1", "stream-root", 3, {
      includeActionTurnNumber: 1,
      anchorTurnNumber: 1,
    });
    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-local", "sess-1"),
    );

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Focus task",
        nodeEpoch: "epoch-1",
        events,
      });
      await settleFrames();

      const feedScroll = getFeedScroll(host);
      // Scrollable feed stays in the sequential Tab order and never suppresses its focus ring
      expect(feedScroll.tabIndex).toBe(0);
      expect(feedScroll.getAttribute("tabindex")).toBe("0");
      expect(feedScroll.classList.contains("focus:outline-none")).toBe(false);

      feedScroll.focus();
      expect(document.activeElement).toBe(feedScroll);

      // Verify non-overlapping ranges across user message, action group, and assistant paragraphs
      const turn1 = host.querySelector<HTMLElement>('[data-turn-id="turn-1"]')!;
      turn1
        .querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')
        ?.click();
      await flushAll();
      const userSeg = turn1.querySelector<HTMLElement>(
        '[data-segment-kind="user_message"]',
      )!;
      const userBody = userSeg.querySelector<HTMLElement>("[data-message-body]")!;
      const actionSeg = turn1.querySelector<HTMLElement>(
        '[data-segment-kind="action_group"]',
      )!;
      const actionToggle = actionSeg.querySelector<HTMLElement>(
        "[data-action-group-toggle]",
      )!;
      const assistantSeg = turn1.querySelector<HTMLElement>(
        '[data-segment-kind="assistant_message"]',
      )!;
      const paragraphs = Array.from(assistantSeg.querySelectorAll<HTMLElement>("p"));
      expect(paragraphs.length).toBe(3);

      const userSegRect = userSeg.getBoundingClientRect();
      const userBodyRect = userBody.getBoundingClientRect();
      const actionSegRect = actionSeg.getBoundingClientRect();
      const actionToggleRect = actionToggle.getBoundingClientRect();
      const assistantSegRect = assistantSeg.getBoundingClientRect();

      expect(userBodyRect.top).toBeGreaterThanOrEqual(userSegRect.top);
      expect(userBodyRect.bottom).toBeLessThanOrEqual(userSegRect.bottom);
      expect(userSegRect.bottom).toBeLessThan(actionSegRect.top);
      expect(actionToggleRect.top).toBeGreaterThanOrEqual(actionSegRect.top);
      expect(actionToggleRect.bottom).toBeLessThanOrEqual(actionSegRect.bottom);
      expect(actionSegRect.bottom).toBeLessThan(assistantSegRect.top);
      expect(paragraphs[0].getBoundingClientRect().bottom).toBeLessThan(
        paragraphs[1].getBoundingClientRect().top,
      );
      expect(paragraphs[1].getBoundingClientRect().bottom).toBeLessThan(
        paragraphs[2].getBoundingClientRect().top,
      );

      // Select text while feed is focused, navigate away, then move focus to composer before return settles
      scrollElementToOffset(feedScroll, paragraphs[1], 10);
      await settleFrames();
      feedScroll.focus();
      selectTextInElement(paragraphs[1], "anchor38");

      clickSessionCard(host, "node-local", "sess-2");
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-2",
        title: "Second task",
        nodeEpoch: "epoch-1",
        events: makeMultiTurnEvents("sess-2", "stream-root", 1),
      });
      await settleFrames();

      const composerBeforeWait = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(composerBeforeWait).not.toBeNull();
      const submitInputSpy = vi.spyOn(stores.composer, "submitInput");

      clickSessionCard(host, "node-local", "sess-1");
      await flushAll();

      // Same physical textarea stays mounted while sess-1 snapshot is loading,
      // stays read-only with an honest Russian placeholder, and blocks invalid sends
      const composerWhileLoading = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(composerWhileLoading).toBe(composerBeforeWait);
      expect(composerWhileLoading.readOnly).toBe(true);
      expect(composerWhileLoading.placeholder).not.toContain("You can edit your draft");
      expect(composerWhileLoading.placeholder).toContain("Загрузка сессии");
      const sendBtnWhileLoading = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Отправить сообщение"]',
      )!;
      expect(sendBtnWhileLoading.disabled).toBe(true);
      composerWhileLoading.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }),
      );
      expect(submitInputSpy).not.toHaveBeenCalled();

      // Deliver snapshot and mount DOM synchronously before deferred frame restore settles
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Focus task",
        nodeEpoch: "epoch-1",
        events,
      });
      flushSync();

      const returnedFeed = getFeedScroll(host);
      expect(document.activeElement).not.toBe(returnedFeed);

      // User explicitly focuses the persistent composer and sets a new selection range
      // while multi-frame reading restoration is still pending
      const composer = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(composer).toBe(composerBeforeWait);
      expect(composer.readOnly).toBe(false);
      composer.focus();
      composer.value = "Draft reply";
      composer.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      composer.setSelectionRange(6, 11);
      expect(document.activeElement).toBe(composer);
      expect(composer.selectionStart).toBe(6);
      expect(composer.selectionEnd).toBe(11);

      await settleFrames(8);

      // Deferred restoration must NOT steal focus from composer, change the user's
      // selection range, or reinstate the previous feed selection
      expect(document.activeElement).toBe(composer);
      expect(composer.value).toBe("Draft reply");
      expect(composer.selectionStart).toBe(6);
      expect(composer.selectionEnd).toBe(11);
      const sel = window.getSelection();
      const selectionInsideReturnedFeed =
        sel !== null &&
        sel.rangeCount > 0 &&
        !sel.isCollapsed &&
        returnedFeed.contains(sel.getRangeAt(0).startContainer);
      expect(selectionInsideReturnedFeed).toBe(false);
    } finally {
      unmount(component);
    }
  });
});
