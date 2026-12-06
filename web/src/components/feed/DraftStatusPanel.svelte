<script lang="ts">
  import type { NodeInfo } from "../../gen/client.js";
  import {
    findContinuationBlocker,
    RECOVERY_DOWNGRADED_UPLOAD_REASON,
  } from "../../lib/firstSendRecovery.js";
  import {
    hasUnverifiedActiveFiles,
    type FirstSendFile,
  } from "../../lib/firstSendState.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import DraftFilesList from "./DraftFilesList.svelte";

  interface Props {
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    nodesLoaded?: boolean;
    nodesLoading?: boolean;
    nodesError?: string | null;
    validationError?: string | null;
    isPhone?: boolean;
    onClearValidationError?: () => void;
    onReconcile: () => void;
    onContinue: () => void;
    onReplayLostInput: () => void;
    onOpenSession: (nodeId: string, sessionId: string) => void;
    onPreviewFile?: (item: FirstSendFile, index: number, triggerEl: HTMLElement | null) => void;
    onRetryNodes?: () => void;
  }

  let {
    firstSend,
    nodes,
    nodesLoaded = true,
    nodesLoading = false,
    nodesError = null,
    validationError = null,
    isPhone = false,
    onClearValidationError,
    onReconcile,
    onContinue,
    onReplayLostInput,
    onOpenSession,
    onPreviewFile,
    onRetryNodes,
  }: Props = $props();

  const WRAP_BTN_CLASS =
    "h-auto min-h-6 max-w-full py-1 whitespace-normal text-left leading-snug";

  let confirmAbandon = $state(false);
  let confirmDiscardPending = $state(false);

  function handleStorageRetry(): void {
    if (firstSend.retryStorageCheck()) onClearValidationError?.();
  }
  function handleStorageRestore(): void {
    if (firstSend.restorePendingRecoveredAttempt()) onClearValidationError?.();
  }
  function handleStorageDiscardConfirm(): void {
    confirmDiscardPending = false;
    if (firstSend.discardPendingRecoveredAttempt()) onClearValidationError?.();
  }
  function handleStorageAcknowledge(): void {
    firstSend.acknowledgeStorageUnavailable();
    onClearValidationError?.();
  }

  const visibleFiles = $derived(
    firstSend.files.filter((f) => f.status !== "removed"),
  );
  const showStorageWarning = $derived(
    firstSend.storageWarning !== null &&
      (!firstSend.storageRiskAcknowledged || firstSend.storageState.kind === "read_failed"),
  );
  const pendingDiscardWarning = $derived.by<string>(() => {
    if (firstSend.storageState.kind !== "draft_conflict") return "";
    const rec = firstSend.storageState.record;
    const nodeNote =
      firstSend.draft.nodeId !== null && firstSend.draft.nodeId !== rec.nodeId
        ? ` (${rec.nodeId})`
        : "";
    const stateNote = rec.sessionId
      ? `Прежняя сессия уже создана на машине${nodeNote}.`
      : `Прежняя попытка могла уже создать сессию на машине${nodeNote}.`;
    return `${stateNote} Сброс удалит квитанцию без сверки, и новый запуск может создать дубль. Локальный черновик и файлы останутся в форме.`;
  });
  const attempt = $derived(firstSend.attempt);
  const continuationBlocker = $derived(
    attempt
      ? findContinuationBlocker(
          attempt,
          firstSend.files,
          firstSend.targetNodeSupportsRecovery,
        )
      : null,
  );
  const downgradeNoticeCoveredByAttemptPanel = $derived(
    Boolean(
      firstSend.showRecoveryPanel &&
        attempt &&
        attempt.supportsRecovery &&
        !firstSend.targetNodeSupportsRecovery &&
        !attempt.issue?.message &&
        continuationBlocker === RECOVERY_DOWNGRADED_UPLOAD_REASON,
    ),
  );
  const canReplayLost = $derived(
    Boolean(
      attempt?.sessionId &&
        attempt.input.kind === "uncertain" &&
        attempt.input.pending === null &&
        attempt.input.conflict !== "confirmed" &&
        !hasUnverifiedActiveFiles(firstSend.files) &&
        !firstSend.busy,
    ),
  );
  const attemptNode = $derived(
    attempt ? nodes.find((n) => n.nodeId === attempt.nodeId) : undefined,
  );
  const attemptNodeOnline = $derived(attemptNode?.state === "online");
  const openSessionIsPrimary = $derived(
    Boolean(
      attempt?.sessionId &&
        attempt.input.kind === "accepted" &&
        attempt.input.deliveryState !== "not_sent",
    ),
  );

  $effect(() => {
    if (!attempt || firstSend.busy) {
      confirmAbandon = false;
    }
  });

  $effect(() => {
    if (
      firstSend.storageState.kind !== "draft_conflict" ||
      firstSend.attempt !== null ||
      firstSend.busy
    ) {
      confirmDiscardPending = false;
    }
  });

  const attemptHeadline = $derived.by<string | null>(() => {
    if (!attempt) return null;
    if (attempt.input.kind === "accepted") {
      if (attempt.input.deliveryState === "not_sent") {
        return "Сообщение принято, но не передано исполнителю";
      }
      if (attempt.input.deliveryState === "uncertain") {
        return "Сообщение принято, доставка исполнителю не подтверждена";
      }
      return "Сообщение принято машиной";
    }
    if (attempt.input.kind === "uncertain") {
      if (
        attempt.input.conflict === "confirmed" ||
        attempt.issue?.conflictReason === "idempotency_key_conflict"
      ) {
        return "Конфликт ключа отправки";
      }
      if (attempt.issue?.conflictReason === "session_busy") {
        return "Сессия сейчас занята, исход прежней отправки неизвестен";
      }
      if (attempt.input.conflict === "opaque" || attempt.issue?.code === "conflict") {
        return "Конфликт отправки, исход не подтверждён";
      }
      return "Ответ на отправку сообщения не получен";
    }
    if (attempt.sessionId) {
      if (
        attempt.input.kind === "rejected" &&
        attempt.issue?.conflictReason === "session_busy"
      ) {
        return "Сессия сейчас занята";
      }
      return "Сессия уже создана";
    }
    if (attempt.createConflict === "confirmed") {
      return "Конфликт ключа создания сессии";
    }
    if (attempt.createConflict === "opaque") {
      return "Конфликт при создании сессии";
    }
    if (attempt.createUncertain) {
      return "Создание сессии не подтверждено";
    }
    return "Подготовка запуска…";
  });

  const attemptDetail = $derived.by<string | null>(() => {
    if (!attempt) return null;
    if (attempt.issue?.message) return attempt.issue.message;
    if (continuationBlocker) return continuationBlocker;
    if (firstSend.recoveryNotice) return firstSend.recoveryNotice;
    if (attempt.input.kind === "uncertain") {
      return firstSend.targetNodeSupportsRecovery
        ? "Нажмите «Сверить» или повторите отправку в этой сессии."
        : "Откройте сессию и проверьте переписку перед новым действием.";
    }
    const pendingUploads = visibleFiles.filter((f) => f.status !== "accepted").length;
    if (pendingUploads > 0) {
      return `Осталось загрузить файлов — ${pendingUploads}, затем отправить сообщение в эту сессию.`;
    }
    if (attempt.sessionId) {
      return "Отправка продолжится в уже созданной сессии без дубля.";
    }
    return null;
  });

  const abandonWarning = $derived.by<string>(() => {
    const parts: string[] = [];
    if (attempt?.sessionId) {
      parts.push("прежняя сессия уже создана");
    } else if (attempt?.createUncertain) {
      parts.push("прежняя сессия могла создаться");
    }
    if (visibleFiles.length > 0) {
      parts.push("файлы могли загрузиться");
    }
    if (attempt && attempt.input.kind !== "idle" && attempt.input.kind !== "rejected") {
      parts.push("сообщение могло дойти");
    }
    const summary =
      parts.length > 0
        ? `На машине ${parts.join(", ")}.`
        : "Прежняя попытка могла частично сохраниться на машине.";
    return `${summary} Сброс очистит связь с ней и ничего не отправит сам. Текст останется в поле.`;
  });
