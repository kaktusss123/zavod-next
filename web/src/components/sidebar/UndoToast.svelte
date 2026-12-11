<script lang="ts">
  import { untrack } from "svelte";
  import type { UndoToastState } from "../../stores/undoTimer.svelte.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    toast: UndoToastState;
    isPhone?: boolean;
    onUndo: () => void;
    onDismiss: () => void;
    onHoverChange: (hovered: boolean, owner?: symbol) => void;
    onFocusChange: (focused: boolean, owner?: symbol) => void;
  }

  let {
    toast,
    isPhone = false,
    onUndo,
    onDismiss,
    onHoverChange,
    onFocusChange,
  }: Props = $props();

  const pauseOwner = Symbol("undo-toast");
  let toastEl = $state<HTMLDivElement | null>(null);
  let lastPointerType: string | null = null;
  // Isolate the primitive id so replacement effects do not re-run on 50ms timer ticks.
  const toastId = $derived(toast.id);

  const prefersReducedMotion = $derived.by(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
      return false;
    }
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  });

  const progressRatio = $derived.by(() => {
    const raw = Math.max(0, Math.min(1, toast.remainingMs / toast.durationMs));
    if (!prefersReducedMotion) return raw;
    // Step progress in 1-second buckets under reduced motion (docs/design/visual.md).
    const steps = Math.ceil(toast.durationMs / 1000);
    return Math.ceil(raw * steps) / steps;
  });

  const summaryText = $derived(
    toast.completedAction === "hide" ? "В архиве" : "В списке",
  );

  function isHoveredNow(el: HTMLElement): boolean {
    if (lastPointerType === "touch") return false;
    if (
      lastPointerType === null &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(any-hover: none)").matches
    ) {
      return false;
    }
    return el.matches(":hover");
  }

  function handlePointerEnter(event: PointerEvent): void {
    lastPointerType = event.pointerType;
    onHoverChange(event.pointerType !== "touch", pauseOwner);
  }

  function handlePointerMove(event: PointerEvent): void {
    if (event.pointerType === "touch") {
      lastPointerType = "touch";
      onHoverChange(false, pauseOwner);
      return;
    }
    if (lastPointerType === "touch") {
      lastPointerType = event.pointerType;
      onHoverChange(true, pauseOwner);
    }
  }

  function handlePointerDown(event: PointerEvent): void {
    lastPointerType = event.pointerType;
    if (event.pointerType === "touch") {
      onHoverChange(false, pauseOwner);
    }
  }

  function handlePointerLeave(): void {
    onHoverChange(false, pauseOwner);
  }

  function handleFocusOut(event: FocusEvent): void {
    const current = event.currentTarget as HTMLElement | null;
    const related = event.relatedTarget as Node | null;
    if (current && related && current.contains(related)) {
      return;
    }
    onFocusChange(false, pauseOwner);
  }

  // Release this instance's pause ownership on unmount.
  $effect(() => {
    if (!toastEl) return;
    return () => {
      lastPointerType = null;
      untrack(() => {
        onHoverChange(false, pauseOwner);
        onFocusChange(false, pauseOwner);
      });
    };
  });

  // Re-sync actual :hover and focus once on mount and whenever toastId changes.
  $effect(() => {
    const el = toastEl;
    const id = toastId;
    if (!el || id <= 0) return;
    untrack(() => {
      onHoverChange(isHoveredNow(el), pauseOwner);
      const active = document.activeElement;
      onFocusChange(active !== null && el.contains(active), pauseOwner);
    });
  });
</script>

<div
  bind:this={toastEl}
  role="status"
  aria-live="polite"
  data-testid="archive-undo-toast"
  data-paused={toast.paused ? "true" : "false"}
  onpointerenter={handlePointerEnter}
  onpointermove={handlePointerMove}
  onpointerdown={handlePointerDown}
  onpointerleave={handlePointerLeave}
  onfocusin={() => onFocusChange(true, pauseOwner)}
  onfocusout={handleFocusOut}
  class="relative overflow-hidden rounded-lg border border-border-default bg-bg-elevated shadow-lg"
>
  <div
    class="flex items-center justify-between gap-2 text-xs {isPhone
      ? 'min-h-[44px] py-1 pr-1 pl-2.5'
      : 'min-h-[1.9375rem] px-2.5 py-1.5'}"
  >
    <span
      data-testid="archive-undo-summary"
      class="min-w-0 leading-snug text-text-primary [overflow-wrap:anywhere]"
    >
      {summaryText}
    </span>

    <div class="flex shrink-0 items-center gap-1">
      <button
        type="button"
        data-testid="archive-undo-btn"
        disabled={toast.busy}
        onclick={onUndo}
        class="inline-flex items-center justify-center rounded text-xs font-medium text-accent transition-colors hover:bg-bg-hover disabled:opacity-50 cursor-pointer {isPhone
          ? 'min-h-[44px] min-w-[44px] px-2.5'
          : 'px-1.5 py-0.5'}"
      >
        {toast.busy ? "Отмена..." : "Отменить"}
      </button>
      <button
        type="button"
        data-testid="archive-undo-dismiss-btn"
        aria-label="Скрыть уведомление"
        onclick={onDismiss}
        class="inline-flex items-center justify-center rounded text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'h-11 w-11'
          : 'h-5 w-5'}"
      >
        <Icon name="x" size={12} />
      </button>
    </div>
  </div>

  <div
    aria-hidden="true"
    class="h-[2px] w-full bg-border-subtle"
  >
    <div
      data-testid="archive-undo-progress"
      style="width: {Math.round(progressRatio * 100)}%;"
      class="h-full bg-accent/80 {prefersReducedMotion ? '' : 'transition-[width] duration-75 linear'}"
    ></div>
  </div>
</div>
