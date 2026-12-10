<script lang="ts">
  import { onDestroy } from "svelte";
  import {
    formatFileSize,
    isSafeRasterImage,
  } from "../../lib/attachmentPreview.js";
  import {
    requiresExplicitRemoval,
    type FirstSendFile,
  } from "../../lib/firstSendState.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    firstSend: FirstSendStore;
    files: readonly FirstSendFile[];
    isPhone?: boolean;
    onPreviewFile?: (item: FirstSendFile, index: number, triggerEl: HTMLElement | null) => void;
  }

  let { firstSend, files, isPhone = false, onPreviewFile }: Props = $props();

  let replaceInputEl = $state<HTMLInputElement | null>(null);
  let replaceTargetId = $state<string | null>(null);
  let thumbUrls = $state<Record<string, string>>({});
  let localPreviewId = $state<string | null>(null);
  let localDialogEl = $state<HTMLDialogElement | null>(null);

  const thumbCache: Record<string, { file: File; url: string }> = {};

  const needsNodeConfirmCount = $derived(
    files.filter((f) => f.status === "needs_node_confirmation").length,
  );

  const localPreviewEntry = $derived.by(() => {
    if (!localPreviewId) return null;
    const index = files.findIndex((f) => f.attachmentId === localPreviewId);
    if (index < 0) return null;
    return { item: files[index], index };
  });

  function revokeUrl(url: string): void {
    if (typeof URL.revokeObjectURL === "function") {
      URL.revokeObjectURL(url);
    }
  }

  $effect(() => {
    const activeIds: Record<string, true> = {};
    let changed = false;

    for (const item of files) {
      activeIds[item.attachmentId] = true;
      const file = item.file;
      const canThumb =
        file !== null &&
        isSafeRasterImage(file) &&
        typeof URL.createObjectURL === "function";
      const existing = thumbCache[item.attachmentId];

      if (canThumb && file) {
        if (existing && existing.file === file) continue;
        if (existing) revokeUrl(existing.url);
        thumbCache[item.attachmentId] = {
          file,
          url: URL.createObjectURL(file),
        };
        changed = true;
      } else if (existing) {
        revokeUrl(existing.url);
        delete thumbCache[item.attachmentId];
        changed = true;
      }
    }

    for (const id of Object.keys(thumbCache)) {
      if (!activeIds[id]) {
        revokeUrl(thumbCache[id].url);
        delete thumbCache[id];
        changed = true;
      }
    }

    if (changed) {
      const next: Record<string, string> = {};
      for (const id of Object.keys(thumbCache)) {
        next[id] = thumbCache[id].url;
      }
      thumbUrls = next;
    }

    if (localPreviewId && !activeIds[localPreviewId]) {
      localPreviewId = null;
    }
  });

  $effect(() => {
    const dialog = localDialogEl;
    if (!dialog) return;
    if (typeof dialog.showModal === "function" && !dialog.open) {
      try {
        dialog.showModal();
      } catch {
        dialog.setAttribute("open", "");
      }
    }
  });

  onDestroy(() => {
    for (const id of Object.keys(thumbCache)) {
      revokeUrl(thumbCache[id].url);
      delete thumbCache[id];
    }
  });

  function fileDisplayName(item: FirstSendFile, index: number): string {
    return item.ref?.name ?? item.file?.name ?? `Вложение ${index + 1}`;
  }

  function fileStatusLabel(item: FirstSendFile): string {
    switch (item.status) {
      case "pending":
        return "Готов к отправке";
      case "needs_node_confirmation":
        return "Нужно подтверждение для новой машины";
      case "uploading":
        return "Загрузка…";
      case "accepted":
        return "Загружен";
      case "failed":
        return "Ошибка загрузки";
      case "uncertain":
        return "Статус загрузки неизвестен";
      case "integrity_conflict":
        return "Ошибка проверки файла";
      case "removed":
        return "Удалён";
    }
  }

  function handlePreviewClick(
    item: FirstSendFile,
    index: number,
    triggerEl: HTMLElement | null,
  ): void {
    if (onPreviewFile) {
      onPreviewFile(item, index, triggerEl);
      return;
    }
    localPreviewId = item.attachmentId;
  }

  function closeLocalPreview(): void {
    if (localDialogEl && typeof localDialogEl.close === "function" && localDialogEl.open) {
      localDialogEl.close();
    }
    localPreviewId = null;
  }

  function triggerFilePicker(attachmentId: string): void {
    replaceTargetId = attachmentId;
    replaceInputEl?.click();
  }

  function handleReplaceFileChange(event: Event): void {
    const input = event.currentTarget as HTMLInputElement;
    const picked = input.files?.[0];
    const targetId = replaceTargetId;
    replaceTargetId = null;
    input.value = "";
    if (!picked || !targetId) return;
    firstSend.replaceFile(targetId, picked);
  }
