<script lang="ts">
  import {
    ChevronDown,
    ChevronUp,
    Globe,
    Search,
    Terminal,
    X,
  } from "lucide-svelte";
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
    onOpenGlobalSearch: (query: string) => void;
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
        ? `${activeMatchIndex + 1} из ${totalMatches}`
        : "0",
  );
  const btnSize = $derived(
    isPhone
      ? "h-11 w-11"
      : "h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11",
  );
</script>

{#if open}
  <div
    data-testid="session-search-bar"
    role="search"
    aria-label="Поиск в разговоре"
    class="zavod-column-track shrink-0 border-b border-border-subtle bg-bg-panel/95 py-1.5"
  >
    <div class="zavod-column-shell flex flex-wrap items-center gap-1.5">
      <div class="search-line flex min-w-[160px] flex-1 items-center gap-1.5 border-b border-border-default pb-0.5 focus-within:border-accent">
        <Search class="h-3.5 w-3.5 shrink-0 text-text-muted" />
        <input
          bind:this={inputEl}
          type="text"
          data-testid="session-search-input"
          aria-label="Поиск в разговоре"
          value={query}
          oninput={(event) => onQueryChange(event.currentTarget.value)}
          onkeydown={handleKeydown}
          placeholder="Найти в разговоре..."
          class="min-w-0 flex-1 bg-transparent py-1 text-xs text-text-primary placeholder:text-text-faint focus:outline-none"
        />
        {#if counterLabel}
          <span
            data-testid="session-search-counter"
            aria-live="polite"
            class="shrink-0 font-mono text-[11px] text-text-muted tabular-nums"
          >
            {counterLabel}
          </span>
        {/if}
      </div>

      <div class="flex shrink-0 items-center gap-0.5">
        <button
          type="button"
          data-testid="session-search-tools-toggle"
          aria-label="Искать также в командах и выводе"
          aria-pressed={includeTools}
          onclick={onToggleIncludeTools}
          class="inline-flex items-center justify-center rounded-md transition-colors cursor-pointer {btnSize} {includeTools
            ? 'bg-accent-soft text-accent'
            : 'text-text-muted hover:bg-bg-hover hover:text-text-primary'}"
        >
          <Terminal class="h-3.5 w-3.5" />
        </button>

        <button
          type="button"
          data-testid="session-search-prev-btn"
          aria-label="Предыдущее совпадение"
          disabled={totalMatches === 0}
          onclick={() => onStepMatch(-1)}
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer {btnSize}"
        >
          <ChevronUp class="h-4 w-4" />
        </button>

        <button
          type="button"
          data-testid="session-search-next-btn"
          aria-label="Следующее совпадение"
          disabled={totalMatches === 0}
          onclick={() => onStepMatch(1)}
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer {btnSize}"
        >
          <ChevronDown class="h-4 w-4" />
        </button>

        <button
          type="button"
          data-testid="session-search-to-global-btn"
          aria-label="Перейти к общему поиску"
          onclick={() => onOpenGlobalSearch(query)}
          class="inline-flex items-center justify-center gap-1 rounded-md px-2 text-[11px] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'min-h-[44px] min-w-[44px]'
            : 'h-7 [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]'}"
        >
          <Globe class="h-3.5 w-3.5" />
          <span class="hidden sm:inline">Общий</span>
        </button>

        <button
          type="button"
          data-testid="session-search-close-btn"
          aria-label="Закрыть поиск"
          onclick={onClose}
          class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {btnSize}"
        >
          <X class="h-4 w-4" />
        </button>
      </div>
    </div>
  </div>
{/if}
