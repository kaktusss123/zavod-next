<script lang="ts">
  import {
    formatExecutionModel,
    type TurnSettingsTransition,
  } from "../../lib/executionSettings.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  const EXECUTOR_LABELS: Readonly<Record<string, string>> = {
    codex: "Codex",
    agy: "agy",
    pi: "Pi",
    claude: "Claude",
  };

  function formatExecutorLabel(harness: string): string {
    const trimmed = harness.trim();
    const key = trimmed.toLowerCase();
    return Object.prototype.hasOwnProperty.call(EXECUTOR_LABELS, key)
      ? EXECUTOR_LABELS[key]
      : trimmed;
  }

  interface Props {
    transition: TurnSettingsTransition;
  }

  let { transition }: Props = $props();

  const fromExecutorLabel = $derived(formatExecutorLabel(transition.from.harness));
  const toExecutorLabel = $derived(formatExecutorLabel(transition.to.harness));
  const fromModel = $derived(
    formatExecutionModel(transition.from) ?? transition.from.modelId,
  );
  const toModel = $derived(
    formatExecutionModel(transition.to) ?? transition.to.modelId,
  );
  const accessibleLabel = $derived(
    `Смена параметров: ${transition.from.harness} ${fromModel} · ${transition.from.thinkingLevel} → ${transition.to.harness} ${toModel} · ${transition.to.thinkingLevel}`,
  );
</script>

<div
  role="separator"
  aria-label={accessibleLabel}
  data-testid="turn-settings-divider"
  class="flex w-full min-w-0 items-center gap-3.5 py-3 text-[0.8125rem] leading-[1.35] text-text-secondary"
>
  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>

  <span class="flex min-w-0 flex-wrap items-center justify-center gap-x-2 gap-y-1 text-center">
    <span
      data-transition-side="from"
      class="inline-flex min-w-0 max-w-full items-center gap-1.5"
    >
      <Tooltip text={fromExecutorLabel} placement="top">
        <span
          role="img"
          aria-label={transition.from.harness}
          class="inline-flex shrink-0 items-center"
        >
          <ExecutorIcon harness={transition.from.harness} size={16} />
        </span>
      </Tooltip>
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        {fromModel} · {transition.from.thinkingLevel}
      </span>
    </span>

    <span aria-hidden="true" class="inline-flex shrink-0 items-center text-text-muted">
      <Icon name="arrow-right" size={13} strokeWidth={1.5} />
    </span>

    <span
      data-transition-side="to"
      class="inline-flex min-w-0 max-w-full items-center gap-1.5"
    >
      <Tooltip text={toExecutorLabel} placement="top">
        <span
          role="img"
          aria-label={transition.to.harness}
          class="inline-flex shrink-0 items-center"
        >
          <ExecutorIcon harness={transition.to.harness} size={16} />
        </span>
      </Tooltip>
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        {toModel} · {transition.to.thinkingLevel}
      </span>
    </span>
  </span>

  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
</div>
