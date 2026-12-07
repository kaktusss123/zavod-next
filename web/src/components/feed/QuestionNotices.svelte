<script lang="ts">
  import { onDestroy } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import { DIALOG_UNCERTAIN_STOP_HINT } from "../../lib/dialogAnswers.js";
  import { makeDialogKey } from "../../lib/dialogReconciliation.js";
  import { buildRecoveryCopyText } from "../../lib/dialogRecoveryText.js";
  import {
    extractDialogPrompt,
    isUserInputSecretBlocked,
  } from "../../lib/dialogs.js";
  import {
    isPermissionDialog,
    isPermissionSecretBlocked,
  } from "../../lib/permissionDialogs.js";
  import type { ClarificationTarget } from "../../lib/steerTarget.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import type {
    DialogOperation,
    DialogStore,
  } from "../../stores/dialogs.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import QuestionClarificationForm from "./QuestionClarificationForm.svelte";

  export interface QuestionNoticeItem {
    readonly dialog: Dialog;
    readonly operation: DialogOperation | null;
    readonly kind:
      | "failed_background"
      | "network_uncertain"
      | "owner_uncertain"
      | "closed_unaccepted";
  }

  export interface RecoveredDialogNoticeItem {
    readonly requestId: string;
    readonly dialog: Dialog | null;
    readonly operation: Extract<DialogOperation, { readonly kind: "recovered_uncertain" }>;
  }

  interface Props {
    nodeId: string;
    sessionId: string;
    notices: readonly QuestionNoticeItem[];
    recoveredNotices?: readonly RecoveredDialogNoticeItem[];
    dialogStore: DialogStore;
    composer: ComposerStore;
    canWrite: boolean;
    resyncing?: boolean;
    clarificationTarget?: ClarificationTarget;
    isPhone?: boolean;
    onReconcileSession?: () => void;
    noticesEl?: HTMLElement | null;
  }

  let {
    nodeId,
    sessionId,
    notices,
    recoveredNotices = [],
    dialogStore,
    composer,
    canWrite,
    resyncing = false,
    clarificationTarget = { kind: "send" },
    isPhone = false,
    onReconcileSession,
    noticesEl = $bindable<HTMLElement | null>(null),
  }: Props = $props();

  let copiedByKey = $state<Record<string, "copied" | "error">>({});
  let timers: Record<string, ReturnType<typeof setTimeout>> = {};

  const touchBtnClass = $derived(
    isPhone
      ? "min-h-[44px] px-3"
      : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:px-3",
  );
  const dismissBtnClass = $derived(
    isPhone
      ? "h-11 w-11 min-h-[44px] min-w-[44px]"
      : "[@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]",
  );

  onDestroy(() => {
    for (const timer of Object.values(timers)) {
      clearTimeout(timer);
    }
    timers = {};
  });

  async function copyText(requestId: string, text: string): Promise<void> {
    const key = makeDialogKey(nodeId, sessionId, requestId);
    if (timers[key]) {
      clearTimeout(timers[key]);
    }
    try {
      if (
        typeof navigator === "undefined" ||
        !navigator.clipboard ||
        typeof navigator.clipboard.writeText !== "function"
      ) {
        throw new Error("Clipboard API unavailable");
      }
      await navigator.clipboard.writeText(text);
      copiedByKey = { ...copiedByKey, [key]: "copied" };
    } catch {
      copiedByKey = { ...copiedByKey, [key]: "error" };
    }
    timers[key] = setTimeout(() => {
      const next = { ...copiedByKey };
      delete next[key];
      copiedByKey = next;
      delete timers[key];
    }, 2000);
  }
</script>

