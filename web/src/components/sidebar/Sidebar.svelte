<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { SessionSummary } from "../../gen/client.js";
  import {
    isDisabledControl,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import { computeSidebarSignals } from "../../lib/sessionList.js";
  import {
    captureSidebarFocusRecovery,
    hasUsableSidebarFocus,
    restoreSidebarFocus,
    type SidebarFocusRecovery,
  } from "../../lib/sidebarFocus.js";
  import {
    buildSidebarSessionLists,
    filterSidebarSessions,
    findDetachedArchiveErrors,
  } from "../../lib/sidebarListView.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import {
    applyNodeAliasesToList,
    applyNodeAliasesToMap,
    type PreferencesStore,
  } from "../../stores/preferences.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import type { ShellStore } from "../../stores/shell.svelte.js";
  import type { SnoozeStore } from "../../stores/snooze.svelte.js";
  import type { WSStore } from "../../stores/ws.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ArchiveErrorBannerList from "./ArchiveErrorBannerList.svelte";
  import ArchiveSection from "./ArchiveSection.svelte";
  import NodeSwitcher from "./NodeSwitcher.svelte";
  import SessionCardList from "./SessionCardList.svelte";
  import SidebarFilterBar from "./SidebarFilterBar.svelte";
  import UndoToast from "./UndoToast.svelte";

  interface Props {
    ws: WSStore;
    shell: ShellStore;
    session: SessionStore;
    archive: ArchiveStore;
    snooze?: SnoozeStore;
    preferences?: PreferencesStore;
    isPhone?: boolean;
    onOpenCreate: (triggerEl?: HTMLElement | null) => void;
    onOpenCommandPalette?: (triggerEl?: HTMLElement | null) => void;
    onOpenPeers?: (triggerEl?: HTMLElement | null) => void;
    onOpenSettings?: (triggerEl?: HTMLElement | null) => void;
    onSelectSession: (nodeId: string, sessionId: string) => void;
    onCollapse?: () => void;
    onUndoArchive?: () => void;
    onDismissUndoToast?: () => void;
    collapseButtonEl?: HTMLButtonElement | null;
    createButtonEl?: HTMLButtonElement | null;
    peersButtonEl?: HTMLButtonElement | null;
    settingsButtonEl?: HTMLButtonElement | null;
  }

  let {
    ws,
    shell,
    session,
    archive,
    snooze,
    preferences,
    isPhone = false,
    onOpenCreate,
    onOpenCommandPalette,
    onOpenPeers,
    onOpenSettings,
    onSelectSession,
    onCollapse,
    onUndoArchive,
    onDismissUndoToast,
    collapseButtonEl = $bindable(null),
    createButtonEl = $bindable(null),
    peersButtonEl = $bindable(null),
    settingsButtonEl = $bindable(null),
  }: Props = $props();

  $effect(() => {
    // Keep peersButtonEl synced to null while footer shows only Settings.
    if (peersButtonEl !== null) {
      peersButtonEl = null;
    }
  });

  let sidebarEl = $state<HTMLElement | null>(null);
  let mainScrollEl = $state<HTMLDivElement | null>(null);
  let searchButtonEl = $state<HTMLButtonElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let restoringMainScroll = false;
  let mainScrollRestoreSeq = 0;
  let capturedFocusRecovery: SidebarFocusRecovery | null = null;
  let focusRecoveryNonce = $state(0);

  const wsConnected = $derived(ws.status === "connected");
  const signals = $derived(
    computeSidebarSignals(
      shell.nodeList,
      shell.sessionsByNode,
      ws.status,
      shell.nodeSummarySynced,
    ),
  );

  // Reset node filter to "all" if the previously selected node disappeared.
  $effect(() => {
    if (
      archive.selectedNodeFilter !== "all" &&
      !shell.nodes[archive.selectedNodeFilter]
    ) {
      archive.selectedNodeFilter = "all";
    }
  });

  const sessionLists = $derived(
    buildSidebarSessionLists(
      shell.nodeList,
      shell.sessionsByNode,
      archive.selectedNodeFilter,
    ),
  );
  const activeSessions = $derived(sessionLists.activeSessions);
  const archivedSessions = $derived(sessionLists.archivedSessions);
  const displayNodeList = $derived(
    preferences
      ? applyNodeAliasesToList(shell.nodeList, preferences.nodeAliases)
      : shell.nodeList,
  );
  const displayNodesById = $derived(
    preferences
      ? applyNodeAliasesToMap(shell.nodes, preferences.nodeAliases)
      : shell.nodes,
  );

  const visibleActiveSessions = $derived.by(() => {
    if (!snooze) return activeSessions;
    return activeSessions.filter((item) => !snooze.get(item.nodeId, item.id));
  });
  const snoozedTimedSessions = $derived.by(() => {
    if (!snooze) return [];
    return activeSessions
      .filter((item) => snooze.get(item.nodeId, item.id)?.kind === "timed")
      .sort((a, b) => {
        const ea = snooze.get(a.nodeId, a.id);
        const eb = snooze.get(b.nodeId, b.id);
        return (
          (ea?.kind === "timed" ? ea.untilMs : Number.MAX_SAFE_INTEGER) -
          (eb?.kind === "timed" ? eb.untilMs : Number.MAX_SAFE_INTEGER)
        );
      });
  });
  const snoozedForeverSessions = $derived.by(() => {
    if (!snooze) return [];
    return activeSessions.filter(
      (item) => snooze.get(item.nodeId, item.id)?.kind === "forever",
    );
  });

  const isGlobalFiltering = $derived(
    archive.searchQuery.trim().length > 0 || archive.statusFilter !== "all",
  );
  const isArchiveFullscreen = $derived(
    !isGlobalFiltering &&
      archive.archiveOpen &&
      archive.archiveExpanded &&
      archivedSessions.length > 0,
  );
  const filteredLists = $derived(
    isGlobalFiltering
      ? filterSidebarSessions(
          activeSessions,
          archivedSessions,
          displayNodesById,
          archive.searchQuery,
          archive.statusFilter,
        )
      : null,
  );
  const filteredActiveSessions = $derived(
    filteredLists ? filteredLists.filteredActiveSessions : activeSessions,
  );
  const filteredArchivedSessions = $derived(
    filteredLists ? filteredLists.filteredArchivedSessions : archivedSessions,
  );
  const detachedArchiveErrors = $derived.by(() => {
    const errors = archive.errorList;
    if (errors.length === 0) return [];
    return findDetachedArchiveErrors({
      archiveErrors: errors,
      isGlobalFiltering,
      activeSessions,
      archivedSessions,
      filteredActiveSessions,
      filteredArchivedSessions,
      nodesById: shell.nodes,
      archiveOpen: archive.archiveOpen,
      archiveExpanded: archive.archiveExpanded,
      archiveQuery: archive.archiveQuery,
      archiveVisibleLimit: archive.archiveVisibleLimit,
      archiveFilterVisibleLimit: archive.archiveFilterVisibleLimit,
    });
  });

  const openSessionLoaded = $derived(
    Boolean(
      session.session &&
        session.activeNodeId &&
        session.activeSessionId === session.session.id,
    ),
  );
  const openSessionStreams = $derived(
    openSessionLoaded ? session.streams : null,
  );
  const openSessionProjects = $derived(
    openSessionLoaded ? session.projects : null,
  );

  let staleNowMs = $state(Date.now());
  $effect(() => {
    if (
      wsConnected &&
      signals.offlineNodeCount === 0 &&
      signals.awaitingSyncNodeCount === 0
    ) {
      return;
    }
    staleNowMs = Date.now();
    const timer = setInterval(() => {
      staleNowMs = Date.now();
    }, 30_000);
    return () => clearInterval(timer);
  });

  let prevNodeFilter: string | null = null;
  let prevHasArchived = false;

  function trackSidebarFocusDeps(): void {
    void activeSessions;
    void archivedSessions;
    void filteredActiveSessions;
    void filteredArchivedSessions;
    void isGlobalFiltering;
    void isArchiveFullscreen;
    void archive.archiveOpen;
    void archive.archiveExpanded;
    void archive.archiveQuery;
    void archive.inFlightByKey;
    void archive.reconcilingByKey;
    void focusRecoveryNonce;
  }

  function getHeaderFallback(): HTMLElement | null {
    for (const el of [collapseButtonEl, searchButtonEl, createButtonEl]) {
      if (isUsableFocusTarget(el) && !isDisabledControl(el)) return el;
    }
    return null;
  }

  // Clear stale fullscreen archive state when the archive empties (without losing
  // fullscreen across node-filter round-trips) and snapshot list focus before DOM updates.
  $effect.pre(() => {
    trackSidebarFocusDeps();
    const nodeFilter = archive.selectedNodeFilter;
    const hasArchived = archivedSessions.length > 0;
    const sameNodeFilter = prevNodeFilter !== null && nodeFilter === prevNodeFilter;
    const archiveDisappeared = prevHasArchived && !hasArchived;

    prevNodeFilter = nodeFilter;
    prevHasArchived = hasArchived;

    if (
      archive.archiveExpanded &&
      !hasArchived &&
      (signals.archived === 0 || (sameNodeFilter && archiveDisappeared))
    ) {
      archive.archiveExpanded = false;
    }

    if (!capturedFocusRecovery) {
      capturedFocusRecovery = captureSidebarFocusRecovery(sidebarEl);
    }
  });

  // Unified post-DOM focus recovery if a focused sidebar list card or archive control
  // unmounted or became disabled. Never steals usable focus (e.g. Composer or modals).
  $effect(() => {
    trackSidebarFocusDeps();
    const recovery = capturedFocusRecovery;
    capturedFocusRecovery = null;
    if (!recovery || hasUsableSidebarFocus()) return;
    restoreSidebarFocus(sidebarEl, recovery, {
      isGlobalFiltering,
      isArchiveFiltering: archive.archiveQuery.trim().length > 0,
      searchInputEl,
      searchButtonEl,
      headerFallbackEl: getHeaderFallback(),
    });
  });

  // Restore normal main-list scroll position on remount, archive collapse, or global filter exit.
  $effect(() => {
    const el = mainScrollEl;
    const filtering = isGlobalFiltering;
    const fullscreenArchive = isArchiveFullscreen;
    if (!el || filtering || fullscreenArchive) return;
    const targetTop = Math.max(0, untrack(() => archive.mainScrollTop));
    const seq = ++mainScrollRestoreSeq;
    restoringMainScroll = true;
    el.scrollTop = targetTop;
    void tick().then(() => {
      if (seq !== mainScrollRestoreSeq) return;
      if (mainScrollEl === el && !isGlobalFiltering && !isArchiveFullscreen) {
        el.scrollTop = targetTop;
      }
      restoringMainScroll = false;
    });
  });

  function captureActionFocus(
    triggerEl: HTMLElement | null,
    skipArchiveSectionFallback = false,
  ): void {
    if (
      triggerEl &&
      (document.activeElement === triggerEl ||
        triggerEl.contains(document.activeElement))
    ) {
      capturedFocusRecovery = captureSidebarFocusRecovery(
        sidebarEl,
        true,
        skipArchiveSectionFallback,
      );
      focusRecoveryNonce += 1;
    }
  }

  function handleArchiveItem(
    item: SessionSummary,
    triggerEl: HTMLElement | null,
  ): void {
    if (!isGlobalFiltering && archivedSessions.length === 0 && archive.archiveExpanded) {
      archive.archiveExpanded = false;
    }
    captureActionFocus(triggerEl);
    void archive.requestArchive(item);
  }

  function handleRestoreItem(
    item: SessionSummary,
    triggerEl: HTMLElement | null,
  ): void {
    captureActionFocus(triggerEl, archivedSessions.length <= 1);
    void archive.requestRestore(item);
  }

  function handleToggleSearch(): void {
    if (archive.searchOpen && !isGlobalFiltering) {
      archive.searchOpen = false;
      return;
    }
    archive.searchOpen = true;
    void tick().then(() => {
      searchInputEl?.focus();
      searchInputEl?.select();
    });
  }

  function applyGlobalFilterChange(
    nextQuery: string,
    nextStatus: ArchiveStore["statusFilter"],
  ): void {
    const wasFiltering = isGlobalFiltering;
    const nextFiltering = nextQuery.trim().length > 0 || nextStatus !== "all";
    if (!wasFiltering && nextFiltering && mainScrollEl) {
      archive.mainScrollTop = mainScrollEl.scrollTop;
      mainScrollEl.scrollTop = 0;
    }
    archive.searchOpen = true;
    archive.searchQuery = nextQuery;
    archive.statusFilter = nextStatus;
  }

  function updateGlobalQuery(next: string): void {
    applyGlobalFilterChange(next, archive.statusFilter);
  }

  function updateStatusFilter(next: ArchiveStore["statusFilter"]): void {
    applyGlobalFilterChange(archive.searchQuery, next);
  }

  function clearGlobalFilter(): void {
    archive.searchOpen = true;
    restoreFocusWithoutTooltip(searchInputEl ?? searchButtonEl);
    archive.searchQuery = "";
    archive.statusFilter = "all";
  }

  function closeGlobalSearch(): void {
    restoreFocusWithoutTooltip(searchButtonEl ?? collapseButtonEl);
    archive.searchOpen = false;
  }

  function handleArchiveCollapseFocusRecover(
    toggleEl: HTMLButtonElement | null,
  ): void {
    void tick().then(() => {
      if (!isUsableFocusTarget(document.activeElement)) {
        restoreFocusWithoutTooltip(toggleEl ?? collapseButtonEl);
      }
    });
  }
