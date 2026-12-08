<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, tick } from "svelte";
  import {
    formatFileSize,
    loadAttachmentPreview,
    revokePreviewContent,
    type AttachmentPreviewContent,
    type AttachmentPreviewTarget,
  } from "../../lib/attachmentPreview.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    target: AttachmentPreviewTarget | null;
    isPhone?: boolean;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let { open, target, isPhone = false, onClose, onAfterClose }: Props = $props();

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);
  let loading = $state(false);
  let content = $state<AttachmentPreviewContent | null>(null);
  let activeContent: AttachmentPreviewContent | null = null;
  let loadSeq = 0;

  function clearContent(): void {
    revokePreviewContent(activeContent);
    activeContent = null;
    content = null;
  }

  $effect(() => {
    const isOpen = open;
    const current = target;
    const seq = ++loadSeq;
    clearContent();

    if (!isOpen || !current) {
      loading = false;
      return;
    }

    loading = true;
    void loadAttachmentPreview(current).then((loaded) => {
      if (seq !== loadSeq) {
        revokePreviewContent(loaded);
        return;
      }
      activeContent = loaded;
      content = loaded;
      loading = false;
    });

    return () => {
      loadSeq += 1;
      clearContent();
    };
  });

  onDestroy(() => {
    loadSeq += 1;
    clearContent();
  });

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }

  const displaySize = $derived(
    formatFileSize(target?.file?.size ?? target?.sizeBytes),
  );
  const displayMime = $derived(target?.file?.type || target?.mimeType || "");
</script>

<Dialog.Root
  {open}
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="attachment-preview-backdrop"
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="fixed inset-0 bg-black/70 backdrop-blur-[1px]"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      aria-describedby={undefined}
      data-testid="attachment-preview-modal"
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 flex max-h-[min(82dvh,calc(100dvh_-_24px))] w-[min(52rem,calc(100vw_-_24px))] -translate-x-1/2 -translate-y-1/2 flex-col rounded-lg border border-border-default bg-bg-panel shadow-2xl"
    >
      <div class="flex items-start justify-between gap-2 border-b border-border-subtle px-4 py-3">
        <div class="flex min-w-0 flex-1 flex-wrap items-center gap-2">
          <Icon name="file-text" size={16} class="shrink-0 text-accent" />
          <Dialog.Title class="min-w-0 break-all font-mono font-medium text-text-primary {isPhone ? 'text-[13px] leading-[18px]' : 'truncate text-xs'}">
            {target?.name ?? "Просмотр файла"}
          </Dialog.Title>
          {#if displaySize}
            <Badge tone="neutral" mono>{displaySize}</Badge>
          {/if}
          {#if displayMime}
            <Badge tone="neutral" mono>{displayMime}</Badge>
          {/if}
          {#if content?.kind === "text" && content.truncated}
            <Badge tone="warning">фрагмент</Badge>
          {/if}
        </div>
        <Dialog.Close
          bind:ref={closeButtonEl}
          class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-8 w-8 text-text-muted'}"
          aria-label="Закрыть просмотр файла"
        >
          <Icon name="x" size={isPhone ? 18 : 16} />
        </Dialog.Close>
      </div>

      <div class="flex-1 overflow-auto bg-bg-code p-4">
        {#if loading}
          <div class="py-8 text-center text-xs text-text-muted">
            Чтение файла…
          </div>
        {:else if content?.kind === "image"}
          <div class="flex items-center justify-center">
            <img
              src={content.objectUrl}
              alt={target?.name ?? "Вложенное изображение"}
              data-testid="attachment-preview-image"
              class="max-h-[64dvh] max-w-full rounded border border-border-subtle object-contain"
            />
          </div>
        {:else if content?.kind === "text"}
          {#if content.truncated}
            <div
              role="status"
              data-testid="attachment-preview-truncated"
              class="mb-3 rounded border border-status-warning/35 bg-status-warning-soft px-3 py-1.5 text-xs text-status-warning"
            >
              Показаны первые {formatFileSize(content.previewBytes)} из {formatFileSize(content.totalBytes)}.
            </div>
          {/if}
          <pre
            data-testid="attachment-preview-text"
            class="whitespace-pre-wrap break-words font-mono text-xs leading-5 text-text-primary"
          >{content.text}</pre>
        {:else if content?.kind === "unsupported"}
          <div
            data-testid="attachment-preview-unsupported"
            class="py-8 text-center text-xs text-text-secondary"
          >
            {content.reason}
          </div>
        {:else if content?.kind === "unavailable"}
          <div
            data-testid="attachment-preview-unavailable"
            class="py-8 text-center text-xs text-status-warning"
          >
            {content.reason}
          </div>
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
