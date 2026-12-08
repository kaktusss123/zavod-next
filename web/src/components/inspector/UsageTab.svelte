<script lang="ts">
  import { AlertTriangle, Coins, Gauge } from "lucide-svelte";
  import { formatShortStreamId } from "../../lib/childVerdict.js";
  import {
    formatCostUsd,
    formatTokenCount,
    projectSessionUsage,
    type ContextBand,
  } from "../../lib/usageMetrics.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    session: SessionStore;
  }

  let { session }: Props = $props();

  const isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const activeStreamId = $derived(session.rootStream?.id ?? null);

  const usage = $derived(
    projectSessionUsage(session.events, session.streams, activeStreamId, {
      ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
      isStale,
    }),
  );

  function usageBarColor(band: ContextBand): string {
    switch (band) {
      case "normal":
        return "bg-status-online";
      case "warning":
        return "bg-[#ffc658]";
      case "danger":
        return "bg-[#ff766e]";
    }
  }
</script>

<div
  data-testid="usage-tab"
  class="flex h-full flex-col overflow-y-auto overflow-x-hidden p-3 space-y-3 text-xs"
>
  <!-- Context window occupancy (single consistent used/limit measurement) -->
  <section
    data-testid="usage-context-section"
    class="rounded-md border border-border-subtle bg-bg-surface p-2.5 space-y-2"
  >
    <div class="flex items-center justify-between gap-2">
      <span class="inline-flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-wider text-text-muted">
        <Gauge class="h-3.5 w-3.5" />
        Контекст
      </span>
      {#if usage.context}
        <span
          data-testid="usage-context-percent"
          data-context-band={usage.context.band}
          class="font-mono text-xs font-medium tabular-nums text-text-primary"
        >
          {usage.context.percentLabel}
        </span>
      {:else}
        <span data-testid="usage-context-unknown" class="text-[11px] text-text-muted">
          неизвестно
        </span>
      {/if}
    </div>

    {#if usage.context}
      <div
        class="h-2 w-full overflow-hidden rounded-full bg-border-subtle/70"
        role="progressbar"
        aria-label="Занятость контекста"
        aria-valuenow={Math.round(usage.context.barPercent)}
        aria-valuemin={0}
        aria-valuemax={100}
      >
        <div
          data-testid="usage-context-bar"
          data-context-band={usage.context.band}
          style="width: {usage.context.barPercent}%;"
          class="h-full rounded-full transition-all {usageBarColor(usage.context.band)}"
        ></div>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-1 text-[11px] text-text-secondary">
        <span class="font-mono tabular-nums">
          {usage.context.used.toLocaleString()} / {usage.context.limit.toLocaleString()} токенов
        </span>
        {#if usage.context.isStale}
          <Badge tone="warning">устаревшее измерение</Badge>
        {/if}
      </div>
    {:else}
      <p class="text-[11px] text-text-muted">
        Нет актуальной пары занятости и лимита контекста для текущего потока.
      </p>
    {/if}
  </section>

  <!-- Main stream token & cost breakdown -->
  {#if usage.root}
    {@const root = usage.root}
    {@const rootCost = formatCostUsd(root.costUsd, {
      estimated: root.costEstimated,
      partial: root.costPartial,
    })}
    <section
      data-testid="usage-root-section"
      class="rounded-md border border-border-subtle bg-bg-surface p-2.5 space-y-2"
    >
      <div class="flex flex-wrap items-center justify-between gap-1.5">
        <span class="inline-flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-wider text-text-muted">
          <Coins class="h-3.5 w-3.5" />
          Расход сессии
        </span>
        <span data-testid="usage-scope-badge">
          <Badge tone={root.isPartial ? "warning" : "neutral"}>
            {root.scopeLabel}
          </Badge>
        </span>
      </div>

      <dl class="grid grid-cols-2 gap-x-3 gap-y-1.5 text-[11px]">
        <dt class="text-text-muted">Новые входные</dt>
        <dd data-testid="usage-input-tokens" class="text-right font-mono tabular-nums text-text-primary">
          {formatTokenCount(root.inputTokens)}
        </dd>

        <dt class="text-text-muted">Кэш (чтение)</dt>
        <dd data-testid="usage-cache-read" class="text-right font-mono tabular-nums text-text-primary">
          {formatTokenCount(root.cacheReadTokens)}
        </dd>

        {#if root.cacheWriteTokens !== null}
          <dt class="text-text-muted">Кэш (запись)</dt>
          <dd data-testid="usage-cache-write" class="text-right font-mono tabular-nums text-text-primary">
            {formatTokenCount(root.cacheWriteTokens)}
          </dd>
        {/if}

        <dt class="text-text-muted">Выходные</dt>
        <dd data-testid="usage-output-tokens" class="text-right font-mono tabular-nums text-text-primary">
          {formatTokenCount(root.outputTokens)}
        </dd>

        {#if root.totalTokens !== null}
          <dt class="text-text-muted">Всего токенов</dt>
          <dd data-testid="usage-total-tokens" class="text-right font-mono tabular-nums text-text-primary">
            {formatTokenCount(root.totalTokens)}
          </dd>
        {/if}

        <dt class="text-text-muted">Стоимость</dt>
        <dd data-testid="usage-cost" class="text-right font-mono tabular-nums text-text-primary">
          {#if rootCost}
            {rootCost}
          {:else}
            <span class="text-text-muted">неизвестно</span>
          {/if}
        </dd>
      </dl>

      {#if root.isPartial}
        <div class="flex items-start gap-1.5 rounded border border-status-warning/30 bg-status-warning-soft px-2 py-1.5 text-[11px] text-status-warning">
          <AlertTriangle class="mt-0.5 h-3 w-3 shrink-0" />
          <span>
            Учтено ходов: {root.turnCountWithUsage} из {root.totalTurnCount}. Отсутствующие поля не подменяются нулями.
          </span>
        </div>
      {/if}
    </section>
  {:else if !usage.hasAnyData}
    <div
      data-testid="usage-empty-state"
      class="rounded-md border border-dashed border-border-default px-3 py-6 text-center text-xs text-text-muted"
    >
      Исполнитель пока не передал подтверждённые данные о расходе и контексте.
    </div>
  {/if}

  <!-- Child streams breakdown (never re-added into session-scoped parent) -->
  {#if usage.children.length > 0}
    <section data-testid="usage-children-section" class="space-y-2">
      <div class="flex items-center justify-between gap-2">
        <span class="text-[11px] font-medium uppercase tracking-wider text-text-muted">
          Дочерние потоки
        </span>
        {#if usage.rootIncludesSessionScope}
          <span
            data-testid="usage-children-not-summed-note"
            class="text-[10px] text-text-muted"
          >
            показаны отдельно, не суммируются повторно
          </span>
        {/if}
      </div>

      {#each usage.children as child (child.streamId)}
        {@const childCost = formatCostUsd(child.costUsd, {
          estimated: child.costEstimated,
          partial: child.costPartial,
        })}
        <div
          data-testid="usage-child-row"
          data-stream-id={child.streamId}
          class="rounded-md border border-border-subtle bg-bg-surface p-2 space-y-1"
        >
          <div class="flex items-center justify-between gap-2">
            <span class="min-w-0 truncate font-medium text-text-primary">
              {child.title}
              <span class="font-mono text-[10px] text-text-muted">
                ({formatShortStreamId(child.streamId)})
              </span>
            </span>
            {#if childCost}
              <span class="shrink-0 font-mono text-[11px] text-text-secondary">
                {childCost}
              </span>
            {/if}
          </div>
          <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[10px] text-text-muted">
            <span>in {formatTokenCount(child.inputTokens)}</span>
            <span>out {formatTokenCount(child.outputTokens)}</span>
            {#if child.cacheReadTokens !== null}
              <span>cache {formatTokenCount(child.cacheReadTokens)}</span>
            {/if}
            {#if child.isPartial}
              <span class="text-status-warning">· {child.scopeLabel}</span>
            {/if}
          </div>
        </div>
      {/each}
    </section>
  {/if}
</div>
