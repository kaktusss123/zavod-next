<script lang="ts">
  import type { Snippet } from "svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    title: string;
    description?: string;
    fieldId?: string;
    highlighted?: boolean;
    modified?: boolean;
    resetLabel?: string;
    resetTestId?: string;
    onReset?: () => void;
    stacked?: boolean;
    isPhone?: boolean;
    badge?: Snippet;
    control?: Snippet;
    children?: Snippet;
  }

  let {
    title,
    description,
    fieldId,
    highlighted = false,
    modified = false,
    resetLabel,
    resetTestId,
    onReset,
    stacked = false,
    isPhone = false,
    badge,
    control,
    children,
  }: Props = $props();
</script>

<div
  data-setting-field={fieldId}
  class="px-4 py-3.5 {highlighted ? 'bg-accent-soft/20 ring-1 ring-inset ring-accent/60' : ''}"
>
  <div
    class={stacked
      ? "flex flex-col gap-3"
      : "flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between"}
  >
    <div class="min-w-0 flex-1">
      <div class="flex flex-wrap items-center gap-1.5">
        <span class="text-[0.8125rem] font-medium text-text-primary">{title}</span>
        {#if badge}
          {@render badge()}
        {/if}
        {#if modified && onReset}
          <Tooltip text="Вернуть по умолчанию" placement="top">
            <button
              type="button"
              data-testid={resetTestId}
              aria-label={resetLabel ?? `Сбросить «${title}» по умолчанию`}
              onclick={onReset}
              class="inline-flex items-center justify-center rounded-sm text-accent-text transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-5 w-5'}"
            >
              <Icon name="rotate-ccw" size={12} />
            </button>
          </Tooltip>
        {/if}
      </div>
      {#if description}
        <p class="mt-0.5 text-xs leading-relaxed text-text-muted [text-wrap:pretty]">
          {description}
        </p>
      {/if}
    </div>
    {#if control}
      <div class={stacked ? "w-full" : "shrink-0"}>
        {@render control()}
      </div>
    {/if}
  </div>
  {#if children}
    <div class="mt-3">
      {@render children()}
    </div>
  {/if}
</div>
