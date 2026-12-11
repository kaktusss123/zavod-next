const FEED_TOP_PX = 50;
const VIEWPORT_HEIGHT_PX = 700;
const BASE_VIEWPORT_WIDTH_PX = 800;
const TURN_PADDING_TOP_PX = 12;
const SEGMENT_GAP_PX = 12;
const USER_SEGMENT_BASE_HEIGHT_PX = 48;
const ACTION_TOGGLE_HEIGHT_PX = 28;
const ACTION_ITEM_HEIGHT_PX = 36;
const ACTION_ITEM_GAP_PX = 6;
const MARKDOWN_BLOCK_BASE_HEIGHT_PX = 48;
const MARKDOWN_BLOCK_BASE_STRIDE_PX = 56;
const MIN_TURN_BASE_HEIGHT_PX = 240;

interface UserSegmentLayout {
  readonly kind: "user_message";
  readonly seg: HTMLElement;
  readonly top: number;
  readonly bottom: number;
  readonly bodyEl: HTMLElement | null;
  readonly bodyTop: number;
  readonly bodyBottom: number;
}

interface ActionItemRect {
  readonly el: HTMLElement;
  readonly top: number;
  readonly bottom: number;
}

interface ActionGroupLayout {
  readonly kind: "action_group";
  readonly seg: HTMLElement;
  readonly top: number;
  readonly bottom: number;
  readonly toggleEl: HTMLElement | null;
  readonly toggleTop: number;
  readonly toggleBottom: number;
  readonly items: readonly ActionItemRect[];
}

interface AssistantSegmentLayout {
  readonly kind: "assistant_message";
  readonly seg: HTMLElement;
  readonly top: number;
  readonly bottom: number;
  readonly markdown: HTMLElement | null;
  readonly blocks: readonly HTMLElement[];
  readonly blockHeight: number;
  readonly blockStride: number;
}

type SegmentLayout =
  | UserSegmentLayout
  | ActionGroupLayout
  | AssistantSegmentLayout;

interface TurnLayout {
  readonly segments: readonly SegmentLayout[];
  readonly contentEnd: number;
  readonly turnHeight: number;
}

export interface ReadingGeometryMock {
  setViewportWidthScale(scale: number): void;
  setExtraHeaderHeight(px: number): void;
  restore(): void;
}

function makeDomRect(top: number, height: number, width: number): DOMRect {
  const safeHeight = Math.max(0, height);
  return {
    top,
    bottom: top + safeHeight,
    left: 0,
    right: width,
    width,
    height: safeHeight,
    x: 0,
    y: top,
    toJSON: () => ({}),
  };
}

