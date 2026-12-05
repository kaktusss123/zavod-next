<script lang="ts">
  import { onDestroy, onMount, tick } from "svelte";
  import Composer from "./components/feed/Composer.svelte";
  import DialogsPanel from "./components/feed/DialogsPanel.svelte";
  import QueuePanel from "./components/feed/QueuePanel.svelte";
  import StatusBanners from "./components/feed/StatusBanners.svelte";
  import StreamFeed from "./components/feed/StreamFeed.svelte";
  import RightInspector, {
    type InspectorTab,
  } from "./components/inspector/RightInspector.svelte";
  import CreateSessionModal from "./components/sidebar/CreateSessionModal.svelte";
  import PeersModal from "./components/sidebar/PeersModal.svelte";
  import Sidebar from "./components/sidebar/Sidebar.svelte";
  import AppHeader from "./components/ui/AppHeader.svelte";
  import Button from "./components/ui/Button.svelte";
  import Icon from "./components/ui/Icon.svelte";
  import SidePanel from "./components/ui/SidePanel.svelte";
  import {
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
    ShellFocusManager,
  } from "./lib/focus.js";
  import { formatSessionHash, parseSessionHash } from "./lib/sessionRoute.js";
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
  let routeReady = $state(false);

  const focusManager = new ShellFocusManager();
  let leftOpenBtn = $state<HTMLButtonElement | null>(null);
  let leftCollapseBtn = $state<HTMLButtonElement | null>(null);
  let rightOpenBtn = $state<HTMLButtonElement | null>(null);
  let rightCloseBtn = $state<HTMLButtonElement | null>(null);

  const toggleRef = (side: "left" | "right", openNow: boolean) =>
    side === "left"
      ? openNow
        ? leftCollapseBtn
        : leftOpenBtn
      : openNow
        ? rightCloseBtn
        : rightOpenBtn;

  async function focusToggle(side: "left" | "right", openNow: boolean) {
    await tick();
    restoreFocusWithoutTooltip(toggleRef(side, openNow));
  }

  function handleOverlayAfterClose(side: "left" | "right"): void {
    void tick().then(() => {
      focusManager.restoreOverlay(
        () => toggleRef(side, false),
        createModalOpen || peersModalOpen,
      );
    });
  }

  function handleModalAfterClose(): void {
    void tick().then(() => {
      focusManager.restoreModal();
    });
  }

  function openModal(
    kind: "create" | "peers",
    source: "sidebar" | "canvas",
    triggerEl?: HTMLElement | null,
  ): void {
    if (source === "sidebar") {
      const target = layout.isOverlay
        ? (focusManager.getOverlayTarget() ?? leftOpenBtn)
        : (triggerEl ?? null);
      focusManager.rememberModal(target, () => leftOpenBtn);
    } else {
      focusManager.rememberModal(triggerEl ?? null);
    }
    if (kind === "create") createModalOpen = true;
    else peersModalOpen = true;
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

  function syncFromHash(): void {
    const route = parseSessionHash(window.location.hash);
    if (route) {
      if (
        route.nodeId !== app.session.activeNodeId ||
        route.sessionId !== app.session.activeSessionId
      ) {
        app.session.open(route.nodeId, route.sessionId);
      }
    } else if (app.session.activeNodeId || app.session.activeSessionId) {
      app.session.close();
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
    const initialRoute = parseSessionHash(window.location.hash);
    if (initialRoute) {
      app.session.open(initialRoute.nodeId, initialRoute.sessionId);
    }
    routeReady = true;
    window.addEventListener("hashchange", syncFromHash);
    window.addEventListener("resize", handleWindowResize);
    return () => {
      window.removeEventListener("hashchange", syncFromHash);
      window.removeEventListener("resize", handleWindowResize);
    };
  });

  onDestroy(() => {
    if (ownsStores) {
      app.destroy();
    }
  });

  $effect(() => {
    if (!routeReady) return;
    const nodeId = app.session.activeNodeId;
    const sessionId = app.session.activeSessionId;
    const isNotFound = app.session.subscriptionError === "not_found";
    if (nodeId && sessionId && !isNotFound) {
      const nextHash = formatSessionHash(nodeId, sessionId);
      if (window.location.hash !== nextHash) {
        window.history.replaceState(null, "", nextHash);
      }
    } else if (parseSessionHash(window.location.hash)) {
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${window.location.search}`,
      );
    }
  });

  let activeNode = $derived(
    app.session.activeNodeId
      ? app.shell.getNode(app.session.activeNodeId)
      : undefined,
  );

  let activeNodeName = $derived(activeNode?.name ?? app.session.activeNodeId);
  let subscriptionError = $derived(app.session.subscriptionError);
  let activeNodeOnline = $derived(
    activeNode?.state === "online" && subscriptionError !== "node_offline",
  );
  let sessionWritable = $derived(
    activeNodeOnline &&
      !subscriptionError &&
      !app.session.resyncing &&
      app.ws.status === "connected",
  );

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
  const rootTurns = $derived(
    app.session.rootStream
      ? projectStreamTurns(app.session.events, app.session.rootStream.id)
      : [],
  );
  const hasHistory = $derived(rootTurns.length > 0);

  function handleSelectSession(nodeId: string, sessionId: string): void {
    app.session.open(nodeId, sessionId);
    if (layout.isOverlay && layout.overlayPanel === "left") {
      layout.closeLeft();
    }
  }

  function handleInspectSubagent(streamId: string): void {
    app.session.selectSubagent(streamId);
    inspectorTab = "subagent";
    if (layout.isOverlay) {
      focusManager.rememberOverlay(
        isUsableFocusTarget(document.activeElement)
          ? document.activeElement
          : rightOpenBtn,
      );
    }
    layout.openRight();
  }

  function handleOpenWorkspace(): void {
    inspectorTab = "workspace";
    if (layout.isOverlay) {
      focusManager.rememberOverlay(
        isUsableFocusTarget(document.activeElement)
          ? document.activeElement
          : rightOpenBtn,
      );
    }
    layout.openRight();
  }
</script>

<div
  data-testid="app-shell"
  data-layout-mode={layout.mode}
  data-details-mode={layout.detailsAsSheet ? "sheet" : "side"}
  style="--zavod-col-width: {layout.columnWidth}px; --zavod-col-gutter: {layout.gutter}px; --zavod-scrollbar-reserve: {layout.scrollbarWidth}px;"
  class="relative flex h-dvh w-screen max-w-full overflow-hidden bg-bg-canvas text-text-primary"
>
  <SidePanel side="left" {layout} onAfterClose={() => handleOverlayAfterClose("left")}>
    <Sidebar
      ws={app.ws}
      shell={app.shell}
      session={app.session}
      isPhone={layout.isPhone}
      onOpenCreate={(triggerEl) => openModal("create", "sidebar", triggerEl)}
      onOpenPeers={(triggerEl) => openModal("peers", "sidebar", triggerEl)}
      onSelectSession={handleSelectSession}
      onCollapse={() => togglePanel("left")}
      bind:collapseButtonEl={leftCollapseBtn}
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
            nodeOnline={activeNodeOnline}
            hasUncertain={app.session.hasUncertain}
            resyncing={app.session.resyncing}
            lastResyncReason={app.session.lastResyncReason}
            sandboxRestartRequired={app.session.sandboxRestartRequired}
            restarting={app.session.restarting}
            restartError={app.session.restartError}
            onRestart={sessionWritable ? () => void app.session.restart() : undefined}
            onResync={() => app.session.resubscribe(true)}
            onOpenWorkspace={handleOpenWorkspace}
          />

          {#if hasHistory && app.session.rootStream}
            <div class="min-h-0 flex-1 overflow-hidden">
              <StreamFeed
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
            class="flex min-h-0 flex-col overflow-y-auto {hasHistory
              ? 'shrink-0 max-h-[65dvh]'
              : 'flex-1'}"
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
                nodeOnline={sessionWritable}
              />

              <Composer
                nodeId={app.session.activeNodeId}
                session={app.session.session}
                sessionStore={app.session}
                composer={app.composer}
                capabilities={activeCapabilities}
                nodeOnline={sessionWritable}
                centered={!hasHistory}
                isPhone={layout.isPhone}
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
          {:else if app.ws.status === "connecting"}
            <span role="status">Loading session snapshot...</span>
          {:else if app.ws.status !== "connected"}
            <span role="status">Waiting for the WebSocket to reconnect.</span>
          {:else if app.session.loading}
            <span role="status">Loading session snapshot...</span>
          {/if}
        </div>
      {/if}
    {:else}
      <!-- New conversation empty state: centered inside the exact same reading/input column -->
      <div class="zavod-column-track flex min-h-0 flex-1 flex-col overflow-y-auto py-6">
        <div
          data-testid="empty-conversation-column"
          class="zavod-column-shell my-auto rounded-[22px] border border-border-default bg-bg-field p-5"
        >
          <div class="space-y-1.5">
            <h2 class="text-[15px] font-medium text-text-primary">
              Start a new task session
            </h2>
            <p class="text-sm leading-relaxed text-text-secondary">
              Pick a target node, harness, model, and project directories, or select an existing session from the sidebar.
            </p>
          </div>
          <div class="mt-4 flex flex-wrap items-center gap-2">
            <Button
              variant="primary"
              size="md"
              class={layout.isPhone ? "min-h-[44px] px-4" : ""}
              onclick={(e) => openModal("create", "canvas", e.currentTarget)}
            >
              <Icon name="plus" size={15} />
              New task session
            </Button>
            <Button
              variant="secondary"
              size="md"
              class={layout.isPhone ? "min-h-[44px] px-4" : ""}
              onclick={(e) => openModal("peers", "canvas", e.currentTarget)}
            >
              <Icon name="server" size={15} />
              Nodes &amp; peers
            </Button>
          </div>
        </div>
      </div>
    {/if}
  </main>

  <SidePanel side="right" {layout} onAfterClose={() => handleOverlayAfterClose("right")}>
    {#key app.session.openGeneration}
      <RightInspector
        session={app.session}
        nodeOnline={sessionWritable}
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
  onCreated={(nodeId, sessionId) => handleSelectSession(nodeId, sessionId)}
/>

<PeersModal
  bind:open={peersModalOpen}
  api={app.api}
  onClose={() => (peersModalOpen = false)}
  onAfterClose={handleModalAfterClose}
  onPeersChanged={() => void app.shell.loadNodes()}
/>
