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

  let zoom = $state(1);
  let panX = $state(0);
  let panY = $state(0);
  let dragging = $state(false);
  let dragStartX = 0;
  let dragStartY = 0;
  let dragOriginX = 0;
  let dragOriginY = 0;

  function resetTransform(): void {
    zoom = 1;
    panX = 0;
    panY = 0;
    dragging = false;
  }

  function applyZoom(next: number): void {
    zoom = Math.min(8, Math.max(0.25, Math.round(next * 100) / 100));
    if (zoom <= 1) {
      panX = 0;
      panY = 0;
    }
  }

  function handleImageWheel(event: WheelEvent): void {
    event.preventDefault();
    const factor = event.deltaY < 0 ? 1.2 : 1 / 1.2;
    applyZoom(zoom * factor);
  }

  function handlePointerDown(event: PointerEvent): void {
    if (event.button !== 0) return;
    dragging = true;
    dragStartX = event.clientX;
    dragStartY = event.clientY;
    dragOriginX = panX;
    dragOriginY = panY;
    (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
  }

  function handlePointerMove(event: PointerEvent): void {
    if (!dragging) return;
    panX = dragOriginX + (event.clientX - dragStartX);
    panY = dragOriginY + (event.clientY - dragStartY);
  }

  function handlePointerUp(event: PointerEvent): void {
    if (!dragging) return;
    dragging = false;
    (event.currentTarget as HTMLElement).releasePointerCapture?.(event.pointerId);
  }

  function clearContent(): void {
    revokePreviewContent(activeContent);
    activeContent = null;
    content = null;
    resetTransform();
  }

  const isImageFullscreen = $derived(content?.kind === "image");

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
      class={isImageFullscreen
        ? "fixed inset-0 bg-transparent"
        : "fixed inset-0 bg-black/70 backdrop-blur-[1px]"}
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
      class={isImageFullscreen
        ? "fixed inset-0 flex flex-col bg-black/80 text-[#ecebe6] focus:outline-none"
        : "fixed top-1/2 left-1/2 flex max-h-[min(82dvh,calc(100dvh_-_24px))] w-[min(52rem,calc(100vw_-_24px))] -translate-x-1/2 -translate-y-1/2 flex-col rounded-lg border border-border-default bg-bg-panel shadow-2xl"}
    >
      {#if isImageFullscreen}
        <div class="flex h-[2.53125rem] shrink-0 items-center justify-between gap-3 px-[0.75rem] py-[0.5rem]">
          <Dialog.Title class="sr-only">{target?.name ?? "Просмотр файла"}</Dialog.Title>
          <span class="truncate text-[0.6875rem] text-[#999992]">
            scroll to zoom · drag to pan · double-click to reset
          </span>
          <div class="flex shrink-0 items-center gap-2">
            <button
              type="button"
              data-testid="attachment-preview-reset-btn"
              onclick={resetTransform}
              class="inline-flex h-[1.53125rem] items-center justify-center rounded-md border border-[rgba(240,236,224,0.07)] bg-[rgba(240,236,224,0.03)] px-[0.5625rem] py-[3px] text-[0.6875rem] text-[#bdbeb8] hover:bg-white/10 hover:text-white cursor-pointer"
            >
              Reset
            </button>
            <Dialog.Close
              bind:ref={closeButtonEl}
              class="inline-flex h-[1.53125rem] shrink-0 items-center justify-center gap-1 rounded-md border border-[rgba(240,236,224,0.07)] bg-[rgba(240,236,224,0.03)] px-[0.5625rem] py-[3px] text-[0.6875rem] text-[#bdbeb8] hover:bg-white/10 hover:text-white cursor-pointer"
              aria-label="Закрыть просмотр файла"
            >
              <span>× Close</span>
            </Dialog.Close>
          </div>
        </div>
      {:else}
        <div class="flex items-center justify-between gap-2 border-b border-border-subtle px-4 py-3">
          <div class="flex min-w-0 flex-1 flex-wrap items-center gap-2">
            <Icon name="file-text" size={16} class="shrink-0 text-accent" />
            <Dialog.Title class="min-w-0 break-all font-mono font-medium text-text-primary {isPhone ? 'text-[0.8125rem] leading-[1.125rem]' : 'truncate text-xs'}">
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
          <div class="flex shrink-0 items-center gap-1.5">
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
        </div>
      {/if}

      {#if content?.kind === "image"}
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div
          data-testid="attachment-preview-stage"
          onwheel={handleImageWheel}
          onpointerdown={handlePointerDown}
          onpointermove={handlePointerMove}
          onpointerup={handlePointerUp}
          onpointercancel={handlePointerUp}
          ondblclick={resetTransform}
          class="relative flex min-h-0 flex-1 select-none items-center justify-center overflow-hidden p-6 {dragging ? 'cursor-grabbing' : 'cursor-grab'}"
        >
          <img
            src={content.objectUrl}
            alt={target?.name ?? "Вложенное изображение"}
            data-testid="attachment-preview-image"
            draggable="false"
            style="transform: translate({panX}px, {panY}px) scale({zoom}); transform-origin: center center;"
            class="max-h-[82dvh] max-w-[88vw] rounded object-contain transition-transform duration-75 will-change-transform"
          />
        </div>
      {:else}
        <div class="flex-1 overflow-auto bg-bg-code p-4">
          {#if loading}
            <div class="py-8 text-center text-xs text-text-muted">
              Чтение файла…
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
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
