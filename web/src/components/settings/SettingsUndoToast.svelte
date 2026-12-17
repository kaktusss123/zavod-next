<script lang="ts">
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import type { UndoToastState } from "./types.js";

  interface Props {
    toast: UndoToastState | null;
    progress: number;
    paused?: boolean;
    reducedMotion?: boolean;
    busy?: boolean;
    onUndo: () => void;
    onDismiss: () => void;
    onHoverStart: () => void;
    onHoverEnd: () => void;
    onFocusStart: () => void;
    onFocusEnd: () => void;
  }

  let {
    toast,
    progress,
    paused = false,
    reducedMotion = false,
    busy = false,
    onUndo,
    onDismiss,
    onHoverStart,
    onHoverEnd,
    onFocusStart,
    onFocusEnd,
  }: Props = $props();

  function prefersReducedMotion(): boolean {
    if (reducedMotion) return true;
    return (
      typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches
    );
  }

  const canUndo = $derived(toast !== null && toast.kind !== "reverted");
  const clampedProgress = $derived(Math.max(0, Math.min(1, progress)));
  const isReduced = $derived.by(() => {
    void toast;
    void progress;
    return prefersReducedMotion();
  });
  const steppedProgress = $derived(
    isReduced ? Math.ceil(clampedProgress * 13) / 13 : clampedProgress,
  );
</script>

{#if toast}
  {@const isReset = toast.kind === "section_reset"}
  <div class="pointer-events-none absolute right-4 bottom-4 left-4 z-20 flex justify-end sm:right-5 sm:bottom-5 sm:left-auto">
  <div
    role="status"
    aria-live="polite"
    data-paused={paused ? "true" : "false"}
    data-testid={isReset ? "settings-reset-undo-toast" : "settings-undo-toast"}
    onpointerenter={onHoverStart}
    onpointerleave={onHoverEnd}
    onfocusin={onFocusStart}
    onfocusout={onFocusEnd}
    class="pointer-events-auto w-full overflow-hidden rounded-lg border border-border-strong bg-bg-elevated shadow-[0_12px_32px_rgba(0,0,0,0.58)] sm:w-[23rem]"
  >
    <div class="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5">
      <div class="min-w-0 flex-1">
        <div class="text-[0.8125rem] font-medium text-text-primary">{toast.title}</div>
        {#if toast.detail}
          <div class="mt-0.5 text-xs text-text-muted">{toast.detail}</div>
        {/if}
      </div>
      <div class="flex shrink-0 items-center gap-1.5">
        {#if canUndo}
          <Button
            variant="secondary"
            size="sm"
            disabled={busy}
            data-testid={isReset ? "settings-reset-undo-btn" : "settings-undo-btn"}
            onclick={onUndo}
          >
            <Icon name="undo-2" size={13} />
            <span>Вернуть</span>
          </Button>
        {/if}
        <button
          type="button"
          aria-label="Скрыть уведомление"
          data-testid="settings-undo-dismiss-btn"
          onclick={onDismiss}
          class="inline-flex h-11 w-11 -mr-1.5 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary sm:mr-0 sm:h-7 sm:w-7 cursor-pointer"
        >
          <Icon name="x" size={14} />
        </button>
      </div>
    </div>
    <div class="h-[2px] w-full bg-border-subtle">
      <div
        data-testid="settings-reset-undo-progress"
        data-stepped={isReduced ? "true" : "false"}
        class="h-full bg-text-secondary/60"
        style:width={`${steppedProgress * 100}%`}
      ></div>
    </div>
  </div>
  </div>
{/if}
