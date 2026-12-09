<script lang="ts">
  import type { XRayPlan } from "../../lib/xray.js";

  interface Props {
    plan: XRayPlan;
  }

  let { plan }: Props = $props();

  const currentEntry = $derived(
    plan.inProgressEntry ??
      plan.entries.find((e) => e.status === "pending") ??
      plan.entries[plan.entries.length - 1],
  );
</script>

{#if plan.entries.length > 0 && currentEntry}
  <div class="zavod-column-track shrink-0 pt-1.5 pb-1">
    <div
      data-testid="feed-plan-strip"
      data-previous-turn={plan.isFromPreviousTurn ? "true" : "false"}
      class="zavod-column-shell flex flex-col gap-0.5 text-[13px] leading-[19px]"
    >
      <div class="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
        {#if plan.explanation}
          <span class="min-w-0 truncate font-semibold text-[#ecebe6]">
            {plan.explanation}
          </span>
        {/if}
        <span
          data-testid="feed-plan-counter"
          class="shrink-0 tabular-nums text-[12px] text-[#8e8e88]"
        >
          {plan.closedCount}/{plan.totalCount}
        </span>
        {#if plan.isFromPreviousTurn}
          <span
            data-testid="feed-plan-stale-turn"
            class="shrink-0 text-[12px] text-[#d7a461]"
          >
            прошлый ход
          </span>
        {/if}
      </div>

      <div class="flex min-w-0 items-baseline gap-2">
        <span class="shrink-0 font-semibold text-[#4fd69c]">Сейчас</span>
        <span
          data-testid="feed-plan-current"
          class="min-w-0 truncate text-[#d6d5d0] {currentEntry.status === 'cancelled'
            ? 'line-through text-text-muted'
            : ''}"
        >
          {currentEntry.text}
        </span>
      </div>
    </div>
  </div>
{/if}
