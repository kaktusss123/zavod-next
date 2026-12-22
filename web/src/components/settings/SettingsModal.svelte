<script lang="ts">
  import { Dialog } from "bits-ui";
  import { tick, untrack } from "svelte";
  import { resolveLocalNodeId } from "../../lib/nodeIcons.js";
  import {
    expandSettingsSearchMatches,
    type SettingsPageId,
    type SettingsSearchHit,
  } from "../../lib/settingsCatalog.js";
  import { isUpdateAvailable } from "../../lib/updates.js";
  import AgentsSection from "./AgentsSection.svelte";
  import AppearanceSection from "./AppearanceSection.svelte";
  import DevicesSection from "./DevicesSection.svelte";
  import GeneralSection from "./GeneralSection.svelte";
  import NodeIntegrationsSection from "./NodeIntegrationsSection.svelte";
  import NodeScopeBar from "./NodeScopeBar.svelte";
  import NodesSection from "./NodesSection.svelte";
  import NotificationsSection from "./NotificationsSection.svelte";
  import { RemoteNodeSettingsController } from "./remoteNodeSettings.svelte.js";
  import {
    countElevatedHarnesses,
    formatSettingsBreadcrumb,
    getActiveRouteNodeId,
    orderSettingsNodes,
    resolveDefaultScopeNodeId,
    resolveSettingsEntry,
    switchScopeNode,
    switchSettingsPage,
  } from "./routes.js";
  import SettingsAlerts from "./SettingsAlerts.svelte";
  import SettingsHeader from "./SettingsHeader.svelte";
  import SettingsNavRail from "./SettingsNavRail.svelte";
  import { SettingsUndoController } from "./settingsUndo.svelte.js";
  import SettingsUndoToast from "./SettingsUndoToast.svelte";
  import { nodeIsLocal, type SettingsModalProps, type SettingsRoute } from "./types.js";
  import WorkspaceSection from "./WorkspaceSection.svelte";

  let {
    open = $bindable(false),
    api,
    preferences,
    isPhone = false,
    initialSectionId = null,
    initialFieldId = null,
    jiraLoginNodeId = null,
    session = null,
    agySharedApi,
    onRestartAgy,
    activeNode,
    localNodeId = null,
    nodes = [],
    canReturnToSearch = false,
    onReturnToSearch,
    onOpenUpdates,
    updates,
    onRefreshNodes,
    onLoadHarnessLaunchConfig,
    onSaveHarnessLaunchConfig,
    atlassian,
    onAtlassianChanged,
    onLoadForgeStatus,
    onSaveForgeConfig,
    onLoginForgeHost,
    onLogoutForgeHost,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onClose,
    onAfterClose,
  }: SettingsModalProps = $props();

  let route = $state<SettingsRoute>({ page: "agents", nodeId: null });
  let scopeNodeId = $state<string | null>(null);
  let mobView = $state<"list" | "page">("page");
  let searchQuery = $state("");
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let scrollEl = $state<HTMLDivElement | null>(null);
  let highlightedField = $state<string | null>(null);
  let wasOpen = false;

  const effectiveLocalNodeId = $derived(resolveLocalNodeId(nodes, localNodeId));
  const orderedNodes = $derived(
    orderSettingsNodes(nodes, effectiveLocalNodeId, (n) =>
      preferences.getNodeDisplayName(n),
    ),
  );
  const activeSessionNodeId = $derived(activeNode?.nodeId ?? null);

  const remoteSettings = new RemoteNodeSettingsController({
    isOpen: () => open,
    getNodes: () => orderedNodes,
    getLocalNodeId: () => effectiveLocalNodeId,
    getPreferences: () => preferences,
    getOnLoadNodeSettings: () => onLoadNodeSettings,
    getOnSaveNodeSettings: () => onSaveNodeSettings,
    getOnRefreshNodes: () => onRefreshNodes,
  });

  const undo = new SettingsUndoController({
    isOpen: () => open,
    getPreferences: () => preferences,
    isOnAgentsForNode: (id) => route.page === "agents" && route.nodeId === id,
    getOnSaveHarnessLaunchConfig: () => onSaveHarnessLaunchConfig,
    getOnRefreshNodes: () => onRefreshNodes,
  });

  const activeRouteNodeId = $derived(getActiveRouteNodeId(route, orderedNodes));

  const currentNode = $derived.by(() => {
    const id = activeRouteNodeId;
    if (!id) return null;
    return orderedNodes.find((n) => n.nodeId === id) ?? null;
  });
  const currentNodeIsLocal = $derived(nodeIsLocal(currentNode, effectiveLocalNodeId));
  const currentNodeName = $derived(
    currentNode ? preferences.getNodeDisplayName(currentNode) : "",
  );
  const currentRemoteEntry = $derived(remoteSettings.entry(currentNode?.nodeId));

  const showPinnedScopeBar = $derived(
    route.page === "agents" ||
      route.page === "workspace" ||
      route.page === "integrations" ||
      route.page === "devices",
  );
  const pinnedSelectedNodeId = $derived(
    route.page === "agents" ||
      route.page === "workspace" ||
      route.page === "integrations" ||
      route.page === "devices"
      ? route.nodeId
      : null,
  );
  const canPropagate = $derived(Boolean(onLoadNodeSettings && onSaveNodeSettings));

  const updatesAvailableCount = $derived(
    updates
      ? orderedNodes.filter(
          (n) =>
            n.state === "online" &&
            n.supportsUpdates === true &&
            isUpdateAvailable(updates.statusByNode[n.nodeId]),
        ).length
      : 0,
  );

  const elevatedHarnessCount = $derived(
    countElevatedHarnesses(
      orderedNodes,
      effectiveLocalNodeId,
      preferences.harnessDefaultModes,
      remoteSettings.cache,
    ),
  );

  const searchHits = $derived(
    expandSettingsSearchMatches(searchQuery, orderedNodes, (n) =>
      preferences.getNodeDisplayName(n),
    ),
  );

  const reducedMotion = $derived(
    typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches,
  );

  const breadcrumbCurrent = $derived(
    formatSettingsBreadcrumb(route, orderedNodes.length, currentNodeName),
  );

  function scrollToField(fieldId: string | null): void {
    if (!fieldId) return;
    void tick().then(() => {
      const target = scrollEl?.querySelector<HTMLElement>(
        `[data-setting-field="${fieldId}"]`,
      );
      target?.scrollIntoView?.({ block: "nearest" });
    });
  }

  function applyRoute(next: SettingsRoute, highlight: string | null = null): void {
    route = next;
    if (
      (next.page === "agents" ||
        next.page === "workspace" ||
        next.page === "integrations" ||
        next.page === "devices") &&
      next.nodeId
    ) {
      scopeNodeId = next.nodeId;
    } else if (next.page === "nodes" && next.detailNodeId) {
      scopeNodeId = next.detailNodeId;
    }
    highlightedField = highlight;
    undo.clearRouteTransient();
    mobView = "page";
    if (scrollEl) scrollEl.scrollTop = 0;
    scrollToField(highlight);
  }

  function handleSelectPage(page: SettingsPageId): void {
    const effectiveScope =
      scopeNodeId ??
      resolveDefaultScopeNodeId(orderedNodes, activeSessionNodeId, effectiveLocalNodeId);
    applyRoute(switchSettingsPage(page, effectiveScope, orderedNodes));
  }

  function handleSelectScopeNode(nextNodeId: string): void {
    scopeNodeId = nextNodeId;
    applyRoute(switchScopeNode(route, nextNodeId));
  }

  function handleSelectSearchHit(hit: SettingsSearchHit): void {
    searchQuery = "";
    const resolved = resolveSettingsEntry({
      sectionId: hit.field.sectionId,
      fieldId: hit.field.id,
      explicitNodeId: hit.nodeId,
      nodes: orderedNodes,
      activeNodeId: scopeNodeId ?? activeSessionNodeId,
      localNodeId: effectiveLocalNodeId,
      hasOpenUpdatesHandler: Boolean(onOpenUpdates),
    });
    if (resolved.kind === "open_updates") {
      handleOpenUpdatesCenter();
      return;
    }
    if (resolved.scopeNodeId) scopeNodeId = resolved.scopeNodeId;
    applyRoute(resolved.route, resolved.highlightField);
  }

  function handleOpenUpdatesCenter(): void {
    if (!onOpenUpdates) return;
    onClose();
    onOpenUpdates();
  }

  function handleDialogKeydown(event: KeyboardEvent): void {
    if (event.key !== "/" || event.metaKey || event.ctrlKey || event.altKey) return;
    const target = event.target as HTMLElement | null;
    const tag = target?.tagName ?? "";
    if (tag === "INPUT" || tag === "TEXTAREA" || target?.isContentEditable) return;
    event.preventDefault();
    if (isPhone) mobView = "list";
    void tick().then(() => searchInputEl?.focus());
  }

  $effect(() => {
    if (open && !wasOpen) {
      wasOpen = true;
      untrack(() => {
        undo.resetOnOpen();
        searchQuery = "";
        const resolved = resolveSettingsEntry({
          sectionId: initialSectionId,
          fieldId: initialFieldId,
          jiraLoginNodeId,
          nodes: orderedNodes,
          activeNodeId: activeSessionNodeId,
          localNodeId: effectiveLocalNodeId,
          hasOpenUpdatesHandler: Boolean(onOpenUpdates),
        });
        if (resolved.kind === "open_updates") {
          handleOpenUpdatesCenter();
          return;
        }
        route = resolved.route;
        scopeNodeId = resolved.scopeNodeId;
        highlightedField = resolved.highlightField;
        mobView = "page";
        scrollToField(resolved.highlightField);
      });
    } else if (!open && wasOpen) {
      wasOpen = false;
      untrack(() => {
        undo.resetOnClose();
        remoteSettings.resetOnClose();
        onAfterClose?.();
      });
    }
  });

  $effect(() => {
    if (!open || orderedNodes.length === 0) return;
    const currentRoute = route;
    const needsRouteNode =
      (currentRoute.page === "agents" ||
        currentRoute.page === "workspace" ||
        currentRoute.page === "integrations" ||
        currentRoute.page === "devices") &&
      currentRoute.nodeId === null;
    const needsScope = scopeNodeId === null;
    if (!needsRouteNode && !needsScope) return;
    const defaultId = resolveDefaultScopeNodeId(
      orderedNodes,
      activeSessionNodeId,
      effectiveLocalNodeId,
    );
    if (!defaultId) return;
    untrack(() => {
      if (scopeNodeId === null) scopeNodeId = defaultId;
      if (
        (route.page === "agents" ||
          route.page === "workspace" ||
          route.page === "integrations" ||
          route.page === "devices") &&
        route.nodeId === null
      ) {
        route = { page: route.page, nodeId: defaultId };
        scrollToField(highlightedField);
      }
    });
  });

  $effect(() => () => {
    undo.destroy();
  });

  $effect(() => {
    if (!open || !currentNode || currentNodeIsLocal) return;
    if (
      route.page !== "agents" &&
      route.page !== "workspace" &&
      route.page !== "nodes"
    ) {
      return;
    }
    const id = currentNode.nodeId;
    const online = currentNode.state === "online";
    const supported = currentNode.supportsNodeSettings === true;
    untrack(() => {
      if (online && supported) {
        void remoteSettings.load(id);
      }
    });
  });
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      class="fixed inset-0 bg-bg-scrim backdrop-blur-[2px]"
      style="z-index: var(--zavod-z-modal, 50);"
    />
    <Dialog.Content
      data-testid="settings-modal"
      onkeydown={handleDialogKeydown}
      class="fixed flex overflow-hidden bg-bg-canvas text-text-primary shadow-modal focus:outline-none {isPhone
        ? 'inset-0 h-[100dvh] w-[100vw] rounded-none border-0'
        : 'top-1/2 left-1/2 h-[min(90dvh,52rem)] w-[min(96vw,68rem)] -translate-x-1/2 -translate-y-1/2 rounded-xl border border-border-default'}"
      style="z-index: var(--zavod-z-modal, 50);"
    >
      {#if !isPhone || mobView === "list"}
        <SettingsNavRail
          {route}
          nodeCount={orderedNodes.length}
          {isPhone}
          {searchQuery}
          {searchHits}
          {elevatedHarnessCount}
          {updatesAvailableCount}
          bind:searchInputEl
          onSearchChange={(q) => (searchQuery = q)}
          onSearchSubmit={() => {
            if (searchHits[0]) handleSelectSearchHit(searchHits[0]);
          }}
          onSelectSearchHit={handleSelectSearchHit}
          onSelectPage={handleSelectPage}
          {onClose}
        />
      {/if}

      {#if !isPhone || mobView === "page"}
        <div class="relative flex min-w-0 flex-1 flex-col bg-bg-canvas">
          <SettingsHeader
            breadcrumb={breadcrumbCurrent}
            {isPhone}
            {canReturnToSearch}
            onBackToList={() => (mobView = "list")}
            {onReturnToSearch}
          />

          {#if showPinnedScopeBar}
            <NodeScopeBar
              nodes={orderedNodes}
              selectedNodeId={pinnedSelectedNodeId}
              {activeSessionNodeId}
              localNodeId={effectiveLocalNodeId}
              {preferences}
              {isPhone}
              forceShowWhenMissing={!currentNode}
              onSelectNode={handleSelectScopeNode}
            />
          {/if}

          <SettingsAlerts
            storageError={preferences.storageError}
            serverSyncConflict={preferences.serverSyncConflict}
            serverSyncError={preferences.serverSyncError}
            undoConflictNotice={undo.undoConflictNotice}
            onReloadNodeSettings={() => {
              void preferences.reloadNodeSettings().then(() => onRefreshNodes?.());
            }}
            onDismissUndoConflict={() => (undo.undoConflictNotice = null)}
          />

          <SettingsUndoToast
            toast={undo.toast}
            progress={undo.progress}
            paused={undo.paused}
            {reducedMotion}
            busy={undo.undoBusy}
            onUndo={() => void undo.undo()}
            onDismiss={() => undo.dismiss()}
            onHoverStart={() => undo.timer.setHover(true)}
            onHoverEnd={() => undo.timer.setHover(false)}
            onFocusStart={() => undo.timer.setFocus(true)}
            onFocusEnd={() => undo.timer.setFocus(false)}
          />

          <div
            bind:this={scrollEl}
            class="flex-1 overflow-y-auto px-4 py-5 sm:px-7 sm:py-6"
          >
            <div class="mx-auto max-w-[44rem]">
              {#if route.page === "delivery"}
                <GeneralSection
                  {preferences}
                  {isPhone}
                  {highlightedField}
                  pendingReset={undo.pendingReset}
                  onRequestReset={(p) => undo.requestReset(p)}
                  onConfirmReset={() => undo.confirmReset()}
                  onCancelReset={() => undo.cancelReset()}
                  onNotifySingleChange={(t, d, s) => undo.notifySingleChange(t, d, s)}
                />
              {:else if route.page === "notifications"}
                <NotificationsSection
                  {preferences}
                  {isPhone}
                  {highlightedField}
                  pendingReset={undo.pendingReset}
                  onRequestReset={(p) => undo.requestReset(p)}
                  onConfirmReset={() => undo.confirmReset()}
                  onCancelReset={() => undo.cancelReset()}
                  onNotifySingleChange={(t, d, s) => undo.notifySingleChange(t, d, s)}
                />
              {:else if route.page === "display"}
                <AppearanceSection
                  {preferences}
                  {isPhone}
                  {highlightedField}
                  pendingReset={undo.pendingReset}
                  onRequestReset={(p) => undo.requestReset(p)}
                  onConfirmReset={() => undo.confirmReset()}
                  onCancelReset={() => undo.cancelReset()}
                  onNotifySingleChange={(t, d, s) => undo.notifySingleChange(t, d, s)}
                />
              {:else if route.page === "agents"}
                <AgentsSection
                  node={currentNode}
                  nodes={orderedNodes}
                  isLocal={currentNodeIsLocal}
                  localNodeId={effectiveLocalNodeId}
                  nodeDisplayName={currentNodeName}
                  {preferences}
                  {session}
                  sessionIsOnThisNode={Boolean(
                    session && currentNode && activeNode?.nodeId === currentNode.nodeId,
                  )}
                  {isPhone}
                  {highlightedField}
                  {agySharedApi}
                  {onRestartAgy}
                  remoteSettings={currentRemoteEntry.state}
                  remoteLoading={currentRemoteEntry.loading}
                  remoteError={currentRemoteEntry.error}
                  onRetryRemoteLoad={() => {
                    if (!currentNode) return;
                    void remoteSettings
                      .load(currentNode.nodeId, true)
                      .then(() => onRefreshNodes?.());
                  }}
                  onRemoteSettingsUpdated={(id, updated) =>
                    remoteSettings.setUpdated(id, updated)}
                  {onLoadNodeSettings}
                  {onSaveNodeSettings}
                  onSaveRemoteSettings={(updater) =>
                    currentNode
                      ? remoteSettings.save(currentNode.nodeId, updater)
                      : Promise.resolve(false)}
                  onSaveNewSessionDefaults={(next) =>
                    remoteSettings.saveNewSessionDefaults(currentNode, next)}
                  onSaveTriggerModel={(next) =>
                    remoteSettings.saveTriggerModel(currentNode, next)}
                  onSaveMCP={(next) => remoteSettings.saveMCP(currentNode, next)}
                  onSaveRuntime={(next) =>
                    remoteSettings.saveRuntime(currentNode, next)}
                  onPropagateSlices={canPropagate
                    ? (src, targets, slices) =>
                        remoteSettings.propagateSlices(src, targets, slices)
                    : undefined}
                  pendingReset={undo.pendingReset}
                  onRequestReset={(p) => undo.requestReset(p)}
                  onConfirmReset={() => undo.confirmReset()}
                  onCancelReset={() => undo.cancelReset()}
                  onNotifySingleChange={(t, d, s) => undo.notifySingleChange(t, d, s)}
                  {onLoadHarnessLaunchConfig}
                  {onSaveHarnessLaunchConfig}
                  {onRefreshNodes}
                  externalLaunchSync={undo.launchSync}
                  onLaunchSaved={(info) =>
                    undo.notifyLaunchSaved({
                      ...info,
                      nodeDisplayName: currentNodeName,
                    })}
                />
              {:else if route.page === "workspace"}
                <WorkspaceSection
                  node={currentNode}
                  nodes={orderedNodes}
                  isLocal={currentNodeIsLocal}
                  localNodeId={effectiveLocalNodeId}
                  nodeDisplayName={currentNodeName}
                  {preferences}
                  {isPhone}
                  {highlightedField}
                  remoteSettings={currentRemoteEntry.state}
                  remoteLoading={currentRemoteEntry.loading}
                  remoteError={currentRemoteEntry.error}
                  onRetryRemoteLoad={() => {
                    if (!currentNode) return;
                    void remoteSettings
                      .load(currentNode.nodeId, true)
                      .then(() => onRefreshNodes?.());
                  }}
                  onSaveWorkspace={(next) =>
                    remoteSettings.saveWorkspace(currentNode, next)}
                  onPropagateSlices={canPropagate
                    ? (src, targets, slices) =>
                        remoteSettings.propagateSlices(src, targets, slices)
                    : undefined}
                />
              {:else if route.page === "integrations"}
                <NodeIntegrationsSection
                  node={currentNode}
                  isLocal={currentNodeIsLocal}
                  nodeDisplayName={currentNodeName}
                  {highlightedField}
                  {jiraLoginNodeId}
                  {atlassian}
                  {onAtlassianChanged}
                  {onLoadForgeStatus}
                  {onSaveForgeConfig}
                  {onLoginForgeHost}
                  {onLogoutForgeHost}
                />
              {:else if route.page === "devices"}
                <DevicesSection
                  node={currentNode}
                  nodeDisplayName={currentNodeName}
                  {highlightedField}
                />
              {:else if route.page === "nodes"}
                <NodesSection
                  nodes={orderedNodes}
                  detailNodeId={route.detailNodeId}
                  localNodeId={effectiveLocalNodeId}
                  {preferences}
                  {updates}
                  {api}
                  {isPhone}
                  {highlightedField}
                  getRemoteSettings={(id) => remoteSettings.entry(id).state}
                  getCanSaveToNode={(n) => remoteSettings.canSaveNode(n)}
                  getIdentitySyncNotice={(n) => remoteSettings.identitySyncNotice(n)}
                  onOpenDetail={(nodeId) =>
                    applyRoute({ page: "nodes", detailNodeId: nodeId })}
                  onOpenNodePage={(nodeId, page) =>
                    applyRoute({ page, nodeId })}
                  onBackToList={() => applyRoute({ page: "nodes", detailNodeId: null })}
                  onReloadNodeSettings={(n) => remoteSettings.reloadNode(n)}
                  onSaveNodeIdentity={(node, next) =>
                    remoteSettings.saveNodeIdentity(node, next)}
                  onSaveRuntime={(node, next) =>
                    remoteSettings.saveRuntime(node, next)}
                  onSaveUpdates={(node, next) =>
                    remoteSettings.saveUpdates(node, next)}
                  onPropagateSlices={canPropagate
                    ? (src, targets, slices) =>
                        remoteSettings.propagateSlices(src, targets, slices)
                    : undefined}
                  onOpenUpdates={onOpenUpdates ? handleOpenUpdatesCenter : undefined}
                  onPeersChanged={() => onRefreshNodes?.()}
                />
              {/if}
            </div>
          </div>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
