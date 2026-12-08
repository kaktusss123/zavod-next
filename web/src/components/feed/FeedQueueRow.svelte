<script lang="ts">
  import { onDestroy } from "svelte";
  import type { QueuedMessage } from "../../gen/client.js";
  import { isTouchPhoneInput } from "../../lib/composerActions.js";
  import type { QueueMutationRisk } from "../../lib/queueMutationRecovery.svelte.js";
  import {
    describeEditConflict,
    describeQueueItemState,
  } from "../../lib/queuePresentation.js";
  import type { QueueMutationTarget } from "../../lib/sessionCommandRecoveryStorage.js";
  import type {
    QueueDeleteEntry,
    QueueEditEntry,
  } from "../../stores/queue.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import QueueMutationRecoveryNotice from "./QueueMutationRecoveryNotice.svelte";

  interface Props {
    addressKey: string;
    activeRootTurnId: string | null;
    message: QueuedMessage;
    suppressDuplicateText?: boolean;
    editDraft?: QueueEditEntry;
    deleteState?: QueueDeleteEntry;
    mutationRisks?: readonly QueueMutationRisk[];
    promoteBusy?: boolean;
    promoteBlocked?: boolean;
    supportsGuarded: boolean;
    canWrite: boolean;
    writeDisabledReason: string | null;
    canPromote: boolean;
    promoteDisabledReason?: string | null;
    resyncing?: boolean;
    isPhone?: boolean;
    onStartEdit: (msg: QueuedMessage) => void;
    onChangeEditText: (msgId: string, text: string) => void;
    onSaveEdit: (msg: QueuedMessage) => void;
    onCancelEdit: (msgId: string) => void;
    onRebaseEdit: (msg: QueuedMessage) => void;
    onDelete: (msg: QueuedMessage) => void;
    onPromote: (msg: QueuedMessage, expectedTurnId: string) => void;
    onReconcile?: () => void;
    onDismissMutationRisk?: (target: QueueMutationTarget) => void;
  }

  interface GestureSnapshot {
    readonly action: "edit" | "delete" | "promote";
    readonly addressKey: string;
    readonly turnId: string | null;
    readonly msgId: string;
    readonly version: number;
  }

  let {
    addressKey,
    activeRootTurnId,
    message,
    suppressDuplicateText = false,
    editDraft,
    deleteState,
    mutationRisks = [],
    promoteBusy = false,
    promoteBlocked = false,
    supportsGuarded,
    canWrite,
    writeDisabledReason,
    canPromote,
    promoteDisabledReason = null,
    resyncing = false,
    isPhone = false,
    onStartEdit,
    onChangeEditText,
    onSaveEdit,
    onCancelEdit,
    onRebaseEdit,
    onDelete,
    onPromote,
    onReconcile,
    onDismissMutationRisk,
  }: Props = $props();

  let isComposing = $state(false);
  let copyState = $state<"idle" | "copied" | "error">("idle");
  let copyTimer: ReturnType<typeof setTimeout> | null = null;
  let capturedGesture: GestureSnapshot | null = null;

  const presentation = $derived(describeQueueItemState(message));
  const editConflict = $derived(
    editDraft ? describeEditConflict(editDraft, message) : null,
  );
  const editBlockedByRisk = $derived(
    mutationRisks.some(
      (risk) => risk.kind === "queue_edit" && risk.msgVersion === message.version,
    ),
  );
  const deleteBlockedByRisk = $derived(
    mutationRisks.some(
      (risk) => risk.kind === "queue_delete" && risk.msgVersion === message.version,
    ),
  );
  const hasMatchingUncertainEditRisk = $derived(
    Boolean(
      editDraft &&
        editConflict?.kind === "uncertain" &&
        mutationRisks.some(
          (risk) => risk.kind === "queue_edit" && risk.msgVersion === editDraft.baseVersion,
        ),
    ),
  );
  const isBusy = $derived(
    editDraft?.phase === "submitting" ||
      editDraft?.phase === "awaiting_sync" ||
      deleteState?.phase === "submitting" ||
      deleteState?.phase === "awaiting_sync" ||
      promoteBusy,
  );
  const allowsEmptySave = $derived(
    message.state === "oversized" && (message.attachments?.length ?? 0) > 0,
  );
  const canSaveEdit = $derived(
    Boolean(
      editDraft &&
        editDraft.phase === "editing" &&
        editConflict === null &&
        !editBlockedByRisk &&
        supportsGuarded &&
        canWrite &&
        (editDraft.text.trim().length > 0 || allowsEmptySave),
    ),
  );
  const canEditRow = $derived(
    supportsGuarded && canWrite && presentation.canEdit && !isBusy && !editBlockedByRisk,
  );
  const canDeleteRow = $derived(
    supportsGuarded && canWrite && presentation.canDelete && !isBusy && !deleteBlockedByRisk,
  );
  const showPromoteAction = $derived(
    supportsGuarded && presentation.canPromote && canPromote && Boolean(activeRootTurnId),
  );
  const touchBtnClass = $derived(
    isPhone
      ? "min-h-[44px] min-w-[44px] px-3 py-2 text-[13px]"
      : "min-h-[30px] px-2.5 py-1 text-[13px]",
  );
  const borderClass = $derived.by(() => {
    if (message.state === "uncertain") {
      return "border-status-uncertain/45 bg-status-uncertain-soft/60";
    }
    if (message.state === "blocked" || message.state === "oversized") {
      return "border-status-warning/40 bg-status-warning-soft/50";
    }
    if (presentation.dashed) {
      return "border-dashed border-border-default bg-bg-surface/40";
    }
    return "border-border-subtle bg-bg-surface/40";
  });

  function clearCopyTimer(): void {
    if (copyTimer !== null) {
      clearTimeout(copyTimer);
      copyTimer = null;
    }
  }

  onDestroy(clearCopyTimer);

  function captureGesture(action: GestureSnapshot["action"]): void {
    capturedGesture = {
      action,
      addressKey,
      turnId: activeRootTurnId,
      msgId: message.id,
      version: message.version,
    };
  }

  function verifyAndConsumeGesture(action: GestureSnapshot["action"]): boolean {
    const snap = capturedGesture;
    capturedGesture = null;
    if (!snap) return true;
    if (
      snap.action !== action ||
      snap.addressKey !== addressKey ||
      snap.msgId !== message.id ||
      snap.version !== message.version
    ) {
      return false;
    }
    if (action === "promote" && snap.turnId !== activeRootTurnId) {
      return false;
    }
    return true;
  }

  function handleActionKeydown(
    event: KeyboardEvent,
    action: GestureSnapshot["action"],
  ): void {
    if (event.key === "Enter" || event.key === " ") {
      if (event.repeat) {
        event.preventDefault();
        return;
      }
      captureGesture(action);
    }
  }

  function handleEditClick(): void {
    if (!verifyAndConsumeGesture("edit") || !canEditRow) return;
    onStartEdit(message);
  }

  function handleDeleteClick(): void {
    if (!verifyAndConsumeGesture("delete") || !canDeleteRow) return;
    onDelete(message);
  }

  function handlePromoteClick(): void {
    if (!verifyAndConsumeGesture("promote")) return;
    if (!showPromoteAction || !activeRootTurnId || isBusy || promoteBlocked) return;
    onPromote(message, activeRootTurnId);
  }

  function handleEditKeydown(event: KeyboardEvent): void {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      if (editDraft?.phase !== "submitting") {
        onCancelEdit(message.id);
      }
      return;
    }
    if (
      event.key === "Enter" &&
      !event.shiftKey &&
      !event.altKey &&
      !isComposing &&
      !event.isComposing
    ) {
      if (isTouchPhoneInput(isPhone) && !event.ctrlKey && !event.metaKey) {
        return;
      }
      event.preventDefault();
      if (canSaveEdit) {
        onSaveEdit(message);
      }
    }
  }

  async function copyText(text: string): Promise<void> {
    clearCopyTimer();
    try {
      if (
        typeof navigator === "undefined" ||
        !navigator.clipboard ||
        typeof navigator.clipboard.writeText !== "function"
      ) {
        throw new Error("Clipboard unavailable");
      }
      await navigator.clipboard.writeText(text);
      copyState = "copied";
    } catch {
      copyState = "error";
    }
    copyTimer = setTimeout(() => {
      copyState = "idle";
      copyTimer = null;
    }, 2000);
  }
