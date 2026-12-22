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
    onFilesChanged?: () => void;
  }

  let {
    firstSend,
    files,
    isPhone = false,
    onPreviewFile,
    onFilesChanged,
  }: Props = $props();

  let replaceInputEl = $state<HTMLInputElement | null>(null);
  let replaceTargetId = $state<string | null>(null);
  let thumbUrls = $state<Record<string, string>>({});

  const thumbCache: Record<string, { file: File; url: string }> = {};

  const needsNodeConfirmCount = $derived(
    files.filter((f) => f.status === "needs_node_confirmation").length,
  );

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
  });

  onDestroy(() => {
    for (const id of Object.keys(thumbCache)) {
      revokeUrl(thumbCache[id].url);
      delete thumbCache[id];
    }
  });

  function fileDisplayName(item: FirstSendFile, index: number): string {
    return item.ref?.name ?? item.file?.name ?? item.restoredName ?? `Вложение ${index + 1}`;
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
    if (firstSend.replaceFile(targetId, picked)) {
      onFilesChanged?.();
    }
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
    <div class="flex w-full flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning">
      <span>После смены машины подтвердите отправку выбранных файлов ({needsNodeConfirmCount}).</span>
      <Button
        variant="warning"
        size="xs"
        class={isPhone ? "min-h-[44px] px-3" : ""}
        disabled={firstSend.busy}
        onclick={() => {
          firstSend.confirmAllFilesForCurrentNode();
          onFilesChanged?.();
        }}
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
      class="draft-file-chip inline-flex max-w-full flex-col overflow-hidden rounded-lg border text-[0.8125rem] leading-[1.125rem] {item.status === 'integrity_conflict' ||
      item.status === 'failed'
        ? 'border-status-danger/35 bg-status-danger-soft text-text-primary'
        : hasProblem
          ? 'border-status-warning/35 bg-status-warning-soft text-text-primary'
          : 'border-border-default bg-status-running-soft text-text-primary'}"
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
              onclick={(e) => onPreviewFile?.(item, index, e.currentTarget)}
              class="draft-file-chip-btn inline-flex min-w-0 max-w-[15rem] items-center text-left transition-colors hover:text-text-primary cursor-pointer {isPhone
                ? 'is-compact min-h-[44px]'
                : ''}"
            >
              {#if thumbUrl}
                <img
                  src={thumbUrl}
                  alt=""
                  data-testid="draft-file-thumb"
                  class="h-8 w-10 shrink-0 rounded-sm object-cover"
                />
              {:else}
                <Icon name="paperclip" size={14} class="shrink-0 text-text-secondary" />
              {/if}
              <span class="min-w-0 truncate">{displayName}</span>
            </button>
          </Tooltip>
        {:else}
          <span
            aria-label={sizeText ? `${displayName}, ${sizeText}, ${statusText}` : `${displayName}, ${statusText}`}
            class="draft-file-chip-btn inline-flex min-w-0 max-w-[15rem] items-center"
          >
            {#if thumbUrl}
              <img
                src={thumbUrl}
                alt=""
                data-testid="draft-file-thumb"
                class="h-8 w-10 shrink-0 rounded-sm object-cover"
              />
            {:else}
              <Icon name="paperclip" size={14} class="shrink-0 text-text-secondary" />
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
            onclick={() => {
              if (firstSend.confirmFileForCurrentNode(item.attachmentId)) {
                onFilesChanged?.();
              }
            }}
          >
            Подтвердить
          </Button>
        {/if}

        {#if !firstSend.isInputFrozen}
          {#if item.status === "uploading"}
            <Button
              variant="ghost"
              size="xs"
              data-testid="draft-file-cancel-btn"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              onclick={() => firstSend.cancelUpload(item.attachmentId)}
            >
              Отменить
            </Button>
          {:else if item.status === "uncertain" && firstSend.attempt?.sessionId}
            <Button
              variant="secondary"
              size="xs"
              data-testid="draft-file-reconcile-btn"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={firstSend.busy}
              onclick={() => void firstSend.reconcileFile(item.attachmentId)}
            >
              Сверить
            </Button>
          {:else if item.status === "failed"}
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
              onclick={() => {
                if (firstSend.acknowledgeAndRemoveFile(item.attachmentId)) {
                  onFilesChanged?.();
                }
              }}
            >
              Убрать
            </Button>
          {:else if item.status !== "uploading"}
            <button
              type="button"
              disabled={firstSend.busy}
              aria-label="Убрать {displayName}"
              onclick={() => {
                if (firstSend.removeFile(item.attachmentId)) {
                  onFilesChanged?.();
                }
              }}
              class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-1'
                : 'h-6 w-6'}"
            >
              <Icon name="x" size={isPhone ? 16 : 13} />
            </button>
          {/if}
        {/if}
      </div>

      {#if rowIssueMessage}
        <p role="alert" class="px-2 pb-1.5 text-xs leading-snug text-status-danger">
          {rowIssueMessage}
        </p>
      {/if}
    </div>
  {/each}
</div>

<style>
  .draft-file-chip-btn {
    min-height: 2.375rem;
    padding: 0.375rem;
    gap: 0.4375rem;
    color: var(--zavod-text-secondary);
    font-family: var(--font-sans); font-size: 0.8125rem;
  }

  button.draft-file-chip-btn:hover {
    color: var(--zavod-text-primary);
  }

  .draft-file-chip-btn.is-compact {
    min-height: 44px;
  }

  @media (hover: none), (pointer: coarse), (max-width: 960px) {
    .draft-file-chip-btn {
      min-height: 44px;
    }
  }
</style>
