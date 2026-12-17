<script lang="ts">
  import type { Snippet } from "svelte";
  import type {
    PendingSubmission,
    SessionDraft,
  } from "../../stores/composer.svelte.js";
  import type {
    RestartPhase,
    StopPhase,
  } from "../../stores/session.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import SessionProcessAlert from "./SessionProcessAlert.svelte";

  interface Props {
    commandNotice?: string | null;
    sessionDraft: SessionDraft;
    pending: PendingSubmission | null;
    canRepeatPending?: boolean;
    draftDiffersFromPending: boolean;
    canWriteSession: boolean;
    sessionWriteDisabledReason: string | null;
    stopPhase?: StopPhase;
    stopError?: string | null;
    restartPhase?: RestartPhase;
    restartError?: string | null;
    resyncing?: boolean;
    canRestartProcess?: boolean;
    restartProcessDisabledReason?: string | null;
    restartingProcess?: boolean;
    showSteerFallbackOffer?: boolean;
    steerUnavailableReason?: string | null;
    pendingHandoffBusyTarget?: string | null;
    isPhone?: boolean;
    children?: Snippet;
    onCancelPendingHandoff?: () => void;
    onDismissCommandNotice?: () => void;
    onDismissStopError?: () => void;
    onReconcileStop?: () => void;
    onDismissRestartError?: () => void;
    onReconcileRestart?: () => void;
    onReconcileSession?: () => void;
    onRestartProcess?: () => void;
    onQueueOnce?: () => void;
    onRetryInput: () => void;
    onDiscardPending: () => void;
  }

  let {
    commandNotice = null,
    sessionDraft,
    pending,
    canRepeatPending = true,
    draftDiffersFromPending,
    canWriteSession,
    sessionWriteDisabledReason,
    stopPhase = "idle",
    stopError = null,
    restartPhase = "idle",
    restartError = null,
    resyncing = false,
    canRestartProcess = false,
    restartProcessDisabledReason = null,
    restartingProcess = false,
    showSteerFallbackOffer = false,
    steerUnavailableReason = null,
    pendingHandoffBusyTarget = null,
    isPhone = false,
    children,
    onCancelPendingHandoff,
    onDismissCommandNotice,
    onDismissStopError,
    onReconcileStop,
    onDismissRestartError,
    onReconcileRestart,
    onReconcileSession,
    onRestartProcess,
    onQueueOnce,
    onRetryInput,
    onDiscardPending,
  }: Props = $props();

  const MODE_LABELS: Readonly<Record<PendingSubmission["mode"], string>> = {
    send: "Отправка",
    queue: "Очередь",
    steer: "Уточнение",
  };

  function summarizePendingText(text: string): string {
    const collapsed = text.replace(/\s+/g, " ").trim();
    if (collapsed.length <= 72) return collapsed;
    return `${collapsed.slice(0, 69)}…`;
  }

  const touchActionClass = $derived(
    isPhone ? "min-h-[44px] min-w-[44px] px-3" : "",
  );
  const alertLayoutClass = $derived(
    isPhone
      ? "flex flex-col items-stretch gap-2"
      : "flex flex-wrap items-start justify-between gap-2",
  );
  const alertBodyClass = $derived(
    isPhone ? "min-w-0 w-full" : "min-w-0 flex-1 basis-52",
  );
  const actionsRowClass = $derived(
    isPhone
      ? "flex w-full flex-wrap items-center gap-1.5"
      : "flex shrink-0 flex-wrap items-center gap-1.5",
  );
</script>

<div
  data-testid="composer-alerts-scroll"
  class="zavod-composer-alerts-scroll space-y-2 max-h-[min(32dvh,220px)] overflow-y-auto overscroll-contain"
