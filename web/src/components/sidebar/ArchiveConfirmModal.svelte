<script lang="ts">
  import { Dialog } from "bits-ui";
  import { tick } from "svelte";
  import {
    isDisabledControl,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import type { PendingArchiveConfirmation } from "../../lib/archiveDecision.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    pending: PendingArchiveConfirmation | null;
    invalidationMessage: string | null;
    busy?: boolean;
    isPhone?: boolean;
    onConfirm: () => void;
    onCancel: () => void;
    onAfterClose?: () => void;
  }

  let {
    pending,
    invalidationMessage,
    busy = false,
    isPhone = false,
    onConfirm,
    onCancel,
    onAfterClose,
  }: Props = $props();

  let contentEl = $state<HTMLElement | null>(null);
  let bodyEl = $state<HTMLDivElement | null>(null);
  let alertEl = $state<HTMLDivElement | null>(null);
  let prevInvalidation: string | null = null;

  const open = $derived(pending !== null);
  const isLegacyRestore = $derived(pending?.mode === "legacy_restore");
  const isUndoHide = $derived(
    pending?.mode === "guarded_hide" && Boolean(pending.isUndo),
  );

  function isVisibleWithinContainer(
    target: HTMLElement,
    container: HTMLElement,
  ): boolean {
    const containerRect = container.getBoundingClientRect();
    const targetRect = target.getBoundingClientRect();
    // jsdom reports zero-sized rects unless layout geometry is mocked.
    if (
      (containerRect.width === 0 && containerRect.height === 0) ||
      (targetRect.width === 0 && targetRect.height === 0)
    ) {
      return true;
    }
    const tolerance = 1;
    return (
      targetRect.top >= containerRect.top - tolerance &&
      targetRect.bottom <= containerRect.bottom + tolerance &&
      targetRect.left >= containerRect.left - tolerance &&
      targetRect.right <= containerRect.right + tolerance
    );
  }

  // Scroll the conflict/invalidation reason into immediate view when it appears
  // or changes, even if the user had already scrolled down. Keep focus on the
  // active control only while it remains enabled and visible inside the modal;
  // otherwise move focus to the top close button next to the conflict alert.
  $effect(() => {
    const msg = invalidationMessage;
    const isOpen = open;
    if (!isOpen) {
      prevInvalidation = null;
      return;
    }
    const appearedOrChanged = msg !== null && msg !== prevInvalidation;
    prevInvalidation = msg;
    if (!appearedOrChanged) return;

    void tick().then(() => {
      if (!open || !contentEl) return;
      if (bodyEl) bodyEl.scrollTop = 0;
      contentEl.scrollTop = 0;
      if (typeof alertEl?.scrollIntoView === "function") {
        alertEl.scrollIntoView({ block: "nearest" });
      }
      const active = document.activeElement;
      const focusUsableInDialog =
        isUsableFocusTarget(active) &&
        !isDisabledControl(active) &&
        contentEl.contains(active) &&
        isVisibleWithinContainer(active, contentEl);
      if (!focusUsableInDialog) {
        const closeBtn = contentEl.querySelector<HTMLButtonElement>(
          '[data-testid="archive-confirm-close-btn"]',
        );
        const cancelBtn = contentEl.querySelector<HTMLButtonElement>(
          '[data-testid="archive-confirm-cancel-btn"]',
        );
        const fallbackTarget =
          isUsableFocusTarget(closeBtn) &&
          !isDisabledControl(closeBtn) &&
          isVisibleWithinContainer(closeBtn, contentEl)
            ? closeBtn
            : cancelBtn;
        restoreFocusWithoutTooltip(fallbackTarget);
      }
    });
  });
</script>

