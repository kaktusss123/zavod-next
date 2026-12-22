<script lang="ts">
  import type { XRayPlan } from "../../lib/xray.js";

  type PlanStripTone = "run" | "wait" | "idle";

  interface PlanStripState {
    readonly label: string;
    readonly tone: PlanStripTone;
    readonly text: string;
  }

  interface Props {
    plan: XRayPlan;
    isOffline?: boolean;
  }

  let { plan, isOffline = false }: Props = $props();

  const LABEL_TONE_CLASSES: Readonly<Record<PlanStripTone, string>> = {
    run: "text-status-running-text",
    wait: "text-status-warning-text",
    idle: "text-text-secondary",
  };

  const inProgressEntries = $derived(
    plan.entries.filter((e) => e.status === "in_progress"),
  );
  const extraInProgressCount = $derived(
    inProgressEntries.length > 1 ? inProgressEntries.length - 1 : 0,
  );
  const blockedCount = $derived(
    plan.entries.filter((e) => (e.status as string) === "blocked").length,
  );

  const stripState = $derived.by<PlanStripState | null>(() => {
    if (plan.entries.length === 0) return null;

    const inProgress =
      plan.inProgressEntry ??
      inProgressEntries[0] ??
      null;
    const firstPending =
      plan.entries.find((e) => e.status === "pending") ?? null;
    const firstBlocked =
      plan.entries.find((e) => (e.status as string) === "blocked") ?? null;

    if (isOffline) {
      const target = inProgress ?? firstPending ?? firstBlocked;
      if (!target) return null;
      return {
        label: "До обрыва связи",
        tone: "wait",
        text: target.text,
      };
    }

    if (inProgress) {
      return {
        label: "Сейчас",
        tone: "run",
        text: inProgress.text,
      };
    }

    if (firstPending) {
      return {
        label: "Далее",
        tone: "idle",
        text: firstPending.text,
      };
    }

    if (firstBlocked) {
      return {
        label: "Заблокировано",
        tone: "wait",
        text: firstBlocked.text,
      };
    }

    return null;
  });
</script>

{#if stripState}
  <div class="zavod-column-track shrink-0 pt-1.5 pb-1">
    <div
      data-testid="feed-plan-strip"
      data-tone={stripState.tone}
      data-previous-turn={plan.isFromPreviousTurn ? "true" : "false"}
      class="zavod-column-shell flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-[0.8125rem] leading-[1.1875rem] sm:flex-nowrap"
    >
      <div class="flex shrink-0 items-baseline gap-x-1.5">
        {#if plan.explanation}
          <span class="shrink-0 font-semibold text-text-primary">
            {plan.explanation}
          </span>
        {/if}
        <span
          data-testid="feed-plan-counter"
          class="shrink-0 tabular-nums text-xs text-text-muted"
        >
          {plan.closedCount}/{plan.totalCount}
        </span>
        {#if blockedCount > 0}
          <span
            data-testid="feed-plan-blocked-count"
            class="shrink-0 tabular-nums text-xs text-status-warning-text"
          >
            · Заблокировано {blockedCount}
          </span>
        {/if}
      </div>

      <div class="flex min-w-0 flex-1 items-baseline gap-1.5">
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
          class="min-w-0 truncate text-text-primary"
        >
          {stripState.text}
        </span>
        {#if extraInProgressCount > 0}
          <span
            data-testid="feed-plan-extra-active"
            class="shrink-0 rounded-full border border-status-running-border bg-status-running-soft px-1.5 text-[0.6875rem] font-medium tabular-nums text-status-running-text"
          >
            +{extraInProgressCount}
          </span>
        {/if}
      </div>
    </div>
  </div>
{/if}