</script>

{#if firstSend.lastCompletedSession}
  <div
    role="status"
    data-testid="draft-completed-notice"
    class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-online/30 bg-status-online-soft px-3 py-2 text-xs text-text-primary"
  >
    <div class="min-w-0 flex-1">
      {#if firstSend.lastCompletedSession.preservedLocalDraft}
        Машина подтвердила доставку сообщения. Проверьте его в сессии. Текущий черновик оставлен в форме.
      {:else}
        Сессия создана, первое сообщение доставлено.
      {/if}
    </div>
    <div class="flex shrink-0 items-center gap-1.5">
      <Button
        variant="primary"
        size="xs"
        data-testid="draft-open-created"
        onclick={() => {
          const target = firstSend.lastCompletedSession;
          if (!target) return;
          firstSend.dismissCompletedSession();
          onOpenSession(target.nodeId, target.sessionId);
        }}
      >
        Открыть сессию
      </Button>
      <Button
        variant="ghost"
        size="xs"
        onclick={() => firstSend.dismissCompletedSession()}
      >
        Скрыть
      </Button>
    </div>
  </div>
{/if}

{#if showStorageWarning}
  <div
    role="alert"
    data-testid="draft-storage-warning"
    class="flex min-w-0 max-w-full flex-wrap items-start justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
  >
    <div class="flex min-w-0 flex-1 basis-56 items-start gap-2">
      <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">{firstSend.storageWarning}</span>
    </div>
    {#if confirmDiscardPending && firstSend.storageState.kind === "draft_conflict" && firstSend.attempt === null}
      <div
        data-testid="draft-storage-discard-confirm"
        class="w-full min-w-0 space-y-2 rounded-lg border border-status-warning/40 bg-bg-panel/80 px-2.5 py-2 text-xs"
      >
        <p class="min-w-0 break-words [overflow-wrap:anywhere] text-status-warning">
          {pendingDiscardWarning}
        </p>
        <div class="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
          <Button
            variant="warning"
            size="xs"
            class={WRAP_BTN_CLASS}
            data-testid="draft-storage-discard-confirm-btn"
            disabled={firstSend.busy}
            onclick={handleStorageDiscardConfirm}
          >
            Сбросить квитанцию
          </Button>
          <Button
            variant="ghost"
            size="xs"
            class={WRAP_BTN_CLASS}
            data-testid="draft-storage-discard-cancel-btn"
            onclick={() => (confirmDiscardPending = false)}
          >
            Отмена
          </Button>
        </div>
      </div>
    {:else}
      <div class="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
        {#if firstSend.storageState.kind === "draft_conflict" && firstSend.attempt === null}
          <Button
            variant="primary"
            size="xs"
            class={WRAP_BTN_CLASS}
            data-testid="draft-storage-restore"
            disabled={firstSend.busy}
            onclick={handleStorageRestore}
          >
            Восстановить прежнюю попытку
          </Button>
          <Button
            variant="warning"
            size="xs"
            class={WRAP_BTN_CLASS}
            data-testid="draft-storage-discard"
            disabled={firstSend.busy}
            onclick={() => (confirmDiscardPending = true)}
          >
            Сбросить прежнюю попытку
          </Button>
        {/if}
        <Button
          variant="secondary"
          size="xs"
          class={WRAP_BTN_CLASS}
          data-testid="draft-storage-retry"
          disabled={firstSend.busy}
          onclick={handleStorageRetry}
        >
          {firstSend.storageRetryLabel}
        </Button>
        {#if firstSend.storageCanAcknowledge}
          <Button
            variant="warning"
            size="xs"
            class={WRAP_BTN_CLASS}
            data-testid="draft-storage-acknowledge"
            onclick={handleStorageAcknowledge}
          >
            Продолжить без сохранения состояния
          </Button>
        {/if}
      </div>
    {/if}
  </div>
{/if}

{#if firstSend.legacyNodeLimitationNotice && !downgradeNoticeCoveredByAttemptPanel}
  <div
    role="status"
    data-testid="draft-legacy-notice"
    class="flex items-start gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
  >
    <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0 text-text-muted" />
    <span>{firstSend.legacyNodeLimitationNotice}</span>
  </div>
{/if}

{#if !nodesLoaded && nodesError && !firstSend.showRecoveryPanel}
  <div
    role="alert"
    data-testid="draft-nodes-error"
    class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
  >
    <div class="flex min-w-0 flex-1 items-start gap-2">
      <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0" />
      <span>Не удалось загрузить список машин: {nodesError}</span>
    </div>
    {#if onRetryNodes}
      <Button
        variant="secondary"
        size="xs"
        data-testid="draft-nodes-retry"
        disabled={nodesLoading}
        onclick={onRetryNodes}
      >
        Повторить
      </Button>
    {/if}
  </div>
{/if}

{#if firstSend.capabilityConflicts.length > 0 && !firstSend.showRecoveryPanel}
  <div
    role="alert"
    data-testid="draft-capability-conflict"
    class="space-y-1 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
  >
    {#each firstSend.capabilityConflicts as conflict (conflict)}
      <div class="flex items-start gap-2">
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span>{conflict}</span>
      </div>
    {/each}
  </div>
{/if}

{#if firstSend.showRecoveryPanel && attempt}
  <div
    role="alert"
    data-testid="draft-attempt-panel"
    class="space-y-2 rounded-xl border border-status-uncertain/40 bg-status-uncertain-soft px-3 py-2.5 text-xs text-text-primary"
  >
    <div class="space-y-1">
      {#if attemptHeadline}
        <div class="flex items-start gap-2 font-medium">
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0 text-status-uncertain" />
          <span>{attemptHeadline}</span>
        </div>
      {/if}
      {#if attemptDetail}
        <p class="pl-5 text-text-secondary">{attemptDetail}</p>
      {/if}
    </div>

    {#if confirmAbandon}
      <div
        data-testid="draft-abandon-confirm"
        class="ml-5 space-y-2 rounded-lg border border-status-warning/40 bg-bg-panel/80 px-2.5 py-2 text-xs"
      >
        <p class="text-status-warning">{abandonWarning}</p>
        <div class="flex flex-wrap items-center gap-1.5">
          <Button
            variant="warning"
            size="xs"
            data-testid="draft-abandon-confirm-btn"
            disabled={firstSend.busy}
            onclick={() => {
              confirmAbandon = false;
              firstSend.abandonAttempt({ clearDraft: false });
            }}
          >
            Сбросить попытку
          </Button>
          <Button
            variant="ghost"
            size="xs"
            data-testid="draft-abandon-cancel-btn"
            onclick={() => {
              confirmAbandon = false;
            }}
          >
            Отмена
          </Button>
        </div>
      </div>
    {:else}
      <div class="flex flex-wrap items-center gap-1.5 pl-5">
        {#if firstSend.targetNodeSupportsRecovery && !(attempt.sessionId === null && attempt.createConflict !== null)}
          <Button
            variant="secondary"
            size="xs"
            data-testid="draft-reconcile"
            disabled={!firstSend.canReconcile || !attemptNodeOnline}
            onclick={onReconcile}
          >
            <Icon
              name="refresh-cw"
              size={12}
              class={firstSend.reconciling ? "animate-spin" : ""}
            />
            {firstSend.reconciling ? "Сверка…" : "Сверить"}
          </Button>
        {/if}

        {#if canReplayLost}
          <Button
            variant="warning"
            size="xs"
            data-testid="draft-continue"
            disabled={firstSend.busy || !attemptNodeOnline}
            onclick={onReplayLostInput}
          >
            Повторить отправку
          </Button>
        {:else if !continuationBlocker}
          <Button
            variant="primary"
            size="xs"
            data-testid="draft-continue"
            disabled={firstSend.busy || !attemptNodeOnline}
            onclick={onContinue}
          >
            {attempt.sessionId ? "Продолжить в сессии" : "Продолжить отправку"}
          </Button>
        {/if}

        {#if attempt.sessionId}
          <Button
            variant={openSessionIsPrimary ? "primary" : "secondary"}
            size="xs"
            data-testid="draft-open-created"
            onclick={() => onOpenSession(attempt.nodeId, attempt.sessionId!)}
          >
            Открыть сессию
          </Button>
        {/if}

        <Button
          variant="ghost"
          size="xs"
          data-testid="draft-abandon-trigger"
          disabled={firstSend.busy}
          onclick={() => {
            confirmAbandon = true;
          }}
        >
          Начать заново
        </Button>
      </div>
    {/if}
  </div>
{/if}

{#if validationError || (!firstSend.showRecoveryPanel && firstSend.recoveryNotice)}
  <div
    role="alert"
    data-testid="draft-validation-alert"
    class="flex items-start justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
  >
    <div class="flex min-w-0 flex-1 items-start gap-2">
      <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0" />
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        {validationError ?? firstSend.recoveryNotice}
      </span>
    </div>
    {#if validationError && onClearValidationError}
      <button
        type="button"
        aria-label="Скрыть предупреждение"
        onclick={onClearValidationError}
        class="shrink-0 rounded p-0.5 hover:bg-bg-hover cursor-pointer"
      >
        <Icon name="x" size={12} />
      </button>
    {/if}
  </div>
{/if}

{#if visibleFiles.length > 0}
  <DraftFilesList {firstSend} files={visibleFiles} {isPhone} {onPreviewFile} />
{/if}
