<script lang="ts">
  import { Dialog } from "bits-ui";
  import { Delete, Search, WifiOff, X } from "lucide-svelte";
  import { tick } from "svelte";
  import { getExecutorAccentClass } from "../../lib/executors.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    splitHighlightSegments,
    type PaletteItem,
    type SearchPaletteResult,
  } from "../../lib/searchPalette.js";
  import type { SessionSearchArea } from "../../lib/sessionSearch.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";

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

  const uid = $props.id();
  const listboxId = `${uid}-palette-listbox`;
  const filesGroupHeadingId = `${uid}-palette-files-heading`;
  const settingsGroupHeadingId = `${uid}-palette-settings-heading`;

  let inputEl = $state<HTMLInputElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);

  const clampedIndex = $derived(
    result.items.length === 0
      ? -1
      : Math.max(0, Math.min(selectedIndex, result.items.length - 1)),
  );

  const activeOptionId = $derived(
    clampedIndex >= 0 ? `${uid}-palette-opt-${clampedIndex}` : undefined,
  );

  interface IndexedPaletteEntry<T extends PaletteItem = PaletteItem> {
    readonly index: number;
    readonly item: T;
  }

  const groupedItems = $derived.by(() => {
    const sessions: IndexedPaletteEntry<Extract<PaletteItem, { kind: "session" }>>[] = [];
    const files: IndexedPaletteEntry<Extract<PaletteItem, { kind: "file" }>>[] = [];
    const settings: IndexedPaletteEntry<Extract<PaletteItem, { kind: "setting" }>>[] = [];

    result.items.forEach((item, index) => {
      if (item.kind === "session") {
        sessions.push({ index, item });
      } else if (item.kind === "file") {
        files.push({ index, item });
      } else {
        settings.push({ index, item });
      }
    });

    return { sessions, files, settings };
  });

  const showStatusStrip = $derived(
    Boolean(result.activeNodeFilterName) ||
      result.offlineNodes.length > 0 ||
      Boolean(result.wsDisconnected),
  );

  function optionId(index: number): string {
    return `${uid}-palette-opt-${index}`;
  }

  function sessionTileClass(
    item: Extract<PaletteItem, { kind: "session" }>,
  ): string {
    if (item.offline || item.archived) {
      return "bg-white/[0.05] text-text-muted";
    }
    switch (item.tone) {
      case "running":
        return "bg-[#14261f] text-[#4fd69c]";
      case "result":
        return "bg-[#132030] text-[#73b7ff]";
      case "attention":
        return "bg-[#292112] text-[#ffc658]";
      case "error":
        return "bg-[#2a1616] text-[#ff766e]";
      case "calm":
        return `bg-white/[0.06] ${getExecutorAccentClass(item.harness)}`;
    }
  }

  function phraseAreaPrefix(area: SessionSearchArea): string {
    switch (area) {
      case "assistant":
        return "Агент";
      case "user":
        return "Вы";
      case "tool_output":
        return "Вывод";
      case "tool_summary":
        return "Команда";
      case "thinking":
        return "Мысли";
    }
  }

  function shouldShowInlineMatchReason(
    item: Extract<PaletteItem, { kind: "session" }>,
  ): boolean {
    if (!item.matchReason || item.phraseJump) return false;
    if (item.matchReason === "Название" || item.matchReason === "Недавняя") {
      return false;
    }
    return true;
  }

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

