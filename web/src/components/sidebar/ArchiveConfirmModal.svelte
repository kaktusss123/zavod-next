<script lang="ts">
  import { Dialog } from "bits-ui";
  import type { PendingArchiveConfirmation } from "../../stores/archive.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    pending: PendingArchiveConfirmation | null;
    invalidationMessage: string | null;
    busy?: boolean;
    onConfirm: () => void;
    onCancel: () => void;
  }

  let {
    pending,
    invalidationMessage,
    busy = false,
    onConfirm,
    onCancel,
  }: Props = $props();

  const open = $derived(pending !== null);
  const isLegacyRestore = $derived(pending?.mode === "legacy_restore");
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
      class="fixed inset-0 bg-black/60 backdrop-blur-[1px]"
    />
    <Dialog.Content
      data-testid="archive-confirm-modal"
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 w-[min(420px,calc(100vw-24px))] -translate-x-1/2 -translate-y-1/2 rounded-xl border border-border-default bg-bg-panel p-4 text-text-primary shadow-2xl"
    >
      {#if pending}
        <div class="flex items-start justify-between gap-3">
          <div class="flex items-center gap-2">
            <Icon
              name={isLegacyRestore ? "archive-restore" : "triangle-alert"}
              size={16}
              class="text-status-warning"
            />
            <Dialog.Title class="text-sm font-medium text-text-primary">
              {isLegacyRestore
                ? "Восстановить задачу со старого узла?"
                : "Скрыть задачу в архив?"}
            </Dialog.Title>
          </div>
          <button
            type="button"
            aria-label="Close"
            onclick={onCancel}
            class="inline-flex h-7 w-7 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          >
            <Icon name="x" size={14} />
          </button>
        </div>

        <Dialog.Description class="mt-2 text-xs leading-relaxed text-text-secondary">
          <span class="block truncate font-medium text-text-primary">
            {pending.title}
          </span>
          {#if pending.mode === "guarded_hide"}
            <span class="mt-1.5 block">{pending.warningMessage}</span>
          {:else}
            <span class="mt-1.5 block">
              Этот узел не поддерживает проверку версии архива. Задача будет возвращена в основной список обычным запросом восстановления без кнопки быстрой отмены.
            </span>
          {/if}
        </Dialog.Description>

        {#if invalidationMessage}
          <div
            role="alert"
            data-testid="archive-confirm-stale-alert"
            class="mt-3 rounded-md border border-status-danger/35 bg-status-danger-soft px-2.5 py-2 text-xs text-status-danger"
          >
            {invalidationMessage}
          </div>
        {/if}

        <div class="mt-4 flex items-center justify-end gap-2">
          <Button variant="ghost" size="sm" onclick={onCancel}>
            Отмена
          </Button>
          <Button
            variant={isLegacyRestore ? "primary" : "warning"}
            size="sm"
            data-testid="archive-confirm-submit-btn"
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
