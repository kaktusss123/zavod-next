<script lang="ts">
  import {
    getFailedEditRetryUnavailableReason,
    PARAM_EDIT_FIELDS,
    type ParamEditField,
    type ParamEditIssue,
    type SessionParamEntry,
  } from "../../lib/composerSessionParams.svelte.js";
  import type { PendingSubmission, SessionDraft } from "../../stores/composer.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import type { ComposerParamsView } from "./composerViewModel.js";

  interface Props {
    sessionDraft: SessionDraft;
    pending: PendingSubmission | null;
    draftDiffersFromPending: boolean;
    canWriteSession: boolean;
    sessionWriteDisabledReason: string | null;
    paramEntry: SessionParamEntry;
    activeParams: Pick<
      ComposerParamsView,
      "activeCapability" | "modelId" | "thinkingLevel" | "permissionMode"
    >;
    stopError?: string | null;
    onDismissStopError?: () => void;
    onRetryInput: () => void;
    onDiscardPending: () => void;
    onRetryParamEdit: (field: ParamEditField) => void;
    onDismissParamEdit: (field: ParamEditField) => void;
  }

  let {
    sessionDraft,
    pending,
    draftDiffersFromPending,
    canWriteSession,
    sessionWriteDisabledReason,
    paramEntry,
    activeParams,
    stopError = null,
    onDismissStopError,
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

  const failedParamEdits = $derived<readonly ParamEditIssue[]>(
    PARAM_EDIT_FIELDS
      .map((field) => paramEntry[field].issue)
      .filter((issue): issue is ParamEditIssue => issue !== null),
  );

  function summarizePendingText(text: string): string {
    const collapsed = text.replace(/\s+/g, " ").trim();
    if (collapsed.length <= 72) return collapsed;
    return `${collapsed.slice(0, 69)}...`;
  }
</script>

{#if stopError}
  <div
    role="alert"
    data-testid="session-stop-error"
    class="flex items-start justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
  >
    <div class="flex min-w-0 flex-1 items-start gap-2">
      <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
      <span>{stopError}</span>
    </div>
    {#if onDismissStopError}
      <button
        type="button"
        aria-label="Скрыть ошибку остановки"
        onclick={onDismissStopError}
        class="shrink-0 rounded p-0.5 hover:bg-bg-hover cursor-pointer"
      >
        <Icon name="x" size={12} />
      </button>
    {/if}
  </div>
{/if}

{#if sessionDraft.error || (pending && sessionDraft.outcomeUncertain)}
  <div
    role="alert"
    class="flex flex-wrap items-start justify-between gap-2 rounded-md border px-3 py-2 text-xs {sessionDraft.outcomeUncertain
      ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
      : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
  >
    <div class="min-w-0 flex-1 space-y-1">
      <div class="flex items-center gap-2">
        <Icon name="triangle-alert" size={14} />
        <span>
          {sessionDraft.error ?? "Pending submission requires confirmation"}
          {#if pending}
            <code class="ml-1 text-[10px] opacity-85">
              cmd={pending.commandId}
            </code>
          {/if}
        </span>
      </div>

      {#if pending}
        <div class="pl-5 text-[11px] opacity-90">
          <span class="font-mono uppercase">{pending.mode}</span>
          {#if pending.text.trim()}
            <span class="mx-1">·</span>
            <span>"{summarizePendingText(pending.text)}"</span>
          {/if}
          {#if pending.attachments.length > 0}
            <span class="mx-1">·</span>
            <span>
              {pending.attachments.length}
              {pending.attachments.length === 1 ? "attachment" : "attachments"}
            </span>
          {/if}
        </div>
      {/if}

      {#if sessionDraft.outcomeUncertain && pending}
        <p class="pl-5 text-[11px] opacity-90">
          {#if draftDiffersFromPending}
            Retry or dismiss the previous submission before sending your draft. Retrying sends the original message and keeps your edits.
          {:else}
            Retry with the same command ID to avoid duplicates, or dismiss to abandon the retry.
          {/if}
        </p>
      {/if}
    </div>

    <div class="flex shrink-0 items-center gap-1.5">
      {#if pending}
        <Tooltip
          disabled={canWriteSession && !sessionDraft.submitting}
          text={sessionWriteDisabledReason ?? "Submission in progress"}
          placement="top"
        >
          <Button
            variant="warning"
            size="xs"
            disabled={!canWriteSession || sessionDraft.submitting}
            onclick={onRetryInput}
          >
            <Icon name="rotate-ccw" size={12} />
            Retry (same ID)
          </Button>
        </Tooltip>
      {/if}
      <Button
        variant="ghost"
        size="xs"
        disabled={sessionDraft.submitting}
        onclick={onDiscardPending}
      >
        Dismiss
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
    class="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs {issue.uncertain
      ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
      : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
  >
    <div class="min-w-0 flex-1 basis-48 space-y-0.5 break-words [overflow-wrap:anywhere]">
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

<style>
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
