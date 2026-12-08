<script lang="ts">
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { SessionStatusFilter } from "../../lib/sessionList.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    query: string;
    statusFilter: SessionStatusFilter;
    isFiltering: boolean;
    isPhone?: boolean;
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
    isPhone = false,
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
  class="shrink-0 border-b border-border-subtle px-2 py-2 {isPhone ? 'space-y-2' : 'space-y-1.5'}"
>
  <div class="relative flex items-center">
    <Icon
      name="search"
      size={isPhone ? 15 : 13}
      class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-text-muted"
    />
    <input
      bind:this={inputEl}
      type="text"
      value={query}
      oninput={(e) => onQueryChange(e.currentTarget.value)}
      placeholder="Поиск задач..."
      aria-label="Filter sessions"
      class="w-full rounded-md border border-border-default bg-bg-field text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
        ? 'min-h-[44px] py-2 pr-11 pl-8 text-sm'
        : 'min-h-[32px] py-1 pr-9 pl-7 text-xs [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:pr-11'}"
    />
    {#if isFiltering}
      <button
        bind:this={clearButtonEl}
        type="button"
        data-testid="sidebar-filter-clear"
        aria-label="Очистить фильтр"
        onclick={onClear}
        class="absolute top-1/2 right-0 inline-flex -translate-y-1/2 items-center justify-center rounded-md text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'h-11 w-11 min-h-[44px] min-w-[44px]'
          : 'h-8 w-8 min-h-[32px] min-w-[32px] [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
      >
        <Icon name="x" size={isPhone ? 14 : 12} />
      </button>
    {/if}
  </div>

  <div
    data-testid="sidebar-status-filters"
    class="grid grid-cols-3 {isPhone ? 'gap-1.5' : 'gap-1'}"
  >
    {#each filterOptions as opt (opt.value)}
      <button
        type="button"
        onclick={() => onStatusChange(opt.value)}
        aria-pressed={statusFilter === opt.value}
        class="truncate rounded text-center leading-none transition-colors cursor-pointer {isPhone
          ? 'min-h-[36px] px-2 py-2 text-xs'
          : 'min-h-[26px] px-1.5 py-1 text-[11px] [@media(pointer:coarse)]:min-h-[36px]'} {statusFilter ===
        opt.value
          ? 'bg-bg-active text-text-primary font-medium'
          : 'bg-bg-surface/60 text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
      >
        {opt.label}
      </button>
    {/each}
  </div>
</div>
