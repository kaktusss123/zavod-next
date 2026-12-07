<script lang="ts">
  import {
    formatDialogDeliveryStatus,
    type DialogDeliveryTone,
  } from "../../lib/dialogAnswers.js";
  import {
    formatPermissionExecutionText,
    type XRayPermissionHistory,
  } from "../../lib/permissionHistory.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    segment: XRayPermissionHistory;
  }

  let { segment }: Props = $props();

  const entry = $derived(segment.entry);
  const deliveryStatus = $derived(
    formatDialogDeliveryStatus(entry.state, {
      ...(entry.recordedAckMode ? { recordedAckMode: entry.recordedAckMode } : {}),
    }),
  );

  function mapBadgeTone(
    tone: DialogDeliveryTone,
  ): "neutral" | "online" | "running" | "waiting" | "uncertain" | "danger" {
    if (tone === "warning") return "waiting";
    return tone;
  }
</script>

<div
  data-segment-id={segment.id}
  data-segment-kind="permission_history"
  data-testid="permission-history-card"
  data-dialog-history-id={entry.requestId}
  data-dialog-state={entry.state}
  data-permission-mode={entry.mode}
  class="space-y-1.5 rounded-[14px] border border-border-default bg-bg-surface/80 px-3 py-2 text-xs"
>
  <div class="flex flex-wrap items-start justify-between gap-2">
    <div class="flex min-w-0 flex-1 items-start gap-1.5">
      <Icon name="shield" size={13} class="mt-0.5 shrink-0 text-focus-ring" />
      <div class="min-w-0 flex-1">
        <span class="text-[11px] font-medium text-text-secondary">
          {entry.kindLabel}
        </span>
        <p class="min-w-0 break-words [overflow-wrap:anywhere] text-[13px] font-medium leading-snug text-text-primary">
          {entry.title}
        </p>
      </div>
    </div>

    <Badge
      tone={mapBadgeTone(deliveryStatus.tone)}
      class="shrink-0"
    >
      {#if entry.state === "answering"}
        <Icon name="loader-circle" size={10} class="motion-safe:animate-spin" />
      {:else if deliveryStatus.isProblem}
        <Icon name="triangle-alert" size={10} />
      {:else if deliveryStatus.tone === "online"}
        <Icon name="check" size={10} />
      {/if}
      {deliveryStatus.label}
    </Badge>
  </div>

  {#if deliveryStatus.note}
    <p
      data-testid="permission-history-delivery-note"
      class="text-[11px] leading-snug text-text-secondary"
    >
      {deliveryStatus.note}
    </p>
  {/if}

  {#if entry.secretRedacted}
    <div
      data-secret-redacted="true"
      class="inline-flex items-center gap-1.5 text-[11px] text-text-secondary"
    >
      <Icon name="lock-keyhole" size={11} class="shrink-0" />
      <span>Скрытые данные</span>
    </div>
  {:else}
    {#if entry.command}
      <pre
        data-testid="permission-history-command"
        class="max-h-24 overflow-y-auto rounded-md border border-border-subtle bg-bg-code px-2 py-1 font-mono text-[11px] leading-snug text-text-primary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
      >{entry.command}</pre>
    {/if}

    {#if entry.cwd}
      <p
        data-testid="permission-history-cwd"
        class="text-[11px] leading-snug text-text-secondary break-words [overflow-wrap:anywhere]"
      >
        Каталог · <span class="font-mono text-text-primary whitespace-pre-wrap">{entry.cwd}</span>
      </p>
    {/if}

    {#if entry.decision}
      <div
        data-testid="permission-history-decision"
        data-decision-kind={entry.decision.kind}
        class="space-y-0.5 border-l border-border-subtle pl-2 text-[12px]"
      >
        <div class="flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
          <span class="text-[11px] text-text-secondary">Выбор:</span>
          <span class="font-medium text-text-primary break-words [overflow-wrap:anywhere]">
            {entry.decision.label}
          </span>
          {#if entry.decision.scopeHint}
            <span class="text-[11px] text-text-secondary">
              ({entry.decision.scopeHint})
            </span>
          {/if}
        </div>

        {#if entry.decision.optionMeta}
          <p
            data-testid="permission-history-option-meta"
            class="font-mono text-[11px] text-text-secondary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
          >{entry.decision.optionMeta}</p>
        {/if}

        {#if entry.decision.rulePrefix}
          <p
            data-testid="permission-history-rule-prefix"
            class="text-[11px] text-text-secondary break-words [overflow-wrap:anywhere]"
          >
            Правило · <code class="font-mono text-text-primary whitespace-pre-wrap">{JSON.stringify(entry.decision.rulePrefix)}</code>
          </p>
        {/if}
      </div>
    {/if}

    {#if entry.toolExecution}
      <div
        data-testid="permission-history-execution"
        data-tool-call-id={entry.toolExecution.toolCallId}
        data-tool-status={entry.toolExecution.status}
        class="flex flex-wrap items-center gap-1.5 border-t border-border-subtle/60 pt-1 text-[11px] {entry.toolExecution.status === 'failed'
          ? 'text-status-danger'
          : 'text-text-secondary'}"
      >
        {#if entry.toolExecution.status === "running"}
          <Icon name="clock" size={11} class="shrink-0" />
        {:else if entry.toolExecution.status === "completed"}
          <Icon name="check" size={11} class="shrink-0 text-status-online" />
        {:else}
          <Icon name="triangle-alert" size={11} class="shrink-0" />
        {/if}
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">
          {formatPermissionExecutionText(entry.toolExecution)}
        </span>
      </div>
    {/if}
  {/if}
</div>
