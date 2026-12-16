<script lang="ts">
  import {
    getFailedEditRetryUnavailableReason,
    PARAM_EDIT_FIELDS,
    type ParamEditField,
    type ParamEditIssue,
    type SessionParamEntry,
  } from "../../lib/composerSessionParams.svelte.js";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import type { ComposerParamsView } from "./composerViewModel.js";

  interface Props {
    paramEntry: SessionParamEntry;
    activeParams: Pick<
      ComposerParamsView,
      "activeCapability" | "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode"
    >;
    canWriteSession: boolean;
    isPhone?: boolean;
    onRetryParamEdit: (field: ParamEditField) => void;
    onDismissParamEdit: (field: ParamEditField) => void;
  }

  let {
    paramEntry,
    activeParams,
    canWriteSession,
    isPhone = false,
    onRetryParamEdit,
    onDismissParamEdit,
  }: Props = $props();

  const PARAM_FIELD_LABELS: Readonly<Record<ParamEditField, string>> = {
    permissionMode: "Режим доступа",
    modelId: "Модель",
    thinkingLevel: "Глубина рассуждения",
    serviceTier: "Скорость",
  };

  const failedParamEdits = $derived<readonly ParamEditIssue[]>(
    PARAM_EDIT_FIELDS
      .map((field) => paramEntry[field].issue)
      .filter((issue): issue is ParamEditIssue => issue !== null),
  );

  const alertLayoutClass = $derived(
    isPhone
      ? "flex flex-col items-stretch gap-2"
      : "flex flex-wrap items-start justify-between gap-2",
  );
</script>

<!--
  Invariant: render direct children with no wrapper element so the parent scroll
  container stays empty when no parameter edit errors exist.
-->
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
      <div class="text-[0.6875rem] text-text-secondary">
        В настройках: {currentParamValue} · Выбрано: {issue.attemptedValue} ({issue.uncertain
          ? "исход неизвестен"
          : "отклонено"})
      </div>
      {#if retryDisabledReason}
        <div
          data-testid="session-param-retry-reason"
          class="text-[0.6875rem] text-text-secondary"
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