</script>

<input
  bind:this={replaceInputEl}
  type="file"
  class="hidden"
  onchange={handleReplaceFileChange}
/>

<div data-testid="draft-files-list" class="flex flex-wrap items-center gap-2 px-1 pb-2">
  {#if needsNodeConfirmCount > 1}
    <div class="flex w-full flex-wrap items-center justify-between gap-2 rounded-[10px] border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning">
      <span>После смены машины подтвердите отправку выбранных файлов ({needsNodeConfirmCount}).</span>
      <Button
        variant="warning"
        size="xs"
        class={isPhone ? "min-h-[44px] px-3" : ""}
        disabled={firstSend.busy}
        onclick={() => firstSend.confirmAllFilesForCurrentNode()}
      >
        Подтвердить все
      </Button>
    </div>
  {/if}

  {#each files as item, index (item.attachmentId)}
    {@const hasProblem =
      item.status === "failed" ||
      item.status === "uncertain" ||
      item.status === "integrity_conflict" ||
      item.status === "needs_node_confirmation"}
    {@const sizeText =
      (item.file?.size ?? item.ref?.sizeBytes ?? 0) > 0
        ? formatFileSize(item.file?.size ?? item.ref?.sizeBytes)
        : ""}
    {@const rowIssueMessage = item.issue?.message ?? null}
    {@const statusText = fileStatusLabel(item)}
    {@const displayName = fileDisplayName(item, index)}
    {@const thumbUrl = thumbUrls[item.attachmentId] ?? null}
    <div
      data-testid="draft-file-row"
      data-file-status={item.status}
      class="draft-file-chip inline-flex max-w-full flex-col overflow-hidden rounded-[9px] border text-[13px] leading-[18px] {item.status === 'integrity_conflict' ||
      item.status === 'failed'
        ? 'border-status-danger/35 bg-status-danger-soft text-[#ecebe6]'
        : hasProblem
          ? 'border-status-warning/35 bg-status-warning-soft text-[#ecebe6]'
          : 'border-[#474d41] bg-[#20241d] text-[#e2e6da]'}"
    >
      <div class="flex max-w-full flex-wrap items-center gap-1 pr-1.5">
        {#if item.status === "uploading"}
          <Icon name="loader-circle" size={13} class="ml-2 shrink-0 animate-spin text-text-muted" />
        {:else if hasProblem}
          <Icon
            name="triangle-alert"
            size={13}
            class="ml-2 shrink-0 {item.status === 'failed' || item.status === 'integrity_conflict'
              ? 'text-status-danger'
              : 'text-status-warning'}"
          />
        {/if}

        {#if !firstSend.isInputFrozen}
          <Tooltip
            text={displayName}
            detail={sizeText ? `${sizeText} · ${statusText}` : statusText}
            placement="top"
          >
            <button
              type="button"
              data-testid="draft-file-preview-btn"
              aria-label="Просмотр файла {displayName}"
              onclick={(e) => handlePreviewClick(item, index, e.currentTarget)}
              class="draft-file-chip-btn inline-flex min-w-0 max-w-[240px] items-center text-left transition-colors hover:text-white cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : ''}"
            >
              {#if thumbUrl}
                <img
                  src={thumbUrl}
                  alt=""
                  data-testid="draft-file-thumb"
                  class="h-8 w-10 shrink-0 rounded-[4px] object-cover"
                />
              {:else}
                <Icon name="paperclip" size={14} class="shrink-0 text-[#9aa092]" />
              {/if}
              <span class="min-w-0 truncate">{displayName}</span>
            </button>
          </Tooltip>
        {:else}
          <span
            aria-label={sizeText ? `${displayName}, ${sizeText}, ${statusText}` : `${displayName}, ${statusText}`}
            class="draft-file-chip-btn inline-flex min-w-0 max-w-[240px] items-center"
          >
            {#if thumbUrl}
              <img
                src={thumbUrl}
                alt=""
                data-testid="draft-file-thumb"
                class="h-8 w-10 shrink-0 rounded-[4px] object-cover"
              />
            {:else}
              <Icon name="paperclip" size={14} class="shrink-0 text-[#9aa092]" />
            {/if}
            <span class="min-w-0 truncate">{displayName}</span>
          </span>
        {/if}

        {#if item.status === "needs_node_confirmation"}
          <Button
            variant="warning"
            size="xs"
            class={isPhone ? "min-h-[44px] px-3" : ""}
            disabled={firstSend.busy}
            onclick={() => firstSend.confirmFileForCurrentNode(item.attachmentId)}
          >
            Подтвердить
          </Button>
        {/if}

        {#if !firstSend.isInputFrozen}
          {#if item.status === "failed"}
            <Button
              variant="secondary"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={firstSend.busy}
              onclick={() => triggerFilePicker(item.attachmentId)}
            >
              Выбрать заново
            </Button>
          {:else if item.status === "integrity_conflict"}
            <Button
              variant="secondary"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={firstSend.busy}
              onclick={() => triggerFilePicker(item.attachmentId)}
            >
              Загрузить заново
            </Button>
          {/if}

          {#if requiresExplicitRemoval(item)}
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={firstSend.busy}
              onclick={() => firstSend.acknowledgeAndRemoveFile(item.attachmentId)}
            >
              Убрать
            </Button>
          {:else if item.status !== "uploading"}
            <button
              type="button"
              disabled={firstSend.busy}
              aria-label="Убрать {displayName}"
              onclick={() => firstSend.removeFile(item.attachmentId)}
              class="inline-flex shrink-0 items-center justify-center rounded-md text-[#b5b4ae] transition-colors hover:bg-[#2a2f26] hover:text-white disabled:opacity-40 cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-1'
                : 'h-6 w-6'}"
            >
              <Icon name="x" size={isPhone ? 16 : 13} />
            </button>
          {/if}
        {/if}
      </div>

      {#if rowIssueMessage}
        <p role="alert" class="px-2 pb-1.5 text-[12px] leading-snug text-status-danger">
          {rowIssueMessage}
        </p>
      {/if}
    </div>
  {/each}
</div>

{#if localPreviewEntry}
  {@const previewName = fileDisplayName(localPreviewEntry.item, localPreviewEntry.index)}
  {@const previewSize = formatFileSize(
    localPreviewEntry.item.file?.size ?? localPreviewEntry.item.ref?.sizeBytes,
  )}
  {@const previewThumbUrl = thumbUrls[localPreviewEntry.item.attachmentId] ?? null}
  <dialog
    bind:this={localDialogEl}
    open
    data-testid="draft-file-local-preview"
    aria-label="Просмотр файла {previewName}"
    onclose={() => {
      localPreviewId = null;
    }}
    class="draft-file-preview-dialog m-auto max-w-[min(42rem,calc(100vw-24px))] p-4 shadow-2xl"
  >
    <div class="mb-3 flex items-center justify-between gap-3">
      <div class="min-w-0">
        <div class="truncate text-[14px] font-medium text-[#ecefe6]">{previewName}</div>
        {#if previewSize}
          <div class="text-[12px] text-[#a5ab9c]">{previewSize}</div>
        {/if}
      </div>
      <button
        type="button"
        data-testid="draft-file-local-preview-close"
        onclick={closeLocalPreview}
        class="inline-flex min-h-[32px] shrink-0 items-center rounded-[7px] border border-[#545a4c] bg-[#2a2e27] px-3 text-[13px] text-[#ecefe6] transition-colors hover:bg-[#353a31] cursor-pointer"
      >
        Закрыть
      </button>
    </div>
    {#if previewThumbUrl}
      <img
        src={previewThumbUrl}
        alt={previewName}
        data-testid="draft-file-local-preview-image"
        style="max-width: 100%; max-height: 60dvh;"
        class="mx-auto block rounded-md object-contain"
      />
    {/if}
  </dialog>
{/if}

<style>
  .draft-file-chip-btn {
    min-height: 38px;
    padding: 6px;
    gap: 7px;
    color: #e2e6da;
    font: 13px system-ui;
  }

  @media (max-width: 620px) {
    .draft-file-chip-btn {
      min-height: 44px;
    }
  }

  .draft-file-preview-dialog {
    background: #20231e;
    color: #ecefe6;
    border: 1px solid #545a4c;
    border-radius: 12px;
  }

  .draft-file-preview-dialog::backdrop {
    background: rgba(0, 0, 0, 0.7);
  }
</style>
