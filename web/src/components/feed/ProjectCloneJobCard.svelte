<script lang="ts">
  import type { ProjectCloneJob } from "../../gen/client.js";
  import {
    formatCloneElapsed,
    formatCloneErrorMessage,
    formatClonePhaseLabel,
    formatCloneTelemetry,
  } from "../../lib/cloneUrl.js";
  import { formatCompactProjectPath } from "../../lib/projectPaths.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    job: ProjectCloneJob;
    homeDir?: string | null;
    elapsedMs: number;
    silentMs?: number;
    stalled?: boolean;
    nodeOffline?: boolean;
    cancelling?: boolean;
    isSelected?: boolean;
    isPending?: boolean;
    isPhone?: boolean;
    onStop?: (job: ProjectCloneJob) => void;
    onDismiss?: (job: ProjectCloneJob) => void;
    onAttach?: (path: string, job: ProjectCloneJob) => void;
    onRetry?: (job: ProjectCloneJob) => void;
    onEdit?: (job: ProjectCloneJob) => void;
  }

  let {
    job,
    homeDir = null,
    elapsedMs,
    silentMs = 0,
    stalled = false,
    nodeOffline = false,
    cancelling = false,
    isSelected = false,
    isPending = false,
    isPhone = false,
    onStop,
    onDismiss,
    onAttach,
    onRetry,
    onEdit,
  }: Props = $props();

  const isRunning = $derived(job.state === "running");
  const isCompleted = $derived(job.state === "completed");
  const isFailed = $derived(job.state === "failed");

  const compactDest = $derived(formatCompactProjectPath(job.destination, homeDir));
  const percent = $derived(
    isRunning ? job.progress?.percent : isCompleted ? 100 : undefined,
  );
  const indeterminate = $derived(isRunning && percent === undefined);
  const phaseLabel = $derived(
    isCompleted
      ? isSelected
        ? "Клонирован и привязан"
        : isPending
          ? "Привязка…"
          : "Клонирован"
      : formatClonePhaseLabel(job.progress?.phase, job.url),
  );
  const telemetryText = $derived(
    isCompleted
      ? formatCloneElapsed(elapsedMs)
      : formatCloneTelemetry(job.progress, elapsedMs),
  );
  const silentSeconds = $derived(Math.max(1, Math.floor(silentMs / 1000)));
  const formattedError = $derived(
    isFailed ? formatCloneErrorMessage(job.error ?? "", job.destination) : null,
  );
  const attachedPath = $derived(job.project?.path ?? job.destination);

  const cardToneClass = $derived(
    isFailed
      ? "border-status-danger/35 bg-status-danger-soft"
      : isCompleted
        ? "border-status-running/30 bg-status-running-soft"
        : nodeOffline || stalled
          ? "border-status-warning/35 bg-status-warning-soft"
          : "border-border-default bg-bg-elevated",
  );
</script>

<div
  data-testid="project-clone-job-card"
  data-clone-job-id={job.id}
  data-clone-state={job.state}
  aria-live="polite"
  class="space-y-1.5 rounded-lg border px-2.5 py-2 transition-colors {cardToneClass}"
