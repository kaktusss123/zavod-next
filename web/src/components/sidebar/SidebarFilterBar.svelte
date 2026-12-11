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
  class="zavod-filter-bar shrink-0 {isPhone ? 'space-y-2' : 'space-y-1.5'}"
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
      class="zavod-filter-input {isPhone
        ? 'min-h-[44px] py-2 pr-11 pl-8 text-sm'
        : 'min-h-[2rem] py-1 pr-9 pl-7 text-xs [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:pr-11'}"
    />
    {#if isFiltering}
      <button
        bind:this={clearButtonEl}
        type="button"
        data-testid="sidebar-filter-clear"
        aria-label="Очистить фильтр"
        onclick={onClear}
        class="zavod-filter-clear absolute top-1/2 right-0 inline-flex -translate-y-1/2 items-center justify-center rounded-md cursor-pointer {isPhone
          ? 'h-11 w-11 min-h-[44px] min-w-[44px]'
          : 'h-8 w-8 min-h-[2rem] min-w-[2rem] [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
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
        class="zavod-filter-pill truncate text-center leading-none cursor-pointer {isPhone
          ? 'min-h-[44px] px-2 py-2 text-xs'
          : 'min-h-[1.625rem] px-1.5 py-1 text-[0.6875rem] [@media(pointer:coarse)]:min-h-[44px]'}"
      >
        {opt.label}
      </button>
    {/each}
  </div>
</div>

<style>
  .zavod-filter-bar {
    border-bottom: 1px solid var(--seam, rgba(240, 236, 224, 0.07));
    background: var(--bench, #111110);
    padding: 0.5rem;
  }

  .zavod-filter-input {
    width: 100%;
    box-sizing: border-box;
    border: 1px solid var(--seam-strong, rgba(240, 236, 224, 0.13));
    border-radius: 0.5rem;
    background: var(--zavod-bg-field, #101010);
    color: var(--chalk, #ecebe6);
    font-family: var(--sans, system-ui, sans-serif);
    transition: border-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-filter-input::placeholder {
    color: var(--field-edge, #73716a);
  }

  .zavod-filter-input:focus {
    border-color: var(--lamp-outcome, #94c7f2);
    outline: none;
  }

  .zavod-filter-clear {
    color: var(--chalk-3, #999992);
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-filter-clear:hover {
    background: rgba(255, 255, 255, 0.08);
    color: var(--chalk, #ecebe6);
  }

  .zavod-filter-pill {
    border: 0;
    border-radius: 0.375rem;
    background: var(--plate, #181816);
    color: #b1b5b6;
    font-family: var(--sans, system-ui, sans-serif);
    font-weight: 400;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-filter-pill:hover {
    background: rgba(240, 236, 224, 0.06);
    color: var(--chalk, #ecebe6);
  }

  .zavod-filter-pill[aria-pressed="true"] {
    background: rgba(240, 236, 224, 0.09);
    color: var(--chalk, #ecebe6);
    font-weight: 500;
    box-shadow: inset 0 0 0 1px var(--zavod-border-strong, rgba(240, 236, 224, 0.17));
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-filter-input,
    .zavod-filter-clear,
    .zavod-filter-pill {
      transition: none;
    }
  }
</style>
