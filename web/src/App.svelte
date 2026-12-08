<script lang="ts">
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import Composer from "./components/feed/Composer.svelte";
  import DialogsPanel from "./components/feed/DialogsPanel.svelte";
  import StatusBanners from "./components/feed/StatusBanners.svelte";
  import StreamFeed from "./components/feed/StreamFeed.svelte";
  import FileViewerModal from "./components/inspector/FileViewerModal.svelte";
  import RightInspector, {
    type InspectorTab,
  } from "./components/inspector/RightInspector.svelte";
  import ArchiveConfirmModal from "./components/sidebar/ArchiveConfirmModal.svelte";
  import ArchiveErrorBannerList from "./components/sidebar/ArchiveErrorBannerList.svelte";
  import PeersModal from "./components/sidebar/PeersModal.svelte";
  import SettingsModal from "./components/sidebar/SettingsModal.svelte";
  import Sidebar from "./components/sidebar/Sidebar.svelte";
  import UndoToast from "./components/sidebar/UndoToast.svelte";
  import AppHeader from "./components/ui/AppHeader.svelte";
  import Button from "./components/ui/Button.svelte";
  import SidePanel from "./components/ui/SidePanel.svelte";
  import {
    hasActivePermissionSurface,
    hasVisibleDialogSurface,
    isDialogReadyForDecision,
  } from "./lib/dialogReconciliation.js";
  import { buildFeedQueueView } from "./lib/feedQueueView.js";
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
  import { isPermissionDialog } from "./lib/permissionDialogs.js";
  import { computeSidebarSignals, sessionAddressKey } from "./lib/sessionList.js";
  import { SessionNavigationController } from "./lib/sessionNavigation.js";
  import { findLastTurnLaunchSettings } from "./lib/sessionRuntimeSettings.js";
  import { ShellFocusController } from "./lib/shellFocus.js";
  import { resolveClarificationTarget } from "./lib/steerTarget.js";
  import { getSessionWriteDisabledReason } from "./lib/writeAccess.js";
  import { projectStreamTurns } from "./lib/xray.js";
  import { createAppStores, type AppStores } from "./stores/app.svelte.js";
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
  // svelte-ignore state_referenced_locally
  const layout = externalLayout ?? new LayoutStore();

  let peersModalOpen = $state(false);
  let settingsModalOpen = $state(false);
  let inspectorTab = $state<InspectorTab>("workspace");

  const navigation = new SessionNavigationController(
    app.session,
    app.readingState,
  );
  let dialogsRegionEl = $state<HTMLDivElement | null>(null);
  let composerRegionEl = $state<HTMLDivElement | null>(null);
  let composerTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let composerGliding = $state(false);
  let visualViewportHeight = $state<number | null>(null);
  let justSubmittedSession = $state<{ nodeId: string; sessionId: string } | null>(
    null,
  );
  let autoReconciledCommandId = "";
  let lastReconciledSnapshot = { key: "", rev: 0 };
  let leftOpenBtn = $state<HTMLButtonElement | null>(null);
  let leftCollapseBtn = $state<HTMLButtonElement | null>(null);
  let leftCreateBtn = $state<HTMLButtonElement | null>(null);
  let leftPeersBtn = $state<HTMLButtonElement | null>(null);
  let leftSettingsBtn = $state<HTMLButtonElement | null>(null);
  let rightOpenBtn = $state<HTMLButtonElement | null>(null);
  let rightCloseBtn = $state<HTMLButtonElement | null>(null);

  const hasOpenModal = () =>
    peersModalOpen ||
    settingsModalOpen ||
    app.inspector.viewer.open ||
    app.archive.pendingConfirm !== null;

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
    getRightOpenBtn: () => rightOpenBtn,
    getRightCloseBtn: () => rightCloseBtn,
  });

  $effect.pre(() => {
    shellFocus.syncPinnedTransition(layout.isPinned);
  });

  $effect.pre(() => {
    shellFocus.syncArchiveConfirmOpen();
  });

  function openPeersModal(
    source: "sidebar" | "canvas",
    triggerEl?: HTMLElement | null,
  ): void {
    shellFocus.rememberModalOpen(source, triggerEl, "peers");
    peersModalOpen = true;
    if (source === "sidebar") layout.closeOverlay();
  }

  function openSettingsModal(triggerEl?: HTMLElement | null): void {
    shellFocus.rememberModalOpen("sidebar", triggerEl, "settings");
    settingsModalOpen = true;
    layout.closeOverlay();
  }

  function togglePanel(side: "left" | "right"): void {
    const openingOverlay =
      layout.isOverlay &&
      (side === "left" ? !layout.leftOpen : !layout.rightOpen);
    if (openingOverlay) {
      shellFocus.rememberOverlay(shellFocus.toggleRef(side, false));
    }
    if (side === "left") layout.toggleLeft();
    else layout.toggleRight();
    if (layout.isPinned) {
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
      layout.setScrollbarWidth(measureSystemScrollbarWidth());
    }
  }

  onMount(() => {
    if (autoStart) {
      app.start();
    }
    if (!externalLayout) {
      if (typeof window !== "undefined" && window.innerWidth > 0) {
        layout.setViewportWidth(window.innerWidth);
      }
      layout.setScrollbarWidth(measureSystemScrollbarWidth());
    }
    syncVisualViewportHeight();
    const unmountNavigation = navigation.mount();
    window.addEventListener("resize", handleWindowResize);
    window.visualViewport?.addEventListener("resize", syncVisualViewportHeight);
    return () => {
      unmountNavigation();
      window.removeEventListener("resize", handleWindowResize);
      window.visualViewport?.removeEventListener("resize", syncVisualViewportHeight);
    };
  });

  onDestroy(() => {
    if (ownsStores) {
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

  // Automatically read first-send receipts once after reload when the original node
  // is confirmed online; never retries any write automatically.
  $effect(() => {
    const attempt = app.firstSend.attempt;
    if (!attempt?.fromStorage) return;
    if (attempt.createCommandId === autoReconciledCommandId) return;
    if (app.ws.status !== "connected" || !app.firstSend.canReconcile) return;
    const node = app.shell.getNode(attempt.nodeId);
    if (!node || node.state !== "online") return;

    autoReconciledCommandId = attempt.createCommandId;
    void app.firstSend.reconcile().then((result) => {
      if (result.kind === "completed") {
        handleFirstSendCompleted(result.target, result.shouldNavigate);
      }
    });
  });

  $effect(() => {
    app.inspector.syncActiveSession(
      app.session.activeNodeId,
      app.session.activeSessionId,
      app.session.openGeneration,
      app.session.session !== null,
    );
  });

  $effect(() => {
    navigation.syncEffect(
      app.session.activeNodeId,
      app.session.activeSessionId,
      app.session.subscriptionError === "not_found",
    );
  });

  let activeNode = $derived(
    app.session.activeNodeId
      ? app.shell.getNode(app.session.activeNodeId)
      : undefined,
  );

  let activeNodeName = $derived(activeNode?.name ?? app.session.activeNodeId);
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
  let writeDisabledReason = $derived(
    getSessionWriteDisabledReason({
      nodeState: activeNode?.state,
      wsStatus: app.ws.status,
      resyncing: app.session.resyncing,
      subscriptionError,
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
  const activeSessionSummary = $derived(
    app.session.activeNodeId && app.session.activeSessionId
      ? app.shell.getSessionSummary(
          app.session.activeNodeId,
          app.session.activeSessionId,
        )
      : undefined,
  );
  const sidebarSignals = $derived(
    computeSidebarSignals(
      app.shell.nodeList,
      app.shell.sessionsByNode,
      app.ws.status,
      app.shell.nodeSummarySynced,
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
  const rootTurns = $derived(
    app.session.rootStream
      ? projectStreamTurns(app.session.events, app.session.rootStream.id, {
          ...(app.session.activeSessionId
            ? { sessionId: app.session.activeSessionId }
            : {}),
        })
      : [],
  );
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
      node: activeNode,
      cursor: activeSessionCursor,
      capabilities: activeCapabilities,
      streams: app.session.streams,
      events: app.session.events,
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
  const hasFeedContent = $derived(hasHistory || hasQueueFeedContent);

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
    const dlgs = app.session.dialogs;
    const evs = app.session.events;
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
      app.composer.reconcileWithSession(nodeId, sessionId, q, evs);
      app.dialogs.reconcileWithSession(
        nodeId,
        sessionId,
        dlgs,
        evs,
        isFreshSnapshot,
        snapshotReady,
      );
    });
  });

  const dialogClarificationTarget = $derived(
    resolveClarificationTarget({
      session: app.session.session,
      node: activeNode,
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
  const hasVisiblePermission = $derived.by(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.session?.id;
    if (!isSessionRoute || !nodeId || !sessionId || !hasDialogSurface) return false;
    return hasActivePermissionSurface(app.session.dialogs, (requestId) =>
      app.dialogs.getOperation(nodeId, sessionId, requestId),
    );
  });
  const composerAtBottom = $derived(
    isSessionRoute &&
      (hasFeedContent ||
        isJustSubmitted ||
        hasDialogSurface ||
        app.session.session === null),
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

  function handleSelectSession(nodeId: string, sessionId: string): void {
    navigation.selectSession(nodeId, sessionId);
    if (layout.isOverlay && layout.overlayPanel === "left") {
      layout.closeLeft();
    }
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
    if (hasOpenModal() || (layout.isOverlay && layout.overlayPanel !== null)) {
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

  interface OpenedPermissionFocusRef {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly openGeneration: number;
    readonly requestId: string;
  }

  const activeOpenedPermission = $derived.by<OpenedPermissionFocusRef | null>(() => {
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.session?.id;
    if (!isSessionRoute || !nodeId || !sessionId || !hasDialogSurface) return null;
    const openedId = app.dialogs.getOpenedPermissionId(nodeId, sessionId);
    if (!openedId) return null;
    const dlg = app.session.dialogs.find(
      (d) =>
        d.requestId === openedId &&
        isPermissionDialog(d) &&
        isDialogReadyForDecision(
          d,
          app.dialogs.getOperation(nodeId, sessionId, d.requestId),
        ),
    );
    if (!dlg) return null;
    return {
      nodeId,
      sessionId,
      openGeneration: app.session.openGeneration,
      requestId: dlg.requestId,
    };
  });

  let trackedOpenedPermission: OpenedPermissionFocusRef | null = null;

  $effect.pre(() => {
    const next = activeOpenedPermission;
    const prev = trackedOpenedPermission;
    trackedOpenedPermission = next;
    if (!prev || next !== null) return;

    untrack(() => {
      if (
        app.session.activeNodeId !== prev.nodeId ||
        app.session.activeSessionId !== prev.sessionId ||
        app.session.openGeneration !== prev.openGeneration
      ) {
        return;
      }
      // Manual collapse to the waiting gate keeps the dialog ready and restores its own trigger focus.
      const stillReady = app.session.dialogs.some(
        (d) =>
          d.requestId === prev.requestId &&
          isPermissionDialog(d) &&
          isDialogReadyForDecision(
            d,
            app.dialogs.getOperation(prev.nodeId, prev.sessionId, d.requestId),
          ),
      );
      if (stillReady) return;

      const cardEl =
        dialogsRegionEl?.querySelector<HTMLElement>('[data-testid="permission-dock"]') ?? null;
      const active = typeof document !== "undefined" ? document.activeElement : null;
      const focusInsideCard = Boolean(
        cardEl &&
          cardEl.dataset.dialogId === prev.requestId &&
          active &&
          cardEl.contains(active),
      );
      const focusAlreadyDropped = !cardEl && !isUsableFocusTarget(active);
      if (!focusInsideCard && !focusAlreadyDropped) return;

      schedulePermissionCloseFocusReturn(prev);
    });
  });

  function schedulePermissionCloseFocusReturn(
    target: OpenedPermissionFocusRef,
  ): void {
    void tick().then(() => {
      if (
        app.session.activeNodeId !== target.nodeId ||
        app.session.activeSessionId !== target.sessionId ||
        app.session.openGeneration !== target.openGeneration ||
        app.session.subscriptionError === "not_found"
      ) {
        return;
      }
      if (hasOpenModal() || (layout.isOverlay && layout.overlayPanel !== null)) {
        return;
      }
      if (isUsableFocusTarget(document.activeElement)) {
        return;
      }
      if (dialogsRegionEl?.querySelector('[data-testid="permission-dock"]')) {
        return;
      }
      const gateBar =
        dialogsRegionEl?.querySelector<HTMLElement>(
          '[data-testid="permission-gate-bar"]',
        ) ?? null;
      if (gateBar && isFocusableElement(gateBar)) {
        gateBar.scrollIntoView?.({ block: "nearest" });
        restoreFocusWithoutTooltip(gateBar);
        return;
      }
      if (isFocusableElement(composerTextareaEl)) {
        restoreFocusWithoutTooltip(composerTextareaEl);
      }
    });
  }

  function handleFirstSendCompleted(
    target: { nodeId: string; sessionId: string },
    shouldNavigate: boolean,
  ): void {
    if (!shouldNavigate || isSessionRoute) return;
    const returnFocus = shouldReturnFocusToComposer();
    justSubmittedSession = target;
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
    inspectorTab = tab;
    if (layout.isOverlay) {
      shellFocus.rememberOverlay(
        isUsableFocusTarget(document.activeElement)
          ? document.activeElement
          : rightOpenBtn,
      );
    }
    layout.openRight();
  }

  function handleInspectSubagent(streamId: string): void {
    app.session.selectSubagent(streamId);
    openInspectorTab("subagent");
  }
</script>

<div
  data-testid="app-shell"
  data-layout-mode={layout.mode}
  data-details-mode={layout.detailsAsSheet ? "sheet" : "side"}
  style="--zavod-col-width: {layout.columnWidth}px; --zavod-col-gutter: {layout.gutter}px; --zavod-scrollbar-reserve: {layout.scrollbarWidth}px;{visualViewportHeight !== null
    ? ` --zavod-viewport-height: ${visualViewportHeight}px;`
    : ''}"
  class="relative flex h-[var(--zavod-viewport-height,100dvh)] w-screen max-w-full overflow-hidden bg-bg-canvas text-text-primary"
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
      isPhone={layout.isPhone}
      onOpenCreate={() => handleOpenHome()}
      onOpenPeers={(triggerEl) => openPeersModal("sidebar", triggerEl)}
      onOpenSettings={(triggerEl) => openSettingsModal(triggerEl)}
      onSelectSession={handleSelectSession}
      onCollapse={() => togglePanel("left")}
      onUndoArchive={() => void shellFocus.runUndoAction()}
      onDismissUndoToast={() => shellFocus.dismissUndoToast()}
      bind:collapseButtonEl={leftCollapseBtn}
      bind:createButtonEl={leftCreateBtn}
      bind:peersButtonEl={leftPeersBtn}
      bind:settingsButtonEl={leftSettingsBtn}
    />
  </SidePanel>

  <!-- Center pane: unified 50px header + reading/composer column -->
  <main
    data-testid="center-pane"
    data-permission-visible={hasVisiblePermission ? "true" : "false"}
    class="relative flex min-w-0 flex-1 flex-col overflow-hidden bg-bg-canvas {hasVisiblePermission
      ? 'permission-pane'
      : ''}"
  >
    <AppHeader
      {layout}
      session={app.session.session}
      sessionStore={app.session}
      archive={app.archive}
      firstSend={app.firstSend}
      summary={activeSessionSummary}
      signals={sidebarSignals}
      wsConnected={app.ws.status === "connected"}
      summarySynced={activeNodeSummarySynced}
      openGeneration={app.session.openGeneration}
      node={activeNode}
      writeEnabled={sessionWritable}
      {hasActiveSession}
      {isSessionRoute}
      onToggleLeft={() => togglePanel("left")}
      onToggleRight={() => togglePanel("right")}
      bind:leftToggleEl={leftOpenBtn}
      bind:rightToggleEl={rightOpenBtn}
    />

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
            restarting={app.session.restarting}
            restartError={null}
            onRestart={sessionWritable && app.session.restartPhase !== "uncertain"
              ? () => void app.session.restart()
              : undefined}
            onResync={() => app.session.resubscribe(true)}
            onOpenWorkspace={() => openInspectorTab("workspace")}
          />

          {#if hasFeedContent}
            <div
              class="min-h-0 overflow-hidden {hasVisiblePermission
                ? 'flex-[0_1_auto]'
                : 'flex-1'}"
            >
              <StreamFeed
                nodeId={app.session.activeNodeId!}
                sessionId={app.session.activeSessionId!}
                nodeEpoch={activeNodeEpoch}
                loading={app.session.loading}
                resyncing={app.session.resyncing}
                readingState={app.readingState}
                streamId={app.session.rootStream?.id ?? ""}
                projectedTurns={rootTurns}
                events={app.session.events}
                streams={app.session.streams}
                sessionStatus={app.session.session.status}
                dialogAnswerMode={activeCapabilities?.dialogAnswerMode}
                queueFeed={feedQueue}
                reserveScrollbarGutter={layout.scrollbarWidth > 0}
                onInspectSubagent={handleInspectSubagent}
                onScrollbarWidthChange={(sb) => layout.setScrollbarWidth(sb)}
              />
            </div>
          {:else if composerAtBottom && !hasVisiblePermission}
            <div class="min-h-0 flex-1"></div>
          {/if}
        {/key}
      {:else}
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

    {#if isSessionRoute && app.session.activeNodeId && app.session.session && hasDialogSurface}
      <div
        bind:this={dialogsRegionEl}
        data-testid="dialogs-region"
        data-dialogs-scroll-region
        class="dialogs-region shrink-0 overflow-y-auto overscroll-contain {hasVisiblePermission
          ? 'pb-3 max-h-[min(54%,calc(55%-90px),360px)]'
          : 'max-h-[min(54%,calc(100%-176px),360px)]'} {layout.scrollbarWidth > 0
          ? 'zavod-scroll-region'
          : ''}"
      >
        <DialogsPanel
          nodeId={app.session.activeNodeId}
          sessionId={app.session.session.id}
          dialogs={app.session.openDialogs}
          allDialogs={app.session.dialogs}
          composer={app.composer}
          dialogStore={app.dialogs}
          nodeOnline={sessionWritable && !activeFirstSendLocked}
          writeDisabledReason={effectiveSessionWriteDisabledReason}
          resyncing={app.session.resyncing}
          clarificationTarget={dialogClarificationTarget}
          isPhone={layout.isPhone}
          onReconcileSession={() => {
            if (app.session.activeNodeId && app.session.activeSessionId) {
              app.session.resubscribe(true);
            }
          }}
        />
      </div>
      {#if hasVisiblePermission}
        <div
          data-testid="permission-scroll-hint"
          class="permission-scroll-hint zavod-column-track shrink-0 border-b border-border-subtle bg-bg-panel/90 py-0.5 text-[11px] leading-4 text-text-secondary"
        >
          <div class="zavod-column-shell truncate">
            Внутри запроса есть прокрутка
          </div>
        </div>
      {/if}
    {/if}

    <!-- Single persistent composer region: physical textarea never unmounts across draft, snapshot wait, or session switches -->
    <div
      bind:this={composerRegionEl}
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
        {/if}

        <Composer
          mode={isSessionRoute ? "session" : "draft"}
          nodeId={app.session.activeNodeId}
          session={app.session.session}
          sessionStore={app.session}
          composer={app.composer}
          firstSend={app.firstSend}
          preferences={app.preferences}
          nodes={app.shell.nodeList}
          {nodesLoaded}
          nodesLoading={app.shell.loadingNodes}
          nodesError={app.shell.error}
          capabilities={activeCapabilities}
          {lastKnownTurnLaunchSettings}
          writeDisabledReason={effectiveSessionWriteDisabledReason}
          stopDisabledReason={writeDisabledReason}
          wsConnected={app.ws.status === "connected"}
          centered={!composerAtBottom}
          animateFirstSendGlide={isJustSubmitted}
          isPhone={layout.isPhone}
          bind:textareaEl={composerTextareaEl}
          onGlideStateChange={(gliding) => (composerGliding = gliding)}
          onFirstSendCompleted={handleFirstSendCompleted}
          onOpenSession={handleSelectSession}
          onOpenPeers={(triggerEl) => openPeersModal("canvas", triggerEl)}
          onOpenWorkspace={() => openInspectorTab("workspace")}
          onRetryNodes={() => void app.shell.loadNodes()}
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
  </main>

  <SidePanel
    side="right"
    {layout}
    suppressDismiss={hasOpenModal()}
    onAfterClose={() => shellFocus.handleOverlayAfterClose("right")}
    onUnpinnedByResize={() => void shellFocus.focusToggle("right", false, true)}
    onRestoredPinned={() =>
      void shellFocus.focusToggle("right", layout.rightOpen, true)}
  >
    {#key app.session.openGeneration}
      <RightInspector
        session={app.session}
        inspector={app.inspector}
        readingState={app.readingState}
        {writeDisabledReason}
        activeTab={inspectorTab}
        asSheet={layout.detailsAsSheet}
        {hasActiveSession}
        onTabChange={(tab) => (inspectorTab = tab)}
        onClose={() => togglePanel("right")}
        bind:closeButtonEl={rightCloseBtn}
      />
    {/key}
  </SidePanel>
</div>

<PeersModal
  bind:open={peersModalOpen}
  api={app.api}
  onClose={() => (peersModalOpen = false)}
  onAfterClose={() => shellFocus.handleModalAfterClose()}
  onPeersChanged={() => void app.shell.loadNodes()}
/>

<SettingsModal
  bind:open={settingsModalOpen}
  preferences={app.preferences}
  isPhone={layout.isPhone}
  onClose={() => (settingsModalOpen = false)}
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
    void app.archive.confirmPendingAction();
  }}
  onCancel={() => app.archive.cancelPendingConfirm()}
  onAfterClose={() => shellFocus.handleArchiveConfirmAfterClose()}
/>

<FileViewerModal
  open={app.inspector.viewer.open}
  loading={app.inspector.viewer.loading}
  error={app.inspector.viewer.error}
  file={app.inspector.viewer.file}
  requestedPath={app.inspector.viewer.requestedPath}
  onClose={() => app.inspector.closeFile()}
  onAfterClose={() => shellFocus.handleFileViewerAfterClose()}
/>

<style>
  .permission-pane {
    container-name: zavod-permission-pane;
    container-type: size;
  }

  .permission-scroll-hint {
    display: none;
  }

  @container zavod-permission-pane (max-height: 480px) {
    .dialogs-region {
      max-height: max(80px, min(54%, calc(100% - 224px), 360px));
      padding-bottom: 8px;
      border-bottom: 1px solid var(--zavod-border-strong);
    }

    .permission-scroll-hint {
      display: block;
    }

    .composer-region {
      max-height: 36%;
    }
  }
</style>
