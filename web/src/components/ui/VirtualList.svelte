<script lang="ts" generics="T">
  import {
    elementScroll,
    observeElementOffset,
    observeElementRect,
    Virtualizer,
    type VirtualItem,
  } from "@tanstack/virtual-core";
  import { untrack, type Snippet } from "svelte";
  import { computeSmoothScrollDurationMs } from "../../lib/minimap.js";
  import Icon from "./Icon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    items: readonly T[];
    estimateSize?: (index: number) => number;
    getItemKey?: (item: T, index: number) => string | number;
    overscan?: number;
    followBottom?: boolean;
    initialPinnedToBottom?: boolean;
    isPhone?: boolean;
    class?: string;
    contentClass?: string;
    onPinnedChange?: (pinned: boolean) => void;
    onScrollElementChange?: (el: HTMLDivElement | null) => void;
    onVisibleItemsChange?: () => void;
    onLayoutChange?: () => void;
    onUserScroll?: () => void;
    row: Snippet<[T, number]>;
  }

  let {
    items,
    estimateSize = () => 96,
    getItemKey = (_item: T, index: number) => index,
    overscan = 6,
    followBottom = false,
    initialPinnedToBottom = true,
    isPhone = false,
    class: className = "",
    contentClass = "",
    onPinnedChange,
    onScrollElementChange,
    onVisibleItemsChange,
    onLayoutChange,
    onUserScroll,
    row,
  }: Props = $props();

  let scrollElement = $state<HTMLDivElement | null>(null);
  let virtualItems = $state.raw<VirtualItem[]>([]);
  let totalSize = $state(0);
  let pinnedToBottom = $state(untrack(() => initialPinnedToBottom));

  // Virtualizer updates in an effect after `items` changes, so during the
  // transitional render a virtual item's index can temporarily point to a
  // shifted or removed row; scan by strict key match only on mismatch.
  function resolveItemIndex(vItem: VirtualItem): number {
    const direct = items[vItem.index];
    if (direct !== undefined && getItemKey(direct, vItem.index) === vItem.key) {
      return vItem.index;
    }
    return items.findIndex((item, idx) => getItemKey(item, idx) === vItem.key);
  }

  const MAX_SMOOTH_SETTLE_FRAMES = 16;
  const SMOOTH_SETTLE_TOLERANCE_PX = 1.5;

  let virtualizer = $state.raw<Virtualizer<HTMLDivElement, HTMLElement> | null>(null);
  let prevTotalSize = 0;
  let prevItemsLength = 0;
  let restoring = false;
  let programmaticScroll = false;
  const bottomTolerance = 64;
  let smoothScrolling = false;
  let smoothScrollVirtualizer: Virtualizer<HTMLDivElement, HTMLElement> | null = null;
  let lastScrollTop = 0;
  let lastClientWidth = 0;
  let lastClientHeight = 0;
  let followRafId: number | null = null;
  let smoothRafId: number | null = null;
  let removeSmoothCancelListeners: (() => void) | null = null;
  let lastVisibleKeysSig = "";

  function prefersReducedMotion(): boolean {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
      return false;
    }
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  function cancelSmoothScroll(): void {
    if (smoothRafId !== null) {
      if (typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(smoothRafId);
      }
      smoothRafId = null;
    }
    if (removeSmoothCancelListeners) {
      removeSmoothCancelListeners();
      removeSmoothCancelListeners = null;
    }
    smoothScrolling = false;
    if (smoothScrollVirtualizer) {
      smoothScrollVirtualizer.shouldAdjustScrollPositionOnItemSizeChange = undefined;
      smoothScrollVirtualizer = null;
    }
  }

  function applyProgrammaticScrollTop(top: number): void {
    const el = scrollElement;
    if (!el) return;
    const clamped = Math.max(0, top);
    programmaticScroll = true;
    try {
      el.scrollTop = clamped;
      lastClientWidth = el.clientWidth;
      lastClientHeight = el.clientHeight;
      lastScrollTop = el.scrollTop;
      el.dispatchEvent(new Event("scroll"));
    } finally {
      programmaticScroll = false;
    }
    const inst = virtualizer;
    if (inst) {
      inst._willUpdate();
      syncSnapshot(inst);
    }
  }

  function runSmoothScroll(
    getDestination: () => number,
    options?: {
      readonly isTargetReady?: () => boolean;
      readonly onDone?: () => void;
    },
  ): void {
    const el = scrollElement;
    if (!el) return;
    cancelSmoothScroll();
    const inst = virtualizer;
    inst?.cancelScroll();
    const isTargetReady = options?.isTargetReady;
    const isSettledNow = (): boolean =>
      (isTargetReady ? isTargetReady() : true) &&
      Math.abs(el.scrollTop - Math.max(0, getDestination())) <= SMOOTH_SETTLE_TOLERANCE_PX;

    const start = el.scrollTop;
    const initialTarget = Math.max(0, getDestination());
    const distance = Math.abs(initialTarget - start);
    const duration = computeSmoothScrollDurationMs(distance, prefersReducedMotion());

    if (duration === 0 || typeof requestAnimationFrame !== "function") {
      applyProgrammaticScrollTop(initialTarget);
      if (
        typeof requestAnimationFrame !== "function" ||
        !isTargetReady ||
        isSettledNow()
      ) {
        options?.onDone?.();
        return;
      }
    }

    // Keep internal virtualizer size-change scroll adjustments off during
    // animated jumps so unmeasured intermediate rows neither jerk scrollTop
    // backward nor trigger false user-scroll anchor captures.
    smoothScrolling = true;
    if (inst) {
      inst.shouldAdjustScrollPositionOnItemSizeChange = () => false;
      smoothScrollVirtualizer = inst;
    }

    const cancelOnInput = (): void => {
      cancelSmoothScroll();
      if (followBottom && el) {
        const contentHeight = Math.max(el.scrollHeight, totalSize);
        const distanceFromBottom = contentHeight - el.scrollTop - el.clientHeight;
        updatePinned(distanceFromBottom <= bottomTolerance);
      }
      onUserScroll?.();
    };

    const events = ["wheel", "pointerdown", "touchstart", "keydown"] as const;
    for (const type of events) {
      document.addEventListener(type, cancelOnInput, { capture: true, passive: true });
    }
    removeSmoothCancelListeners = () => {
      for (const type of events) {
        document.removeEventListener(type, cancelOnInput, { capture: true });
      }
    };

    const finish = (): void => {
      cancelSmoothScroll();
      options?.onDone?.();
    };

    let began: number | null = null;
    let settling = duration === 0;
    let settleFrames = 0;
    let stableFrames = 0;
    const step = (now: number): void => {
      if (!scrollElement || scrollElement !== el || !el.isConnected) {
        cancelSmoothScroll();
        return;
      }
      if (!settling) {
        if (began === null) {
          began = now;
        }
        const t = Math.min(1, Math.max(0, (now - began) / duration));
        const eased = t * t * (3 - 2 * t);
        const target = Math.max(0, getDestination());
        applyProgrammaticScrollTop(start + (target - start) * eased);
        if (t < 1) {
          smoothRafId = requestAnimationFrame(step);
          return;
        }
        if (!isTargetReady || isSettledNow()) {
          finish();
          return;
        }
        settling = true;
        smoothRafId = requestAnimationFrame(step);
        return;
      }

      const target = Math.max(0, getDestination());
      if (
        isTargetReady &&
        isTargetReady() &&
        Math.abs(el.scrollTop - target) <= SMOOTH_SETTLE_TOLERANCE_PX
      ) {
        stableFrames += 1;
        if (stableFrames >= 2) {
          finish();
          return;
        }
      } else {
        stableFrames = 0;
        applyProgrammaticScrollTop(target);
      }
      settleFrames += 1;
      if (settleFrames >= MAX_SMOOTH_SETTLE_FRAMES) {
        finish();
        return;
      }
      smoothRafId = requestAnimationFrame(step);
    };
    smoothRafId = requestAnimationFrame(step);
  }

  function updatePinned(next: boolean): void {
    if (pinnedToBottom === next) return;
    pinnedToBottom = next;
    onPinnedChange?.(next);
  }

  function clearFollowRaf(): void {
    if (followRafId !== null) {
      if (typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(followRafId);
      }
      followRafId = null;
    }
  }

  function scrollToBottom(smooth = false): void {
    const el = scrollElement;
    if (!el) return;
    const getTargetTop = () =>
      Math.max(0, Math.max(el.scrollHeight, totalSize) - el.clientHeight);
    if (smooth) {
      runSmoothScroll(getTargetTop, {
        onDone: () => updatePinned(true),
      });
    } else {
      cancelSmoothScroll();
      programmaticScroll = true;
      try {
        el.scrollTop = Math.max(el.scrollHeight, totalSize);
        lastClientHeight = el.clientHeight;
        lastScrollTop = el.scrollTop;
      } finally {
        programmaticScroll = false;
      }
    }
  }

  function handleScroll(): void {
    const el = scrollElement;
    if (!el || !followBottom) return;
    const currentTop = el.scrollTop;
    if (restoring || programmaticScroll || smoothScrolling) {
      lastScrollTop = currentTop;
      return;
    }
    const widthChanged =
      lastClientWidth > 0 && el.clientWidth !== lastClientWidth;
    const heightChanged =
      lastClientHeight > 0 && el.clientHeight !== lastClientHeight;
    if (widthChanged || heightChanged) {
      // A growing viewport and a transient content shrink can clamp the
      // offset together. Only count motion beyond the viewport delta.
      const clamp = Math.max(0, el.clientHeight - lastClientHeight);
      const movedUp = !widthChanged && pinnedToBottom && lastScrollTop - currentTop > clamp + bottomTolerance;
      lastClientWidth = el.clientWidth;
      lastClientHeight = el.clientHeight;
      onLayoutChange?.();
      if (!movedUp) {
        lastScrollTop = currentTop;
        return;
      }
    }
    // Ignore trailing native scroll events that report the exact scrollTop
    // already applied programmatically (or layout growth without user motion).
    if (Math.abs(currentTop - lastScrollTop) < 0.5) {
      return;
    }
    const contentHeight = Math.max(el.scrollHeight, totalSize);
    const distanceFromBottom = contentHeight - currentTop - el.clientHeight;
    if (pinnedToBottom) {
      // A temporary clamp can arrive after both content and viewport grow.
      // Keep the previous bottom as the anchor so small upward steps add up.
      const up = lastScrollTop - currentTop;
      if (up > 0 && up <= bottomTolerance) return;
      if (up > bottomTolerance && distanceFromBottom > bottomTolerance) {
        updatePinned(false);
      }
    } else if (distanceFromBottom <= bottomTolerance) {
      updatePinned(true);
    }
    lastScrollTop = currentTop;
    onUserScroll?.();
  }

  function handleJumpToBottom(): void {
    restoring = false;
    updatePinned(true);
    scrollToBottom(true);
  }

  function syncSnapshot(instance: Virtualizer<HTMLDivElement, HTMLElement>): void {
    const nextItems = instance.getVirtualItems();
    virtualItems = nextItems;
    totalSize = instance.getTotalSize();
    const sig = nextItems.map((item) => item.key).join("\u0000");
    if (sig !== lastVisibleKeysSig) {
      lastVisibleKeysSig = sig;
      onVisibleItemsChange?.();
    }
  }

  // The virtualizer has already compensated for measurements above the
  // viewport; reading anchors must see the new row positions after render
  // without undoing that compensation.
  $effect(() => {
    if (!virtualizer) return;
    void virtualItems;
    void totalSize;
    untrack(() => onLayoutChange?.());
  });

  export function getScrollElement(): HTMLDivElement | null {
    return scrollElement;
  }

  export function isPinnedToBottom(): boolean {
    return pinnedToBottom;
  }

  export function setPinnedToBottom(next: boolean): void {
    updatePinned(next);
  }

  export function setRestoring(active: boolean): void {
    restoring = active;
    if (active) {
      cancelSmoothScroll();
      clearFollowRaf();
    }
  }

  export function scrollToIndex(
    index: number,
    options?: { align?: "auto" | "start" | "center" | "end" },
  ): void {
    const inst = virtualizer;
    const el = scrollElement;
    if (!inst || !el) return;
    cancelSmoothScroll();
    programmaticScroll = true;
    try {
      inst.scrollToIndex(index, {
        align: options?.align ?? "start",
        behavior: "auto",
      });
      lastClientWidth = el.clientWidth;
      lastClientHeight = el.clientHeight;
      lastScrollTop = el.scrollTop;
      el.dispatchEvent(new Event("scroll"));
    } finally {
      programmaticScroll = false;
    }
    inst._willUpdate();
    syncSnapshot(inst);
  }

  export function smoothScrollToIndex(
    index: number,
    options?: {
      align?: "auto" | "start" | "center" | "end";
      targetSelector?: string;
      onDone?: () => void;
    },
  ): void {
    const inst = virtualizer;
    const el = scrollElement;
    if (!inst || !el) return;
    const align = options?.align ?? "start";
    const selector = options?.targetSelector;
    const getMaxScroll = (): number =>
      Math.max(0, Math.max(el.scrollHeight, totalSize) - el.clientHeight);
    const getTargetTop = (): number => {
      const maxScroll = getMaxScroll();
      if (selector) {
        const node = el.querySelector<HTMLElement>(selector);
        if (node) {
          const elRect = el.getBoundingClientRect();
          const nodeRect = node.getBoundingClientRect();
          const margin = Number.parseFloat(getComputedStyle(node).scrollMarginTop) || 0;
          return Math.max(
            0,
            Math.min(maxScroll, el.scrollTop + (nodeRect.top - elRect.top) - margin - 12),
          );
        }
      }
      const item = inst.measurementsCache[index];
      let raw = 0;
      if (item) {
        if (align === "center") {
          raw = item.start + (item.size - el.clientHeight) / 2;
        } else if (align === "end") {
          raw = item.end - el.clientHeight;
        } else if (align === "auto") {
          const offsetInfo = inst.getOffsetForIndex(index, align);
          raw = offsetInfo ? offsetInfo[0] : item.start;
        } else {
          raw = item.start;
        }
      } else {
        const offsetInfo = inst.getOffsetForIndex(index, align);
        raw = offsetInfo ? offsetInfo[0] : 0;
      }
      return Math.max(0, Math.min(maxScroll, raw));
    };
    const syncPinnedForTop = (top: number): void => {
      if (!followBottom) return;
      const contentHeight = Math.max(el.scrollHeight, totalSize);
      const distanceFromBottom = contentHeight - top - el.clientHeight;
      updatePinned(distanceFromBottom <= bottomTolerance);
    };
    const initialTarget = getTargetTop();
    if (followBottom) {
      const contentHeight = Math.max(el.scrollHeight, totalSize);
      if (contentHeight - initialTarget - el.clientHeight > bottomTolerance) {
        updatePinned(false);
      }
    }
    const isTargetReady =
      index >= 0 && index < items.length
        ? (): boolean =>
            selector
              ? el.querySelector(selector) !== null
              : el.querySelector(`[data-index="${index}"]`) !== null
        : undefined;
    runSmoothScroll(getTargetTop, {
      isTargetReady,
      onDone: () => {
        syncPinnedForTop(el.scrollTop);
        options?.onDone?.();
      },
    });
  }

  export function smoothScrollToTop(
    top: number,
    options?: {
      onDone?: () => void;
    },
  ): void {
    const el = scrollElement;
    if (!el) return;
    const getMaxScroll = (): number =>
      Math.max(0, Math.max(el.scrollHeight, totalSize) - el.clientHeight);
    const getTargetTop = (): number =>
      Math.max(0, Math.min(getMaxScroll(), top));
    const initialTarget = getTargetTop();
    if (followBottom) {
      const contentHeight = Math.max(el.scrollHeight, totalSize);
      if (contentHeight - initialTarget - el.clientHeight > bottomTolerance) {
        updatePinned(false);
      }
    }
    runSmoothScroll(getTargetTop, {
      onDone: () => {
        if (followBottom) {
          const contentHeight = Math.max(el.scrollHeight, totalSize);
          const distanceFromBottom = contentHeight - el.scrollTop - el.clientHeight;
          updatePinned(distanceFromBottom <= bottomTolerance);
        }
        options?.onDone?.();
      },
    });
  }

  export function setProgrammaticScrollTop(top: number): void {
    const el = scrollElement;
    if (!el) return;
    programmaticScroll = true;
    try {
      el.scrollTop = Math.max(0, top);
      lastClientWidth = el.clientWidth;
      lastClientHeight = el.clientHeight;
      lastScrollTop = el.scrollTop;
      el.dispatchEvent(new Event("scroll"));
    } finally {
      programmaticScroll = false;
    }
    const inst = virtualizer;
    if (inst) {
      inst._willUpdate();
      syncSnapshot(inst);
    }
  }

  function measureItemElement(
    element: HTMLElement,
    entry: ResizeObserverEntry | undefined,
  ): number {
    if (entry?.borderBoxSize?.[0]) {
      const size = Math.round(entry.borderBoxSize[0].blockSize);
      if (size > 0) return size;
    }
    const rectHeight = Math.round(element.getBoundingClientRect().height);
    if (rectHeight > 0) return rectHeight;
    return element.offsetHeight;
  }

  $effect(() => {
    onScrollElementChange?.(scrollElement);
  });

  $effect(() => {
    const el = scrollElement;
    if (!el || typeof ResizeObserver === "undefined") return;
    let prevHeight = el.clientHeight;
    const ro = new ResizeObserver(() => {
      const nextHeight = el.clientHeight;
      if (nextHeight !== prevHeight) {
        // A shorter draft can expose the very end without another scroll.
        // Retire the reading anchor only when the end is actually visible.
        if (followBottom && !pinnedToBottom && !restoring && !smoothScrolling &&
            prevHeight > 0 && nextHeight > prevHeight && el.scrollHeight - nextHeight - el.scrollTop <= 1) {
          lastScrollTop = el.scrollTop;
          updatePinned(true);
        }
        prevHeight = nextHeight;
        if (followBottom && pinnedToBottom) {
          // The resize callback can run before the matching scroll event.
          if (el.scrollTop < lastScrollTop - 1) handleScroll();
          if (pinnedToBottom) scrollToBottom();
        }
      }
    });
    ro.observe(el);
    return () => ro.disconnect();
  });

  $effect(() => {
    const el = scrollElement;
    if (!el) return;
    if (items.length > 0) {
      el.tabIndex = 0;
    } else {
      el.removeAttribute("tabindex");
    }
  });

  let latestItems: readonly T[] = [];
  let lastSyncedInst: Virtualizer<HTMLDivElement, HTMLElement> | null = null;
  let lastCount = -1;
  let lastStructureKey = "";
  let lastEstimateSize: ((index: number) => number) | null = null;
  let lastGetItemKey: ((item: T, index: number) => string | number) | null = null;
  let lastOverscan = -1;

  $effect(() => {
    const el = scrollElement;
    if (!el) return;

    return untrack(() => {
      const initialItems = items;
      latestItems = initialItems;
      const initialEstimateSize = estimateSize;
      const initialGetItemKey = getItemKey;
      const initialOverscan = overscan;

      let initialOffset = 0;
      if (followBottom && pinnedToBottom && initialItems.length > 0) {
        let estimatedTotal = 0;
        for (let i = 0; i < initialItems.length; i += 1) {
          estimatedTotal += initialEstimateSize(i);
        }
        initialOffset = Math.max(0, estimatedTotal - (el.clientHeight || 0));
      }

      const instance = new Virtualizer<HTMLDivElement, HTMLElement>({
        count: initialItems.length,
        getScrollElement: () => el,
        estimateSize: (index) => initialEstimateSize(index),
        getItemKey: (index) => {
          const item = latestItems[index];
          return item !== undefined ? initialGetItemKey(item, index) : index;
        },
        initialOffset,
        overscan: initialOverscan,
        scrollToFn: (offset, options, instance) => {
          const prevProgrammatic = programmaticScroll;
          programmaticScroll = true;
          try {
            elementScroll(offset, options, instance);
            lastClientWidth = el.clientWidth;
            lastClientHeight = el.clientHeight;
            lastScrollTop = el.scrollTop;
          } finally {
            programmaticScroll = prevProgrammatic;
          }
        },
        observeElementRect,
        observeElementOffset,
        measureElement: measureItemElement,
        onChange: (inst) => {
          syncSnapshot(inst);
        },
      });

      virtualizer = instance;
      lastSyncedInst = instance;
      lastCount = initialItems.length;
      lastEstimateSize = initialEstimateSize;
      lastGetItemKey = initialGetItemKey;
      lastOverscan = initialOverscan;
      lastStructureKey = initialItems
        .map((item, idx) => String(initialGetItemKey(item, idx)))
        .join("\u0000");
      lastClientWidth = el.clientWidth;
      lastClientHeight = el.clientHeight;
      let sizeObserver: ResizeObserver | null = null;
      if (typeof ResizeObserver !== "undefined") {
        sizeObserver = new ResizeObserver(() => {
          const width = el.clientWidth;
          const height = el.clientHeight;
          if (width !== lastClientWidth || height !== lastClientHeight) {
            lastClientWidth = width;
            lastClientHeight = height;
            onLayoutChange?.();
          }
        });
        sizeObserver.observe(el);
      }
      const cleanup = instance._didMount();
      instance._willUpdate();
      syncSnapshot(instance);

      return () => {
        cancelSmoothScroll();
        clearFollowRaf();
        sizeObserver?.disconnect();
        cleanup();
        if (virtualizer === instance) {
          virtualizer = null;
        }
      };
    });
  });

  $effect(() => {
    const currentItems = items;
    const count = currentItems.length;
    const currentEstimateSize = estimateSize;
    const currentGetItemKey = getItemKey;
    const currentOverscan = overscan;
    const inst = virtualizer;
    if (!inst) return;

    untrack(() => {
      latestItems = currentItems;
      let structureKey = "";
      for (let i = 0; i < count; i += 1) {
        if (i > 0) structureKey += "\u0000";
        structureKey += String(currentGetItemKey(currentItems[i], i));
      }
      if (
        inst === lastSyncedInst &&
        count === lastCount &&
        structureKey === lastStructureKey &&
        currentEstimateSize === lastEstimateSize &&
        currentGetItemKey === lastGetItemKey &&
        currentOverscan === lastOverscan
      ) {
        return;
      }
      lastSyncedInst = inst;
      lastCount = count;
      lastStructureKey = structureKey;
      lastEstimateSize = currentEstimateSize;
      lastGetItemKey = currentGetItemKey;
      lastOverscan = currentOverscan;

      inst.setOptions({
        ...inst.options,
        count,
        estimateSize: (index) => currentEstimateSize(index),
        getItemKey: (index) => {
          const item = latestItems[index];
          return item !== undefined ? currentGetItemKey(item, index) : index;
        },
        overscan: currentOverscan,
      });
      inst._willUpdate();
      syncSnapshot(inst);
    });
  });

  $effect(() => {
    const enabled = followBottom;
    const pinned = pinnedToBottom;
    const size = totalSize;
    const count = items.length;
    const el = scrollElement;

    const grew = size > prevTotalSize || count > prevItemsLength;
    prevTotalSize = size;
    prevItemsLength = count;

    if (!enabled || !el || restoring) return;

    if (!pinned) {
      const contentHeight = Math.max(el.scrollHeight, size);
      if (contentHeight <= el.clientHeight + 2) {
        updatePinned(true);
        lastScrollTop = el.scrollTop;
      }
      return;
    }

    if (!grew) return;

    untrack(() => {
      scrollToBottom(false);
    });

    if (typeof requestAnimationFrame === "function") {
      clearFollowRaf();
      followRafId = requestAnimationFrame(() => {
        followRafId = null;
        if (followBottom && pinnedToBottom && !restoring) {
          scrollToBottom(false);
        }
      });
      return () => {
        clearFollowRaf();
      };
    }
  });

  interface MeasureRowParams {
    index: number;
    instance: Virtualizer<HTMLDivElement, HTMLElement> | null;
  }

  function measureRow(node: HTMLElement, params: MeasureRowParams) {
    let current = params;
    node.dataset.index = String(current.index);
    current.instance?.measureElement(node);

    return {
      update(next: MeasureRowParams) {
        const changed =
          next.index !== current.index || next.instance !== current.instance;
        current = next;
        if (changed) {
          node.dataset.index = String(current.index);
          current.instance?.measureElement(node);
        }
      },
      destroy() {
        current.instance?.measureElement(null);
      },
    };
  }
