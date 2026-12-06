<script lang="ts">
  import { onDestroy, onMount, tick } from "svelte";
  import Composer from "./components/feed/Composer.svelte";
  import DialogsPanel from "./components/feed/DialogsPanel.svelte";
  import EmptyConversation from "./components/feed/EmptyConversation.svelte";
  import QueuePanel from "./components/feed/QueuePanel.svelte";
  import StatusBanners from "./components/feed/StatusBanners.svelte";
  import StreamFeed from "./components/feed/StreamFeed.svelte";
  import FileViewerModal from "./components/inspector/FileViewerModal.svelte";
  import RightInspector, {
    type InspectorTab,
  } from "./components/inspector/RightInspector.svelte";
  import ArchiveConfirmModal from "./components/sidebar/ArchiveConfirmModal.svelte";
  import ArchiveErrorBannerList from "./components/sidebar/ArchiveErrorBannerList.svelte";
  import CreateSessionModal from "./components/sidebar/CreateSessionModal.svelte";
  import PeersModal from "./components/sidebar/PeersModal.svelte";
  import Sidebar from "./components/sidebar/Sidebar.svelte";
  import UndoToast from "./components/sidebar/UndoToast.svelte";
  import AppHeader from "./components/ui/AppHeader.svelte";
  import Button from "./components/ui/Button.svelte";
  import SidePanel from "./components/ui/SidePanel.svelte";
  import {
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
    ShellFocusManager,
  } from "./lib/focus.js";
  import { computeSidebarSignals } from "./lib/sessionList.js";
  import { SessionNavigationController } from "./lib/sessionNavigation.js";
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

  let createModalOpen = $state(false);
  let peersModalOpen = $state(false);
  let inspectorTab = $state<InspectorTab>("workspace");

  const navigation = new SessionNavigationController(
    app.session,
    app.readingState,
  );
  const focusManager = new ShellFocusManager();
  let composerTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let pendingCreatedSession = $state<{ nodeId: string; sessionId: string } | null>(null);
  let createModalClosing = $state(false);
  let leftOpenBtn = $state<HTMLButtonElement | null>(null);
  let leftCollapseBtn = $state<HTMLButtonElement | null>(null);
  let leftCreateBtn = $state<HTMLButtonElement | null>(null);
  let leftPeersBtn = $state<HTMLButtonElement | null>(null);
  let rightOpenBtn = $state<HTMLButtonElement | null>(null);
  let rightCloseBtn = $state<HTMLButtonElement | null>(null);

  const toggleRef = (side: "left" | "right", openNow: boolean) =>
    side === "left"
      ? (openNow ? leftCollapseBtn : leftOpenBtn)
      : (openNow ? rightCloseBtn : rightOpenBtn);

  async function focusToggle(
    side: "left" | "right",
    openNow: boolean,
    onlyIfLost = false,
  ) {
    await tick();
    if (onlyIfLost && isUsableFocusTarget(document.activeElement)) return;
    restoreFocusWithoutTooltip(toggleRef(side, openNow));
  }

  let wasPinned: boolean | null = null;
  $effect.pre(() => {
    const isPinnedNow = layout.isPinned;
    const becamePinned = wasPinned === false && isPinnedNow;
    wasPinned = isPinnedNow;
    if (!becamePinned) return;
    const active = document.activeElement;
    if (active === leftOpenBtn && layout.leftOpen) {
      void focusToggle("left", true, true);
    } else if (active === rightOpenBtn && layout.rightOpen) {
      void focusToggle("right", true, true);
    }
  });

  function handleOverlayAfterClose(side: "left" | "right"): void {
    void tick().then(() => {
      focusManager.restoreOverlay(
        () => toggleRef(side, false),
        createModalOpen ||
          peersModalOpen ||
          app.inspector.viewer.open ||
          app.archive.pendingConfirm !== null,
      );
    });
  }

  function handleModalAfterClose(): void {
    void tick().then(() => {
      createModalClosing = false;
      focusManager.restoreModal();
    });
  }

  function findFileViewerTrigger(fileKey: string | null): HTMLElement | null {
    if (!fileKey || typeof document === "undefined") return null;
    const details = document.getElementById("zavod-details");
    if (!details) return null;
    for (const el of details.querySelectorAll<HTMLElement>("[data-file-viewer-key]")) {
      if (el.dataset.fileViewerKey === fileKey && isUsableFocusTarget(el)) {
        return el;
      }
    }
    return null;
  }

  function handleFileViewerAfterClose(): void {
    const { triggerEl, fileKey } = app.inspector.consumeViewerFocusTarget();
    if (!triggerEl && !fileKey) return;
    void tick().then(() => {
      if (isUsableFocusTarget(document.activeElement)) return;
      const target =
        (isUsableFocusTarget(triggerEl) ? triggerEl : null) ??
        (layout.rightOpen ? findFileViewerTrigger(fileKey) : null) ??
        (layout.rightOpen ? rightCloseBtn : rightOpenBtn);
      restoreFocusWithoutTooltip(target);
    });
  }

  function sidebarModalFallback(kind: "create" | "peers"): HTMLElement | null {
    if (layout.isPinned && layout.leftOpen) {
      return (kind === "create" ? leftCreateBtn : leftPeersBtn) ?? leftCollapseBtn;
    }
    return leftOpenBtn;
  }

  function openModal(
    kind: "create" | "peers",
    source: "sidebar" | "canvas",
    triggerEl?: HTMLElement | null,
  ): void {
    pendingCreatedSession = null;
    if (source === "sidebar") {
      const target = layout.isOverlay
        ? (focusManager.getOverlayTarget() ?? leftOpenBtn)
        : (triggerEl ?? null);
      focusManager.rememberModal(target, () => sidebarModalFallback(kind));
    } else {
      focusManager.rememberModal(triggerEl ?? null);
    }
    if (kind === "create") {
      createModalClosing = false;
      createModalOpen = true;
    } else {
      peersModalOpen = true;
    }
    if (source === "sidebar") layout.closeOverlay();
  }

  function togglePanel(side: "left" | "right"): void {
    const openingOverlay =
      layout.isOverlay &&
      (side === "left" ? !layout.leftOpen : !layout.rightOpen);
    if (openingOverlay) {
      focusManager.rememberOverlay(toggleRef(side, false));
    }
    if (side === "left") layout.toggleLeft();
    else layout.toggleRight();
    if (layout.isPinned) {
      void focusToggle(side, side === "left" ? layout.leftOpen : layout.rightOpen);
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

  function handleSelectSession(nodeId: string, sessionId: string): void {
    navigation.selectSession(nodeId, sessionId);
    if (layout.isOverlay && layout.overlayPanel === "left") {
      layout.closeLeft();
    }
  }

  function handleSessionCreated(nodeId: string, sessionId: string): void {
    createModalClosing = true;
    focusManager.clearModal();
    pendingCreatedSession = { nodeId, sessionId };
    handleSelectSession(nodeId, sessionId);
  }

  $effect(() => {
    const pending = pendingCreatedSession;
    if (!pending) return;
    const target = composerTextareaEl;
    const wrongRoute =
      app.session.activeNodeId !== pending.nodeId ||
      app.session.activeSessionId !== pending.sessionId;
    if (wrongRoute || app.session.subscriptionError || peersModalOpen || layout.overlayPanel !== null) {
      pendingCreatedSession = null;
      return;
    }
    if (createModalOpen || createModalClosing || app.session.session?.id !== pending.sessionId || !target?.isConnected) {
      return;
    }
    pendingCreatedSession = null;
    if (!isUsableFocusTarget(document.activeElement)) {
      restoreFocusWithoutTooltip(target);
    }
  });

  function openInspectorTab(tab: InspectorTab): void {
    inspectorTab = tab;
    if (layout.isOverlay) {
      focusManager.rememberOverlay(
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
    suppressDismiss={createModalOpen ||
      peersModalOpen ||
      app.inspector.viewer.open ||
      app.archive.pendingConfirm !== null}
    onAfterClose={() => handleOverlayAfterClose("left")}
    onUnpinnedByResize={() => void focusToggle("left", false, true)}
    onRestoredPinned={() => void focusToggle("left", layout.leftOpen, true)}
  >
    <Sidebar
      ws={app.ws}
      shell={app.shell}
      session={app.session}
      archive={app.archive}
      isPhone={layout.isPhone}
      onOpenCreate={(triggerEl) => openModal("create", "sidebar", triggerEl)}
      onOpenPeers={(triggerEl) => openModal("peers", "sidebar", triggerEl)}
      onSelectSession={handleSelectSession}
      onCollapse={() => togglePanel("left")}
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
      summary={activeSessionSummary}
      signals={sidebarSignals}
      wsConnected={app.ws.status === "connected"}
      summarySynced={activeNodeSummarySynced}
      openGeneration={app.session.openGeneration}
      node={activeNode}
      writeEnabled={sessionWritable}
      capabilities={activeCapabilities}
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
            slotTestId="closed-sidebar-archive-errors"
            class="max-h-[30dvh] overflow-y-auto overscroll-contain"
          />
        </div>
      </div>
    {/if}

    {#if app.session.activeNodeId && app.session.activeSessionId}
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
            nodeName={activeNodeName ?? app.session.activeNodeId}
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
                nodeId={app.session.activeNodeId}
                sessionId={app.session.activeSessionId}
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
          {/if}

          <div
            data-testid="composer-region"
            class="flex min-h-0 flex-col overflow-y-auto {layout.scrollbarWidth > 0
              ? 'zavod-scroll-region'
              : ''} {hasHistory ? 'shrink-0 max-h-[65dvh]' : 'flex-1'}"
          >
            <div class="w-full {hasHistory ? '' : 'my-auto'}">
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
                {writeDisabledReason}
              />

              <Composer
                nodeId={app.session.activeNodeId}
                session={app.session.session}
                sessionStore={app.session}
                composer={app.composer}
                capabilities={activeCapabilities}
                {writeDisabledReason}
                centered={!hasHistory}
                isPhone={layout.isPhone}
                bind:textareaEl={composerTextareaEl}
              />
            </div>
          </div>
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
    {:else}
      <EmptyConversation
        isPhone={layout.isPhone}
        reserveScrollbar={layout.scrollbarWidth > 0}
        onOpenCreate={(triggerEl) => openModal("create", "canvas", triggerEl)}
        onOpenPeers={(triggerEl) => openModal("peers", "canvas", triggerEl)}
      />
    {/if}

    {#if app.archive.undoToast && !layout.leftOpen}
      <div class="pointer-events-none fixed bottom-3 left-3 z-[var(--zavod-z-menu)] w-[min(232px,calc(100vw-24px))]">
        <div class="pointer-events-auto">
          <UndoToast
            toast={app.archive.undoToast}
            onUndo={() => void app.archive.executeUndo()}
            onDismiss={() => app.archive.dismissUndoToast()}
            onHoverChange={(hovered) => app.archive.setUndoHover(hovered)}
            onFocusChange={(focused) => app.archive.setUndoFocus(focused)}
          />
        </div>
      </div>
    {/if}
  </main>

  <SidePanel
    side="right"
    {layout}
    suppressDismiss={createModalOpen ||
      peersModalOpen ||
      app.inspector.viewer.open ||
      app.archive.pendingConfirm !== null}
    onAfterClose={() => handleOverlayAfterClose("right")}
    onUnpinnedByResize={() => void focusToggle("right", false, true)}
    onRestoredPinned={() => void focusToggle("right", layout.rightOpen, true)}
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

<CreateSessionModal
  bind:open={createModalOpen}
  shell={app.shell}
  composer={app.composer}
  onClose={() => (createModalOpen = false)}
  onAfterClose={handleModalAfterClose}
  onCreated={handleSessionCreated}
/>

<PeersModal
  bind:open={peersModalOpen}
  api={app.api}
  onClose={() => (peersModalOpen = false)}
  onAfterClose={handleModalAfterClose}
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
  onConfirm={() => void app.archive.confirmPendingAction()}
  onCancel={() => app.archive.cancelPendingConfirm()}
/>

<FileViewerModal
  open={app.inspector.viewer.open}
  loading={app.inspector.viewer.loading}
  error={app.inspector.viewer.error}
  file={app.inspector.viewer.file}
  requestedPath={app.inspector.viewer.requestedPath}
  onClose={() => app.inspector.closeFile()}
  onAfterClose={handleFileViewerAfterClose}
/>
