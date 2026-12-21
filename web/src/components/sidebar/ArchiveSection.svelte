<script lang="ts">
  import { tick, untrack } from "svelte";
  import type {
    NodeInfo,
    ProjectRef,
    SessionSummary,
    Stream,
  } from "../../gen/client.js";
  import {
    findSessionCardSelectButton,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    filterArchiveItems,
    groupArchiveByDay,
    localDayStartMs,
    msUntilNextLocalMidnight,
  } from "../../lib/archiveList.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import {
    ARCHIVE_PAGE_SIZE,
    type ArchiveStore,
  } from "../../stores/archive.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import SessionCardList from "./SessionCardList.svelte";

  interface Props {
    items: readonly SessionSummary[];
    nodesById: Readonly<Record<string, NodeInfo>>;
    localNodeId: string | null;
    activeNodeId: string | null;
    activeSessionId: string | null;
    openSessionStreams: readonly Stream[] | null;
    openSessionProjects: readonly ProjectRef[] | null;
    nodeLastSyncedAt: Readonly<Record<string, number>>;
    nodeSummarySynced: Readonly<Record<string, boolean>>;
    nowMs: number;
    wsConnected: boolean;
    isPhone: boolean;
    archive: ArchiveStore;
    isTitleGenerating?: (nodeId: string, sessionId: string) => boolean;
    onSelect: (nodeId: string, sessionId: string) => void;
    onArchive: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onRestore: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onToggleOpen?: (nextOpen: boolean) => void;
    onCollapseFocusRecover?: (toggleEl: HTMLButtonElement | null) => void;
  }

  let {
    items,
    nodesById,
    localNodeId,
    activeNodeId,
    activeSessionId,
    openSessionStreams,
    openSessionProjects,
    nodeLastSyncedAt,
    nodeSummarySynced,
    nowMs,
    wsConnected,
    isPhone,
    archive,
    isTitleGenerating,
    onSelect,
    onArchive,
    onRestore,
    onToggleOpen,
    onCollapseFocusRecover,
  }: Props = $props();

  const fullHeight = $derived(archive.archiveExpanded || (isPhone && archive.archiveOpen));
  let scrollEl = $state<HTMLDivElement | null>(null);
  let headerToggleEl = $state<HTMLButtonElement | null>(null);
  let archiveFilterInputEl = $state<HTMLInputElement | null>(null);
  let loadMoreBtnEl = $state<HTMLButtonElement | null>(null);
  let restoringScroll = false;
  let scrollRestoreSeq = 0;
  let autoPaginating = false;
  let localDayStart = $state(localDayStartMs());

  const isFiltering = $derived(archive.archiveQuery.trim().length > 0);

  const filteredItems = $derived(
    filterArchiveItems(items, nodesById, archive.archiveQuery),
  );

  const activeLimit = $derived(
    isFiltering ? archive.archiveFilterVisibleLimit : archive.archiveVisibleLimit,
  );
  const visibleItems = $derived(filteredItems.slice(0, activeLimit));
  const remainingCount = $derived(
    Math.max(0, filteredItems.length - visibleItems.length),
  );
  const dayGroups = $derived(
    groupArchiveByDay(visibleItems, new Date(localDayStart)),
  );

  const hasItems = $derived(items.length > 0);

  // Refresh local calendar day labels at local midnight and on tab wake/focus/pageshow
  // without re-grouping on sub-day ticks or relying on connection sync timestamps.
  $effect(() => {
    if (!archive.archiveOpen || !hasItems) return;

    let timer: ReturnType<typeof setTimeout> | null = null;

    const syncLocalDay = () => {
      const now = Date.now();
      localDayStart = localDayStartMs(now);
      if (timer !== null) {
        clearTimeout(timer);
      }
      timer = setTimeout(syncLocalDay, msUntilNextLocalMidnight(now));
    };

    const handleVisibilityChange = () => {
      if (document.visibilityState === "visible") {
        syncLocalDay();
      }
    };

    syncLocalDay();
    document.addEventListener("visibilitychange", handleVisibilityChange);
    window.addEventListener("focus", syncLocalDay);
    window.addEventListener("pageshow", syncLocalDay);

    return () => {
      if (timer !== null) {
        clearTimeout(timer);
      }
      document.removeEventListener("visibilitychange", handleVisibilityChange);
      window.removeEventListener("focus", syncLocalDay);
      window.removeEventListener("pageshow", syncLocalDay);
    };
  });

  // Restore saved normal-list scroll position on mount, open, expand/collapse, or filter exit.
  $effect(() => {
    const el = scrollEl;
    const open = archive.archiveOpen;
    const expanded = archive.archiveExpanded;
    const filtering = isFiltering;
    void expanded;
    if (!open || !el || filtering) return;
    const targetTop = Math.max(0, untrack(() => archive.archiveScrollTop));
    const seq = ++scrollRestoreSeq;
    restoringScroll = true;
    el.scrollTop = targetTop;
    void tick().then(() => {
      if (seq !== scrollRestoreSeq) return;
      if (scrollEl === el && !isFiltering) {
        el.scrollTop = targetTop;
      }
      restoringScroll = false;
    });
  });

  function handleToggleOpen(): void {
    const wasOpen = archive.archiveOpen;
    if (wasOpen && scrollEl && !isFiltering) {
      archive.archiveScrollTop = scrollEl.scrollTop;
    }
    const nextOpen = !wasOpen;
    if (onToggleOpen) {
      onToggleOpen(nextOpen);
    } else {
      archive.archiveOpen = nextOpen;
    }
    if (!archive.archiveOpen) {
      archive.archiveExpanded = false;
      onCollapseFocusRecover?.(headerToggleEl);
    }
  }

  function handleToggleExpanded(): void {
    if (!isFiltering && scrollEl) {
      archive.archiveScrollTop = scrollEl.scrollTop;
    }
    archive.archiveExpanded = !archive.archiveExpanded;
  }

  async function revealNextPage(): Promise<void> {
    const prevCount = visibleItems.length;
    const filteringAtStart = isFiltering;
    const queryAtStart = archive.archiveQuery;
    const btnAtStart = loadMoreBtnEl;
    const wasLoadMoreFocused =
      btnAtStart !== null && document.activeElement === btnAtStart;

    if (filteringAtStart) {
      archive.archiveFilterVisibleLimit += ARCHIVE_PAGE_SIZE;
    } else {
      archive.archiveVisibleLimit += ARCHIVE_PAGE_SIZE;
    }

    await tick();
    if (!wasLoadMoreFocused) return;

    // Preserve focus only if it stayed on the load-more button or was dropped
    // when that button unmounted; never steal focus from a user who moved away.
    const activeEl = document.activeElement;
    if (
      !archive.archiveOpen ||
      isFiltering !== filteringAtStart ||
      archive.archiveQuery !== queryAtStart ||
      (isUsableFocusTarget(activeEl) && activeEl !== btnAtStart)
    ) {
      return;
    }

    const firstNewItem = filteredItems[prevCount];
    if (firstNewItem && scrollEl) {
      const targetKey = sessionAddressKey(firstNewItem.nodeId, firstNewItem.id);
      const selectBtn = findSessionCardSelectButton(scrollEl, targetKey);
      if (selectBtn) {
        restoreFocusWithoutTooltip(selectBtn);
        return;
      }
    }
    restoreFocusWithoutTooltip(
      loadMoreBtnEl?.isConnected ? loadMoreBtnEl : headerToggleEl,
    );
  }

  function handleScroll(): void {
    const el = scrollEl;
    if (!el || restoringScroll) return;
    if (!isFiltering) {
      archive.archiveScrollTop = el.scrollTop;
    }
    // Require real scrollable overflow geometry so zero-size / unlaid-out boxes never auto-paginate.
    if (
      !autoPaginating &&
      remainingCount > 0 &&
      el.clientHeight > 0 &&
      el.scrollHeight > el.clientHeight &&
      el.scrollHeight - el.scrollTop - el.clientHeight < 140
    ) {
      autoPaginating = true;
      void revealNextPage().finally(() => {
        autoPaginating = false;
      });
    }
  }

  function handleArchiveQueryChange(next: string): void {
    const prevTrimmed = archive.archiveQuery.trim();
    const nextTrimmed = next.trim();
    const wasFiltering = prevTrimmed.length > 0;
    const nextFiltering = nextTrimmed.length > 0;
    if (!wasFiltering && nextFiltering && scrollEl) {
      archive.archiveScrollTop = scrollEl.scrollTop;
      scrollEl.scrollTop = 0;
    }
    archive.archiveQuery = next;
    if (nextFiltering && nextTrimmed !== prevTrimmed) {
      archive.archiveFilterVisibleLimit = ARCHIVE_PAGE_SIZE;
    }
  }

  function clearArchiveQuery(returnFocus = false): void {
    handleArchiveQueryChange("");
    if (returnFocus) {
      restoreFocusWithoutTooltip(archiveFilterInputEl);
      void tick().then(() => {
        if (!isUsableFocusTarget(document.activeElement)) {
          restoreFocusWithoutTooltip(archiveFilterInputEl ?? headerToggleEl);
        }
      });
    }
  }
