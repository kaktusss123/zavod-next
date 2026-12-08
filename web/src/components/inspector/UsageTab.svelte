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
        return "bg-[#4fd69c]";
      case "warning":
        return "bg-[#ffc658]";
      case "danger":
        return "bg-[#ff766e]";
    }
  }
</script>

<div
  data-testid="usage-tab"
  class="zavod-rl-upper flex h-full flex-col overflow-y-auto overflow-x-hidden text-[12px]"
>
  <!-- Context window occupancy (single consistent used/limit measurement) -->
  <section
    data-testid="usage-context-section"
    class="zavod-rl-sec"
  >
    <div class="zavod-rl-sec-head">
      <span class="zavod-rl-sec-title inline-flex items-center gap-1.5">
        <Gauge class="h-3.5 w-3.5 text-[#aaa9a2]" />
        Контекст
      </span>
      {#if usage.context}
        <span
          data-testid="usage-context-percent"
          data-context-band={usage.context.band}
          class="font-mono text-[12px] leading-[18px] font-medium tabular-nums text-[#ecebe6]"
        >
          {usage.context.percentLabel}
        </span>
      {:else}
        <span data-testid="usage-context-unknown" class="zavod-sub-k">
          неизвестно
        </span>
      {/if}
    </div>

    {#if usage.context}
      <div
        class="mb-2 h-[4px] w-full overflow-hidden rounded-full bg-[rgba(240,236,224,0.1)]"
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

      <div class="flex flex-wrap items-center justify-between gap-1.5">
        <span class="zavod-sub-k font-mono tabular-nums">
          {usage.context.used.toLocaleString()} / {usage.context.limit.toLocaleString()} токенов
        </span>
        {#if usage.context.isStale}
          <Badge tone="warning">устаревшее измерение</Badge>
        {/if}
      </div>
    {:else}
      <p class="zavod-sub-k">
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
      class="zavod-rl-sec"
    >
      <div class="zavod-rl-sec-head flex-wrap">
        <span class="zavod-rl-sec-title inline-flex items-center gap-1.5">
          <Coins class="h-3.5 w-3.5 text-[#aaa9a2]" />
          Расход сессии
        </span>
        <span data-testid="usage-scope-badge">
          <Badge tone={root.isPartial ? "warning" : "neutral"}>
            {root.scopeLabel}
          </Badge>
        </span>
      </div>

      <dl class="zavod-facts-dl">
        <dt>Новые входные</dt>
        <dd data-testid="usage-input-tokens">
          {formatTokenCount(root.inputTokens)}
        </dd>

        <dt>Кэш (чтение)</dt>
        <dd data-testid="usage-cache-read">
          {formatTokenCount(root.cacheReadTokens)}
        </dd>

        {#if root.cacheWriteTokens !== null}
          <dt>Кэш (запись)</dt>
          <dd data-testid="usage-cache-write">
            {formatTokenCount(root.cacheWriteTokens)}
          </dd>
        {/if}

        <dt>Выходные</dt>
        <dd data-testid="usage-output-tokens">
          {formatTokenCount(root.outputTokens)}
        </dd>

        {#if root.totalTokens !== null}
          <dt>Всего токенов</dt>
          <dd data-testid="usage-total-tokens">
            {formatTokenCount(root.totalTokens)}
          </dd>
        {/if}

        <dt>Стоимость</dt>
        <dd data-testid="usage-cost">
          {#if rootCost}
            {rootCost}
          {:else}
            <span class="text-[#aaa9a2]">неизвестно</span>
          {/if}
        </dd>
      </dl>

      {#if root.isPartial}
        <div class="mt-2.5 flex items-start gap-1.5 rounded-[6px] border border-status-warning/30 bg-status-warning-soft px-2 py-1.5 text-[11px] text-status-warning">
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
      class="zavod-rl-sec py-5 text-center text-[12px] leading-[18px] text-[#aaa9a2]"
    >
      Исполнитель пока не передал подтверждённые данные о расходе и контексте.
    </div>
  {/if}

  <!-- Child streams breakdown (never re-added into session-scoped parent) -->
  {#if usage.children.length > 0}
    <section data-testid="usage-children-section" class="zavod-rl-sec">
      <div class="zavod-rl-sec-head flex-wrap">
        <span class="zavod-rl-sec-title">
          Дочерние потоки
        </span>
        {#if usage.rootIncludesSessionScope}
          <span
            data-testid="usage-children-not-summed-note"
            class="text-[11px] leading-[16px] text-[#aaa9a2]"
          >
            показаны отдельно, не суммируются повторно
          </span>
        {/if}
      </div>

      <div>
        {#each usage.children as child (child.streamId)}
          {@const childCost = formatCostUsd(child.costUsd, {
            estimated: child.costEstimated,
            partial: child.costPartial,
          })}
          <div
            data-testid="usage-child-row"
            data-stream-id={child.streamId}
            class="zavod-child-row"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="flex min-w-0 items-center gap-1.5 text-[13px] font-medium text-[#ecebe6]">
                <span class="truncate">{child.title}</span>
                <span class="shrink-0 rounded-[4px] bg-[#222320] px-1.5 py-[1px] font-mono text-[11px] font-normal text-[#b4b2aa]">
                  {formatShortStreamId(child.streamId)}
                </span>
              </span>
              {#if childCost}
                <span class="shrink-0 font-mono text-[12px] tabular-nums text-[#ecebe6]">
                  {childCost}
                </span>
              {/if}
            </div>
            <div class="zavod-metrics-k mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono">
              <span>in {formatTokenCount(child.inputTokens)}</span>
              <span>out {formatTokenCount(child.outputTokens)}</span>
              {#if child.cacheReadTokens !== null}
                <span>cache {formatTokenCount(child.cacheReadTokens)}</span>
              {/if}
              {#if child.isPartial}
                <span class="text-[#ffc658]">· {child.scopeLabel}</span>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    </section>
  {/if}
</div>

<style>
  .zavod-rl-upper {
    padding: 0 14px 20px;
    overflow-anchor: none;
  }

  .zavod-rl-sec {
    background: #161715;
    border: 1px solid rgba(240, 236, 224, 0.06);
    border-radius: 10px;
    padding: 12px 11px;
    margin: 0 0 10px;
  }

  .zavod-rl-sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-height: 24px;
    margin: 0 0 9px;
  }

  .zavod-rl-sec-title {
    font-family: var(--font-sans);
    font-size: 13px;
    line-height: 19.5px;
    font-weight: 600;
    color: #d8d7d1;
  }

  .zavod-sub-k {
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
    overflow-wrap: anywhere;
  }

  .zavod-facts-dl {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 4px 10px;
    margin: 0;
  }

  .zavod-facts-dl dt {
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
  }

  .zavod-facts-dl dd {
    margin: 0;
    text-align: right;
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 18px;
    color: #ecebe6;
    font-variant-numeric: tabular-nums;
  }

  .zavod-child-row {
    padding: 6px 0;
  }

  .zavod-child-row + .zavod-child-row {
    border-top: 1px solid rgba(240, 236, 224, 0.08);
  }

  .zavod-metrics-k {
    font-size: 11.5px;
    line-height: 17px;
    color: #aaa9a2;
    font-variant-numeric: tabular-nums;
  }
</style>
