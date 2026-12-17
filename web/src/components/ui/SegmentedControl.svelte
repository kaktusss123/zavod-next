<script module lang="ts">
  export interface SegmentedOption<V extends string = string> {
    readonly value: V;
    readonly label: string;
    readonly meta?: string;
    readonly description?: string;
    readonly tone?: "default" | "amber";
    readonly disabled?: boolean;
    readonly testId?: string;
    readonly dataAttrs?: Readonly<Record<string, string | undefined>>;
  }
</script>

<script lang="ts" generics="T extends string">
  import type { Snippet } from "svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    options: readonly SegmentedOption<T>[];
    value: T | null | undefined;
    ariaLabel: string;
    disabled?: boolean;
    isPhone?: boolean;
    layout?: "equal" | "inline";
    maxColumns?: number;
    testId?: string;
    class?: string;
    attemptedValue?: T | null;
    attemptedUncertain?: boolean;
    optionContent?: Snippet<[SegmentedOption<T>, number, boolean]>;
    onChange: (value: T) => void;
  }

  let {
    options,
    value,
    ariaLabel,
    disabled = false,
    isPhone = false,
    layout = "inline",
    maxColumns,
    testId,
    class: className = "",
    attemptedValue = null,
    attemptedUncertain = false,
    optionContent,
    onChange,
  }: Props = $props();

  const activeIdx = $derived(options.findIndex((o) => o.value === value));

  function firstEnabledIdx(): number {
    return options.findIndex((o) => !o.disabled);
  }

  function handleKeydown(event: KeyboardEvent, currentIdx: number): void {
    const count = options.length;
    if (count === 0 || disabled) return;
    let step = 0;
    let start = currentIdx;
    if (event.key === "ArrowRight" || event.key === "ArrowDown") {
      step = 1;
    } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
      step = -1;
    } else if (event.key === "Home") {
      step = 1;
      start = -1;
    } else if (event.key === "End") {
      step = -1;
      start = count;
    } else {
      return;
    }
    event.preventDefault();
    for (let i = 1; i <= count; i++) {
      const candidateIdx = (start + step * i + count * 2) % count;
      const candidate = options[candidateIdx];
      if (!candidate || candidate.disabled) continue;
      onChange(candidate.value);
      const group = (event.currentTarget as HTMLElement | null)?.closest('[role="radiogroup"]');
      const radios = group?.querySelectorAll<HTMLButtonElement>('[role="radio"]');
      radios?.[candidateIdx]?.focus();
      return;
    }
  }

  const gridCols = $derived(
    layout === "equal"
      ? `repeat(${Math.min(options.length, maxColumns ?? options.length)}, minmax(0, 1fr))`
      : undefined,
  );
</script>

<div
  role="radiogroup"
  aria-label={ariaLabel}
  data-testid={testId}
  class="{layout === 'equal'
    ? 'grid w-full'
    : 'inline-flex flex-wrap max-w-full'} gap-[2px] rounded-[0.5rem] border border-border-default bg-bg-field p-[2px] {className}"
  style:grid-template-columns={gridCols}
>
  {#each options as opt, idx (opt.value)}
    {@const active = opt.value === value}
    {@const optDisabled = disabled || Boolean(opt.disabled)}
    {@const focusable = active || (activeIdx === -1 && idx === firstEnabledIdx())}
    {@const attempted = attemptedValue === opt.value && !active}
    {@const elevated = opt.tone === "amber"}
    {@const btnClass = `inline-flex items-center justify-center gap-1.5 rounded-[0.375rem] border text-xs font-medium transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 ${
      layout === "equal" ? "w-full px-2" : "px-2.5"
    } ${isPhone ? "min-h-[40px]" : "h-[1.875rem]"} ${
      active
        ? elevated
          ? "border-[rgba(227,163,59,0.42)] bg-[rgba(227,163,59,0.14)] text-[#f3c169]"
          : "border-[rgba(240,236,224,0.18)] bg-[#22221f] text-white"
        : attempted
          ? attemptedUncertain
            ? "border-status-uncertain/45 bg-status-uncertain-soft/35 text-[#e5e5e5]"
            : "border-status-danger/45 bg-status-danger-soft/40 text-[#e5e5e5]"
          : "border-transparent bg-transparent text-text-muted hover:bg-[rgba(240,236,224,0.05)] hover:text-text-primary"
    }`}
    {#if opt.description}
      <Tooltip
        text={opt.label}
        detail={opt.description}
        placement="top"
        class={layout === "equal" ? "block min-w-0" : "inline-block"}
      >
        <button
          type="button"
          role="radio"
          aria-checked={active}
          tabindex={focusable ? 0 : -1}
          data-testid={opt.testId}
          aria-label={optionContent
            ? `${opt.label} — ${opt.description}`
            : undefined}
          disabled={optDisabled}
          onclick={() => onChange(opt.value)}
          onkeydown={(e) => handleKeydown(e, idx)}
          class={btnClass}
          {...(opt.dataAttrs ?? {})}
        >
          {#if optionContent}
            {@render optionContent(opt, idx, active)}
          {:else}
            <span class="truncate">{opt.label}</span>
            {#if opt.meta}
              <span class="font-mono text-[0.6875rem] text-text-faint">{opt.meta}</span>
            {/if}
          {/if}
        </button>
      </Tooltip>
    {:else}
      <button
        type="button"
        role="radio"
        aria-checked={active}
        tabindex={focusable ? 0 : -1}
        data-testid={opt.testId}
        aria-label={optionContent ? opt.label : undefined}
        disabled={optDisabled}
        onclick={() => onChange(opt.value)}
        onkeydown={(e) => handleKeydown(e, idx)}
        class={btnClass}
        {...(opt.dataAttrs ?? {})}
      >
        {#if optionContent}
          {@render optionContent(opt, idx, active)}
        {:else if opt.meta}
          <span class="truncate">{opt.label}</span>
          <span class="font-mono text-[0.6875rem] text-text-faint">{opt.meta}</span>
        {:else}
          <span class="truncate">{opt.label}</span>
        {/if}
      </button>
    {/if}
  {/each}
</div>