<Dialog.Root
  {open}
  onOpenChange={(next) => {
    if (!next) onCancel();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: var(--zavod-z-modal);"
      class="fixed inset-0 bg-bg-scrim backdrop-blur-[1px]"
    />
    <Dialog.Content
      bind:ref={contentEl}
      data-testid="archive-confirm-modal"
      style="z-index: var(--zavod-z-modal);"
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      class="zavod-archive-confirm-modal fixed top-1/2 left-1/2 flex max-h-[calc(100dvh-16px)] w-[min(420px,calc(100vw-16px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-surface text-text-primary shadow-modal"
    >
      {#if pending}
        <div
          class="zavod-archive-confirm-header flex shrink-0 items-start justify-between gap-2 border-b border-border-subtle px-4 pt-3 pb-2.5"
        >
          <div class="flex min-w-0 items-start gap-2 pt-0.5">
            <Icon
              name={isLegacyRestore ? "archive-restore" : "triangle-alert"}
              size={16}
              class="mt-0.5 shrink-0 text-status-warning"
            />
            <Dialog.Title
              class="min-w-0 text-sm font-medium leading-snug text-text-primary [overflow-wrap:anywhere]"
            >
              {#if isLegacyRestore}
                Восстановить задачу со старого узла?
              {:else if isUndoHide}
                Вернуть задачу в архив?
              {:else}
                Скрыть задачу в архив?
              {/if}
            </Dialog.Title>
          </div>
          <button
            type="button"
            aria-label="Close"
            data-testid="archive-confirm-close-btn"
            onclick={onCancel}
            class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon name="x" size={14} />
          </button>
        </div>

        <div
          bind:this={bodyEl}
          data-testid="archive-confirm-body"
          class="zavod-archive-confirm-body min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 py-3"
        >
          {#if invalidationMessage}
            <div
              bind:this={alertEl}
              role="alert"
              data-testid="archive-confirm-stale-alert"
              class="mb-2.5 rounded-md border border-status-danger-border bg-status-danger-soft px-2.5 py-2 text-xs leading-snug text-status-danger-text [overflow-wrap:anywhere]"
            >
              {invalidationMessage}
            </div>
          {/if}

          <Dialog.Description class="text-xs leading-relaxed text-text-secondary">
            <span
              data-testid="archive-confirm-session-title"
              class="block font-medium text-text-primary [overflow-wrap:anywhere]"
            >
              {pending.title}
            </span>
            {#if pending.mode === "guarded_hide"}
              <span class="mt-1.5 block [overflow-wrap:anywhere]">
                {pending.warningMessage}
              </span>
            {:else}
              <span class="mt-1.5 block [overflow-wrap:anywhere]">
                Этот узел не поддерживает проверку версии архива. Задача будет возвращена в основной список обычным запросом восстановления без кнопки быстрой отмены.
              </span>
            {/if}
          </Dialog.Description>
        </div>

        <div
          class="zavod-archive-confirm-footer flex shrink-0 flex-wrap items-center justify-end gap-2 border-t border-border-subtle px-4 py-3"
        >
          <Button
            variant="ghost"
            size="sm"
            data-testid="archive-confirm-cancel-btn"
            class={isPhone ? "min-h-[44px] min-w-[44px] px-3.5" : ""}
            onclick={onCancel}
          >
            Отмена
          </Button>
          <Button
            variant={isLegacyRestore ? "primary" : "warning"}
            size="sm"
            data-testid="archive-confirm-submit-btn"
            class={isPhone ? "min-h-[44px] min-w-[44px] px-3.5" : ""}
            disabled={busy || invalidationMessage !== null}
            onclick={onConfirm}
          >
            {isLegacyRestore ? "Восстановить" : "Скрыть в архив"}
          </Button>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  @media (max-height: 400px) {
    :global(.zavod-archive-confirm-modal) {
      overflow-y: auto;
      overscroll-behavior: contain;
    }
    :global(.zavod-archive-confirm-header) {
      padding: 0.5rem 0.75rem;
    }
    :global(.zavod-archive-confirm-body) {
      flex: none;
      overflow: visible;
      padding: 0.5rem 0.75rem;
    }
    :global(.zavod-archive-confirm-footer) {
      padding: 0.5rem 0.75rem;
    }
  }
</style>
