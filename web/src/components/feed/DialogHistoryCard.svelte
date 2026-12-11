<script lang="ts">
  import {
    formatDialogDeliveryStatus,
    SECRET_ANSWER_REDACTED_LABEL,
    type DialogDeliveryStatusView,
    type DialogDeliveryTone,
    type QuestionAnswerLine,
  } from "../../lib/dialogAnswers.js";
  import {
    formatDialogSeriesSummary,
    type XRayDialogEntry,
    type XRayDialogSeries,
  } from "../../lib/dialogHistory.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    series: XRayDialogSeries;
  }

  let { series }: Props = $props();

  const isSeries = $derived(series.entries.length > 1);
  const seriesSummary = $derived(formatDialogSeriesSummary(series.entries));

  function mapBadgeTone(
    tone: DialogDeliveryTone,
  ): "neutral" | "running" | "waiting" | "uncertain" | "danger" {
    if (tone === "warning") return "waiting";
    return tone;
  }

  function getVisibleAnswerLines(
    entry: XRayDialogEntry,
  ): readonly QuestionAnswerLine[] {
    return entry.lines.filter((line) => line.isSecret || line.value !== null);
  }

  function isGenericMultiPrompt(prompt: string): boolean {
    return /^(?:Вопросы агента \(\d+\)|Please answer \d+ questions?|The agent has \d+ questions?\.?)$/i.test(
      prompt.trim(),
    );
  }
</script>

{#snippet statusBadge(entry: XRayDialogEntry, status: DialogDeliveryStatusView)}
  <Badge tone={mapBadgeTone(status.tone)} class="shrink-0">
    {#if entry.state === "answering"}
      <Icon name="loader-circle" size={10} class="motion-safe:animate-spin" />
    {:else if status.isProblem}
      <Icon name="triangle-alert" size={10} />
    {/if}
    {status.label}
  </Badge>
{/snippet}

<div
  data-segment-id={series.id}
  data-segment-kind="dialog_series"
  data-testid="dialog-history-card"
  class="overflow-hidden rounded-[0.5rem] border border-[rgba(240,236,224,0.09)] bg-[#141413] text-xs"
>
  {#if isSeries}
    <div
      data-testid="dialog-series-summary"
      class="flex flex-wrap items-center justify-between gap-2 border-b border-[rgba(240,236,224,0.06)] px-3.5 py-2 font-mono text-[0.6875rem] tabular-nums text-text-muted"
    >
      <span class="inline-flex items-center gap-1.5">
        <Icon name="list-checks" size={13} class="shrink-0 text-text-muted" />
        <span>{seriesSummary}</span>
      </span>
    </div>
  {/if}

  <div class="divide-y divide-[rgba(240,236,224,0.08)]">
    {#each series.entries as entry (entry.requestId)}
      {@const status = formatDialogDeliveryStatus(entry.state)}
      {@const visibleLines = entry.secretRedacted ? [] : getVisibleAnswerLines(entry)}
      {@const genericPrompt = isGenericMultiPrompt(entry.prompt)}
      <div
        data-dialog-history-id={entry.requestId}
        data-dialog-state={entry.state}
      >
        {#if entry.secretRedacted}
          <div class="px-3.5 py-2.5">
            <div class="flex flex-wrap items-start justify-between gap-2">
              <p class="min-w-0 flex-1 break-words [overflow-wrap:anywhere] text-[0.75rem] font-normal leading-snug text-text-muted text-pretty">
                {entry.prompt}
              </p>
              {#if status}
                {@render statusBadge(entry, status)}
              {/if}
            </div>
            <div
              data-secret-redacted="true"
              class="mt-1.5 inline-flex items-center gap-1.5 border-l-2 border-border-default pl-2.5 text-[0.8125rem] leading-snug text-text-secondary"
            >
              <Icon name="lock-keyhole" size={12} class="shrink-0" />
              <span>{SECRET_ANSWER_REDACTED_LABEL}</span>
            </div>
          </div>
        {:else if visibleLines.length === 1}
          {@const line = visibleLines[0]}
          <div class="px-3.5 py-2.5">
            <div class="flex flex-wrap items-start justify-between gap-2">
              <p class="min-w-0 flex-1 break-words [overflow-wrap:anywhere] text-[0.75rem] font-normal leading-snug text-text-muted text-pretty">
                {genericPrompt ? line.label : entry.prompt}
              </p>
              {#if status}
                {@render statusBadge(entry, status)}
              {/if}
            </div>
            {#if line.isSecret}
              <div class="mt-1.5 inline-flex items-center gap-1.5 border-l-2 border-border-default pl-2.5 text-[0.8125rem] leading-snug text-text-secondary">
                <Icon name="lock-keyhole" size={12} class="shrink-0" />
                <span>{SECRET_ANSWER_REDACTED_LABEL}</span>
              </div>
            {:else}
              <div class="mt-1.5 border-l-2 border-user-border pl-2.5 whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-[0.875rem] font-medium leading-snug text-text-primary">
                {line.value ?? ""}
              </div>
            {/if}
          </div>
        {:else if visibleLines.length > 1}
          {#if !genericPrompt || status}
            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-[rgba(240,236,224,0.06)] px-3.5 py-2">
              <p class="min-w-0 flex-1 break-words [overflow-wrap:anywhere] text-[0.75rem] font-medium leading-snug text-text-secondary">
                {genericPrompt ? "Ответы на вопросы" : entry.prompt}
              </p>
              {#if status}
                {@render statusBadge(entry, status)}
              {/if}
            </div>
          {/if}
          <dl class="divide-y divide-[rgba(240,236,224,0.06)]">
            {#each visibleLines as line, idx (line.id)}
              <div class="grid grid-cols-[1.125rem_minmax(0,1fr)] gap-x-2 px-3.5 py-2.5">
                <dt class="col-span-2 grid grid-cols-subgrid items-baseline text-[0.75rem] font-normal leading-snug text-text-muted">
                  <span
                    aria-hidden="true"
                    class="font-mono text-[0.6875rem] tabular-nums text-text-faint select-none"
                  >
                    {idx + 1}
                  </span>
                  <span class="min-w-0 break-words [overflow-wrap:anywhere] text-pretty">
                    {line.label}
                  </span>
                </dt>
                <dd class="col-start-2 mt-1.5 min-w-0">
                  {#if line.isSecret}
                    <span class="inline-flex items-center gap-1.5 border-l-2 border-border-default pl-2.5 text-[0.8125rem] leading-snug text-text-secondary">
                      <Icon name="lock-keyhole" size={12} class="shrink-0" />
                      <span>{SECRET_ANSWER_REDACTED_LABEL}</span>
                    </span>
                  {:else}
                    <div class="border-l-2 border-user-border pl-2.5 whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-[0.875rem] font-medium leading-snug text-text-primary">
                      {line.value}
                    </div>
                  {/if}
                </dd>
              </div>
            {/each}
          </dl>
        {:else}
          <div class="flex flex-wrap items-start justify-between gap-2 px-3.5 py-2.5">
            <p class="min-w-0 flex-1 break-words [overflow-wrap:anywhere] text-[0.75rem] font-normal leading-snug text-text-muted text-pretty">
              {genericPrompt ? "Ответы на вопросы" : entry.prompt}
            </p>
            {#if status}
              {@render statusBadge(entry, status)}
            {/if}
          </div>
        {/if}
      </div>
    {/each}
  </div>
</div>