function layoutTurn(
  turnEl: HTMLElement,
  viewportWidthScale: number,
  extraHeaderHeightPx: number,
): TurnLayout {
  const directSegments = Array.from(
    turnEl.querySelectorAll<HTMLElement>("[data-segment-id]"),
  ).filter((seg) => seg.closest("[data-turn-id]") === turnEl);

  const segments: SegmentLayout[] = [];
  let cursor = TURN_PADDING_TOP_PX + extraHeaderHeightPx;

  for (const seg of directSegments) {
    const segTop = cursor;
    const kind = seg.dataset.segmentKind;

    if (kind === "user_message") {
      const segHeight = Math.round(
        USER_SEGMENT_BASE_HEIGHT_PX * viewportWidthScale,
      );
      const segBottom = segTop + segHeight;
      const bodyTop = segTop + 20;
      const bodyBottom = Math.min(
        segBottom - 4,
        bodyTop + Math.max(20, segHeight - 24),
      );
      segments.push({
        kind: "user_message",
        seg,
        top: segTop,
        bottom: segBottom,
        bodyEl: seg.querySelector<HTMLElement>("[data-message-body]"),
        bodyTop,
        bodyBottom,
      });
      cursor = segBottom + SEGMENT_GAP_PX;
      continue;
    }

    if (kind === "action_group") {
      const toggleEl = seg.querySelector<HTMLElement>(
        "[data-action-group-toggle]",
      );
      const toggleTop = segTop;
      const toggleBottom = segTop + ACTION_TOGGLE_HEIGHT_PX;
      const directItems = Array.from(
        seg.querySelectorAll<HTMLElement>("[data-action-id], [data-tool-call-id]"),
      ).filter((item) => item.closest("[data-segment-id]") === seg);

      const items: ActionItemRect[] = [];
      let itemCursor = toggleBottom + ACTION_ITEM_GAP_PX;
      for (const el of directItems) {
        items.push({
          el,
          top: itemCursor,
          bottom: itemCursor + ACTION_ITEM_HEIGHT_PX,
        });
        itemCursor += ACTION_ITEM_HEIGHT_PX + ACTION_ITEM_GAP_PX;
      }

      const segBottom =
        items.length > 0 ? items[items.length - 1].bottom : toggleBottom;
      segments.push({
        kind: "action_group",
        seg,
        top: segTop,
        bottom: segBottom,
        toggleEl,
        toggleTop,
        toggleBottom,
        items,
      });
      cursor = segBottom + SEGMENT_GAP_PX;
      continue;
    }

    const markdown = seg.querySelector<HTMLElement>(".markdown-body");
    const blocks = markdown
      ? Array.from(markdown.children).filter(
          (child): child is HTMLElement => child instanceof HTMLElement,
        )
      : [];
    const blockHeight = MARKDOWN_BLOCK_BASE_HEIGHT_PX * viewportWidthScale;
    const blockStride = MARKDOWN_BLOCK_BASE_STRIDE_PX * viewportWidthScale;
    const segHeight =
      blocks.length > 0
        ? (blocks.length - 1) * blockStride + blockHeight
        : Math.round(MARKDOWN_BLOCK_BASE_HEIGHT_PX * viewportWidthScale);
    const segBottom = segTop + segHeight;

    segments.push({
      kind: "assistant_message",
      seg,
      top: segTop,
      bottom: segBottom,
      markdown,
      blocks,
      blockHeight,
      blockStride,
    });
    cursor = segBottom + SEGMENT_GAP_PX;
  }

  const turnHeight = Math.max(
    Math.round(MIN_TURN_BASE_HEIGHT_PX * viewportWidthScale) +
      extraHeaderHeightPx,
    Math.round(cursor),
  );
  return { segments, contentEnd: cursor, turnHeight };
}

function resolveElementRangeInTurn(
  el: HTMLElement,
  rowEl: HTMLElement,
  turnEl: HTMLElement,
  layout: TurnLayout,
): { top: number; bottom: number } {
  if (el === rowEl || el === turnEl || el.contains(turnEl)) {
    return { top: 0, bottom: layout.turnHeight };
  }

  for (const segLayout of layout.segments) {
    if (el !== segLayout.seg && !segLayout.seg.contains(el)) {
      continue;
    }
    if (el === segLayout.seg) {
      return { top: segLayout.top, bottom: segLayout.bottom };
    }
    if (segLayout.kind === "user_message") {
      if (
        segLayout.bodyEl &&
        (el === segLayout.bodyEl || segLayout.bodyEl.contains(el))
      ) {
        return { top: segLayout.bodyTop, bottom: segLayout.bodyBottom };
      }
      return { top: segLayout.top, bottom: segLayout.bottom };
    }
    if (segLayout.kind === "action_group") {
      if (
        segLayout.toggleEl &&
        (el === segLayout.toggleEl || segLayout.toggleEl.contains(el))
      ) {
        return { top: segLayout.toggleTop, bottom: segLayout.toggleBottom };
      }
      for (const item of segLayout.items) {
        if (el === item.el || item.el.contains(el)) {
          return { top: item.top, bottom: item.bottom };
        }
      }
      return { top: segLayout.top, bottom: segLayout.bottom };
    }
    if (segLayout.markdown && el === segLayout.markdown) {
      return { top: segLayout.top, bottom: segLayout.bottom };
    }
    const blockIdx = segLayout.blocks.findIndex(
      (block) => el === block || block.contains(el),
    );
    if (blockIdx >= 0) {
      const top = segLayout.top + blockIdx * segLayout.blockStride;
      return { top, bottom: top + segLayout.blockHeight };
    }
    return { top: segLayout.top, bottom: segLayout.bottom };
  }

  return {
    top: Math.min(layout.contentEnd, layout.turnHeight),
    bottom: layout.turnHeight,
  };
}

