<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, tick, type Snippet } from "svelte";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    LEFT_MAX_WIDTH,
    LEFT_MIN_WIDTH,
    RIGHT_MAX_WIDTH,
    RIGHT_MIN_WIDTH,
    type LayoutStore,
  } from "../../stores/layout.svelte.js";
  import Icon from "./Icon.svelte";

  interface Props {
    side: "left" | "right";
    layout: LayoutStore;
    onAfterClose?: () => void;
    onUnpinnedByResize?: () => void;
    onRestoredPinned?: () => void;
    children: Snippet;
  }

  let {
    side,
    layout,
    onAfterClose,
    onUnpinnedByResize,
    onRestoredPinned,
    children,
  }: Props = $props();

  const left = $derived(side === "left");
  const open = $derived(left ? layout.leftOpen : layout.rightOpen);
  const sheet = $derived(!left && layout.detailsAsSheet);
  const width = $derived(left ? layout.leftWidth : layout.rightWidth);
  const min = $derived(left ? LEFT_MIN_WIDTH : RIGHT_MIN_WIDTH);
  const max = $derived(left ? LEFT_MAX_WIDTH : RIGHT_MAX_WIDTH);
  const label = $derived(left ? "Sessions sidebar" : "Session details");

  let drag: { id: number; x: number; width: number } | null = null;
  let swipe: {
    id: number;
    x: number;
    y: number;
    baseOffset: number;
    captured: boolean;
  } | null = null;
  let isSwiping = $state(false);
  let offset = $state(0);
  let sheetHandleEl = $state<HTMLDivElement | null>(null);
  let drawerContentEl = $state<HTMLElement | null>(null);
  let openFocusGen = 0;

  async function focusOpenedPanel(): Promise<void> {
    const gen = ++openFocusGen;
    await tick();
    if (gen !== openFocusGen || !open || layout.isPinned) return;
    const container = drawerContentEl;
    if (!container || !container.isConnected) return;
    const firstFocusable = container.querySelector<HTMLElement>(
      'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
    );
    restoreFocusWithoutTooltip(firstFocusable ?? container);
  }

  function resize(next: number) {
    const wasPinned = layout.isPinned;
    if (left) layout.setLeftWidth(next);
    else layout.setRightWidth(next);
    if (!layout.isPinned) {
      stopResize();
      if (wasPinned) {
        onUnpinnedByResize?.();
      }
    }
  }

  function reset() {
    if (left) layout.resetLeftWidth();
    else layout.resetRightWidth();
  }

  function handleResetAllWidths() {
    const wasPinned = layout.isPinned;
    layout.resetWidths();
    if (!wasPinned && layout.isPinned) {
      onRestoredPinned?.();
    } else {
      void focusOpenedPanel();
    }
  }

  function startResize(event: PointerEvent) {
    if (event.button !== 0) return;
    event.preventDefault();
    try {
      (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
    } catch {
      // Ignore pointer capture errors in synthetic test environments.
    }
    drag = { id: event.pointerId, x: event.clientX, width };
    layout.isResizing = true;
  }

  function moveResize(event: PointerEvent) {
    if (!drag || event.pointerId !== drag.id) return;
    resize(drag.width + (left ? 1 : -1) * (event.clientX - drag.x));
  }

  function stopResize() {
    if (drag) layout.isResizing = false;
    drag = null;
  }

  // Ensure isResizing never gets stuck if the handle unmounts across a breakpoint,
  // and reset swipe offset cleanly whenever a panel opens or switches to pinned mode.
  $effect(() => {
    if (!layout.isPinned || !open) {
      stopResize();
    }
    if (layout.isPinned || open) {
      swipe = null;
      isSwiping = false;
      offset = 0;
    } else {
      swipe = null;
      isSwiping = false;
    }
  });

  onDestroy(stopResize);

  function resizeKey(event: KeyboardEvent) {
    const step = (event.shiftKey ? 24 : 8) * (left ? 1 : -1);
    switch (event.key) {
      case "ArrowRight":
        resize(width + step);
        break;
      case "ArrowLeft":
        resize(width - step);
        break;
      case "Home":
        resize(min);
        break;
      case "End":
        resize(max);
        break;
      case "Enter":
      case "0":
        reset();
        break;
      default:
        return;
    }
    event.preventDefault();
  }

  function hasHorizontalScrollAncestor(
    target: EventTarget | null,
    boundary: HTMLElement | null,
  ): boolean {
    let node: HTMLElement | null =
      target instanceof HTMLElement
        ? target
        : target instanceof Node
          ? target.parentElement
          : null;
    while (node && node !== boundary) {
      if (node.scrollWidth > node.clientWidth + 1) {
        const overflowX =
          typeof window !== "undefined"
            ? window.getComputedStyle(node).overflowX
            : "";
        if (
          node.hasAttribute("data-horizontal-scroll") ||
          overflowX === "auto" ||
          overflowX === "scroll"
        ) {
          return true;
        }
      }
      node = node.parentElement;
    }
    return false;
  }

  function readCurrentTranslateOffset(
    el: HTMLElement | null,
    vertical: boolean,
  ): number {
    if (!el || typeof window === "undefined") return 0;
    const raw = window.getComputedStyle(el).translate;
    if (!raw || raw === "none") return 0;
    const parts = raw.trim().split(/\s+/);
    const token = vertical ? parts[1] : parts[0];
    if (!token || !token.endsWith("px")) return 0;
    const value = Number.parseFloat(token);
    return Number.isFinite(value) ? value : 0;
  }

  function startSwipe(event: PointerEvent) {
    const baseOffset = readCurrentTranslateOffset(drawerContentEl, sheet);
    if (sheet) {
      if (!sheetHandleEl?.contains(event.target as Node | null)) return;
      try {
        (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
      } catch {
        // Ignore pointer capture errors in synthetic test environments.
      }
      swipe = {
        id: event.pointerId,
        x: event.clientX,
        y: event.clientY,
        baseOffset,
        captured: true,
      };
      isSwiping = true;
    } else {
      if (event.pointerType === "mouse") return;
      if (
        hasHorizontalScrollAncestor(
          event.target,
          event.currentTarget as HTMLElement | null,
        )
      ) {
        return;
      }
      swipe = {
        id: event.pointerId,
        x: event.clientX,
        y: event.clientY,
        baseOffset,
        captured: false,
      };
      isSwiping = baseOffset !== 0;
    }
    offset = baseOffset;
  }

  function moveSwipe(event: PointerEvent) {
    if (!swipe || swipe.id !== event.pointerId) return;
    const dx = event.clientX - swipe.x;
    const dy = event.clientY - swipe.y;
    if (sheet) {
      const maxExtent = drawerContentEl?.offsetHeight ?? 0;
      const raw = Math.max(0, swipe.baseOffset + dy);
      isSwiping = true;
      offset = maxExtent > 0 ? Math.min(maxExtent, raw) : raw;
      return;
    }
    if (!swipe.captured && Math.abs(dx) <= Math.abs(dy)) {
      isSwiping = swipe.baseOffset !== 0;
      offset = swipe.baseOffset;
      return;
    }
    const maxExtent = drawerContentEl?.offsetWidth ?? 0;
    const raw = left
      ? Math.min(0, swipe.baseOffset + dx)
      : Math.max(0, swipe.baseOffset + dx);
    const nextOffset =
      maxExtent > 0
        ? left
          ? Math.max(-maxExtent, raw)
          : Math.min(maxExtent, raw)
        : raw;
    if (!swipe.captured && Math.abs(nextOffset - swipe.baseOffset) > 10) {
      swipe.captured = true;
      try {
        (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
      } catch {
        // Ignore pointer capture errors.
      }
    }
    isSwiping = true;
    offset = nextOffset;
  }

  function endSwipe(event: PointerEvent) {
    if (!swipe || swipe.id !== event.pointerId) return;
    if (
      event.type === "lostpointercapture" &&
      event.target !== event.currentTarget
    ) {
      return;
    }
    const shouldClose =
      event.type === "pointerup" && Math.abs(offset) >= (sheet ? 80 : 60);
    swipe = null;
    isSwiping = false;
    if (shouldClose) {
      // Preserve current offset so the exit animation continues from the release point.
      layout.closeOverlay();
    } else {
      offset = 0;
    }
  }
</script>

{#if layout.isPinned}
  <div
    data-testid={left ? "pinned-left-pane" : "pinned-right-pane"}
    style:width="{open ? width : 0}px"
    class="relative z-[var(--zavod-z-pinned)] h-full shrink-0 overflow-hidden transition-[width] zavod-panel-motion {layout.isResizing
      ? 'zavod-no-motion'
      : ''}"
  >
    {#if open}
      <div style:width="{width}px" class="h-full">
        {@render children()}
      </div>
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
      <div
        role="separator"
        tabindex="0"
        aria-orientation="vertical"
        aria-label="Resize {label.toLowerCase()}"
        aria-valuemin={min}
        aria-valuemax={max}
        aria-valuenow={width}
        data-testid="{side}-resize-handle"
        onpointerdown={startResize}
        onpointermove={moveResize}
        onpointerup={stopResize}
        onpointercancel={stopResize}
        onlostpointercapture={stopResize}
        ondblclick={reset}
        onkeydown={resizeKey}
        class="absolute inset-y-0 z-20 w-1.5 touch-none cursor-col-resize border-border-subtle hover:bg-border-strong {left
          ? 'right-0 border-r'
          : 'left-0 border-l'}"
      ></div>
    {/if}
  </div>
{:else}
  <Dialog.Root
    {open}
    onOpenChange={(value) => {
      if (!value) layout.closeOverlay();
    }}
  >
    <Dialog.Portal>
      <Dialog.Overlay
        data-testid="overlay-backdrop"
        style="z-index: var(--zavod-z-scrim);"
        class="drawer-scrim fixed inset-0 bg-black/55 backdrop-blur-[1px]"
      />
      <Dialog.Content
        bind:ref={drawerContentEl}
        aria-describedby={undefined}
        aria-modal="true"
        data-testid={sheet ? "details-sheet" : left ? "left-drawer" : "right-drawer"}
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          void focusOpenedPanel();
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          onAfterClose?.();
        }}
        onpointerdown={startSwipe}
        onpointermove={moveSwipe}
        onpointerup={endSwipe}
        onpointercancel={endSwipe}
        onlostpointercapture={endSwipe}
        data-swiping={isSwiping ? "true" : "false"}
        style="z-index: var(--zavod-z-overlay); --zavod-swipe-x: {sheet
          ? 0
          : offset}px; --zavod-swipe-y: {sheet
          ? offset
          : 0}px; translate: var(--zavod-swipe-x) var(--zavod-swipe-y); {sheet
          ? ''
          : `width: min(${layout.isPhone && left ? `max(${width}px, 248px)` : `${width}px`}, 88vw);`}"
        class="drawer fixed flex flex-col overflow-hidden bg-bg-panel shadow-2xl {sheet
          ? 'sheet inset-x-0 bottom-0 h-[82dvh] rounded-t-2xl border-t border-border-default'
          : left
            ? 'left inset-y-0 left-0 border-r border-border-default touch-pan-y'
            : 'right inset-y-0 right-0 border-l border-border-default touch-pan-y'}"
      >
        <Dialog.Title class="sr-only">{label}</Dialog.Title>
        {#if sheet}
          <div
            bind:this={sheetHandleEl}
            data-testid="sheet-drag-handle"
            class="flex h-8 shrink-0 touch-none items-center justify-center cursor-grab active:cursor-grabbing"
          >
            <span class="h-1 w-9 rounded-full bg-text-muted/60"></span>
          </div>
        {/if}
        <div class="min-h-0 flex-1 overflow-hidden">{@render children()}</div>
        {#if layout.hasCustomWidths}
          <div
            data-testid="overlay-width-reset-bar"
            class="flex shrink-0 items-center justify-between gap-2 border-t border-border-subtle bg-bg-panel px-3 py-2"
          >
            <span class="truncate text-[11px] text-text-muted">
              Custom panel widths ({layout.leftWidth} / {layout.rightWidth}px)
            </span>
            <button
              type="button"
              data-testid="reset-panel-widths-btn"
              onclick={handleResetAllWidths}
              class="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-border-default bg-bg-surface px-2.5 text-xs font-medium text-text-primary transition-colors hover:bg-bg-hover cursor-pointer {layout.isPhone
                ? 'min-h-[44px]'
                : 'py-1'}"
            >
              <Icon name="rotate-ccw" size={12} />
              Reset widths
            </button>
          </div>
        {/if}
      </Dialog.Content>
    </Dialog.Portal>
  </Dialog.Root>
{/if}

<style>
  /*
   * Propagate vertical-only browser panning into scrollable drawer descendants
   * so Chromium does not cancel horizontal swipe-to-close gestures inside
   * inner scroll containers while keeping vertical scroll and taps intact.
   */
  :global(.drawer:is(.left, .right)),
  :global(.drawer:is(.left, .right) *) {
    touch-action: pan-y;
  }
  /*
   * Re-enable horizontal touch panning inside independently scrollable regions
   * (such as node filter strips and wide diff/code blocks) so touch scrolling
   * is never blocked by the drawer swipe rule.
   */
  :global(.drawer:is(.left, .right) :is([data-horizontal-scroll], .overflow-x-auto, .overflow-auto)),
  :global(.drawer:is(.left, .right) :is([data-horizontal-scroll], .overflow-x-auto, .overflow-auto) *) {
    touch-action: pan-x pan-y;
  }
  :global(.drawer.left) {
    --slide-x: -100%;
    --slide-y: 0px;
  }
  :global(.drawer.right) {
    --slide-x: 100%;
    --slide-y: 0px;
  }
  :global(.drawer.sheet) {
    --slide-x: 0px;
    --slide-y: 100%;
  }
  @media (prefers-reduced-motion: no-preference) {
    :global(.drawer[data-state="open"]:not([data-swiping="true"])) {
      transition: translate var(--zavod-panel-duration, 230ms) var(--zavod-panel-ease, ease-out);
    }
    :global(.drawer[data-state="open"]) {
      animation: zavod-slide-in var(--zavod-panel-duration, 230ms) var(--zavod-panel-ease, ease-out);
    }
    :global(.drawer[data-state="closed"]) {
      animation: zavod-slide-out var(--zavod-panel-duration, 230ms) ease-in forwards;
    }
    :global(.drawer-scrim[data-state="open"]) {
      animation: zavod-fade-in var(--zavod-panel-duration, 230ms) ease-out;
    }
    :global(.drawer-scrim[data-state="closed"]) {
      animation: zavod-fade-out var(--zavod-panel-duration, 230ms) ease-in forwards;
    }
  }
  @keyframes zavod-slide-in {
    from {
      translate: var(--slide-x) var(--slide-y);
    }
    to {
      translate: 0px 0px;
    }
  }
  @keyframes zavod-slide-out {
    from {
      translate: var(--zavod-swipe-x, 0px) var(--zavod-swipe-y, 0px);
    }
    to {
      translate: var(--slide-x) var(--slide-y);
    }
  }
  @keyframes zavod-fade-in {
    from {
      opacity: 0;
    }
  }
  @keyframes zavod-fade-out {
    to {
      opacity: 0;
    }
  }
</style>
