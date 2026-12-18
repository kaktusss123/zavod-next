<script lang="ts">
  import type { Snippet } from "svelte";

  interface Props {
    title: string;
    subtitle?: string;
    titleId?: string;
    fieldId?: string;
    highlighted?: boolean;
    overflowVisible?: boolean;
    testId?: string;
    cardClass?: string;
    action?: Snippet;
    children: Snippet;
  }

  let {
    title,
    subtitle,
    titleId,
    fieldId,
    highlighted = false,
    overflowVisible = false,
    testId,
    cardClass = "",
    action,
    children,
  }: Props = $props();
</script>

<section
  class="space-y-2.5"
  data-testid={testId}
  data-setting-field={fieldId}
>
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-baseline gap-2">
      <h3 id={titleId} class="text-[0.8125rem] font-medium text-text-secondary">
        {title}
      </h3>
      {#if subtitle}
        <span class="text-xs text-text-faint">{subtitle}</span>
      {/if}
    </div>
    {#if action}
      {@render action()}
    {/if}
  </div>

  <div
    class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-bg-surface {overflowVisible
      ? 'overflow-visible'
      : 'overflow-hidden'} {highlighted
      ? 'ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
      : ''} {cardClass}"
  >
    {@render children()}
  </div>
</section>
