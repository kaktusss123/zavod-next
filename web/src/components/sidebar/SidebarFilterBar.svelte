<script lang="ts">
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { SessionStatusFilter } from "../../lib/sessionList.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    query: string;
    statusFilter: SessionStatusFilter;
    isFiltering: boolean;
    inputEl?: HTMLInputElement | null;
    onQueryChange: (next: string) => void;
    onStatusChange: (next: SessionStatusFilter) => void;
    onClear: () => void;
    onClose: () => void;
  }

  let {
    query,
    statusFilter,
    isFiltering,
    inputEl = $bindable(null),
    onQueryChange,
    onStatusChange,
    onClear,
    onClose,
  }: Props = $props();

  const filterOptions: readonly { value: SessionStatusFilter; label: string }[] = [
    { value: "all", label: "Все" },
    { value: "running", label: "Работа" },
    { value: "waiting_input", label: "Ждут" },
    { value: "interrupted", label: "Пауза" },
    { value: "error", label: "Ошибка" },
    { value: "uncertain", label: "Сверка" },
  ];

  let clearButtonEl = $state<HTMLButtonElement | null>(null);

  function isClearButtonFocused(): boolean {
    const active = document.activeElement;
    return (
      clearButtonEl !== null &&
      (active === clearButtonEl || clearButtonEl.contains(active))
    );
  }

  function handleKeydown(e: KeyboardEvent): void {
    if (e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    if (query) {
      if (statusFilter === "all" && isClearButtonFocused()) {
        restoreFocusWithoutTooltip(inputEl);
      }
      onQueryChange("");
    } else if (statusFilter !== "all") {
      if (isClearButtonFocused()) {
        restoreFocusWithoutTooltip(inputEl);
      }
      onStatusChange("all");
    } else {
      onClose();
    }
  }
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  data-testid="sidebar-filter-bar"
  onkeydown={handleKeydown}
  class="shrink-0 space-y-1.5 border-b border-border-subtle px-2 py-2"
>
  <div class="relative">
    <Icon
      name="search"
      size={13}
      class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-text-muted"
    />
    <input
      bind:this={inputEl}
      type="text"
      value={query}
      oninput={(e) => onQueryChange(e.currentTarget.value)}
      placeholder="Поиск задач..."
      aria-label="Filter sessions"
      class="w-full rounded-md border border-border-default bg-bg-field py-1 pr-7 pl-7 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
    />
    {#if isFiltering}
      <button
        bind:this={clearButtonEl}
        type="button"
        data-testid="sidebar-filter-clear"
        aria-label="Очистить фильтр"
        onclick={onClear}
        class="absolute top-1/2 right-1.5 inline-flex h-4 w-4 -translate-y-1/2 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
      >
        <Icon name="x" size={11} />
      </button>
    {/if}
  </div>

  <div data-testid="sidebar-status-filters" class="grid grid-cols-3 gap-1">
    {#each filterOptions as opt (opt.value)}
      <button
        type="button"
        onclick={() => onStatusChange(opt.value)}
        aria-pressed={statusFilter === opt.value}
        class="truncate rounded px-1.5 py-1 text-center text-[11px] leading-none transition-colors cursor-pointer {statusFilter ===
        opt.value
          ? 'bg-bg-active text-text-primary font-medium'
          : 'bg-bg-surface/60 text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
      >
        {opt.label}
      </button>
    {/each}
  </div>
</div>
