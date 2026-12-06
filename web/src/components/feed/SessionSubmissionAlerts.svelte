<script lang="ts">
  import type { PendingSubmission, SessionDraft } from "../../stores/composer.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  export type ParamEditField = "modelId" | "thinkingLevel" | "permissionMode";

  export interface ParamEditIssue {
    readonly field: ParamEditField;
    readonly attemptedValue: string;
    readonly uncertain: boolean;
    readonly message: string;
  }

  interface Props {
    sessionDraft: SessionDraft;
    pending: PendingSubmission | null;
    draftDiffersFromPending: boolean;
    canWriteSession: boolean;
    sessionWriteDisabledReason: string | null;
    failedParamEdit: ParamEditIssue | null;
    activePermissionValue: string | null;
    activeThinkingLevel: string | null;
    activeModelId: string | null;
    paramSaving: boolean;
    stopError?: string | null;
    onDismissStopError?: () => void;
    onRetryInput: () => void;
    onDiscardPending: () => void;
    onRetryParamEdit: () => void;
    onDismissParamEdit: () => void;
  }

  let {
    sessionDraft,
    pending,
    draftDiffersFromPending,
    canWriteSession,
    sessionWriteDisabledReason,
    failedParamEdit,
    activePermissionValue,
    activeThinkingLevel,
    activeModelId,
    paramSaving,
    stopError = null,
    onDismissStopError,
    onRetryInput,
    onDiscardPending,
    onRetryParamEdit,
    onDismissParamEdit,
  }: Props = $props();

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

{#if failedParamEdit}
  {@const currentParamValue =
    failedParamEdit.field === "permissionMode"
      ? (activePermissionValue ?? "не задано")
      : failedParamEdit.field === "thinkingLevel"
        ? (activeThinkingLevel ?? "не задано")
        : (activeModelId ?? "не задано")}
  <div
    role="alert"
    data-testid="session-param-error"
    data-uncertain={failedParamEdit.uncertain ? "true" : "false"}
    class="flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs {failedParamEdit.uncertain
      ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
      : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
  >
    <div class="min-w-0 flex-1 space-y-0.5">
      <div>{failedParamEdit.message}</div>
      <div class="text-[11px] text-text-secondary">
        В настройках: {currentParamValue} · Выбрано: {failedParamEdit.attemptedValue} ({failedParamEdit.uncertain
          ? "исход неизвестен"
          : "отклонено"})
      </div>
    </div>
    <div class="flex shrink-0 items-center gap-1.5">
      <Button
        variant="secondary"
        size="xs"
        disabled={!canWriteSession || paramSaving}
        onclick={onRetryParamEdit}
      >
        Повторить
      </Button>
      <Button
        variant="ghost"
        size="xs"
        onclick={onDismissParamEdit}
      >
        Скрыть
      </Button>
    </div>
  </div>
{/if}