>
  {#if commandNotice}
    <div
      role="alert"
      data-testid="composer-command-notice"
      class="flex items-start justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
    >
      <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">{commandNotice}</span>
      {#if onDismissCommandNotice}
        <button
          type="button"
          aria-label="Скрыть предупреждение"
          onclick={onDismissCommandNotice}
          class="inline-flex shrink-0 items-center justify-center rounded p-1 hover:bg-bg-hover cursor-pointer {isPhone
            ? 'h-11 w-11'
            : ''}"
        >
          <Icon name="x" size={12} />
        </button>
      {/if}
    </div>
  {/if}

  <SessionProcessAlert
    kind="stop"
    phase={stopPhase}
    error={stopError}
    {resyncing}
    {isPhone}
    onReconcile={onReconcileStop}
    onDismiss={onDismissStopError}
  />

  <SessionProcessAlert
    kind="restart"
    phase={restartPhase}
    error={restartError}
    {resyncing}
    {isPhone}
    onReconcile={onReconcileRestart}
    onDismiss={onDismissRestartError}
  />

  {#if pendingHandoffBusyTarget}
    <div
      role="status"
      data-testid="pending-handoff-busy-banner"
      class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
    >
      <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
        Дождитесь завершения хода или нажмите Stop, чтобы передать контекст в {pendingHandoffBusyTarget}.
      </span>
      {#if onCancelPendingHandoff}
        <Button
          variant="warning"
          size="xs"
          data-testid="pending-handoff-busy-cancel-btn"
          class="shrink-0 {touchActionClass}"
          disabled={sessionDraft.submitting}
          onclick={onCancelPendingHandoff}
        >
          Отменить переход
        </Button>
      {/if}
    </div>
  {/if}

  {#if showSteerFallbackOffer && steerUnavailableReason && onQueueOnce}
    <div
      role="status"
      data-testid="steer-unavailable-banner"
      class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
    >
      <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
        {steerUnavailableReason}. Можно поставить сообщение в очередь.
      </span>
      <Button
        variant="warning"
        size="xs"
        data-testid="steer-fallback-queue-btn"
        class="shrink-0 {touchActionClass}"
        disabled={!canWriteSession || sessionDraft.submitting}
        onclick={onQueueOnce}
      >
        Поставить в очередь
      </Button>
    </div>
  {/if}

  {#if sessionDraft.error || (pending && sessionDraft.outcomeUncertain)}
    <div
      role="alert"
      data-testid="session-submission-alert"
      data-owner-uncertain={sessionDraft.ownerUncertain ? "true" : "false"}
      class="{alertLayoutClass} rounded-xl border px-3 py-2 text-xs {sessionDraft.outcomeUncertain
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
    >
      <div class="{alertBodyClass} space-y-1">
        <div class="flex items-start gap-2">
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
          <span class="min-w-0 break-words [overflow-wrap:anywhere]">
            {sessionDraft.error ?? "Требуется проверка прошлой отправки"}
          </span>
        </div>

        {#if sessionDraft.restartRequired && !restartingProcess && !canRestartProcess && restartProcessDisabledReason}
          <p
            data-testid="submission-restart-unavailable-reason"
            class="pl-5 text-[0.6875rem] opacity-90 break-words [overflow-wrap:anywhere]"
          >
            Перезапуск недоступен: {restartProcessDisabledReason}
          </p>
        {/if}

        {#if pending}
          <div class="pl-5 text-[0.6875rem] opacity-90">
            <span class="font-medium">{MODE_LABELS[pending.mode]}</span>
            {#if pending.text.trim()}
              <span class="mx-1">·</span>
              <span>«{summarizePendingText(pending.text)}»</span>
            {/if}
            {#if pending.attachments.length > 0}
              <span class="mx-1">·</span>
              <span>файлов: {pending.attachments.length}</span>
            {/if}
          </div>
        {/if}

        {#if sessionDraft.ownerUncertain && pending}
          <p class="pl-5 text-[0.6875rem] opacity-90">
            Автоматический повтор не выполняется. Сверьте историю чата перед новой отправкой — скрытие предупреждения не исключает риск дубля.
          </p>
        {:else if sessionDraft.outcomeUncertain && pending}
          <p class="pl-5 text-[0.6875rem] opacity-90">
            {#if !canRepeatPending}
              Повтор с прежним ключом недоступен (сменилось поколение узла или возник конфликт). Сверьте историю или скройте предупреждение для нового действия.
            {:else if draftDiffersFromPending}
              Сверьте историю, повторите прошлую отправку с тем же ключом или скройте её (риск дубля при новой отправке). Ваш новый черновик сохранится.
            {:else}
              Сверьте историю или повторите с тем же ключом, чтобы избежать дубля. Скрытие не отменяет прошлую команду.
            {/if}
          </p>
        {/if}
      </div>

      <div class={actionsRowClass}>
        {#if sessionDraft.restartRequired && onRestartProcess && !restartingProcess}
          <Tooltip
            disabled={canRestartProcess}
            text={restartProcessDisabledReason ?? "Перезапуск сейчас недоступен."}
            placement="top"
          >
            <Button
              variant="warning"
              size="xs"
              data-testid="submission-restart-process-btn"
              class={touchActionClass}
              disabled={!canRestartProcess}
              onclick={onRestartProcess}
            >
              <Icon name="refresh-cw" size={12} />
              Перезапустить процесс
            </Button>
          </Tooltip>
        {/if}
        {#if pending && (sessionDraft.ownerUncertain || sessionDraft.outcomeUncertain) && onReconcileSession}
          <Button
            variant="warning"
            size="xs"
            data-testid="pending-input-reconcile-btn"
            class={touchActionClass}
            disabled={resyncing || (!sessionDraft.ownerUncertain && sessionDraft.submitting)}
            onclick={onReconcileSession}
          >
            <Icon name="refresh-cw" size={12} class={resyncing ? "motion-safe:animate-spin" : ""} />
            Сверить
          </Button>
        {/if}
        {#if pending && !sessionDraft.ownerUncertain && canRepeatPending}
          <Tooltip
            disabled={canWriteSession && !sessionDraft.submitting}
            text={sessionWriteDisabledReason ?? "Выполняется отправка…"}
            placement="top"
          >
            <Button
              variant="warning"
              size="xs"
              data-testid="retry-same-id-btn"
              class={touchActionClass}
              disabled={!canWriteSession || sessionDraft.submitting}
              onclick={onRetryInput}
            >
              <Icon name="rotate-ccw" size={12} />
              Повторить (тот же ключ)
            </Button>
          </Tooltip>
        {/if}
        <Button
          variant="ghost"
          size="xs"
          class={touchActionClass}
          disabled={sessionDraft.submitting}
          onclick={onDiscardPending}
        >
          Скрыть
        </Button>
      </div>
    </div>
  {/if}

  {@render children?.()}
</div>

<style>
  /* Hide the persistent scroll container when Svelte leaves only comment/whitespace nodes. */
  .zavod-composer-alerts-scroll:not(:has(> *)) {
    display: none;
  }
</style>
