<script lang="ts">
  import { formatShortStreamId } from "../../lib/childVerdict.js";
  import {
    formatCostUsd,
    projectSessionUsage,
    type ContextBand,
  } from "../../lib/usageMetrics.js";
  import Tooltip from "../ui/Tooltip.svelte";
  import type { SessionStore } from "../../stores/session.svelte.js";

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
      fallbackModelId: session.session?.modelId,
      fallbackHarness: session.session?.harness,
    }),
  );

  function contextColor(band: ContextBand): string {
    switch (band) {
      case "normal":
        return "#4fd69c";
      case "warning":
        return "#ffc658";
      case "danger":
        return "#ff766e";
    }
  }

  function formatCompact(n: number): string {
    if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
    if (n >= 1e4) return `${Math.round(n / 1e3)}k`;
    if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
    return String(Math.round(n));
  }

  function formatPercentRu(percentLabel: string): string {
    return percentLabel.replace(".", ",");
  }

  interface InputBreakdown {
    readonly totalLabel: string;
    readonly hasCacheSplit: boolean;
    readonly total: number;
    readonly cachePct: number;
    readonly cacheLabel: string | null;
    readonly newLabel: string | null;
  }

  const rootInputBreakdown = $derived.by<InputBreakdown | null>(() => {
    const root = usage.root;
    if (!root) return null;
    const rawNew = root.inputTokens;
    const rawCache = root.cacheReadTokens;
    if (rawNew === null && rawCache === null) return null;

    const total = (rawNew ?? 0) + (rawCache ?? 0);
    const useMillions = total >= 1e6;
    const step = useMillions ? 1e4 : total >= 1e4 ? 1e3 : 1;
    const fmt = (rounded: number): string =>
      useMillions
        ? `${(rounded / 100).toFixed(2)}M`
        : step > 1
          ? `${rounded}k`
          : String(rounded);

    const roundedTotal = Math.round(total / step);
    const hasCacheSplit = rawCache !== null && rawNew !== null;
    const roundedCache =
      rawCache !== null
        ? rawCache === 0
          ? 0
          : Math.min(roundedTotal, Math.round(rawCache / step))
        : 0;
    const roundedNew = hasCacheSplit
      ? Math.max(0, roundedTotal - roundedCache)
      : roundedTotal;
    const cachePct =
      hasCacheSplit && total > 0
        ? Math.min(100, Math.max(0, (rawCache / total) * 100))
        : 0;

    return {
      totalLabel: total === 0 ? "0" : fmt(roundedTotal),
      hasCacheSplit,
      total,
      cachePct,
      cacheLabel: rawCache === null ? null : rawCache === 0 ? "0" : fmt(roundedCache),
      newLabel: rawNew === null ? null : rawNew === 0 ? "0" : fmt(roundedNew),
    };
  });

  const rootCost = $derived(
    usage.root
      ? formatCostUsd(usage.root.costUsd, {
          estimated: usage.root.costEstimated,
          partial: usage.root.costPartial,
        })
      : null,
  );

  const hasRenderableUsage = $derived(
    usage.context !== null ||
      rootInputBreakdown !== null ||
      (usage.root !== null && usage.root.outputTokens !== null) ||
      rootCost !== null ||
      (usage.root?.isPartial === true &&
        usage.root.totalTurnCount > usage.root.turnCountWithUsage) ||
      usage.children.length > 0,
  );
</script>

<div
  data-testid="usage-tab"
  class="zavod-rl-upper flex h-full flex-col overflow-y-auto overflow-x-hidden"
