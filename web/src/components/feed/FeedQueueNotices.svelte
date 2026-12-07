<script lang="ts">
  import { onDestroy } from "svelte";
  import type { QueueMutationRisk } from "../../lib/queueMutationRecovery.svelte.js";
  import {
    describeEditConflict,
    OLD_NODE_QUEUE_LIMITATION,
    type ProcessRestartAvailability,
  } from "../../lib/queuePresentation.js";
  import type { QueueMutationTarget } from "../../lib/sessionCommandRecoveryStorage.js";
  import type {
    PendingQueuePromote,
    QueueDeleteEntry,
    QueueEditEntry,
  } from "../../stores/queue.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import QueueMutationRecoveryNotice from "./QueueMutationRecoveryNotice.svelte";

  interface Props {
    orphanedEdits: readonly QueueEditEntry[];
    orphanedMutationRisks?: readonly QueueMutationRisk[];
    promotes: readonly PendingQueuePromote[];
    deleting: Record<string, QueueDeleteEntry>;
    activeRootTurnId: string | null;
    showOldNodeLimitation: boolean;
    canWrite: boolean;
    writeDisabledReason: string | null;
    resyncing: boolean;
    restartAvailability: ProcessRestartAvailability;
    restarting: boolean;
    suppressRestartButton?: boolean;
    isPhone?: boolean;
    onReconcileSession: () => void;
    onDismissEdit: (msgId: string) => void;
    onReconcilePromote: (commandId: string) => void;
    onReplayPromote: (commandId: string) => void;
    onDismissPromote: (commandId: string) => void;
    onDismissDeleteError: (msgId: string) => void;
    onDismissMutationRisk?: (target: QueueMutationTarget) => void;
    onRestartProcess?: () => void;
  }

  let {
    orphanedEdits,
    orphanedMutationRisks = [],
    promotes,
    deleting,
    activeRootTurnId,
    showOldNodeLimitation,
    canWrite,
    writeDisabledReason,
    resyncing,
    restartAvailability,
    restarting,
    suppressRestartButton = false,
    isPhone = false,
    onReconcileSession,
    onDismissEdit,
    onReconcilePromote,
    onReplayPromote,
    onDismissPromote,
    onDismissDeleteError,
    onDismissMutationRisk,
    onRestartProcess,
  }: Props = $props();

  let copiedKey = $state<string | null>(null);
  let copyErrorKey = $state<string | null>(null);
  let copyTimer: ReturnType<typeof setTimeout> | null = null;

  const deleteAlerts = $derived(
    Object.values(deleting).filter((d) => d.phase === "error"),
  );
  const touchActionClass = $derived(
    isPhone ? "min-h-[44px] min-w-[44px] px-3" : "",
  );

  function clearCopyTimer(): void {
    if (copyTimer !== null) {
      clearTimeout(copyTimer);
      copyTimer = null;
    }
  }

  onDestroy(clearCopyTimer);

  async function copyText(key: string, text: string): Promise<void> {
    clearCopyTimer();
    copiedKey = null;
    copyErrorKey = null;
    try {
      if (
        typeof navigator === "undefined" ||
        !navigator.clipboard ||
        typeof navigator.clipboard.writeText !== "function"
      ) {
        throw new Error("Clipboard unavailable");
      }
      await navigator.clipboard.writeText(text);
      copiedKey = key;
    } catch {
      copyErrorKey = key;
    }
    copyTimer = setTimeout(() => {
      copiedKey = null;
      copyErrorKey = null;
      copyTimer = null;
    }, 2000);
  }
</script>

