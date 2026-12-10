<script lang="ts">
  import type { XRayPlan } from "../../lib/xray.js";

  type PlanStripTone = "run" | "wait" | "idle";

  interface PlanStripState {
    readonly label: string;
    readonly tone: PlanStripTone;
    readonly text: string;
    readonly cancelled: boolean;
  }

  interface Props {
    plan: XRayPlan;
    isOffline?: boolean;
  }

  let { plan, isOffline = false }: Props = $props();

  const LABEL_TONE_CLASSES: Readonly<Record<PlanStripTone, string>> = {
    run: "text-[#4fd69c]",
    wait: "text-[#ffc658]",
    idle: "text-[#a5a5a0]",
  };

  const stripState = $derived.by<PlanStripState | null>(() => {
    if (plan.entries.length === 0) return null;

    const inProgress =
      plan.inProgressEntry ??
      plan.entries.find((e) => e.status === "in_progress") ??
      null;
    const firstPending =
      plan.entries.find((e) => e.status === "pending") ?? null;
    const firstBlocked =
      plan.entries.find((e) => (e.status as string) === "blocked") ?? null;

    if (isOffline) {
      const target = inProgress ?? firstPending ?? firstBlocked;
      return {
        label: "До обрыва связи",
        tone: "wait",
        text: target ? target.text : "План закрыт",
        cancelled: false,
      };
    }

    if (inProgress) {
      return {
        label: "Сейчас",
        tone: "run",
        text: inProgress.text,
        cancelled: false,
      };
    }

    if (firstPending) {
      return {
        label: "Далее",
        tone: "idle",
        text: firstPending.text,
        cancelled: false,
      };
    }

    if (firstBlocked) {
      return {
        label: "Заблокировано",
        tone: "wait",
        text: firstBlocked.text,
        cancelled: false,
      };
    }

    return {
      label: "",
      tone: "idle",
      text: "План закрыт",
      cancelled: false,
    };
  });
</script>

{#if stripState}
  <div class="zavod-column-track shrink-0 pt-1.5 pb-1">
    <div
      data-testid="feed-plan-strip"
      data-tone={stripState.tone}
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
        {#if stripState.label}
          <span
            data-testid="feed-plan-label"
            data-tone={stripState.tone}
            class="shrink-0 font-semibold {LABEL_TONE_CLASSES[stripState.tone]}"
          >
            {stripState.label}
          </span>
        {/if}
        <span
          data-testid="feed-plan-current"
          class="min-w-0 truncate text-[#d6d5d0] {stripState.cancelled
            ? 'line-through text-text-muted'
            : ''}"
        >
          {stripState.text}
        </span>
      </div>
    </div>
  </div>
{/if}
