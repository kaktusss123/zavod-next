<script lang="ts">
  import { Dialog } from "bits-ui";
  import {
    Archive,
    FileCode,
    MessageSquare,
    Search,
    Settings,
    WifiOff,
    X,
  } from "lucide-svelte";
  import { tick } from "svelte";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type {
    PaletteItem,
    SearchPaletteResult,
  } from "../../lib/searchPalette.js";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    open: boolean;
    query: string;
    selectedIndex: number;
    result: SearchPaletteResult;
    isPhone?: boolean;
    selectQueryOnOpen?: boolean;
    onQueryChange: (next: string) => void;
    onSelectedIndexChange: (index: number) => void;
    onClearNodeFilter: () => void;
    onSelectItem: (item: PaletteItem) => void;
    onJumpToPhrase: (
      item: Extract<PaletteItem, { kind: "session" }>,
    ) => void;
    onScrollTopChange?: (scrollTop: number) => void;
    initialScrollTop?: number;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(),
    query,
    selectedIndex,
    result,
    isPhone = false,
    selectQueryOnOpen = false,
    onQueryChange,
    onSelectedIndexChange,
    onClearNodeFilter,
    onSelectItem,
    onJumpToPhrase,
    onScrollTopChange,
    initialScrollTop = 0,
    onClose,
    onAfterClose,
  }: Props = $props();

  let inputEl = $state<HTMLInputElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);

  const clampedIndex = $derived(
    result.items.length === 0
      ? -1
      : Math.max(0, Math.min(selectedIndex, result.items.length - 1)),
  );

  async function focusSearchInput(): Promise<void> {
    await tick();
    if (!open || !inputEl?.isConnected) return;
    restoreFocusWithoutTooltip(inputEl);
    if (selectQueryOnOpen && query.length > 0) {
      inputEl.select();
    }
    if (listEl && initialScrollTop > 0) {
      listEl.scrollTop = initialScrollTop;
    }
  }

  $effect(() => {
    const idx = clampedIndex;
    if (!open || !listEl || idx < 0) return;
    const row = listEl.querySelector<HTMLElement>(`[data-palette-index="${idx}"]`);
    row?.scrollIntoView?.({ block: "nearest" });
  });

  function handleKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    const total = result.items.length;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (total > 0) {
        onSelectedIndexChange((clampedIndex + 1) % total);
      }
      return;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (total > 0) {
        onSelectedIndexChange((clampedIndex - 1 + total) % total);
      }
      return;
    }
    if (event.key === "Enter") {
      if (clampedIndex >= 0 && clampedIndex < total) {
        event.preventDefault();
        onSelectItem(result.items[clampedIndex]!);
      }
    }
  }
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="command-palette-backdrop"
      style="z-index: calc(var(--zavod-z-modal) + 9);"
      class="fixed inset-0 bg-black/65 backdrop-blur-[1px]"
    />
    <Dialog.Content
      aria-describedby={undefined}
      data-testid="command-palette"
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusSearchInput();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: calc(var(--zavod-z-modal) + 10);"
      class="fixed top-[min(12vh,88px)] left-1/2 flex max-h-[min(76dvh,560px)] w-[min(620px,calc(100vw-16px))] -translate-x-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-panel shadow-2xl"
    >
      <Dialog.Title class="sr-only">Общий поиск и команды</Dialog.Title>

      <!-- Single search line without double border -->
      <div class="flex items-center gap-2 border-b border-border-subtle px-3.5 py-2.5">
        <Search class="h-4 w-4 shrink-0 text-text-muted" />
        <input
          bind:this={inputEl}
          type="text"
          data-testid="command-palette-input"
          aria-label="Поиск задач, сообщений, файлов и настроек"
          value={query}
          oninput={(event) => {
            onQueryChange(event.currentTarget.value);
            onSelectedIndexChange(0);
          }}
          onkeydown={handleKeydown}
          placeholder="Найти разговор, файл или настройку..."
          class="min-w-0 flex-1 bg-transparent py-1 text-sm text-text-primary placeholder:text-text-faint focus:outline-none"
        />
        {#if query}
          <button
            type="button"
            data-testid="command-palette-clear-btn"
            aria-label="Очистить запрос"
            onclick={() => {
              onQueryChange("");
              onSelectedIndexChange(0);
              inputEl?.focus();
            }}
            class="inline-flex items-center justify-center rounded-md text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        {/if}
        <Dialog.Close
          aria-label="Закрыть палитру"
          class="inline-flex items-center justify-center rounded-md text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
        >
          <X class="h-4 w-4" />
        </Dialog.Close>
      </div>

      <!-- Active filters & offline indicators -->
      {#if result.activeNodeFilterName || result.offlineNodes.length > 0}
        <div
          data-testid="command-palette-filters"
          class="flex flex-wrap items-center gap-1.5 border-b border-border-subtle/70 bg-bg-surface/40 px-3.5 py-1.5 text-[11px]"
        >
          {#if result.activeNodeFilterName}
            <button
              type="button"
              data-testid="command-palette-remove-node-filter"
              onclick={onClearNodeFilter}
              class="inline-flex items-center gap-1 rounded-full border border-accent/40 bg-accent-soft px-2 py-0.5 text-text-primary hover:bg-accent/20 cursor-pointer {isPhone
                ? 'min-h-[44px] px-3'
                : '[@media(pointer:coarse)]:min-h-[44px]'}"
            >
              <span>Узел: {result.activeNodeFilterName}</span>
              <X class="h-3 w-3" />
            </button>
          {/if}
          {#if result.offlineNodes.length > 0}
            <span
              data-testid="command-palette-offline-indicator"
              class="inline-flex items-center gap-1 text-status-warning"
            >
              <WifiOff class="h-3 w-3" />
              Недоступно узлов: {result.offlineNodes.length}
            </span>
          {/if}
        </div>
      {/if}

      <div
        bind:this={listEl}
        data-testid="command-palette-list"
        role="listbox"
        aria-label="Результаты поиска"
        onscroll={() => {
          if (listEl) onScrollTopChange?.(listEl.scrollTop);
        }}
        class="min-h-0 flex-1 overflow-y-auto overscroll-contain p-1.5 space-y-0.5"
      >
        {#if result.items.length === 0}
          <div
            data-testid="command-palette-empty"
            class="px-4 py-8 text-center text-xs text-text-muted"
          >
            Ничего не найдено в доступной выборке.
          </div>
        {:else}
          {#each result.items as item, idx (item.id)}
            {@const active = idx === clampedIndex}
            <div
              role="option"
              aria-selected={active}
              data-palette-index={idx}
              data-palette-kind={item.kind}
              data-testid="command-palette-item"
              class="flex items-center gap-2 rounded-lg px-2.5 py-2 text-left transition-colors {active
                ? 'bg-bg-active text-text-primary'
                : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
            >
              <button
                type="button"
                onclick={() => onSelectItem(item)}
                onmouseenter={() => onSelectedIndexChange(idx)}
                class="flex min-w-0 flex-1 items-start gap-2.5 text-left cursor-pointer {isPhone
                  ? 'min-h-[44px] py-1'
                  : '[@media(pointer:coarse)]:min-h-[44px]'}"
              >
                {#if item.kind === "session"}
                  {#if item.archived}
                    <Archive class="mt-0.5 h-4 w-4 shrink-0 text-text-muted" />
                  {:else}
                    <MessageSquare class="mt-0.5 h-4 w-4 shrink-0 text-accent" />
                  {/if}
                  <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-1.5">
                      <span class="truncate text-xs font-medium text-text-primary">
                        {item.title}
                      </span>
                      {#if item.archived}
                        <Badge tone="neutral">Архив</Badge>
                      {/if}
                      {#if item.offline}
                        <Badge tone="warning">Офлайн</Badge>
                      {/if}
                    </div>
                    <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-text-muted">
                      <span>{item.nodeLabel}</span>
                      {#if item.projectLabel}
                        <span>· {item.projectLabel}</span>
                      {/if}
                      {#if item.disambiguator}
                        <span class="font-mono text-[10px]">· {item.disambiguator}</span>
                      {/if}
                      {#if item.matchReason}
                        <span class="truncate text-text-secondary">· {item.matchReason}</span>
                      {/if}
                    </div>
                  </div>
                {:else if item.kind === "file"}
                  <FileCode class="mt-0.5 h-4 w-4 shrink-0 text-accent" />
                  <div class="min-w-0 flex-1">
                    <div class="truncate font-mono text-xs font-medium text-text-primary">
                      {item.relativePath}
                    </div>
                    <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-text-muted">
                      <span class="font-mono">{item.projectName}</span>
                      {#if item.oldPath && item.oldPath !== item.relativePath}
                        <span class="truncate font-mono">← {item.oldPath}</span>
                      {/if}
                    </div>
                  </div>
                {:else}
                  <Settings class="mt-0.5 h-4 w-4 shrink-0 text-text-muted" />
                  <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-1.5">
                      <span class="truncate text-xs font-medium text-text-primary">
                        {item.label}
                      </span>
                      <Badge tone="neutral">{item.scopeLabel}</Badge>
                    </div>
                    <div class="mt-0.5 truncate text-[11px] text-text-muted">
                      {item.description}
                    </div>
                  </div>
                {/if}
              </button>

              {#if item.kind === "session" && item.phraseJump}
                <button
                  type="button"
                  data-testid="command-palette-phrase-btn"
                  onclick={(event) => {
                    event.stopPropagation();
                    onJumpToPhrase(item);
                  }}
                  class="shrink-0 rounded-md border border-border-default bg-bg-surface px-2 py-1 text-[11px] font-medium text-accent transition-colors hover:border-accent hover:bg-bg-hover cursor-pointer {isPhone
                    ? 'min-h-[44px] px-3'
                    : '[@media(pointer:coarse)]:min-h-[44px]'}"
                >
                  К фразе
                </button>
              {/if}
            </div>
          {/each}
        {/if}
      </div>

      <div
        data-testid="command-palette-scope"
        class="border-t border-border-subtle bg-bg-surface/40 px-3.5 py-2 text-[11px] leading-snug text-text-muted"
      >
        {result.scopeNotice}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
