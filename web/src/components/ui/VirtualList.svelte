<script lang="ts" generics="T">
  import {
    elementScroll,
    observeElementOffset,
    observeElementRect,
    Virtualizer,
    type VirtualItem,
  } from "@tanstack/virtual-core";
  import { untrack, type Snippet } from "svelte";

  interface Props {
    items: readonly T[];
    estimateSize?: (index: number) => number;
    getItemKey?: (item: T, index: number) => string | number;
    overscan?: number;
    class?: string;
    contentClass?: string;
    row: Snippet<[T, number]>;
  }

  let {
    items,
    estimateSize = () => 96,
    getItemKey = (_item: T, index: number) => index,
    overscan = 6,
    class: className = "",
    contentClass = "",
    row,
  }: Props = $props();

  let scrollElement = $state<HTMLDivElement | null>(null);
  let virtualItems = $state<VirtualItem[]>([]);
  let totalSize = $state(0);

  let virtualizer = $state.raw<Virtualizer<HTMLDivElement, HTMLElement> | null>(null);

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

  interface MeasureRowParams {
    index: number;
    instance: Virtualizer<HTMLDivElement, HTMLElement> | null;
  }

  function measureRow(node: HTMLElement, params: MeasureRowParams) {
    let current = params;
    node.dataset.index = String(current.index);
    current.instance?.measureElement(node);

    const ro =
      typeof ResizeObserver !== "undefined"
        ? new ResizeObserver(() => {
            node.dataset.index = String(current.index);
            current.instance?.measureElement(node);
          })
        : null;
    ro?.observe(node);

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
        ro?.disconnect();
        current.instance?.measureElement(null);
      },
    };
  }
</script>

<div bind:this={scrollElement} class="overflow-y-auto {className}">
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
