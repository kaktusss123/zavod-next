<script lang="ts">
  import { onDestroy } from "svelte";
  import type { QueuedMessage } from "../../gen/client.js";
  import { ClipboardCopyController } from "../../lib/clipboardCopy.svelte.js";
  import { isTouchPhoneInput } from "../../lib/composerActions.js";
  import {
    describeEditConflict,
    describeQueueItemState,
  } from "../../lib/queuePresentation.js";
  import type {
    QueueDeleteEntry,
    QueueEditEntry,
  } from "../../stores/queue.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    addressKey: string;
    activeRootTurnId: string | null;
    message: QueuedMessage;
    suppressDuplicateText?: boolean;
    editDraft?: QueueEditEntry;
    deleteState?: QueueDeleteEntry;
    promoteBusy?: boolean;
    promoteBlocked?: boolean;
    canWrite: boolean;
    writeDisabledReason: string | null;
    canPromote: boolean;
    promoteDisabledReason?: string | null;
    isPhone?: boolean;
    onStartEdit: (msg: QueuedMessage) => void;
    onChangeEditText: (msgId: string, text: string) => void;
    onSaveEdit: (msg: QueuedMessage) => void;
    onCancelEdit: (msgId: string) => void;
    onRebaseEdit: (msg: QueuedMessage) => void;
    onDelete: (msg: QueuedMessage) => void;
    onPromote: (msg: QueuedMessage, expectedTurnId: string) => void;
    onReconcile?: () => void;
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
    promoteBusy = false,
    promoteBlocked = false,
    canWrite,
    writeDisabledReason,
    canPromote,
    promoteDisabledReason = null,
    isPhone = false,
    onStartEdit,
    onChangeEditText,
    onSaveEdit,
    onCancelEdit,
    onRebaseEdit,
    onDelete,
    onPromote,
    onReconcile,
  }: Props = $props();

  let isComposing = $state(false);
  const clipboard = new ClipboardCopyController();
  let capturedGesture: GestureSnapshot | null = null;

  const editCopyKey = $derived(`${addressKey}:${message.id}:edit`);
  const rowCopyKey = $derived(`${addressKey}:${message.id}:row`);
  const editCopyState = $derived(clipboard.getStatus(editCopyKey));
  const rowCopyState = $derived(clipboard.getStatus(rowCopyKey));

  const presentation = $derived(describeQueueItemState(message));
  const editConflict = $derived(
    editDraft ? describeEditConflict(editDraft, message) : null,
  );
  const isBusy = $derived(
    editDraft?.phase === "submitting" ||
      editDraft?.phase === "awaiting_sync" ||
      deleteState?.phase === "submitting" ||
      deleteState?.phase === "awaiting_sync" ||
      promoteBusy,
  );
  const allowsEmptySave = $derived(
    message.state === "oversized" &&
      ((message.attachments?.length ?? 0) > 0 || (message.secretFiles?.length ?? 0) > 0),
  );
  const canSaveEdit = $derived(
    Boolean(
      editDraft &&
        editDraft.phase === "editing" &&
        editConflict === null &&
        canWrite &&
        (editDraft.text.trim().length > 0 || allowsEmptySave),
    ),
  );
  const canEditRow = $derived(
    canWrite && presentation.canEdit && !isBusy && editDraft?.phase !== "uncertain",
  );
  const canDeleteRow = $derived(
    canWrite && presentation.canDelete && !isBusy && deleteState?.phase !== "uncertain",
  );
  const showPromoteAction = $derived(
    presentation.canPromote && canPromote && Boolean(activeRootTurnId),
  );
  const touchBtnClass = $derived(
    isPhone
      ? "min-h-[44px] min-w-[44px] px-3 py-2 text-[0.8125rem]"
      : "min-h-[1.875rem] px-2.5 py-1 text-[0.8125rem]",
  );
  const isSubagentWake = $derived(message.origin === "subagent_wake");
  const bubbleBorderClass = $derived.by(() => {
    if (message.state === "uncertain") {
      return "border border-status-uncertain/50 bg-[#293f37]";
    }
    if (message.state === "blocked" || message.state === "oversized") {
      return "border border-status-warning/50 bg-[#293f37]";
    }
    if (isSubagentWake) {
      return "border border-dashed border-[rgba(240,236,224,0.22)] bg-[#191a19]";
    }
    if (presentation.dashed) {
      return "border border-dashed border-[rgba(240,236,224,0.46)] bg-[#293f37]";
    }
    return "border border-[#40594e] bg-[#293f37]";
  });
  const alwaysShowActions = $derived(
    isPhone ||
      isBusy ||
      rowCopyState !== "idle" ||
      message.state === "blocked" ||
      message.state === "uncertain" ||
      message.state === "oversized",
  );
  const showPausedNote = $derived(
    message.state === "paused" && !presentation.reason,
  );

  onDestroy(() => {
    clipboard.destroy();
  });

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

  function copyText(text: string, key: string): Promise<boolean> {
    return clipboard.copy(text, key);
  }
