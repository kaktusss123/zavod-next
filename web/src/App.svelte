<script lang="ts">
  import { Layers, PanelLeftOpen, Plus } from "lucide-svelte";
  import { onDestroy, onMount } from "svelte";
  import Composer from "./components/feed/Composer.svelte";
  import DialogsPanel from "./components/feed/DialogsPanel.svelte";
  import QueuePanel from "./components/feed/QueuePanel.svelte";
  import SessionHeader from "./components/feed/SessionHeader.svelte";
  import StatusBanners from "./components/feed/StatusBanners.svelte";
  import StreamFeed from "./components/feed/StreamFeed.svelte";
  import RightInspector, {
    type InspectorTab,
  } from "./components/inspector/RightInspector.svelte";
  import CreateSessionModal from "./components/sidebar/CreateSessionModal.svelte";
  import PeersModal from "./components/sidebar/PeersModal.svelte";
  import Sidebar from "./components/sidebar/Sidebar.svelte";
  import Button from "./components/ui/Button.svelte";
  import { formatSessionHash, parseSessionHash } from "./lib/sessionRoute.js";
  import { createAppStores } from "./stores/app.svelte.js";

  const app = createAppStores();

  let createModalOpen = $state(false);
  let peersModalOpen = $state(false);
  let sidebarOpen = $state(true);
  let inspectorOpen = $state(true);
  let inspectorExpanded = $state(false);
  let inspectorTab = $state<InspectorTab>("workspace");
  let routeReady = $state(false);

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

  onMount(() => {
    app.start();
    const initialRoute = parseSessionHash(window.location.hash);
    if (initialRoute) {
      app.session.open(initialRoute.nodeId, initialRoute.sessionId);
    }
    routeReady = true;
    window.addEventListener("hashchange", syncFromHash);
    return () => {
      window.removeEventListener("hashchange", syncFromHash);
    };
  });

  onDestroy(() => {
    app.destroy();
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
    activeNodeOnline && !subscriptionError && !app.session.resyncing && app.ws.status === "connected",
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
    loadError && subscriptionError !== "not_found" && subscriptionError !== "node_offline" &&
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

  function handleSelectSession(nodeId: string, sessionId: string): void {
    app.session.open(nodeId, sessionId);
  }

  function handleInspectSubagent(streamId: string): void {
    app.session.selectSubagent(streamId);
    inspectorTab = "subagent";
    inspectorOpen = true;
  }

  function handleOpenWorkspace(): void {
    inspectorTab = "workspace";
    inspectorOpen = true;
  }
</script>

<div class="flex h-screen w-screen overflow-hidden bg-bg-canvas text-text-primary">
  <!-- Left pane: Nodes & Sessions -->
  {#if sidebarOpen}
    <Sidebar
      ws={app.ws}
      shell={app.shell}
      session={app.session}
      onOpenCreate={() => (createModalOpen = true)}
      onOpenPeers={() => (peersModalOpen = true)}
      onSelectSession={handleSelectSession}
      onCollapse={() => (sidebarOpen = false)}
    />
  {/if}

  <!-- Center pane: Inline X-Ray Feed + Dialogs + Queue + Composer -->
  <main class="relative flex min-w-0 flex-1 flex-col overflow-hidden">
    {#if !sidebarOpen && !app.session.session}
      <div class="absolute top-3 left-3 z-10">
        <Button
          variant="secondary"
          size="xs"
          onclick={() => (sidebarOpen = true)}
          title="Open sidebar"
          aria-label="Open sidebar"
        >
          <PanelLeftOpen class="h-3.5 w-3.5" />
          Sessions
        </Button>
      </div>
    {/if}

    {#if app.session.activeNodeId && app.session.activeSessionId}
      {#if app.session.session}
        {#if loadError && subscriptionError !== "node_offline"}
          <div class="mx-4 mt-2 flex items-center justify-between gap-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
            <span role="alert">{loadError}</span>
            {#if canRetrySubscription}
              <Button variant="ghost" size="xs" onclick={() => app.session.resubscribe(true)}>Retry session</Button>
            {/if}
          </div>
        {/if}
        {#key app.session.openGeneration}
          <SessionHeader
            session={app.session.session}
            sessionStore={app.session}
            node={activeNode}
            writeEnabled={sessionWritable}
            capabilities={activeCapabilities}
            {sidebarOpen}
            onToggleSidebar={() => (sidebarOpen = !sidebarOpen)}
            {inspectorOpen}
            onToggleInspector={() => (inspectorOpen = !inspectorOpen)}
          />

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

          <div class="min-h-0 flex-1 overflow-hidden">
            {#if app.session.rootStream}
              <StreamFeed
                streamId={app.session.rootStream.id}
                events={app.session.events}
                streams={app.session.streams}
                sessionStatus={app.session.session.status}
                onInspectSubagent={handleInspectSubagent}
              />
            {:else}
              <div class="flex h-full items-center justify-center text-xs text-text-muted">
                Session is ready. Send a message below to begin.
              </div>
            {/if}
          </div>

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
          />
        {/key}
      {:else}
        <div class="flex flex-1 flex-col items-center justify-center gap-2 text-xs text-text-muted">
          {#if loadError}
            <span role="alert" class="text-status-danger">{loadError}</span>
            {#if canRetrySubscription}
              <Button variant="ghost" size="xs" onclick={() => app.session.resubscribe(true)}>Retry session</Button>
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
      <!-- Empty state -->
      <div class="flex flex-1 flex-col items-center justify-center gap-4 px-6 text-center">
        <div class="flex h-11 w-11 items-center justify-center rounded-xl border border-border-default bg-bg-surface text-accent">
          <Layers class="h-5 w-5" />
        </div>
        <div class="max-w-sm space-y-1">
          <h2 class="text-sm font-semibold text-text-primary">
            Select a task session
          </h2>
          <p class="text-xs leading-relaxed text-text-muted">
            Pick an existing session from any connected node on the left, or start a new task session.
          </p>
        </div>
        <Button variant="primary" size="md" onclick={() => (createModalOpen = true)}>
          <Plus class="h-3.5 w-3.5" />
          New task session
        </Button>
      </div>
    {/if}
  </main>

  <!-- Right pane: Collapsible / Expandable Inspector -->
  {#if inspectorOpen && app.session.activeNodeId && app.session.session}
    {#key app.session.openGeneration}
      <RightInspector
        session={app.session}
        nodeOnline={sessionWritable}
        activeTab={inspectorTab}
        expanded={inspectorExpanded}
        onTabChange={(tab) => (inspectorTab = tab)}
        onToggleExpand={() => (inspectorExpanded = !inspectorExpanded)}
        onClose={() => (inspectorOpen = false)}
      />
    {/key}
  {/if}
</div>

<CreateSessionModal
  bind:open={createModalOpen}
  shell={app.shell}
  composer={app.composer}
  onClose={() => (createModalOpen = false)}
  onCreated={(nodeId, sessionId) => handleSelectSession(nodeId, sessionId)}
/>

<PeersModal
  bind:open={peersModalOpen}
  api={app.api}
  onClose={() => (peersModalOpen = false)}
  onPeersChanged={() => void app.shell.loadNodes()}
/>
