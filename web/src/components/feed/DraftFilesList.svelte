<script lang="ts">
  import { formatFileSize } from "../../lib/attachmentPreview.js";
  import {
    requiresExplicitRemoval,
    type FirstSendFile,
  } from "../../lib/firstSendState.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    firstSend: FirstSendStore;
    files: readonly FirstSendFile[];
    isPhone?: boolean;
    onPreviewFile?: (item: FirstSendFile, index: number, triggerEl: HTMLElement | null) => void;
  }

  let { firstSend, files, isPhone = false, onPreviewFile }: Props = $props();

  let replaceInputEl = $state<HTMLInputElement | null>(null);
  let replaceTargetId = $state<string | null>(null);

  const needsNodeConfirmCount = $derived(
    files.filter((f) => f.status === "needs_node_confirmation").length,
  );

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
    <div
      data-testid="draft-file-row"
      data-file-status={item.status}
      title={sizeText ? `${displayName} · ${sizeText} · ${statusText}` : `${displayName} · ${statusText}`}
      class="inline-flex max-w-full flex-col rounded-[12px] border text-[13px] leading-[18px] {isPhone ? 'px-2.5 py-1' : 'px-3 py-1.5'} {item.status === 'integrity_conflict' ||
      item.status === 'failed'
        ? 'border-status-danger/35 bg-status-danger-soft text-[#ecebe6]'
        : hasProblem
          ? 'border-status-warning/35 bg-status-warning-soft text-[#ecebe6]'
          : 'border-[#303030] bg-[#181917] text-[#ecebe6]'}"
    >
      <div class="flex max-w-full flex-wrap items-center gap-2">
        {#if item.status === "uploading"}
          <Icon name="loader-circle" size={13} class="shrink-0 animate-spin text-text-muted" />
        {:else if hasProblem}
          <Icon
            name="triangle-alert"
            size={13}
            class="shrink-0 {item.status === 'failed' || item.status === 'integrity_conflict'
              ? 'text-status-danger'
              : 'text-status-warning'}"
          />
        {/if}

        {#if onPreviewFile && !firstSend.isInputFrozen}
          <button
            type="button"
            data-testid="draft-file-preview-btn"
            aria-label="Просмотр файла {displayName}"
            onclick={(e) => onPreviewFile(item, index, e.currentTarget)}
            class="min-w-0 max-w-[220px] truncate text-left text-[#ecebe6] underline-offset-2 hover:text-white hover:underline cursor-pointer {isPhone
              ? 'inline-flex min-h-[44px] items-center'
              : ''}"
          >
            {displayName}
          </button>
        {:else}
          <span class="min-w-0 max-w-[220px] truncate text-[#ecebe6]">
            {displayName}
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
              aria-label="Удалить файл {displayName}"
              onclick={() => firstSend.removeFile(item.attachmentId)}
              class="inline-flex shrink-0 items-center justify-center rounded-md text-[#b5b4ae] transition-colors hover:bg-[#2a2b27] hover:text-white disabled:opacity-40 cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-1.5'
                : 'h-5 w-5 -mr-1'}"
            >
              <Icon name="x" size={isPhone ? 16 : 13} />
            </button>
          {/if}
        {/if}
      </div>

      {#if rowIssueMessage}
        <p role="alert" class="mt-1 text-[12px] leading-snug text-status-danger">
          {rowIssueMessage}
        </p>
      {/if}
    </div>
  {/each}
</div>
