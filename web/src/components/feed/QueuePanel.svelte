<script lang="ts">
  import type { NodeCursor } from "../../gen/client.js";
  import {
    OLD_NODE_GUARDED_RESUME_LIMITATION,
    type ProcessRestartAvailability,
  } from "../../lib/queuePresentation.js";
  import type { QueueResumeState } from "../../stores/queue.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    addressKey: string;
    showPausedQueueChrome: boolean;
    showOldNodeResumeLimitation: boolean;
    supportsGuardedResume: boolean;
    resumeCursor: NodeCursor | null;
    resume: QueueResumeState;
    canWrite: boolean;
    writeDisabledReason: string | null;
    restartAvailability: ProcessRestartAvailability;
    restarting: boolean;
    suppressRestartButton?: boolean;
    resyncing: boolean;
    isPhone?: boolean;
    onResume: (cursor: NodeCursor) => void;
    onDismissResumeError: () => void;
    onRestart?: () => void;
    onResync?: () => void;
  }

  interface ResumeGestureSnapshot {
    readonly source: "pointer" | "key";
    readonly addressKey: string;
    readonly nodeEpoch: string;
    readonly seq: number;
    readonly pointerId?: number;
  }

  let {
    addressKey,
    showPausedQueueChrome,
    showOldNodeResumeLimitation,
    supportsGuardedResume,
    resumeCursor,
    resume,
    canWrite,
    writeDisabledReason,
    restartAvailability,
    restarting,
    suppressRestartButton = false,
    resyncing,
    isPhone = false,
    onResume,
    onDismissResumeError,
    onRestart,
    onResync,
  }: Props = $props();

  let capturedGesture: ResumeGestureSnapshot | null = null;

  function isPointerClick(event: MouseEvent): boolean {
    if (event.detail > 0) return true;
    if ("pointerType" in event && typeof event.pointerType === "string") {
      return event.pointerType !== "";
    }
    return false;
  }

  const touchActionClass = $derived(
    isPhone ? "min-h-[44px] min-w-[44px] px-3" : "",
  );
  const suppressRestartAlert = $derived(
    suppressRestartButton && resume.restartRequired && !resume.uncertain,
  );
  const canResume = $derived(
    canWrite &&
      supportsGuardedResume &&
      resumeCursor !== null &&
      !resume.busy &&
      !resume.uncertain,
  );
  const resumeDisabledReason = $derived.by<string | null>(() => {
    if (resume.busy) return "Возобновление очереди…";
    if (writeDisabledReason) return writeDisabledReason;
    if (!supportsGuardedResume) return OLD_NODE_GUARDED_RESUME_LIMITATION;
    if (resume.uncertain) {
      return "Сначала сверьте состояние очереди или откажитесь от проверки прошлого возобновления.";
    }
    if (!resumeCursor) {
      return "Ожидаем согласованное состояние сессии для безопасного возобновления.";
    }
    return null;
  });

  function handleResumePointerDown(event: PointerEvent): void {
    if (event.pointerType !== "touch" && event.button !== 0) return;
    capturedGesture = null;
    if (!canResume || !resumeCursor) return;

    capturedGesture = {
      source: "pointer",
      addressKey,
      nodeEpoch: resumeCursor.nodeEpoch,
      seq: resumeCursor.seq,
      pointerId: event.pointerId,
    };
  }

  function handleResumePointerCancel(event: PointerEvent): void {
    if (
      capturedGesture?.source === "pointer" &&
      capturedGesture.pointerId === event.pointerId
    ) {
      capturedGesture = null;
    }
  }

  function handleResumeKeydown(event: KeyboardEvent): void {
    if (event.key !== "Enter" && event.key !== " ") return;
    if (event.repeat) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    capturedGesture = null;
    if (!canResume || !resumeCursor) return;
    capturedGesture = {
      source: "key",
      addressKey,
      nodeEpoch: resumeCursor.nodeEpoch,
      seq: resumeCursor.seq,
    };
  }

  function handleResumeBlur(): void {
    capturedGesture = null;
  }

  function handleResumeClick(event: MouseEvent): void {
    const snap = capturedGesture;
    capturedGesture = null;
    if (event.detail > 1) {
      event.preventDefault();
      return;
    }
    if (!canResume || !resumeCursor) return;
    if (snap) {
      if (
        snap.addressKey !== addressKey ||
        snap.nodeEpoch !== resumeCursor.nodeEpoch
      ) {
        event.preventDefault();
        return;
      }
      onResume({ nodeEpoch: snap.nodeEpoch, seq: snap.seq });
      return;
    }
    if (isPointerClick(event)) {
      event.preventDefault();
      return;
    }
    onResume({ nodeEpoch: resumeCursor.nodeEpoch, seq: resumeCursor.seq });
  }