>
  {#if !usage.hasAnyData || !hasRenderableUsage}
    <p data-testid="usage-empty-state" class="zavod-mu">
      Среда не передала расход токенов.
    </p>
  {:else}
    <div class="zavod-ux">
      {#if usage.context}
        {@const ctx = usage.context}
        <div data-testid="usage-context-section" class="zavod-ug">
          <div class="zavod-uk">
            <span class="zavod-mu">Контекст</span>
            <b
              data-testid="usage-context-percent"
              data-context-band={ctx.band}
              class="zavod-big"
            >
              {formatPercentRu(ctx.percentLabel)}
            </b>
          </div>
          <div
            class="zavod-seg"
            style="--c: {contextColor(ctx.band)};"
            role="progressbar"
            aria-label="Занятость контекста"
            aria-valuenow={Math.round(ctx.barPercent)}
            aria-valuemin={0}
            aria-valuemax={100}
          >
            <span>
              <b
                data-testid="usage-context-bar"
                data-context-band={ctx.band}
                style="width: {ctx.barPercent}%;"
              ></b>
            </span>
          </div>
          <div class="zavod-uk zavod-mu">
            <span>{formatCompact(ctx.used)} из {formatCompact(ctx.limit)}</span>
            {#if ctx.isStale}
              <span class="text-[#ffc658]">неактуально</span>
            {/if}
          </div>
        </div>
      {/if}

      {#if usage.root && (rootInputBreakdown || usage.root.outputTokens !== null)}
        {@const root = usage.root}
        <div data-testid="usage-root-section" class="zavod-ug">
          {#if rootInputBreakdown}
            <div class="zavod-uk">
              <span>Вход</span>
              <b>{rootInputBreakdown.totalLabel}</b>
            </div>
            {#if rootInputBreakdown.hasCacheSplit}
              <div class="zavod-mix" aria-hidden="true">
                {#if rootInputBreakdown.total > 0}
                  {#if rootInputBreakdown.cachePct > 0}
                    <b class="ch" style="width: {rootInputBreakdown.cachePct}%;"></b>
                  {/if}
                  {#if rootInputBreakdown.cachePct < 100}
                    <b style="flex: 1;"></b>
                  {/if}
                {/if}
              </div>
              <div class="zavod-uk zavod-mu">
                <span>
                  <i class="zavod-sq ch" aria-hidden="true"></i>
                  <span>кэш <span data-testid="usage-cache-read">{rootInputBreakdown.cacheLabel}</span></span>
                </span>
                <span>
                  <i class="zavod-sq" aria-hidden="true"></i>
                  <span>новые <span data-testid="usage-input-tokens">{rootInputBreakdown.newLabel}</span></span>
                </span>
              </div>
            {:else if rootInputBreakdown.newLabel !== null}
              <span class="sr-only" data-testid="usage-input-tokens">{rootInputBreakdown.newLabel}</span>
            {:else if rootInputBreakdown.cacheLabel !== null}
              <span class="sr-only" data-testid="usage-cache-read">{rootInputBreakdown.cacheLabel}</span>
            {/if}
          {/if}

          {#if root.outputTokens !== null}
            <div class="zavod-uk {rootInputBreakdown ? 'zavod-uo' : ''}">
              <span>Выход</span>
              <b data-testid="usage-output-tokens">{formatCompact(root.outputTokens)}</b>
            </div>
          {/if}
        </div>
      {/if}

      {#if rootCost && usage.root}
        {@const root = usage.root}
        <div class="zavod-ug">
          <div class="zavod-uk">
            <span>Стоимость</span>
            <Tooltip
              text={root.costEstimated
                ? root.pricingRatesSummary ?? "Оценка по тарифу модели"
                : "Стоимость передана средой"}
              placement="left"
            >
              <b data-testid="usage-cost" data-cost-estimated={root.costEstimated ? "true" : "false"} class="zavod-uc">
                {root.costEstimated ? "~" : ""}{rootCost}
              </b>
            </Tooltip>
          </div>
          {#if root.costEstimated}
            <div data-testid="usage-cost-note" class="zavod-uk zavod-mu">
              <span>{root.pricingModelLabel ? `Оценка · ${root.pricingModelLabel}` : "Оценка среды"}</span>
            </div>
          {/if}
        </div>
      {/if}

      {#if usage.children.length > 0}
        <div data-testid="usage-children-section" class="zavod-children">
          <div class="zavod-uk zavod-mu">
            <span>Агенты</span>
            {#if usage.rootIncludesSessionScope}
              <span data-testid="usage-children-not-summed-note">отдельно</span>
            {/if}
          </div>
          <div class="zavod-children-list">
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
                <div class="zavod-uk">
                  <span class="min-w-0 truncate">
                    <b class="truncate">{child.title}</b>
                    <code class="zavod-code">{formatShortStreamId(child.streamId)}</code>
                  </span>
                  {#if childCost}
                    <Tooltip
                      text={child.costEstimated
                        ? child.pricingRatesSummary ?? "Оценка по тарифу модели"
                        : "Стоимость передана средой"}
                      placement="left"
                    >
                      <b
                        data-testid="usage-child-cost"
                        data-cost-estimated={child.costEstimated ? "true" : "false"}
                        class="shrink-0"
                      >
                        {child.costEstimated ? "~" : ""}{childCost}
                      </b>
                    </Tooltip>
                  {/if}
                </div>
                <div class="zavod-mu flex flex-wrap gap-x-2.5">
                  {#if child.inputTokens !== null || child.cacheReadTokens !== null}
                    <span>вход {formatCompact((child.inputTokens ?? 0) + (child.cacheReadTokens ?? 0))}</span>
                  {/if}
                  {#if child.outputTokens !== null}
                    <span>выход {formatCompact(child.outputTokens)}</span>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
        </div>
      {/if}
    </div>
  {/if}
</div>

<style>
  .zavod-rl-upper {
    padding: 1px 0.9375rem 1.25rem 0.9375rem;
    overflow-anchor: none;
    font-family: var(--font-sans);
    font-size: 0.8125rem;
    line-height: 1.21875rem;
    color: #ecece7;
    font-variant-numeric: tabular-nums;
    -webkit-font-smoothing: antialiased;
  }

  .zavod-ux {
    display: grid;
    gap: 1.375rem;
  }

  .zavod-ug {
    display: grid;
    gap: 0.375rem;
  }

  .zavod-uk {
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    gap: 0.5rem;
  }

  .zavod-uk > span {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }

  .zavod-uk b {
    font-weight: 600;
    color: #ecece7;
  }

  .zavod-mu {
    color: #aaa9a2;
    font-size: 0.75rem;
    line-height: 1.125rem;
  }

  .zavod-big {
    font-size: 1.375rem;
    line-height: 1.75rem;
    font-weight: 600;
    color: #ecece7;
    letter-spacing: -0.01em;
  }

  .zavod-uo {
    margin-top: 0.375rem;
  }

  .zavod-uc {
    font-size: 0.9375rem;
    font-weight: 600;
    letter-spacing: -0.01em;
    color: #ecece7;
  }

  .zavod-seg {
    display: flex;
    gap: 3px;
  }

  .zavod-seg span {
    flex: 1;
    display: flex;
    height: 0.375rem;
    border-radius: 2px;
    overflow: hidden;
    background: rgba(255, 255, 255, 0.08);
  }

  .zavod-seg b {
    background: var(--c);
  }

  .zavod-mix {
    display: flex;
    height: 0.375rem;
    border-radius: 3px;
    overflow: hidden;
    background: rgba(255, 255, 255, 0.08);
  }

  .zavod-mix b {
    background: #4fd69c;
  }

  .zavod-mix .ch,
  .zavod-sq.ch {
    background: repeating-linear-gradient(
      135deg,
      #4fd69c 0 2px,
      transparent 2px 4px
    );
  }

  .zavod-sq {
    display: inline-block;
    width: 0.5rem;
    height: 0.5rem;
    border-radius: 2px;
    background: #4fd69c;
    margin-right: -3px;
    flex: none;
  }

  .zavod-children {
    display: grid;
    gap: 0.5rem;
    padding-top: 0.875rem;
    border-top: 1px solid rgba(255, 255, 255, 0.07);
  }

  .zavod-children-list {
    display: grid;
    gap: 0.5rem;
  }

  .zavod-child-row {
    display: grid;
    gap: 2px;
  }

  .zavod-code {
    font-family: var(--font-mono);
    font-size: 0.75rem;
    line-height: 1.125rem;
    color: #aaa9a2;
  }
</style>
