<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { SessionSummary } from "../../gen/client.js";
  import { isArchivedGroupItem } from "../../lib/archivePolicy.js";
  import {
    findSessionCardSelectButton,
    isDisabledControl,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    computeSidebarSignals,
    filterArchiveItems,
    matchesSessionFilter,
    sessionAddressKey,
    sortArchivedNewestFirst,
  } from "../../lib/sessionList.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import type { ShellStore } from "../../stores/shell.svelte.js";
  import type { WSStore } from "../../stores/ws.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ArchiveErrorBannerList from "./ArchiveErrorBannerList.svelte";
  import ArchiveSection from "./ArchiveSection.svelte";
  import NodeSwitcher from "./NodeSwitcher.svelte";
  import SessionCardList from "./SessionCardList.svelte";
  import SidebarFilterBar from "./SidebarFilterBar.svelte";
  import SidebarNodesFooter from "./SidebarNodesFooter.svelte";
  import UndoToast from "./UndoToast.svelte";

  interface Props {
    ws: WSStore;
    shell: ShellStore;
    session: SessionStore;
    archive: ArchiveStore;
    isPhone?: boolean;
    onOpenCreate: (triggerEl?: HTMLElement | null) => void;
    onOpenPeers?: (triggerEl?: HTMLElement | null) => void;
    onSelectSession: (nodeId: string, sessionId: string) => void;
    onCollapse?: () => void;
    onUndoArchive?: () => void;
    onDismissUndoToast?: () => void;
    collapseButtonEl?: HTMLButtonElement | null;
    createButtonEl?: HTMLButtonElement | null;
    peersButtonEl?: HTMLButtonElement | null;
  }

  let {
    ws,
    shell,
    session,
    archive,
    isPhone = false,
    onOpenCreate,
    onOpenPeers,
    onSelectSession,
    onCollapse,
    onUndoArchive,
    onDismissUndoToast,
    collapseButtonEl = $bindable(null),
    createButtonEl = $bindable(null),
    peersButtonEl = $bindable(null),
  }: Props = $props();

  let sidebarEl = $state<HTMLElement | null>(null);
  let mainScrollEl = $state<HTMLDivElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let restoringMainScroll = false;
  let pendingFocusRecovery = $state<{
    readonly source: "active" | "archive";
    readonly removedKey: string;
    readonly fallbackKeys: readonly string[];
  } | null>(null);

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

  const visibleNodes = $derived(
    archive.selectedNodeFilter === "all"
      ? shell.nodeList
      : shell.nodeList.filter((n) => n.nodeId === archive.selectedNodeFilter),
  );

  const scopedSessions = $derived.by<SessionSummary[]>(() => {
    const list: SessionSummary[] = [];
    for (const node of visibleNodes) {
      for (const item of shell.sessionsByNode[node.nodeId] ?? []) {
        list.push(item);
      }
    }
    return list.sort((a, b) => {
      const tDiff = Date.parse(b.updatedAt) - Date.parse(a.updatedAt);
      if (!Number.isNaN(tDiff) && tDiff !== 0) return tDiff;
      const nodeCmp = a.nodeId.localeCompare(b.nodeId);
      if (nodeCmp !== 0) return nodeCmp;
      return a.id.localeCompare(b.id);
    });
  });

  const isGlobalFiltering = $derived(
    archive.searchQuery.trim().length > 0 || archive.statusFilter !== "all",
  );

  const activeSessions = $derived(
    scopedSessions.filter((item) => !isArchivedGroupItem(item)),
  );
  const archivedSessions = $derived(
    sortArchivedNewestFirst(
      scopedSessions.filter((item) => isArchivedGroupItem(item)),
    ),
  );

  const filteredActiveSessions = $derived(
    activeSessions.filter((item) =>
      matchesSessionFilter(
        item,
        shell.nodes[item.nodeId]?.name ?? item.nodeId,
        archive.searchQuery,
        archive.statusFilter,
      ),
    ),
  );
  const filteredArchivedSessions = $derived(
    archivedSessions.filter((item) =>
      matchesSessionFilter(
        item,
        shell.nodes[item.nodeId]?.name ?? item.nodeId,
        archive.searchQuery,
        archive.statusFilter,
      ),
    ),
  );

  // Track currently rendered session card addresses so errors for hidden, collapsed,
  // filtered-out, or unpaginated cards remain visible in the in-flow feedback slot.
  const renderedCardKeys = $derived.by<Record<string, true>>(() => {
    const keys: Record<string, true> = {};
    if (isGlobalFiltering) {
      for (const item of filteredActiveSessions) {
        keys[sessionAddressKey(item.nodeId, item.id)] = true;
      }
      for (const item of filteredArchivedSessions) {
        keys[sessionAddressKey(item.nodeId, item.id)] = true;
      }
      return keys;
    }
    if (!archive.archiveExpanded) {
      for (const item of activeSessions) {
        keys[sessionAddressKey(item.nodeId, item.id)] = true;
      }
    }
    if (archive.archiveOpen && archivedSessions.length > 0) {
      const hasArchiveQuery = archive.archiveQuery.trim().length > 0;
      const limit = hasArchiveQuery
        ? archive.archiveFilterVisibleLimit
        : archive.archiveVisibleLimit;
      const visibleArchive = filterArchiveItems(
        archivedSessions,
        shell.nodes,
        archive.archiveQuery,
      ).slice(0, limit);
      for (const item of visibleArchive) {
        keys[sessionAddressKey(item.nodeId, item.id)] = true;
      }
    }
    return keys;
  });

  const detachedArchiveErrors = $derived(
    archive.errorList.filter(
      (err) => !renderedCardKeys[sessionAddressKey(err.nodeId, err.sessionId)],
    ),
  );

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

  // Restore normal main-list scroll position on remount, archive collapse, or global filter exit.
  $effect(() => {
    const el = mainScrollEl;
    const filtering = isGlobalFiltering;
    const archiveExpanded = archive.archiveExpanded;
    if (!el || filtering || archiveExpanded) return;
    const targetTop = untrack(() => archive.mainScrollTop);
    if (targetTop <= 0) return;
    restoringMainScroll = true;
    el.scrollTop = targetTop;
    void tick().then(() => {
      if (mainScrollEl === el && !isGlobalFiltering) {
        el.scrollTop = targetTop;
      }
      restoringMainScroll = false;
    });
  });

  // Recover focus cleanly if an archived/restored card unmounts or disables while focused.
  $effect(() => {
    const recovery = pendingFocusRecovery;
    if (!recovery) return;
    const sourceItems =
      recovery.source === "active" ? filteredActiveSessions : archivedSessions;
    const stillInSource = sourceItems.some(
      (item) => sessionAddressKey(item.nodeId, item.id) === recovery.removedKey,
    );
    const hasUsableFocus = () =>
      isUsableFocusTarget(document.activeElement) &&
      !isDisabledControl(document.activeElement);
    if (stillInSource && hasUsableFocus()) {
      return;
    }
    // Restoring the last archived card will unmount the archive group toggle itself.
    const archiveToggleWillSurvive =
      recovery.source === "active" ||
      archivedSessions.length > (stillInSource ? 1 : 0);
    void tick().then(() => {
      if (hasUsableFocus()) {
        if (!stillInSource) pendingFocusRecovery = null;
        return;
      }
      pendingFocusRecovery = null;
      const root = sidebarEl;
      if (root) {
        for (const key of recovery.fallbackKeys) {
          const btn = findSessionCardSelectButton(root, key);
          if (btn) {
            restoreFocusWithoutTooltip(btn);
            return;
          }
        }
        if (archiveToggleWillSurvive) {
          const archiveToggle = root.querySelector<HTMLButtonElement>(
            '[data-testid="archive-group-toggle"]',
          );
          if (archiveToggle && isUsableFocusTarget(archiveToggle)) {
            restoreFocusWithoutTooltip(archiveToggle);
            return;
          }
        }
      }
      restoreFocusWithoutTooltip(collapseButtonEl ?? createButtonEl);
    });
  });

  function captureNeighborKeys(
    item: SessionSummary,
    list: readonly SessionSummary[],
  ): string[] {
    const key = sessionAddressKey(item.nodeId, item.id);
    const idx = list.findIndex(
      (entry) => sessionAddressKey(entry.nodeId, entry.id) === key,
    );
    const fallbacks: string[] = [];
    if (idx >= 0) {
      if (idx + 1 < list.length) {
        fallbacks.push(sessionAddressKey(list[idx + 1].nodeId, list[idx + 1].id));
      }
      if (idx - 1 >= 0) {
        fallbacks.push(sessionAddressKey(list[idx - 1].nodeId, list[idx - 1].id));
      }
    }
    return fallbacks;
  }

  function trackCardFocusRemoval(
    source: "active" | "archive",
    item: SessionSummary,
    triggerEl: HTMLElement | null,
  ): void {
    const wasFocused =
      triggerEl !== null &&
      (document.activeElement === triggerEl ||
        triggerEl.contains(document.activeElement));
    if (!wasFocused) return;
    const list = source === "active" ? filteredActiveSessions : archivedSessions;
    pendingFocusRecovery = {
      source,
      removedKey: sessionAddressKey(item.nodeId, item.id),
      fallbackKeys: captureNeighborKeys(item, list),
    };
  }

  function handleArchiveItem(
    item: SessionSummary,
    triggerEl: HTMLElement | null,
  ): void {
    trackCardFocusRemoval("active", item, triggerEl);
    void archive.requestArchive(item);
  }

  function handleRestoreItem(
    item: SessionSummary,
    triggerEl: HTMLElement | null,
  ): void {
    trackCardFocusRemoval("archive", item, triggerEl);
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

  function updateGlobalQuery(next: string): void {
    if (!isGlobalFiltering && next.trim().length > 0 && mainScrollEl) {
      archive.mainScrollTop = mainScrollEl.scrollTop;
    }
    archive.searchQuery = next;
  }

  function updateStatusFilter(next: ArchiveStore["statusFilter"]): void {
    if (!isGlobalFiltering && next !== "all" && mainScrollEl) {
      archive.mainScrollTop = mainScrollEl.scrollTop;
    }
    archive.statusFilter = next;
  }

  function clearGlobalFilter(): void {
    archive.searchQuery = "";
    archive.statusFilter = "all";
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

<aside
  bind:this={sidebarEl}
  id="zavod-sidebar"
  aria-label="Sessions sidebar"
  class="relative flex h-full w-full flex-col bg-bg-panel text-text-primary"
>
  <!-- 50px header matching desktop reference: collapse + brand on left, search + new on right -->
  <div
    class="zavod-sidebar-header relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between {isPhone
      ? 'gap-1 px-1.5'
      : 'gap-2 pr-2 pl-[10px]'}"
  >
    <div class="flex min-w-0 flex-1 items-center gap-2 overflow-hidden">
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
            class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon name="panel-left-close" size={16} />
          </button>
        </Tooltip>
      {/if}

      {#if !isPhone}
        <span class="min-w-0 truncate text-[12px] font-semibold tracking-[0.22em] text-text-primary uppercase">
          ZAVOD
        </span>
      {/if}
    </div>

    <div class="flex shrink-0 items-center {isPhone ? 'gap-0' : 'gap-0.5'}">
      <Tooltip text="Filter sessions" placement="bottom">
        <button
          type="button"
          onclick={handleToggleSearch}
          aria-label="Filter sessions"
          aria-expanded={archive.searchOpen || isGlobalFiltering}
          data-testid="sidebar-search-btn"
          class="inline-flex items-center justify-center rounded-md transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {archive.searchOpen ||
          isGlobalFiltering
            ? 'bg-bg-hover text-text-primary'
            : 'text-text-secondary'} {isPhone ? 'h-11 w-11' : 'h-7 w-7'}"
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
            : 'h-7 w-7'}"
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
      nodes={shell.nodeList}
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
      onQueryChange={updateGlobalQuery}
      onStatusChange={updateStatusFilter}
      onClear={clearGlobalFilter}
      onClose={() => (archive.searchOpen = false)}
    />
  {/if}

  <!-- Main sessions list (unified scroll during global search; hidden when archive is fullscreen) -->
  {#if !archive.archiveExpanded || isGlobalFiltering}
    <div
      bind:this={mainScrollEl}
      data-testid="sidebar-main-list"
      onscroll={() => {
        if (mainScrollEl && !isGlobalFiltering && !restoringMainScroll) {
          archive.mainScrollTop = mainScrollEl.scrollTop;
        }
      }}
      class="zavod-sidebar-main-list min-h-0 flex-1 overflow-y-auto overflow-x-hidden overscroll-contain px-2 pt-[6px] pb-2"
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
          <SessionCardList
            items={filteredActiveSessions}
            nodesById={shell.nodes}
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
          />

          {#if filteredArchivedSessions.length > 0}
            <div class="mt-3 border-t border-border-subtle pt-2">
              <div class="px-1.5 pb-1 text-[10px] font-medium tracking-wide text-text-muted uppercase">
                В архиве ({filteredArchivedSessions.length})
              </div>
              <SessionCardList
                items={filteredArchivedSessions}
                nodesById={shell.nodes}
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
              />
            </div>
          {/if}
        {/if}
      {:else if activeSessions.length === 0}
        <div class="px-3 py-8 text-center text-xs text-text-muted">
          Активных задач нет
        </div>
      {:else}
        <SessionCardList
          items={activeSessions}
          nodesById={shell.nodes}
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
        />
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
        onHoverChange={(hovered) => archive.setUndoHover(hovered)}
        onFocusChange={(focused) => archive.setUndoFocus(focused)}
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

  <!-- Collapsible Archive group at bottom (hidden during unified global search) -->
  {#if !isGlobalFiltering}
    <ArchiveSection
      items={archivedSessions}
      nodesById={shell.nodes}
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
  {/if}
  </div>

  <!-- Bottom Nodes & connection status footer (replaces header clutter) -->
  <SidebarNodesFooter
    wsStatus={ws.status}
    nodes={shell.nodeList}
    localNodeId={shell.localNodeId}
    shellCursor={shell.shellCursor}
    offlineNodeCount={signals.offlineNodeCount}
    {isPhone}
    {onOpenPeers}
    bind:peersButtonEl
  />
</aside>

<style>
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
  }
</style>