</script>

{#if items.length > 0}
  <section
    data-testid="archive-section"
    data-expanded={fullHeight ? "true" : "false"}
    aria-label="Архив"
    class="zavod-archive-section flex shrink-0 flex-col bg-bg-panel {fullHeight
      ? 'min-h-0 flex-1'
      : isPhone ? 'flex-1' : ''}"
  >
    <div class="zavod-archive-header flex items-center justify-between gap-1 {isPhone ? 'px-2' : 'h-[2.125rem] px-[0.5rem]'}">
      <button
        bind:this={headerToggleEl}
        type="button"
        data-testid="archive-group-toggle"
        aria-expanded={archive.archiveOpen}
        aria-controls="zavod-archive-panel"
        onclick={handleToggleOpen}
        class="flex min-w-0 flex-1 items-center gap-2 rounded-[0.3125rem] text-left text-[0.8125rem] leading-[1.125rem] text-[#c5c8c5] transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? archive.archiveOpen ? 'h-[var(--zavod-header-height)] px-2' : 'h-11 justify-center'
          : 'justify-between h-[2.125rem] pl-[0.375rem] pr-[0.5rem]'}"
      >
        {#if isPhone}
          {#if archive.archiveOpen}<Icon name="arrow-left" size={16} />{/if}
          <span>Архив</span>
        {:else}
          <span class="flex min-w-0 items-center gap-[0.5rem]">
            <Icon
              name={archive.archiveOpen ? "chevron-down" : "chevron-right"}
              size={14}
              class="text-text-muted"
            />
            <span class="truncate">Архив</span>
          </span>
        {/if}
        <span
          data-testid="archive-group-count"
          class="shrink-0 text-[0.75rem] tabular-nums text-text-muted"
        >
          {items.length}
        </span>
      </button>

      {#if archive.archiveOpen && !isPhone}
        <Tooltip
          text={archive.archiveExpanded
            ? "Свернуть архив"
            : "Развернуть архив на всю высоту"}
          placement="top"
        >
          <button
            type="button"
            data-testid="archive-expand-toggle"
            aria-label={archive.archiveExpanded
              ? "Свернуть архив"
              : "Развернуть архив на всю высоту"}
            aria-pressed={archive.archiveExpanded}
            onclick={handleToggleExpanded}
            class="inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-6 w-6'}"
          >
            <Icon
              name={archive.archiveExpanded ? "minimize-2" : "maximize-2"}
              size={12}
            />
          </button>
        </Tooltip>
      {/if}
    </div>

    {#if archive.archiveOpen}
      <div
        id="zavod-archive-panel"
        data-testid="archive-panel"
        class="flex min-h-0 flex-1 flex-col"
      >
        <div class="zavod-archive-filter-wrap px-2 pb-1.5">
          <div class="relative">
            <Icon
              name="search"
              size={12}
              class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-text-muted"
            />
            <input
              bind:this={archiveFilterInputEl}
              type="text"
              data-testid="archive-filter-input"
              aria-label="Фильтр архива"
              placeholder="Фильтр архива..."
              value={archive.archiveQuery}
              oninput={(e) => handleArchiveQueryChange(e.currentTarget.value)}
              onkeydown={(e) => {
                if (e.key === "Escape" && archive.archiveQuery) {
                  e.preventDefault();
                  e.stopPropagation();
                  clearArchiveQuery(true);
                }
              }}
              class="w-full rounded-md border border-border-default bg-bg-field pl-7 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                ? 'min-h-[44px] py-2 pr-11'
                : 'py-1 pr-7'}"
            />
            {#if archive.archiveQuery}
              <button
                type="button"
                data-testid="archive-filter-clear"
                aria-label="Очистить фильтр архива"
                onclick={() => clearArchiveQuery(true)}
                onkeydown={(e) => {
                  if (e.key === "Escape") {
                    e.preventDefault();
                    e.stopPropagation();
                    clearArchiveQuery(true);
                  }
                }}
                class="absolute top-1/2 inline-flex -translate-y-1/2 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'right-0 h-11 w-11'
                  : 'right-1.5 h-4 w-4'}"
              >
                <Icon name="x" size={11} />
              </button>
            {/if}
          </div>
        </div>

        <div
          bind:this={scrollEl}
          data-testid="archive-scroll-list"
          data-expanded={fullHeight ? "true" : "false"}
          onscroll={handleScroll}
          class="zavod-archive-scroll overflow-y-auto overflow-x-hidden overscroll-contain px-2 pb-2 {fullHeight
            ? 'min-h-0 flex-1'
            : 'max-h-[38dvh]'}"
        >
          {#if dayGroups.length === 0}
            <div
              data-testid="archive-empty-filter"
              class="px-2 py-4 text-center text-[0.6875rem] text-text-muted"
            >
              Ничего не найдено в архиве
            </div>
          {:else}
            <div class="space-y-3">
              {#each dayGroups as group (group.key)}
                <div data-testid="archive-day-group-{group.key}">
                  <div class="px-1.5 pb-1 text-[0.625rem] font-medium tracking-wide text-text-muted uppercase">
                    {group.label}
                  </div>
                  <SessionCardList
                    items={group.items}
                    {nodesById}
                    {localNodeId}
                    {activeNodeId}
                    {activeSessionId}
                    {openSessionStreams}
                    {openSessionProjects}
                    {nodeLastSyncedAt}
                    {nodeSummarySynced}
                    {nowMs}
                    {wsConnected}
                    {isPhone}
                    {archive}
                    {isTitleGenerating}
                    {onSelect}
                    {onArchive}
                    {onRestore}
                  />
                </div>
              {/each}
            </div>

            {#if remainingCount > 0}
              <div class="pt-2">
                <button
                  bind:this={loadMoreBtnEl}
                  type="button"
                  data-testid="archive-load-more-btn"
                  onclick={() => void revealNextPage()}
                  class="w-full rounded-md border border-border-subtle bg-bg-surface/70 px-2 py-1.5 text-center text-[0.6875rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : ''}"
                >
                  Показать ещё (осталось {remainingCount})
                </button>
              </div>
            {/if}
          {/if}
        </div>
      </div>
    {/if}
  </section>
{/if}

<style>
  @media (max-height: 500px) {
    .zavod-archive-header {
      padding-top: 2px;
      padding-bottom: 2px;
    }
    .zavod-archive-filter-wrap {
      padding-bottom: 0.25rem;
    }
    .zavod-archive-scroll:not([data-expanded="true"]) {
      max-height: min(38dvh, 72px);
      padding-bottom: 0.25rem;
    }
    .zavod-archive-section[data-expanded="true"] {
      min-height: 10rem;
    }
  }
</style>
