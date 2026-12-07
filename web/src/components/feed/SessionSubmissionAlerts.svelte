<script lang="ts">
  import {
    getFailedEditRetryUnavailableReason,
    PARAM_EDIT_FIELDS,
    type ParamEditField,
    type ParamEditIssue,
    type SessionParamEntry,
  } from "../../lib/composerSessionParams.svelte.js";
  import type {
    PendingSubmission,
    RecoveredInputCommand,
    SessionDraft,
  } from "../../stores/composer.svelte.js";
  import type {
    RestartPhase,
    StopPhase,
  } from "../../stores/session.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import type { ComposerParamsView } from "./composerViewModel.js";

  interface Props {
    commandNotice?: string | null;
    sessionDraft: SessionDraft;
    pending: PendingSubmission | null;
    recoveredInputs?: readonly RecoveredInputCommand[];
    storageWarning?: string | null;
    draftDiffersFromPending: boolean;
    canWriteSession: boolean;
    sessionWriteDisabledReason: string | null;
    canStop?: boolean;
    stopping?: boolean;
    stopPhase?: StopPhase;
    stopError?: string | null;
    restartPhase?: RestartPhase;
    restartError?: string | null;
    resyncing?: boolean;
    confirmedStop?: boolean;
    canPromiseContinue?: boolean;
    queuePaused?: boolean;
    canRestartProcess?: boolean;
    restartProcessDisabledReason?: string | null;
    restartingProcess?: boolean;
    showSteerFallbackOffer?: boolean;
    steerUnavailableReason?: string | null;
    isPhone?: boolean;
    paramEntry: SessionParamEntry;
    activeParams: Pick<
      ComposerParamsView,
      "activeCapability" | "modelId" | "thinkingLevel" | "permissionMode"
    >;
    onDismissCommandNotice?: () => void;
    onDismissStopError?: () => void;
    onReconcileStop?: () => void;
    onDismissRestartError?: () => void;
    onReconcileRestart?: () => void;
    onReconcileSession?: () => void;
    onReconcileRecovered?: (commandId: string) => void;
    onDismissRecovered?: (commandId: string) => void;
    onDismissStorageWarning?: () => void;
    onRestartProcess?: () => void;
    onStop?: () => void;
    onQueueOnce?: () => void;
    onRetryInput: () => void;
    onDiscardPending: () => void;
    onRetryParamEdit: (field: ParamEditField) => void;
    onDismissParamEdit: (field: ParamEditField) => void;
  }

  let {
    commandNotice = null,
    sessionDraft,
    pending,
    recoveredInputs = [],
    storageWarning = null,
    draftDiffersFromPending,
    canWriteSession,
    sessionWriteDisabledReason,
    canStop = false,
    stopping = false,
    stopPhase = "idle",
    stopError = null,
    restartPhase = "idle",
    restartError = null,
    resyncing = false,
    confirmedStop = false,
    canPromiseContinue = false,
    queuePaused = false,
    canRestartProcess = false,
    restartProcessDisabledReason = null,
    restartingProcess = false,
    showSteerFallbackOffer = false,
    steerUnavailableReason = null,
    isPhone = false,
    paramEntry,
    activeParams,
    onDismissCommandNotice,
    onDismissStopError,
    onReconcileStop,
    onDismissRestartError,
    onReconcileRestart,
    onReconcileSession,
    onReconcileRecovered,
    onDismissRecovered,
    onDismissStorageWarning,
    onRestartProcess,
    onStop,
    onQueueOnce,
    onRetryInput,
    onDiscardPending,
    onRetryParamEdit,
    onDismissParamEdit,
  }: Props = $props();

  const PARAM_FIELD_LABELS: Readonly<Record<ParamEditField, string>> = {
    permissionMode: "Режим доступа",
    modelId: "Модель",
    thinkingLevel: "Глубина рассуждения",
  };

  const MODE_LABELS: Readonly<Record<PendingSubmission["mode"], string>> = {
    send: "Отправка",
    queue: "Очередь",
    steer: "Уточнение",
  };

  const failedParamEdits = $derived<readonly ParamEditIssue[]>(
    PARAM_EDIT_FIELDS
      .map((field) => paramEntry[field].issue)
      .filter((issue): issue is ParamEditIssue => issue !== null),
  );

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

  const continueHintText = $derived.by(() => {
    const lead =
      stopPhase === "completed"
        ? "Процесс сессии остановлен"
        : "Работа сессии прервана";
    if (!canPromiseContinue) {
      return queuePaused ? `${lead}, очередь на паузе.` : `${lead}.`;
    }
    return queuePaused
      ? `${lead}. Стрелка отправит «Продолжай» и сохранит паузу очереди.`
      : `${lead}. Стрелка отправит «Продолжай».`;
  });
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

  {#if stopPhase === "requesting" || stopPhase === "requested"}
    <div
      role="status"
      data-testid="session-stop-status"
      data-stop-phase={stopPhase}
      class="flex items-center gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
    >
      <Icon name="loader-circle" size={14} class="shrink-0 motion-safe:animate-spin" />
      <span>
        {stopPhase === "requesting"
          ? "Отправляем остановку процесса сессии. Остановится работа на момент получения команды, даже если начнётся следующий ход, очередь встанет на паузу, открытые запросы могут отмениться."
          : "Остановка процесса сессии получена. Ждём завершения работы, очередь на паузе, открытые запросы могут отмениться."}
      </span>
    </div>
  {:else if stopPhase === "uncertain"}
    <div
      role="alert"
      data-testid="session-stop-error"
      data-stop-phase="uncertain"
      class="{alertLayoutClass} rounded-xl border border-status-uncertain/40 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
    >
      <div class="{alertBodyClass} space-y-1">
        <div class="flex items-start gap-2">
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
          <span class="min-w-0 break-words [overflow-wrap:anywhere]">
            {resyncing
              ? "Сверяем состояние сессии…"
              : (stopError ??
                "Нет подтверждения остановки — задержавшаяся команда всё ещё может остановить работу сессии.")}
          </span>
        </div>
        <p class="pl-5 text-[11px] opacity-90">
          Отказ от проверки не отменяет команду.
        </p>
      </div>
      <div class={actionsRowClass}>
        {#if onReconcileStop}
          <Button
            variant="warning"
            size="xs"
            class={touchActionClass}
            data-testid="stop-reconcile-btn"
            disabled={resyncing}
            onclick={onReconcileStop}
          >
            <Icon name="refresh-cw" size={12} class={resyncing ? "motion-safe:animate-spin" : ""} />
            Сверить
          </Button>
        {/if}
        {#if onDismissStopError}
          <Button
            variant="ghost"
            size="xs"
            data-testid="stop-dismiss-btn"
            class={touchActionClass}
            onclick={onDismissStopError}
          >
            Отказаться от проверки
          </Button>
        {/if}
      </div>
    </div>
  {:else if stopPhase === "failed" && stopError}
    <div
      role="alert"
      data-testid="session-stop-error"
      data-stop-phase="failed"
      class="flex items-start justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
    >
      <div class="flex min-w-0 flex-1 items-start gap-2">
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">{stopError}</span>
      </div>
      {#if onDismissStopError}
        <button
          type="button"
          aria-label="Скрыть ошибку остановки"
          onclick={onDismissStopError}
          class="inline-flex shrink-0 items-center justify-center rounded p-1 hover:bg-bg-hover cursor-pointer {isPhone
            ? 'h-11 w-11'
            : ''}"
        >
          <Icon name="x" size={12} />
        </button>
      {/if}
    </div>
  {/if}

  {#if restartPhase === "requesting"}
    <div
      role="status"
      data-testid="session-restart-status"
      data-restart-phase="requesting"
      class="flex items-center gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
    >
      <Icon name="loader-circle" size={14} class="shrink-0 motion-safe:animate-spin" />
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        Перезапускаем процесс сессии. Пауза очереди и текущий черновик сохранятся.
      </span>
    </div>
  {:else if restartPhase === "uncertain"}
    <div
      role="alert"
      data-testid="session-restart-error"
      data-restart-phase="uncertain"
      class="{alertLayoutClass} rounded-xl border border-status-uncertain/40 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
    >
      <div class="{alertBodyClass} space-y-1">
        <div class="flex items-start gap-2">
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
          <span class="min-w-0 break-words [overflow-wrap:anywhere]">
            {resyncing
              ? "Сверяем состояние сессии…"
              : (restartError ??
                "Связь оборвалась до подтверждения перезапуска процесса сессии. Команда могла задержаться и всё ещё способна перезапустить текущий процесс.")}
          </span>
        </div>
        <p class="pl-5 text-[11px] opacity-90">
          Автоматический повтор не выполняется. Отказ от проверки не отменяет ранее отправленный перезапуск.
        </p>
      </div>
      <div class={actionsRowClass}>
        {#if onReconcileRestart}
          <Button
            variant="warning"
            size="xs"
            data-testid="restart-reconcile-btn"
            class={touchActionClass}
            disabled={resyncing}
            onclick={onReconcileRestart}
          >
            <Icon name="refresh-cw" size={12} class={resyncing ? "motion-safe:animate-spin" : ""} />
            Сверить
          </Button>
        {/if}
        {#if onDismissRestartError}
          <Button
            variant="ghost"
            size="xs"
            data-testid="restart-dismiss-btn"
            class={touchActionClass}
            onclick={onDismissRestartError}
          >
            Отказаться от проверки
          </Button>
        {/if}
      </div>
    </div>
  {:else if restartPhase === "failed" && restartError}
    <div
      role="alert"
      data-testid="session-restart-error"
      data-restart-phase="failed"
      class="{alertLayoutClass} rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
    >
      <div class="flex {alertBodyClass} items-start gap-2">
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">{restartError}</span>
      </div>
      {#if onDismissRestartError}
        <div class={actionsRowClass}>
          <Button
            variant="ghost"
            size="xs"
            data-testid="restart-dismiss-btn"
            class={touchActionClass}
            onclick={onDismissRestartError}
          >
            Скрыть
          </Button>
        </div>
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

  {#if sessionDraft.submitting && pending && canStop && onStop}
    <div
      role="status"
      data-testid="session-submitting-banner"
      class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
    >
      <div class="flex min-w-0 flex-1 items-center gap-2">
        <Icon name="loader-circle" size={13} class="shrink-0 motion-safe:animate-spin" />
        <span class="truncate">
          {MODE_LABELS[pending.mode]} выполняется. Можно продолжить набор или остановить процесс сессии.
        </span>
      </div>
      <Button
        variant="danger"
        size="xs"
        data-testid="submitting-stop-btn"
        class="shrink-0 {touchActionClass}"
        disabled={stopping || stopPhase === "uncertain"}
        onclick={onStop}
      >
        <Icon name="square" size={10} filled />
        Остановить процесс сессии
      </Button>
    </div>
  {/if}

  {#if storageWarning}
    <div
      role="alert"
      data-testid="command-recovery-storage-warning"
      class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
    >
      <div class="flex min-w-0 flex-1 items-start gap-2">
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">{storageWarning}</span>
      </div>
      {#if onDismissStorageWarning}
        <Button
          variant="ghost"
          size="xs"
          data-testid="command-recovery-storage-warning-dismiss"
          class={touchActionClass}
          onclick={onDismissStorageWarning}
        >
          Скрыть
        </Button>
      {/if}
    </div>
  {/if}

  {#each recoveredInputs as rec (rec.commandId)}
    <div
      role={rec.status === "awaiting_sync" ? "status" : "alert"}
      data-testid="recovered-input-alert"
      data-command-id={rec.commandId}
      data-recovery-status={rec.status}
      data-recovery-mode={rec.mode}
      class="{alertLayoutClass} rounded-xl border px-3 py-2 text-xs {rec.status ===
      'not_sent'
        ? 'border-status-danger/35 bg-status-danger-soft text-status-danger'
        : rec.status === 'awaiting_sync'
          ? 'border-border-default bg-bg-surface text-text-secondary'
          : 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'}"
    >
      <div class="{alertBodyClass} space-y-1">
        <div class="flex items-start gap-2">
          {#if rec.status === "awaiting_sync" || rec.reconciling}
            <Icon name="loader-circle" size={14} class="mt-0.5 shrink-0 motion-safe:animate-spin" />
          {:else}
            <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
          {/if}
          <span class="min-w-0 break-words [overflow-wrap:anywhere]">
            <strong class="font-medium">{MODE_LABELS[rec.mode]}:</strong> {rec.message}
          </span>
        </div>
        {#if rec.status !== "not_sent"}
          <p class="pl-5 text-[11px] opacity-90">
            Автоматический повтор не выполняется. Отказ от проверки не отменяет прошлую команду — новая отправка может создать дубль.
          </p>
        {/if}
      </div>
      <div class={actionsRowClass}>
        {#if rec.status !== "not_sent" && onReconcileRecovered}
          <Button
            variant="warning"
            size="xs"
            data-testid="recovered-input-reconcile-btn"
            class={touchActionClass}
            disabled={rec.reconciling || resyncing}
            onclick={() => onReconcileRecovered(rec.commandId)}
          >
            <Icon name="refresh-cw" size={12} class={rec.reconciling || resyncing ? "motion-safe:animate-spin" : ""} />
            Сверить
          </Button>
        {/if}
        {#if onDismissRecovered}
          <Button
            variant="ghost"
            size="xs"
            data-testid="recovered-input-dismiss-btn"
            class={touchActionClass}
            disabled={rec.reconciling}
            onclick={() => onDismissRecovered(rec.commandId)}
          >
            {rec.status === "not_sent" ? "Скрыть" : "Отказаться от проверки"}
          </Button>
        {/if}
      </div>
    </div>
  {/each}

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
            class="pl-5 text-[11px] opacity-90 break-words [overflow-wrap:anywhere]"
          >
            Перезапуск недоступен: {restartProcessDisabledReason}
          </p>
        {/if}

        {#if pending}
          <div class="pl-5 text-[11px] opacity-90">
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
          <p class="pl-5 text-[11px] opacity-90">
            Автоматический повтор не выполняется. Сверьте журнал перед новой отправкой — скрытие предупреждения не исключает риск дубля.
          </p>
        {:else if sessionDraft.outcomeUncertain && pending}
          <p class="pl-5 text-[11px] opacity-90">
            {#if draftDiffersFromPending}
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
        {#if pending && sessionDraft.ownerUncertain}
          {#if onReconcileSession}
            <Button
              variant="warning"
              size="xs"
              data-testid="pending-input-reconcile-btn"
              class={touchActionClass}
              disabled={resyncing || sessionDraft.reconcilingPending}
              onclick={onReconcileSession}
            >
              <Icon name="refresh-cw" size={12} class={resyncing || sessionDraft.reconcilingPending ? "motion-safe:animate-spin" : ""} />
              Сверить
            </Button>
          {/if}
        {:else if pending}
          {#if sessionDraft.outcomeUncertain && onReconcileSession}
            <Button
              variant="warning"
              size="xs"
              data-testid="pending-input-reconcile-btn"
              class={touchActionClass}
              disabled={resyncing || sessionDraft.reconcilingPending || sessionDraft.submitting}
              onclick={onReconcileSession}
            >
              <Icon name="refresh-cw" size={12} class={resyncing || sessionDraft.reconcilingPending ? "motion-safe:animate-spin" : ""} />
              Сверить
            </Button>
          {/if}
          {#if !sessionDraft.awaitingSync}
            <Tooltip
              disabled={canWriteSession && !sessionDraft.submitting && !sessionDraft.reconcilingPending}
              text={sessionWriteDisabledReason ?? "Выполняется отправка…"}
              placement="top"
            >
              <Button
                variant="warning"
                size="xs"
                data-testid="retry-same-id-btn"
                class={touchActionClass}
                disabled={!canWriteSession || sessionDraft.submitting || sessionDraft.reconcilingPending}
                onclick={onRetryInput}
              >
                <Icon name="rotate-ccw" size={12} />
                Повторить (тот же ключ)
              </Button>
            </Tooltip>
          {/if}
        {/if}
        <Button
          variant="ghost"
          size="xs"
          class={touchActionClass}
          disabled={sessionDraft.submitting || sessionDraft.reconcilingPending}
          onclick={onDiscardPending}
        >
          Скрыть
        </Button>
      </div>
    </div>
  {/if}

  {#each failedParamEdits as issue (issue.field)}
    {@const currentParamValue = activeParams[issue.field] ?? "не задано"}
    {@const retryDisabledReason = getFailedEditRetryUnavailableReason(
      issue,
      activeParams.activeCapability,
      activeParams.modelId,
    )}
    {@const fieldSaving = paramEntry[issue.field].pending !== null}
    {@const retryDisabled =
      !canWriteSession || fieldSaving || retryDisabledReason !== null}
    <div
      role="alert"
      data-testid="session-param-error"
      data-param-field={issue.field}
      data-uncertain={issue.uncertain ? "true" : "false"}
      class="{alertLayoutClass} min-w-0 max-w-full rounded-xl border px-3 py-2 text-xs {issue.uncertain
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
    >
      <div class="{isPhone ? 'min-w-0 w-full' : 'min-w-0 flex-1 basis-48'} space-y-0.5 break-words [overflow-wrap:anywhere]">
        <div>{PARAM_FIELD_LABELS[issue.field]}: {issue.message}</div>
        <div class="text-[11px] text-text-secondary">
          В настройках: {currentParamValue} · Выбрано: {issue.attemptedValue} ({issue.uncertain
            ? "исход неизвестен"
            : "отклонено"})
        </div>
        {#if retryDisabledReason}
          <div
            data-testid="session-param-retry-reason"
            class="text-[11px] text-text-secondary"
          >
            Повтор недоступен: {retryDisabledReason}
          </div>
        {/if}
      </div>
      <div
        data-testid="session-param-error-actions"
        class="zavod-param-alert-actions flex min-w-0 max-w-full flex-wrap items-center gap-1.5"
      >
        <Tooltip
          disabled={!retryDisabledReason}
          text={retryDisabledReason ?? ""}
          placement="top"
          class="max-w-full"
        >
          <Button
            variant="secondary"
            size="xs"
            class="zavod-param-alert-action max-w-full"
            disabled={retryDisabled}
            onclick={() => onRetryParamEdit(issue.field)}
          >
            Повторить
          </Button>
        </Tooltip>
        <Button
          variant="ghost"
          size="xs"
          class="zavod-param-alert-action max-w-full"
          onclick={() => onDismissParamEdit(issue.field)}
        >
          Скрыть
        </Button>
      </div>
    </div>
  {/each}
</div>

{#if confirmedStop && (stopPhase === "completed" || canPromiseContinue)}
  <div
    role="status"
    data-testid="session-continue-hint"
    data-stop-phase={stopPhase === "completed" ? "completed" : "continue-hint"}
    class="flex items-center justify-between gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
  >
    <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
      {continueHintText}
    </span>
    {#if stopPhase === "completed" && onDismissStopError}
      <button
        type="button"
        aria-label="Скрыть уведомление об остановке"
        onclick={onDismissStopError}
        class="inline-flex shrink-0 items-center justify-center rounded p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'h-11 w-11'
          : ''}"
      >
        <Icon name="x" size={12} />
      </button>
    {/if}
  </div>
{/if}

<style>
  /* Hide the persistent scroll container when Svelte leaves only comment/whitespace nodes. */
  .zavod-composer-alerts-scroll:not(:has(> *)) {
    display: none;
  }

  @media (pointer: coarse), (max-width: 960px) {
    .zavod-param-alert-actions :global(.zavod-param-alert-action) {
      height: auto;
      min-height: 44px;
      min-width: 44px;
      padding: 0.5rem 0.75rem;
      font-size: 0.75rem;
      white-space: normal;
    }
  }
</style>