/**
 * Installs deterministic viewport, rAF, and non-overlapping turn/segment/block
 * geometry mocks for reading-stability and navigation-return tests.
 */
export function installReadingGeometryMock(): ReadingGeometryMock {
  let viewportWidthScale = 1;
  let extraHeaderHeightPx = 0;

  const originalRaf = globalThis.requestAnimationFrame;
  const originalCancelRaf = globalThis.cancelAnimationFrame;
  globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) =>
    setTimeout(
      () => cb(performance.now()),
      0,
    ) as unknown as number) as typeof requestAnimationFrame;
  globalThis.cancelAnimationFrame = ((id: number) =>
    clearTimeout(
      id as unknown as ReturnType<typeof setTimeout>,
    )) as typeof cancelAnimationFrame;

  const originalClientHeight = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    "clientHeight",
  );
  const originalClientWidth = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    "clientWidth",
  );
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return VIEWPORT_HEIGHT_PX;
    },
  });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get() {
      return Math.round(BASE_VIEWPORT_WIDTH_PX / viewportWidthScale);
    },
  });

  const originalGetBoundingClientRect =
    HTMLElement.prototype.getBoundingClientRect;
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
    const feedScroll = this.closest<HTMLElement>(
      '[data-testid="stream-feed"] .overflow-y-auto',
    );
    const width = Math.round(BASE_VIEWPORT_WIDTH_PX / viewportWidthScale);
    if (this === feedScroll) {
      return makeDomRect(FEED_TOP_PX, VIEWPORT_HEIGHT_PX, width);
    }
    if (feedScroll && feedScroll.contains(this)) {
      const rowEl = this.closest<HTMLElement>("[data-index]");
      if (!rowEl) {
        return originalGetBoundingClientRect.call(this);
      }
      const topMatch = /^(-?\d+(?:\.\d+)?)px$/.exec(rowEl.style.top);
      const transformMatch = /translateY\((-?\d+(?:\.\d+)?)px\)/.exec(
        rowEl.style.transform,
      );
      const rowStart = topMatch
        ? Number(topMatch[1])
        : transformMatch
          ? Number(transformMatch[1])
          : 0;
      const turnEl = rowEl.querySelector<HTMLElement>("[data-turn-id]");
      if (!turnEl) {
        const fallbackHeight = Math.round(140 * viewportWidthScale);
        return makeDomRect(
          FEED_TOP_PX + rowStart - feedScroll.scrollTop,
          fallbackHeight,
          width,
        );
      }
      const turnLayout = layoutTurn(
        turnEl,
        viewportWidthScale,
        extraHeaderHeightPx,
      );
      const range = resolveElementRangeInTurn(this, rowEl, turnEl, turnLayout);
      const top = FEED_TOP_PX + rowStart + range.top - feedScroll.scrollTop;
      return makeDomRect(top, range.bottom - range.top, width);
    }

    return originalGetBoundingClientRect.call(this);
  };

  return {
    setViewportWidthScale(scale: number): void {
      viewportWidthScale = scale;
    },
    setExtraHeaderHeight(px: number): void {
      extraHeaderHeightPx = px;
    },
    restore(): void {
      HTMLElement.prototype.getBoundingClientRect =
        originalGetBoundingClientRect;
      if (originalClientHeight) {
        Object.defineProperty(
          HTMLElement.prototype,
          "clientHeight",
          originalClientHeight,
        );
      }
      if (originalClientWidth) {
        Object.defineProperty(
          HTMLElement.prototype,
          "clientWidth",
          originalClientWidth,
        );
      }
      if (originalRaf) {
        globalThis.requestAnimationFrame = originalRaf;
      }
      if (originalCancelRaf) {
        globalThis.cancelAnimationFrame = originalCancelRaf;
      }
    },
  };
}
