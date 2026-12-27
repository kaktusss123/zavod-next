<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, onMount, setContext, tick, untrack } from "svelte";
  import type { AttachmentRef, Schemas, SessionSummary } from "./gen/client.js";
  import AttachmentPreviewModal from "./components/feed/AttachmentPreviewModal.svelte";
  import DiscussionOffer from "./components/feed/DiscussionOffer.svelte";
  import Composer from "./components/feed/Composer.svelte";
  import DialogsPanel from "./components/feed/DialogsPanel.svelte";
  import FeedPlanStrip from "./components/feed/FeedPlanStrip.svelte";
  import ForkSessionModal, {
    type ForkModalTarget,
  } from "./components/feed/ForkSessionModal.svelte";
  import type { XRayMessage } from "./lib/xray.js";
  import StartupChecklist from "./components/feed/StartupChecklist.svelte";
  import StatusBanners from "./components/feed/StatusBanners.svelte";
  import StreamFeed from "./components/feed/StreamFeed.svelte";
  import UserMessageBubble from "./components/feed/UserMessageBubble.svelte";
  import FileViewerModal from "./components/inspector/FileViewerModal.svelte";
  import ChangesTab, {
    type OpenDiffFileRequest,
  } from "./components/inspector/ChangesTab.svelte";
  import FloatingDetails from "./components/inspector/FloatingDetails.svelte";
  import RightInspector, {
    type InspectorTab,
  } from "./components/inspector/RightInspector.svelte";
  import SubagentTab from "./components/inspector/SubagentTab.svelte";
  import CommandPalette from "./components/search/CommandPalette.svelte";
  import SessionSearchBar from "./components/search/SessionSearchBar.svelte";
  import ArchiveConfirmModal from "./components/sidebar/ArchiveConfirmModal.svelte";
  import ArchiveErrorBannerList from "./components/sidebar/ArchiveErrorBannerList.svelte";
  import PeersModal from "./components/sidebar/PeersModal.svelte";
  import SettingsModal from "./components/settings/SettingsModal.svelte";
  import Sidebar from "./components/sidebar/Sidebar.svelte";
  import UndoToast from "./components/sidebar/UndoToast.svelte";
  import UpdatesModal from "./components/sidebar/UpdatesModal.svelte";
  import CommandIntakeStatus from "./components/ui/CommandIntakeStatus.svelte";
  import AppHeader from "./components/ui/AppHeader.svelte";
  import Button from "./components/ui/Button.svelte";
  import ChangeRequestLinkDialog from "./components/ui/ChangeRequestLinkDialog.svelte";
  import Icon from "./components/ui/Icon.svelte";
  import SidePanel from "./components/ui/SidePanel.svelte";
  import {
    buildSentAttachmentPreviewTarget,
    type AttachmentPreviewTarget,
  } from "./lib/attachmentPreview.js";
  import { probeJiraConnection } from "./lib/atlassianStatusCache.svelte.js";
  import {
    BackgroundNotificationTracker,
    dispatchBrowserNotification,
    installNotificationAudioUnlock,
    isPageInBackground,
  } from "./lib/backgroundNotifications.js";
  import { changeRequestEditor, storedChangeRequestUrl, type ChangeRequestEditor } from "./lib/crq.js";
  import {
    hasActiveDialogPopup,
    hasActivePermissionSurface,
    hasVisibleDialogSurface,
    isDialogReadyForDecision,
  } from "./lib/dialogReconciliation.js";
  import { isAddressedQuestionDialog, isRepeatedQuestionTap } from "./lib/dialogAnswers.js";
  import { buildFeedQueueView } from "./lib/feedQueueView.js";
  import type { FirstSendHandoff } from "./lib/firstSendState.js";
  import {
    hasConfirmedNodeCatalog,
    pickInitialDraftNodeId,
  } from "./lib/firstSendTarget.js";
  import {
    hasExternalTextSelection,
    isFocusableElement,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "./lib/focus.js";
  import {
    classifyMarkdownHref,
    resolveMarkdownFileTarget,
    type FileLinkCandidate,
  } from "./lib/markdown.js";
  import {
    buildSearchPaletteResults,
    type PaletteItem,
    type SearchPaletteResult,
  } from "./lib/searchPalette.js";
  import { getArchiveBlockReason } from "./lib/archivePolicy.js";
  import { isMacPlatform } from "./lib/composerActions.js";
  import {
    computeSidebarSignals,
    getNodeSummaryFreshness,
    isPendingLaunchSessionId,
    parsePendingLaunchCommandId,
    sessionAddressKey,
  } from "./lib/sessionList.js";
  import {
    buildSidebarSessionLists,
    hasDraftFailure,
    hasShellAdvancedSinceSend,
    pickNextInboxSession,
    projectSessionsByNode,
    type OptimisticDispatchedEntry,
  } from "./lib/sidebarListView.js";
  import {
    SessionNavigationController,
    type NavFileSnapshot,
    type NavStepSnapshot,
    type NavigationReturnSummary,
  } from "./lib/sessionNavigation.js";
  import {
    reconcileActiveSearchMatch,
    searchSessionTurns,
  } from "./lib/sessionSearch.js";
  import {
    isLocalNode,
    resolveLocalNodeId,
  } from "./lib/nodeIcons.js";
  import {
    resolveDiscussionFilterModel,
    resolveSessionModelLabel,
  } from "./lib/schedulePresentation.js";
  import { findLastTurnLaunchSettings } from "./lib/sessionRuntimeSettings.js";
  import { canOfferProcessRestart } from "./lib/queuePresentation.js";
  import type { SettingsSectionId } from "./lib/settingsCatalog.js";
  import { ShellFocusController } from "./lib/shellFocus.js";
  import {
    buildDraftStartupChecklist,
    buildLiveSessionStartupChecklist,
  } from "./lib/startupChecklist.js";
  import { resolveClarificationTarget } from "./lib/steerTarget.js";
  import { visualizationReader } from "./lib/visualization.js";
  import { getSessionWriteDisabledReason } from "./lib/writeAccess.js";
  import type { InputMode } from "./stores/composer.svelte.js";
  import {
    applyNodeAliasesToList,
    normalizeTriggerModel,
  } from "./stores/preferences.svelte.js";
  import { createAppStores, type AppStores } from "./stores/app.svelte.js";
  import {
    buildHostRootIdentity,
    buildProjectRootIdentity,
    buildSessionRootIdentity,
    isFileRootStillAuthorized,
  } from "./stores/inspector.svelte.js";
  import {
    LayoutStore,
    measureSystemScrollbarWidth,
  } from "./stores/layout.svelte.js";

  interface Props {
    stores?: AppStores;
    layout?: LayoutStore;
    autoStart?: boolean;
  }

  let {
    stores: externalStores,
    layout: externalLayout,
    autoStart = true,
  }: Props = $props();

  // Optional external stores/layout allow deterministic component testing.
  // svelte-ignore state_referenced_locally
  const ownsStores = !externalStores;
  // svelte-ignore state_referenced_locally
  const app = externalStores ?? createAppStores();
  setContext(visualizationReader, app.api.readSessionFile);
  // svelte-ignore state_referenced_locally
  const layout = externalLayout ?? new LayoutStore();

  let peersModalOpen = $state(false);
  let settingsModalOpen = $state(false);
  let updatesModalOpen = $state(false);
  let feedPreviewTarget = $state<AttachmentPreviewTarget | null>(null);
  let changeRequestEdit = $state<symbol | null>(null);
  let feedPreviewTriggerEl: HTMLElement | null = null;
  let settingsInitialSection = $state<SettingsSectionId>("agents");
  let settingsInitialField = $state<string | null>(null);
  let jiraLoginNodeId = $state<string | null>(null);
  let integrationRestartSessionKey = $state<string | null>(null);
  let inspectorTab = $state<InspectorTab>("workspace");

  let paletteOpen = $state(false);
  let paletteQuery = $state("");
  let paletteNodeFilter = $state<string>("all");
  let paletteSelectedIndex = $state(0);
  let paletteScrollTop = $state(0);
  let paletteSelectQueryOnOpen = $state(false);
  let paletteServerHits = $state<readonly Schemas["SessionSearchHit"][]>([]);
  let paletteServerSearchLoading = $state(false);
  let syncedSettingsNodeId = $state<string | null>(null);
  let settingsLoadInFlightNodeId: string | null = null;
  let pendingPhraseJumpTurnId = $state<string | null>(null);
  const backgroundNotificationTracker = new BackgroundNotificationTracker();
  let recentSessionKeys = $state<string[]>([]);

  let localSearchOpen = $state(false);
  let localSearchQuery = $state("");
  let localSearchIncludeTools = $state(false);
  let localSearchActiveMatchKey = $state<string | null>(null);
  let localSearchActiveMatchIndex = $state(0);
  let localSearchJumpSeq = $state(0);
  let preSearchFocusEl: HTMLElement | null = null;
  let navigationNotice = $state<string | null>(null);
  let pendingFileRestore = $state<{
    readonly restoreToken: number;
    readonly file: NavFileSnapshot;
  } | null>(null);

  let fileViewerRef = $state<{ openInFileSearch(): Promise<void> } | null>(null);
  let floatingDetailsRef = $state<{ closeTransientPopover(): void } | null>(null);
  let rightInspectorRef = $state<{ openSubagentSearch(): boolean } | null>(null);
  let subagentDrawerTabRef = $state<{
    openSearch(): boolean;
    isSearchOpen(): boolean;
    closeSearch(restoreFocus?: boolean): void;
  } | null>(null);
  let subagentDrawerOpen = $state(false);
  let subagentDrawerEl = $state<HTMLElement | null>(null);
  let subagentDrawerReturnEl: HTMLElement | null = null;
  let sessionSearchRef = $state<{ focusInput(selectAll?: boolean): Promise<void> } | null>(
    null,
  );
  let streamFeedRef = $state<{
    jumpToPlanEntry(entryId: string, stepTitle: string): void;
    jumpToTurn(turnId: string): boolean;
  } | null>(null);

  const navigation = new SessionNavigationController(
    app.session,
    app.readingState,
  );
  let navReturn = $state<NavigationReturnSummary>(navigation.getReturnSummary());
  let feedRegionEl = $state<HTMLDivElement | null>(null);
  let composerRegionEl = $state<HTMLDivElement | null>(null);
  let composerTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let header = $state<ReturnType<typeof AppHeader>>();
  const offer = $derived(header?.discussionOffer());
  let remoteTriggerSettings = $state<
    Record<
      string,
      {
        readonly nodeEpoch?: string;
        readonly loaded: boolean;
        readonly loading: boolean;
        readonly triggerModel?: Schemas["TriggerModel"];
      }
    >
  >({});
  let remoteTriggerSettingsGen = 0;

  function invalidateRemoteTriggerSettings(): void {
    remoteTriggerSettingsGen += 1;
    remoteTriggerSettings = {};
  }

  async function ensureRemoteTriggerSettings(nodeId: string): Promise<void> {
    const target = untrack(() => {
      const localId = resolveLocalNodeId(app.shell.nodeList, app.shell.localNodeId);
      if (!nodeId || nodeId === localId) return null;
      const node = app.shell.getNode(nodeId);
      if (
        !node ||
        node.state !== "online" ||
        node.supportsNodeSettings !== true ||
        !app.api.getNodeSettings
      ) {
        return null;
      }
      const existing = remoteTriggerSettings[nodeId];
      if (
        existing &&
        existing.nodeEpoch === node.nodeEpoch &&
        (existing.loaded || existing.loading)
      ) {
        return null;
      }
      return node;
    });
    if (!target) return;
    const gen = remoteTriggerSettingsGen;
    const epoch = target.nodeEpoch;
    remoteTriggerSettings = {
      ...remoteTriggerSettings,
      [nodeId]: { nodeEpoch: epoch, loaded: false, loading: true },
    };
    try {
      const res = await app.api.getNodeSettings!(nodeId);
      if (gen !== remoteTriggerSettingsGen) return;
      if (remoteTriggerSettings[nodeId]?.nodeEpoch !== epoch) return;
      remoteTriggerSettings = {
        ...remoteTriggerSettings,
        [nodeId]: {
          nodeEpoch: epoch,
          loaded: true,
          loading: false,
          triggerModel: normalizeTriggerModel(res.settings?.triggerModel),
        },
      };
    } catch {
      if (gen !== remoteTriggerSettingsGen) return;
      const current = remoteTriggerSettings[nodeId];
      if (current?.loading && current.nodeEpoch === epoch) {
        const next = { ...remoteTriggerSettings };
        delete next[nodeId];
        remoteTriggerSettings = next;
      }
    }
  }
  let composerRef = $state<{
    handleStopSession(): boolean;
    hasOpenOverlay(): boolean;
    appendScheduleQuote(node: string, id: string, text: string): boolean;
  } | null>(null);
  let composerGliding = $state(false);
  let visualViewportHeight = $state<number | null>(null);
  let justSubmittedSession = $state<{
    nodeId: string;
    sessionId: string;
    handoff?: FirstSendHandoff;
  } | null>(null);
  let lastReconciledSnapshot = { key: "", rev: 0 };
  let leftOpenBtn = $state<HTMLButtonElement | null>(null);
  let leftCollapseBtn = $state<HTMLButtonElement | null>(null);
  let leftCreateBtn = $state<HTMLButtonElement | null>(null);
  let leftPeersBtn = $state<HTMLButtonElement | null>(null);
  let leftSettingsBtn = $state<HTMLButtonElement | null>(null);
  let leftUpdatesBtn = $state<HTMLButtonElement | null>(null);
  let rightOpenBtn = $state<HTMLButtonElement | null>(null);
  let rightCloseBtn = $state<HTMLButtonElement | null>(null);

  let forkTarget = $state<ForkModalTarget | null>(null);
  let forkTriggerEl: HTMLElement | null = null;
  let forkSubmitting = $state(false);
  let forkError = $state<string | null>(null);

  const hasOpenModal = () =>
    peersModalOpen ||
    settingsModalOpen ||
    updatesModalOpen ||
    paletteOpen ||
    feedPreviewTarget !== null ||
    forkTarget !== null ||
    changeRequestEdit !== null ||
    app.inspector.viewer.open ||
    app.archive.pendingConfirm !== null;

  function isMessageAtSessionTip(message: XRayMessage): boolean {
    if (message.role !== "assistant" || rootTurns.length === 0) return false;
    const lastTurn = rootTurns[rootTurns.length - 1];
    if (!lastTurn || lastTurn.assistantMessages.length === 0) return false;
    const lastAsst = lastTurn.assistantMessages[lastTurn.assistantMessages.length - 1];
    return lastAsst?.seq === message.seq;
  }

  function handleOpenForkModal(
    message: XRayMessage,
    triggerEl: HTMLElement | null,
  ): void {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    if (!canForkActiveSession || !nodeId || !sessionId || message.seq <= 0) return;
    forkTriggerEl = triggerEl;
    forkError = null;
    forkSubmitting = false;
    forkTarget = {
      nodeId,
      sessionId,
      message,
      isTip: isMessageAtSessionTip(message),
    };
  }

  async function handleConfirmFork(params: {
    title: string;
    harness: string;
  }): Promise<void> {
    const target = forkTarget;
    const forkSession = app.api.forkSession;
    if (!target || !forkSession || forkSubmitting) return;
    const { nodeId, sessionId } = target;

    forkSubmitting = true;
    forkError = null;
    try {
      const res = await forkSession(nodeId, sessionId, {
        anchorSeq: target.message.seq,
        mode: target.message.role === "user" ? "before" : "after",
        ...(params.title ? { title: params.title } : {}),
        ...(params.harness ? { harness: params.harness } : {}),
      });
      if (forkTarget !== target) return;
      forkSubmitting = false;
      forkTarget = null;
      forkTriggerEl = null;
      if (res.prefillText) {
        app.composer.setDraftText(nodeId, res.session.id, res.prefillText);
      }
      navigation.selectSession(nodeId, res.session.id);
    } catch (err) {
      if (forkTarget !== target) return;
      forkSubmitting = false;
      forkError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось создать ответвление";
    }
  }

  function handlePreviewFeedAttachment(
    att: AttachmentRef,
    triggerEl: HTMLElement | null,
  ): void {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const fetchContent = app.api.getSessionUploadContent;
    feedPreviewTriggerEl = triggerEl;
    feedPreviewTarget = buildSentAttachmentPreviewTarget(
      att,
      nodeId && sessionId && fetchContent
        ? () => fetchContent(nodeId, sessionId, att.id)
        : undefined,
    );
  }

  const shellFocus = new ShellFocusController({
    layout,
    archive: app.archive,
    inspector: app.inspector,
    hasOpenModal,
    getLeftOpenBtn: () => leftOpenBtn,
    getLeftCollapseBtn: () => leftCollapseBtn,
    getLeftCreateBtn: () => leftCreateBtn,
    getLeftPeersBtn: () => leftPeersBtn,
    getLeftSettingsBtn: () => leftSettingsBtn,
    getLeftUpdatesBtn: () => leftUpdatesBtn,
    getRightOpenBtn: () => rightOpenBtn,
    getRightCloseBtn: () => rightCloseBtn,
  });

  $effect.pre(() => {
    shellFocus.syncPinnedTransition(layout.isPinned);
  });

  // Recover focus cleanly when right details switches between floating and overlay surfaces.
  let prevCanFloatDetails: boolean | null = null;
  $effect.pre(() => {
    const canFloat = layout.canFloatDetails;
    const prev = prevCanFloatDetails;
    prevCanFloatDetails = canFloat;
    if (prev === null || prev === canFloat || typeof document === "undefined") {
      return;
    }
    const active = document.activeElement;
    const wasInRightSurface =
      active instanceof Element &&
      active.closest(
        '[data-testid="floating-details"], [data-testid="right-drawer"], [data-testid="details-sheet"], [data-testid="subagent-drawer"]',
      ) !== null;
    if (!wasInRightSurface) return;
    void tick().then(() => {
      if (hasOpenModal() || changesOverlayOpen || effectiveSubagentDrawerOpen) {
        return;
      }
      if (isUsableFocusTarget(document.activeElement)) return;
      if (isFocusableElement(rightOpenBtn)) {
        restoreFocusWithoutTooltip(rightOpenBtn);
      }
    });
  });

  $effect.pre(() => {
    shellFocus.syncArchiveConfirmOpen();
  });

  // Automatically wake snoozed (non-archived) sessions transitioning into waiting_input or error
  // even while the sidebar is collapsed or unmounted.
  $effect(() => {
    const allSessions: SessionSummary[] = [];
    for (const list of Object.values(app.shell.sessionsByNode)) {
      for (const item of list) {
        allSessions.push(item);
      }
    }
    untrack(() => {
      app.snooze.syncAutoWake(allSessions);
    });
  });

  function openPeersModal(
    source: "sidebar" | "canvas",
    triggerEl?: HTMLElement | null,
  ): void {
    shellFocus.rememberModalOpen(source, triggerEl, "peers");
    peersModalOpen = true;
    if (source === "sidebar") layout.closeOverlay();
  }

  function openUpdatesModal(
    source: "sidebar" | "canvas",
    triggerEl?: HTMLElement | null,
  ): void {
    shellFocus.rememberModalOpen(source, triggerEl, "updates");
    updatesModalOpen = true;
    if (source === "sidebar") layout.closeOverlay();
  }

  function openSettingsModal(
    triggerEl?: HTMLElement | null,
    sectionId: SettingsSectionId = "agents",
    fieldId: string | null = null,
    pushHistory = false,
  ): void {
    settingsInitialSection = sectionId;
    settingsInitialField = fieldId;
    if (triggerEl !== undefined) {
      shellFocus.rememberModalOpen("sidebar", triggerEl, "settings");
    }
    if (pushHistory) {
      navigation.pushViewStep({
        kind: "settings",
        settings: { sectionId, fieldId },
      });
    }
    settingsModalOpen = true;
    layout.closeOverlay();
  }

  function openTriggerModelSettings(triggerEl?: HTMLElement | null): void {
    shellFocus.rememberModalOpen("canvas", triggerEl ?? null, "settings");
    openSettingsModal(undefined, "agents", "nodes.triggerModel", true);
  }

  function openCommandPalette(initialQuery?: string, selectQuery = false): void {
    if (initialQuery !== undefined) {
      paletteQuery = initialQuery;
      paletteSelectedIndex = 0;
    }
    paletteSelectQueryOnOpen = selectQuery;
    if (!paletteOpen) {
      paletteNodeFilter = app.archive.selectedNodeFilter;
      navigation.pushViewStep({
        kind: "palette",
        palette: {
          query: paletteQuery,
          nodeFilter: paletteNodeFilter,
          selectedIndex: paletteSelectedIndex,
          scrollTop: paletteScrollTop,
        },
      });
      paletteOpen = true;
    }
  }

  function openLocalSearch(initialQuery?: string, includeTools?: boolean): void {
    if (!hasActiveSession) return;
    floatingDetailsRef?.closeTransientPopover();
    if (!localSearchOpen) {
      const active = document.activeElement;
      const inClosingPopover =
        active instanceof Element &&
        active.closest(
          '[data-testid="floating-agents-popover"], [data-testid="floating-usage-popover"]',
        ) !== null;
      preSearchFocusEl =
        !inClosingPopover && isUsableFocusTarget(active) ? active : null;
    }
    if (initialQuery !== undefined) {
      localSearchQuery = initialQuery;
    }
    if (includeTools !== undefined) {
      localSearchIncludeTools = includeTools;
    }
    localSearchOpen = true;
    void tick().then(() => {
      void sessionSearchRef?.focusInput(true);
    });
  }

  function closeLocalSearch(): void {
    const returnTarget = preSearchFocusEl;
    preSearchFocusEl = null;
    localSearchOpen = false;
    localSearchQuery = "";
    localSearchActiveMatchKey = null;
    localSearchActiveMatchIndex = 0;
    pendingPhraseJumpTurnId = null;
    void tick().then(() => {
      if (isUsableFocusTarget(document.activeElement)) return;
      const target = isFocusableElement(returnTarget)
        ? returnTarget
        : isFocusableElement(composerTextareaEl)
          ? composerTextareaEl
          : null;
      restoreFocusWithoutTooltip(target);
    });
  }

  function hasBlockingStopLayer(): boolean {
    if (
      hasOpenModal() ||
      localSearchOpen ||
      layout.hasOpenOverlayDrawer ||
      changesOverlayOpen ||
      effectiveSubagentDrawerOpen ||
      composerRef?.hasOpenOverlay()
    ) {
      return true;
    }
    if (typeof document !== "undefined") {
      return (
        document.querySelector(
          '[role="menu"], [role="listbox"], [role="dialog"], [data-bits-popover-content]',
        ) !== null
      );
    }
    return false;
  }

  function isFocusInComposerOrFeed(): boolean {
    const active = document.activeElement;
    if (
      active === null ||
      active === document.body ||
      active === document.documentElement
    ) {
      return true;
    }
    return (
      Boolean(composerRegionEl?.contains(active)) ||
      Boolean(feedRegionEl?.contains(active))
    );
  }

  function handleStopSession(): boolean {
    return composerRef?.handleStopSession() ?? false;
  }

  function handleGlobalKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229 || event.altKey) return;
    const mod = event.metaKey || event.ctrlKey;
    // Native modal dialogs make the feed inert, but toolbar keys still bubble to window.
    if (!mod || document.querySelector('dialog[open][aria-modal="true"]')) return;
    const key = event.key.toLowerCase();

    // Cmd/Ctrl+, opens or closes Settings.
    if ((key === "," || event.code === "Comma") && !event.shiftKey) {
      if (event.repeat) return;
      if (paletteOpen || peersModalOpen || updatesModalOpen) return;
      event.preventDefault();
      if (settingsModalOpen) {
        settingsModalOpen = false;
      } else {
        openSettingsModal(undefined, "agents", null, true);
      }
      return;
    }

    // Cmd/Ctrl+K opens global command/search palette even when sidebar is hidden.
    if (key === "k" && !event.shiftKey) {
      if (event.repeat) return;
      event.preventDefault();
      if (paletteOpen) {
        paletteOpen = false;
      } else {
        openCommandPalette(undefined, true);
      }
      return;
    }

    // Cmd/Ctrl+F (and Cmd/Ctrl+Shift+F alias) opens local search for file viewer,
    // subagent history, or open conversation unless a blocking modal/overlay is open.
    if (key === "f" || event.code === "KeyF") {
      if (event.repeat) return;
      if (
        paletteOpen ||
        settingsModalOpen ||
        peersModalOpen ||
        Boolean(feedPreviewTarget) ||
        Boolean(app.archive.pendingConfirm) ||
        composerRef?.hasOpenOverlay()
      ) {
        return;
      }
      if (app.inspector.viewer.open) {
        event.preventDefault();
        void fileViewerRef?.openInFileSearch();
        return;
      }
      if (changesOverlayOpen) {
        return;
      }
      if (effectiveSubagentDrawerOpen) {
        event.preventDefault();
        subagentDrawerTabRef?.openSearch();
        return;
      }
      if (
        hasActiveSession &&
        !layout.canFloatDetails &&
        layout.rightOpen &&
        inspectorTab === "subagent" &&
        rightInspectorRef?.openSubagentSearch()
      ) {
        event.preventDefault();
        return;
      }
      if (hasActiveSession) {
        event.preventDefault();
        openLocalSearch();
      }
      return;
    }

    // Cmd+. (macOS) / Ctrl+. (Win/Linux) stops the active turn without clearing draft text or selection.
    if (!event.shiftKey && (event.key === "." || event.code === "Period")) {
      if (event.repeat) return;
      if (!hasActiveSession || hasBlockingStopLayer() || !isFocusInComposerOrFeed()) {
        return;
      }
      if (handleStopSession()) {
        event.preventDefault();
      }
      return;
    }

    // Cmd+E (macOS) / Ctrl+E (Win/Linux) archives the active session and advances to the next inbox session.
    const archiveMod = isMacPlatform()
      ? event.metaKey && !event.ctrlKey
      : event.ctrlKey && !event.metaKey;
    if (archiveMod && !event.shiftKey && (key === "e" || event.code === "KeyE")) {
      if (event.repeat) return;
      if (!hasActiveSession || hasBlockingStopLayer()) {
        return;
      }
      const summary = activeSessionSummary;
      if (!summary || summary.archivedAt) {
        return;
      }
      event.preventDefault();
      if (app.archive.isInFlight(summary.nodeId, summary.id)) {
        return;
      }
      if (app.archive.isReconciling(summary.nodeId, summary.id)) {
        navigationNotice = "Дождитесь завершения сверки состояния с узлом.";
        return;
      }
      const block = getArchiveBlockReason(summary, {
        nodeOnline: activeNode?.state === "online",
        wsConnected: app.ws.status === "connected",
        summarySynced: activeNodeSummarySynced,
      });
      if (block) {
        navigationNotice = block.message;
        return;
      }
      handleArchiveSession(summary);
    }
  }

  function togglePanel(side: "left" | "right"): void {
    const isSideOverlay =
      side === "left" ? layout.isOverlay : !layout.canFloatDetails;
    const openingOverlay =
      isSideOverlay &&
      (side === "left" ? !layout.leftOpen : !layout.rightOpen);
    if (openingOverlay) {
      shellFocus.rememberOverlay(shellFocus.toggleRef(side, false));
    }
    if (side === "left") layout.toggleLeft();
    else layout.toggleRight();
    if (!isSideOverlay) {
      void shellFocus.focusToggle(
        side,
        side === "left" ? layout.leftOpen : layout.rightOpen,
      );
    }
  }

  function syncVisualViewportHeight(): void {
    if (typeof window === "undefined") return;
    const vv = window.visualViewport;
    if (vv && Number.isFinite(vv.height) && vv.height > 0) {
      visualViewportHeight = Math.round(vv.height);
    } else if (window.innerHeight > 0) {
      visualViewportHeight = Math.round(window.innerHeight);
    }
  }

  function handleWindowResize(): void {
    if (typeof window !== "undefined" && window.innerWidth > 0) {
      layout.setViewportWidth(window.innerWidth);
    }
    syncVisualViewportHeight();
    if (!externalLayout) {
      layout.setScrollbarWidth(measureSystemScrollbarWidth() || 6);
    }
  }

  function tryOpenRestoredFile(
    file: NavFileSnapshot,
    restoreToken: number,
  ): void {
    if (navigation.currentRestoreToken !== restoreToken) {
      if (pendingFileRestore?.restoreToken === restoreToken) {
        pendingFileRestore = null;
      }
      return;
    }
    if (
      app.session.activeNodeId !== file.root.nodeId ||
      app.session.activeSessionId !== file.root.sessionId
    ) {
      pendingFileRestore = null;
      return;
    }
    if (app.session.subscriptionError !== null) {
      pendingFileRestore = null;
      app.inspector.closeFile({ clearFocusTarget: true });
      if (app.session.subscriptionError === "not_found") {
        navigation.invalidateRoot(file.root);
      }
      return;
    }
    if (
      app.session.session === null ||
      app.session.session.id !== file.root.sessionId ||
      app.session.loading
    ) {
      if (pendingFileRestore?.restoreToken !== restoreToken) {
        pendingFileRestore = { restoreToken, file };
      }
      return;
    }
    pendingFileRestore = null;
    if (!isFileRootStillAuthorized(file.root, app.session, activeNodeEpoch)) {
      app.inspector.closeFile({ clearFocusTarget: true });
      navigation.invalidateRoot(file.root);
      navigationNotice =
        "Прежний корень файла был отвязан или изменился — файл больше недоступен.";
      return;
    }
    void app.inspector.openFile(
      file.root.nodeId,
      file.root.sessionId,
      file.fileKey,
      file.requestedPath,
      null,
      file.filePath,
      {
        root: file.root,
        ...(file.requestedRef ? { ref: file.requestedRef } : {}),
        targetLine: file.targetLine,
        inFileQuery: file.inFileQuery,
        inFileMatchIndex: file.inFileMatchIndex,
        scrollTop: file.scrollTop,
      },
    );
  }

  onMount(() => {
    if (autoStart) {
      app.start();
    }
    if (!externalLayout) {
      if (typeof window !== "undefined" && window.innerWidth > 0) {
        layout.setViewportWidth(window.innerWidth);
      }
      layout.setScrollbarWidth(measureSystemScrollbarWidth() || 6);
    }
    syncVisualViewportHeight();
    navigation.setCallbacks({
      captureCurrent: (current) => {
        const patch: Partial<NavStepSnapshot> = {};
        if (localSearchOpen) {
          Object.assign(patch, {
            localSearch: {
              open: true,
              query: localSearchQuery,
              includeTools: localSearchIncludeTools,
              activeMatchKey: localSearchActiveMatchKey,
              activeMatchIndex: localSearchActiveMatchIndex,
            },
          });
        }
        if (current.kind === "palette") {
          Object.assign(patch, {
            palette: {
              query: paletteQuery,
              nodeFilter: paletteNodeFilter,
              selectedIndex: paletteSelectedIndex,
              scrollTop: paletteScrollTop,
            },
          });
        } else if (current.kind === "file" && app.inspector.viewer.open && app.inspector.viewer.root) {
          Object.assign(patch, {
            file: {
              root: app.inspector.viewer.root,
              fileKey: app.inspector.viewer.fileKey ?? app.inspector.viewer.requestedPath,
              requestedPath: app.inspector.viewer.requestedPath,
              ...(app.inspector.viewer.requestedRef
                ? { requestedRef: app.inspector.viewer.requestedRef }
                : {}),
              filePath: app.inspector.viewer.filePath,
              targetLine: app.inspector.viewer.targetLine,
              scrollTop: app.inspector.getViewerScrollTop(),
              inFileQuery: app.inspector.viewer.inFileQuery,
              inFileMatchIndex: app.inspector.viewer.inFileMatchIndex,
            },
          });
        } else if (current.kind === "changes" && app.session.activeNodeId && app.session.activeSessionId) {
          Object.assign(patch, {
            changes: {
              projectFilter: app.inspector.changes.getEffectiveProjectFilter(
                app.session.activeNodeId,
                app.session.activeSessionId,
              ),
              pathFilter: app.inspector.changes.getPathFilter(
                app.session.activeNodeId,
                app.session.activeSessionId,
              ),
              viewMode: app.inspector.changes.getViewMode(
                app.session.activeNodeId,
                app.session.activeSessionId,
              ),
            },
          });
        }
        return patch;
      },
      onRestoreStep: (step, { selectPaletteQuery, restoreToken }) => {
        navigationNotice = null;
        pendingFileRestore = null;
        if (step.revokedReason) {
          app.inspector.closeFile({ clearFocusTarget: true });
          paletteOpen = false;
          settingsModalOpen = false;
          navigationNotice = step.revokedReason;
          return;
        }
        if (step.localSearch) {
          localSearchOpen = step.localSearch.open;
          localSearchQuery = step.localSearch.query;
          localSearchIncludeTools = step.localSearch.includeTools;
          localSearchActiveMatchKey = step.localSearch.activeMatchKey;
          localSearchActiveMatchIndex = step.localSearch.activeMatchIndex;
          localSearchJumpSeq += 1;
        } else if (step.kind === "session" || step.kind === "home") {
          localSearchOpen = false;
        }

        if (step.kind === "palette" && step.palette) {
          settingsModalOpen = false;
          paletteQuery = step.palette.query;
          paletteNodeFilter = step.palette.nodeFilter;
          paletteSelectedIndex = step.palette.selectedIndex;
          paletteScrollTop = step.palette.scrollTop;
          paletteSelectQueryOnOpen = Boolean(selectPaletteQuery);
          paletteOpen = true;
          return;
        }

        paletteOpen = false;

        if (step.kind === "settings" && step.settings) {
          app.inspector.closeFile();
          settingsInitialSection = step.settings.sectionId;
          settingsInitialField = step.settings.fieldId;
          settingsModalOpen = true;
          return;
        }

        settingsModalOpen = false;

        if (step.kind === "file" && step.file) {
          tryOpenRestoredFile(step.file, restoreToken);
          return;
        }

        app.inspector.closeFile();

        if (step.kind === "changes") {
          closeSubagentDrawer({ clearReturnTarget: true });
          inspectorTab = "changes";
          if (step.changes && step.nodeId && step.sessionId) {
            app.inspector.changes.setProjectFilter(
              step.nodeId,
              step.sessionId,
              step.changes.projectFilter,
            );
            app.inspector.changes.setPathFilter(
              step.nodeId,
              step.sessionId,
              step.changes.pathFilter,
            );
            app.inspector.changes.setViewMode(
              step.nodeId,
              step.sessionId,
              step.changes.viewMode,
            );
          }
          if (!layout.canFloatDetails) {
            layout.openRight();
          }
        }
      },
      onStateChange: (summary) => {
        navReturn = summary;
      },
    });
    const unmountNavigation = navigation.mount();
    window.addEventListener("keydown", handleGlobalKeydown);
    window.addEventListener("resize", handleWindowResize);
    window.visualViewport?.addEventListener("resize", syncVisualViewportHeight);
    return () => {
      unmountNavigation();
      window.removeEventListener("keydown", handleGlobalKeydown);
      window.removeEventListener("resize", handleWindowResize);
      window.visualViewport?.removeEventListener("resize", syncVisualViewportHeight);
    };
  });

  onDestroy(() => {
    for (const timer of Object.values(optimisticDispatchedTimers)) {
      clearTimeout(timer);
    }
    for (const key of Object.keys(optimisticDispatchedTimers)) {
      delete optimisticDispatchedTimers[key];
    }
    if (ownsStores) {
      app.preferences.destroy();
      app.destroy();
    }
  });

  const isSessionRoute = $derived(
    Boolean(app.session.activeNodeId && app.session.activeSessionId),
  );

  $effect(() => {
    app.firstSend.setOnHomeView(!isSessionRoute);
  });

  const nodesLoaded = $derived(
    hasConfirmedNodeCatalog(app.shell.nodeList, app.shell.localNodeId),
  );

  const needsAgentSetup = $derived.by(() => {
    const id = app.firstSend.draft.nodeId;
    if (isSessionRoute || !id || app.firstSend.attempt || app.ws.status !== "connected") return false;
    if (app.shell.loadingNodes || app.shell.error || !app.shell.isNodeCatalogConfirmed(id)) return false;
    const node = app.shell.getNode(id);
    return node?.state === "online" && node.capabilities.length === 0;
  });

  // Reconcile a restored first-send attempt link after catalog confirmation
  // without auto-recreating or auto-sending on reload.
  let lastAutoReconcileKey: string | null = null;
  $effect(() => {
    const attempt = app.firstSend.attempt;
    if (!app.firstSend.needsRestoredReconciliation || !attempt) {
      lastAutoReconcileKey = null;
      return;
    }
    if (!nodesLoaded || app.ws.status !== "connected" || app.firstSend.busy) return;
    const node = app.shell.getNode(attempt.nodeId);
    const route = app.intake.routeFor(attempt.nodeId);
    if (node && node.state === "online" && route.kind === "unknown") return;
    const key = `${attempt.createCommandId}\u0000${attempt.nodeId}\u0000${node?.state ?? "missing"}\u0000${route.kind}`;
    if (lastAutoReconcileKey === key) return;
    lastAutoReconcileKey = key;
    untrack(() => {
      void app.firstSend.reconcileRestoredAttempt().then((res) => {
        if (res.kind === "completed" && res.shouldNavigate) {
          handleSelectSession(res.target.nodeId, res.target.sessionId);
        }
      });
    });
  });

  // Populate initial draft node only after the REST catalog confirms localNodeId,
  // and keep capabilities synced without ever overwriting user selections or
  // auto-switching an offline/missing node.
  $effect(() => {
    const nodes = app.shell.nodeList;
    if (app.firstSend.attempt !== null) return;
    const selectedNodeId = app.firstSend.draft.nodeId;
    if (selectedNodeId === null) {
      const initial = pickInitialDraftNodeId(nodes, app.shell.localNodeId);
      if (initial) {
        app.firstSend.setNodeId(initial);
      }
      return;
    }
    const node = app.shell.getNode(selectedNodeId);
    if (node) {
      app.firstSend.syncCapabilities(node.nodeId, node.capabilities);
    }
  });

  $effect(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const isNotFound = app.session.subscriptionError === "not_found";
    if (isNotFound && nodeId && sessionId) {
      navigation.clearSessions(nodeId, [sessionId]);
    }
    navigation.syncEffect(nodeId, sessionId, isNotFound);
  });

  // Complete a deferred file restore once the target session's snapshot & projects arrive.
  $effect(() => {
    const pending = pendingFileRestore;
    if (!pending) return;
    void app.session.activeNodeId;
    void app.session.activeSessionId;
    void app.session.session;
    void app.session.loading;
    void app.session.projects;
    void app.session.subscriptionError;
    void activeNodeEpoch;
    untrack(() => {
      tryOpenRestoredFile(pending.file, pending.restoreToken);
    });
  });

  $effect(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    if (!nodeId || !sessionId) return;
    const key = sessionAddressKey(nodeId, sessionId);
    untrack(() => {
      app.snooze.clearWoken(nodeId, sessionId);
      if (recentSessionKeys[0] === key) return;
      recentSessionKeys = [
        key,
        ...recentSessionKeys.filter((k) => k !== key),
      ].slice(0, 20);
    });
  });

  // Discard transient controls when switching sessions, even on reopening the same address.
  let lastSessionKey = "";
  $effect(() => {
    const key = `${app.session.activeNodeId ?? ""}:${app.session.activeSessionId ?? ""}:${app.session.openGeneration}`;
    if (key !== lastSessionKey) {
      lastSessionKey = key;
      changeRequestEdit = null;
      forkTarget = null;
      forkTriggerEl = null;
      forkError = null;
      forkSubmitting = false;
      subagentDrawerOpen = false;
      subagentDrawerReturnEl = null;
      if (localSearchOpen && navigation.currentStep?.localSearch?.open !== true) {
        preSearchFocusEl = null;
        localSearchOpen = false;
        localSearchQuery = "";
        localSearchActiveMatchKey = null;
        localSearchActiveMatchIndex = 0;
      }
    }
  });

  let activeNode = $derived(
    app.session.activeNodeId
      ? app.shell.getNode(app.session.activeNodeId)
      : undefined,
  );

  let activeNodeName = $derived(
    activeNode
      ? app.preferences.getNodeDisplayName(activeNode)
      : app.session.activeNodeId,
  );
  const activeChatModelLabel = $derived(
    resolveSessionModelLabel(
      activeNode?.capabilities,
      app.session.session?.harness,
      app.session.session?.modelId,
    ),
  );
  const activeDiscussionFilterModel = $derived.by(() => {
    const node = activeNode;
    if (!node) {
      return resolveDiscussionFilterModel({
        node: null,
        settingsLoaded: false,
        sessionHarness: app.session.session?.harness,
        sessionModelId: app.session.session?.modelId,
      });
    }
    const localId = resolveLocalNodeId(app.shell.nodeList, app.shell.localNodeId);
    const isLocal = isLocalNode(node, localId);
    if (isLocal) {
      const settingsLoaded =
        node.supportsNodeSettings !== false &&
        (Boolean(app.preferences.triggerModel) ||
          !app.api.getNodeSettings ||
          node.supportsNodeSettings !== true ||
          (app.preferences.serverSyncLoaded &&
            app.preferences.serverSyncNodeId === node.nodeId));
      return resolveDiscussionFilterModel({
        node,
        triggerModel: app.preferences.triggerModel,
        settingsLoaded,
        sessionHarness: app.session.session?.harness,
        sessionModelId: app.session.session?.modelId,
      });
    }
    if (node.supportsNodeSettings !== true || !app.api.getNodeSettings) {
      return resolveDiscussionFilterModel({
        node,
        settingsLoaded: false,
        sessionHarness: app.session.session?.harness,
        sessionModelId: app.session.session?.modelId,
      });
    }
    const entry = remoteTriggerSettings[node.nodeId];
    const loaded = entry?.loaded === true && entry.nodeEpoch === node.nodeEpoch;
    return resolveDiscussionFilterModel({
      node,
      triggerModel: loaded ? entry.triggerModel : undefined,
      settingsLoaded: loaded,
      sessionHarness: app.session.session?.harness,
      sessionModelId: app.session.session?.modelId,
    });
  });
  const canOpenTriggerModelSettings = $derived(
    activeNode?.supportsNodeSettings !== false,
  );
  let activeSessionCursor = $derived(
    app.session.activeNodeId &&
      app.session.activeSessionId &&
      app.session.session?.id === app.session.activeSessionId &&
      !app.session.loading
      ? (app.session.getCursor(app.session.activeNodeId, app.session.activeSessionId) ?? null)
      : null,
  );
  let activeNodeEpoch = $derived(
    activeSessionCursor?.nodeEpoch ?? (isSessionRoute ? (activeNode?.nodeEpoch ?? null) : null),
  );
  let subscriptionError = $derived(app.session.subscriptionError);
  let activeNodeOffline = $derived(
    activeNode?.state === "offline" || subscriptionError === "node_offline",
  );
  const canForkActiveSession = $derived(
    Boolean(
      app.api.forkSession &&
        app.session.activeNodeId &&
        app.session.activeSessionId &&
        app.session.session &&
        app.session.session.kind !== "subagent" &&
        activeNode?.supportsSessionFork === true &&
        !activeNodeOffline &&
        app.ws.status === "connected",
    ),
  );

  $effect(() => {
    app.inspector.syncActiveSession(
      app.session.activeNodeId,
      app.session.activeSessionId,
      app.session.openGeneration,
      app.session.session !== null,
      {
        nodeEpoch: activeNodeEpoch,
        nodeOnline: !activeNodeOffline,
        projects: app.session.projects,
        onRootRevoked: (root) => {
          navigation.invalidateRoot(root);
          navigationNotice =
            root.rootKind === "project" && root.projectName
              ? `Проект «${root.projectName}» был отвязан или изменён — просмотр файла закрыт.`
              : "Прежний корень файла больше недоступен — просмотр закрыт.";
        },
      },
    );
  });
  let activeIntakeRoute = $derived(
    app.session.activeNodeId ? app.intake.routeFor(app.session.activeNodeId) : null,
  );
  let writeDisabledReason = $derived(
    getSessionWriteDisabledReason({
      nodeState: activeNode?.state,
      wsStatus: app.ws.status,
      resyncing: app.session.resyncing,
      subscriptionError,
      intakeRoute: activeIntakeRoute,
    }),
  );
  const activeFirstSendLocked = $derived(
    Boolean(
      isSessionRoute &&
        app.firstSend.attempt &&
        app.session.activeNodeId === app.firstSend.attempt.nodeId &&
        app.session.activeSessionId === app.firstSend.attempt.sessionId,
    ),
  );
  const effectiveSessionWriteDisabledReason = $derived(
    writeDisabledReason ??
      (activeFirstSendLocked
        ? "Для этой сессии не завершена первая отправка. Вернитесь к черновику для сверки или продолжения."
        : null),
  );
  let sessionWritable = $derived(writeDisabledReason === null);
  const canRestartAgy = $derived(
    isSessionRoute &&
      app.session.session?.harness === "agy" &&
      app.session.restartPhase !== "uncertain" &&
      !app.session.streams.some((stream) => stream.role === "subagent" && stream.status === "running") &&
      canOfferProcessRestart(app.session.session, app.session.restarting, effectiveSessionWriteDisabledReason === null).allowed,
  );

  function restartAgy(nodeId: string, sessionId: string): void {
    if (!canRestartAgy || nodeId !== app.session.activeNodeId || sessionId !== app.session.activeSessionId) return;
    settingsModalOpen = false;
    void app.session.restart();
  }

  function subscriptionErrorMessage(): string | null {
    switch (subscriptionError) {
      case null:
        return null;
      case "node_offline":
        return `Машина ${activeNodeName} сейчас недоступна. Сессия откроется после восстановления связи.`;
      case "not_found":
        return `Сессия больше не существует на машине ${activeNodeName}.`;
      case "connection_unavailable":
        return "Ждём восстановления связи с сервером.";
      default:
        return `Не удалось загрузить сессию с машины ${activeNodeName} (${subscriptionError}).`;
    }
  }

  let loadError = $derived(subscriptionErrorMessage());
  let canRetrySubscription = $derived(
    loadError &&
      subscriptionError !== "not_found" &&
      subscriptionError !== "node_offline" &&
      app.ws.status === "connected",
  );

  let activeCapabilities = $derived(
    app.session.activeNodeId && app.session.session
      ? app.shell.getHarnessCapabilities(
          app.session.activeNodeId,
          app.session.session.harness,
        )
      : undefined,
  );

  let hasActiveSession = $derived(
    Boolean(app.session.activeNodeId && app.session.session),
  );
  let showFloatingDetails = $derived(
    hasActiveSession && layout.canFloatDetails && layout.desktopRightOpen,
  );
  let hideLiveSubagentAction = $derived(
    showFloatingDetails ||
      (!layout.canFloatDetails && layout.rightOpen && inspectorTab === "workspace"),
  );
  let effectiveSubagentDrawerOpen = $derived(
    hasActiveSession && layout.canFloatDetails && subagentDrawerOpen,
  );
  let changesOverlayOpen = $derived(
    hasActiveSession &&
      inspectorTab === "changes" &&
      (layout.canFloatDetails || layout.rightOpen),
  );
  let changesDismissSuppressed = $derived(hasOpenModal());
  let subagentDismissSuppressed = $derived(hasOpenModal() || changesOverlayOpen);
  let changesDrawerEl = $state<HTMLElement | null>(null);

  let prevSelectedSubagentId: string | null = null;
  $effect(() => {
    const nextId = app.session.selectedSubagentStreamId;
    const canFloat = layout.canFloatDetails;
    const active = hasActiveSession;
    const prevId = prevSelectedSubagentId;
    prevSelectedSubagentId = nextId;
    if (!active || !canFloat) {
      if (subagentDrawerOpen) {
        subagentDrawerOpen = false;
        subagentDrawerReturnEl = null;
      }
      return;
    }
    if (nextId !== null && nextId !== prevId && !subagentDrawerOpen) {
      if (inspectorTab === "changes") {
        inspectorTab = "workspace";
      }
      subagentDrawerOpen = true;
    }
  });

  function closeSubagentDrawer(options?: { clearReturnTarget?: boolean }): void {
    subagentDrawerOpen = false;
    if (options?.clearReturnTarget) {
      subagentDrawerReturnEl = null;
    }
    app.session.selectSubagent(null);
  }
  const activeSessionSummary = $derived(
    app.session.activeNodeId && app.session.activeSessionId
      ? app.shell.getSessionSummary(
          app.session.activeNodeId,
          app.session.activeSessionId,
        )
      : undefined,
  );
  let activeChangeRequests = $derived.by(() => {
    // Overrides for a session opened before its first summary must not leak into the next one.
    void app.session.openGeneration;
    return activeSessionSummary ? activeSessionSummary.changeRequests ?? [] : undefined;
  });
  const linkDisabledReason = $derived(
    effectiveSessionWriteDisabledReason ??
      (!hasActiveSession || !app.api.setSessionChangeRequestLink ? "Управление связями недоступно" : null),
  );
  setContext<ChangeRequestEditor>(changeRequestEditor, {
    get disabledReason() { return linkDisabledReason; },
    unlink: (crq) => saveChangeRequestLink(storedChangeRequestUrl(crq), false),
  });

  let latestLinkSave = 0;
  async function saveChangeRequestLink(url: string, linked: boolean): Promise<void> {
    const { activeNodeId, activeSessionId, openGeneration } = app.session;
    const edit = changeRequestEdit;
    const summary = activeSessionSummary;
    if ((linked && !edit) || linkDisabledReason || !activeNodeId || !activeSessionId || !app.api.setSessionChangeRequestLink) return;
    const save = ++latestLinkSave;
    const result = await app.api.setSessionChangeRequestLink(activeNodeId, activeSessionId, { url, linked });
    if (save !== latestLinkSave || app.session.openGeneration !== openGeneration) return;
    if (linked && changeRequestEdit !== edit) return;
    // A new shell frame may have already published a newer complete list.
    if (summary === activeSessionSummary) {
      if (summary) app.shell.setChangeRequests(summary, result.changeRequests);
      else activeChangeRequests = result.changeRequests;
    }
    if (linked) changeRequestEdit = null;
  }
  let optimisticDispatchedByKey = $state<Record<string, OptimisticDispatchedEntry>>({});
  const optimisticDispatchedTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);

  function clearOptimisticDispatched(key: string): void {
    const timer = optimisticDispatchedTimers[key];
    if (timer !== undefined) {
      clearTimeout(timer);
      delete optimisticDispatchedTimers[key];
    }
    if (key in optimisticDispatchedByKey) {
      const next = { ...optimisticDispatchedByKey };
      delete next[key];
      optimisticDispatchedByKey = next;
    }
  }

  function recordOptimisticDispatched(
    nodeId: string,
    sessionId: string,
    entry: OptimisticDispatchedEntry,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const prevTimer = optimisticDispatchedTimers[key];
    if (prevTimer !== undefined) {
      clearTimeout(prevTimer);
    }
    optimisticDispatchedByKey = { ...optimisticDispatchedByKey, [key]: entry };
    if (typeof setTimeout === "undefined") return;
    optimisticDispatchedTimers[key] = setTimeout(() => {
      delete optimisticDispatchedTimers[key];
      clearOptimisticDispatched(key);
    }, 3000);
  }

  $effect(() => {
    const drafts = app.composer.sessionDrafts;
    const dispatchedEntries = Object.entries(optimisticDispatchedByKey);
    untrack(() => {
      // A late delivery frame must not dismiss a retryable not_sent receipt.
      const sessionsByNode = app.shell.sessionsByNode;
      for (const [key, entry] of dispatchedEntries) {
        const draft = drafts[key];
        if (draft && !draft.submitting && hasDraftFailure(draft)) {
          clearOptimisticDispatched(key);
          continue;
        }
        // Find matching raw summary across nodes to see if shell has advanced.
        for (const items of Object.values(sessionsByNode)) {
          const found = items.find(
            (item) => sessionAddressKey(item.nodeId, item.id) === key,
          );
          if (found) {
            if (hasShellAdvancedSinceSend(found, entry)) {
              clearOptimisticDispatched(key);
            }
            break;
          }
        }
      }
      app.archive.reconcileWithShell();
      app.firstSend.reconcileBackgroundLaunchesWithShell(sessionsByNode);
    });
  });

  const projectedSessionsByNode = $derived(
    projectSessionsByNode({
      sessionsByNode: app.shell.sessionsByNode,
      drafts: app.composer.sessionDrafts,
      pendingArchiveActions: app.archive.pendingActionByKey,
      pendingLaunches: app.firstSend.pendingSidebarLaunches,
      recentlyDispatchedKeys: app.firstSend.recentlyDispatchedKeys,
      optimisticDispatchedByKey,
    }),
  );
  const sidebarSignals = $derived(
    computeSidebarSignals(
      app.shell.nodeList,
      projectedSessionsByNode,
      app.ws.status,
      app.shell.nodeSummarySynced,
      (nodeId, sessionId) => app.snooze.get(nodeId, sessionId) !== null,
    ),
  );
  const activeNodeSummarySynced = $derived(
    app.session.activeNodeId
      ? app.shell.isNodeSummarySynced(app.session.activeNodeId)
      : false,
  );
  const archiveConfirmInvalidation = $derived(
    app.archive.getPendingConfirmInvalidation(),
  );
  const rootTurns = $derived(app.session.rootTurns);
  const rootPlan = $derived(app.session.rootPlan);
  const lastKnownTurnLaunchSettings = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const rootStream = app.session.rootStream;
    if (
      !isSessionRoute ||
      !nodeId ||
      !sessionId ||
      app.session.session?.id !== sessionId ||
      rootStream?.role !== "root" ||
      rootStream.sessionId !== sessionId ||
      app.session.snapshotAddressKey !== sessionAddressKey(nodeId, sessionId)
    ) {
      return null;
    }
    return findLastTurnLaunchSettings(rootTurns);
  });
  const hasHistory = $derived(rootTurns.length > 0);
  const hasPrimaryRestartAction = $derived(
    Boolean(
      isSessionRoute &&
        app.session.activeNodeId &&
        app.session.session &&
        app.composer.getDraft(app.session.activeNodeId, app.session.session.id)
          .restartRequired,
    ),
  );
  const feedQueue = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const session = app.session.session;
    return buildFeedQueueView({
      isSessionRoute,
      nodeId,
      session,
      cursor: activeSessionCursor,
      capabilities: activeCapabilities,
      streams: app.session.streams,
      events: app.session.rootRelevantEvents,
      queue: app.session.queue,
      rootTurns,
      queueStore: app.queue,
      activeRootTurnId: app.session.activeRootTurnId,
      stopPending: app.session.stopPending,
      restarting: app.session.restarting,
      restartUncertain: app.session.restartPhase === "uncertain",
      resyncing: app.session.resyncing,
      hasPrimaryRestartAction,
      writeDisabledReason: effectiveSessionWriteDisabledReason,
      sessionWritable,
      isPhone: layout.isPhone,
      onRestart: () => {
        if (
          nodeId &&
          session &&
          app.session.activeNodeId === nodeId &&
          app.session.activeSessionId === session.id
        ) {
          void app.session.restart();
        }
      },
      onResync: () => {
        if (nodeId && session) {
          app.session.resubscribeAddress(nodeId, session.id, true);
        }
      },
    });
  });
  const hasQueueFeedContent = $derived(
    Boolean(feedQueue && feedQueue.rows.length > 0),
  );
  const activeOptimisticPending = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    if (!nodeId || !sessionId) return null;
    const draft = app.composer.getDraft(nodeId, sessionId);
    if (!draft.submitting || !draft.pendingSubmission) return null;
    return draft.pendingSubmission.mode !== "queue"
      ? draft.pendingSubmission
      : null;
  });
  const hasFeedContent = $derived(
    hasHistory || hasQueueFeedContent || Boolean(activeOptimisticPending),
  );
  const activeSessionAddressKey = $derived(
    app.session.activeNodeId && app.session.activeSessionId
      ? `${app.session.activeNodeId}:${app.session.activeSessionId}`
      : null,
  );
  const integrationRestartRequired = $derived(
    Boolean(
      activeSessionAddressKey &&
        integrationRestartSessionKey === activeSessionAddressKey,
    ),
  );
  const jiraProbeNodeId = $derived.by(() => {
    const targetNodeId = hasActiveSession
      ? app.session.activeNodeId
      : (app.firstSend.attempt?.nodeId ?? app.firstSend.draft.nodeId);
    if (!targetNodeId) return null;
    const node = app.shell.getNode(targetNodeId);
    return node?.state === "online" ? targetNodeId : null;
  });

  $effect(() => {
    const targetNodeId = jiraProbeNodeId;
    if (!targetNodeId || !app.api.atlassian) return;
    untrack(() => {
      void probeJiraConnection(app.api.atlassian, targetNodeId);
    });
  });

  $effect(() => {
    if (app.session.restarting && integrationRestartRequired) {
      integrationRestartSessionKey = null;
    }
  });

  const hasAuthoritativeSnapshot = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    if (!nodeId || !sessionId || app.session.session?.id !== sessionId) {
      return false;
    }
    const key = sessionAddressKey(nodeId, sessionId);
    return (
      app.session.snapshotAddressKey === key &&
      app.session.snapshotRevision > 0 &&
      !app.session.loading &&
      !app.session.resyncing &&
      app.session.subscriptionError === null
    );
  });

  $effect.pre(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const session = app.session.session;
    if (!nodeId || !sessionId || !session || session.id !== sessionId) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const q = app.session.queue;
    const evs = app.session.rootRelevantEvents;
    const streamId = app.session.rootStream?.id ?? "";
    const paused = Boolean(session.queuePaused);
    const cursor = activeSessionCursor ?? undefined;
    // Re-reconcile the active session when an in-flight resume settles.
    const resumeBusy = app.queue.bySession[key]?.resume.busy ?? false;
    const snapRev = app.session.snapshotRevision;
    const hasSnapshotForAddress =
      app.session.snapshotAddressKey === key && snapRev > 0;
    const isFreshSnapshot =
      hasSnapshotForAddress &&
      (lastReconciledSnapshot.key !== key ||
        lastReconciledSnapshot.rev !== snapRev);
    const snapshotReady = hasAuthoritativeSnapshot;
    if (isFreshSnapshot) {
      lastReconciledSnapshot = { key, rev: snapRev };
    }
    void resumeBusy;
    untrack(() => {
      app.queue.reconcileWithSession(
        nodeId,
        sessionId,
        q,
        evs,
        streamId,
        paused,
        isFreshSnapshot,
        cursor,
        snapshotReady,
      );
      app.composer.reconcileWithSession(nodeId, sessionId, q, app.session.events);
    });
  });

  let lastReconciledDialogSnapshot = { key: "", rev: -1 };
  $effect.pre(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const session = app.session.session;
    if (!nodeId || !sessionId || !session || session.id !== sessionId) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const dlgs = app.session.dialogs;
    const dialogEvs = app.session.dialogEvents;
    const snapRev = app.session.snapshotRevision;
    const hasSnapshotForAddress =
      app.session.snapshotAddressKey === key && snapRev > 0;
    const isFreshSnapshot =
      hasSnapshotForAddress &&
      (lastReconciledDialogSnapshot.key !== key ||
        lastReconciledDialogSnapshot.rev !== snapRev);
    const snapshotReady = hasAuthoritativeSnapshot;
    if (isFreshSnapshot) {
      lastReconciledDialogSnapshot = { key, rev: snapRev };
    }
    const dialogAnswerMode = activeCapabilities?.dialogAnswerMode;
    untrack(() => {
      app.dialogs.reconcileWithSession(
        nodeId,
        sessionId,
        dlgs,
        dialogEvs,
        isFreshSnapshot,
        snapshotReady,
        dialogAnswerMode,
      );
    });
  });

  const dialogClarificationTarget = $derived(
    resolveClarificationTarget({
      session: app.session.session,
      capabilities: activeCapabilities,
      restarting: app.session.restarting,
      activeRootTurnId: app.session.activeRootTurnId,
    }),
  );
  const isJustSubmitted = $derived(
    Boolean(
      justSubmittedSession &&
        app.session.activeNodeId === justSubmittedSession.nodeId &&
        app.session.activeSessionId === justSubmittedSession.sessionId,
    ),
  );
  const hasDialogSurface = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.session?.id;
    if (!isSessionRoute || !nodeId || !sessionId) return false;
    return hasVisibleDialogSurface({
      dialogs: app.session.dialogs,
      openDialogs: app.session.openDialogs,
      hasVisibleOperations: app.dialogs.hasVisibleOperations(nodeId, sessionId),
      getOperation: (requestId) =>
        app.dialogs.getOperation(nodeId, sessionId, requestId),
      isNoticeDismissed: (requestId) =>
        app.dialogs.isNoticeDismissed(nodeId, sessionId, requestId),
    });
  });
  const readyQuestions = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.session?.id;
    if (!isSessionRoute || !nodeId || !sessionId || !hasDialogSurface) return [];
    return app.session.dialogs.filter((d) =>
      isAddressedQuestionDialog(d) &&
      isDialogReadyForDecision(d, app.dialogs.getOperation(nodeId, sessionId, d.requestId)),
    );
  });
  const questionOpen = $derived(
    readyQuestions.length > 0 && !!app.session.activeNodeId && !!app.session.session &&
    !app.dialogs.isDeferred(app.session.activeNodeId, app.session.session.id),
  );

  // After an answer the send or stop button can appear directly under the pointer.
  let lastQuestionTap: { x: number; y: number; at: number; session: string | null } | null = null;

  function rememberQuestionTap(event: MouseEvent): void {
    if (!event.detail || !(event.target instanceof Element)) return;
    if (!event.target.closest("[data-question-form] button")) return;
    lastQuestionTap = {
      x: event.clientX, y: event.clientY, at: Date.now(), session: app.session.snapshotAddressKey,
    };
  }

  function guardRestoredComposer(event: MouseEvent): void {
    if (!event.detail || !lastQuestionTap || questionOpen) return;
    if (lastQuestionTap.session !== app.session.snapshotAddressKey) return;
    if (isRepeatedQuestionTap(lastQuestionTap, { x: event.clientX, y: event.clientY }, Date.now())) {
      event.preventDefault();
      event.stopPropagation();
    }
  }

  // Only the start of a series can defer itself. Reopening a question must always win.
  const hasReadyQuestions = $derived(readyQuestions.length > 0);
  $effect.pre(() => {
    if (!hasReadyQuestions) return;
    untrack(() => {
      const nodeId = app.session.activeNodeId;
      const sessionId = app.session.session?.id;
      if (nodeId && sessionId && questionOpen && (
        composerRegionEl?.contains(document.activeElement) || composerRef?.hasOpenOverlay()
      )) {
        app.dialogs.setDeferred(nodeId, sessionId, true);
      }
    });
  });

  const hasVisiblePermission = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.session?.id;
    if (!isSessionRoute || !nodeId || !sessionId || !hasDialogSurface) return false;
    return hasActivePermissionSurface(app.session.dialogs, (requestId) =>
      app.dialogs.getOperation(nodeId, sessionId, requestId),
    );
  });
  const hasVisibleDialogPopup = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.session?.id;
    if (!isSessionRoute || !nodeId || !sessionId || !hasDialogSurface) return false;
    return hasActiveDialogPopup({
      dialogs: app.session.dialogs,
      openDialogs: app.session.openDialogs,
      questionDeferred: app.dialogs.isDeferred(nodeId, sessionId),
      getOperation: (requestId) =>
        app.dialogs.getOperation(nodeId, sessionId, requestId),
    });
  });
  let changesOverlayWidth = $state(900);
  let resizingChangesOverlay = $state(false);
  let changesResizeStartX = 0;
  let changesResizeStartW = 900;

  function startChangesResize(event: PointerEvent): void {
    if (layout.isPhone || event.button !== 0) return;
    event.preventDefault();
    resizingChangesOverlay = true;
    changesResizeStartX = event.clientX;
    changesResizeStartW = changesOverlayWidth;
    (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
  }

  function moveChangesResize(event: PointerEvent): void {
    if (!resizingChangesOverlay) return;
    const maxW = Math.max(420, window.innerWidth - 248);
    const delta = changesResizeStartX - event.clientX;
    changesOverlayWidth = Math.min(maxW, Math.max(420, Math.round(changesResizeStartW + delta)));
  }

  function endChangesResize(event: PointerEvent): void {
    if (!resizingChangesOverlay) return;
    resizingChangesOverlay = false;
    (event.currentTarget as HTMLElement).releasePointerCapture?.(event.pointerId);
  }

  const isOptimisticFirstSend = $derived(
    !isSessionRoute &&
      app.firstSend.activity === "submitting" &&
      (app.firstSend.draft.text.trim().length > 0 ||
        app.firstSend.files.length > 0),
  );
  const showFirstSendTransitionFeed = $derived(
    isOptimisticFirstSend ||
      (isJustSubmitted &&
        isSessionRoute &&
        !loadError &&
        !activeNodeOffline &&
        (!app.session.session || !hasFeedContent) &&
        Boolean(justSubmittedSession?.handoff)),
  );
  const transitionStartupSteps = $derived.by(() => {
    if (isOptimisticFirstSend) {
      return buildDraftStartupChecklist(
        app.firstSend.attempt,
        app.firstSend.draft.harness,
        app.firstSend.draft.projectPaths.length,
        app.firstSend.files,
      );
    }
    if (showFirstSendTransitionFeed && justSubmittedSession?.handoff) {
      const h = justSubmittedSession.handoff;
      return buildLiveSessionStartupChecklist(
        app.session.session,
        rootTurns,
        app.session.projects.length,
        app.session.openDialogs.length,
        {
          harness: h.harness,
          projectCount: h.projectPaths.length,
          uploadedCount: h.uploadedCount,
        },
      );
    }
    return null;
  });
  const liveSessionStartupSteps = $derived.by(() => {
    if (!isSessionRoute || !app.session.session || activeNodeOffline || app.ws.status !== "connected") {
      return null;
    }
    const h = isJustSubmitted ? justSubmittedSession?.handoff : undefined;
    return buildLiveSessionStartupChecklist(
      app.session.session,
      rootTurns,
      app.session.projects.length,
      app.session.openDialogs.length,
      h
        ? {
            harness: h.harness,
            projectCount: h.projectPaths.length,
            uploadedCount: h.uploadedCount,
          }
        : null,
    );
  });
  const composerAtBottom = $derived(
    isOptimisticFirstSend ||
      (isSessionRoute &&
        (hasFeedContent ||
          isJustSubmitted ||
          hasDialogSurface ||
          app.session.session === null)),
  );

  $effect(() => {
    if (
      justSubmittedSession &&
      (!isSessionRoute ||
        app.session.activeNodeId !== justSubmittedSession.nodeId ||
        app.session.activeSessionId !== justSubmittedSession.sessionId ||
        hasHistory)
    ) {
      justSubmittedSession = null;
    }
  });

  function isFreshSummaryNode(nodeId: string): boolean {
    const node = app.shell.getNode(nodeId);
    return (
      getNodeSummaryFreshness({
        wsConnected: app.ws.status === "connected",
        nodeOnline: node?.state === "online",
        summarySynced: app.shell.isNodeSummarySynced(nodeId),
      }) === "fresh"
    );
  }

  function getOrderedVisibleActiveSessions(
    anchorSession?: {
      readonly nodeId: string;
      readonly sessionId: string;
      readonly action: "send" | "snooze";
    },
  ): readonly SessionSummary[] {
    let sourceByNode = projectedSessionsByNode;
    if (anchorSession?.action === "send") {
      const rawAnchor = app.shell.getSessionSummary(
        anchorSession.nodeId,
        anchorSession.sessionId,
      );
      if (rawAnchor && !rawAnchor.archivedAt) {
        const list = sourceByNode[anchorSession.nodeId] ?? [];
        sourceByNode = {
          ...sourceByNode,
          [anchorSession.nodeId]: list.map((item) =>
            item.id === anchorSession.sessionId ? rawAnchor : item,
          ),
        };
      }
    }
    const { activeSessions } = buildSidebarSessionLists(
      app.shell.nodeList,
      sourceByNode,
      app.archive.selectedNodeFilter,
    );
    return activeSessions.filter(
      (item) =>
        (anchorSession?.action === "snooze" &&
          item.nodeId === anchorSession.nodeId &&
          item.id === anchorSession.sessionId) ||
        app.snooze.get(item.nodeId, item.id) === null,
    );
  }

  function focusComposerSoon(): void {
    void tick().then(() => {
      if (
        !hasOpenModal() &&
        !layout.hasOpenOverlayDrawer &&
        isFocusableElement(composerTextareaEl)
      ) {
        restoreFocusWithoutTooltip(composerTextareaEl);
      }
    });
  }

  function advanceInbox(
    excludeNodeId: string,
    excludeSessionId: string,
    anchorOrderedSessions?: readonly SessionSummary[],
    focusComposer = true,
  ): void {
    const excludeKey = sessionAddressKey(excludeNodeId, excludeSessionId);
    const ordered =
      anchorOrderedSessions ??
      getOrderedVisibleActiveSessions({
        nodeId: excludeNodeId,
        sessionId: excludeSessionId,
        action: "send",
      });
    const next = pickNextInboxSession(
      ordered,
      excludeKey,
      isFreshSummaryNode,
      new Set([excludeKey]),
      app.preferences.inboxAdvanceScope,
    );
    if (next) {
      handleSelectSession(next.nodeId, next.id);
      if (focusComposer) {
        focusComposerSoon();
      }
      return;
    }
    handleOpenHome();
  }

  function handleSnoozed(nodeId: string, sessionId: string): void {
    if (
      app.preferences.archiveAutoAdvance &&
      app.session.activeNodeId === nodeId &&
      app.session.activeSessionId === sessionId
    ) {
      const anchorList = getOrderedVisibleActiveSessions({ nodeId, sessionId, action: "snooze" });
      advanceInbox(nodeId, sessionId, anchorList);
    }
  }

  function handleArchiveSession(item: SessionSummary): void {
    app.snooze.dismissUndo();
    const isActive =
      app.session.activeNodeId === item.nodeId &&
      app.session.activeSessionId === item.id;
    const anchorList = isActive ? getOrderedVisibleActiveSessions() : undefined;
    void app.archive.requestArchive(item);
    if (
      isActive &&
      app.archive.getPendingAction(item.nodeId, item.id) === "hide" &&
      app.preferences.archiveAutoAdvance
    ) {
      advanceInbox(item.nodeId, item.id, anchorList, true);
    }
  }

  function handleRestoreSession(item: SessionSummary): void {
    app.snooze.dismissUndo();
    void app.archive.requestRestore(item);
    if (app.archive.getPendingAction(item.nodeId, item.id) === "restore") {
      app.archive.closeArchiveDrawer();
      handleSelectSession(item.nodeId, item.id);
    }
  }

  function handleSessionSubmitStarted(info: {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly mode: InputMode | "continue";
    readonly advance: boolean;
  }): void {
    app.firstSend.dismissBackgroundLaunchForSession(info.nodeId, info.sessionId);
    const rawSummary = app.shell.getSessionSummary(info.nodeId, info.sessionId);
    const wasArchived = Boolean(
      rawSummary?.archivedAt ??
        (app.session.activeNodeId === info.nodeId &&
        app.session.activeSessionId === info.sessionId
          ? app.session.session?.archivedAt
          : null),
    );
    recordOptimisticDispatched(info.nodeId, info.sessionId, {
      baselineStatus: rawSummary?.status ?? null,
      baselineResultTurnId: rawSummary?.result?.turnId ?? null,
      baselineUpdatedAt: rawSummary?.updatedAt ?? null,
      wasArchived,
      directSend: info.mode === "send" || info.mode === "continue",
    });
    if (wasArchived && app.archive.archiveOpen) {
      app.archive.closeArchiveDrawer();
    }
    if (info.advance) {
      advanceInbox(info.nodeId, info.sessionId, undefined, true);
    }
  }

  function handleSelectSession(
    nodeId: string,
    sessionId: string,
    options?: { readonly preserveSnooze?: boolean },
  ): void {
    if (isPendingLaunchSessionId(sessionId)) {
      const cmdId = parsePendingLaunchCommandId(sessionId);
      if (cmdId) {
        const bgLaunch = app.firstSend.getBackgroundLaunch(cmdId);
        if (bgLaunch?.phase === "error") {
          const restored = app.firstSend.restoreBackgroundLaunchToDraft(cmdId);
          if (!restored) {
            navigationNotice =
              "Очистите текущий черновик новой сессии или повторите запуск прямо на карточке.";
            return;
          }
        }
      }
      handleOpenHome();
      return;
    }
    if (!options?.preserveSnooze) {
      if (app.snooze.get(nodeId, sessionId)) {
        app.snooze.unsnooze(nodeId, sessionId, { silent: true });
      } else {
        app.snooze.clearWoken(nodeId, sessionId);
      }
    }
    navigation.selectSession(nodeId, sessionId);
    if (layout.isOverlay && layout.overlayPanel === "left") {
      layout.closeLeft();
    }
  }

  function handleNewSession(): void {
    const { activeNodeId, session, projects } = app.session;
    if (!activeNodeId || !session || app.firstSend.isLaunchLocked) return;
    if (app.firstSend.hasDraftContent &&
        !window.confirm("Заменить черновик новой сессии? Его текст, вложения и настройки будут удалены.")) {
      return;
    }
    app.firstSend.startDraftFromSession(activeNodeId, session, projects);
    handleOpenHome();
  }

  function handleOpenHome(): void {
    navigation.navigateToEmpty();
    if (layout.isOverlay && layout.overlayPanel === "left") {
      shellFocus.rememberOverlay(composerTextareaEl);
      layout.closeLeft();
    }
    void tick().then(() => {
      if (composerTextareaEl?.isConnected) {
        restoreFocusWithoutTooltip(composerTextareaEl);
      }
    });
  }

  function shouldReturnFocusToComposer(): boolean {
    if (hasOpenModal() || layout.hasOpenOverlayDrawer) {
      return false;
    }
    const active = document.activeElement;
    if (isUsableFocusTarget(active) && !composerRegionEl?.contains(active)) {
      return false;
    }
    return (
      !hasExternalTextSelection(composerRegionEl) &&
      isFocusableElement(composerTextareaEl)
    );
  }

  function restorePermissionFocus(
    nodeId: string,
    sessionId: string,
    generation: number,
    gate: HTMLElement | null,
  ): void {
    if (
      app.session.activeNodeId !== nodeId ||
      app.session.activeSessionId !== sessionId ||
      app.session.openGeneration !== generation ||
      app.session.subscriptionError === "not_found" ||
      hasOpenModal() ||
      layout.hasOpenOverlayDrawer ||
      isUsableFocusTarget(document.activeElement)
    ) {
      return;
    }
    if (isFocusableElement(gate)) {
      gate.scrollIntoView?.({ block: "nearest" });
      restoreFocusWithoutTooltip(gate);
    } else if (!layout.isPhone) {
      // Focusing the textarea after a tap would summon the phone keyboard.
      restoreFocusWithoutTooltip(getIntakeFocusFallback());
    }
  }

  function handleFirstSendCompleted(
    target: { nodeId: string; sessionId: string },
    shouldNavigate: boolean,
    handoff?: FirstSendHandoff,
  ): void {
    if (!shouldNavigate || isSessionRoute) return;
    const returnFocus = shouldReturnFocusToComposer();
    justSubmittedSession = { ...target, handoff };
    handleSelectSession(target.nodeId, target.sessionId);
    if (!returnFocus) return;
    void tick().then(() => {
      if (
        app.session.activeNodeId === target.nodeId &&
        app.session.activeSessionId === target.sessionId &&
        app.session.subscriptionError !== "not_found" &&
        shouldReturnFocusToComposer() &&
        document.activeElement !== composerTextareaEl
      ) {
        restoreFocusWithoutTooltip(composerTextareaEl);
      }
    });
  }

  function openInspectorTab(tab: InspectorTab): void {
    if (tab === "changes") {
      closeSubagentDrawer({ clearReturnTarget: true });
    }
    inspectorTab = tab;
    if (!layout.canFloatDetails) {
      shellFocus.rememberOverlay(
        isUsableFocusTarget(document.activeElement)
          ? document.activeElement
          : rightOpenBtn,
      );
      layout.openRight();
    } else if (tab === "workspace") {
      layout.openRight();
    }
    if (tab === "changes" && app.session.activeNodeId && app.session.activeSessionId) {
      navigation.pushViewStep({
        kind: "changes",
        changes: {
          projectFilter: app.inspector.changes.getEffectiveProjectFilter(
            app.session.activeNodeId,
            app.session.activeSessionId,
          ),
          pathFilter: app.inspector.changes.getPathFilter(
            app.session.activeNodeId,
            app.session.activeSessionId,
          ),
          viewMode: app.inspector.changes.getViewMode(
            app.session.activeNodeId,
            app.session.activeSessionId,
          ),
        },
      });
    }
  }

  function handleInspectSubagent(
    streamId: string,
    returnEl?: HTMLElement | null,
  ): void {
    if (inspectorTab === "changes") {
      inspectorTab = "workspace";
    }
    app.session.selectSubagent(streamId);
    if (layout.canFloatDetails) {
      if (!subagentDrawerOpen) {
        const candidate =
          returnEl && isFocusableElement(returnEl)
            ? returnEl
            : typeof document !== "undefined" && isUsableFocusTarget(document.activeElement)
              ? document.activeElement
              : null;
        subagentDrawerReturnEl = candidate;
      }
      subagentDrawerOpen = true;
    } else {
      openInspectorTab("subagent");
    }
  }

  const localSearchMatches = $derived(
    localSearchOpen && localSearchQuery
      ? searchSessionTurns(rootTurns, localSearchQuery, {
          includeTools: localSearchIncludeTools,
        })
      : [],
  );

  const reconciledLocalMatch = $derived(
    reconcileActiveSearchMatch(
      localSearchMatches,
      localSearchActiveMatchKey,
      localSearchActiveMatchIndex,
    ),
  );

  $effect(() => {
    const targetTurnId = pendingPhraseJumpTurnId;
    if (
      localSearchOpen &&
      targetTurnId &&
      localSearchMatches.length > 0 &&
      (localSearchActiveMatchKey === null || localSearchActiveMatchKey === "")
    ) {
      const turnMatchIdx = localSearchMatches.findIndex(
        (m) => m.turnId === targetTurnId || m.turnId === `turn:${targetTurnId}`,
      );
      if (turnMatchIdx >= 0) {
        const chosen = localSearchMatches[turnMatchIdx]!;
        localSearchActiveMatchIndex = turnMatchIdx;
        localSearchActiveMatchKey = chosen.key;
        localSearchJumpSeq += 1;
        pendingPhraseJumpTurnId = null;
        return;
      }
    }
    if (
      localSearchOpen &&
      targetTurnId &&
      localSearchMatches.length === 0 &&
      rootTurns.length > 0 &&
      !app.session.loading
    ) {
      if (streamFeedRef?.jumpToTurn(targetTurnId)) {
        pendingPhraseJumpTurnId = null;
      }
    }
    const nextIdx = reconciledLocalMatch.index;
    const nextKey = reconciledLocalMatch.match?.key ?? null;
    if (nextIdx !== localSearchActiveMatchIndex) {
      localSearchActiveMatchIndex = nextIdx;
    }
    if (nextKey !== localSearchActiveMatchKey) {
      const wasDeferredJump =
        localSearchOpen &&
        (localSearchActiveMatchKey === null || localSearchActiveMatchKey === "") &&
        nextKey !== null;
      localSearchActiveMatchKey = nextKey;
      if (wasDeferredJump) {
        localSearchJumpSeq += 1;
        pendingPhraseJumpTurnId = null;
      }
    }
  });

  function stepLocalSearchMatch(delta: number): void {
    const total = localSearchMatches.length;
    if (total === 0) return;
    const current = Math.max(0, localSearchActiveMatchIndex);
    const nextIdx = ((current + delta) % total + total) % total;
    localSearchActiveMatchIndex = nextIdx;
    localSearchActiveMatchKey = localSearchMatches[nextIdx]?.key ?? null;
    localSearchJumpSeq += 1;
  }

  const EMPTY_PALETTE_RESULT: SearchPaletteResult = Object.freeze({
    items: [],
    offlineNodes: [],
    awaitingSyncNodes: [],
    activeNodeFilterName: null,
    scopeNotice: "",
    isEmptyQuery: true,
  });

  const displayNodeList = $derived(
    applyNodeAliasesToList(app.shell.nodeList, app.preferences.nodeAliases),
  );

  // Keep LayoutStore reading column width strictly synced with preferences.
  $effect(() => {
    layout.setFeedColumnWidth(app.preferences.feedColumnWidth);
  });

  // Sync versioned node settings from the local node once it confirms capability.
  $effect(() => {
    const localId = app.shell.localNodeId;
    if (
      !localId ||
      syncedSettingsNodeId === localId ||
      settingsLoadInFlightNodeId === localId
    ) {
      return;
    }
    const localNode = app.shell.nodeList.find((n) => n.nodeId === localId);
    if (
      !localNode ||
      localNode.state !== "online" ||
      localNode.supportsNodeSettings !== true ||
      !app.api.getNodeSettings
    ) {
      return;
    }
    untrack(() => {
      settingsLoadInFlightNodeId = localId;
      void app.preferences.loadNodeSettings(localId, app.api).then((ok) => {
        if (settingsLoadInFlightNodeId === localId) {
          settingsLoadInFlightNodeId = null;
        }
        if (ok) {
          syncedSettingsNodeId = localId;
        }
      });
    });
  });

  // Warm up the shared AudioContext on the first user gesture while sound is
  // enabled so background chimes are not blocked in a suspended state.
  $effect(() => {
    if (!app.preferences.notificationsSound) return;
    return installNotificationAudioUnlock();
  });

  // Dispatch background browser notifications and subtle sound when a session
  // enters attention/error or completes a turn while the tab is hidden or the
  // window is unfocused, for the event kinds enabled in node settings. Play at
  // most one chime per batch.
  $effect(() => {
    const byNode = app.shell.sessionsByNode;
    const wokenEntries = app.snooze.wokenEntries;
    const notificationsEnabled = app.preferences.notificationsEnabled;
    const soundEnabled = app.preferences.notificationsSound;
    const notificationScope = app.preferences.notificationScope;
    const notificationEvents = app.preferences.notificationEvents;
    const activeKey =
      app.session.activeNodeId && app.session.activeSessionId
        ? sessionAddressKey(app.session.activeNodeId, app.session.activeSessionId)
        : null;
    const allSessions: SessionSummary[] = [];
    for (const sessions of Object.values(byNode)) {
      for (const s of sessions) {
        allSessions.push(s);
      }
    }
    untrack(() => {
      const events = backgroundNotificationTracker.evaluate(allSessions, {
        isBackground: isPageInBackground(),
        scope: notificationScope,
        activeSessionKey: activeKey,
        enabled: notificationsEnabled || soundEnabled,
        isSnoozed: (nodeId, sessionId) =>
          app.snooze.get(nodeId, sessionId) !== null,
        events: notificationEvents,
        wokenEntries,
      });
      if (events.length === 0) return;
      const soundIndex = soundEnabled
        ? (() => {
            const errIdx = events.findIndex((ev) => ev.kind === "error");
            return errIdx >= 0 ? errIdx : 0;
          })()
        : -1;
      events.forEach((event, idx) => {
        dispatchBrowserNotification(event, {
          notify: notificationsEnabled,
          sound: idx === soundIndex,
          onActivate: (nodeId, sessionId) => handleSelectSession(nodeId, sessionId),
        });
      });
    });
  });

  // Debounced server-side FTS5 full-text search across online capable nodes.
  $effect(() => {
    const open = paletteOpen;
    const trimmed = paletteQuery.trim();
    const filter = paletteNodeFilter;
    const searchFn = app.api.searchNodeSessions;
    const targetNodes = app.shell.nodeList.filter(
      (n) =>
        n.state === "online" &&
        n.supportsServerSearch === true &&
        (filter === "all" || n.nodeId === filter),
    );
    if (!open || trimmed.length < 2 || !searchFn || targetNodes.length === 0) {
      paletteServerHits = [];
      paletteServerSearchLoading = false;
      return;
    }

    const controller = new AbortController();
    paletteServerHits = [];
    paletteServerSearchLoading = true;
    const timer = setTimeout(() => {
      void Promise.allSettled(
        targetNodes.map((node) =>
          searchFn(node.nodeId, {
            q: trimmed,
            limit: 15,
            includeArchived: true,
            signal: controller.signal,
          }),
        ),
      ).then((results) => {
        if (controller.signal.aborted) return;
        const merged: Schemas["SessionSearchHit"][] = [];
        const seen: Record<string, true> = Object.create(null);
        for (const res of results) {
          if (res.status !== "fulfilled") continue;
          for (const hit of res.value.hits ?? []) {
            const key = `${hit.nodeId}:${hit.sessionId}`;
            if (seen[key]) continue;
            seen[key] = true;
            merged.push(hit);
          }
        }
        paletteServerHits = merged;
        paletteServerSearchLoading = false;
      });
    }, 180);

    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  });

  const paletteResult = $derived.by<SearchPaletteResult>(() => {
    if (!paletteOpen) return EMPTY_PALETTE_RESULT;
    return buildSearchPaletteResults({
      query: paletteQuery,
      nodeFilter: paletteNodeFilter,
      nodes: displayNodeList,
      localNodeId: app.shell.localNodeId,
      sessionsByNode: app.shell.sessionsByNode,
      wsConnected: app.ws.status === "connected",
      nodeSummarySynced: app.shell.nodeSummarySynced,
      recentSessionKeys,
      getSnooze: (nodeId, sessionId) => app.snooze.get(nodeId, sessionId),
      serverHits: paletteServerHits,
      serverSearchLoading: paletteServerSearchLoading,
      activeSession:
        hasActiveSession && app.session.activeNodeId && app.session.activeSessionId
          ? {
              nodeId: app.session.activeNodeId,
              sessionId: app.session.activeSessionId,
              rootStreamId: app.session.rootStream?.id ?? null,
              rootTurns,
              projects: app.session.projects,
              diffFiles: app.inspector.changes.getActiveDiffFiles(
                app.session.activeNodeId,
                app.session.activeSessionId,
              ),
              canLinkChangeRequest: linkDisabledReason === null,
            }
          : null,
    });
  });

  function handleOpenDiffFile(request: OpenDiffFileRequest): void {
    navigationNotice = null;
    navigation.pushViewStep({
      kind: "file",
      nodeId: request.nodeId,
      sessionId: request.sessionId,
      file: {
        root: request.root,
        fileKey: request.fileKey,
        requestedPath: request.requestedPath,
        ...(request.ref ? { requestedRef: request.ref } : {}),
        filePath: request.filePath,
        targetLine: request.targetLine,
        scrollTop: 0,
        inFileQuery: "",
        inFileMatchIndex: 0,
      },
    });
    void app.inspector.openFile(
      request.nodeId,
      request.sessionId,
      request.fileKey,
      request.requestedPath,
      request.triggerEl,
      request.filePath,
      {
        root: request.root,
        ...(request.ref ? { ref: request.ref } : {}),
        targetLine: request.targetLine,
        preferCode: Boolean(request.preferCode),
      },
    );
  }

  function openFileCandidate(
    candidate: FileLinkCandidate,
    triggerEl: HTMLElement | null = null,
  ): void {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    if (!nodeId || !sessionId) return;
    const root =
      candidate.rootKind === "project"
        ? (() => {
            const proj = app.session.projects.find(
              (p) =>
                p.name === candidate.projectName &&
                (candidate.bindingId === null ||
                  (p.bindingId ?? null) === candidate.bindingId),
            );
            return proj
              ? buildProjectRootIdentity(nodeId, activeNodeEpoch, sessionId, proj)
              : null;
          })()
        : candidate.rootKind === "host"
          ? buildHostRootIdentity(nodeId, activeNodeEpoch, sessionId)
          : buildSessionRootIdentity(
              nodeId,
              activeNodeEpoch,
              sessionId,
              app.session.session?.workspaceDir,
            );
    if (!root) {
      navigationNotice = `Корень для файла ${candidate.relativePath} больше не подключён.`;
      return;
    }
    const targetLine = candidate.line ? { line: candidate.line } : null;
    handleOpenDiffFile({
      nodeId,
      sessionId,
      fileKey: candidate.fullPath,
      requestedPath: candidate.fullPath,
      filePath: candidate.relativePath,
      root,
      targetLine,
      triggerEl,
    });
  }

  function handleOpenMarkdownFileLink(
    href: string,
    triggerEl: HTMLElement | null,
  ): void {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    if (!nodeId || !sessionId) return;
    const classified = classifyMarkdownHref(href);
    if (classified.kind !== "file") return;

    const resolved = resolveMarkdownFileTarget(
      classified,
      app.session.projects,
      app.session.session?.workspaceDir,
    );
    if (classified.isAbsolute) {
      if (resolved.status === "resolved") {
        openFileCandidate(resolved.candidate, triggerEl);
        return;
      }
      if (resolved.status === "unavailable") {
        navigationNotice = resolved.reason;
      }
      return;
    }
    if (resolved.status === "unavailable") {
      navigationNotice = resolved.reason;
      return;
    }

    const rootCount =
      app.session.projects.length +
      (app.session.session?.workspaceDir ? 1 : 0);
    if (rootCount > 1 && app.api.resolveSessionFile) {
      navigationNotice = null;
      void app.inspector.resolveRelativeFile(
        nodeId,
        sessionId,
        classified.path,
        classified.line,
        (candidate, savedTriggerEl) => openFileCandidate(candidate, savedTriggerEl),
        triggerEl,
      );
      return;
    }

    if (resolved.status === "resolved") {
      openFileCandidate(resolved.candidate, triggerEl);
      return;
    }
    if (resolved.status === "ambiguous") {
      app.inspector.openAmbiguousFilePicker(
        nodeId,
        sessionId,
        classified.path,
        resolved.candidates,
        triggerEl,
        { fallback: true },
      );
      return;
    }
  }

  function handleSelectPaletteItem(item: PaletteItem): void {
    paletteOpen = false;
    if (item.kind === "session") {
      handleSelectSession(item.nodeId, item.sessionId);
      return;
    }
    if (item.kind === "file") {
      const proj = app.session.projects.find(
        (p) =>
          p.name === item.projectName &&
          (item.bindingId === null || (p.bindingId ?? null) === item.bindingId),
      );
      if (!proj) {
        navigationNotice = `Проект «${item.projectName}» больше не подключён.`;
        return;
      }
      handleOpenDiffFile({
        nodeId: item.nodeId,
        sessionId: item.sessionId,
        fileKey: item.fullPath,
        requestedPath: item.fullPath,
        filePath: item.relativePath,
        root: buildProjectRootIdentity(
          item.nodeId,
          activeNodeEpoch,
          item.sessionId,
          proj,
        ),
        targetLine: null,
        triggerEl: null,
      });
      return;
    }
    if (item.kind === "command") {
      if (item.commandId === "check_updates") {
        void app.updates.checkAll(app.shell.nodeList);
        openUpdatesModal("canvas", null);
      } else if (item.commandId === "link_change_request") {
        if (!linkDisabledReason) {
          changeRequestEdit = Symbol();
        }
      }
      return;
    }
    openSettingsModal(undefined, item.sectionId, item.fieldId, true);
  }

  function handleJumpToPhrase(
    item: Extract<PaletteItem, { kind: "session" }>,
  ): void {
    if (!item.phraseJump) {
      handleSelectPaletteItem(item);
      return;
    }
    paletteOpen = false;
    app.inspector.closeFile();
    app.snooze.clearWoken(item.nodeId, item.sessionId);
    if (
      app.session.activeNodeId !== item.nodeId ||
      app.session.activeSessionId !== item.sessionId
    ) {
      handleSelectSession(item.nodeId, item.sessionId);
    }
    localSearchOpen = true;
    localSearchQuery = item.phraseJump.query;
    localSearchIncludeTools = item.phraseJump.includeTools;
    localSearchActiveMatchKey = item.phraseJump.matchKey;
    pendingPhraseJumpTurnId = item.phraseJump.targetTurnId ?? null;
    localSearchJumpSeq += 1;
    navigation.pushViewStep({
      kind: "session",
      nodeId: item.nodeId,
      sessionId: item.sessionId,
      localSearch: {
        open: true,
        query: item.phraseJump.query,
        includeTools: item.phraseJump.includeTools,
        activeMatchKey: item.phraseJump.matchKey,
        activeMatchIndex: localSearchActiveMatchIndex,
      },
    });
  }

  function getIntakeFocusFallback(): HTMLElement | null {
    if (isFocusableElement(composerTextareaEl)) return composerTextareaEl;
    if (isFocusableElement(leftOpenBtn)) return leftOpenBtn;
    if (isFocusableElement(rightOpenBtn)) return rightOpenBtn;
    return null;
  }

  // Recover focus cleanly if permission controls disappear within the same session while focused.
  let prevPermissionState = {
    visible: false,
    nodeId: null as string | null,
    sessionId: null as string | null,
    generation: -1,
  };
  $effect(() => {
    const visible = hasVisiblePermission;
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const generation = app.session.openGeneration;
    const sameSession =
      prevPermissionState.nodeId === nodeId &&
      prevPermissionState.sessionId === sessionId &&
      prevPermissionState.generation === generation;
    const disappearedInSameSession =
      prevPermissionState.visible && !visible && sameSession;
    prevPermissionState = { visible, nodeId, sessionId, generation };
    if (!disappearedInSameSession || !nodeId || !sessionId) return;
    void tick().then(() => {
      restorePermissionFocus(nodeId, sessionId, generation, null);
    });
  });
</script>

<div
  data-testid="app-shell"
  data-layout-mode={layout.mode}
  data-details-mode={layout.detailsAsSheet
    ? "sheet"
    : layout.canFloatDetails
      ? "floating"
      : "side"}
  style="--zavod-col-width: {layout.columnWidth}px; --zavod-col-gutter: {layout.gutter}px; --zavod-scrollbar-reserve: {layout.scrollbarWidth}px; --zavod-float-shift: {layout.floatingShiftPx}px; --zavod-float-right-extra: {layout.floatingShiftPx * 2}px;{visualViewportHeight !== null
    ? ` --zavod-viewport-height: ${visualViewportHeight}px;`
    : ''}"
  class="relative flex h-[var(--zavod-viewport-height,100dvh)] w-screen max-w-full overflow-hidden bg-bg-canvas text-text-primary {layout.isResizing
    ? 'zavod-no-motion'
    : ''}"
