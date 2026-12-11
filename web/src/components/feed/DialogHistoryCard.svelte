<script lang="ts">
  import {
    formatDialogDeliveryStatus,
    SECRET_ANSWER_REDACTED_LABEL,
    type DialogAckMode,
    type DialogDeliveryTone,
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
    dialogAnswerMode?: DialogAckMode;
  }

  let { series, dialogAnswerMode }: Props = $props();

  const isSeries = $derived(series.entries.length > 1);
  const statusOptions = $derived({ currentCapabilityMode: dialogAnswerMode });
  const seriesSummary = $derived(
    formatDialogSeriesSummary(series.entries, statusOptions),
  );

  function mapBadgeTone(
    tone: DialogDeliveryTone,
  ): "neutral" | "online" | "running" | "waiting" | "uncertain" | "danger" {
    if (tone === "warning") return "waiting";
    return tone;
  }

  function hasAnyAnswerValue(entry: XRayDialogEntry): boolean {
    return (
      entry.secretRedacted ||
      entry.lines.some((line) => line.value !== null || line.isSecret)
    );
  }

  function isGenericMultiPrompt(prompt: string): boolean {
    return /^(?:Вопросы агента \(\d+\)|Please answer \d+ questions?|The agent has \d+ questions?\.?)$/i.test(
      prompt.trim(),
    );
  }
</script>

<div
  data-segment-id={series.id}
  data-segment-kind="dialog_series"
  data-testid="dialog-history-card"
  class="rounded-[0.875rem] border border-border-default bg-bg-surface/80 px-3 py-2 text-xs"
>
  {#if isSeries}
    <div
      data-testid="dialog-series-summary"
      class="mb-1.5 flex flex-wrap items-center justify-between gap-2 border-b border-border-subtle pb-1.5 text-[0.6875rem] font-medium text-text-secondary"
    >
      <span class="inline-flex items-center gap-1.5">
        <Icon name="list-checks" size={13} class="shrink-0 text-focus-ring" />
        <span>{seriesSummary}</span>
      </span>
    </div>
  {/if}

  <div class="space-y-2">
    {#each series.entries as entry (entry.requestId)}
      {@const status = formatDialogDeliveryStatus(entry.state, statusOptions)}
      {@const useCompactMultiHeader =
        !entry.secretRedacted &&
        entry.lines.length > 1 &&
        isGenericMultiPrompt(entry.prompt)}
      <div
        data-dialog-history-id={entry.requestId}
        data-dialog-state={entry.state}
        class={isSeries
          ? "space-y-1 border-b border-border-subtle/60 pb-1.5 last:border-b-0 last:pb-0"
          : "space-y-1"}
      >
        <div class="flex flex-wrap items-start justify-between gap-2">
          {#if useCompactMultiHeader}
            <p class="min-w-0 flex-1 text-[0.75rem] font-medium text-text-secondary">
              Ответы на вопросы
            </p>
          {:else}
            <p class="min-w-0 flex-1 break-words text-[0.8125rem] font-medium leading-snug text-text-primary">
              {entry.prompt}
            </p>
          {/if}
          <Badge tone={mapBadgeTone(status.tone)} class="shrink-0">
            {#if entry.state === "answering"}
              <Icon name="loader-circle" size={10} class="motion-safe:animate-spin" />
            {:else if status.isProblem}
              <Icon name="triangle-alert" size={10} />
            {:else if status.tone === "online"}
              <Icon name="check" size={10} />
            {/if}
            {status.label}
          </Badge>
        </div>

        {#if status.note}
          <p class="text-[0.6875rem] leading-snug text-text-secondary">
            {status.note}
          </p>
        {/if}

        {#if entry.secretRedacted}
          <div
            data-secret-redacted="true"
            class="inline-flex items-center gap-1.5 text-[0.6875rem] text-text-secondary"
          >
            <Icon name="lock-keyhole" size={11} class="shrink-0" />
            <span>{SECRET_ANSWER_REDACTED_LABEL}</span>
          </div>
        {:else if hasAnyAnswerValue(entry)}
          {#if entry.lines.length === 1}
            {@const line = entry.lines[0]}
            <div class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-[0.8125rem] leading-relaxed text-text-secondary">
              {line.isSecret ? SECRET_ANSWER_REDACTED_LABEL : (line.value ?? "")}
            </div>
          {:else}
            <dl class="space-y-1.5 border-l border-border-subtle pl-2.5">
              {#each entry.lines as line (line.id)}
                {#if line.isSecret || line.value !== null}
                  <div class="space-y-0.5 text-[0.75rem]">
                    <dt class="font-medium leading-snug text-text-secondary">{line.label}</dt>
                    <dd class="min-w-0 whitespace-pre-wrap break-words [overflow-wrap:anywhere] text-[0.8125rem] leading-snug text-text-primary">
                      {line.isSecret ? SECRET_ANSWER_REDACTED_LABEL : line.value}
                    </dd>
                  </div>
                {/if}
              {/each}
            </dl>
          {/if}
        {/if}
      </div>
    {/each}
  </div>
</div>
