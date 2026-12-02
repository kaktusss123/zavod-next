<script lang="ts" generics="T">
  import {
    elementScroll,
    observeElementOffset,
    observeElementRect,
    Virtualizer,
    type VirtualItem,
  } from "@tanstack/virtual-core";
  import type { Snippet } from "svelte";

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

  let virtualizer: Virtualizer<HTMLDivElement, HTMLElement> | null = null;

  function syncSnapshot(instance: Virtualizer<HTMLDivElement, HTMLElement>): void {
    virtualItems = instance.getVirtualItems();
    totalSize = instance.getTotalSize();
  }

  $effect(() => {
    const el = scrollElement;
    if (!el) return;

    const instance = new Virtualizer<HTMLDivElement, HTMLElement>({
      count: items.length,
      getScrollElement: () => el,
      estimateSize: (index) => estimateSize(index),
      getItemKey: (index) => {
        const item = items[index];
        return item !== undefined ? getItemKey(item, index) : index;
      },
      overscan,
      scrollToFn: elementScroll,
      observeElementRect,
      observeElementOffset,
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

  $effect(() => {
    const count = items.length;
    const inst = virtualizer;
    if (!inst) return;
    inst.setOptions({
      ...inst.options,
      count,
      estimateSize: (index) => estimateSize(index),
      getItemKey: (index) => {
        const item = items[index];
        return item !== undefined ? getItemKey(item, index) : index;
      },
      overscan,
    });
    inst._willUpdate();
    syncSnapshot(inst);
  });

  function measureRow(node: HTMLElement) {
    virtualizer?.measureElement(node);
    const ro = new ResizeObserver(() => {
      virtualizer?.measureElement(node);
    });
    ro.observe(node);
    return {
      destroy() {
        ro.disconnect();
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
          use:measureRow
          class="absolute top-0 left-0 w-full"
          style="transform: translateY({vItem.start}px);"
        >
          {@render row(item, vItem.index)}
        </div>
      {/if}
    {/each}
  </div>
</div>