</script>

<div
  data-testid="feed-queue-row"
  data-queue-id={message.id}
  data-queue-version={message.version}
  data-queue-state={message.state}
  data-queue-position={message.position}
  class="py-1.5"
>
  <div class="rounded-xl border px-3 py-2 transition-colors {borderClass}">
    {#if mutationRisks.length > 0}
      <div class="mb-2 space-y-1.5">
        {#each mutationRisks as risk (`${risk.kind}:${risk.msgVersion}`)}
          <QueueMutationRecoveryNotice
            {risk}
            hasInMemoryDraft={risk.kind === "queue_edit" &&
              editDraft?.baseVersion === risk.msgVersion}
            {resyncing}
            {isPhone}
            {onReconcile}
            onDismiss={onDismissMutationRisk}
          />
        {/each}
      </div>
    {/if}

    {#if editDraft}
      <form
        autocomplete="off"
        onsubmit={(e) => {
          e.preventDefault();
          if (canSaveEdit) onSaveEdit(message);
        }}
        class="space-y-2"
      >
        {#if editConflict}
          <div
            role="alert"
            data-testid="queue-edit-conflict"
            data-conflict-kind={editConflict.kind}
            class="space-y-1.5 rounded-lg border px-2.5 py-2 text-xs {editConflict.kind ===
            'uncertain'
              ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
              : 'border-status-warning/40 bg-status-warning-soft text-status-warning'}"
          >
            {#if !hasMatchingUncertainEditRisk}
              <p class="font-medium">{editConflict.message}</p>
            {/if}
            <div
              data-testid="queue-edit-actual"
              class="rounded border border-border-default bg-bg-panel/80 px-2 py-1.5 text-text-primary"
            >
              <div class="mb-0.5 text-[11px] text-text-secondary">
                Фактическая версия v{message.version}:
              </div>
              <p class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-xs">
                {message.text}
              </p>
            </div>
            <div class="flex flex-wrap items-center gap-1.5 pt-0.5">
              <button
                type="button"
                data-testid="queue-edit-copy-unsaved"
                onclick={() => void copyText(editDraft.text)}
                class="inline-flex items-center gap-1 rounded-lg border border-border-default bg-bg-surface text-text-primary hover:bg-bg-hover cursor-pointer {touchBtnClass}"
              >
                <Icon name={copyState === "copied" ? "check" : "copy"} size={13} />
                {copyState === "copied"
                  ? "Скопировано"
                  : copyState === "error"
                    ? "Ошибка копирования"
                    : "Скопировать мой текст"}
              </button>
              {#if editConflict.canRebase && supportsGuarded && canWrite}
                <button
                  type="button"
                  data-testid="queue-edit-rebase-btn"
                  onclick={() => onRebaseEdit(message)}
                  class="inline-flex items-center gap-1 rounded-lg border border-status-warning/50 bg-status-warning/15 text-status-warning hover:bg-status-warning/25 cursor-pointer {touchBtnClass}"
                >
                  Применить к v{message.version}
                </button>
              {/if}
            </div>
          </div>
        {/if}

        <textarea
          autocomplete="off"
          rows={2}
          value={editDraft.text}
          data-testid="queue-edit-textarea"
          aria-label="Редактировать сообщение в очереди"
          disabled={editDraft.phase !== "editing" || editConflict !== null}
          oncompositionstart={() => {
            isComposing = true;
          }}
          oncompositionend={() => {
            isComposing = false;
          }}
          oninput={(e) => onChangeEditText(message.id, e.currentTarget.value)}
          onkeydown={handleEditKeydown}
          class="block w-full resize-y rounded-lg border border-border-strong bg-bg-field px-2.5 py-2 text-[15px] leading-[1.45] text-text-primary focus:border-accent focus:outline-none disabled:opacity-60"
        ></textarea>

        {#if editDraft.error && !editConflict}
          <p role="alert" data-testid="queue-edit-error" class="text-xs text-status-danger">
            {editDraft.error}
          </p>
        {/if}

        {#if editDraft.phase === "awaiting_sync"}
          <p role="status" class="flex items-center gap-1.5 text-xs text-text-secondary">
            <Icon name="loader-circle" size={12} class="motion-safe:animate-spin" />
            <span>Ожидаем подтверждение правки от узла…</span>
          </p>
        {/if}

        <div class="flex flex-wrap items-center justify-end gap-1.5">
          <button
            type="button"
            data-testid="queue-edit-cancel"
            disabled={editDraft.phase === "submitting"}
            onclick={() => onCancelEdit(message.id)}
            class="inline-flex items-center justify-center rounded-lg border border-border-default bg-bg-surface text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-45 cursor-pointer {touchBtnClass}"
          >
            {editConflict ? "Отбросить правку" : "Отмена"}
          </button>
          <button
            type="submit"
            data-testid="queue-edit-save"
            disabled={!canSaveEdit}
            class="inline-flex items-center justify-center gap-1 rounded-lg bg-primary-bg text-primary-fg font-medium transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {touchBtnClass}"
          >
            {#if editDraft.phase === "submitting"}
              <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
              Сохранение…
            {:else}
              Сохранить
            {/if}
          </button>
        </div>
      </form>
    {:else}
      <div class="flex flex-wrap items-center justify-start gap-x-3 gap-y-2">
        <div class="min-w-0 max-w-full space-y-1">
          {#if message.state !== "queued" && message.state !== "paused"}
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge tone={presentation.tone}>
                {#if message.state === "dispatching"}
                  <Icon name="loader-circle" size={11} class="motion-safe:animate-spin" />
                {:else}
                  <Icon name="triangle-alert" size={11} />
                {/if}
                {presentation.label}
              </Badge>
            </div>
          {/if}

          {#if suppressDuplicateText}
            <p
              data-testid="queue-uncertain-dedup-note"
              class="text-[13px] leading-[1.45] text-status-uncertain"
            >
              Запись очереди с неизвестным исходом (текст показан в ленте выше).
            </p>
          {:else if message.text}
            <p
              data-testid="queue-item-text"
              class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-[15px] leading-[1.45] text-text-primary"
            >
              {message.text}
            </p>
          {/if}

          {#if message.attachments && message.attachments.length > 0}
            <div data-testid="queue-item-attachments" class="flex flex-wrap gap-1.5 pt-0.5">
              {#each message.attachments as att (att.id)}
                <Badge tone="neutral" mono class="max-w-full whitespace-normal break-all">
                  <Icon name="paperclip" size={11} class="shrink-0" />
                  <span>{att.name}</span>
                </Badge>
              {/each}
            </div>
          {/if}

          {#if presentation.reason}
            <p
              data-testid="queue-item-reason"
              class="text-xs leading-snug {message.state === 'uncertain'
                ? 'text-status-uncertain'
                : message.state === 'dispatching'
                  ? 'text-text-secondary'
                  : 'text-status-warning'}"
            >
              {presentation.reason}{presentation.hint ? ` ${presentation.hint}` : ""}
            </p>
          {/if}

          {#if deleteState?.phase === "awaiting_sync"}
            <p role="status" class="flex items-center gap-1.5 text-xs text-text-secondary">
              <Icon name="loader-circle" size={12} class="motion-safe:animate-spin" />
              <span>Ожидаем подтверждение удаления…</span>
            </p>
          {/if}
        </div>

        <div class="flex shrink-0 flex-wrap items-center gap-1.5">
          {#if showPromoteAction}
            <Tooltip
              disabled={!promoteDisabledReason && !isBusy && !promoteBlocked}
              text={promoteBlocked
                ? "Сначала сверьте предыдущую попытку уточнения для этой версии"
                : promoteDisabledReason ?? "Выполняется операция…"}
              placement="top"
            >
              <button
                type="button"
                data-testid="queue-promote-btn"
                aria-label="Уточнить сейчас"
                disabled={isBusy || promoteBlocked}
                onpointerdown={() => captureGesture("promote")}
                onkeydown={(e) => handleActionKeydown(e, "promote")}
                onclick={handlePromoteClick}
                class="inline-flex items-center justify-center gap-1 rounded-lg border border-border-default bg-bg-surface text-text-primary transition-colors hover:border-border-strong hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {touchBtnClass}"
              >
                {#if promoteBusy}
                  <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
                {/if}
                Уточнить сейчас
              </button>
            </Tooltip>
          {/if}

          {#if message.state === "blocked" && message.text}
            <button
              type="button"
              data-testid="queue-copy-btn"
              aria-label={copyState === "copied"
                ? "Текст скопирован"
                : "Скопировать текст"}
              onclick={() => void copyText(message.text)}
              class="inline-flex items-center justify-center gap-1 rounded-lg border border-border-default bg-bg-surface text-text-primary transition-colors hover:border-border-strong hover:bg-bg-hover cursor-pointer {touchBtnClass}"
            >
              <Icon name={copyState === "copied" ? "check" : "copy"} size={13} />
              {copyState === "copied" ? "Скопировано" : "Скопировать"}
            </button>
          {/if}

          {#if message.state === "uncertain" && onReconcile}
            <button
              type="button"
              data-testid="queue-reconcile-btn"
              aria-label="Сверить состояние записи"
              onclick={onReconcile}
              class="inline-flex items-center justify-center gap-1 rounded-lg border border-status-uncertain/45 bg-status-uncertain-soft text-status-uncertain transition-colors hover:bg-status-uncertain/25 cursor-pointer {touchBtnClass}"
            >
              <Icon name="refresh-cw" size={13} />
              Сверить
            </button>
          {/if}

          {#if supportsGuarded && presentation.canEdit}
            <Tooltip
              disabled={canWrite && !isBusy && !editBlockedByRisk}
              text={editBlockedByRisk
                ? `Сначала сверьте очередь или откажитесь от проверки прошлой правки v${message.version}`
                : writeDisabledReason ?? "Выполняется операция…"}
              placement="top"
            >
              <button
                type="button"
                data-testid="queue-edit-btn"
                aria-label="Изменить сообщение в очереди"
                disabled={!canEditRow}
                onpointerdown={() => captureGesture("edit")}
                onkeydown={(e) => handleActionKeydown(e, "edit")}
                onclick={handleEditClick}
                class="inline-flex items-center justify-center rounded-lg border border-border-default bg-bg-surface text-text-primary transition-colors hover:border-border-strong hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {touchBtnClass}"
              >
                Изменить
              </button>
            </Tooltip>
          {/if}

          {#if supportsGuarded && presentation.canDelete}
            <Tooltip
              disabled={canWrite && !isBusy && !deleteBlockedByRisk}
              text={deleteBlockedByRisk
                ? `Сначала сверьте очередь или откажитесь от проверки прошлого удаления v${message.version}`
                : writeDisabledReason ?? "Выполняется операция…"}
              placement="top"
            >
              <button
                type="button"
                data-testid="queue-delete-btn"
                aria-label="Убрать сообщение из очереди"
                disabled={!canDeleteRow}
                onpointerdown={() => captureGesture("delete")}
                onkeydown={(e) => handleActionKeydown(e, "delete")}
                onclick={handleDeleteClick}
                class="inline-flex items-center justify-center rounded-lg border border-border-default bg-bg-surface text-text-primary transition-colors hover:border-border-strong hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {touchBtnClass}"
              >
                {#if deleteState?.phase === "submitting"}
                  <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
                {:else}
                  Убрать
                {/if}
              </button>
            </Tooltip>
          {/if}
        </div>
      </div>
    {/if}
  </div>
</div>