>
  <SidePanel
    side="left"
    {layout}
    suppressDismiss={hasOpenModal()}
    onAfterClose={() => shellFocus.handleOverlayAfterClose("left")}
    onUnpinnedByResize={() => void shellFocus.focusToggle("left", false, true)}
    onRestoredPinned={() =>
      void shellFocus.focusToggle("left", layout.leftOpen, true)}
  >
    <Sidebar
      ws={app.ws}
      shell={app.shell}
      session={app.session}
      archive={app.archive}
      snooze={app.snooze}
      preferences={app.preferences}
      updates={app.updates}
      quotas={app.quotas}
      sessionsByNodeOverride={projectedSessionsByNode}
      pendingLaunches={app.firstSend.pendingSidebarLaunches}
      draftNodeId={app.firstSend.draft.nodeId}
      isPhone={layout.isPhone}
      onOpenCreate={() => handleOpenHome()}
      onOpenCommandPalette={() => openCommandPalette()}
      onOpenPeers={(triggerEl) => openPeersModal("sidebar", triggerEl)}
      onOpenSettings={(triggerEl) => openSettingsModal(triggerEl)}
      onOpenUpdates={(triggerEl) => openUpdatesModal("sidebar", triggerEl)}
      onSelectSession={handleSelectSession}
      onArchiveSession={handleArchiveSession}
      onSnoozed={handleSnoozed}
      onRestoreSession={handleRestoreSession}
      onRetryPendingLaunch={(cmdId) => app.firstSend.retryBackgroundLaunch(cmdId)}
      onDismissPendingLaunch={(cmdId) => app.firstSend.dismissBackgroundLaunch(cmdId)}
      onCollapse={() => togglePanel("left")}
      onUndoArchive={() => void shellFocus.runUndoAction()}
      onDismissUndoToast={() => shellFocus.dismissUndoToast()}
      bind:collapseButtonEl={leftCollapseBtn}
      bind:createButtonEl={leftCreateBtn}
      bind:peersButtonEl={leftPeersBtn}
      bind:settingsButtonEl={leftSettingsBtn}
      bind:updatesButtonEl={leftUpdatesBtn}
    />
  </SidePanel>

  <!-- Center pane: unified 50px header + reading/composer column -->
  <main
    data-testid="center-pane"
    data-permission-visible={hasVisiblePermission ? "true" : "false"}
    class="relative flex min-w-0 flex-1 flex-col overflow-hidden {hasActiveSession
      ? 'bg-bg-canvas'
      : 'bg-bg-canvas'} {hasVisiblePermission ? 'permission-pane' : ''}"
  >
    <AppHeader
      bind:this={header}
      {layout}
      session={app.session.session}
      sessionStore={app.session}
      archive={app.archive}
      snooze={app.snooze}
      firstSend={app.firstSend}
      summary={activeSessionSummary}
      scheduleApi={app.api}
      discussionFilterModel={activeDiscussionFilterModel}
      chatModelLabel={activeChatModelLabel}
      onEnsureTriggerSettings={() => {
        if (activeNode?.nodeId) void ensureRemoteTriggerSettings(activeNode.nodeId);
      }}
      onOpenTriggerModelSettings={canOpenTriggerModelSettings
        ? openTriggerModelSettings
        : undefined}
      onQuote={(node, session, text) => composerRef?.appendScheduleQuote(node, session, text) ?? false}
      onOpenTurn={(turnId) => !app.session.loading && !!streamFeedRef?.jumpToTurn(turnId)}
      signals={sidebarSignals}
      wsConnected={app.ws.status === "connected"}
      summarySynced={activeNodeSummarySynced}
      openGeneration={app.session.openGeneration}
      node={activeNode}
      nodeDisplayName={activeNodeName}
      fallbackTaskRef={app.inspector.getWorkspaceState(
        app.session.activeNodeId,
        app.session.activeSessionId,
      ).primaryTaskRef ?? null}
      writeEnabled={sessionWritable}
      {hasActiveSession}
      {isSessionRoute}
      atlassian={app.api.atlassian}
      onToggleLeft={() => togglePanel("left")}
      onToggleRight={() => togglePanel("right")}
      onOpenLocalSearch={hasActiveSession ? () => openLocalSearch() : undefined}
      onRestartProcess={hasActiveSession ? () => void app.session.restart() : undefined}
      restartingProcess={app.session.restarting}
      restartDisabledReason={app.session.restartPhase === "uncertain"
        ? "Сначала сверьте состояние прошлого перезапуска"
        : effectiveSessionWriteDisabledReason}
      onOpenJiraSettings={(target, trigger) => {
        jiraLoginNodeId = target;
        shellFocus.rememberModalOpen("canvas", trigger);
        openSettingsModal(undefined, "nodes", "nodes.atlassian");
      }}
      onArchiveSession={handleArchiveSession}
      onSnoozed={handleSnoozed}
      onRestoreSession={handleRestoreSession}
      snoozeMorningHour={app.preferences.snoozeMorningHour}
      snoozeEveningHour={app.preferences.snoozeEveningHour}
      bind:leftToggleEl={leftOpenBtn}
      bind:rightToggleEl={rightOpenBtn}
    />
    <CommandIntakeStatus
      intake={app.intake}
      activeNodeId={isSessionRoute ? app.session.activeNodeId : null}
      activeSessionId={isSessionRoute ? app.session.activeSessionId : null}
      activeSessionOnline={isSessionRoute &&
        app.session.session !== null &&
        !subscriptionError &&
        !activeNodeOffline &&
        app.ws.status === "connected"}
      onOpenSession={handleSelectSession}
      revokeInvite={app.api.revokePeerInvite}
      onFocusFallback={getIntakeFocusFallback}
      isPhone={layout.isPhone}
    />

    {#if navigationNotice}
      <div class="zavod-column-track shrink-0 pt-2">
        <div
          role="status"
          data-testid="navigation-notice"
          class="zavod-column-shell flex items-center justify-between gap-2 rounded-md border border-status-warning/35 bg-status-warning-soft px-3 py-1.5 text-xs text-status-warning"
        >
          <span class="min-w-0 flex-1">{navigationNotice}</span>
          <Button variant="ghost" size="xs" onclick={() => (navigationNotice = null)}>
            Закрыть
          </Button>
        </div>
      </div>
    {/if}

    {#if hasActiveSession}
      <SessionSearchBar
        bind:this={sessionSearchRef}
        open={localSearchOpen}
        query={localSearchQuery}
        includeTools={localSearchIncludeTools}
        totalMatches={localSearchMatches.length}
        activeMatchIndex={Math.max(0, localSearchActiveMatchIndex)}
        isPhone={layout.isPhone}
        onQueryChange={(next) => {
          localSearchQuery = next;
          localSearchActiveMatchIndex = 0;
          localSearchActiveMatchKey = null;
          pendingPhraseJumpTurnId = null;
          localSearchJumpSeq += 1;
          navigation.updateCurrentStep({
            localSearch: {
              open: true,
              query: next,
              includeTools: localSearchIncludeTools,
              activeMatchKey: null,
              activeMatchIndex: 0,
            },
          });
        }}
        onToggleIncludeTools={() => {
          localSearchIncludeTools = !localSearchIncludeTools;
          localSearchJumpSeq += 1;
        }}
        onStepMatch={stepLocalSearchMatch}
        onOpenGlobalSearch={(q) => openCommandPalette(q, true)}
        onClose={closeLocalSearch}
      />
    {/if}

    {#if !layout.leftOpen && app.archive.errorList.length > 0}
      <div class="zavod-column-track shrink-0 pt-2">
        <div class="zavod-column-shell">
          <ArchiveErrorBannerList
            errors={app.archive.errorList}
            shell={app.shell}
            archive={app.archive}
            isPhone={layout.isPhone}
            slotTestId="closed-sidebar-archive-errors"
            class="max-h-[30dvh] overflow-y-auto overscroll-contain"
          />
        </div>
      </div>
    {/if}

    {#if isSessionRoute}
      {#if app.session.session}
        {#if loadError && subscriptionError !== "node_offline"}
          <div class="zavod-column-track pt-2">
            <div class="zavod-column-shell flex items-center justify-between gap-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
              <span role="alert">{loadError}</span>
              {#if canRetrySubscription}
                <Button variant="ghost" size="xs" onclick={() => app.session.resubscribe(true)}>
                  Повторить
                </Button>
              {/if}
            </div>
          </div>
        {/if}

        {#key app.session.openGeneration}
          <StatusBanners
            nodeName={activeNodeName ?? app.session.activeNodeId!}
            nodeOnline={!activeNodeOffline}
            hasUncertain={app.session.hasActiveUncertain}
            resyncing={app.session.resyncing}
            lastResyncReason={app.session.lastResyncReason}
            sandboxRestartRequired={app.session.sandboxRestartRequired}
            {integrationRestartRequired}
            restarting={app.session.restarting}
            restartError={null}
            pendingSubagentDialogs={app.session.pendingSubagentDialogStreams}
            onOpenSubagentDialog={handleInspectSubagent}
            onRestart={sessionWritable && app.session.restartPhase !== "uncertain"
              ? () => {
                  integrationRestartSessionKey = null;
                  void app.session.restart();
                }
              : undefined}
            onDismissIntegrationRestart={() => {
              integrationRestartSessionKey = null;
            }}
            onResync={() => app.session.resubscribe(true)}
            onOpenWorkspace={() => openInspectorTab("workspace")}
          />

          {#if hasFeedContent}
            <div
              bind:this={feedRegionEl}
              class="min-h-0 overflow-hidden {hasVisiblePermission
                ? 'flex-[0_1_auto]'
                : 'flex-1'}"
            >
              <StreamFeed
                bind:this={streamFeedRef}
                nodeId={app.session.activeNodeId!}
                sessionId={app.session.activeSessionId!}
                nodeEpoch={activeNodeEpoch}
                loading={app.session.loading}
                resyncing={app.session.resyncing}
                isOffline={activeNodeOffline || app.ws.status !== "connected"}
                serverTimeOffsetMs={app.session.serverTimeOffsetMs}
                readingState={app.readingState}
                streamId={app.session.rootStream?.id ?? ""}
                projectedTurns={rootTurns}
                projectedPlan={rootPlan}
                events={app.session.rootRelevantEvents}
                handoffEvents={app.session.handoffEvents}
                getStreamEvents={(id) => app.session.getStreamRelevantEvents(id)}
                streams={app.session.streams}
                sessionStatus={app.session.session.status}
                queueFeed={feedQueue}
                optimisticPending={activeOptimisticPending}
                startupSteps={liveSessionStartupSteps}
                capabilities={activeNode?.capabilities}
                getNode={(id) => app.shell.getNode(id)}
                getNodeDisplayName={(node) => app.preferences.getNodeDisplayName(node)}
                {hideLiveSubagentAction}
                hidePlanStrip={hasDialogSurface || showFloatingDetails}
                reserveScrollbarGutter={layout.scrollbarWidth > 0}
                layoutShiftPx={layout.floatingShiftPx}
                isPhone={layout.isPhone}
                defaultActionGroupExpanded={app.preferences.actionGroupDefault === "expanded"}
                visualizationMode={app.preferences.visualizationMode}
                messageTimeFormat={app.preferences.messageTimeFormat}
                searchQuery={localSearchOpen ? localSearchQuery : ""}
                activeSearchMatch={localSearchOpen ? reconciledLocalMatch.match : null}
                searchJumpSeq={localSearchJumpSeq}
                onInspectSubagent={handleInspectSubagent}
                onOpenFileLink={handleOpenMarkdownFileLink}
                onPreviewAttachment={handlePreviewFeedAttachment}
                onForkMessage={canForkActiveSession ? handleOpenForkModal : undefined}
                onScrollbarWidthChange={(sb) => layout.setScrollbarWidth(sb)}
                toolDetailsLoader={app.session.toolDetailsLoader}
              />
            </div>
          {:else if composerAtBottom && !hasVisiblePermission && !showFirstSendTransitionFeed}
            <div class="min-h-0 flex-1"></div>
          {/if}
        {/key}
      {:else if app.session.offlineSnapshot}
        {@const cached = app.session.offlineSnapshot}
        <div class="min-h-0 flex-1 overflow-hidden">
          <StreamFeed
            nodeId={cached.nodeId}
            sessionId={cached.sessionId}
            nodeEpoch={cached.nodeEpoch}
            isOffline={true}
            offlineSnapshotAt={cached.savedAtMs}
            readingState={app.readingState}
            streamId={cached.streams.find((s) => s.role === "root")?.id ?? ""}
            events={cached.events}
            streams={cached.streams}
            sessionStatus={cached.session.status}
            capabilities={activeNode?.capabilities}
            getNode={(id) => app.shell.getNode(id)}
            getNodeDisplayName={(node) => app.preferences.getNodeDisplayName(node)}
            hideLiveSubagentAction={true}
            reserveScrollbarGutter={layout.scrollbarWidth > 0}
            isPhone={layout.isPhone}
            defaultActionGroupExpanded={app.preferences.actionGroupDefault === "expanded"}
            visualizationMode={app.preferences.visualizationMode}
            messageTimeFormat={app.preferences.messageTimeFormat}
            onScrollbarWidthChange={(sb) => layout.setScrollbarWidth(sb)}
            toolDetailsLoader={app.session.toolDetailsLoader}
          />
        </div>
      {:else if !showFirstSendTransitionFeed && app.session.historyPreview && !activeNodeOffline && app.ws.status === "connected"}
        {@const recent = app.session.historyPreview}
        <div class="min-h-0 flex-1 overflow-hidden" data-testid="session-history-preview">
          <StreamFeed
            streamId={recent[0]!.streamId}
            events={recent}
            streams={[]}
            loading={true}
            isOffline={true}
            isPhone={layout.isPhone}
            reserveScrollbarGutter={layout.scrollbarWidth > 0}
          />
        </div>
        <div role="status" class="zavod-column-track py-1 text-center text-xs text-text-muted">
          Загружаем полную историю. Пока можно написать черновик.
        </div>
      {:else if !showFirstSendTransitionFeed}
        <div
          data-testid="session-open-state"
          class="flex flex-1 flex-col items-center justify-center gap-2 px-4 text-center text-xs text-text-muted"
        >
          {#if loadError}
            <span role="alert" class="text-status-danger">{loadError}</span>
            {#if canRetrySubscription}
              <Button variant="ghost" size="xs" onclick={() => app.session.resubscribe(true)}>
                Повторить
              </Button>
            {/if}
          {:else if activeNodeOffline}
            <span role="status">
              Машина {activeNodeName} сейчас недоступна. Сессия откроется после восстановления связи.
            </span>
          {:else if app.ws.status === "connecting" || app.session.loading}
            <span role="status">Загрузка снимка сессии…</span>
          {:else if app.ws.status !== "connected"}
            <span role="status">Ждём восстановления связи с сервером.</span>
          {/if}
        </div>
      {/if}
    {/if}

    {#if !showFloatingDetails && hasDialogSurface && !hasVisibleDialogPopup && rootPlan && rootPlan.entries.length > 0}
      <FeedPlanStrip
        plan={rootPlan}
        isOffline={activeNodeOffline || app.ws.status !== "connected"}
      />
    {/if}
    {#if isSessionRoute && app.session.activeNodeId && app.session.session && hasDialogSurface}
      <div
        data-testid="dialogs-region"
        onclickcapture={rememberQuestionTap}
        data-dialogs-scroll-region
        class="dialogs-region shrink-0 overflow-y-auto overscroll-contain {hasVisiblePermission
          ? 'pb-3 max-h-[min(72dvh,calc(100%-140px))]'
          : 'max-h-[min(72dvh,calc(100%-140px))]'} {layout.scrollbarWidth > 0
          ? 'zavod-scroll-region'
          : ''}"
      >
        <DialogsPanel
          nodeId={app.session.activeNodeId}
          sessionId={app.session.session.id}
          agySharedApi={app.session.session.harness === "agy" && activeNode?.supportsAgySharedPermissions
            ? app.api
            : undefined}
          onSharedNotice={(message) => (navigationNotice = message)}
          dialogs={app.session.openDialogs}
          allDialogs={app.session.dialogs}
          {readyQuestions}
          messageInput={composerTextareaEl}
          composer={app.composer}
          dialogStore={app.dialogs}
          nodeOnline={sessionWritable && !activeFirstSendLocked}
          writeDisabledReason={effectiveSessionWriteDisabledReason}
          clarificationTarget={dialogClarificationTarget}
          isPhone={layout.isPhone}
          focusGeneration={app.session.openGeneration}
          onPermissionCloseFocus={restorePermissionFocus}
        />
      </div>
    {/if}

    {#if showFirstSendTransitionFeed}
      {@const transitionText = isOptimisticFirstSend
        ? app.firstSend.draft.text
        : (justSubmittedSession?.handoff?.text ?? "")}
      {@const transitionAttachments = isOptimisticFirstSend
        ? app.firstSend.files.map((item, idx) => ({
            id: item.ref?.id ?? `draft-file-${idx}`,
            name: item.ref?.name ?? item.file?.name ?? `Файл ${idx + 1}`,
            relativePath: item.ref?.relativePath ?? "",
            mimeType: item.ref?.mimeType ?? item.file?.type ?? "application/octet-stream",
            sizeBytes: item.ref?.sizeBytes ?? item.file?.size ?? 0,
            createdAt: "",
          }))
        : [...(justSubmittedSession?.handoff?.attachments ?? [])]}
      <div
        data-testid="optimistic-first-send-feed"
        class="min-h-0 flex-1 overflow-y-auto zavod-column-track pt-[1.25rem] pb-[1.125rem]"
      >
        <div class="zavod-column-shell pr-[1px]">
          <UserMessageBubble
            segmentId="optimistic-first-send"
            message={{
              id: "optimistic-first-send",
              seq: 0,
              role: "user",
              createdAt: "",
              text: transitionText,
              attachments: transitionAttachments,
              deliveryState: "dispatching",
              inputMode: "send",
              streaming: false,
            }}
          />
          {#if transitionStartupSteps}
            <StartupChecklist steps={transitionStartupSteps} />
          {/if}
        </div>
      </div>
    {/if}

    <!-- Single persistent composer region: physical textarea never unmounts across draft, snapshot wait, or session switches -->
    <div
      bind:this={composerRegionEl}
      onclickcapture={guardRestoredComposer}
      data-testid="composer-region"
      data-gliding={composerGliding ? "true" : "false"}
      hidden={isSessionRoute && subscriptionError === "not_found"}
      class="composer-region flex min-h-0 flex-col {composerGliding
        ? 'overflow-visible'
        : `overflow-y-auto ${layout.scrollbarWidth > 0 ? 'zavod-scroll-region' : ''}`} {composerAtBottom
        ? hasDialogSurface
          ? hasVisiblePermission
            ? 'shrink-0 max-h-[45%] mt-auto'
            : 'shrink-0 max-h-[45%]'
          : offer
            ? 'shrink-0 max-h-[85%]'
            : 'shrink-0 max-h-[65dvh]'
        : 'flex-1'}"
    >
      <div
        class="w-full {composerAtBottom
          ? ''
          : 'my-auto pb-[var(--zavod-header-height)]'}"
      >
        {#if activeFirstSendLocked}
          <div class="zavod-column-track pt-2">
            <div
              role="alert"
              data-testid="session-first-send-lock-banner"
              class="zavod-column-shell flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
            >
              <span>
                Для этой сессии не завершена первая отправка. Завершите или сверьте её в форме запуска.
              </span>
              <Button variant="warning" size="xs" onclick={handleOpenHome}>
                Вернуться к первой отправке
              </Button>
            </div>
          </div>
        {:else if needsAgentSetup}
          <div class="zavod-column-track pt-2">
            <div class="zavod-column-shell flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border-subtle bg-bg-surface px-3 py-2 text-xs text-text-secondary">
              <span role="status" class="min-w-0 flex-[1_1_16rem]">
                На этой машине нет доступных агентов. Установите агента или укажите путь к программе.
              </span>
              <Button
                variant="secondary"
                class="max-sm:min-h-11"
                data-testid="draft-agent-settings"
                onclick={(event) => {
                  shellFocus.rememberModalOpen("canvas", event.currentTarget, "settings");
                  openSettingsModal(undefined, "agents", null, true);
                }}
              >
                Настройки агентов
              </Button>
            </div>
          </div>
        {/if}

        {#snippet discussionOffer()}
          {#if offer && offer.nodeId === app.session.activeNodeId && offer.sessionId === app.session.session?.id && offer.epoch === activeNode?.nodeEpoch}
            {#key JSON.stringify([offer.nodeId, offer.epoch, offer.sessionId, offer.rule.id, offer.rule.revision])}
              <DiscussionOffer
                {...offer}
                hidden={hasDialogSurface}
                filterModel={activeDiscussionFilterModel}
                chatModelLabel={activeChatModelLabel}
                onEnsureTriggerSettings={() => {
                  if (offer.nodeId) void ensureRemoteTriggerSettings(offer.nodeId);
                }}
                onOpenTriggerModelSettings={canOpenTriggerModelSettings
                  ? openTriggerModelSettings
                  : undefined}
              />
            {/key}
          {/if}
        {/snippet}
        <Composer
          {discussionOffer}
          bind:this={composerRef}
          {questionOpen}
          mode={isSessionRoute ? "session" : "draft"}
          nodeId={app.session.activeNodeId}
          session={app.session.session}
          sessionStore={app.session}
          composer={app.composer}
          firstSend={app.firstSend}
          preferences={app.preferences}
          nodes={displayNodeList}
          {nodesLoaded}
          nodesLoading={app.shell.loadingNodes}
          nodesError={app.shell.error}
          capabilities={activeCapabilities}
          {lastKnownTurnLaunchSettings}
          writeDisabledReason={effectiveSessionWriteDisabledReason}
          stopDisabledReason={writeDisabledReason}
          wsConnected={app.ws.status === "connected"}
          centered={!composerAtBottom}
          animateFirstSendGlide={isOptimisticFirstSend || isJustSubmitted}
          isPhone={layout.isPhone}
          bind:textareaEl={composerTextareaEl}
          onGlideStateChange={(gliding) => (composerGliding = gliding)}
          onFirstSendCompleted={handleFirstSendCompleted}
          onSessionSubmitStarted={handleSessionSubmitStarted}
          onOpenSession={handleSelectSession}
          onOpenPeers={(triggerEl) => openPeersModal("canvas", triggerEl)}
          atlassian={app.api.atlassian}
          onOpenJiraSettings={(target, trigger) => {
            jiraLoginNodeId = target;
            shellFocus.rememberModalOpen("canvas", trigger);
            openSettingsModal(undefined, "nodes", "nodes.atlassian");
          }}
          onNewSession={handleNewSession}
          onOpenWorkspace={() => openInspectorTab("workspace")}
          onRetryNodes={(opts) => void app.shell.loadNodes(opts)}
          onDismissRestartRequired={() => {
            if (app.session.activeNodeId && app.session.activeSessionId) {
              app.queue.clearRestartRequired(
                app.session.activeNodeId,
                app.session.activeSessionId,
              );
            }
          }}
        />
      </div>
    </div>

    {#if app.archive.undoToast && !layout.leftOpen}
      <div class="pointer-events-none fixed bottom-3 left-3 z-[var(--zavod-z-menu)] w-[min(264px,calc(100vw-24px))]">
        <div class="pointer-events-auto">
          <UndoToast
            toast={app.archive.undoToast}
            isPhone={layout.isPhone}
            onUndo={() => void shellFocus.runUndoAction()}
            onDismiss={() => shellFocus.dismissUndoToast()}
            onHoverChange={(hovered, owner) =>
              app.archive.setUndoHover(hovered, owner)}
            onFocusChange={(focused, owner) =>
              app.archive.setUndoFocus(focused, owner)}
          />
        </div>
      </div>
    {/if}
    {#if showFloatingDetails}
      {#key app.session.openGeneration}
        <FloatingDetails
          bind:this={floatingDetailsRef}
          session={app.session}
          inspector={app.inspector}
          projectCatalog={app.projectCatalog}
          capabilities={activeNode?.capabilities}
          getNode={(id) => app.shell.getNode(id)}
          getNodeDisplayName={(node) => app.preferences.getNodeDisplayName(node)}
          nodeDisplayName={activeNode ? app.preferences.getNodeDisplayName(activeNode) : ""}
          {writeDisabledReason}
          sessionChangeRequests={activeChangeRequests}
          suppressEscape={hasOpenModal() || localSearchOpen || changesOverlayOpen || effectiveSubagentDrawerOpen}
          onInspectSubagent={handleInspectSubagent}
          onOpenChanges={() => openInspectorTab("changes")}
          onJumpToPlanEntry={(entryId, stepTitle) => {
            streamFeedRef?.jumpToPlanEntry(entryId, stepTitle);
          }}
          onOpenForgeSettings={() => openSettingsModal(null, "nodes", "nodes.forgeIntegrations")}
        />
      {/key}
    {/if}
  </main>

  {#if !layout.canFloatDetails}
    <SidePanel
      side="right"
      {layout}
      suppressDismiss={hasOpenModal() || (hasActiveSession && inspectorTab === "changes")}
      onAfterClose={() => shellFocus.handleOverlayAfterClose("right")}
    >
      {#key app.session.openGeneration}
        <RightInspector
          bind:this={rightInspectorRef}
          session={app.session}
          subagentSession={app.subagentSession}
          dialogStore={app.dialogs}
          composer={app.composer}
          api={app.api}
          capabilities={activeNode?.capabilities}
          getNode={(id) => app.shell.getNode(id)}
          getNodeDisplayName={(node) => app.preferences.getNodeDisplayName(node)}
          inspector={app.inspector}
          projectCatalog={app.projectCatalog}
          nodeDisplayName={activeNode ? app.preferences.getNodeDisplayName(activeNode) : ""}
          isPhone={layout.isPhone}
          readingState={app.readingState}
          {writeDisabledReason}
          activeTab={inspectorTab}
          asSheet={layout.detailsAsSheet}
          {hasActiveSession}
          sessionChangeRequests={activeChangeRequests}
          onTabChange={(tab) => (inspectorTab = tab)}
          onClose={() => togglePanel("right")}
          onJumpToPlanEntry={(entryId, stepTitle) => {
            if (!layout.canFloatDetails && layout.rightOpen) {
              layout.closeRight();
            }
            streamFeedRef?.jumpToPlanEntry(entryId, stepTitle);
          }}
          onOpenForgeSettings={() => openSettingsModal(null, "nodes", "nodes.forgeIntegrations")}
          bind:closeButtonEl={rightCloseBtn}
        />
      {/key}
    </SidePanel>
  {/if}
</div>

{#if changeRequestEdit}
  <ChangeRequestLinkDialog
    disabledReason={linkDisabledReason}
    onSave={(url) => saveChangeRequestLink(url, true)}
    onCancel={() => (changeRequestEdit = null)}
  />
{/if}

<Dialog.Root
  open={changesOverlayOpen}
  onOpenChange={(next) => {
    if (!next && !changesDismissSuppressed) {
      inspectorTab = "workspace";
    }
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="changes-overlay-backdrop"
      style="z-index: calc(var(--zavod-z-menu) - 1);"
      class="zavod-changes-scrim fixed inset-0 bg-bg-scrim"
    />
    <Dialog.Content
      data-testid="changes-overlay"
      aria-describedby={undefined}
      escapeKeydownBehavior={changesDismissSuppressed
        ? "defer-otherwise-ignore"
        : "close"}
      interactOutsideBehavior={changesDismissSuppressed
        ? "defer-otherwise-ignore"
        : "close"}
      trapFocus={!changesDismissSuppressed}
      onOpenAutoFocus={(event) => {
        if (changesDismissSuppressed) {
          event.preventDefault();
        }
      }}
      onCloseAutoFocus={(event) => {
        if (
          changesDismissSuppressed ||
          effectiveSubagentDrawerOpen ||
          (document.activeElement instanceof HTMLElement &&
            document.activeElement !== document.body &&
            !changesDrawerEl?.contains(document.activeElement))
        ) {
          event.preventDefault();
        }
      }}
      style="z-index: var(--zavod-z-menu); {layout.isPhone ? '' : `--zavod-changes-w: ${changesOverlayWidth}px;`}"
      class="zavod-changes-drawer fixed inset-0 flex flex-col bg-bg-field text-text-primary shadow-[-18px_0_45px_rgba(0,0,0,0.4)] min-[961px]:left-auto min-[961px]:w-[min(var(--zavod-changes-w,900px),calc(100vw-248px))] min-[961px]:border-l min-[961px]:border-border-default"
    >
      {#snippet child({ props })}
        <div
          bind:this={changesDrawerEl}
          {...props}
          aria-modal={changesOverlayOpen ? "true" : undefined}
          inert={!changesOverlayOpen ? true : undefined}
        >
          {#if !layout.isPhone}
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="Изменить ширину панели изменений"
              data-testid="changes-overlay-resize-handle"
              onpointerdown={startChangesResize}
              onpointermove={moveChangesResize}
              onpointerup={endChangesResize}
              onpointercancel={endChangesResize}
              class="absolute inset-y-0 left-0 z-[var(--zavod-z-sticky)] hidden w-[0.4375rem] -translate-x-1/2 cursor-col-resize min-[961px]:block hover:bg-status-running/30 {resizingChangesOverlay ? 'bg-status-running/45' : ''}"
            ></div>
          {/if}
          <Dialog.Title class="sr-only">Changes</Dialog.Title>
          {#if hasActiveSession}
            {#key app.session.openGeneration}
              <ChangesTab
                session={app.session}
                inspector={app.inspector}
                active={changesOverlayOpen}
                overlayMode={true}
                suppressEscape={changesDismissSuppressed}
                onOpenFile={handleOpenDiffFile}
                onClose={() => (inspectorTab = "workspace")}
              />
            {/key}
          {/if}
        </div>
      {/snippet}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<Dialog.Root
  open={effectiveSubagentDrawerOpen}
  onOpenChange={(next) => {
    if (!next && !subagentDismissSuppressed) {
      closeSubagentDrawer();
    }
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="subagent-drawer-backdrop"
      style="z-index: calc(var(--zavod-z-menu) - 1);"
      class="zavod-changes-scrim fixed inset-0 bg-bg-scrim"
    />
    <Dialog.Content
      data-testid="subagent-drawer"
      aria-describedby={undefined}
      escapeKeydownBehavior={subagentDismissSuppressed
        ? "defer-otherwise-ignore"
        : "close"}
      interactOutsideBehavior={subagentDismissSuppressed
        ? "defer-otherwise-ignore"
        : "close"}
      trapFocus={!subagentDismissSuppressed}
      onEscapeKeydown={(event) => {
        if (subagentDismissSuppressed) {
          event.preventDefault();
          return;
        }
        if (subagentDrawerTabRef?.isSearchOpen()) {
          event.preventDefault();
          subagentDrawerTabRef.closeSearch(true);
        }
      }}
      onOpenAutoFocus={(event) => {
        if (subagentDismissSuppressed) {
          event.preventDefault();
        }
      }}
      onCloseAutoFocus={(event) => {
        const target = subagentDrawerReturnEl;
        subagentDrawerReturnEl = null;
        if (
          subagentDismissSuppressed ||
          (document.activeElement instanceof HTMLElement &&
            document.activeElement !== document.body &&
            !subagentDrawerEl?.contains(document.activeElement))
        ) {
          event.preventDefault();
          return;
        }
        event.preventDefault();
        const agentsBtn = document.querySelector<HTMLElement>(
          '[data-testid="floating-agents-btn"]',
        );
        const fallback =
          (isFocusableElement(target) ? target : null) ??
          (isFocusableElement(agentsBtn) ? agentsBtn : null) ??
          (isFocusableElement(rightOpenBtn) ? rightOpenBtn : null);
        if (fallback) {
          restoreFocusWithoutTooltip(fallback);
        }
      }}
      style="z-index: var(--zavod-z-menu); --zavod-float-shift: 0px;"
      class="zavod-changes-drawer fixed inset-0 flex flex-col bg-bg-panel text-text-primary shadow-[-18px_0_45px_rgba(0,0,0,0.4)] min-[961px]:left-auto min-[961px]:w-[min(540px,calc(100vw-272px))] min-[961px]:border-l min-[961px]:border-border-default"
    >
      {#snippet child({ props })}
        <div
          bind:this={subagentDrawerEl}
          {...props}
          aria-modal={effectiveSubagentDrawerOpen ? "true" : undefined}
          inert={!effectiveSubagentDrawerOpen ? true : undefined}
        >
          <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-2 border-b border-border-subtle px-[0.9375rem]">
            <Dialog.Title class="min-w-0 truncate text-[0.8125rem] leading-[1.21875rem] font-semibold text-text-primary">
              Запуски
            </Dialog.Title>
            <button
              type="button"
              data-testid="subagent-drawer-close-btn"
              aria-label="Закрыть панель запусков"
              onclick={() => closeSubagentDrawer()}
              class="inline-flex shrink-0 cursor-pointer items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary {layout.isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7'}"
            >
              <Icon name="x" size={16} />
            </button>
          </div>
          <div class="min-h-0 flex-1 overflow-hidden">
            {#if hasActiveSession}
              {#key app.session.openGeneration}
                <SubagentTab
                  bind:this={subagentDrawerTabRef}
                  session={app.session}
                  subagentSession={app.subagentSession}
                  dialogStore={app.dialogs}
                  composer={app.composer}
                  api={app.api}
                  capabilities={activeNode?.capabilities}
                  getNode={(id) => app.shell.getNode(id)}
                  getNodeDisplayName={(node) => app.preferences.getNodeDisplayName(node)}
                  isPhone={layout.isPhone}
                  readingState={app.readingState}
                  active={effectiveSubagentDrawerOpen}
                />
              {/key}
            {/if}
          </div>
        </div>
      {/snippet}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<PeersModal
  bind:open={peersModalOpen}
  api={app.api}
  onClose={() => (peersModalOpen = false)}
  onAfterClose={() => shellFocus.handleModalAfterClose()}
  onPeersChanged={() => void app.shell.loadNodes()}
/>

<SettingsModal
  bind:open={settingsModalOpen}
  api={app.api}
  preferences={app.preferences}
  isPhone={layout.isPhone}
  initialSectionId={settingsInitialSection}
  initialFieldId={settingsInitialField}
  {jiraLoginNodeId}
  session={app.session.session}
  agySharedApi={app.api}
  onRestartAgy={canRestartAgy ? restartAgy : undefined}
  activeNode={activeNode ?? (app.firstSend.draft.nodeId ? app.shell.getNode(app.firstSend.draft.nodeId) : undefined)}
  localNodeId={app.shell.localNodeId}
  nodes={app.shell.nodeList}
  canReturnToSearch={navReturn.canReturnToSearch}
  onReturnToSearch={() => {
    settingsModalOpen = false;
    navigation.returnToSearch();
  }}
  onOpenUpdates={() => openUpdatesModal("canvas", null)}
  updates={app.updates}
  onRefreshNodes={(opts) => app.shell.loadNodes(opts)}
  onLoadHarnessLaunchConfig={app.api.getHarnessLaunchConfig
    ? (nodeId) => app.api.getHarnessLaunchConfig!(nodeId)
    : undefined}
  onSaveHarnessLaunchConfig={app.api.updateHarnessLaunchConfig
    ? (nodeId, body) => app.api.updateHarnessLaunchConfig!(nodeId, body)
    : undefined}
  atlassian={app.api.atlassian}
  onAtlassianChanged={(changedNodeId, _product, connected) => {
    if (
      connected &&
      hasActiveSession &&
      app.session.activeNodeId === changedNodeId &&
      app.session.activeSessionId
    ) {
      integrationRestartSessionKey = `${changedNodeId}:${app.session.activeSessionId}`;
    } else if (!connected && integrationRestartSessionKey?.startsWith(`${changedNodeId}:`)) {
      integrationRestartSessionKey = null;
    }
  }}
  onLoadForgeStatus={app.api.getForgeStatus
    ? (nodeId, force) => app.api.getForgeStatus!(nodeId, force)
    : undefined}
  onSaveForgeConfig={app.api.updateForgeConfig
    ? (nodeId, body) => app.api.updateForgeConfig!(nodeId, body)
    : undefined}
  onLoginForgeHost={app.api.loginForgeHost
    ? (nodeId, body) => app.api.loginForgeHost!(nodeId, body)
    : undefined}
  onLogoutForgeHost={app.api.logoutForgeHost
    ? (nodeId, body) => app.api.logoutForgeHost!(nodeId, body)
    : undefined}
  onLoadNodeSettings={app.api.getNodeSettings
    ? (nodeId) => app.api.getNodeSettings!(nodeId)
    : undefined}
  onSaveNodeSettings={app.api.updateNodeSettings
    ? (nodeId, body) => app.api.updateNodeSettings!(nodeId, body)
    : undefined}
  onClose={() => (settingsModalOpen = false)}
  onAfterClose={() => {
    jiraLoginNodeId = null;
    invalidateRemoteTriggerSettings();
    shellFocus.handleModalAfterClose();
  }}
/>

<UpdatesModal
  bind:open={updatesModalOpen}
  updates={app.updates}
  nodes={app.shell.nodeList}
  localNodeId={app.shell.localNodeId}
  preferences={app.preferences}
  isPhone={layout.isPhone}
  onClose={() => (updatesModalOpen = false)}
  onAfterClose={() => shellFocus.handleModalAfterClose()}
/>

<ArchiveConfirmModal
  pending={app.archive.pendingConfirm}
  invalidationMessage={archiveConfirmInvalidation}
  busy={app.archive.pendingConfirm
    ? app.archive.isInFlight(
        app.archive.pendingConfirm.nodeId,
        app.archive.pendingConfirm.sessionId,
      )
    : false}
  isPhone={layout.isPhone}
  onConfirm={() => {
    shellFocus.markArchiveConfirmSubmitted();
    const pending = app.archive.pendingConfirm;
    const anchorList =
      pending?.mode === "guarded_hide" &&
      app.session.activeNodeId === pending.nodeId &&
      app.session.activeSessionId === pending.sessionId
        ? getOrderedVisibleActiveSessions()
        : undefined;
    void app.archive.confirmPendingAction().then((outcome) => {
      if (!pending || outcome.status !== "completed") return;
      if (pending.mode === "guarded_hide") {
        if (
          app.preferences.archiveAutoAdvance &&
          app.session.activeNodeId === pending.nodeId &&
          app.session.activeSessionId === pending.sessionId
        ) {
          advanceInbox(pending.nodeId, pending.sessionId, anchorList, true);
        }
      } else if (pending.mode === "legacy_restore") {
        app.archive.closeArchiveDrawer();
        handleSelectSession(pending.nodeId, pending.sessionId);
      }
    });
  }}
  onCancel={() => app.archive.cancelPendingConfirm()}
  onAfterClose={() => shellFocus.handleArchiveConfirmAfterClose()}
/>

<FileViewerModal
  bind:this={fileViewerRef}
  open={app.inspector.viewer.open}
  loading={app.inspector.viewer.loading}
  error={app.inspector.viewer.error}
  file={app.inspector.viewer.file}
  nodeId={app.inspector.viewer.nodeId}
  sessionId={app.inspector.viewer.sessionId}
  requestedPath={app.inspector.viewer.requestedPath}
  requestedRef={app.inspector.viewer.requestedRef}
  root={app.inspector.viewer.root}
  stale={app.inspector.viewer.stale}
  lineResolution={app.inspector.viewer.lineResolution}
  preferCode={app.inspector.viewer.preferCode}
  ambiguousCandidates={app.inspector.viewer.ambiguousCandidates}
  ambiguousFallback={app.inspector.viewer.ambiguousFallback}
  inFileQuery={app.inspector.viewer.inFileQuery}
  inFileMatchIndex={app.inspector.viewer.inFileMatchIndex}
  scrollTop={app.inspector.getViewerScrollTop()}
  isPhone={layout.isPhone}
  canGoBack={navReturn.canGoBack}
  canReturnToMessage={navReturn.canReturnToMessage}
  canReturnToSearch={navReturn.canReturnToSearch}
  onRefresh={app.inspector.viewer.root &&
  app.inspector.viewer.fileKey &&
  !app.inspector.viewer.ambiguousCandidates
    ? () => void app.inspector.refreshOpenFile()
    : undefined}
  onOpenFileLink={handleOpenMarkdownFileLink}
  onSelectAmbiguousCandidate={(candidate) => openFileCandidate(candidate)}
  onInFileSearchChange={(q, idx) => {
    app.inspector.setViewerInFileSearch(q, idx);
    if (navigation.currentStep?.kind === "file" && navigation.currentStep.file) {
      navigation.updateCurrentStep({
        file: { ...navigation.currentStep.file, inFileQuery: q, inFileMatchIndex: idx },
      });
    }
  }}
  onOpenGlobalSearch={(q) => openCommandPalette(q, true)}
  onGoBack={() => navigation.goBack()}
  onReturnToMessage={() => {
    app.inspector.closeFile();
    navigation.returnToMessage();
  }}
  onReturnToSearch={() => {
    navigation.returnToSearch();
  }}
  onOpenChanges={app.inspector.viewer.root?.rootKind === "project"
    ? () => {
        const projectName = app.inspector.viewer.root?.projectName ?? null;
        if (projectName && app.session.activeNodeId && app.session.activeSessionId) {
          app.inspector.changes.setProjectFilter(
            app.session.activeNodeId,
            app.session.activeSessionId,
            projectName,
          );
        }
        app.inspector.closeFile({ clearFocusTarget: true });
        openInspectorTab("changes");
      }
    : undefined}
  onScrollTopChange={(top) => app.inspector.setViewerScrollTop(top)}
  onClose={() => app.inspector.closeFile()}
  onAfterClose={() => shellFocus.handleFileViewerAfterClose()}
/>

<AttachmentPreviewModal
  open={feedPreviewTarget !== null}
  target={feedPreviewTarget}
  isPhone={layout.isPhone}
  onClose={() => {
    feedPreviewTarget = null;
  }}
  onAfterClose={() => {
    const targetEl = feedPreviewTriggerEl;
    feedPreviewTriggerEl = null;
    if (targetEl?.isConnected) {
      restoreFocusWithoutTooltip(targetEl);
    }
  }}
/>

<ForkSessionModal
  target={forkTarget}
  sourceTitle={app.session.session?.title ?? ""}
  sourceHarness={app.session.session?.harness ?? ""}
  capabilities={activeNode?.capabilities ?? []}
  submitting={forkSubmitting}
  error={forkError}
  isPhone={layout.isPhone}
  onConfirm={(params) => void handleConfirmFork(params)}
  onCancel={() => {
    if (forkSubmitting) return;
    forkTarget = null;
    forkError = null;
  }}
  onAfterClose={() => {
    const targetEl = forkTriggerEl;
    forkTriggerEl = null;
    if (targetEl?.isConnected) {
      restoreFocusWithoutTooltip(targetEl);
    }
  }}
/>

<CommandPalette
  bind:open={paletteOpen}
  query={paletteQuery}
  selectedIndex={paletteSelectedIndex}
  result={paletteResult}
  snooze={app.snooze}
  isPhone={layout.isPhone}
  selectQueryOnOpen={paletteSelectQueryOnOpen}
  initialScrollTop={paletteScrollTop}
  onQueryChange={(next) => {
    paletteQuery = next;
    navigation.updateCurrentStep({
      palette: {
        query: next,
        nodeFilter: paletteNodeFilter,
        selectedIndex: paletteSelectedIndex,
        scrollTop: paletteScrollTop,
      },
    });
  }}
  onSelectedIndexChange={(idx) => {
    paletteSelectedIndex = idx;
  }}
  onClearNodeFilter={() => {
    paletteNodeFilter = "all";
  }}
  onScrollTopChange={(top) => {
    paletteScrollTop = top;
  }}
  onSelectItem={handleSelectPaletteItem}
  onJumpToPhrase={handleJumpToPhrase}
  onClose={() => (paletteOpen = false)}
/>

<style>
  /* Join adjacent surfaces only when no notices or alerts separate them. */
  .dialogs-region:has(> :global(.question-folded:only-child)):not(:has(+ .composer-region :global(.zavod-composer-alerts-scroll > *))) {
    & + .composer-region {
      --question-gap: 0px;
      --message-top-radius: 0px;
    }

    & :global(.question-restore) {
      border-bottom-left-radius: 0;
      border-bottom-right-radius: 0;
      border-bottom-color: var(--zavod-border-default);
    }
  }

  .permission-pane {
    container-name: zavod-permission-pane;
    container-type: size;
  }

  @container zavod-permission-pane (max-height: 480px) {
    .dialogs-region {
      max-height: max(5rem, min(54%, calc(100% - 14rem), 22.5rem));
      padding-bottom: 0.5rem;
      border-bottom: 1px solid var(--zavod-border-strong);
    }

    .composer-region {
      max-height: 36%;
    }
  }

  :global(.zavod-changes-drawer) {
    will-change: translate;
  }

  /* Override bits-ui inline `pointer-events: auto` while closing so clicks pass through. */
  :global(.zavod-changes-drawer[data-state="closed"]),
  :global(.zavod-changes-scrim[data-state="closed"]) {
    pointer-events: none !important;
  }

  @media (prefers-reduced-motion: no-preference) {
    :global(.zavod-changes-drawer[data-state="open"]) {
      animation: zavod-changes-enter var(--zavod-panel-duration, 230ms)
        var(--zavod-panel-ease, cubic-bezier(0.32, 0.05, 0.2, 1)) both;
    }

    :global(.zavod-changes-drawer[data-state="closed"]) {
      animation: zavod-changes-exit 180ms
        var(--zavod-panel-ease, cubic-bezier(0.32, 0.05, 0.2, 1)) both;
    }

    :global(.zavod-changes-scrim[data-state="open"]) {
      animation: zavod-changes-scrim-enter var(--zavod-panel-duration, 230ms)
        ease-out both;
    }

    :global(.zavod-changes-scrim[data-state="closed"]) {
      animation: zavod-changes-scrim-exit 180ms ease-in both;
    }
  }

  @keyframes zavod-changes-enter {
    from {
      translate: 100% 0;
    }
    to {
      translate: 0 0;
    }
  }

  @keyframes zavod-changes-exit {
    from {
      translate: 0 0;
    }
    to {
      translate: 100% 0;
    }
  }

  @keyframes zavod-changes-scrim-enter {
    from {
      opacity: 0;
    }
    to {
      opacity: 1;
    }
  }

  @keyframes zavod-changes-scrim-exit {
    from {
      opacity: 1;
    }
    to {
      opacity: 0;
    }
  }
</style>