{#if notices.length > 0 || recoveredNotices.length > 0}
  <div class="zavod-column-track pt-1.5">
    <section
      bind:this={noticesEl}
      tabindex="-1"
      aria-label="Уведомления по вопросам"
      data-testid="question-notices"
      class="zavod-column-shell scroll-mt-1.5 space-y-1.5 rounded-xl focus:outline-none focus-visible:outline-2 focus-visible:outline-focus-ring focus-visible:outline-offset-1"
    >
      {#each recoveredNotices as item (makeDialogKey(nodeId, sessionId, item.requestId))}
        {@const itemSecret =
          item.dialog !== null &&
          (isUserInputSecretBlocked(item.dialog) ||
            isPermissionSecretBlocked(item.dialog))}
        {@const prompt = itemSecret
          ? "Запрос со скрытыми полями"
          : item.dialog
            ? extractDialogPrompt(item.dialog)
            : item.requestId}
        <div
          role="alert"
          data-testid="question-recovered-uncertain"
          data-dialog-id={item.requestId}
          data-command-id={item.operation.commandId}
          class="space-y-1.5 rounded-xl border border-status-uncertain/40 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
        >
          <div
            class="flex {isPhone
              ? 'flex-col items-stretch'
              : 'flex-wrap items-start justify-between'} gap-2"
          >
            <div class="flex min-w-0 flex-1 basis-52 items-start gap-2">
              <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
              <div class="min-w-0 space-y-0.5">
                <p class="font-medium break-words [overflow-wrap:anywhere]">
                  Ответ на «{prompt}» требует сверки после перезагрузки
                </p>
                <p class="text-[11px] text-text-primary break-words [overflow-wrap:anywhere]">
                  {item.operation.serverStateNote ?? item.operation.message}
                </p>
                <p class="text-[11px] opacity-90">
                  Автоматический повтор не выполняется. Отказ от проверки снимет защиту — повторный ответ может создать дубль.
                </p>
              </div>
            </div>

            <div class="flex {isPhone ? 'w-full' : 'shrink-0'} flex-wrap items-center gap-1.5">
              {#if onReconcileSession}
                <Button
                  variant="warning"
                  size="xs"
                  data-testid="question-recovered-reconcile-btn"
                  class={touchBtnClass}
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
                data-testid="question-recovered-dismiss-btn"
                class={touchBtnClass}
                onclick={() =>
                  dialogStore.dismissRecoveredOperation(
                    nodeId,
                    sessionId,
                    item.requestId,
                  )}
              >
                Отказаться от проверки
              </Button>
            </div>
          </div>
        </div>
      {/each}

      {#each notices as item (makeDialogKey(nodeId, sessionId, item.dialog.requestId))}
        {@const reqId = item.dialog.requestId}
        {@const itemKey = makeDialogKey(nodeId, sessionId, reqId)}
        {@const op = item.operation}
        {@const isPermission = isPermissionDialog(item.dialog)}
        {@const isSecret =
          isUserInputSecretBlocked(item.dialog) ||
          isPermissionSecretBlocked(item.dialog) ||
          (op !== null &&
            (("isSecret" in op && op.isSecret) ||
              ("attempt" in op && op.attempt.isSecret)))}
        {@const prompt = isSecret
          ? "Запрос со скрытыми полями"
          : extractDialogPrompt(item.dialog)}
        {@const copyStatus = copiedByKey[itemKey]}

        {#if item.kind === "failed_background" && op?.kind === "failed"}
          <div
            role="alert"
            data-testid="question-failed-notice"
            data-dialog-id={reqId}
            class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-1.5 text-xs text-status-danger"
          >
            <div class="flex min-w-0 flex-1 items-start gap-2">
              <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
              <span class="min-w-0 break-words [overflow-wrap:anywhere]">
                {isPermission
                  ? `Не удалось отправить решение по «${prompt}». ${op.message}`
                  : `Не удалось отправить ответ на «${prompt}». ${op.message}`}
              </span>
            </div>
            <Button
              variant="danger"
              size="xs"
              data-testid="question-return-edit-btn"
              class="shrink-0 {touchBtnClass}"
              onclick={() =>
                isPermission
                  ? dialogStore.openPermission(nodeId, sessionId, reqId)
                  : dialogStore.selectQuestion(nodeId, sessionId, reqId)}
            >
              {isPermission ? "Открыть запрос" : "Вернуться к правке"}
            </Button>
          </div>
        {:else if item.kind === "network_uncertain" && op?.kind === "network_uncertain"}
          {@const copyableNetworkText = buildRecoveryCopyText(
            op.attempt.summaryText,
            dialogStore.getEdit(nodeId, sessionId, reqId),
            { dialog: item.dialog, isSecret },
          )}
          <div
            role="alert"
            data-testid="question-network-uncertain"
            data-dialog-id={reqId}
            class="space-y-1.5 rounded-xl border border-status-uncertain/40 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
          >
            <div
              class="flex {isPhone
                ? 'flex-col items-stretch'
                : 'flex-wrap items-start justify-between'} gap-2"
            >
              <div class="flex min-w-0 flex-1 basis-52 items-start gap-2">
                <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
                <div class="min-w-0 space-y-0.5">
                  <p class="font-medium break-words [overflow-wrap:anywhere]">
                    Ответ на «{prompt}» не подтверждён
                  </p>
                  <p class="text-[11px] text-text-primary break-words [overflow-wrap:anywhere]">
                    {op.serverStateNote ?? op.message}
                  </p>
                  <p class="text-[11px] opacity-90">
                    Повторная отправка с тем же ключом не создаст дубль, но если прошлый запрос не дошёл до узла, ответ будет передан впервые.
                  </p>
                </div>
              </div>

              <div class="flex {isPhone ? 'w-full' : 'shrink-0'} flex-wrap items-center gap-1.5">
                <Button
                  variant="warning"
                  size="xs"
                  data-testid="question-retry-same-key-btn"
                  class={touchBtnClass}
                  disabled={!canWrite}
                  onclick={() =>
                    void dialogStore.retryDialogAnswer(nodeId, sessionId, reqId)}
                >
                  <Icon name="rotate-ccw" size={12} />
                  Повторить ответ тем же ключом
                </Button>
                {#if !isSecret && copyableNetworkText}
                  <Button
                    variant="ghost"
                    size="xs"
                    data-testid="question-copy-unaccepted-btn"
                    class={touchBtnClass}
                    onclick={() =>
                      void copyText(reqId, copyableNetworkText)}
                  >
                    <Icon name={copyStatus === "copied" ? "check" : "copy"} size={12} />
                    {copyStatus === "copied"
                      ? "Скопировано"
                      : copyStatus === "error"
                        ? "Ошибка копирования"
                        : "Скопировать"}
                  </Button>
                {/if}
              </div>
            </div>
          </div>
        {:else if item.kind === "owner_uncertain"}
          {@const clar = dialogStore.getClarification(nodeId, sessionId, reqId)}
          {@const preservedText =
            op?.kind === "owner_uncertain" ? op.preservedText : null}
          <div
            role="alert"
            data-testid="question-owner-uncertain"
            data-dialog-id={reqId}
            class="space-y-1.5 rounded-xl border border-status-uncertain/45 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
          >
            <div class="flex items-start justify-between gap-2">
              <div class="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
                <div class="min-w-0 flex-1 space-y-0.5">
                  <p class="font-medium break-words [overflow-wrap:anywhere]">
                    Неизвестно, получил ли исполнитель ответ на «{prompt}»
                  </p>
                  <p class="text-[11px] text-text-primary">
                    Автоматический повтор не выполняется. {DIALOG_UNCERTAIN_STOP_HINT}
                  </p>
                </div>
              </div>
              <button
                type="button"
                data-testid="question-dismiss-uncertain-btn"
                aria-label="Скрыть предупреждение о неподтверждённом вопросе"
                onclick={() => dialogStore.dismissNotice(nodeId, sessionId, reqId)}
                class="inline-flex shrink-0 items-center justify-center rounded p-1 text-text-secondary hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {dismissBtnClass}"
              >
                <Icon name="x" size={13} />
              </button>
            </div>

            <div class="flex flex-wrap items-center gap-1.5 pl-5">
              {#if !isSecret}
                <Button
                  variant="secondary"
                  size="xs"
                  data-testid="question-clarification-toggle-btn"
                  class={touchBtnClass}
                  onclick={() =>
                    dialogStore.setClarificationOpen(
                      nodeId,
                      sessionId,
                      reqId,
                      !clar.open,
                    )}
                >
                  {clar.open ? "Скрыть уточнение" : "Подготовить уточнение"}
                </Button>
                {#if preservedText}
                  <Button
                    variant="ghost"
                    size="xs"
                    data-testid="question-copy-unaccepted-btn"
                    class={touchBtnClass}
                    onclick={() => void copyText(reqId, preservedText)}
                  >
                    <Icon name={copyStatus === "copied" ? "check" : "copy"} size={12} />
                    {copyStatus === "copied"
                      ? "Скопировано"
                      : copyStatus === "error"
                        ? "Ошибка копирования"
                        : "Скопировать ответ"}
                  </Button>
                {/if}
              {/if}
            </div>

            {#if !isSecret && clar.open}
              <QuestionClarificationForm
                {nodeId}
                {sessionId}
                requestId={reqId}
                text={clar.text}
                lastResult={clar.lastResult}
                resendLocked={clar.resendLocked}
                {dialogStore}
                {composer}
                {canWrite}
                {clarificationTarget}
                {touchBtnClass}
              />
            {/if}
          </div>
        {:else if item.kind === "closed_unaccepted" && op?.kind === "closed"}
          <div
            role="status"
            data-testid="question-closed-notice"
            data-dialog-id={reqId}
            class="space-y-1.5 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
          >
            <div class="flex items-start justify-between gap-2">
              <div class="min-w-0 flex-1 space-y-0.5">
                <p class="font-medium text-text-primary break-words [overflow-wrap:anywhere]">
                  {op.reason}
                </p>
                <p class="text-[11px] text-text-secondary break-words [overflow-wrap:anywhere]">
                  {isPermission ? `Разрешение · ${prompt}` : `Вопрос: ${prompt}`}
                </p>
              </div>
              <button
                type="button"
                data-testid="question-dismiss-notice-btn"
                aria-label="Скрыть уведомление о вопросе"
                onclick={() => dialogStore.dismissNotice(nodeId, sessionId, reqId)}
                class="inline-flex shrink-0 items-center justify-center rounded p-1 text-text-secondary hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {dismissBtnClass}"
              >
                <Icon name="x" size={13} />
              </button>
            </div>

            {#if !isSecret && op.preservedText}
              <div class="flex flex-wrap items-start justify-between gap-2 rounded-lg border border-border-subtle bg-bg-code px-2.5 py-1.5">
                <pre
                  data-testid="question-unaccepted-text"
                  class="min-w-0 flex-1 whitespace-pre-wrap break-words font-sans text-xs text-text-primary"
                >{op.preservedText}</pre>
                <Button
                  variant="ghost"
                  size="xs"
                  data-testid="question-copy-unaccepted-btn"
                  class="shrink-0 {touchBtnClass}"
                  onclick={() => void copyText(reqId, op.preservedText ?? "")}
                >
                  <Icon name={copyStatus === "copied" ? "check" : "copy"} size={12} />
                  {copyStatus === "copied"
                    ? "Скопировано"
                    : copyStatus === "error"
                      ? "Ошибка копирования"
                      : "Скопировать"}
                </Button>
              </div>
            {/if}
          </div>
        {/if}
      {/each}
    </section>
  </div>
{/if}
