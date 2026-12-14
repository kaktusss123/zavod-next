<script lang="ts">
  import type { XRayCompactionSegment } from "../../lib/xray.js";
  import Icon from "../ui/Icon.svelte";

  let { compaction }: { compaction: XRayCompactionSegment } = $props();

  const label = $derived(compaction.running ? "Сжимаю контекст" : "Контекст сжат");
  const range = $derived.by(() => {
    if (compaction.running) return;
    const before = compaction.tokensBefore?.toLocaleString("ru-RU");
    const estimate = compaction.estimatedTokensAfter?.toLocaleString("ru-RU");
    const after = compaction.tokensAfter?.toLocaleString("ru-RU") ?? (estimate && `≈${estimate}`);
    if (before && after) return `${before} → ${after}`;
    if (before) return `до ${before}`;
    if (after) return `после ${after}`;
  });
</script>

<div
  role="separator"
  aria-label={range ? `${label} (${range})` : label}
  data-segment-id={compaction.id}
  data-segment-kind="compaction"
  data-testid="compaction-divider"
  class="flex w-full min-w-0 items-center gap-3.5 py-2.5 text-[0.8125rem] leading-[1.35] text-text-secondary"
>
  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
  <span class="inline-flex min-w-0 flex-wrap items-center justify-center gap-x-2.5 gap-y-1 text-center">
    <span class="inline-flex items-center gap-1.5 text-[#a8a9a3]">
      <Icon name="minimize-2" size={14} />
      <span class:shimmer={compaction.running}>{label}</span>
    </span>
    {#if range}
      <span class="font-mono text-[0.75rem] tabular-nums">{range}</span>
    {/if}
  </span>
  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
</div>

<style>
  @media (prefers-reduced-motion: no-preference) and (forced-colors: none) {
    @supports (background-clip: text) {
      .shimmer {
        background: linear-gradient(108deg, var(--chalk-3) 36%, #fffefa 50%, var(--chalk-3) 64%);
        background-size: 260% 100%;
        background-clip: text;
        color: transparent;
        animation: sweep 2.1s linear infinite;
      }
    }
  }

  @keyframes sweep {
    from { background-position: 100% 0; }
    75%, to { background-position: 0% 0; }
  }
</style>
