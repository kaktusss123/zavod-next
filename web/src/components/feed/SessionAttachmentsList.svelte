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
    nodeSupportsDedup: boolean;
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
    nodeSupportsDedup,
    isPhone = false,
    onPreview,
    onReconcile,
    onRetry,
    onReuploadAsNew,
    onRemove,
  }: Props = $props();
</script>

{#if uploads.length > 0}
  <div data-testid="session-attachments-list" class="space-y-1.5">
    {#each uploads as item (item.localId)}
      {@const hasProblem = isSessionUploadProblem(item.status)}
      {@const canDedup = item.supportsDedup && nodeSupportsDedup}
      {@const inFlight = item.status === "uploading" || item.reconciling}
      {@const sizeText = item.sizeBytes > 0 ? formatFileSize(item.sizeBytes) : ""}
      {@const statusText = sessionUploadStatusLabel(item, nodeSupportsDedup)}
      {@const effectiveError = resolveSessionUploadError(item, nodeSupportsDedup)}
      <div
        data-testid="session-attachment-row"
        data-upload-status={item.status}
        class="rounded-lg border px-2.5 py-1.5 {isPhone ? 'text-[13px]' : 'text-xs'} {item.status === 'failed' ||
        item.status === 'integrity_conflict'
          ? 'border-status-danger/35 bg-status-danger-soft'
          : hasProblem
            ? 'border-status-warning/35 bg-status-warning-soft'
            : 'border-border-subtle bg-bg-surface'}"
      >
        <div class="flex flex-wrap items-center justify-between gap-2">
          {#if isPhone}
            <button
              type="button"
              data-testid="session-attachment-preview-btn"
              aria-label="Просмотр файла {item.name}"
              onclick={(e) => onPreview(item, e.currentTarget)}
              class="flex min-h-[44px] min-w-[44px] flex-1 items-center gap-2 rounded-md py-1 text-left transition-colors hover:bg-bg-hover/60 cursor-pointer"
            >
              <Icon
                name={item.status === "accepted"
                  ? "circle-check"
                  : item.status === "uploading" || item.reconciling
                    ? "loader-circle"
                    : hasProblem
                      ? "triangle-alert"
                      : "paperclip"}
                size={15}
                class="shrink-0 {item.status === 'accepted'
                  ? 'text-status-online'
                  : item.status === 'uploading' || item.reconciling
                    ? 'animate-spin text-text-muted'
                    : item.status === 'failed' || item.status === 'integrity_conflict'
                      ? 'text-status-danger'
                      : hasProblem
                        ? 'text-status-warning'
                        : 'text-text-secondary'}"
              />
              <span class="min-w-0 flex-1">
                <span class="block break-words text-[14px] leading-[19px] font-medium text-text-primary">
                  {item.name}
                </span>
                <span class="block break-words text-[12px] leading-[16px] text-text-secondary">
                  {#if sizeText}{sizeText} · {/if}{statusText}
                </span>
              </span>
            </button>
          {:else}
            <div class="flex min-w-0 flex-1 items-center gap-1.5">
              <Icon
                name={item.status === "accepted"
                  ? "circle-check"
                  : item.status === "uploading" || item.reconciling
                    ? "loader-circle"
                    : hasProblem
                      ? "triangle-alert"
                      : "paperclip"}
                size={13}
                class="shrink-0 {item.status === 'accepted'
                  ? 'text-status-online'
                  : item.status === 'uploading' || item.reconciling
                    ? 'animate-spin text-text-muted'
                    : item.status === 'failed' || item.status === 'integrity_conflict'
                      ? 'text-status-danger'
                      : hasProblem
                        ? 'text-status-warning'
                        : 'text-text-secondary'}"
              />
              <button
                type="button"
                data-testid="session-attachment-preview-btn"
                aria-label="Просмотр файла {item.name}"
                onclick={(e) => onPreview(item, e.currentTarget)}
                class="min-w-0 truncate text-left font-medium text-text-primary underline-offset-2 hover:underline cursor-pointer"
              >
                {item.name}
              </button>
              {#if sizeText}
                <span class="shrink-0 text-[11px] text-text-faint">
                  {sizeText}
                </span>
              {/if}
              <span class="shrink-0 text-[11px] text-text-muted">
                · {statusText}
              </span>
            </div>
          {/if}

          <div class="flex shrink-0 flex-wrap items-center gap-1">
            {#if item.status === "uncertain" && canDedup}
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
            {:else if (item.status === "legacy_uncertain" || item.status === "integrity_conflict" || (item.status === "uncertain" && !canDedup)) && item.file}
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

            {#if item.status === "uncertain" || item.status === "legacy_uncertain" || item.status === "integrity_conflict"}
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
                class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-status-danger disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                  ? 'h-11 w-11'
                  : 'h-6 w-6 text-text-muted'}"
                aria-label="Remove attachment {item.name}"
              >
                <Icon name="x" size={isPhone ? 16 : 12} />
              </button>
            {/if}
          </div>
        </div>

        {#if effectiveError}
          <p role="alert" class="mt-1 pl-5 text-[12px] leading-snug text-status-danger">
            {effectiveError}
          </p>
        {/if}
      </div>
    {/each}
  </div>
{/if}