>
  <div class="flex items-start justify-between gap-2">
    <div class="min-w-0 flex-1">
      <div class="flex items-center gap-1.5">
        {#if isRunning}
          <span
            aria-hidden="true"
            class="h-1.5 w-1.5 shrink-0 rounded-full {nodeOffline || stalled
              ? 'bg-status-warning'
              : 'zavod-clone-dot-pulse bg-status-running'}"
          ></span>
        {:else if isCompleted}
          <Icon name="check" size={12} class="shrink-0 text-status-running" />
        {:else}
          <Icon name="circle-alert" size={12} class="shrink-0 text-status-danger" />
        {/if}
        <span class="truncate font-mono text-[0.8125rem] font-semibold text-text-primary">
          {job.folderName}
        </span>
      </div>
      <Tooltip text={job.destination} placement="bottom" class="block min-w-0">
        <div class="truncate font-mono text-[0.6875rem] text-text-muted">
          {compactDest}
        </div>
      </Tooltip>
    </div>

    <div class="flex shrink-0 items-center gap-1">
      {#if isRunning && onStop}
        <button
          type="button"
          disabled={cancelling || nodeOffline}
          data-testid="project-clone-stop"
          aria-label="Остановить клонирование {job.folderName}"
          onclick={() => onStop?.(job)}
          class="inline-flex items-center gap-1 rounded-md border border-border-default bg-transparent px-2 text-[0.6875rem] font-medium text-text-secondary transition-colors hover:border-status-danger/40 hover:bg-status-danger-soft hover:text-status-danger focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
            ? 'min-h-[44px] px-2.5'
            : 'h-6'}"
        >
          {#if cancelling}
            <Icon name="loader-circle" size={11} class="animate-spin" />
          {/if}
          <span>Остановить</span>
        </button>
      {:else if isCompleted}
        {#if !isSelected && onAttach}
          <button
            type="button"
            disabled={isPending}
            data-testid="project-clone-attach"
            onclick={() => onAttach?.(attachedPath, job)}
            class="inline-flex items-center gap-1 rounded-md bg-primary-bg px-2 text-[0.6875rem] font-semibold text-primary-fg transition-colors hover:bg-primary-bg-hover focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-55 cursor-pointer {isPhone
              ? 'min-h-[44px] px-3'
              : 'h-6'}"
          >
            {#if isPending}
              <Icon name="loader-circle" size={11} class="animate-spin" />
            {/if}
            <span>Привязать</span>
          </button>
        {/if}
        {#if onDismiss}
          <button
            type="button"
            data-testid="project-clone-dismiss"
            aria-label="Скрыть статус клонирования {job.folderName}"
            onclick={() => onDismiss?.(job)}
            class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-6 w-6'}"
          >
            <Icon name="x" size={12} />
          </button>
        {/if}
      {:else if isFailed && onDismiss}
        <button
          type="button"
          data-testid="project-clone-dismiss"
          aria-label="Скрыть ошибку клонирования {job.folderName}"
          onclick={() => onDismiss?.(job)}
          class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-6 w-6'}"
        >
          <Icon name="x" size={12} />
        </button>
      {/if}
    </div>
  </div>

  {#if isRunning || isCompleted}
    <div
      role="progressbar"
      aria-label="Клонирование {job.folderName}"
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={percent}
      data-testid="project-clone-progressbar"
      class="relative h-1 w-full overflow-hidden rounded-full bg-bg-code"
    >
      {#if indeterminate}
        <div
          class="zavod-clone-indet h-full w-1/3 rounded-full {nodeOffline || stalled
            ? 'bg-status-warning'
            : 'bg-accent'}"
        ></div>
      {:else}
        <div
          class="h-full rounded-full transition-[width] duration-200 {isCompleted
            ? 'bg-status-running'
            : nodeOffline || stalled
              ? 'bg-status-warning'
              : 'bg-accent'}"
          style="width: {percent ?? 0}%;"
        ></div>
      {/if}
    </div>

    <div class="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5 text-xs">
      <span
        data-testid="project-clone-phase"
        class="font-medium {isCompleted ? 'text-status-running' : 'text-text-secondary'}"
      >
        {phaseLabel}
      </span>
      <span
        data-testid="project-clone-telemetry"
        class="font-mono text-[0.6875rem] tabular-nums text-text-muted"
      >
        {telemetryText}
      </span>
    </div>

    {#if isRunning && nodeOffline}
      <div
        data-testid="project-clone-offline-notice"
        class="text-[0.6875rem] leading-snug text-status-warning"
      >
        Машина не в сети — статус обновится после переподключения.
      </div>
    {:else if isRunning && stalled}
      <div
        data-testid="project-clone-stalled-notice"
        class="text-[0.6875rem] leading-snug tabular-nums text-status-warning"
      >
        Нет новых данных {silentSeconds} с — медленное соединение или ожидание ответа сервера.
      </div>
    {/if}
  {:else if isFailed && formattedError}
    <div data-testid="project-clone-failed-msg" class="space-y-1 text-xs leading-snug">
      <div class="break-words text-status-danger">{formattedError.message}</div>
      {#if formattedError.hint}
        <div class="text-[0.6875rem] text-text-secondary">{formattedError.hint}</div>
      {/if}
      <div class="flex flex-wrap items-center gap-1.5 pt-1">
        {#if formattedError.conflictPath && onAttach}
          <button
            type="button"
            data-testid="project-clone-use-existing"
            onclick={() => onAttach?.(formattedError.conflictPath!, job)}
            class="inline-flex items-center gap-1 rounded-md bg-primary-bg px-2.5 text-xs font-medium text-primary-fg transition-colors hover:bg-primary-bg-hover cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-6'}"
          >
            <Icon name="check" size={11} />
            <span>Выбрать существующую папку</span>
          </button>
        {/if}
        {#if onRetry}
          <button
            type="button"
            data-testid="project-clone-retry"
            onclick={() => onRetry?.(job)}
            class="inline-flex items-center gap-1 rounded-md bg-bg-surface px-2.5 text-xs font-medium text-text-primary transition-colors hover:bg-bg-elevated cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-6'}"
          >
            <span>Повторить</span>
          </button>
        {/if}
        {#if onEdit}
          <button
            type="button"
            data-testid="project-clone-edit"
            onclick={() => onEdit?.(job)}
            class="inline-flex items-center gap-1 rounded-md border border-border-default px-2 text-xs font-medium text-text-secondary transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-6'}"
          >
            <span>Изменить</span>
          </button>
        {/if}
      </div>
    </div>
  {/if}
</div>

<style>
  .zavod-clone-dot-pulse {
    animation: zavodClonePulse 1.6s ease-in-out infinite;
  }

  .zavod-clone-indet {
    animation: zavodCloneIndet 1.35s cubic-bezier(0.4, 0, 0.2, 1) infinite;
  }

  @keyframes zavodClonePulse {
    0%,
    100% {
      opacity: 1;
    }
    50% {
      opacity: 0.4;
    }
  }

  @keyframes zavodCloneIndet {
    0% {
      transform: translateX(-110%);
    }
    100% {
      transform: translateX(310%);
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-clone-dot-pulse,
    .zavod-clone-indet {
      animation: none;
    }
  }
</style>
