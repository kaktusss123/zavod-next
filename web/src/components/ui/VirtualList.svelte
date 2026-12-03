<script lang="ts" generics="T">
  import {
    elementScroll,
    observeElementOffset,
    observeElementRect,
    Virtualizer,
    type VirtualItem,
  } from "@tanstack/virtual-core";
  import { ArrowDown } from "lucide-svelte";
  import { untrack, type Snippet } from "svelte";

  interface Props {
    items: readonly T[];
    estimateSize?: (index: number) => number;
    getItemKey?: (item: T, index: number) => string | number;
    overscan?: number;
    followBottom?: boolean;
    class?: string;
    contentClass?: string;
    row: Snippet<[T, number]>;
  }

  let {
    items,
    estimateSize = () => 96,
    getItemKey = (_item: T, index: number) => index,
    overscan = 6,
    followBottom = false,
    class: className = "",
    contentClass = "",
    row,
  }: Props = $props();

  let scrollElement = $state<HTMLDivElement | null>(null);
  let virtualItems = $state.raw<VirtualItem[]>([]);
  let totalSize = $state(0);
  let pinnedToBottom = $state(true);

  let virtualizer = $state.raw<Virtualizer<HTMLDivElement, HTMLElement> | null>(null);
  let prevTotalSize = 0;
  let prevItemsLength = 0;
  let jumpingToBottom = false;
  let lastScrollTop = 0;
  let jumpTimer: ReturnType<typeof setTimeout> | null = null;
  let followRafId: number | null = null;

  function clearJumpTimer(): void {
    if (jumpTimer !== null) {
      clearTimeout(jumpTimer);
      jumpTimer = null;
    }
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
    const targetTop = Math.max(el.scrollHeight, totalSize);
    if (smooth && typeof el.scrollTo === "function") {
      jumpingToBottom = true;
      lastScrollTop = el.scrollTop;
      clearJumpTimer();
      jumpTimer = setTimeout(() => {
        jumpingToBottom = false;
        jumpTimer = null;
      }, 700);
      el.scrollTo({ top: targetTop, behavior: "smooth" });
    } else {
      jumpingToBottom = false;
      clearJumpTimer();
      el.scrollTop = targetTop;
      lastScrollTop = el.scrollTop;
    }
  }

  function handleScroll(): void {
    const el = scrollElement;
    if (!el || !followBottom) return;
    const currentTop = el.scrollTop;
    const contentHeight = Math.max(el.scrollHeight, totalSize);
    const distanceFromBottom = contentHeight - currentTop - el.clientHeight;
    if (jumpingToBottom) {
      if (distanceFromBottom <= 64) {
        jumpingToBottom = false;
        clearJumpTimer();
        pinnedToBottom = true;
      } else if (currentTop < lastScrollTop - 1) {
        jumpingToBottom = false;
        clearJumpTimer();
        pinnedToBottom = false;
      }
      lastScrollTop = currentTop;
      return;
    }
    if (pinnedToBottom) {
      if (currentTop < lastScrollTop - 1 && distanceFromBottom > 64) {
        pinnedToBottom = false;
      }
    } else if (distanceFromBottom <= 64) {
      pinnedToBottom = true;
    }
    lastScrollTop = currentTop;
  }

  function handleJumpToBottom(): void {
    pinnedToBottom = true;
    scrollToBottom(true);
  }

  function syncSnapshot(instance: Virtualizer<HTMLDivElement, HTMLElement>): void {
    virtualItems = instance.getVirtualItems();
    totalSize = instance.getTotalSize();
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
    const el = scrollElement;
    if (!el) return;

    return untrack(() => {
      const initialItems = items;
      const initialEstimateSize = estimateSize;
      const initialGetItemKey = getItemKey;
      const initialOverscan = overscan;

      const instance = new Virtualizer<HTMLDivElement, HTMLElement>({
        count: initialItems.length,
        getScrollElement: () => el,
        estimateSize: (index) => initialEstimateSize(index),
        getItemKey: (index) => {
          const item = initialItems[index];
          return item !== undefined ? initialGetItemKey(item, index) : index;
        },
        overscan: initialOverscan,
        scrollToFn: elementScroll,
        observeElementRect,
        observeElementOffset,
        measureElement: measureItemElement,
        onChange: (inst) => {
          syncSnapshot(inst);
        },
      });

      virtualizer = instance;
      const cleanup = instance._didMount();
      instance._willUpdate();
      syncSnapshot(instance);

      return () => {
        clearJumpTimer();
        clearFollowRaf();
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
      inst.setOptions({
        ...inst.options,
        count,
        estimateSize: (index) => currentEstimateSize(index),
        getItemKey: (index) => {
          const item = currentItems[index];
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

    if (!enabled || !el) return;

    if (!pinned) {
      const contentHeight = Math.max(el.scrollHeight, size);
      if (contentHeight <= el.clientHeight + 2) {
        pinnedToBottom = true;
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
        if (followBottom && pinnedToBottom) {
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
    class="h-full overflow-y-auto {className}"
  >
    <div
      class="relative w-full {contentClass}"
      style="height: {totalSize}px;"
    >
      {#each virtualItems as vItem (vItem.key)}
        {@const item = items[vItem.index]}
        {#if item !== undefined}
          <div
            data-index={vItem.index}
            use:measureRow={{ index: vItem.index, instance: virtualizer }}
            class="absolute top-0 left-0 w-full"
            style="transform: translateY({vItem.start}px);"
          >
            {@render row(item, vItem.index)}
          </div>
        {/if}
      {/each}
    </div>
  </div>

  {#if followBottom && !pinnedToBottom && items.length > 0}
    <button
      type="button"
      onclick={handleJumpToBottom}
      aria-label="Jump to bottom"
      class="absolute right-5 bottom-4 z-10 inline-flex items-center gap-1.5 rounded-full border border-border-default bg-bg-panel/95 px-3 py-1.5 text-xs font-medium text-text-primary shadow-md backdrop-blur transition-colors hover:border-border-strong hover:bg-bg-hover cursor-pointer"
    >
      <ArrowDown class="h-3.5 w-3.5" />
      <span>Jump to bottom</span>
    </button>
  {/if}
</div>