</script>

<div class="relative h-full min-h-0">
  <div
    bind:this={scrollElement}
    onscroll={handleScroll}
    class="virtual-scroll-region h-full overflow-y-auto {className}"
  >
    <div
      class="relative w-full {contentClass}"
      style="height: {totalSize}px;"
    >
      {#each virtualItems as vItem (vItem.key)}
        {@const resolvedIndex = resolveItemIndex(vItem)}
        {@const item = resolvedIndex >= 0 ? items[resolvedIndex] : undefined}
        {#if item !== undefined}
          <div
            data-index={resolvedIndex}
            use:measureRow={{ index: resolvedIndex, instance: virtualizer }}
            class="absolute left-0 w-full"
            style="top: {vItem.start}px;"
          >
            {@render row(item, resolvedIndex)}
          </div>
        {/if}
      {/each}
    </div>
  </div>

  {#if followBottom && !pinnedToBottom && items.length > 0}
    <div class="zavod-jump-bottom-wrap">
      <Tooltip text="К свежему тексту" placement="top">
        <button
          type="button"
          data-testid="jump-to-bottom-btn"
          onclick={handleJumpToBottom}
          aria-label="К свежему тексту"
          class="zavod-latest-pill inline-flex items-center justify-center rounded-full border border-[rgba(240,236,224,0.14)] bg-[#1c1c1a]/95 text-[#ecebe6] hover:bg-[#272724] shadow-[0_4px_16px_rgba(0,0,0,0.45)] transition-colors cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-9 w-9 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
        >
          <Icon name="arrow-down" size={16} />
        </button>
      </Tooltip>
    </div>
  {/if}
</div>

<style>
  .virtual-scroll-region:focus-visible {
    outline: 1px solid var(--zavod-focus-ring);
    outline-offset: -1px;
  }

  .zavod-jump-bottom-wrap {
    position: absolute;
    bottom: 0.625rem;
    left: calc(50% - var(--zavod-float-shift, 0px));
    transform: translateX(-50%);
    z-index: 9;
  }

  .zavod-latest-pill:focus-visible {
    outline: 2px solid #efbd69;
    outline-offset: 2px;
  }
</style>
