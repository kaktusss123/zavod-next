<script lang="ts">
  import { Tooltip as BitsTooltip } from "bits-ui";
  import type { Snippet } from "svelte";
  import { isTooltipFocusSuppressed } from "../../lib/focus.js";

  type Placement = "top" | "bottom" | "left" | "right";

  interface Props {
    text: string;
    detail?: string;
    shortcut?: string;
    placement?: Placement;
    disabled?: boolean;
    class?: string;
    children: Snippet;
  }

  let {
    text,
    detail,
    shortcut,
    placement = "bottom",
    disabled = false,
    class: className = "",
    children,
  }: Props = $props();

  let open = $state(false);
  let effectiveDisabled = $derived(disabled || !text.trim());

  function handleOpenChange(next: boolean): void {
    if (next && isTooltipFocusSuppressed(document.activeElement)) {
      open = false;
      return;
    }
    open = next;
  }

  function forwardFocusIn(event: FocusEvent, handler: unknown): void {
    if (
      isTooltipFocusSuppressed(event.target) ||
      isTooltipFocusSuppressed(document.activeElement)
    ) {
      return;
    }
    if (typeof handler === "function") {
      (handler as (e: FocusEvent) => void)(event);
    }
  }

  function forwardFocusOut(event: FocusEvent, handler: unknown): void {
    const currentTarget = event.currentTarget as HTMLElement | null;
    const relatedTarget = event.relatedTarget as Node | null;
    if (currentTarget && relatedTarget && currentTarget.contains(relatedTarget)) {
      return;
    }
    if (typeof handler === "function") {
      (handler as (e: FocusEvent) => void)(event);
    }
  }

  function mergeWrapperStyle(style: unknown): string {
    const base = typeof style === "string" ? style.trim() : "";
    if (!base) return "z-index: var(--zavod-z-tooltip);";
    return base.endsWith(";")
      ? `${base} z-index: var(--zavod-z-tooltip);`
      : `${base}; z-index: var(--zavod-z-tooltip);`;
  }
</script>

{#if effectiveDisabled}
  <span class="inline-flex {className}">{@render children()}</span>
{:else}
  <BitsTooltip.Provider delayDuration={120} disableHoverableContent={false}>
    <BitsTooltip.Root bind:open onOpenChange={handleOpenChange}>
      <BitsTooltip.Trigger>
        {#snippet child({ props })}
          {@const {
            type: _type,
            tabindex: _tabindex,
            onfocus: triggerOnFocus,
            onblur: triggerOnBlur,
            ...triggerProps
          } = props}
          <span
            {...triggerProps}
            onfocusin={(e) => forwardFocusIn(e, triggerOnFocus)}
            onfocusout={(e) => forwardFocusOut(e, triggerOnBlur)}
            class="inline-flex {className}"
          >
            {@render children()}
          </span>
        {/snippet}
      </BitsTooltip.Trigger>
      <BitsTooltip.Portal>
        <BitsTooltip.Content
          side={placement}
          sideOffset={6}
          collisionPadding={8}
          avoidCollisions={true}
          role="tooltip"
          style="z-index: var(--zavod-z-tooltip);"
          class="relative z-[var(--zavod-z-tooltip)] max-w-[260px] rounded-md border border-border-default bg-bg-elevated px-2.5 py-1.5 text-xs leading-snug text-text-primary shadow-lg"
        >
          {#snippet child({ wrapperProps, props })}
            <div
              {...wrapperProps}
              style={mergeWrapperStyle(wrapperProps.style)}
            >
              <div {...props}>
                <div class="flex items-center gap-2">
                  <span class="break-words">{text}</span>
                  {#if shortcut}
                    <kbd class="shrink-0 rounded border border-border-subtle bg-bg-panel px-1 py-0.5 font-mono text-[10px] text-text-secondary">
                      {shortcut}
                    </kbd>
                  {/if}
                </div>
                {#if detail}
                  <p class="mt-0.5 break-words text-[11px] text-text-secondary">{detail}</p>
                {/if}
              </div>
            </div>
          {/snippet}
        </BitsTooltip.Content>
      </BitsTooltip.Portal>
    </BitsTooltip.Root>
  </BitsTooltip.Provider>
{/if}
