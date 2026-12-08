<script lang="ts">
  import { formatFileSize } from "../../lib/attachmentPreview.js";
  import {
    isSessionUploadProblem,
    resolveSessionUploadError,
    sessionUploadStatusLabel,
    type SessionUploadItem,
  } from "../../lib/sessionUploads.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    uploads: readonly SessionUploadItem[];
    canWrite: boolean;
    isPhone?: boolean;
    onPreview: (item: SessionUploadItem, triggerEl: HTMLElement | null) => void;
    onReconcile: (localId: string) => void;
    onRetry: (localId: string) => void;
    onReuploadAsNew: (localId: string) => void;
    onRemove: (localId: string) => void;
  }

  let {
    uploads,
    canWrite,
    isPhone = false,
    onPreview,
    onReconcile,
    onRetry,
    onReuploadAsNew,
    onRemove,
  }: Props = $props();
</script>

{#if uploads.length > 0}
  <div data-testid="session-attachments-list" class="flex flex-wrap items-center gap-2 px-1 pb-2">
    {#each uploads as item (item.localId)}
      {@const hasProblem = isSessionUploadProblem(item.status)}
      {@const inFlight = item.status === "uploading" || item.reconciling}
      {@const sizeText = item.sizeBytes > 0 ? formatFileSize(item.sizeBytes) : ""}
      {@const statusText = sessionUploadStatusLabel(item)}
      {@const effectiveError = resolveSessionUploadError(item)}
      <div
        data-testid="session-attachment-row"
        data-upload-status={item.status}
        title={sizeText ? `${item.name} · ${sizeText} · ${statusText}` : `${item.name} · ${statusText}`}
        class="inline-flex max-w-full flex-col rounded-[12px] border text-[13px] leading-[18px] {isPhone ? 'px-2.5 py-1' : 'px-3 py-1.5'} {item.status === 'failed' ||
        item.status === 'integrity_conflict'
          ? 'border-status-danger/35 bg-status-danger-soft text-[#ecebe6]'
          : hasProblem
            ? 'border-status-warning/35 bg-status-warning-soft text-[#ecebe6]'
            : 'border-[#303030] bg-[#181917] text-[#ecebe6]'}"
      >
        <div class="flex max-w-full flex-wrap items-center gap-2">
          {#if inFlight}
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

          <button
            type="button"
            data-testid="session-attachment-preview-btn"
            aria-label="Просмотр файла {item.name}"
            onclick={(e) => onPreview(item, e.currentTarget)}
            class="min-w-0 max-w-[220px] truncate text-left text-[#ecebe6] underline-offset-2 hover:text-white hover:underline cursor-pointer {isPhone
              ? 'inline-flex min-h-[44px] items-center'
              : ''}"
          >
            {item.name}
          </button>

          {#if item.status === "uncertain"}
            <Button
              variant="secondary"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={!canWrite || item.reconciling}
              onclick={() => onReconcile(item.localId)}
            >
              Сверить
            </Button>
            {#if item.file}
              <Button
                variant="secondary"
                size="xs"
                class={isPhone ? "min-h-[44px] px-3" : ""}
                disabled={!canWrite || item.reconciling}
                onclick={() => onRetry(item.localId)}
              >
                Повторить
              </Button>
            {/if}
          {:else if item.status === "failed" && item.file}
            <Button
              variant="secondary"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={!canWrite}
              onclick={() => onRetry(item.localId)}
            >
              Повторить
            </Button>
          {:else if item.status === "integrity_conflict" && item.file}
            <Button
              variant="secondary"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={!canWrite}
              onclick={() => onReuploadAsNew(item.localId)}
            >
              Загрузить заново
            </Button>
          {/if}

          {#if item.status === "uncertain" || item.status === "integrity_conflict"}
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              disabled={inFlight}
              onclick={() => onRemove(item.localId)}
            >
              Убрать
            </Button>
          {:else}
            <button
              type="button"
              disabled={inFlight}
              onclick={() => onRemove(item.localId)}
              class="inline-flex shrink-0 items-center justify-center rounded-md text-[#b5b4ae] transition-colors hover:bg-[#2a2b27] hover:text-white disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-1.5'
                : 'h-5 w-5 -mr-1'}"
              aria-label="Remove attachment {item.name}"
            >
              <Icon name="x" size={isPhone ? 16 : 13} />
            </button>
          {/if}
        </div>

        {#if effectiveError}
          <p role="alert" class="mt-1 text-[12px] leading-snug text-status-danger">
            {effectiveError}
          </p>
        {/if}
      </div>
    {/each}
  </div>
{/if}
