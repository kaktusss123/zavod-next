<script lang="ts">
  import type { IconName } from "../../lib/icons.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    icon: IconName;
    label: string;
    active: boolean;
    isPhone?: boolean;
    testId?: string;
    warningDotTitle?: string | null;
    accentDotTitle?: string | null;
    onclick: () => void;
  }

  let {
    icon,
    label,
    active,
    isPhone = false,
    testId,
    warningDotTitle = null,
    accentDotTitle = null,
    onclick,
  }: Props = $props();

  const statusTooltip = $derived(warningDotTitle || accentDotTitle || null);
</script>

{#snippet navButton()}
  <button
    type="button"
    data-testid={testId}
    aria-current={active ? "page" : undefined}
    {onclick}
    class="flex w-full items-center justify-between gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring {isPhone
      ? 'min-h-[44px]'
      : ''} {active
      ? 'bg-bg-active font-medium text-text-primary'
      : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
  >
    <span class="flex min-w-0 items-center gap-2">
      <Icon
        name={icon}
        size={15}
        class="shrink-0 {active ? 'text-text-primary' : 'text-text-muted'}"
      />
      <span class="truncate">{label}</span>
    </span>
    {#if warningDotTitle}
      <span
        data-testid={testId ? `${testId}-warning-dot` : undefined}
        class="inline-flex h-2 w-2 shrink-0 rounded-full bg-status-warning"
      >
        <span class="sr-only">{warningDotTitle}</span>
      </span>
    {:else if accentDotTitle}
      <span
        data-testid={testId ? `${testId}-accent-dot` : undefined}
        class="inline-flex h-2 w-2 shrink-0 rounded-full bg-accent"
      >
        <span class="sr-only">{accentDotTitle}</span>
      </span>
    {/if}
  </button>
{/snippet}

{#if statusTooltip}
  <Tooltip text={statusTooltip} placement="right" class="block w-full">
    {@render navButton()}
  </Tooltip>
{:else}
  {@render navButton()}
{/if}
