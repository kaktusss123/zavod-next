<script lang="ts">
  import type { ProcessRestartAvailability } from "../../lib/queuePresentation.js";
  import type { QueueResumeState } from "../../stores/queue.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    showPausedQueueChrome: boolean;
    resume: QueueResumeState;
    canWrite: boolean;
    writeDisabledReason: string | null;
    restartAvailability: ProcessRestartAvailability;
    restarting: boolean;
    resyncing: boolean;
    isPhone?: boolean;
    onResume: () => void;
    onDismissResumeError: () => void;
    onRestart?: () => void;
    onResync?: () => void;
  }

  let {
    showPausedQueueChrome,
    resume,
    canWrite,
    writeDisabledReason,
    restartAvailability,
    restarting,
    resyncing,
    isPhone = false,
    onResume,
    onDismissResumeError,
    onRestart,
    onResync,
  }: Props = $props();

  const touchActionClass = $derived(
    isPhone ? "min-h-[44px] min-w-[44px] px-3" : "",
  );
</script>

<div data-testid="feed-queue-resume-block" class="space-y-2 pt-2 pb-3">
  {#if showPausedQueueChrome}
    <Tooltip
      disabled={canWrite && !resume.busy}
      text={writeDisabledReason ?? "Возобновление очереди…"}
      placement="top"
    >
      <button
        type="button"
        data-testid="queue-resume-btn"
        aria-label="Возобновить очередь"
        disabled={!canWrite || resume.busy}
        onclick={onResume}
        class="inline-flex items-center justify-center gap-1.5 rounded-lg border border-border-default bg-bg-surface text-[13px] text-text-primary transition-colors hover:border-border-strong hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
          ? 'min-h-[44px] min-w-[44px] px-3.5 py-2'
          : 'min-h-[32px] px-3 py-1.5'}"
      >
        {#if resume.busy}
          <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
        {/if}
        Возобновить очередь
      </button>
    </Tooltip>
  {/if}

  {#if resume.error || resume.uncertain || resume.restartRequired}
    <div
      role="alert"
      data-testid="queue-resume-error"
      data-restart-required={resume.restartRequired ? "true" : "false"}
      class="flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs {resume.uncertain
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
    >
      <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
        {resume.error ?? "Не удалось возобновить очередь."}
      </span>
      <div class="flex shrink-0 flex-wrap items-center gap-1.5">
        {#if resume.restartRequired && onRestart}
          <Tooltip
            disabled={restartAvailability.allowed && !restarting}
            text={restartAvailability.reason ?? "Перезапуск процесса выполняется…"}
            placement="top"
          >
            <Button
              variant="warning"
              size="xs"
              data-testid="queue-resume-restart-btn"
              class={touchActionClass}
              disabled={!restartAvailability.allowed || restarting}
              onclick={onRestart}
            >
              <Icon
                name="refresh-cw"
                size={12}
                class={restarting ? "motion-safe:animate-spin" : ""}
              />
              Перезапустить процесс
            </Button>
          </Tooltip>
        {/if}
        {#if resume.uncertain && onResync}
          <Button
            variant="warning"
            size="xs"
            class={touchActionClass}
            disabled={resyncing}
            onclick={onResync}
          >
            <Icon
              name="refresh-cw"
              size={12}
              class={resyncing ? "motion-safe:animate-spin" : ""}
            />
            Сверить
          </Button>
        {/if}
        <Button
          variant="ghost"
          size="xs"
          class={touchActionClass}
          onclick={onDismissResumeError}
        >
          Скрыть
        </Button>
      </div>
    </div>
  {/if}
</div>
