<script lang="ts">
  import { onDestroy, onMount, tick } from "svelte";
  import Composer from "./components/feed/Composer.svelte";
  import DialogsPanel from "./components/feed/DialogsPanel.svelte";
  import QueuePanel from "./components/feed/QueuePanel.svelte";
  import StatusBanners from "./components/feed/StatusBanners.svelte";
  import StreamFeed from "./components/feed/StreamFeed.svelte";
  import FileViewerModal from "./components/inspector/FileViewerModal.svelte";
  import RightInspector, {
    type InspectorTab,
  } from "./components/inspector/RightInspector.svelte";
  import ArchiveConfirmModal from "./components/sidebar/ArchiveConfirmModal.svelte";
  import ArchiveErrorBannerList from "./components/sidebar/ArchiveErrorBannerList.svelte";
  import PeersModal from "./components/sidebar/PeersModal.svelte";
  import Sidebar from "./components/sidebar/Sidebar.svelte";
  import UndoToast from "./components/sidebar/UndoToast.svelte";
  import AppHeader from "./components/ui/AppHeader.svelte";
  import Button from "./components/ui/Button.svelte";
  import SidePanel from "./components/ui/SidePanel.svelte";
  import { pickInitialDraftNodeId } from "./lib/firstSendTarget.js";
  import {
    hasExternalTextSelection,
    isFocusableElement,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "./lib/focus.js";
  import { computeSidebarSignals } from "./lib/sessionList.js";
  import { SessionNavigationController } from "./lib/sessionNavigation.js";
  import { ShellFocusController } from "./lib/shellFocus.js";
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
  let inspectorTab = $state<InspectorTab>("workspace");

  const navigation = new SessionNavigationController(
    app.session,
    app.readingState,
  );
  let composerRegionEl = $state<HTMLDivElement | null>(null);
  let composerTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let composerGliding = $state(false);
  let justSubmittedSession = $state<{ nodeId: string; sessionId: string } | null>(
    null,
  );
  let pendingFirstSendFocus = $state<{
    nodeId: string;
    sessionId: string;
  } | null>(null);
  let autoReconciledCommandId = "";
  let leftOpenBtn = $state<HTMLButtonElement | null>(null);
  let leftCollapseBtn = $state<HTMLButtonElement | null>(null);
  let leftCreateBtn = $state<HTMLButtonElement | null>(null);
  let leftPeersBtn = $state<HTMLButtonElement | null>(null);
  let rightOpenBtn = $state<HTMLButtonElement | null>(null);
  let rightCloseBtn = $state<HTMLButtonElement | null>(null);

  const hasOpenModal = () =>
    peersModalOpen ||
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
    shellFocus.rememberModalOpen(source, triggerEl);
    peersModalOpen = true;
    if (source === "sidebar") layout.closeOverlay();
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

  function handleWindowResize(): void {
    if (typeof window !== "undefined" && window.innerWidth > 0) {
      layout.setViewportWidth(window.innerWidth);
    }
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
    const unmountNavigation = navigation.mount();
    window.addEventListener("resize", handleWindowResize);
    return () => {
      unmountNavigation();
      window.removeEventListener("resize", handleWindowResize);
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

  // Populate initial draft node only after the REST catalog confirms localNodeId,
  // and keep capabilities synced without ever overwriting user selections or
  // auto-switching an offline/missing node.
  $effect(() => {
    const nodes = app.shell.nodeList;
    if (app.firstSend.attempt !== null) return;
    const selectedNodeId = app.firstSend.draft.nodeId;
    if (selectedNodeId === null) {
      const initial = pickInitialDraftNodeId(
        nodes,
        app.shell.localNodeId,
        app.shell.catalogLoaded,
      );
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
  let activeNodeEpoch = $derived(
    app.session.activeNodeId && app.session.activeSessionId
      ? (app.session.getCursor(app.session.activeNodeId, app.session.activeSessionId)
          ?.nodeEpoch ??
          activeNode?.nodeEpoch ??
          null)
      : null,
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
    activeFirstSendLocked
      ? "Для этой сессии не завершена первая отправка. Вернитесь к черновику для сверки или продолжения."
      : writeDisabledReason,
  );
  let sessionWritable = $derived(writeDisabledReason === null);

  function subscriptionErrorMessage(): string | null {
    switch (subscriptionError) {
      case null:
        return null;
      case "node_offline":
        return `Node ${activeNodeName} is offline. The session will open when the node reconnects.`;
      case "not_found":
        return `This session no longer exists on ${activeNodeName}.`;
      case "connection_unavailable":
        return "Waiting for the WebSocket to reconnect.";
      default:
        return `Could not load the session from ${activeNodeName} (${subscriptionError}).`;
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
      ? projectStreamTurns(app.session.events, app.session.rootStream.id)
      : [],
  );
  const hasHistory = $derived(rootTurns.length > 0);
  const isJustSubmitted = $derived(
    Boolean(
      justSubmittedSession &&
        app.session.activeNodeId === justSubmittedSession.nodeId &&
        app.session.activeSessionId === justSubmittedSession.sessionId,
    ),
  );
  const composerAtBottom = $derived(
    isSessionRoute &&
      (hasHistory || isJustSubmitted || app.session.session === null),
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

  function canReturnFirstSendFocus(allowComposerControls: boolean): boolean {
    if (hasOpenModal()) return false;
    if (layout.isOverlay && layout.overlayPanel !== null) return false;
    const active = document.activeElement;
    if (isUsableFocusTarget(active)) {
      if (active === composerTextareaEl) return true;
      if (!allowComposerControls || !composerRegionEl?.contains(active)) {
        return false;
      }
    }
    if (hasExternalTextSelection(composerRegionEl)) return false;
    return isFocusableElement(composerTextareaEl);
  }

  function focusComposerForFirstSend(
    target: { nodeId: string; sessionId: string },
    allowComposerControls: boolean,
    clearOnAttempt: boolean,
  ): void {
    void tick().then(() => {
      const pending = pendingFirstSendFocus;
      if (
        !pending ||
        pending.nodeId !== target.nodeId ||
        pending.sessionId !== target.sessionId
      ) {
        return;
      }
      if (
        app.session.activeNodeId !== target.nodeId ||
        app.session.activeSessionId !== target.sessionId ||
        app.session.subscriptionError === "not_found"
      ) {
        pendingFirstSendFocus = null;
        return;
      }
      if (
        canReturnFirstSendFocus(allowComposerControls) &&
        composerTextareaEl &&
        document.activeElement !== composerTextareaEl
      ) {
        restoreFocusWithoutTooltip(composerTextareaEl);
      }
      if (clearOnAttempt) {
        pendingFirstSendFocus = null;
      }
    });
  }

  $effect(() => {
    const pending = pendingFirstSendFocus;
    if (!pending || typeof document === "undefined") return;
    const onFocusIn = (event: FocusEvent): void => {
      const target = event.target;
      if (target instanceof Node && target !== composerTextareaEl) {
        pendingFirstSendFocus = null;
      }
    };
    const onSelectionChange = (): void => {
      if (hasExternalTextSelection(composerRegionEl)) {
        pendingFirstSendFocus = null;
      }
    };
    document.addEventListener("focusin", onFocusIn, true);
    document.addEventListener("selectionchange", onSelectionChange);
    return () => {
      document.removeEventListener("focusin", onFocusIn, true);
      document.removeEventListener("selectionchange", onSelectionChange);
    };
  });

  $effect(() => {
    const pending = pendingFirstSendFocus;
    if (!pending) return;
    const stillOnTarget =
      isSessionRoute &&
      app.session.activeNodeId === pending.nodeId &&
      app.session.activeSessionId === pending.sessionId &&
      app.session.subscriptionError !== "not_found";
    if (
      !stillOnTarget ||
      hasOpenModal() ||
      (layout.isOverlay && layout.overlayPanel !== null)
    ) {
      pendingFirstSendFocus = null;
      return;
    }
    if (app.session.session?.id === pending.sessionId) {
      focusComposerForFirstSend(pending, false, true);
    }
  });

  function handleFirstSendCompleted(
    target: { nodeId: string; sessionId: string },
    shouldNavigate: boolean,
  ): void {
    if (!shouldNavigate || isSessionRoute) return;
    justSubmittedSession = target;
    handleSelectSession(target.nodeId, target.sessionId);
    if (canReturnFirstSendFocus(true)) {
      pendingFirstSendFocus = target;
      focusComposerForFirstSend(target, true, false);
    } else {
      pendingFirstSendFocus = null;
    }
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
  style="--zavod-col-width: {layout.columnWidth}px; --zavod-col-gutter: {layout.gutter}px; --zavod-scrollbar-reserve: {layout.scrollbarWidth}px;"
  class="relative flex h-dvh w-screen max-w-full overflow-hidden bg-bg-canvas text-text-primary"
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
      onSelectSession={handleSelectSession}
      onCollapse={() => togglePanel("left")}
      onUndoArchive={() => void shellFocus.runUndoAction()}
      onDismissUndoToast={() => shellFocus.dismissUndoToast()}
      bind:collapseButtonEl={leftCollapseBtn}
      bind:createButtonEl={leftCreateBtn}
      bind:peersButtonEl={leftPeersBtn}
    />
  </SidePanel>

  <!-- Center pane: unified 50px header + reading/composer column -->
  <main
    data-testid="center-pane"
    class="relative flex min-w-0 flex-1 flex-col overflow-hidden bg-bg-canvas"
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
                  Retry session
                </Button>
              {/if}
            </div>
          </div>
        {/if}

        {#key app.session.openGeneration}
          <StatusBanners
            nodeName={activeNodeName ?? app.session.activeNodeId!}
            nodeOnline={!activeNodeOffline}
            hasUncertain={app.session.hasUncertain}
            resyncing={app.session.resyncing}
            lastResyncReason={app.session.lastResyncReason}
            sandboxRestartRequired={app.session.sandboxRestartRequired}
            restarting={app.session.restarting}
            restartError={app.session.restartError}
            onRestart={sessionWritable ? () => void app.session.restart() : undefined}
            onResync={() => app.session.resubscribe(true)}
            onOpenWorkspace={() => openInspectorTab("workspace")}
          />

          {#if hasHistory && app.session.rootStream}
            <div class="min-h-0 flex-1 overflow-hidden">
              <StreamFeed
                nodeId={app.session.activeNodeId!}
                sessionId={app.session.activeSessionId!}
                nodeEpoch={activeNodeEpoch}
                loading={app.session.loading}
                resyncing={app.session.resyncing}
                readingState={app.readingState}
                streamId={app.session.rootStream.id}
                projectedTurns={rootTurns}
                events={app.session.events}
                streams={app.session.streams}
                sessionStatus={app.session.session.status}
                reserveScrollbarGutter={layout.scrollbarWidth > 0}
                onInspectSubagent={handleInspectSubagent}
                onScrollbarWidthChange={(sb) => layout.setScrollbarWidth(sb)}
              />
            </div>
          {:else if composerAtBottom}
            <div class="min-h-0 flex-1"></div>
          {/if}
        {/key}
      {:else}
        <div class="flex flex-1 flex-col items-center justify-center gap-2 text-xs text-text-muted">
          {#if loadError}
            <span role="alert" class="text-status-danger">{loadError}</span>
            {#if canRetrySubscription}
              <Button variant="ghost" size="xs" onclick={() => app.session.resubscribe(true)}>
                Retry session
              </Button>
            {/if}
          {:else if app.ws.status === "connecting" || app.session.loading}
            <span role="status">Loading session snapshot...</span>
          {:else if app.ws.status !== "connected"}
            <span role="status">Waiting for the WebSocket to reconnect.</span>
          {/if}
        </div>
      {/if}
    {/if}

    <!-- Single persistent composer region: physical textarea never unmounts across draft, snapshot wait, or session switches -->
    <div
      bind:this={composerRegionEl}
      data-testid="composer-region"
      data-gliding={composerGliding ? "true" : "false"}
      hidden={isSessionRoute && subscriptionError === "not_found"}
      class="flex min-h-0 flex-col {composerGliding
        ? 'overflow-visible'
        : `overflow-y-auto ${layout.scrollbarWidth > 0 ? 'zavod-scroll-region' : ''}`} {composerAtBottom
        ? 'shrink-0 max-h-[65dvh]'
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

        {#if isSessionRoute && app.session.activeNodeId && app.session.session}
          <DialogsPanel
            nodeId={app.session.activeNodeId}
            sessionId={app.session.session.id}
            dialogs={app.session.openDialogs}
            composer={app.composer}
            nodeOnline={sessionWritable}
          />

          <QueuePanel
            session={app.session.session}
            queue={app.session.queue}
            sessionStore={app.session}
            writeDisabledReason={effectiveSessionWriteDisabledReason}
          />
        {/if}

        <Composer
          mode={isSessionRoute ? "session" : "draft"}
          nodeId={app.session.activeNodeId}
          session={app.session.session}
          sessionStore={app.session}
          composer={app.composer}
          firstSend={app.firstSend}
          nodes={app.shell.nodeList}
          nodesLoaded={app.shell.catalogLoaded}
          nodesLoading={app.shell.loadingNodes}
          nodesError={app.shell.error}
          capabilities={activeCapabilities}
          writeDisabledReason={effectiveSessionWriteDisabledReason}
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