{#snippet highlighted(text: string)}
  {#each splitHighlightSegments(text, query) as segment, segIdx (segIdx)}
    {#if segment.match}
      <mark class="rounded-[3px] bg-[#254436] px-0.5 text-[#d8f5e5]">{segment.text}</mark>
    {:else}
      {segment.text}
    {/if}
  {/each}
{/snippet}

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
      class="fixed inset-0 bg-black/60 backdrop-blur-[2px]"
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
      class="fixed top-[min(12vh,88px)] left-1/2 flex max-h-[min(78dvh,580px)] w-[min(92vw,600px)] -translate-x-1/2 flex-col overflow-hidden rounded-2xl border border-white/10 bg-[#141413]/95 backdrop-blur-md shadow-2xl"
    >
      <Dialog.Title class="sr-only">Общий поиск и команды</Dialog.Title>

      <!-- Clean borderless search header matching palette.png -->
      <div class="flex items-center gap-2.5 border-b border-white/[0.07] px-4 py-3">
        <Search class="h-4 w-4 shrink-0 text-text-muted" />
        <input
          bind:this={inputEl}
          type="text"
          role="combobox"
          aria-expanded="true"
          aria-autocomplete="list"
          aria-controls={listboxId}
          aria-activedescendant={activeOptionId}
          data-testid="command-palette-input"
          aria-label="Поиск задач, сообщений, файлов и настроек"
          value={query}
          oninput={(event) => {
            onQueryChange(event.currentTarget.value);
            onSelectedIndexChange(0);
          }}
          onkeydown={handleKeydown}
          placeholder="Найти разговор, файл или настройку..."
          class="min-w-0 flex-1 bg-transparent py-0.5 text-[15px] leading-[22px] text-text-primary placeholder:text-text-faint focus:outline-none"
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
            class="inline-flex items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-white/[0.07] hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
          >
            <Delete class="h-4 w-4" />
          </button>
        {/if}
        <Dialog.Close
          aria-label="Закрыть палитру"
          class="inline-flex items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-white/[0.07] hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
        >
          <X class="h-4 w-4" />
        </Dialog.Close>
      </div>

      <!-- Concise filter / offline indicator ONLY when active -->
      {#if showStatusStrip}
        <div
          data-testid="command-palette-filters"
          class="flex flex-wrap items-center gap-2 border-b border-white/[0.07] bg-white/[0.02] px-4 py-1.5 text-[11px]"
        >
          {#if result.activeNodeFilterName}
            <button
              type="button"
              data-testid="command-palette-remove-node-filter"
              onclick={onClearNodeFilter}
              class="inline-flex items-center gap-1 rounded-full border border-[#2c4f3d] bg-[#14231c] px-2.5 py-0.5 text-[#9de0bf] transition-colors hover:border-[#3d6f56] cursor-pointer {isPhone
                ? 'min-h-[44px] px-3'
                : '[@media(pointer:coarse)]:min-h-[44px]'}"
            >
              <span>Узел: {result.activeNodeFilterName}</span>
              <X class="h-3 w-3" />
            </button>
          {/if}
          {#if result.wsDisconnected}
            <span
              data-testid="command-palette-offline-indicator"
              class="inline-flex items-center gap-1 text-status-warning"
            >
              <WifiOff class="h-3 w-3" />
              Нет связи с сервером
            </span>
          {:else if result.offlineNodes.length > 0}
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
        id={listboxId}
        data-testid="command-palette-list"
        role="listbox"
        aria-label="Результаты поиска"
        onscroll={() => {
          if (listEl) onScrollTopChange?.(listEl.scrollTop);
        }}
        class="min-h-0 flex-1 overflow-y-auto overscroll-contain p-2"
      >
        {#if result.items.length === 0}
          <div
            data-testid="command-palette-empty"
            class="px-4 py-10 text-center text-[13px] text-text-muted"
          >
            Ничего не найдено
          </div>
        {:else}
          <!-- Session results -->
          {#if groupedItems.sessions.length > 0}
            <div role="group" aria-label="Разговоры" class="space-y-0.5">
              {#each groupedItems.sessions as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="session"
                  data-testid="command-palette-item"
                  class="rounded-xl transition-colors {active
                    ? 'bg-white/[0.06] ring-1 ring-inset ring-white/[0.09]'
                    : 'hover:bg-white/[0.035]'}"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    onmouseenter={() => onSelectedIndexChange(idx)}
                    class="flex w-full items-start gap-3 px-3 py-2.5 text-left cursor-pointer {isPhone
                      ? 'min-h-[44px]'
                      : '[@media(pointer:coarse)]:min-h-[44px]'}"
                  >
                    <span
                      class="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-lg {sessionTileClass(
                        item,
                      )}"
                    >
                      <ExecutorIcon harness={item.harness} size={15} />
                    </span>

                    <div class="min-w-0 flex-1">
                      <div class="flex items-center gap-2">
                        <span class="min-w-0 truncate text-[14px] font-medium leading-[20px] text-text-primary">
                          {@render highlighted(item.title)}
                        </span>
                        {#if item.archived}
                          <span class="inline-flex shrink-0 items-center gap-1 rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-text-muted">
                            <Icon name="archive" size={10} />
                            Архив
                          </span>
                        {/if}
                        {#if item.offline}
                          <span class="shrink-0 rounded bg-status-warning-soft px-1.5 py-0.5 text-[10px] text-status-warning">
                            Офлайн
                          </span>
                        {/if}
                      </div>

                      <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-[12px] leading-[17px] text-text-muted">
                        <Icon
                          name={item.isLocalNode ? "laptop" : "server"}
                          size={12}
                          class="text-text-faint"
                        />
                        <span class="truncate">{@render highlighted(item.nodeLabel)}</span>
                        {#if item.projectLabel}
                          <span aria-hidden="true" class="text-text-faint">·</span>
                          <span class="truncate">{@render highlighted(item.projectLabel)}</span>
                        {/if}
                        {#if item.disambiguator}
                          <span aria-hidden="true" class="text-text-faint">·</span>
                          <span class="truncate font-mono text-[11px] text-text-faint">
                            {item.disambiguator}
                          </span>
                        {/if}
                      </div>

                      {#if shouldShowInlineMatchReason(item) && item.matchReason}
                        <div class="mt-1 truncate text-[12px] leading-[17px] text-text-secondary">
                          {@render highlighted(item.matchReason)}
                        </div>
                      {/if}
                    </div>

                    {#if item.activityBars.kind === "active"}
                      <span
                        data-testid="palette-activity-bars"
                        aria-label={item.activityBars.label}
                        class="mt-1.5 inline-flex shrink-0 items-center gap-[2.5px]"
                      >
                        {#each Array.from({ length: item.activityBars.count }, (_, barIdx) => barIdx) as barIdx (barIdx)}
                          <span class="h-[11px] w-[2.5px] rounded-full bg-[#4fd69c]"></span>
                        {/each}
                      </span>
                    {:else if item.activityBars.kind === "error"}
                      <span
                        data-testid="palette-activity-bars"
                        aria-label={item.activityBars.label}
                        class="mt-1.5 inline-flex shrink-0 items-center"
                      >
                        <span class="h-[11px] w-[2.5px] rounded-full bg-status-danger"></span>
                      </span>
                    {/if}
                  </button>

                  {#if item.phraseJump}
                    <div class="flex items-center justify-between gap-3 pl-[52px] pr-3 pb-2.5">
                      <div class="min-w-0 flex-1 border-l border-white/15 pl-3 text-[12px] leading-[17px] text-text-secondary line-clamp-2">
                        <span class="text-text-muted">{phraseAreaPrefix(item.phraseJump.area)} · </span>
                        {@render highlighted(item.phraseJump.snippet)}
                      </div>
                      <button
                        type="button"
                        data-testid="command-palette-phrase-btn"
                        onclick={(event) => {
                          event.stopPropagation();
                          onJumpToPhrase(item);
                        }}
                        class="shrink-0 rounded-lg border border-[#2c4f3d] bg-[#14231c] px-3 py-1.5 text-xs font-medium text-[#9de0bf] transition-colors hover:border-[#3d6f56] hover:bg-[#192e24] cursor-pointer {isPhone
                          ? 'min-h-[44px]'
                          : '[@media(pointer:coarse)]:min-h-[44px]'}"
                      >
                        К фразе
                      </button>
                    </div>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}

          <!-- File results -->
          {#if groupedItems.files.length > 0}
            <div
              role="group"
              aria-labelledby={filesGroupHeadingId}
              class="{groupedItems.sessions.length > 0
                ? 'mt-2 border-t border-white/[0.07] pt-2'
                : ''} space-y-0.5"
            >
              <div
                id={filesGroupHeadingId}
                role="presentation"
                class="px-3 pb-1 text-[11px] font-normal text-text-muted"
              >
                Файлы
              </div>
              {#each groupedItems.files as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="file"
                  data-testid="command-palette-item"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    onmouseenter={() => onSelectedIndexChange(idx)}
                    class="flex w-full items-center gap-3 rounded-xl px-3 py-2 text-left transition-colors cursor-pointer {active
                      ? 'bg-white/[0.06] text-text-primary'
                      : 'text-text-secondary hover:bg-white/[0.035] hover:text-text-primary'} {isPhone
                      ? 'min-h-[44px]'
                      : '[@media(pointer:coarse)]:min-h-[44px]'}"
                  >
                    <Icon name="file-code" size={15} class="text-text-muted" />
                    <div class="min-w-0 flex-1">
                      <div class="truncate font-mono text-[13px] text-text-primary">
                        {@render highlighted(item.relativePath)}
                      </div>
                      <div class="truncate text-[11px] text-text-muted">
                        {item.projectName}
                        {#if item.oldPath && item.oldPath !== item.relativePath}
                          <span class="font-mono"> ← {item.oldPath}</span>
                        {/if}
                      </div>
                    </div>
                  </button>
                </div>
              {/each}
            </div>
          {/if}

          <!-- Settings section matching palette.png -->
          {#if groupedItems.settings.length > 0}
            <div
              role="group"
              aria-labelledby={settingsGroupHeadingId}
              class="{groupedItems.sessions.length > 0 || groupedItems.files.length > 0
                ? 'mt-2 border-t border-white/[0.07] pt-2'
                : ''} space-y-0.5"
            >
              <div
                id={settingsGroupHeadingId}
                role="presentation"
                class="px-3 pb-1 text-[11px] font-normal text-text-muted"
              >
                Настройки
              </div>
              {#each groupedItems.settings as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="setting"
                  data-testid="command-palette-item"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    onmouseenter={() => onSelectedIndexChange(idx)}
                    class="flex w-full items-center gap-3 rounded-xl px-3 py-2 text-left transition-colors cursor-pointer {active
                      ? 'bg-white/[0.06] text-text-primary'
                      : 'text-text-secondary hover:bg-white/[0.035] hover:text-text-primary'} {isPhone
                      ? 'min-h-[44px]'
                      : '[@media(pointer:coarse)]:min-h-[44px]'}"
                  >
                    <Icon name={item.icon} size={15} class="text-text-muted" />
                    <span class="min-w-0 flex-1 truncate text-[13px] leading-[20px] text-text-primary">
                      {@render highlighted(item.label)}
                    </span>
                  </button>
                </div>
              {/each}
            </div>
          {/if}
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
