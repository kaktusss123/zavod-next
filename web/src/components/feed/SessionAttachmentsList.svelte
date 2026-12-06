<script lang="ts">
  import { formatFileSize } from "../../lib/attachmentPreview.js";
  import {
    isSessionUploadProblem,
    sessionUploadStatusLabel,
    type SessionUploadItem,
  } from "../../lib/sessionUploads.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    uploads: readonly SessionUploadItem[];
    canWrite: boolean;
    nodeSupportsDedup: boolean;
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
      <div
        data-testid="session-attachment-row"
        data-upload-status={item.status}
        class="rounded-lg border px-2.5 py-1.5 text-xs {item.status === 'failed' ||
        item.status === 'integrity_conflict'
          ? 'border-status-danger/35 bg-status-danger-soft'
          : hasProblem
            ? 'border-status-warning/35 bg-status-warning-soft'
            : 'border-border-subtle bg-bg-surface'}"
      >
        <div class="flex flex-wrap items-center justify-between gap-2">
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
            {#if item.sizeBytes > 0}
              <span class="shrink-0 text-[11px] text-text-faint">
                {formatFileSize(item.sizeBytes)}
              </span>
            {/if}
            <span class="shrink-0 text-[11px] text-text-muted">
              · {sessionUploadStatusLabel(item)}
            </span>
          </div>

          <div class="flex shrink-0 items-center gap-1">
            {#if item.status === "uncertain" && canDedup}
              <Button
                variant="secondary"
                size="xs"
                disabled={!canWrite || item.reconciling}
                onclick={() => onReconcile(item.localId)}
              >
                Сверить
              </Button>
              {#if item.file}
                <Button
                  variant="secondary"
                  size="xs"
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
                disabled={!canWrite}
                onclick={() => onRetry(item.localId)}
              >
                Повторить
              </Button>
            {:else if (item.status === "legacy_uncertain" || item.status === "integrity_conflict") && item.file}
              <Button
                variant="secondary"
                size="xs"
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
                disabled={item.reconciling}
                onclick={() => onRemove(item.localId)}
              >
                Убрать
              </Button>
            {:else}
              <button
                type="button"
                onclick={() => onRemove(item.localId)}
                class="inline-flex h-6 w-6 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-status-danger cursor-pointer"
                aria-label="Remove attachment {item.name}"
              >
                <Icon name="x" size={12} />
              </button>
            {/if}
          </div>
        </div>

        {#if item.error}
          <p role="alert" class="mt-1 pl-5 text-[11px] leading-snug text-status-danger">
            {item.error}
          </p>
        {/if}
      </div>
    {/each}
  </div>
{/if}