</script>

{#snippet cardList(items: readonly SessionSummary[])}
  <SessionCardList
    {items}
    nodesById={displayNodesById}
    localNodeId={shell.localNodeId}
    activeNodeId={session.activeNodeId}
    activeSessionId={session.activeSessionId}
    {openSessionStreams}
    {openSessionProjects}
    nodeLastSyncedAt={shell.nodeLastSyncedAt}
    nodeSummarySynced={shell.nodeSummarySynced}
    nowMs={staleNowMs}
    {wsConnected}
    {isPhone}
    {archive}
    {snooze}
    gapClass="flex flex-col gap-[6px]"
    onSelect={onSelectSession}
    onArchive={handleArchiveItem}
    onRestore={handleRestoreItem}
  />
{/snippet}

<aside
  bind:this={sidebarEl}
  id="zavod-sidebar"
  aria-label="Sessions sidebar"
  class="zavod-sidebar relative flex h-full w-full flex-col"
>
  <!-- 50px header matching desktop reference: collapse + brand on left, search + new on right -->
  <div
    class="zavod-sidebar-header relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between {isPhone
      ? 'gap-1 px-1.5'
      : 'gap-2 pr-[12px] pl-[6px]'}"
  >
    <div class="flex min-w-0 flex-1 items-center gap-[6px] overflow-hidden">
      {#if onCollapse}
        <Tooltip text="Hide sessions sidebar" placement="bottom">
          <button
            bind:this={collapseButtonEl}
            type="button"
            onclick={onCollapse}
            aria-label="Hide sessions sidebar"
            aria-expanded="true"
            aria-controls="zavod-sidebar"
            data-testid="sidebar-collapse-btn"
            class="zavod-sidebar-collapse-btn inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-[30px] w-[30px]'}"
          >
            <Icon name="panel-left-close" size={16} />
          </button>
        </Tooltip>
      {/if}

      {#if !isPhone}
        <Tooltip text="Новая сессия" placement="bottom">
          <button
            type="button"
            onclick={(e) => onOpenCreate(e.currentTarget)}
            aria-label="Новая сессия"
            data-testid="sidebar-brand-home-btn"
            class="min-w-0 truncate rounded-md px-0 py-0.5 text-[11px] font-bold tracking-[0.24em] text-[#bdbeb8] uppercase transition-colors hover:text-text-primary cursor-pointer"
          >
            ZAVOD
          </button>
        </Tooltip>
      {/if}
    </div>

    <div class="flex shrink-0 items-center {isPhone ? 'gap-0' : 'gap-[8px]'}">
      <Tooltip text={onOpenCommandPalette ? "Найти сессию или настройку (⌘K)" : "Filter sessions"} placement="bottom">
        <button
          bind:this={searchButtonEl}
          type="button"
          onclick={() => {
            if (onOpenCommandPalette) {
              onOpenCommandPalette(searchButtonEl);
            } else {
              handleToggleSearch();
            }
          }}
          aria-label={onOpenCommandPalette ? "Найти сессию или настройку" : "Filter sessions"}
          aria-expanded={onOpenCommandPalette ? undefined : (archive.searchOpen || isGlobalFiltering)}
          data-testid="sidebar-search-btn"
          class="inline-flex items-center justify-center rounded-md transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {!onOpenCommandPalette && (archive.searchOpen || isGlobalFiltering)
            ? 'bg-bg-hover text-text-primary'
            : 'text-text-secondary'} {isPhone ? 'h-11 w-11' : 'h-[30px] w-[30px]'}"
        >
          <Icon name="search" size={16} />
        </button>
      </Tooltip>

      <Tooltip text="New task session" placement="bottom">
        <button
          bind:this={createButtonEl}
          type="button"
          onclick={(e) => onOpenCreate(e.currentTarget)}
          aria-label="New task session"
          data-testid="sidebar-new-session-btn"
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-[30px] w-[30px]'}"
        >
          <Icon name="plus" size={17} />
        </button>
      </Tooltip>
    </div>
  </div>

  <div
    data-testid="sidebar-body"
    class="zavod-sidebar-body flex min-h-0 flex-1 flex-col overflow-hidden"
  >
    <!-- In-place expandable node switcher + offline node banners -->
    <NodeSwitcher
      nodes={displayNodeList}
      localNodeId={shell.localNodeId}
      selectedNodeFilter={archive.selectedNodeFilter}
      open={archive.nodeMenuOpen}
      {signals}
      {isPhone}
      shellCursor={shell.shellCursor}
      nodeLastSyncedAt={shell.nodeLastSyncedAt}
      nodeSummarySynced={shell.nodeSummarySynced}
      nowMs={staleNowMs}
      onSelectNode={(nodeId) => (archive.selectedNodeFilter = nodeId)}
      onToggleOpen={(next) =>
        (archive.nodeMenuOpen = next ?? !archive.nodeMenuOpen)}
      {onOpenPeers}
    />

  {#if archive.searchOpen || isGlobalFiltering}
    <SidebarFilterBar
      bind:inputEl={searchInputEl}
      query={archive.searchQuery}
      statusFilter={archive.statusFilter}
      isFiltering={isGlobalFiltering}
      {isPhone}
      onQueryChange={updateGlobalQuery}
      onStatusChange={updateStatusFilter}
      onClear={clearGlobalFilter}
      onClose={closeGlobalSearch}
    />
  {/if}

  <!-- Main sessions list (unified scroll during global search; hidden when archive is fullscreen) -->
  {#if !isArchiveFullscreen}
    <div
      bind:this={mainScrollEl}
      data-testid="sidebar-main-list"
      onscroll={() => {
        if (mainScrollEl && !isGlobalFiltering && !restoringMainScroll) {
          archive.mainScrollTop = mainScrollEl.scrollTop;
        }
      }}
      class="zavod-sidebar-main-list min-h-0 flex-1 overflow-y-auto overflow-x-hidden overscroll-contain"
    >
      {#if shell.error}
        <div class="mb-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-[11px] text-status-danger">
          {shell.error}
        </div>
      {/if}

      {#if shell.nodeList.length === 0}
        <div class="px-3 py-8 text-center text-xs text-text-muted">
          {shell.loadingNodes ? "Загрузка узлов..." : "Узлы ещё не обнаружены."}
        </div>
      {:else if isGlobalFiltering}
        {#if filteredActiveSessions.length === 0 && filteredArchivedSessions.length === 0}
          <div
            data-testid="sidebar-empty-filter"
            class="px-3 py-8 text-center text-xs text-text-muted"
          >
            Ничего не найдено
          </div>
        {:else}
          {@render cardList(filteredActiveSessions)}

          {#if filteredArchivedSessions.length > 0}
            <div class="zavod-sidebar-archived-group">
              <div class="zavod-sidebar-archived-label">
                В архиве ({filteredArchivedSessions.length})
              </div>
              {@render cardList(filteredArchivedSessions)}
            </div>
          {/if}
        {/if}
      {:else if visibleActiveSessions.length === 0}
        <div class="px-3 py-8 text-center text-xs text-text-muted">
          Активных задач нет
        </div>
      {:else}
        {@render cardList(visibleActiveSessions)}
      {/if}
    </div>
  {/if}

  <!-- In-flow Undo notification and detached archive errors above bottom groups so they never overlap archive or footer actions -->
  {#if archive.undoToast}
    <div
      data-testid="sidebar-undo-slot"
      class="shrink-0 px-2 pb-1.5"
    >
      <UndoToast
        toast={archive.undoToast}
        {isPhone}
        onUndo={() =>
          onUndoArchive ? onUndoArchive() : void archive.executeUndo()}
        onDismiss={() =>
          onDismissUndoToast
            ? onDismissUndoToast()
            : archive.dismissUndoToast()}
        onHoverChange={(hovered, owner) => archive.setUndoHover(hovered, owner)}
        onFocusChange={(focused, owner) => archive.setUndoFocus(focused, owner)}
      />
    </div>
  {/if}

  <ArchiveErrorBannerList
    errors={detachedArchiveErrors}
    {shell}
    {archive}
    {isPhone}
    slotTestId="sidebar-archive-errors"
    class="shrink-0 max-h-[30dvh] overflow-y-auto overscroll-contain px-2 pb-1.5"
  />

  <!-- Collapsible Snooze & Archive groups at bottom (hidden during unified global search) -->
  {#if !isGlobalFiltering && (archivedSessions.length > 0 || (snooze && !isArchiveFullscreen && (snoozedTimedSessions.length > 0 || snoozedForeverSessions.length > 0)))}
    <div class="flex shrink-0 flex-col border-t border-border-subtle bg-bg-panel py-[4px] {isArchiveFullscreen ? 'min-h-0 flex-1 border-t-0 py-0' : ''}">
      {#if !isArchiveFullscreen && snooze}
        {#if snoozedTimedSessions.length > 0}
          <section
            data-testid="snoozed-timed-section"
            aria-label="Отложено"
            class="flex shrink-0 flex-col bg-bg-panel"
          >
            <div class={isPhone ? "px-2 py-1" : "px-[8px]"}>
              <button
                type="button"
                data-testid="snoozed-timed-toggle"
                aria-expanded={snooze.timedOpen}
                onclick={() => (snooze.timedOpen = !snooze.timedOpen)}
                class="flex w-full items-center justify-between gap-2 rounded-[5px] text-left text-[13px] leading-[18px] text-[#c5c8c5] transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] px-2'
                  : 'h-[34px] pl-[6px] pr-[8px]'}"
              >
                <span class="flex min-w-0 items-center gap-[8px]">
                  <Icon name={snooze.timedOpen ? "chevron-down" : "chevron-right"} size={14} class="text-text-muted" />
                  <span class="truncate">Отложено</span>
                </span>
                <span class="shrink-0 text-[12px] tabular-nums text-text-muted">{snoozedTimedSessions.length}</span>
              </button>
            </div>
            {#if snooze.timedOpen}
              <div class="max-h-[30dvh] overflow-y-auto px-2 pb-2">
                {@render cardList(snoozedTimedSessions)}
              </div>
            {/if}
          </section>
        {/if}

        {#if snoozedForeverSessions.length > 0}
          <section
            data-testid="snoozed-forever-section"
            aria-label="Без срока"
            class="flex shrink-0 flex-col bg-bg-panel"
          >
            <div class={isPhone ? "px-2 py-1" : "px-[8px]"}>
              <button
                type="button"
                data-testid="snoozed-forever-toggle"
                aria-expanded={snooze.foreverOpen}
                onclick={() => (snooze.foreverOpen = !snooze.foreverOpen)}
                class="flex w-full items-center justify-between gap-2 rounded-[5px] text-left text-[13px] leading-[18px] text-[#c5c8c5] transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] px-2'
                  : 'h-[34px] pl-[6px] pr-[8px]'}"
              >
                <span class="flex min-w-0 items-center gap-[8px]">
                  <Icon name={snooze.foreverOpen ? "chevron-down" : "chevron-right"} size={14} class="text-text-muted" />
                  <span class="truncate">Без срока</span>
                </span>
                <span class="shrink-0 text-[12px] tabular-nums text-text-muted">{snoozedForeverSessions.length}</span>
              </button>
            </div>
            {#if snooze.foreverOpen}
              <div class="max-h-[30dvh] overflow-y-auto px-2 pb-2">
                {@render cardList(snoozedForeverSessions)}
              </div>
            {/if}
          </section>
        {/if}
      {/if}

      <ArchiveSection
        items={archivedSessions}
        nodesById={displayNodesById}
        localNodeId={shell.localNodeId}
        activeNodeId={session.activeNodeId}
        activeSessionId={session.activeSessionId}
        {openSessionStreams}
        {openSessionProjects}
        nodeLastSyncedAt={shell.nodeLastSyncedAt}
        nodeSummarySynced={shell.nodeSummarySynced}
        nowMs={staleNowMs}
        {wsConnected}
        {isPhone}
        {archive}
        onSelect={onSelectSession}
        onArchive={handleArchiveItem}
        onRestore={handleRestoreItem}
        onCollapseFocusRecover={handleArchiveCollapseFocusRecover}
      />
    </div>
  {/if}
  </div>

  <!-- Calm single Settings footer -->
  {#if onOpenSettings}
    <div
      data-testid="sidebar-nodes-footer"
      data-phone={isPhone ? "true" : "false"}
      class="zavod-sidebar-footer shrink-0"
    >
      <button
        bind:this={settingsButtonEl}
        type="button"
        onclick={(e) => onOpenSettings(e.currentTarget)}
        aria-label="Настройки"
        data-testid="sidebar-settings-btn"
        class="zavod-sidebar-settings-btn {isPhone ? 'min-h-[44px]' : ''}"
      >
        <Icon name="settings" size={14} class="shrink-0 text-text-muted" />
        <span class="truncate">Настройки</span>
      </button>
    </div>
  {/if}
</aside>

<style>
  .zavod-sidebar {
    background: var(--bench, #111110);
    color: var(--chalk, #ecebe6);
    border-right: 1px solid var(--seam, rgba(240, 236, 224, 0.07));
    font-family: var(--sans, system-ui, sans-serif);
  }

  :global(.drawer) .zavod-sidebar {
    border-right: 0;
  }

  .zavod-sidebar-main-list {
    padding: 6px 8px;
    overflow-anchor: none;
  }

  .zavod-sidebar-archived-group {
    margin-top: 13px;
    border-top: 1px solid #383938;
    padding-top: 8px;
  }

  .zavod-sidebar-archived-label {
    padding: 0 6px 5px;
    font-size: 11px;
    font-weight: 500;
    letter-spacing: 0.03em;
    color: var(--chalk-3, #999992);
    text-transform: uppercase;
  }

  .zavod-sidebar-footer {
    display: flex;
    align-items: center;
    height: 39px;
    min-height: 39px;
    border-top: 1px solid var(--seam, rgba(240, 236, 224, 0.07));
    padding: 0;
    color: var(--chalk, #ecebe6);
    font-size: 12px;
    line-height: 18px;
  }

  .zavod-sidebar-footer[data-phone="true"] {
    height: auto;
    min-height: 45px;
  }

  .zavod-sidebar-settings-btn {
    display: inline-flex;
    width: auto;
    height: 38px;
    align-items: center;
    gap: 8px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    padding: 0 12px;
    text-align: left;
    font-family: inherit;
    font-size: 12px;
    line-height: 18px;
    color: var(--chalk-2, #bdbeb8);
    cursor: pointer;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-sidebar-footer[data-phone="true"] .zavod-sidebar-settings-btn {
    height: auto;
    padding: 8px 6px;
  }

  .zavod-sidebar-settings-btn:hover {
    background: var(--zavod-bg-hover, rgba(240, 236, 224, 0.035));
    color: var(--chalk, #ecebe6);
  }

  button.zavod-sidebar-collapse-btn:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-sidebar-settings-btn {
      transition: none;
    }
  }

  @media (max-height: 500px) {
    .zavod-sidebar-header {
      height: 44px;
    }
    .zavod-sidebar-body {
      overflow-y: auto;
      overscroll-behavior: contain;
    }
    .zavod-sidebar-main-list {
      min-height: 72px;
      padding-top: 4px;
      padding-bottom: 4px;
    }
    .zavod-sidebar-footer {
      height: 36px;
      min-height: 36px;
    }
  }
</style>