<div class="space-y-2 py-1.5" data-testid="feed-queue-notices">
  {#if showOldNodeLimitation}
    <div
      role="status"
      data-testid="queue-old-node-notice"
      class="flex items-start gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
    >
      <Icon name="circle-alert" size={14} class="mt-0.5 shrink-0 text-text-secondary" />
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        {OLD_NODE_QUEUE_LIMITATION}
      </span>
    </div>
  {/if}

  {#each orphanedMutationRisks as risk (`${risk.msgId}:${risk.kind}:${risk.msgVersion}`)}
    <QueueMutationRecoveryNotice
      {risk}
      hasInMemoryDraft={risk.kind === "queue_edit" &&
        orphanedEdits.some(
          (edit) => edit.msgId === risk.msgId && edit.baseVersion === risk.msgVersion,
        )}
      {resyncing}
      {isPhone}
      onReconcile={onReconcileSession}
      onDismiss={onDismissMutationRisk}
    />
  {/each}

  {#each deleteAlerts as del (del.msgId)}
    <div
      role="alert"
      data-testid="queue-delete-notice"
      data-queue-id={del.msgId}
      data-delete-status={del.phase}
      class="flex {isPhone
        ? 'flex-col items-stretch'
        : 'flex-wrap items-center justify-between'} gap-2 rounded-xl border px-3 py-2 text-xs {del.phase ===
      'uncertain'
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
    >
      <span class="min-w-0 {isPhone ? 'w-full' : 'flex-1 basis-52'} break-words [overflow-wrap:anywhere]">
        {del.error ?? "Не удалось удалить запись очереди."}
      </span>
      <div class="flex {isPhone ? 'w-full' : 'shrink-0'} flex-wrap items-center gap-1.5">
        {#if del.phase === "uncertain"}
          <Button
            variant="warning"
            size="xs"
            class={touchActionClass}
            disabled={resyncing}
            onclick={onReconcileSession}
          >
            <Icon name="refresh-cw" size={12} class={resyncing ? "motion-safe:animate-spin" : ""} />
            Сверить
          </Button>
        {/if}
        <Button
          variant="ghost"
          size="xs"
          class={touchActionClass}
          onclick={() => onDismissDeleteError(del.msgId)}
        >
          Скрыть
        </Button>
      </div>
    </div>
  {/each}

  {#each orphanedEdits as edit (edit.msgId)}
    {@const info = describeEditConflict(edit, null)}
    {@const isUncertain = edit.phase === "uncertain"}
    {@const hasMatchingRisk =
      isUncertain &&
      orphanedMutationRisks.some(
        (risk) =>
          risk.kind === "queue_edit" &&
          risk.msgId === edit.msgId &&
          risk.msgVersion === edit.baseVersion,
      )}
    <div
      role="alert"
      data-testid="queue-orphaned-edit"
      data-queue-id={edit.msgId}
      data-uncertain={isUncertain ? "true" : "false"}
      class="space-y-2 rounded-xl border px-3 py-2.5 text-xs {isUncertain
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : 'border-status-warning/35 bg-status-warning-soft text-status-warning'}"
    >
      {#if !hasMatchingRisk}
        <div class="flex items-start gap-2">
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
          <p class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
            {info?.message ?? "Запись исчезла из очереди. Ваш текст сохранён для копирования."}
          </p>
        </div>
      {/if}

      <div
        data-testid="queue-orphaned-unsaved"
        class="rounded-lg border border-border-default bg-bg-panel/90 px-2.5 py-1.5 text-text-primary"
      >
        <div class="mb-0.5 text-[11px] text-text-secondary">
          Ваш несохранённый текст (из v{edit.baseVersion}):
        </div>
        <p class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-xs">
          {edit.text}
        </p>
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        <Button
          variant="secondary"
          size="xs"
          data-testid="queue-orphaned-copy"
          class={touchActionClass}
          onclick={() => void copyText(`orphan-${edit.msgId}`, edit.text)}
        >
          <Icon name={copiedKey === `orphan-${edit.msgId}` ? "check" : "copy"} size={12} />
          {copiedKey === `orphan-${edit.msgId}`
            ? "Скопировано"
            : copyErrorKey === `orphan-${edit.msgId}`
              ? "Ошибка копирования"
              : "Скопировать"}
        </Button>

        {#if isUncertain && !hasMatchingRisk}
          <Button
            variant="warning"
            size="xs"
            data-testid="queue-orphaned-reconcile"
            class={touchActionClass}
            disabled={resyncing}
            onclick={onReconcileSession}
          >
            <Icon name="refresh-cw" size={12} class={resyncing ? "motion-safe:animate-spin" : ""} />
            Сверить
          </Button>
        {/if}

        <Button
          variant="ghost"
          size="xs"
          data-testid="queue-orphaned-dismiss"
          class={touchActionClass}
          disabled={edit.phase === "submitting"}
          onclick={() => onDismissEdit(edit.msgId)}
        >
          Скрыть
        </Button>
      </div>
    </div>
  {/each}

  {#each promotes as p (p.commandId)}
    {@const wrongTurn = activeRootTurnId !== p.expectedTurnId}
    <div
      role={p.status === "submitting" || p.status === "awaiting_sync" ? "status" : "alert"}
      data-testid="queue-promote-notice"
      data-command-id={p.commandId}
      data-promote-status={p.status}
      data-from-storage={p.fromStorage ? "true" : "false"}
      class="space-y-2 rounded-xl border px-3 py-2.5 text-xs {p.status === 'uncertain' ||
      p.status === 'owner_uncertain'
        ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
        : p.status === 'submitting' || p.status === 'awaiting_sync'
          ? 'border-border-default bg-bg-surface text-text-secondary'
          : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
    >
      <div class="flex items-start gap-2">
        {#if p.status === "submitting" || p.status === "awaiting_sync"}
          <Icon name="loader-circle" size={14} class="mt-0.5 shrink-0 motion-safe:animate-spin" />
        {:else}
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        {/if}
        <div class="min-w-0 flex-1 space-y-1">
          <p class="break-words [overflow-wrap:anywhere]">
            {#if p.status === "submitting"}
              Переводим запись очереди (v{p.version}) в уточнение активного хода…
            {:else if p.status === "awaiting_sync"}
              {p.error ?? "Уточнение принято, ждём подтверждения в ленте…"}
            {:else}
              {p.error ?? "Не удалось перевести запись очереди в уточнение."}
            {/if}
          </p>
          {#if p.status === "uncertain" || p.status === "owner_uncertain"}
            <p class="text-[11px] opacity-90">
              Скрытие не отменяет прошлую команду — новая попытка без сверки может создать дубль.
            </p>
          {/if}
          {#if p.restartRequired && !restarting && suppressRestartButton}
            <p class="text-[11px] opacity-90">
              Перезапуск процесса доступен в панели у поля ввода.
            </p>
          {:else if p.restartRequired && !restarting && !restartAvailability.allowed && restartAvailability.reason}
            <p class="text-[11px] opacity-90">
              Перезапуск недоступен: {restartAvailability.reason}
            </p>
          {/if}
          {#if p.text}
            <p
              data-testid="queue-promote-text"
              class="rounded border border-border-subtle bg-bg-panel/80 px-2 py-1 whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-text-primary"
            >
              {p.text}
            </p>
          {/if}
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        {#if p.status === "uncertain" || p.status === "owner_uncertain"}
          <Button
            variant="warning"
            size="xs"
            data-testid="queue-promote-reconcile"
            class={touchActionClass}
            disabled={p.reconciling || resyncing}
            onclick={() => onReconcilePromote(p.commandId)}
          >
            <Icon
              name="refresh-cw"
              size={12}
              class={p.reconciling || resyncing ? "motion-safe:animate-spin" : ""}
            />
            Сверить
          </Button>
        {/if}

        {#if p.status === "uncertain"}
          <Tooltip
            disabled={canWrite && !p.reconciling && !wrongTurn}
            text={wrongTurn
              ? activeRootTurnId === null
                ? "Активный ход уже завершился — повтор тем же ключом невозможен"
                : "Активный ход уже сменился — повтор тем же ключом невозможен"
              : writeDisabledReason ?? "Выполняется сверка…"}
            placement="top"
          >
            <Button
              variant="warning"
              size="xs"
              data-testid="queue-promote-replay"
              class={touchActionClass}
              disabled={!canWrite || p.reconciling || wrongTurn}
              onclick={() => onReplayPromote(p.commandId)}
            >
              <Icon name="rotate-ccw" size={12} />
              Повторить (тот же ключ)
            </Button>
          </Tooltip>
        {/if}

        {#if p.restartRequired && onRestartProcess && !restarting && !suppressRestartButton}
          <Tooltip
            disabled={restartAvailability.allowed}
            text={restartAvailability.reason ?? "Перезапуск сейчас недоступен."}
            placement="top"
          >
            <Button
              variant="warning"
              size="xs"
              data-testid="queue-promote-restart"
              class={touchActionClass}
              disabled={!restartAvailability.allowed}
              onclick={onRestartProcess}
            >
              <Icon name="refresh-cw" size={12} />
              Перезапустить процесс
            </Button>
          </Tooltip>
        {/if}

        {#if p.text}
          <Button
            variant="secondary"
            size="xs"
            data-testid="queue-promote-copy"
            class={touchActionClass}
            onclick={() => void copyText(`promote-${p.commandId}`, p.text!)}
          >
            <Icon name={copiedKey === `promote-${p.commandId}` ? "check" : "copy"} size={12} />
            {copiedKey === `promote-${p.commandId}` ? "Скопировано" : "Скопировать"}
          </Button>
        {/if}

        {#if p.status !== "submitting"}
          <Button
            variant="ghost"
            size="xs"
            data-testid="queue-promote-dismiss"
            class={touchActionClass}
            disabled={p.reconciling}
            onclick={() => onDismissPromote(p.commandId)}
          >
            Скрыть
          </Button>
        {/if}
      </div>
    </div>
  {/each}
</div>
