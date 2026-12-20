<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { SessionSummary, UpdateState } from "../../gen/client.js";
  import { formatSidebarUpdateLabel } from "../../lib/updates.js";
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
  import type { QuotasStore } from "../../stores/quotas.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import type { WSStore } from "../../stores/ws.svelte.js";
  import { resolveQuotaContextNodeId } from "../../lib/quotas.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ArchiveErrorBannerList from "./ArchiveErrorBannerList.svelte";
  import ArchiveSection from "./ArchiveSection.svelte";
  import NodeSwitcher from "./NodeSwitcher.svelte";
  import QuotaRings from "./QuotaRings.svelte";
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
    updates?: UpdatesStore;
    quotas?: QuotasStore;
    draftNodeId?: string | null;
    isPhone?: boolean;
    onOpenCreate: (triggerEl?: HTMLElement | null) => void;
    onOpenCommandPalette?: (triggerEl?: HTMLElement | null) => void;
    onOpenPeers?: (triggerEl?: HTMLElement | null) => void;
    onOpenSettings?: (triggerEl?: HTMLElement | null) => void;
    onOpenUpdates?: (triggerEl?: HTMLElement | null) => void;
    onSelectSession: (nodeId: string, sessionId: string) => void;
    onCollapse?: () => void;
    onUndoArchive?: () => void;
    onDismissUndoToast?: () => void;
    collapseButtonEl?: HTMLButtonElement | null;
    createButtonEl?: HTMLButtonElement | null;
    peersButtonEl?: HTMLButtonElement | null;
    settingsButtonEl?: HTMLButtonElement | null;
    updatesButtonEl?: HTMLButtonElement | null;
  }

  let {
    ws,
    shell,
    session,
    archive,
    snooze,
    preferences,
    updates,
    quotas,
    draftNodeId = null,
    isPhone = false,
    onOpenCreate,
    onOpenCommandPalette,
    onOpenPeers,
    onOpenSettings,
    onOpenUpdates,
    onSelectSession,
    onCollapse,
    onUndoArchive,
    onDismissUndoToast,
    collapseButtonEl = $bindable(null),
    createButtonEl = $bindable(null),
    peersButtonEl = $bindable(null),
    settingsButtonEl = $bindable(null),
    updatesButtonEl = $bindable(null),
  }: Props = $props();

  const showUpdatesButton = $derived(Boolean(onOpenUpdates));
  const updatesBusyStates = $derived.by<UpdateState[]>(() => {
    if (!updates) return [];
    const states: UpdateState[] = [];
    for (const nodeId of updates.busyNodeIds) {
      const state = updates.statusByNode[nodeId]?.state;
      if (state) states.push(state);
    }
    return states;
  });
  const updatesIsBusy = $derived(updatesBusyStates.length > 0);
  const updatesHasAvailable = $derived(
    (updates?.availableNodeIds.length ?? 0) > 0,
  );
  const updatesHighlighted = $derived(updatesHasAvailable || updatesIsBusy);
  const updatesButtonLabel = $derived(
    formatSidebarUpdateLabel(
      updates?.availableNodeIds.length ?? 0,
      updatesBusyStates,
    ),
  );

  $effect(() => {
    if (!showUpdatesButton && updatesButtonEl !== null) {
      updatesButtonEl = null;
    }
  });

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
  let snoozeToastEl = $state<HTMLDivElement | null>(null);
  let snoozeToastPointerType: string | null = null;
  const snoozeToastPauseOwner = Symbol("snooze-undo-toast");
  let restoringMainScroll = false;
  let mainScrollRestoreSeq = 0;
  let capturedFocusRecovery: SidebarFocusRecovery | null = null;
  let focusRecoveryNonce = $state(0);

  type BottomDrawer = "" | "timed" | "keep" | "archive";
  let activeDrawer = $state<BottomDrawer>("");
  let drawerInitialized = false;
  let searchCollapsedDrawers = $state<Record<"timed" | "keep" | "archive", boolean>>({
    timed: false,
    keep: false,
    archive: false,
  });

  const wsConnected = $derived(ws.status === "connected");
  let signalsOnly = $state(false);
  let backgroundOnly = $state(false);
  const signals = $derived(
    computeSidebarSignals(
      shell.nodeList,
      shell.sessionsByNode,
      ws.status,
      shell.nodeSummarySynced,
      snooze ? (nodeId, sessionId) => snooze.get(nodeId, sessionId) !== null : undefined,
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
  const quotaContextNodeId = $derived(
    resolveQuotaContextNodeId({
      selectedNodeFilter: archive.selectedNodeFilter,
      activeSessionNodeId: session.activeNodeId,
      draftNodeId,
      localNodeId: shell.localNodeId,
      nodes: shell.nodes,
    }),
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
  const filteredVisibleActiveSessions = $derived.by(() => {
    if (!snooze) return filteredActiveSessions;
    return filteredActiveSessions.filter(
      (item) => !snooze.get(item.nodeId, item.id),
    );
  });
  const filteredSnoozedTimedSessions = $derived.by(() => {
    if (!snooze) return [];
    return filteredActiveSessions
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
  const filteredSnoozedForeverSessions = $derived.by(() => {
    if (!snooze) return [];
    return filteredActiveSessions.filter(
      (item) => snooze.get(item.nodeId, item.id)?.kind === "forever",
    );
  });

  const displayedTimedSessions = $derived(
    isGlobalFiltering ? filteredSnoozedTimedSessions : snoozedTimedSessions,
  );
  const displayedForeverSessions = $derived(
    isGlobalFiltering ? filteredSnoozedForeverSessions : snoozedForeverSessions,
  );
  const showBottomDrawers = $derived(
    !signalsOnly && !backgroundOnly && (
      (!isGlobalFiltering && archivedSessions.length > 0) ||
      (snooze && !isArchiveFullscreen && (displayedTimedSessions.length > 0 || displayedForeverSessions.length > 0))
    ),
  );
  const timedDrawerOpen = $derived(
    isGlobalFiltering
      ? displayedTimedSessions.length > 0 && !searchCollapsedDrawers.timed
      : activeDrawer === "timed",
  );
  const keepDrawerOpen = $derived(
    isGlobalFiltering
      ? displayedForeverSessions.length > 0 && !searchCollapsedDrawers.keep
      : activeDrawer === "keep",
  );
  const searchArchiveOpen = $derived(
    filteredArchivedSessions.length > 0 && !searchCollapsedDrawers.archive,
  );

  const snoozeToast = $derived(snooze?.undoToast ?? null);
  const snoozeToastId = $derived(snoozeToast?.id ?? 0);
  const snoozeToastRemaining = $derived.by(() => {
    if (!snoozeToast || snoozeToast.durationMs <= 0) return 1;
    const raw = Math.max(
      0,
      Math.min(1, snoozeToast.remainingMs / snoozeToast.durationMs),
    );
    if (
      typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ) {
      return Math.ceil(raw * 13) / 13;
    }
    return raw;
  });

  function setActiveDrawer(next: BottomDrawer): void {
    activeDrawer = next;
    if (snooze) {
      snooze.timedOpen = next === "timed";
      snooze.foreverOpen = next === "keep";
    }
    if (archive.archiveOpen !== (next === "archive")) {
      archive.archiveOpen = next === "archive";
    }
    if (next !== "archive" && archive.archiveExpanded) {
      archive.archiveExpanded = false;
    }
  }

  function toggleDrawer(key: "timed" | "keep" | "archive"): void {
    if (isGlobalFiltering) {
      searchCollapsedDrawers = {
        ...searchCollapsedDrawers,
        [key]: !searchCollapsedDrawers[key],
      };
      return;
    }
    setActiveDrawer(activeDrawer === key ? "" : key);
  }

  // Initialize activeDrawer from persisted stores and stay aligned if archive.archiveOpen changes externally.
  $effect.pre(() => {
    const archOpen = archive.archiveOpen;
    const timedOpen = snooze?.timedOpen ?? false;
    const keepOpen = snooze?.foreverOpen ?? false;
    untrack(() => {
      if (!drawerInitialized) {
        drawerInitialized = true;
        activeDrawer = archOpen
          ? "archive"
          : timedOpen
            ? "timed"
            : keepOpen
              ? "keep"
              : "";
        return;
      }
      if (archOpen && activeDrawer !== "archive") {
        setActiveDrawer("archive");
      } else if (!archOpen && activeDrawer === "archive") {
        activeDrawer = "";
      }
    });
  });

  // Reset search-only manual drawer collapses when search clears so activeDrawer restores cleanly.
  let wasGlobalFiltering = false;
  $effect(() => {
    const filtering = isGlobalFiltering;
    if (wasGlobalFiltering && !filtering) {
      searchCollapsedDrawers = { timed: false, keep: false, archive: false };
    }
    wasGlobalFiltering = filtering;
  });

  // Idempotent sync for standalone Sidebar mounts; App.svelte also runs this
  // globally so auto-wake works when the sidebar is collapsed.
  $effect(() => {
    if (!snooze) return;
    const allSessions: SessionSummary[] = [];
    for (const list of Object.values(shell.sessionsByNode)) {
      for (const item of list) {
        allSessions.push(item);
      }
    }
    untrack(() => {
      snooze.syncAutoWake(allSessions);
    });
  });

  function isSnoozeToastHoveredNow(el: HTMLElement): boolean {
    if (snoozeToastPointerType === "touch") return false;
    if (
      snoozeToastPointerType === null &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(any-hover: none)").matches
    ) {
      return false;
    }
    return el.matches(":hover");
  }

  function handleSnoozeToastPointerEnter(event: PointerEvent): void {
    snoozeToastPointerType = event.pointerType;
    snooze?.setUndoHover(event.pointerType !== "touch", snoozeToastPauseOwner);
  }

  function handleSnoozeToastPointerMove(event: PointerEvent): void {
    if (event.pointerType === "touch") {
      snoozeToastPointerType = "touch";
      snooze?.setUndoHover(false, snoozeToastPauseOwner);
      return;
    }
    if (snoozeToastPointerType === "touch") {
      snoozeToastPointerType = event.pointerType;
      snooze?.setUndoHover(true, snoozeToastPauseOwner);
    }
  }

  function handleSnoozeToastPointerDown(event: PointerEvent): void {
    snoozeToastPointerType = event.pointerType;
    if (event.pointerType === "touch") {
      snooze?.setUndoHover(false, snoozeToastPauseOwner);
    }
  }

  function handleSnoozeToastPointerLeave(): void {
    snooze?.setUndoHover(false, snoozeToastPauseOwner);
  }

  function handleSnoozeToastFocusOut(event: FocusEvent): void {
    const current = event.currentTarget as HTMLElement | null;
    const related = event.relatedTarget as Node | null;
    if (current && related && current.contains(related)) return;
    snooze?.setUndoFocus(false, snoozeToastPauseOwner);
  }

  $effect(() => {
    if (!snoozeToastEl || !snooze) return;
    return () => {
      snoozeToastPointerType = null;
      untrack(() => {
        snooze.setUndoHover(false, snoozeToastPauseOwner);
        snooze.setUndoFocus(false, snoozeToastPauseOwner);
      });
    };
  });

  $effect(() => {
    const el = snoozeToastEl;
    const id = snoozeToastId;
    if (!el || id <= 0 || !snooze) return;
    untrack(() => {
      snooze.setUndoHover(isSnoozeToastHoveredNow(el), snoozeToastPauseOwner);
      const active = document.activeElement;
      snooze.setUndoFocus(active !== null && el.contains(active), snoozeToastPauseOwner);
    });
  });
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

  let nowMs = $state(Date.now());
  const needsAgeClock = $derived(
    !wsConnected ||
      signals.offlineNodeCount > 0 ||
      signals.awaitingSyncNodeCount > 0 ||
      signals.result > 0 ||
      signals.running > 0 ||
      signals.waiting > 0,
  );
  $effect(() => {
    if (!needsAgeClock) {
      return;
    }
    nowMs = Date.now();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 30_000);
    const onVisibilityChange = () => {
      if (document.visibilityState === "visible") {
        nowMs = Date.now();
      }
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisibilityChange);
    };
  });

  let prevNodeFilter: string | null = null;
  let prevHasArchived = false;

  function trackSidebarFocusDeps(): void {
    void signalsOnly;
    void backgroundOnly;
    void signals.schedules;
    void activeSessions;
    void archivedSessions;
    void visibleActiveSessions;
    void filteredActiveSessions;
    void filteredVisibleActiveSessions;
    void filteredArchivedSessions;
    void snoozedTimedSessions;
    void snoozedForeverSessions;
    void snooze?.entries;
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
    snooze?.dismissUndo();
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
    snooze?.dismissUndo();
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

{#snippet cardList(items: readonly SessionSummary[], showStatusGaps = false)}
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
    {nowMs}
    {wsConnected}
    {isPhone}
    {archive}
    {snooze}
    isTitleGenerating={(nodeId, sessionId) => session.isTitleGenerating(nodeId, sessionId)}
    {showStatusGaps}
    gapClass="flex flex-col gap-[0.375rem]"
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
      : 'gap-2 pr-[0.75rem] pl-[0.375rem]'}"
  >
    <div class="flex min-w-0 flex-1 items-center gap-[0.375rem] overflow-hidden">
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
              : 'h-[1.875rem] w-[1.875rem]'}"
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
            class="min-w-0 truncate rounded-md px-0 py-0.5 text-[0.6875rem] font-bold tracking-[0.24em] text-[#bdbeb8] uppercase transition-colors hover:text-text-primary cursor-pointer"
          >
            ZAVOD
          </button>
        </Tooltip>
      {/if}
    </div>

    <div class="flex shrink-0 items-center {isPhone ? 'gap-0' : 'gap-[0.5rem]'}">
      <Tooltip text={onOpenCommandPalette ? "Найти сессию или настройку (⌘K)" : "Filter sessions"} placement="bottom">
        <button
          bind:this={searchButtonEl}
          type="button"
          onclick={() => {
            if (!onOpenCommandPalette) { signalsOnly = false; backgroundOnly = false; }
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
            : 'text-text-secondary'} {isPhone ? 'h-11 w-11' : 'h-[1.875rem] w-[1.875rem]'}"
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
            : 'h-[1.875rem] w-[1.875rem]'}"
        >
          <Icon name="plus" size={17} />
        </button>
      </Tooltip>
    </div>
  </div>

  {#if signals.background || signals.schedules || backgroundOnly || signalsOnly}
    <div class="flex shrink-0 flex-wrap items-center gap-1 border-b border-border-subtle px-2 py-1">
      {#if signals.background || backgroundOnly}
        <button type="button" aria-pressed={backgroundOnly} data-testid="sidebar-background-filter"
          onclick={() => { signalsOnly = false; backgroundOnly = !backgroundOnly; }}
          class="shrink-0 cursor-pointer rounded-md px-1.5 text-xs font-medium text-accent hover:bg-white/5 {backgroundOnly ? 'bg-white/10' : ''} {isPhone ? 'h-11' : 'h-8'}">
          Фон · {signals.background?.length ?? 0}
          {#if signals.backgroundWaiting}<span class="text-status-waiting"> · Нужен ответ</span>{/if}
        </button>
      {/if}
      {#if signals.schedules || signalsOnly}
        <button
          type="button"
          data-testid="sidebar-schedule-filter"
          aria-pressed={signalsOnly}
          aria-label={(signalsOnly ? "Сбросить фильтр сигналов" : `Сигналы на доступных машинах, сессий — ${signals.schedules?.length}`) + (signals.scheduleFailure ? ", есть сбой проверки" : "")}
          onclick={() => { backgroundOnly = false; signalsOnly = !signalsOnly; }}
          class="inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-md px-1.5 text-xs font-medium {signals.scheduleFailure ? 'text-status-danger' : 'text-accent'} hover:bg-white/5 {signalsOnly ? 'bg-white/10' : ''} {isPhone ? 'h-11' : 'h-8'}"
        >
          <Icon name={signalsOnly ? "x" : signals.scheduleFailure ? "triangle-alert" : "bell"} size={14} />
          <span>Сигналы</span>
          <span class="tabular-nums">{signals.schedules?.length ?? 0}</span>
        </button>
      {/if}
    </div>
  {/if}

  <div
    data-testid="sidebar-body"
    class="zavod-sidebar-body relative flex min-h-0 flex-1 flex-col overflow-hidden"
  >
  {#if signalsOnly || backgroundOnly}
    <div data-testid="sidebar-schedule-results" class="zavod-sidebar-main-list min-h-0 flex-1 overflow-y-auto overflow-x-hidden overscroll-contain">
      {#if signals.offlineNodeCount || signals.awaitingSyncNodeCount || signals.wsDisconnected}
        <p role="status" class="px-1 pb-2 text-xs text-status-warning">
          Список неполный. {signals.wsDisconnected ? "Нет связи с сервером." : "Нет актуальных данных."}
          {#each displayNodeList as node (node.nodeId)}
            {#if node.state !== "online"}<span class="block">Нет связи с машиной «{node.name}».</span>{/if}
          {/each}
        </p>
      {:else}
        <p class="px-1 pb-2 text-xs text-text-secondary">Все машины · включая отложенные</p>
      {/if}
      {#if backgroundOnly}
        <div class="mb-2 flex items-center justify-between px-1 text-xs">
          <span>Фоновые разговоры</span>
          <button class="cursor-pointer rounded-md px-2 py-2 text-accent hover:bg-white/5" onclick={() => backgroundOnly = false}>К ручным</button>
        </div>
        {@render cardList(signals.background ?? [])}
      {:else if signals.schedules}
        {@render cardList(signals.schedules)}
      {:else}
        <p role="status" class="px-2 py-4 text-xs text-text-secondary">На доступных машинах нет сигналов.</p>
      {/if}
    </div>
  {:else}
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
      {nowMs}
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
        <div class="mb-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-[0.6875rem] text-status-danger">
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
          {#if filteredVisibleActiveSessions.length > 0}
            {@render cardList(filteredVisibleActiveSessions, true)}
          {/if}

          {#if filteredArchivedSessions.length > 0}
            <div class="zavod-sidebar-archived-group">
              <button
                type="button"
                data-testid="sidebar-search-archive-toggle"
                aria-expanded={searchArchiveOpen}
                onclick={() => toggleDrawer("archive")}
                class="zavod-sidebar-archived-label flex w-full items-center justify-between gap-2 rounded-[0.3125rem] text-left cursor-pointer hover:text-text-primary"
              >
                <span class="flex min-w-0 items-center gap-1.5">
                  <Icon
                    name={searchArchiveOpen ? "chevron-down" : "chevron-right"}
                    size={12}
                    class="text-text-muted"
                  />
                  <span>В архиве ({filteredArchivedSessions.length})</span>
                </span>
              </button>
              {#if searchArchiveOpen}
                {@render cardList(filteredArchivedSessions)}
              {/if}
            </div>
          {/if}
        {/if}
      {:else if visibleActiveSessions.length === 0}
        <div class="px-3 py-8 text-center text-xs text-text-muted">
          Активных задач нет
        </div>
      {:else}
        {@render cardList(visibleActiveSessions, true)}
      {/if}
    </div>
  {/if}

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

  {#if snooze?.errorNotice}
    <div
      role="alert"
      data-testid="snooze-error-notice"
      class="mx-2 mb-1.5 flex items-center justify-between gap-2 rounded-[0.5rem] border border-red-500/25 bg-[#251a1a] px-2.5 py-1.5 text-[0.75rem] text-[#f2b8b5]"
    >
      <span class="min-w-0 truncate">{snooze.errorNotice}</span>
      <button
        type="button"
        aria-label="Скрыть уведомление"
        onclick={() => snooze.dismissError()}
        class="shrink-0 rounded px-1 text-[#f2b8b5]/80 hover:bg-white/10 hover:text-white cursor-pointer"
      >
        ×
      </button>
    </div>
  {/if}

  {#if snooze && snoozeToast}
    <div
      bind:this={snoozeToastEl}
      role="status"
      aria-live="polite"
      data-testid="snooze-undo-toast"
      data-paused={snoozeToast.paused ? "true" : "false"}
      onpointerenter={handleSnoozeToastPointerEnter}
      onpointermove={handleSnoozeToastPointerMove}
      onpointerdown={handleSnoozeToastPointerDown}
      onpointerleave={handleSnoozeToastPointerLeave}
      onfocusin={() => snooze.setUndoFocus(true, snoozeToastPauseOwner)}
      onfocusout={handleSnoozeToastFocusOut}
      class="zavod-snooze-toast"
    >
      <div class="flex items-center justify-between gap-2 {isPhone ? 'min-h-[44px]' : 'min-h-[2.125rem]'}">
        <span data-testid="snooze-undo-message" class="min-w-0 truncate">
          {snoozeToast.message}
        </span>
        <div class="flex shrink-0 items-center gap-0.5">
          <button
            type="button"
            data-testid="snooze-undo-btn"
            onclick={() => snooze.undoLast()}
            class="zavod-snooze-toast-undo shrink-0 rounded-[0.25rem] px-2 font-medium text-[#9bc6b2] transition-colors hover:bg-white/10 cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-[1.625rem]'}"
          >
            Отменить
          </button>
          <button
            type="button"
            data-testid="snooze-undo-dismiss-btn"
            aria-label="Закрыть уведомление"
            onclick={() => snooze.dismissUndo(snoozeToast.id)}
            class="inline-flex shrink-0 items-center justify-center rounded-[0.25rem] text-[#9b9e9a] transition-colors hover:bg-white/10 hover:text-[#ecebe6] cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-[1.625rem] w-[1.625rem]'}"
          >
            <Icon name="x" size={13} />
          </button>
        </div>
      </div>
      <div
        data-testid="snooze-undo-progress"
        aria-hidden="true"
        style="--remaining: {snoozeToastRemaining};"
        class="zavod-snooze-toast-progress"
      ></div>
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

  <!-- Collapsible Snooze & Archive drawers at bottom (mutually exclusive outside search; matching drawers auto-open during search) -->
  {#if showBottomDrawers}
    <div class="flex shrink-0 flex-col border-t border-border-subtle bg-bg-panel py-[0.25rem] {isArchiveFullscreen ? 'min-h-0 flex-1 border-t-0 py-0' : ''}">
      {#if !isArchiveFullscreen && snooze}
        {#if displayedTimedSessions.length > 0}
          <section
            data-testid="snoozed-timed-section"
            aria-label="Отложено"
            class="flex shrink-0 flex-col bg-bg-panel"
          >
            <div class={isPhone ? "px-2 py-1" : "px-[0.5rem]"}>
              <button
                type="button"
                data-testid="snoozed-timed-toggle"
                aria-expanded={timedDrawerOpen}
                onclick={() => toggleDrawer("timed")}
                class="flex w-full items-center justify-between gap-2 rounded-[0.3125rem] text-left text-[0.8125rem] leading-[1.125rem] text-[#c5c8c5] transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] px-2'
                  : 'h-[2.125rem] pl-[0.375rem] pr-[0.5rem]'}"
              >
                <span class="flex min-w-0 items-center gap-[0.5rem]">
                  <Icon name={timedDrawerOpen ? "chevron-down" : "chevron-right"} size={14} class="text-text-muted" />
                  <span class="truncate">Отложено</span>
                </span>
                <span class="shrink-0 text-[0.75rem] tabular-nums text-text-muted">{displayedTimedSessions.length}</span>
              </button>
            </div>
            {#if timedDrawerOpen}
              <div class="max-h-[30dvh] overflow-y-auto px-2 pb-2">
                {@render cardList(displayedTimedSessions)}
              </div>
            {/if}
          </section>
        {/if}

        {#if displayedForeverSessions.length > 0}
          <section
            data-testid="snoozed-forever-section"
            aria-label="Без срока"
            class="flex shrink-0 flex-col bg-bg-panel"
          >
            <div class={isPhone ? "px-2 py-1" : "px-[0.5rem]"}>
              <button
                type="button"
                data-testid="snoozed-forever-toggle"
                aria-expanded={keepDrawerOpen}
                onclick={() => toggleDrawer("keep")}
                class="flex w-full items-center justify-between gap-2 rounded-[0.3125rem] text-left text-[0.8125rem] leading-[1.125rem] text-[#c5c8c5] transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] px-2'
                  : 'h-[2.125rem] pl-[0.375rem] pr-[0.5rem]'}"
              >
                <span class="flex min-w-0 items-center gap-[0.5rem]">
                  <Icon name={keepDrawerOpen ? "chevron-down" : "chevron-right"} size={14} class="text-text-muted" />
                  <span class="truncate">Без срока</span>
                </span>
                <span class="shrink-0 text-[0.75rem] tabular-nums text-text-muted">{displayedForeverSessions.length}</span>
              </button>
            </div>
            {#if keepDrawerOpen}
              <div class="max-h-[30dvh] overflow-y-auto px-2 pb-2">
                {@render cardList(displayedForeverSessions)}
              </div>
            {/if}
          </section>
        {/if}
      {/if}

      {#if !isGlobalFiltering}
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
          {nowMs}
          {wsConnected}
          {isPhone}
          {archive}
          isTitleGenerating={(nodeId, sessionId) => session.isTitleGenerating(nodeId, sessionId)}
          onSelect={onSelectSession}
          onArchive={handleArchiveItem}
          onRestore={handleRestoreItem}
          onToggleOpen={(nextOpen) => setActiveDrawer(nextOpen ? "archive" : "")}
          onCollapseFocusRecover={handleArchiveCollapseFocusRecover}
        />
      {/if}
    </div>
  {/if}
  </div>

  <!-- Utility footer: icon-only Settings & Updates grouped on left, quota rings on right -->
  {#if onOpenSettings || showUpdatesButton || quotas}
    <div
      data-testid="sidebar-nodes-footer"
      data-phone={isPhone ? "true" : "false"}
      class="zavod-sidebar-footer shrink-0"
    >
      <div class="flex items-center gap-1" data-testid="sidebar-footer-actions">
        {#if onOpenSettings}
          <Tooltip text="Настройки" placement="top">
            <button
              bind:this={settingsButtonEl}
              type="button"
              onclick={(e) => onOpenSettings(e.currentTarget)}
              aria-label="Настройки"
              data-testid="sidebar-settings-btn"
              class="zavod-sidebar-footer-icon-btn zavod-sidebar-settings-btn {isPhone
                ? 'is-phone'
                : ''}"
            >
              <Icon name="settings" size={18} class="shrink-0" />
            </button>
          </Tooltip>
        {/if}

        {#if showUpdatesButton && onOpenUpdates}
          <Tooltip text={updatesButtonLabel} placement="top">
            <button
              bind:this={updatesButtonEl}
              type="button"
              onclick={(e) => onOpenUpdates(e.currentTarget)}
              aria-label={updatesButtonLabel}
              data-testid="sidebar-updates-btn"
              data-has-update={updatesHasAvailable ? "true" : "false"}
              data-busy={updatesIsBusy ? "true" : "false"}
              class="zavod-sidebar-footer-icon-btn zavod-sidebar-updates-icon-btn relative {isPhone
                ? 'is-phone'
                : ''}"
            >
              {#if updatesIsBusy}
                <Icon
                  name="loader-circle"
                  size={18}
                  class="shrink-0 animate-spin text-accent"
                />
              {:else}
                <Icon
                  name="circle-arrow-up"
                  size={18}
                  class="shrink-0 {updatesHighlighted
                    ? 'text-accent'
                    : 'text-text-muted'}"
                />
              {/if}
              {#if updatesHasAvailable && !updatesIsBusy}
                <span
                  data-testid="sidebar-updates-dot"
                  aria-hidden="true"
                  class="pointer-events-none absolute top-[6px] right-[6px] h-[6px] w-[6px] rounded-full bg-[#94c7f2]"
                ></span>
              {/if}
            </button>
          </Tooltip>
        {/if}
      </div>

      <div class="flex min-w-0 items-center gap-1.5" data-testid="sidebar-footer-right">
        {#if quotas}
          <QuotaRings
            {quotas}
            nodes={displayNodeList}
            nodesById={displayNodesById}
            contextNodeId={quotaContextNodeId}
            {isPhone}
          />
        {/if}
      </div>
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
    padding: 0.375rem 0.5rem;
    overflow-anchor: none;
  }

  .zavod-sidebar-archived-group {
    margin-top: 0.8125rem;
    border-top: 1px solid #383938;
    padding-top: 0.5rem;
  }

  .zavod-sidebar-archived-label {
    padding: 0 0.375rem 0.3125rem;
    font-size: 0.6875rem;
    font-weight: 500;
    letter-spacing: 0.03em;
    color: var(--chalk-3, #999992);
    text-transform: uppercase;
  }

  .zavod-snooze-toast {
    position: relative;
    flex-shrink: 0;
    margin: 0 0.5rem 0.375rem;
    padding: 0 0.25rem 1px 0.625rem;
    border: 1px solid rgba(255, 255, 255, 0.1);
    border-radius: 0.375rem;
    overflow: hidden;
    background: rgba(36, 37, 36, 0.95);
    backdrop-filter: blur(14px);
    color: #e3e3e1;
    font: 0.8125rem/1.125rem system-ui;
    box-shadow: 0 2px 10px rgba(0, 0, 0, 0.33);
  }

  .zavod-snooze-toast-progress {
    position: absolute;
    left: 0;
    right: 0;
    bottom: 0;
    height: 2px;
    background: #9bc6b2;
    transform-origin: left;
    transform: scaleX(var(--remaining, 1));
  }

  .zavod-sidebar-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    height: 3rem;
    min-height: 3rem;
    border-top: 1px solid var(--seam, rgba(240, 236, 224, 0.07));
    padding: 0 0.5rem;
    color: var(--chalk, #ecebe6);
    font-size: 0.75rem;
    line-height: 1.125rem;
  }

  .zavod-sidebar-footer[data-phone="true"] {
    height: auto;
    min-height: 52px;
    padding: 0.25rem 0.5rem;
  }

  .zavod-sidebar-footer-icon-btn {
    display: inline-flex;
    width: 38px;
    height: 38px;
    align-items: center;
    justify-content: center;
    border: 0;
    border-radius: 0.5rem;
    background: transparent;
    padding: 0;
    color: var(--chalk-3, #999992);
    cursor: pointer;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-sidebar-footer-icon-btn.is-phone {
    width: 44px;
    height: 44px;
    min-width: 44px;
    min-height: 44px;
  }

  .zavod-sidebar-footer-icon-btn:hover {
    background: var(--zavod-bg-hover, rgba(240, 236, 224, 0.035));
    color: var(--chalk, #ecebe6);
  }

  .zavod-sidebar-footer-icon-btn:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .zavod-sidebar-updates-icon-btn[data-has-update="false"][data-busy="false"]:hover :global(svg) {
    color: var(--chalk, #ecebe6);
  }

  button.zavod-sidebar-collapse-btn:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-sidebar-footer-icon-btn {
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
      min-height: 4.5rem;
      padding-top: 0.25rem;
      padding-bottom: 0.25rem;
    }
    .zavod-sidebar-footer {
      height: 2.5rem;
      min-height: 2.5rem;
    }
  }
</style>
