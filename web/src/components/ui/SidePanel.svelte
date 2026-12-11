<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, tick, type Snippet } from "svelte";
  import {
    endDrawerSwipe,
    moveDrawerSwipe,
    startDrawerSwipe,
    type DrawerSwipeState,
  } from "../../lib/drawerSwipe.js";
  import {
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    LEFT_DEFAULT_WIDTH,
    LEFT_MAX_WIDTH,
    LEFT_MIN_WIDTH,
    RIGHT_DEFAULT_WIDTH,
    RIGHT_MAX_WIDTH,
    RIGHT_MIN_WIDTH,
    type LayoutStore,
  } from "../../stores/layout.svelte.js";
  import Icon from "./Icon.svelte";

  interface Props {
    side: "left" | "right";
    layout: LayoutStore;
    suppressDismiss?: boolean;
    onAfterClose?: () => void;
    onUnpinnedByResize?: () => void;
    onRestoredPinned?: () => void;
    children: Snippet;
  }

  let {
    side,
    layout,
    suppressDismiss = false,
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
  const label = $derived(left ? "Список сессий" : "Детали сессии");

  let drag: { id: number; x: number; width: number } | null = null;
  let swipe: DrawerSwipeState | null = null;
  let isSwiping = $state(false);
  let offset = $state(0);
  let pinnedClosing = $state(false);
  let pinnedPaneEl = $state<HTMLDivElement | null>(null);
  let sheetHandleEl = $state<HTMLDivElement | null>(null);
  let drawerContentEl = $state<HTMLElement | null>(null);
  let openFocusGen = 0;
  let pinnedCloseGen = 0;
  let initialized = false;
  let wasPinned = false;
  let wasOpen = false;
  let pendingModeAction = false;

  function prefersReducedMotion(): boolean {
    return (
      typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches
    );
  }

  function shouldRecoverFocus(container: HTMLElement | null, explicit: boolean): boolean {
    const active = document.activeElement;
    if (container && active instanceof Node && container.contains(active)) {
      return true;
    }
    return explicit && !isUsableFocusTarget(active);
  }

  async function focusOpenedPanel(): Promise<void> {
    const gen = ++openFocusGen;
    await tick();
    if (gen !== openFocusGen || !open || layout.isPinned || suppressDismiss) return;
    const container = drawerContentEl;
    if (!container || !container.isConnected) return;
    const firstFocusable = container.querySelector<HTMLElement>(
      'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
    );
    restoreFocusWithoutTooltip(firstFocusable ?? container);
  }

  function resize(next: number) {
    pendingModeAction = layout.isPinned;
    if (left) layout.setLeftWidth(next);
    else layout.setRightWidth(next);
    if (!layout.isPinned) stopResize();
    else pendingModeAction = false;
  }

  function reset() {
    resize(left ? LEFT_DEFAULT_WIDTH : RIGHT_DEFAULT_WIDTH);
  }

  function handleResetAllWidths() {
    pendingModeAction = !layout.isPinned;
    layout.resetWidths();
    if (!layout.isPinned) {
      pendingModeAction = false;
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

  // Capture focus ownership before Svelte unmounts a panel across breakpoint
  // changes, and keep pinned content mounted while its CSS width collapse runs.
  $effect.pre(() => {
    const isPinnedNow = layout.isPinned;
    const isOpenNow = open;
    if (!initialized) {
      initialized = true;
      wasPinned = isPinnedNow;
      wasOpen = isOpenNow;
      return;
    }
    const prevPinned = wasPinned;
    const prevOpen = wasOpen;
    const explicitAction = pendingModeAction;
    wasPinned = isPinnedNow;
    wasOpen = isOpenNow;
    pendingModeAction = false;

    if (prevPinned !== isPinnedNow) {
      pinnedCloseGen += 1;
      pinnedClosing = false;
      if (prevPinned && shouldRecoverFocus(pinnedPaneEl, explicitAction)) {
        onUnpinnedByResize?.();
      } else if (
        isPinnedNow &&
        prevOpen &&
        shouldRecoverFocus(drawerContentEl, explicitAction)
      ) {
        onRestoredPinned?.();
      }
      return;
    }

    if (!isPinnedNow) return;
    if (isOpenNow || prefersReducedMotion()) {
      pinnedCloseGen += 1;
      pinnedClosing = false;
      return;
    }
    if (!prevOpen) return;

    const gen = ++pinnedCloseGen;
    pinnedClosing = true;
    void tick().then(() => {
      if (gen !== pinnedCloseGen || open || !layout.isPinned) return;
      const animations = pinnedPaneEl?.getAnimations?.() ?? [];
      if (animations.length === 0) {
        pinnedClosing = false;
        return;
      }
      void Promise.allSettled(animations.map((a) => a.finished)).then(() => {
        if (gen === pinnedCloseGen && !open) pinnedClosing = false;
      });
    });
  });

  $effect(() => {
    if (!layout.isPinned || !open) stopResize();
    swipe = null;
    isSwiping = false;
    if (layout.isPinned || open) offset = 0;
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

  function applySwipe(update: ReturnType<typeof startDrawerSwipe>) {
    if (!update) return;
    swipe = update.swipe;
    isSwiping = update.isSwiping;
    offset = update.offset;
    if (update.shouldClose) layout.closeOverlay();
  }
</script>

{#if layout.isPinned}
  <div
    bind:this={pinnedPaneEl}
    data-testid={left ? "pinned-left-pane" : "pinned-right-pane"}
    data-state={open ? "open" : pinnedClosing ? "closing" : "closed"}
    style:width="{open ? width : 0}px"
    class="relative z-[var(--zavod-z-pinned)] h-full shrink-0 overflow-hidden transition-[width] zavod-panel-motion {layout.isResizing
      ? 'zavod-no-motion'
      : ''}"
  >
    {#if open || pinnedClosing}
      <div
        style:width="{width}px"
        inert={!open}
        aria-hidden={!open ? "true" : undefined}
        class="absolute inset-y-0 h-full {left ? 'right-0' : 'left-0'} {!open
          ? 'pointer-events-none'
          : ''}"
      >
        {@render children()}
      </div>
    {/if}
    {#if open}
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
      <div
        role="separator"
        tabindex="0"
        aria-orientation="vertical"
        aria-label="Изменить ширину: {label.toLowerCase()}"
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
        class="drawer-scrim fixed inset-0 bg-[var(--zavod-bg-scrim)]"
      />
      <Dialog.Content
        bind:ref={drawerContentEl}
        aria-describedby={undefined}
        aria-modal={open ? "true" : undefined}
        inert={!open}
        data-testid={sheet ? "details-sheet" : left ? "left-drawer" : "right-drawer"}
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          void focusOpenedPanel();
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          if (!layout.isPinned) onAfterClose?.();
        }}
        onEscapeKeydown={(event) => {
          if (suppressDismiss) event.preventDefault();
        }}
        onInteractOutside={(event) => {
          if (suppressDismiss) event.preventDefault();
        }}
        onpointerdown={(e) => {
          if (open) {
            applySwipe(
              startDrawerSwipe(e, {
                left,
                sheet,
                drawerEl: drawerContentEl,
                sheetHandleEl,
              }),
            );
          }
        }}
        onpointermove={(e) =>
          applySwipe(
            moveDrawerSwipe(e, swipe, {
              left,
              sheet,
              drawerEl: drawerContentEl,
            }),
          )}
        onpointerup={(e) => applySwipe(endDrawerSwipe(e, swipe, offset, sheet))}
        onpointercancel={(e) =>
          applySwipe(endDrawerSwipe(e, swipe, offset, sheet))}
        onlostpointercapture={(e) =>
          applySwipe(endDrawerSwipe(e, swipe, offset, sheet))}
        data-swiping={isSwiping ? "true" : "false"}
        style="z-index: var(--zavod-z-overlay); --zavod-swipe-x: {sheet
          ? 0
          : offset}px; --zavod-swipe-y: {sheet
          ? offset
          : 0}px; {sheet
          ? ''
          : `width: min(${layout.isPhone && left ? `max(${width}px, 248px)` : `${width}px`}, 88vw);`}"
        class="drawer fixed flex flex-col overflow-hidden bg-[#111110] text-[#ecebe6] {sheet
          ? 'sheet inset-x-0 bottom-0 h-[82dvh] rounded-t-[1rem] border-t border-[rgba(240,236,224,0.13)] shadow-[0_-18px_45px_rgba(0,0,0,0.45)]'
          : left
            ? 'left inset-y-0 left-0 border-r border-[rgba(240,236,224,0.07)] shadow-[18px_0_45px_rgba(0,0,0,0.4)] touch-pan-y'
            : 'right inset-y-0 right-0 border-l border-[rgba(240,236,224,0.07)] shadow-[-18px_0_45px_rgba(0,0,0,0.4)] touch-pan-y'}"
      >
        <Dialog.Title class="sr-only">{label}</Dialog.Title>
        {#if sheet}
          <div
            bind:this={sheetHandleEl}
            data-testid="sheet-drag-handle"
            class="flex h-8 shrink-0 touch-none items-center justify-center cursor-grab active:cursor-grabbing"
          >
            <span class="h-1 w-9 rounded-full bg-[#5a5852]"></span>
          </div>
        {/if}
        <div class="min-h-0 flex-1 overflow-hidden">{@render children()}</div>
        {#if layout.hasCustomWidths}
          <div
            data-testid="overlay-width-reset-bar"
            class="flex shrink-0 items-center justify-between gap-2 border-t border-[rgba(240,236,224,0.07)] bg-[#111110] px-3 py-2"
          >
            <span class="truncate text-[0.6875rem] text-[#999992]">
              Своя ширина панелей ({layout.leftWidth} / {layout.rightWidth}px)
            </span>
            <button
              type="button"
              data-testid="reset-panel-widths-btn"
              onclick={handleResetAllWidths}
              class="inline-flex shrink-0 items-center gap-1.5 rounded-[0.375rem] border border-[rgba(240,236,224,0.13)] bg-[#1c1c1a] px-2.5 text-xs font-medium text-[#ecebe6] transition-colors hover:bg-[#2a2a27] cursor-pointer {layout.isPhone
                ? 'min-h-[44px]'
                : 'py-1'}"
            >
              <Icon name="rotate-ccw" size={12} />
              Сбросить ширину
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
  :global(.drawer[data-state="open"]) {
    translate: var(--zavod-swipe-x, 0px) var(--zavod-swipe-y, 0px);
  }
  :global(.drawer[data-state="closed"]) {
    translate: var(--slide-x) var(--slide-y);
    pointer-events: none;
  }
  :global(.drawer-scrim[data-state="open"]) {
    opacity: 1;
  }
  :global(.drawer-scrim[data-state="closed"]) {
    opacity: 0;
    pointer-events: none;
  }
  @media (prefers-reduced-motion: no-preference) {
    :global(.drawer:not([data-swiping="true"])) {
      transition: translate var(--zavod-panel-duration, 230ms)
        var(--zavod-panel-ease, ease-out);
    }
    :global(.drawer[data-state="closed"]) {
      animation: zavod-drawer-exit var(--zavod-panel-duration, 230ms) linear forwards;
    }
    :global(.drawer-scrim) {
      transition: opacity var(--zavod-panel-duration, 230ms)
        var(--zavod-panel-ease, ease-out);
    }
    :global(.drawer-scrim[data-state="closed"]) {
      animation: zavod-scrim-exit var(--zavod-panel-duration, 230ms) linear forwards;
    }
    @starting-style {
      :global(.drawer[data-state="open"]) {
        translate: var(--slide-x) var(--slide-y);
      }
      :global(.drawer-scrim[data-state="open"]) {
        opacity: 0;
      }
    }
  }
  @keyframes zavod-drawer-exit {
    0%,
    75% {
      opacity: 1;
    }
    100% {
      opacity: 0;
    }
  }
  @keyframes zavod-scrim-exit {
    from {
      visibility: visible;
    }
    to {
      visibility: visible;
    }
  }
</style>
