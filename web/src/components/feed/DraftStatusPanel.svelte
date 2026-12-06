<script lang="ts">
  import type { NodeInfo } from "../../gen/client.js";
  import {
    findContinuationBlocker,
    requiresExplicitRemoval,
    type FirstSendFile,
  } from "../../lib/firstSendState.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    validationError?: string | null;
    onClearValidationError?: () => void;
    onReconcile: () => void;
    onContinue: () => void;
    onReplayLostInput: () => void;
    onOpenSession: (nodeId: string, sessionId: string) => void;
  }

  let {
    firstSend,
    nodes,
    validationError = null,
    onClearValidationError,
    onReconcile,
    onContinue,
    onReplayLostInput,
    onOpenSession,
  }: Props = $props();

  let replaceInputEl = $state<HTMLInputElement | null>(null);
  let replaceTarget = $state<{
    attachmentId: string;
    mode: "replace" | "reattach";
  } | null>(null);

  const visibleFiles = $derived(
    firstSend.files.filter((f) => f.status !== "removed"),
  );
  const needsNodeConfirmCount = $derived(
    visibleFiles.filter((f) => f.status === "needs_node_confirmation").length,
  );
  const attempt = $derived(firstSend.attempt);
  const continuationBlocker = $derived(
    attempt ? findContinuationBlocker(attempt, firstSend.files) : null,
  );
  const canReplayLost = $derived(
    Boolean(
      attempt?.sessionId &&
        attempt.input.kind === "uncertain" &&
        attempt.input.pending === null &&
        !firstSend.busy,
    ),
  );
  const attemptNode = $derived(
    attempt ? nodes.find((n) => n.nodeId === attempt.nodeId) : undefined,
  );
  const attemptNodeOnline = $derived(attemptNode?.state === "online");

  function fileDisplayName(item: FirstSendFile): string {
    return item.ref?.name ?? item.file?.name ?? `Вложение ${item.attachmentId.slice(0, 8)}`;
  }

  function fileStatusLabel(item: FirstSendFile): string {
    switch (item.status) {
      case "pending":
        return "Готов к отправке";
      case "needs_node_confirmation":
        return "Требует подтверждения для новой машины";
      case "uploading":
        return "Загрузка…";
      case "accepted":
        return item.ref ? "Загружен" : "Принят (нужна сверка метаданных)";
      case "failed":
        return "Ошибка загрузки";
      case "uncertain":
        return "Статус загрузки неизвестен";
      case "legacy_uncertain":
        return "Статус загрузки неизвестен (узел без сверки)";
      case "integrity_conflict":
        return "Конфликт целостности";
      case "missing_after_reload":
        return "Файл не сохранился после перезагрузки";
      case "removed":
        return "Удалён";
    }
  }

  function triggerFilePicker(
    attachmentId: string,
    mode: "replace" | "reattach",
  ): void {
    replaceTarget = { attachmentId, mode };
    replaceInputEl?.click();
  }

  function handleReplaceFileChange(event: Event): void {
    const input = event.currentTarget as HTMLInputElement;
    const picked = input.files?.[0];
    const target = replaceTarget;
    replaceTarget = null;
    input.value = "";
    if (!picked || !target) return;
    if (target.mode === "reattach") {
      firstSend.reattachFileForRetry(target.attachmentId, picked);
    } else {
      firstSend.replaceFile(target.attachmentId, picked);
    }
  }

  const createdSummary = $derived.by<string | null>(() => {
    if (!attempt) return null;
    if (attempt.sessionId) {
      return `Сессия уже создана (${attempt.sessionId}). Повтор продолжит её без создания дубля.`;
    }
    if (attempt.createUncertain) {
      return "Создание сессии не подтверждено; отказ не доказан. Сначала выполните сверку квитанций.";
    }
    return "Подготовка запуска сессии…";
  });

  const remainingSummary = $derived.by<string | null>(() => {
    if (!attempt) return null;
    if (attempt.input.kind === "accepted") {
      if (attempt.input.deliveryState === "not_sent") {
        return "Ввод принят узлом, но не передан исполнителю. Проверьте текст и отправьте новую попытку.";
      }
      if (attempt.input.deliveryState === "uncertain") {
        return "Ввод принят узлом, исход передачи исполнителю неизвестен. Проверьте сессию перед новым действием.";
      }
      return "Ввод принят узлом; сверьте статус доставки или откройте сессию.";
    }
    if (attempt.input.kind === "uncertain") {
      if (attempt.input.pending === null) {
        return "Исход отправки сообщения неизвестен, а текст потерян после перезагрузки. Выполните сверку или введите текст заново для повтора с тем же ключом.";
      }
      return "Исход отправки сообщения неизвестен. Выполните сверку или продолжите отправку с тем же ключом.";
    }
    const pendingUploads = visibleFiles.filter((f) => f.status !== "accepted").length;
    if (pendingUploads > 0) {
      return `Осталось обработать вложений: ${pendingUploads}, затем отправить первое сообщение.`;
    }
    if (attempt.sessionId) {
      return "Осталось отправить первое сообщение в созданную сессию.";
    }
    return null;
  });
