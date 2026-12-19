<script lang="ts">
  import type { Capabilities } from "../../gen/client.js";
  import {
    formatExecutorLabel,
    formatTransitionModel,
    presentString,
    type TurnSettingsTransition,
  } from "../../lib/executionSettings.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    transition: TurnSettingsTransition;
    capabilities?: readonly Capabilities[];
    handoffStrategy?: string;
  }

  let { transition, capabilities, handoffStrategy }: Props = $props();

  const fromExecutorLabel = $derived(formatExecutorLabel(transition.from.harness));
  const toExecutorLabel = $derived(formatExecutorLabel(transition.to.harness));
  const providerChanged = $derived(
    transition.from.provider !== undefined &&
      transition.to.provider !== undefined &&
      transition.from.provider !== transition.to.provider,
  );
  const fromModel = $derived(
    formatTransitionModel(transition.from, capabilities, providerChanged),
  );
  const toModel = $derived(
    formatTransitionModel(transition.to, capabilities, providerChanged),
  );
  const fromThinking = $derived(presentString(transition.from.thinkingLevel));
  const toThinking = $derived(presentString(transition.to.thinkingLevel));

  function formatAccessibleSide(
    harness: string,
    model: string | null,
    thinking: string | undefined,
  ): string {
    const parts = [harness];
    if (model) parts.push(model);
    if (thinking) parts.push(`· ${thinking}`);
    return parts.join(" ");
  }

  const accessibleLabel = $derived(
    `Смена параметров: ${formatAccessibleSide(transition.from.harness, fromModel, fromThinking)} → ${formatAccessibleSide(transition.to.harness, toModel, toThinking)}`,
  );
</script>

<div
  role="separator"
  aria-label={accessibleLabel}
  data-testid="turn-settings-divider"
  data-handoff-strategy={handoffStrategy}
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
      {#if fromModel || fromThinking}
        <span
          data-transition-label="from"
          class="min-w-0 break-words [overflow-wrap:anywhere]"
        >
          {#if fromModel && fromThinking}{fromModel} <span class="text-text-muted">· {fromThinking}</span>{:else if fromModel}{fromModel}{:else}{fromThinking}{/if}
        </span>
      {/if}
    </span>

    <span aria-hidden="true" class="inline-flex shrink-0 items-center text-text-muted">
      <Icon name="arrow-right" size={13} strokeWidth={1.5} />
    </span>

    <span
      data-transition-side="to"
      class="inline-flex min-w-0 max-w-full items-center gap-1.5 text-text-primary/90"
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
      {#if toModel || toThinking}
        <span
          data-transition-label="to"
          class="min-w-0 break-words [overflow-wrap:anywhere]"
        >
          {#if toModel && toThinking}{toModel} <span class="text-text-muted">· {toThinking}</span>{:else if toModel}{toModel}{:else}{toThinking}{/if}
        </span>
      {/if}
    </span>
  </span>

  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
</div>