</script>

<div data-testid="feed-queue-resume-block" class="space-y-2 pt-2 pb-3">
  {#if showPausedQueueChrome}
    <Tooltip
      disabled={canResume}
      text={resumeDisabledReason ?? "Возобновление очереди…"}
      placement="top"
    >
      <button
        type="button"
        data-testid="queue-resume-btn"
        aria-label="Возобновить очередь"
        disabled={!canResume}
        onpointerdown={handleResumePointerDown}
        onpointercancel={handleResumePointerCancel}
        onkeydown={handleResumeKeydown}
        onblur={handleResumeBlur}
        onclick={handleResumeClick}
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

    {#if showOldNodeResumeLimitation}
      <div
        role="status"
        data-testid="queue-resume-old-node-notice"
        class="flex items-start gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
      >
        <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0 text-text-secondary" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">
          {OLD_NODE_GUARDED_RESUME_LIMITATION}
        </span>
      </div>
    {/if}
  {/if}

  {#if !suppressRestartAlert && (resume.error || resume.uncertain || resume.restartRequired)}
    <div
      role="alert"
      data-testid="queue-resume-error"
      data-restart-required={resume.restartRequired ? "true" : "false"}
      data-resume-uncertain={resume.uncertain ? "true" : "false"}
      class="flex {isPhone
        ? 'flex-col items-stretch'
        : 'flex-wrap items-start justify-between'} gap-2 rounded-xl border px-3 py-2 text-xs {resume.uncertain
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
    >
      <div class="min-w-0 {isPhone ? 'w-full' : 'flex-1 basis-52'} space-y-1">
        <p class="break-words [overflow-wrap:anywhere]">
          {resume.error ?? "Не удалось возобновить очередь."}
        </p>
        {#if resume.uncertain}
          <p class="text-[11px] opacity-90">
            {resume.guardedCursor
              ? "Отказ от проверки не отменяет ранее отправленную команду — если состояние сессии и очереди не менялось, она ещё может снять прежнюю паузу."
              : "Отказ от проверки не отменяет ранее отправленную старую команду — при позднем получении она всё ещё может снять паузу очереди."}
          </p>
        {:else if resume.restartRequired && !restarting && !restartAvailability.allowed && restartAvailability.reason}
          <p
            data-testid="queue-resume-restart-unavailable-reason"
            class="text-[11px] opacity-90"
          >
            Перезапуск недоступен: {restartAvailability.reason}
          </p>
        {/if}
      </div>
      <div
        class="flex {isPhone ? 'w-full' : 'shrink-0'} flex-wrap items-center gap-1.5"
      >
        {#if resume.restartRequired && onRestart && !restarting && !suppressRestartButton}
          <Tooltip
            disabled={restartAvailability.allowed}
            text={restartAvailability.reason ?? "Перезапуск сейчас недоступен."}
            placement="top"
          >
            <Button
              variant="warning"
              size="xs"
              data-testid="queue-resume-restart-btn"
              class={touchActionClass}
              disabled={!restartAvailability.allowed}
              onclick={onRestart}
            >
              <Icon name="refresh-cw" size={12} />
              Перезапустить процесс
            </Button>
          </Tooltip>
        {/if}
        {#if resume.uncertain && onResync}
          <Button
            variant="warning"
            size="xs"
            data-testid="queue-resume-reconcile-btn"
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
          data-testid="queue-resume-dismiss-btn"
          class={touchActionClass}
          onclick={onDismissResumeError}
        >
          {resume.uncertain ? "Отказаться от проверки" : "Скрыть"}
        </Button>
      </div>
    </div>
  {/if}
</div>
