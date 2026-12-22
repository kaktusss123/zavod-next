<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import type { AttachmentRef } from "../../gen/client.js";
  import {
    formatFileSize,
    isSafeRasterImage,
  } from "../../lib/attachmentPreview.js";
  import {
    isSessionUploadProblem,
    resolveSessionUploadError,
    sessionUploadStatusLabel,
    type SessionUploadItem,
  } from "../../lib/sessionUploads.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    uploads: readonly SessionUploadItem[];
    canWrite: boolean;
    isPhone?: boolean;
    resolveAttachmentUrl?: (att: AttachmentRef) => string | null;
    onPreview: (item: SessionUploadItem, triggerEl: HTMLElement | null) => void;
    onCancel?: (localId: string) => void;
    onReconcile: (localId: string) => void;
    onRetry: (localId: string) => void;
    onReuploadAsNew: (localId: string) => void;
    onRemove: (localId: string) => void;
  }

  let {
    uploads,
    canWrite,
    isPhone = false,
    resolveAttachmentUrl,
    onPreview,
    onCancel,
    onReconcile,
    onRetry,
    onReuploadAsNew,
    onRemove,
  }: Props = $props();

  let brokenThumbUrls = $state<Record<string, true>>({});
  let localThumbUrls = $state<Record<string, string>>({});
  const thumbCache: Record<string, { file: File; url: string }> = {};

  function revokeUrl(url: string): void {
    if (typeof URL.revokeObjectURL === "function") {
      URL.revokeObjectURL(url);
    }
  }

  function isRasterUpload(item: SessionUploadItem): boolean {
    return isSafeRasterImage({
      type: item.ref?.mimeType || item.mimeType,
      name: item.ref?.name || item.name,
    });
  }

  function resolveRemoteThumbUrl(item: SessionUploadItem): string | null {
    if (!item.ref || !resolveAttachmentUrl || !isRasterUpload(item)) return null;
    return resolveAttachmentUrl(item.ref);
  }

  $effect(() => {
    const activeIds: Record<string, true> = {};
    const activeUrls: Record<string, true> = {};
    let changed = false;

    for (const item of uploads) {
      activeIds[item.localId] = true;
      const remoteUrl = resolveRemoteThumbUrl(item);
      if (remoteUrl) {
        activeUrls[remoteUrl] = true;
      }
      const file = item.file;
      const needsLocalUrl =
        !remoteUrl &&
        file !== null &&
        isSafeRasterImage(file) &&
        typeof URL.createObjectURL === "function";
      const existing = thumbCache[item.localId];

      if (needsLocalUrl && file) {
        if (existing && existing.file === file) {
          activeUrls[existing.url] = true;
          continue;
        }
        if (existing) revokeUrl(existing.url);
        const url = URL.createObjectURL(file);
        thumbCache[item.localId] = { file, url };
        activeUrls[url] = true;
        changed = true;
      } else if (existing) {
        revokeUrl(existing.url);
        delete thumbCache[item.localId];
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
      localThumbUrls = next;
    }

    untrack(() => {
      const brokenKeys = Object.keys(brokenThumbUrls);
      if (brokenKeys.some((url) => !activeUrls[url])) {
        const nextBroken: Record<string, true> = {};
        for (const url of brokenKeys) {
          if (activeUrls[url]) nextBroken[url] = true;
        }
        brokenThumbUrls = nextBroken;
      }
    });
  });

  onDestroy(() => {
    for (const id of Object.keys(thumbCache)) {
      revokeUrl(thumbCache[id].url);
      delete thumbCache[id];
    }
  });
</script>

{#if uploads.length > 0}
  <div data-testid="session-attachments-list" class="flex flex-wrap items-center gap-2 px-1 pb-2">
    {#each uploads as item (item.localId)}
      {@const hasProblem = isSessionUploadProblem(item.status)}
      {@const inFlight = item.status === "uploading" || item.reconciling}
      {@const sizeText = item.sizeBytes > 0 ? formatFileSize(item.sizeBytes) : ""}
      {@const statusText = sessionUploadStatusLabel(item)}
      {@const effectiveError = resolveSessionUploadError(item)}
      {@const candidateThumbUrl =
        resolveRemoteThumbUrl(item) ?? localThumbUrls[item.localId] ?? null}
      {@const thumbUrl =
        candidateThumbUrl && !brokenThumbUrls[candidateThumbUrl]
          ? candidateThumbUrl
          : null}
      <div
        data-testid="session-attachment-row"
        data-upload-status={item.status}
        class="inline-flex max-w-full flex-col overflow-hidden rounded-lg border text-[0.8125rem] leading-[1.125rem] {item.status === 'failed' ||
        item.status === 'integrity_conflict'
          ? 'border-status-danger/35 bg-status-danger-soft text-text-primary'
          : hasProblem
            ? 'border-status-warning/35 bg-status-warning-soft text-text-primary'
            : 'border-border-default bg-status-running-soft text-text-primary'}"
      >
        <div class="flex max-w-full flex-wrap items-center gap-1 pr-1.5">
          {#if inFlight}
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

          <Tooltip
            text={item.name}
            detail={sizeText ? `${sizeText} · ${statusText}` : statusText}
            placement="top"
          >
            <button
              type="button"
              data-testid="session-attachment-preview-btn"
              aria-label="Просмотр файла {item.name}"
              onclick={(e) => onPreview(item, e.currentTarget)}
              class="session-attachment-chip-btn inline-flex min-w-0 max-w-[15rem] items-center text-left transition-colors hover:text-text-primary cursor-pointer {isPhone
                ? 'is-compact min-h-[44px]'
                : ''}"
            >
              {#if thumbUrl}
                <img
                  src={thumbUrl}
                  alt=""
                  data-testid="session-attachment-thumb"
                  onerror={() => {
                    brokenThumbUrls = { ...brokenThumbUrls, [thumbUrl]: true };
                  }}
                  class="h-8 w-10 shrink-0 rounded-sm object-cover"
                />
              {:else}
                <Icon name="paperclip" size={14} class="shrink-0 text-text-secondary" />
              {/if}
              <span class="min-w-0 truncate">{item.name}</span>
            </button>
          </Tooltip>

          {#if item.status === "uploading" && onCancel}
            <Button
              variant="ghost"
              size="xs"
              data-testid="session-attachment-cancel-btn"
              class={isPhone ? "min-h-[44px] px-3" : ""}
              onclick={() => onCancel(item.localId)}
            >
              Отменить
            </Button>
          {:else if item.status === "uncertain"}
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
              class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-1'
                : 'h-6 w-6'}"
              aria-label="Remove attachment {item.name}"
            >
              <Icon name="x" size={isPhone ? 16 : 13} />
            </button>
          {/if}
        </div>

        {#if effectiveError}
          <p role="alert" class="px-2 pb-1.5 text-xs leading-snug text-status-danger">
            {effectiveError}
          </p>
        {/if}
      </div>
    {/each}
  </div>
{/if}

<style>
  .session-attachment-chip-btn {
    min-height: 2.375rem;
    padding: 0.375rem;
    gap: 0.4375rem;
    color: var(--zavod-text-secondary);
    font-family: var(--font-sans); font-size: 0.8125rem;
  }

  .session-attachment-chip-btn:hover {
    color: var(--zavod-text-primary);
  }

  .session-attachment-chip-btn.is-compact {
    min-height: 44px;
  }

  @media (hover: none), (pointer: coarse), (max-width: 960px) {
    .session-attachment-chip-btn {
      min-height: 44px;
    }
  }
</style>
