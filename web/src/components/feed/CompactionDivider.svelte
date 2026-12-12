<script lang="ts">
  import type { XRayCompactionSegment } from "../../lib/xray.js";

  interface Props {
    compaction: XRayCompactionSegment;
  }

  let { compaction }: Props = $props();

  function formatCompactTokens(n: number): string {
    if (n >= 1_000_000) {
      const m = n / 1_000_000;
      return `${m >= 10 ? Math.round(m) : m.toFixed(1).replace(/\.0$/, "")}M`;
    }
    if (n >= 1_000) {
      const k = n / 1_000;
      return `${k >= 10 ? Math.round(k) : k.toFixed(1).replace(/\.0$/, "")}k`;
    }
    return String(n);
  }

  const tokenRangeLabel = $derived.by(() => {
    const before = compaction.tokensBefore;
    const after = compaction.tokensAfter;
    if (before !== undefined && after !== undefined) {
      return `${formatCompactTokens(before)} → ${formatCompactTokens(after)}`;
    }
    if (before !== undefined) {
      return `до ${formatCompactTokens(before)}`;
    }
    if (after !== undefined) {
      return `после ${formatCompactTokens(after)}`;
    }
    return null;
  });

  const accessibleLabel = $derived(
    tokenRangeLabel ? `Контекст сжат (${tokenRangeLabel})` : "Контекст сжат",
  );
</script>

<div
  role="separator"
  aria-label={accessibleLabel}
  data-segment-id={compaction.id}
  data-segment-kind="compaction"
  data-testid="compaction-divider"
  class="flex w-full min-w-0 items-center gap-3.5 py-2.5 text-[0.8125rem] leading-[1.35] text-text-secondary"
>
  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>

  <span class="inline-flex min-w-0 flex-wrap items-center justify-center gap-x-2 gap-y-0.5 text-center">
    <span class="text-[#a8a9a3]">Контекст сжат</span>
    {#if tokenRangeLabel}
      <span class="font-mono text-[0.75rem] tabular-nums text-[#7e7f7a]">
        {tokenRangeLabel}
      </span>
    {/if}
  </span>

  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
</div>
