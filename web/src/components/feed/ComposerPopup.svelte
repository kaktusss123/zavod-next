<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick } from "svelte";
  import type { ComposerPopupItem } from "../../lib/composerTriggers.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    listId: string;
    title: string;
    items: readonly ComposerPopupItem[];
    activeIndex: number;
    anchorEl: HTMLElement | null;
    emptyText?: string;
    footerNote?: string;
    isPhone?: boolean;
    ignoreOutsideEl?: HTMLElement | null;
    textareaEl?: HTMLElement | null;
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
    anchorEl,
    emptyText = "Ничего не найдено",
    footerNote,
    isPhone = false,
    ignoreOutsideEl = null,
    textareaEl = null,
    onSelect,
    onHoverIndex,
    onClose,
  }: Props = $props();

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

  function handleOpenChange(next: boolean): void {
    if (!next && open) {
      onClose();
    }
  }

  function handleInteractOutside(event: PointerEvent): void {
    const target = event.target;
    if (
      target instanceof Node &&
      (ignoreOutsideEl?.contains(target) || textareaEl?.contains(target))
    ) {
      event.preventDefault();
    }
  }
</script>

<Popover.Root {open} onOpenChange={handleOpenChange}>
  <Popover.Portal>
    <Popover.Content
      customAnchor={anchorEl}
      side="top"
      align="start"
      sideOffset={8}
      collisionPadding={8}
      avoidCollisions={true}
      sticky="always"
      updatePositionStrategy="always"
      trapFocus={false}
      preventScroll={false}
      onOpenAutoFocus={(e) => e.preventDefault()}
      onCloseAutoFocus={(e) => e.preventDefault()}
      onEscapeKeydown={(e) => {
        e.preventDefault();
        onClose();
      }}
      onInteractOutside={handleInteractOutside}
      data-testid="composer-suggestion-popup"
      style="z-index: var(--zavod-z-menu);"
      class="z-[var(--zavod-z-menu)] flex w-[min(420px,calc(100vw-16px))] max-h-[min(320px,var(--bits-popover-content-available-height,calc(100dvh-24px)))] flex-col overflow-hidden rounded-[13px] border border-[#383838] bg-[#151515] p-[5px] text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
    >
      <div class="flex shrink-0 items-center justify-between gap-2 border-b border-[#333333] px-2.5 py-1.5 text-[12px] font-medium text-[#bfbfbf]">
        <span>{title}</span>
        <span class="hidden text-[11px] font-normal text-[#aaaaaa] sm:inline">
          ↑↓ · Tab/Enter · Esc
        </span>
      </div>

      {#if items.length === 0}
        <div class="px-2.5 py-2 text-[13px] text-[#aaaaaa]">
          {emptyText}
        </div>
      {:else}
        <div
          id={listId}
          role="listbox"
          aria-label={title}
          class="mt-1 min-h-0 flex-1 space-y-0.5 overflow-y-auto overscroll-contain"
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
              data-command-id={item.commandId}
              onpointerenter={() => {
                if (!item.disabled) onHoverIndex(index);
              }}
              onmousedown={(e) => {
                // Keep textarea focus when clicking an option from @ or / trigger.
                e.preventDefault();
              }}
              onclick={() => {
                if (!item.disabled) onSelect(item);
              }}
              class="flex w-full items-start gap-2.5 rounded-[8px] px-[10px] py-[8px] text-left transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {isPhone
                ? 'min-h-[44px]'
                : ''} {active ? 'bg-[#282828] text-[#eeeeee]' : 'text-[#eeeeee] hover:bg-[#313131]'}"
            >
              <Icon
                name={item.icon}
                size={16}
                class="mt-0.5 shrink-0 {active ? 'text-[#eeeeee]' : 'text-[#cccccc]'}"
              />
              <span class="min-w-0 flex-1">
                <span class="flex items-center justify-between gap-2">
                  <span class="truncate text-[14px] leading-[19px] font-medium text-[#ededed]">
                    {item.label}
                  </span>
                  {#if item.badge}
                    <span class="shrink-0 rounded bg-[#232323] px-1.5 py-0.5 text-[11px] text-[#aaaaaa]">
                      {item.badge}
                    </span>
                  {/if}
                </span>
                {#if item.disabled && item.disabledReason}
                  <span
                    id={reasonId}
                    class="block text-[12px] leading-[16px] text-[#efb17e]"
                  >
                    {item.disabledReason}
                  </span>
                {:else if item.detail}
                  <span class="block break-words text-[12px] leading-[16px] text-[#aaaaaa]">
                    {item.detail}
                  </span>
                {/if}
              </span>
            </button>
          {/each}
        </div>
      {/if}

      {#if footerNote}
        <div class="mt-1 shrink-0 border-t border-[#333333] px-2.5 pt-1.5 pb-1 text-[12px] leading-snug text-[#bfbfbf]">
          {footerNote}
        </div>
      {/if}
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>