</script>

<input
  bind:this={replaceInputEl}
  type="file"
  class="hidden"
  onchange={handleReplaceFileChange}
/>

{#if firstSend.lastCompletedSession}
  <div
    role="status"
    data-testid="draft-completed-notice"
    class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-online/30 bg-status-online-soft px-3 py-2 text-xs text-text-primary"
  >
    <div class="min-w-0 flex-1">
      Сессия <code class="font-mono">{firstSend.lastCompletedSession.sessionId}</code> создана и первое сообщение отправлено.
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

{#if firstSend.storageWarning && !firstSend.storageRiskAcknowledged}
  <div
    role="alert"
    data-testid="draft-storage-warning"
    class="flex flex-wrap items-start justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
  >
    <div class="flex min-w-0 flex-1 items-start gap-2">
      <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
      <span>{firstSend.storageWarning}</span>
    </div>
    <Button
      variant="warning"
      size="xs"
      onclick={() => firstSend.acknowledgeStorageUnavailable()}
    >
      Продолжить без сохранения ключей
    </Button>
  </div>
{/if}

{#if firstSend.legacyNodeLimitationNotice}
  <div
    role="status"
    class="flex items-start gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
  >
    <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0 text-text-muted" />
    <span>{firstSend.legacyNodeLimitationNotice}</span>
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
      {#if createdSummary}
        <div class="flex items-start gap-2 font-medium">
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0 text-status-uncertain" />
          <span>{createdSummary}</span>
        </div>
      {/if}
      {#if remainingSummary}
        <p class="pl-5 text-text-secondary">{remainingSummary}</p>
      {/if}
      {#if attempt.issue}
        <p class="pl-5 text-status-danger">{attempt.issue.message}</p>
      {:else if firstSend.recoveryNotice}
        <p class="pl-5 text-text-secondary">{firstSend.recoveryNotice}</p>
      {/if}
      {#if continuationBlocker && continuationBlocker !== attempt.issue?.message}
        <p class="pl-5 text-status-warning">{continuationBlocker}</p>
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-1.5 pl-5">
      {#if firstSend.targetNodeSupportsRecovery}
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
          Повторить с тем же ключом
        </Button>
      {:else if !continuationBlocker}
        <Button
          variant="primary"
          size="xs"
          data-testid="draft-continue"
          disabled={firstSend.busy || !attemptNodeOnline}
          onclick={onContinue}
        >
          Продолжить отправку
        </Button>
      {/if}

      {#if attempt.sessionId}
        <Button
          variant="secondary"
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
        disabled={firstSend.busy}
        onclick={() => firstSend.abandonAttempt({ clearDraft: false })}
      >
        Начать заново
      </Button>
    </div>
  </div>
{:else if validationError || firstSend.recoveryNotice}
  <div
    role="alert"
    data-testid="draft-validation-alert"
    class="flex items-start justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
  >
    <div class="flex min-w-0 flex-1 items-start gap-2">
      <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0" />
      <span>{validationError ?? firstSend.recoveryNotice}</span>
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
  <div data-testid="draft-files-list" class="space-y-1.5">
    {#if needsNodeConfirmCount > 1}
      <div class="flex items-center justify-between gap-2 rounded-lg border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning">
        <span>После смены машины подтвердите отправку выбранных файлов ({needsNodeConfirmCount}).</span>
        <Button
          variant="warning"
          size="xs"
          disabled={firstSend.busy}
          onclick={() => firstSend.confirmAllFilesForCurrentNode()}
        >
          Подтвердить все
        </Button>
      </div>
    {/if}

    {#each visibleFiles as item (item.attachmentId)}
      {@const hasProblem =
        item.status === "failed" ||
        item.status === "uncertain" ||
        item.status === "legacy_uncertain" ||
        item.status === "integrity_conflict" ||
        item.status === "missing_after_reload" ||
        item.status === "needs_node_confirmation"}
      <div
        data-testid="draft-file-row"
        data-file-status={item.status}
        class="rounded-lg border px-2.5 py-1.5 text-xs {item.status === 'integrity_conflict' ||
        item.status === 'failed'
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
                : item.status === "uploading"
                  ? "loader-circle"
                  : hasProblem
                    ? "triangle-alert"
                    : "paperclip"}
              size={13}
              class="shrink-0 {item.status === 'accepted'
                ? 'text-status-online'
                : item.status === 'uploading'
                  ? 'animate-spin text-text-muted'
                  : item.status === 'failed' || item.status === 'integrity_conflict'
                    ? 'text-status-danger'
                    : hasProblem
                      ? 'text-status-warning'
                      : 'text-text-secondary'}"
            />
            <span class="truncate font-medium text-text-primary">
              {fileDisplayName(item)}
            </span>
            <span class="shrink-0 text-[11px] text-text-muted">
              · {fileStatusLabel(item)}
            </span>
          </div>

          <div class="flex shrink-0 items-center gap-1">
            {#if item.status === "needs_node_confirmation"}
              <Button
                variant="warning"
                size="xs"
                disabled={firstSend.busy}
                onclick={() => firstSend.confirmFileForCurrentNode(item.attachmentId)}
              >
                Подтвердить
              </Button>
            {/if}

            {#if item.status === "failed" || item.status === "missing_after_reload"}
              <Button
                variant="secondary"
                size="xs"
                disabled={firstSend.busy || firstSend.isInputFrozen}
                onclick={() => triggerFilePicker(item.attachmentId, "replace")}
              >
                Выбрать заново
              </Button>
            {/if}

            {#if item.status === "uncertain" && item.file === null && firstSend.targetNodeSupportsRecovery}
              <Button
                variant="secondary"
                size="xs"
                disabled={firstSend.busy}
                onclick={() => triggerFilePicker(item.attachmentId, "reattach")}
              >
                Прикрепить тот же файл
              </Button>
            {/if}

            {#if requiresExplicitRemoval(item)}
              <Button
                variant="ghost"
                size="xs"
                disabled={firstSend.busy}
                onclick={() => firstSend.acknowledgeAndRemoveFile(item.attachmentId)}
              >
                Осознанно удалить
              </Button>
            {:else if !firstSend.isInputFrozen && item.status !== "uploading"}
              <button
                type="button"
                disabled={firstSend.busy}
                aria-label="Удалить файл {fileDisplayName(item)}"
                onclick={() => firstSend.removeFile(item.attachmentId)}
                class="inline-flex h-6 w-6 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-status-danger disabled:opacity-40 cursor-pointer"
              >
                <Icon name="x" size={12} />
              </button>
            {/if}
          </div>
        </div>

        {#if item.issue}
          <p role="alert" class="mt-1 pl-5 text-[11px] leading-snug text-status-danger">
            {item.issue.message}
          </p>
        {/if}
      </div>
    {/each}
  </div>
{/if}
