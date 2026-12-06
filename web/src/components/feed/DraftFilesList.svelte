<script lang="ts">
  import { formatFileSize } from "../../lib/attachmentPreview.js";
  import { RECOVERY_DOWNGRADED_UPLOAD_REASON } from "../../lib/firstSendRecovery.js";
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
  let replaceTarget = $state<{
    attachmentId: string;
    mode: "replace" | "reattach";
  } | null>(null);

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
        return item.ref ? "Загружен" : "Принят, нужна сверка";
      case "failed":
        return "Ошибка загрузки";
      case "uncertain":
        if (firstSend.attempt?.supportsRecovery && !firstSend.targetNodeSupportsRecovery) {
          return "Статус неизвестен, сверка сейчас недоступна";
        }
        if (item.reattached) {
          return item.file
            ? "Выбран повторно, нужна проверка содержимого"
            : "Нужно выбрать файл снова для проверки содержимого";
        }
        return "Статус загрузки неизвестен";
      case "legacy_uncertain":
        return "Статус неизвестен, машина без сверки";
      case "integrity_conflict":
        return "Ошибка проверки файла";
      case "missing_after_reload":
        return "Файл потерян после перезагрузки";
      case "removed":
        return "Удалён";
    }
  }

  function triggerFilePicker(
    attachmentId: string,
    mode: "replace" | "reattach",
  ): void {
    replaceTarget = { attachmentId, mode };
    replaceInputEl?.click();
  }

  function handleReplaceFileChange(event: Event): void {
    const input = event.currentTarget as HTMLInputElement;
    const picked = input.files?.[0];
    const target = replaceTarget;
    replaceTarget = null;
    input.value = "";
    if (!picked || !target) return;
    if (target.mode === "reattach") {
      firstSend.reattachFileForRetry(target.attachmentId, picked);
    } else {
      firstSend.replaceFile(target.attachmentId, picked);
    }
  }
</script>

<input
  bind:this={replaceInputEl}
  type="file"
  class="hidden"
  onchange={handleReplaceFileChange}
/>

