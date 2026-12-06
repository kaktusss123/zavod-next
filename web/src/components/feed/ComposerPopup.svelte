<script lang="ts">
  import { tick } from "svelte";
  import type { ComposerPopupItem } from "../../lib/composerTriggers.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    listId: string;
    title: string;
    items: readonly ComposerPopupItem[];
    activeIndex: number;
    emptyText?: string;
    footerNote?: string;
    isPhone?: boolean;
    ignoreOutsideEl?: HTMLElement | null;
    onSelect: (item: ComposerPopupItem) => void;
    onHoverIndex: (index: number) => void;
    onClose: () => void;
  }

  let {
    open,
    listId,
    title,
    items,
    activeIndex,
    emptyText = "Ничего не найдено",
    footerNote,
    isPhone = false,
    ignoreOutsideEl = null,
    onSelect,
    onHoverIndex,
    onClose,
  }: Props = $props();

  let panelEl = $state<HTMLDivElement | null>(null);

  $effect(() => {
    if (!open || typeof document === "undefined") return;
    const onPointerDown = (event: PointerEvent): void => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (panelEl?.contains(target)) return;
      if (ignoreOutsideEl?.contains(target)) return;
      onClose();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
    };
  });

  $effect(() => {
    if (!open || activeIndex < 0 || activeIndex >= items.length) return;
    const idx = activeIndex;
    void tick().then(() => {
      const optionEl = document.getElementById(`${listId}-option-${idx}`);
      if (optionEl && typeof optionEl.scrollIntoView === "function") {
        optionEl.scrollIntoView({ block: "nearest" });
      }
    });
  });
</script>

{#if open}
  <div
    bind:this={panelEl}
    data-testid="composer-suggestion-popup"
    style="z-index: var(--zavod-z-menu);"
    class="absolute bottom-full left-0 mb-2 w-[min(420px,100%)] rounded-xl border border-border-default bg-bg-elevated p-1.5 shadow-xl"
  >
    <div class="flex items-center justify-between gap-2 px-2 py-1 text-[11px] font-medium text-text-muted">
      <span>{title}</span>
      <span class="hidden text-[10px] font-normal text-text-faint sm:inline">
        ↑↓ · Tab/Enter · Esc
      </span>
    </div>

    {#if items.length === 0}
      <div class="px-2 py-2 text-xs text-text-muted">
        {emptyText}
      </div>
    {:else}
      <div
        id={listId}
        role="listbox"
        aria-label={title}
        class="max-h-[min(260px,calc(100dvh-180px))] space-y-0.5 overflow-y-auto overscroll-contain"
      >
        {#each items as item, index (item.id)}
          {@const active = index === activeIndex}
          {@const reasonId =
            item.disabled && item.disabledReason
              ? `${listId}-option-${index}-reason`
              : undefined}
          <button
            id={`${listId}-option-${index}`}
            type="button"
            role="option"
            aria-selected={active}
            aria-disabled={item.disabled ? "true" : undefined}
            aria-describedby={reasonId}
            disabled={item.disabled}
            data-testid="composer-popup-item"
            data-item-kind={item.kind}
            onpointerenter={() => {
              if (!item.disabled) onHoverIndex(index);
            }}
            onmousedown={(e) => {
              // Keep textarea focus when clicking an option from @ trigger.
              e.preventDefault();
            }}
            onclick={() => {
              if (!item.disabled) onSelect(item);
            }}
            class="flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-left transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {isPhone
              ? 'min-h-[44px] py-2'
              : ''} {active ? 'bg-bg-active text-text-primary' : 'hover:bg-bg-hover'}"
          >
            <Icon
              name={item.icon}
              size={14}
              class="mt-0.5 shrink-0 {active ? 'text-text-primary' : 'text-text-secondary'}"
            />
            <span class="min-w-0 flex-1">
              <span class="flex items-center justify-between gap-2">
                <span class="truncate text-[13px] leading-[18px] font-medium text-text-primary">
                  {item.label}
                </span>
                {#if item.badge}
                  <span class="shrink-0 rounded bg-bg-surface px-1.5 py-0.5 text-[10px] text-text-muted">
                    {item.badge}
                  </span>
                {/if}
              </span>
              {#if item.disabled && item.disabledReason}
                <span
                  id={reasonId}
                  class="block text-[11px] leading-[15px] text-status-warning"
                >
                  {item.disabledReason}
                </span>
              {:else if item.detail}
                <span class="block break-all text-[11px] leading-[15px] text-text-muted">
                  {item.detail}
                </span>
              {/if}
            </span>
          </button>
        {/each}
      </div>
    {/if}

    {#if footerNote}
      <div class="mt-1 border-t border-border-subtle px-2 pt-1.5 pb-0.5 text-[11px] leading-snug text-text-muted">
        {footerNote}
      </div>
    {/if}
  </div>
{/if}