</script>

<div
  data-testid="feed-queue-row"
  data-queue-id={message.id}
  data-queue-version={message.version}
  data-queue-state={message.state}
  data-queue-position={message.position}
  data-queue-origin={message.origin}
  class="zavod-queue-row ml-auto flex w-full max-w-[78%] min-w-0 flex-col items-end gap-1 py-1.5"
>
  {#if editDraft}
    <div class="w-full max-w-full min-w-0 rounded-[1.375rem] px-3.5 py-2.5 transition-colors {bubbleBorderClass}">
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
            <p class="font-medium">{editConflict.message}</p>
            <div
              data-testid="queue-edit-actual"
              class="rounded border border-border-default bg-bg-panel/80 px-2 py-1.5 text-text-primary"
            >
              <div class="mb-0.5 text-[0.6875rem] text-text-secondary">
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
                onclick={() => void copyText(editDraft.text, editCopyKey)}
                class="inline-flex items-center gap-1 rounded-lg border border-border-default bg-bg-surface text-text-primary hover:bg-bg-hover cursor-pointer {touchBtnClass}"
              >
                <Icon name={editCopyState === "copied" ? "check" : "copy"} size={13} />
                {editCopyState === "copied"
                  ? "Скопировано"
                  : editCopyState === "error"
                    ? "Ошибка копирования"
                    : "Скопировать мой текст"}
              </button>
              {#if editConflict.canRebase && canWrite}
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
          class="block w-full resize-y rounded-lg border border-border-strong bg-bg-field px-2.5 py-2 text-[0.9375rem] leading-[1.45] text-text-primary focus:border-accent focus:outline-none disabled:opacity-60"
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
    </div>
  {:else}
    <div
      data-queue-bubble="true"
      class="w-fit max-w-full min-w-0 rounded-[1.375rem] pt-[0.625rem] pr-[0.875rem] pb-[0.625rem] pl-[0.8125rem] text-[#f0f5ef] transition-colors {bubbleBorderClass}"
    >
      {#if isSubagentWake || (message.state !== "queued" && message.state !== "paused")}
        <div class="mb-1 flex flex-wrap items-center gap-1.5">
          {#if isSubagentWake}
            <Badge tone="neutral">
              <span data-testid="queue-subagent-wake-badge">Ответ субагента</span>
            </Badge>
          {/if}
          {#if message.state !== "queued" && message.state !== "paused"}
            <Badge tone={presentation.tone}>
              {#if message.state === "dispatching"}
                <Icon name="loader-circle" size={11} class="motion-safe:animate-spin" />
              {:else}
                <Icon name="triangle-alert" size={11} />
              {/if}
              {presentation.label}
            </Badge>
          {/if}
        </div>
      {/if}

      {#if suppressDuplicateText}
        <p
          data-testid="queue-uncertain-dedup-note"
          class="text-[0.8125rem] leading-[1.45] text-status-uncertain"
        >
          Запись очереди с неизвестным исходом (текст показан в ленте выше).
        </p>
      {:else if message.text}
        <p
          data-testid="queue-item-text"
          class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-[0.9375rem] leading-[1.55] font-normal text-[#f0f5ef]"
        >
          {message.text}
        </p>
      {/if}

      {#if message.attachments && message.attachments.length > 0}
        <div
          data-testid="queue-item-attachments"
          class="{message.text || suppressDuplicateText ? 'mt-2' : ''} flex flex-wrap gap-1.5"
        >
          {#each message.attachments as att (att.id)}
            <Badge tone="neutral" mono class="max-w-full whitespace-normal break-all">
              <Icon name="paperclip" size={11} class="shrink-0" />
              <span>{att.name}</span>
            </Badge>
          {/each}
        </div>
      {/if}

      {#if message.secretFiles && message.secretFiles.length > 0}
        <div
          data-testid="queue-item-secret-files"
          class="{message.text || suppressDuplicateText || (message.attachments?.length ?? 0) > 0
            ? 'mt-2'
            : ''} flex flex-wrap gap-1.5"
        >
          {#each message.secretFiles as secret (secret.id)}
            <Badge tone="neutral" mono class="max-w-full whitespace-normal break-all">
              <Icon name="lock-keyhole" size={11} class="shrink-0" />
              <span data-testid="queue-item-secret-chip" data-secret-id={secret.id}>{secret.name}</span>
            </Badge>
          {/each}
        </div>
      {/if}
    </div>

    {#if presentation.reason}
      <p
        data-testid="queue-item-reason"
        class="max-w-full px-1 text-right text-[0.8125rem] leading-[1.45] break-words [overflow-wrap:anywhere] {message.state ===
        'uncertain'
          ? 'text-status-uncertain'
          : message.state === 'dispatching'
            ? 'text-[var(--zavod-text-muted)]'
            : 'text-status-warning'}"
      >
        {presentation.reason}{presentation.hint ? ` ${presentation.hint}` : ""}
      </p>
    {:else if showPausedNote}
      <p
        data-testid="queue-item-status-note"
        class="max-w-full px-1 text-right text-[0.8125rem] leading-[1.45] text-[var(--zavod-text-muted)]"
      >
        На паузе
      </p>
    {/if}

    {#if deleteState?.phase === "awaiting_sync"}
      <p
        role="status"
        class="flex items-center justify-end gap-1.5 px-1 text-right text-[0.8125rem] leading-[1.45] text-[var(--zavod-text-muted)]"
      >
        <Icon name="loader-circle" size={12} class="motion-safe:animate-spin" />
        <span>Ожидаем подтверждение удаления…</span>
      </p>
    {/if}

    {#if showPromoteAction || (message.state === "blocked" && message.text) || (message.state === "uncertain" && onReconcile) || presentation.canEdit || presentation.canDelete}
      <div
        data-testid="queue-item-actions"
        data-always-visible={alwaysShowActions ? "true" : undefined}
        class="zavod-queue-actions flex w-full flex-wrap items-center justify-end gap-1 px-1"
      >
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
              class="zavod-queue-action-btn {isPhone ? 'is-compact min-h-[44px] min-w-[44px]' : ''}"
            >
              {#if promoteBusy}
                <Icon name="loader-circle" size={12} class="motion-safe:animate-spin" />
              {/if}
              Уточнить сейчас
            </button>
          </Tooltip>
        {/if}

        {#if message.state === "blocked" && message.text}
          <button
            type="button"
            data-testid="queue-copy-btn"
            aria-label={rowCopyState === "copied"
              ? "Текст скопирован"
              : rowCopyState === "error"
                ? "Ошибка копирования"
                : "Скопировать текст"}
            onclick={() => void copyText(message.text, rowCopyKey)}
            class="zavod-queue-action-btn {isPhone ? 'is-compact min-h-[44px] min-w-[44px]' : ''}"
          >
            <Icon name={rowCopyState === "copied" ? "check" : "copy"} size={12} />
            {rowCopyState === "copied"
              ? "Скопировано"
              : rowCopyState === "error"
                ? "Ошибка копирования"
                : "Скопировать"}
          </button>
        {/if}

        {#if message.state === "uncertain" && onReconcile}
          <button
            type="button"
            data-testid="queue-reconcile-btn"
            aria-label="Сверить состояние записи"
            onclick={onReconcile}
            class="zavod-queue-action-btn zavod-queue-action-btn--uncertain {isPhone ? 'is-compact min-h-[44px] min-w-[44px]' : ''}"
          >
            <Icon name="refresh-cw" size={12} />
            Сверить
          </button>
        {/if}

        {#if presentation.canEdit}
          <Tooltip
            disabled={canWrite && !isBusy}
            text={writeDisabledReason ?? "Выполняется операция…"}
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
              class="zavod-queue-action-btn {isPhone ? 'is-compact min-h-[44px] min-w-[44px]' : ''}"
            >
              Изменить
            </button>
          </Tooltip>
        {/if}

        {#if presentation.canDelete}
          <Tooltip
            disabled={canWrite && !isBusy && deleteState?.phase !== "uncertain"}
            text={deleteState?.phase === "uncertain"
              ? `Сначала сверьте очередь или скройте прошлое удаление v${message.version}`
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
              class="zavod-queue-action-btn zavod-queue-action-btn--danger {isPhone ? 'is-compact min-h-[44px] min-w-[44px]' : ''}"
            >
              {#if deleteState?.phase === "submitting"}
                <Icon name="loader-circle" size={12} class="motion-safe:animate-spin" />
              {:else}
                Убрать
              {/if}
            </button>
          </Tooltip>
        {/if}
      </div>
    {/if}
  {/if}
</div>

<style>
  .zavod-queue-actions {
    opacity: 0;
    pointer-events: none;
    transition: opacity 120ms ease;
  }

  .zavod-queue-row:hover .zavod-queue-actions,
  .zavod-queue-row:focus-within .zavod-queue-actions,
  .zavod-queue-actions[data-always-visible="true"] {
    opacity: 1;
    pointer-events: auto;
  }

  .zavod-queue-action-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.25rem;
    background: none;
    border: 1px solid transparent;
    color: var(--zavod-text-muted);
    padding: 0 0.3125rem;
    border-radius: 0.3125rem;
    font: 0.6875rem/1.4 system-ui;
    min-height: 1.375rem;
    cursor: pointer;
    transition: color 120ms ease, border-color 120ms ease;
  }

  .zavod-queue-action-btn:hover:not(:disabled) {
    color: var(--zavod-text, var(--zavod-text-primary, #ecebe6));
    border-color: var(--zavod-border, var(--zavod-border-default, rgba(240, 236, 224, 0.13)));
  }

  .zavod-queue-action-btn--danger:hover:not(:disabled) {
    color: var(--lamp-fault, #ef6b60);
  }

  .zavod-queue-action-btn--uncertain {
    color: var(--zavod-status-uncertain, #d6b996);
  }

  .zavod-queue-action-btn:disabled {
    cursor: not-allowed;
    opacity: 0.45;
  }

  .zavod-queue-action-btn.is-compact {
    min-height: 44px;
    min-width: 44px;
  }

  @media (hover: none), (pointer: coarse), (max-width: 960px) {
    .zavod-queue-actions {
      opacity: 1;
      pointer-events: auto;
    }

    .zavod-queue-action-btn {
      min-height: 44px;
      min-width: 44px;
    }
  }
</style>