<div data-testid="draft-files-list" class="space-y-1.5">
  {#if needsNodeConfirmCount > 1}
    <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning">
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
      item.status === "legacy_uncertain" ||
      item.status === "integrity_conflict" ||
      item.status === "missing_after_reload" ||
      item.status === "needs_node_confirmation"}
    {@const sizeText =
      (item.file?.size ?? item.ref?.sizeBytes ?? 0) > 0
        ? formatFileSize(item.file?.size ?? item.ref?.sizeBytes)
        : ""}
    {@const recoveryDowngraded =
      Boolean(firstSend.attempt?.supportsRecovery) && !firstSend.targetNodeSupportsRecovery}
    {@const rowIssueMessage =
      item.status === "uncertain" && recoveryDowngraded
        ? RECOVERY_DOWNGRADED_UPLOAD_REASON
        : (item.issue?.message ?? null)}
    {@const statusText = fileStatusLabel(item)}
    {@const displayName = fileDisplayName(item, index)}
    <div
      data-testid="draft-file-row"
      data-file-status={item.status}
      class="rounded-lg border px-2.5 py-1.5 {isPhone ? 'text-[13px]' : 'text-xs'} {item.status === 'integrity_conflict' ||
      item.status === 'failed'
        ? 'border-status-danger/35 bg-status-danger-soft'
        : hasProblem
          ? 'border-status-warning/35 bg-status-warning-soft'
          : 'border-border-subtle bg-bg-surface'}"
    >
      <div class="flex flex-wrap items-center justify-between gap-2">
        {#if onPreviewFile && !firstSend.isInputFrozen && isPhone}
          <button
            type="button"
            data-testid="draft-file-preview-btn"
            aria-label="Просмотр файла {displayName}"
            onclick={(e) => onPreviewFile(item, index, e.currentTarget)}
            class="flex min-h-[44px] min-w-[44px] flex-1 items-center gap-2 rounded-md py-1 text-left transition-colors hover:bg-bg-hover/60 cursor-pointer"
          >
            <Icon
              name={item.status === "accepted"
                ? "circle-check"
                : item.status === "uploading"
                  ? "loader-circle"
                  : hasProblem
                    ? "triangle-alert"
                    : "paperclip"}
              size={15}
              class="shrink-0 {item.status === 'accepted'
                ? 'text-status-online'
                : item.status === 'uploading'
                  ? 'animate-spin text-text-muted'
                  : item.status === 'failed' || item.status === 'integrity_conflict'
                    ? 'text-status-danger'
                    : hasProblem
                      ? 'text-status-warning'
                      : 'text-text-secondary'}"
            />
            <span class="min-w-0 flex-1">
              <span class="block break-words text-[14px] leading-[19px] font-medium text-text-primary">
                {displayName}
              </span>
              <span class="block break-words text-[12px] leading-[16px] text-text-secondary">
                {#if sizeText}{sizeText} · {/if}{statusText}
              </span>
            </span>
          </button>
        {:else}
          <div class="flex min-w-0 flex-1 items-center gap-1.5 {isPhone ? 'min-h-[44px] py-1' : ''}">
            <Icon
              name={item.status === "accepted"
                ? "circle-check"
                : item.status === "uploading"
                  ? "loader-circle"
                  : hasProblem
                    ? "triangle-alert"
                    : "paperclip"}
              size={isPhone ? 15 : 13}
              class="shrink-0 {item.status === 'accepted'
                ? 'text-status-online'
                : item.status === 'uploading'
                  ? 'animate-spin text-text-muted'
                  : item.status === 'failed' || item.status === 'integrity_conflict'
                    ? 'text-status-danger'
                    : hasProblem
                      ? 'text-status-warning'
                      : 'text-text-secondary'}"
            />
            {#if isPhone}
              <div class="min-w-0 flex-1">
                <span class="block break-words text-[14px] leading-[19px] font-medium text-text-primary">
                  {displayName}
                </span>
                <span class="block break-words text-[12px] leading-[16px] text-text-secondary">
                  {#if sizeText}{sizeText} · {/if}{statusText}
                </span>
              </div>
            {:else}
              {#if onPreviewFile && !firstSend.isInputFrozen}
                <button
                  type="button"
                  data-testid="draft-file-preview-btn"
                  aria-label="Просмотр файла {displayName}"
                  onclick={(e) => onPreviewFile(item, index, e.currentTarget)}
                  class="min-w-0 truncate text-left font-medium text-text-primary underline-offset-2 hover:underline cursor-pointer"
                >
                  {displayName}
                </button>
              {:else}
                <span class="truncate font-medium text-text-primary">
                  {displayName}
                </span>
              {/if}
              {#if sizeText}
                <span class="shrink-0 text-[11px] text-text-faint">
                  {sizeText}
                </span>
              {/if}
              <span class="shrink-0 text-[11px] text-text-muted">
                · {statusText}
              </span>
            {/if}
          </div>
        {/if}

        <div class="flex shrink-0 flex-wrap items-center gap-1">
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
            {#if item.status === "failed" || item.status === "missing_after_reload"}
              <Button
                variant="secondary"
                size="xs"
                class={isPhone ? "min-h-[44px] px-3" : ""}
                disabled={firstSend.busy}
                onclick={() => triggerFilePicker(item.attachmentId, "replace")}
              >
                Выбрать заново
              </Button>
            {:else if item.status === "legacy_uncertain" || (item.status === "integrity_conflict" && !recoveryDowngraded)}
              <Button
                variant="secondary"
                size="xs"
                class={isPhone ? "min-h-[44px] px-3" : ""}
                disabled={firstSend.busy}
                onclick={() => triggerFilePicker(item.attachmentId, "replace")}
              >
                Загрузить заново
              </Button>
            {:else if item.status === "uncertain" && item.file === null && firstSend.targetNodeSupportsRecovery}
              <Button
                variant="secondary"
                size="xs"
                class={isPhone ? "min-h-[44px] px-3" : ""}
                disabled={firstSend.busy}
                onclick={() => triggerFilePicker(item.attachmentId, "reattach")}
              >
                Прикрепить тот же файл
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
                class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-status-danger disabled:opacity-40 cursor-pointer {isPhone
                  ? 'h-11 w-11'
                  : 'h-6 w-6 text-text-muted'}"
              >
                <Icon name="x" size={isPhone ? 16 : 12} />
              </button>
            {/if}
          {/if}
        </div>
      </div>

      {#if rowIssueMessage}
        <p role="alert" class="mt-1 pl-5 text-[12px] leading-snug text-status-danger">
          {rowIssueMessage}
        </p>
      {/if}
    </div>
  {/each}
</div>
