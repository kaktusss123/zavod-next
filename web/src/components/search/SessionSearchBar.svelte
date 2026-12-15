<script lang="ts">
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronUp from "lucide-svelte/icons/chevron-up";
  import Search from "lucide-svelte/icons/search";
  import Terminal from "lucide-svelte/icons/terminal";
  import X from "lucide-svelte/icons/x";
  import { tick } from "svelte";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";

  interface Props {
    open: boolean;
    query: string;
    includeTools: boolean;
    totalMatches: number;
    activeMatchIndex: number;
    isPhone?: boolean;
    onQueryChange: (next: string) => void;
    onToggleIncludeTools: () => void;
    onStepMatch: (delta: number) => void;
    onOpenGlobalSearch?: (query: string) => void;
    onClose: () => void;
  }

  let {
    open,
    query,
    includeTools,
    totalMatches,
    activeMatchIndex,
    isPhone = false,
    onQueryChange,
    onToggleIncludeTools,
    onStepMatch,
    onOpenGlobalSearch,
    onClose,
  }: Props = $props();

  let inputEl = $state<HTMLInputElement | null>(null);

  export async function focusInput(selectAll = true): Promise<void> {
    await tick();
    if (!inputEl?.isConnected) return;
    restoreFocusWithoutTooltip(inputEl);
    if (selectAll) {
      inputEl.select();
    }
  }

  $effect(() => {
    if (!open) return;
    void focusInput(true);
  });

  function handleKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onClose();
      return;
    }
    if (event.key === "Enter") {
      event.preventDefault();
      if (totalMatches > 0) {
        onStepMatch(event.shiftKey ? -1 : 1);
      }
    }
  }

  const counterLabel = $derived(
    query.length === 0
      ? ""
      : totalMatches > 0
        ? `${activeMatchIndex + 1} / ${totalMatches}`
        : "0",
  );
  const btnSize = $derived(
    isPhone
      ? "h-11 w-[2.5rem] min-h-[44px] min-w-[2.5rem]"
      : "h-8 w-8 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-[2.5rem]",
  );
</script>

{#if open}
  <div
    data-testid="session-search-bar"
    role="search"
    aria-label="Поиск в разговоре"
    class="find-bar-l zavod-column-track shrink-0 border-b border-[#30322f] bg-[#131513] text-[0.8125rem] leading-[1.125rem] text-[#dcdeda] transition-colors focus-within:border-b-[color-mix(in_srgb,#4fd69c_42%,transparent)]"
  >
    <div
      class="zavod-column-shell mx-auto flex flex-wrap items-center gap-[3px] {isPhone
        ? 'py-[2px]'
        : 'py-[0.25rem]'}"
    >
      <div class="group/find flex min-w-[10rem] flex-1 items-center gap-1.5">
        <span class="find-glass-l flex shrink-0 items-center text-[#858b84] transition-colors">
          <Search class="h-4 w-4" />
        </span>
        <input
          bind:this={inputEl}
          type="text"
          data-testid="session-search-input"
          aria-label="Поиск в разговоре"
          value={query}
          oninput={(event) => onQueryChange(event.currentTarget.value)}
          onkeydown={handleKeydown}
          placeholder="В разговоре"
          class="min-w-0 flex-1 border-0 bg-transparent px-[0.3125rem] py-[0.375rem] text-[#eeeeee] caret-[#4fd69c] placeholder:text-[#858b84] shadow-none focus:shadow-none focus:outline-none {isPhone
            ? 'min-h-[44px] text-[1rem] leading-[1.25rem]'
            : 'text-[0.90625rem] leading-[1.25rem]'}"
        />
        {#if query}
          <button
            type="button"
            data-testid="session-search-clear-btn"
            aria-label="Очистить поиск"
            onclick={() => {
              onQueryChange("");
              inputEl?.focus();
            }}
            class="inline-flex shrink-0 items-center justify-center rounded-[0.375rem] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] focus-visible:outline-2 focus-visible:outline-[#79dba7] cursor-pointer {btnSize}"
          >
            <X class="h-4 w-4" />
          </button>
        {/if}
      </div>

      {#if counterLabel}
        <span
          data-testid="session-search-counter"
          aria-live="polite"
          class="shrink-0 whitespace-nowrap px-[0.25rem] font-sans text-[0.75rem] text-[#afb5ae] tabular-nums"
        >
          {counterLabel}
        </span>
      {/if}

      <div class="flex shrink-0 items-center gap-[3px]">
        <button
          type="button"
          data-testid="session-search-tools-toggle"
          aria-label="Искать также в командах и выводе"
          aria-pressed={includeTools}
          onclick={onToggleIncludeTools}
          class="inline-flex items-center justify-center rounded-[0.375rem] border-0 transition-colors focus-visible:outline-2 focus-visible:outline-[#79dba7] cursor-pointer {btnSize} {includeTools
            ? 'bg-[#21392e] text-[#80deb2]'
            : 'bg-transparent text-[#c5cac5] hover:bg-white/[0.07]'}"
        >
          <Terminal class="h-4 w-4" />
        </button>

        <button
          type="button"
          data-testid="session-search-prev-btn"
          aria-label="Предыдущее совпадение"
          disabled={totalMatches === 0}
          onclick={() => onStepMatch(-1)}
          class="inline-flex items-center justify-center rounded-[0.375rem] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] focus-visible:outline-2 focus-visible:outline-[#79dba7] disabled:cursor-default disabled:opacity-[0.34] cursor-pointer {btnSize}"
        >
          <ChevronUp class="h-4 w-4" />
        </button>

        <button
          type="button"
          data-testid="session-search-next-btn"
          aria-label="Следующее совпадение"
          disabled={totalMatches === 0}
          onclick={() => onStepMatch(1)}
          class="inline-flex items-center justify-center rounded-[0.375rem] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] focus-visible:outline-2 focus-visible:outline-[#79dba7] disabled:cursor-default disabled:opacity-[0.34] cursor-pointer {btnSize}"
        >
          <ChevronDown class="h-4 w-4" />
        </button>

        {#if onOpenGlobalSearch}
          <button
            type="button"
            data-testid="session-search-global-btn"
            aria-label="Общий поиск"
            aria-keyshortcuts="Meta+K Control+K"
            onclick={() => onOpenGlobalSearch(query)}
            class="inline-flex shrink-0 items-center justify-center rounded-[0.375rem] border border-[#30322f] bg-transparent px-2 text-[0.75rem] leading-[1.125rem] text-[#c5cac5] whitespace-nowrap transition-colors hover:bg-white/[0.07] hover:text-[#eeeeee] focus-visible:outline-2 focus-visible:outline-[#79dba7] cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-8 [@media(pointer:coarse)]:min-h-[44px]'}"
          >
            Общий поиск
          </button>
        {/if}

        <button
          type="button"
          data-testid="session-search-close-btn"
          aria-label="Закрыть поиск"
          onclick={onClose}
          class="inline-flex items-center justify-center rounded-[0.375rem] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] focus-visible:outline-2 focus-visible:outline-[#79dba7] cursor-pointer {btnSize}"
        >
          <X class="h-4 w-4" />
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .find-bar-l:focus-within .find-glass-l {
    color: #bbc0b9;
  }
</style>
