<script lang="ts">
  import { Dialog, Popover } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { NodeInfo, Schemas, Session } from "../../gen/client.js";
  import {
    ApiError,
    type AgySharedApi,
    type AtlassianApi,
    type ZavodApi,
  } from "../../lib/api.js";
  import { resolveNodeIcon, type NodeIconId } from "../../lib/nodeIcons.js";
  import {
    findSettingsMatches,
    type SettingCatalogField,
    type SettingsSectionId,
  } from "../../lib/settingsCatalog.js";
  import { isUpdateAvailable } from "../../lib/updates.js";
  import type {
    PreferencesStore,
    SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import { VisibleUndoTimer } from "../../stores/undoTimer.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import AppearanceSection from "./AppearanceSection.svelte";
  import GeneralSection from "./GeneralSection.svelte";
  import NetworkPeersSection from "./NetworkPeersSection.svelte";
  import NetworkUpdatesSection from "./NetworkUpdatesSection.svelte";
  import NodeDevicesSection from "./NodeDevicesSection.svelte";
  import NodeHarnessesSection from "./NodeHarnessesSection.svelte";
  import NodeIntegrationsSection from "./NodeIntegrationsSection.svelte";
  import SettingsNavRail from "./SettingsNavRail.svelte";
  import SettingsUndoToast from "./SettingsUndoToast.svelte";
  import {
    nodeIsLocal,
    type NodeRemoteSettingsCacheEntry,
    type NodeSubScreen,
    type PendingResetPreview,
    type SettingsRoute,
    type UndoToastState,
  } from "./types.js";

  type AtlassianProduct = Schemas["AtlassianProduct"];
  type NodeForgeStatusResponse = Schemas["NodeForgeStatusResponse"];
  type UpdateForgeConfigRequest = Schemas["UpdateForgeConfigRequest"];
  type ForgeAuthLoginRequest = Schemas["ForgeAuthLoginRequest"];
  type ForgeAuthLogoutRequest = Schemas["ForgeAuthLogoutRequest"];
  type NodeHarnessLaunchResponse = Schemas["NodeHarnessLaunchConfigResponse"];
  type UpdateHarnessLaunchRequest = Schemas["UpdateHarnessLaunchConfigRequest"];

  interface Props {
    open?: boolean;
    api?: ZavodApi;
    preferences: PreferencesStore;
    isPhone?: boolean;
    initialSectionId?: SettingsSectionId;
    initialFieldId?: string | null;
    jiraLoginNodeId?: string | null;
    session?: Session | null;
    agySharedApi?: AgySharedApi;
    onRestartAgy?: (nodeId: string, sessionId: string) => void | Promise<void>;
    activeNode?: NodeInfo;
    localNodeId?: string | null;
    nodes?: readonly NodeInfo[];
    canReturnToSearch?: boolean;
    onReturnToSearch?: () => void;
    onOpenPeers?: () => void;
    onOpenUpdates?: () => void;
    updates?: UpdatesStore;
    onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
    onLoadHarnessLaunchConfig?: (nodeId: string) => Promise<NodeHarnessLaunchResponse>;
    onSaveHarnessLaunchConfig?: (
      nodeId: string,
      body: UpdateHarnessLaunchRequest,
    ) => Promise<NodeHarnessLaunchResponse>;
    atlassian?: AtlassianApi;
    onAtlassianChanged?: (
      nodeId: string,
      product: AtlassianProduct,
      connected: boolean,
    ) => void;
    onLoadForgeStatus?: (
      nodeId: string,
      force?: boolean,
    ) => Promise<NodeForgeStatusResponse>;
    onSaveForgeConfig?: (
      nodeId: string,
      body: UpdateForgeConfigRequest,
    ) => Promise<NodeForgeStatusResponse>;
    onLoginForgeHost?: (
      nodeId: string,
      body: ForgeAuthLoginRequest,
    ) => Promise<NodeForgeStatusResponse>;
    onLogoutForgeHost?: (
      nodeId: string,
      body: ForgeAuthLogoutRequest,
    ) => Promise<NodeForgeStatusResponse>;
    onLoadNodeSettings?: (nodeId: string) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveNodeSettings?: (
      nodeId: string,
      body: Schemas["UpdateNodeSettingsRequest"],
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(false),
    api,
    preferences,
    isPhone = false,
    initialSectionId = "delivery",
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
    onOpenPeers,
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
  }: Props = $props();

  let route = $state<SettingsRoute>({ kind: "delivery" });
  let selectedNodeId = $state<string | null>(null);
  let mobView = $state<"list" | "page">("page");
  let mobPickerOpen = $state(false);
  let searchQuery = $state("");
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let scrollEl = $state<HTMLDivElement | null>(null);
  let highlightedField = $state<string | null>(null);
  let aboutNodeOpen = $state(false);
  let pendingReset = $state<PendingResetPreview | null>(null);
  let undoBusy = $state(false);
  let undoConflictNotice = $state<string | null>(null);
  let remoteCache = $state<Record<string, NodeRemoteSettingsCacheEntry>>({});
  const remoteLoadSeqByNode: Record<string, number> = Object.create(null);
  let modalCloseEpoch = 0;
  let launchSync = $state<{
    readonly nodeId: string;
    readonly seq: number;
    readonly response: NodeHarnessLaunchResponse;
  } | null>(null);
  let launchSyncSeq = 0;

  const undoTimer = new VisibleUndoTimer<UndoToastState>();
  const undoToast = $derived(undoTimer.entry?.payload ?? null);
  const undoProgress = $derived(
    undoTimer.entry && undoTimer.entry.durationMs > 0
      ? undoTimer.entry.remainingMs / undoTimer.entry.durationMs
      : 0,
  );
  let wasOpen = false;

  const effectiveLocalNodeId = $derived(
    localNodeId ?? nodes.find((n) => n.role === "local")?.nodeId ?? null,
  );

  const defaultNodeId = $derived(
    activeNode?.nodeId ??
      effectiveLocalNodeId ??
      nodes[0]?.nodeId ??
      null,
  );

  const currentNode = $derived.by(() => {
    if (route.kind === "node") {
      const targetNodeId = route.nodeId;
      return nodes.find((n) => n.nodeId === targetNodeId) ?? null;
    }
    const targetId = selectedNodeId ?? defaultNodeId;
    if (targetId) {
      const found = nodes.find((n) => n.nodeId === targetId);
      if (found) return found;
    }
    return activeNode ?? nodes[0] ?? null;
  });

  const currentNodeIsLocal = $derived(
    nodeIsLocal(currentNode, effectiveLocalNodeId),
  );
  const currentNodeName = $derived(
    currentNode ? preferences.getNodeDisplayName(currentNode) : "",
  );
  const currentRemoteEntry = $derived<NodeRemoteSettingsCacheEntry>(
    currentNode
      ? (remoteCache[currentNode.nodeId] ?? { state: null, loading: false, error: null })
      : { state: null, loading: false, error: null },
  );

  const updatesAvailableCount = $derived.by(() => {
    if (!updates) return 0;
    let count = 0;
    for (const n of nodes) {
      if (
        n.state === "online" &&
        n.supportsUpdates === true &&
        isUpdateAvailable(updates.statusByNode[n.nodeId])
      ) {
        count += 1;
      }
    }
    return count;
  });

  const searchMatches = $derived(
    findSettingsMatches(searchQuery, Boolean(session)),
  );

  const reducedMotion = $derived(
    typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches,
  );

  const breadcrumbCurrent = $derived.by(() => {
    if (route.kind === "delivery") return "Отправка и уведомления";
    if (route.kind === "display") return "Оформление";
    if (route.kind === "updates") return "Обновления";
    if (route.kind === "peers") return "Подключения";
    const subLabel =
      route.sub === "harnesses"
        ? "Среды"
        : route.sub === "integrations"
          ? "Интеграции"
          : "Узел";
    return currentNodeName ? `${currentNodeName} / ${subLabel}` : subLabel;
  });

  function resolveRouteFromInitial(
    sectionId: SettingsSectionId,
    fieldId: string | null,
    jiraNode: string | null,
  ): SettingsRoute {
    const fallbackNode = jiraNode ?? defaultNodeId;
    if (jiraNode && nodes.some((n) => n.nodeId === jiraNode)) {
      return { kind: "node", nodeId: jiraNode, sub: "integrations" };
    }
    if (sectionId === "delivery") return { kind: "delivery" };
    if (sectionId === "display") return { kind: "display" };
    if (sectionId === "updates") return { kind: "updates" };
    if (sectionId === "peers") return { kind: "peers" };
    if (sectionId === "session") {
      return fallbackNode
        ? { kind: "node", nodeId: fallbackNode, sub: "harnesses" }
        : { kind: "delivery" };
    }
    if (fieldId?.startsWith("node:")) {
      const explicitNode = fieldId.slice(5);
      if (nodes.some((n) => n.nodeId === explicitNode)) {
        return { kind: "node", nodeId: explicitNode, sub: "node" };
      }
    }
    const sub: NodeSubScreen =
      fieldId === "nodes.atlassian" || fieldId === "nodes.forgeIntegrations"
        ? "integrations"
        : fieldId === "nodes.harnessLaunch"
          ? "harnesses"
          : "node";
    return fallbackNode
      ? { kind: "node", nodeId: fallbackNode, sub }
      : { kind: "peers" };
  }

  function clearUndoToast(): void {
    undoTimer.dismiss();
  }

  function showUndoToast(next: UndoToastState, durationMs = 6500): void {
    undoConflictNotice = null;
    undoTimer.open(next, durationMs);
  }

  function handleNotifySingleChange(
    title: string,
    detail: string,
    spec: SinglePreferenceUndoSpec,
  ): void {
    pendingReset = null;
    showUndoToast({ kind: "single_change", title, detail, spec }, 6500);
  }

  function handleConfirmReset(): void {
    if (!pendingReset) return;
    const fields = pendingReset.changes.map((c) => c.field);
    const batch = preferences.resetSection(pendingReset.sectionId, fields);
    pendingReset = null;
    if (!batch) return;
    showUndoToast(
      {
        kind: "section_reset",
        title: "Сброшено по умолчанию",
        detail: `Изменено параметров: ${batch.changes.length}`,
        batch,
      },
      6500,
    );
  }

  async function handleUndo(): Promise<void> {
    const entry = undoTimer.entry;
    const current = entry?.payload ?? null;
    if (!entry || !current || current.kind === "reverted" || undoBusy) return;
    undoBusy = true;
    undoTimer.setBusy(entry.id, true);
    try {
      if (current.kind === "single_change") {
        const res = preferences.undoFieldChange(current.spec);
        if (res.conflict) {
          clearUndoToast();
          undoConflictNotice =
            "Не удалось вернуть изменение: параметр уже был изменён в другом месте.";
          return;
        }
        showUndoToast(
          { kind: "reverted", title: "Изменение отменено", detail: current.detail },
          2500,
        );
      } else if (current.kind === "section_reset") {
        const res = preferences.undoSectionReset(current.batch);
        if (res.skippedConcurrent.length > 0) {
          clearUndoToast();
          undoConflictNotice =
            res.restored.length > 0
              ? "Часть параметров возвращена; остальные уже были изменены в другой вкладке."
              : "Возврат пропущен: параметры уже были изменены в другой вкладке.";
          return;
        }
        showUndoToast(
          {
            kind: "reverted",
            title: "Изменения отменены",
            detail: `Возвращено параметров: ${res.restored.length}`,
          },
          2500,
        );
      } else if (current.kind === "harness_launch_save" && onSaveHarnessLaunchConfig) {
        const closeEpoch = modalCloseEpoch;
        try {
          const res = await onSaveHarnessLaunchConfig(current.nodeId, {
            harnesses: current.previousHarnesses,
          });
          if (
            open &&
            closeEpoch === modalCloseEpoch &&
            route.kind === "node" &&
            route.sub === "harnesses" &&
            route.nodeId === current.nodeId
          ) {
            launchSync = {
              nodeId: current.nodeId,
              seq: ++launchSyncSeq,
              response: res,
            };
          }
          try {
            await onRefreshNodes?.({ refresh: true });
          } catch {
            // Best-effort catalog refresh; the revert itself already succeeded.
          }
          if (open && closeEpoch === modalCloseEpoch) {
            showUndoToast(
              {
                kind: "reverted",
                title: "Изменение отменено",
                detail: `${current.harness} восстановлен`,
              },
              2500,
            );
          }
        } catch (err) {
          if (open && closeEpoch === modalCloseEpoch) {
            clearUndoToast();
            undoConflictNotice =
              err instanceof Error && err.message
                ? err.message
                : "Не удалось отменить изменение настроек запуска.";
          }
        }
      }
    } finally {
      undoBusy = false;
      undoTimer.setBusy(entry.id, false);
    }
  }

  async function loadRemoteNodeSettings(nodeId: string, force = false): Promise<void> {
    if (!onLoadNodeSettings) return;
    const node = nodes.find((n) => n.nodeId === nodeId);
    if (!node || nodeIsLocal(node, effectiveLocalNodeId)) return;
    if (node.state !== "online" || node.supportsNodeSettings !== true) return;
    const existing = remoteCache[nodeId];
    if (!force && (existing?.loading || existing?.state)) return;

    const seq = (remoteLoadSeqByNode[nodeId] ?? 0) + 1;
    remoteLoadSeqByNode[nodeId] = seq;
    remoteCache = {
      ...remoteCache,
      [nodeId]: { state: existing?.state ?? null, loading: true, error: null },
    };
    try {
      const res = await onLoadNodeSettings(nodeId);
      if (remoteLoadSeqByNode[nodeId] !== seq) return;
      remoteCache = {
        ...remoteCache,
        [nodeId]: { state: res, loading: false, error: null },
      };
    } catch (err) {
      if (remoteLoadSeqByNode[nodeId] !== seq) return;
      const msg =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки узла.";
      remoteCache = {
        ...remoteCache,
        [nodeId]: { state: existing?.state ?? null, loading: false, error: msg },
      };
    }
  }

  async function saveRemoteNodeSettings(
    nodeId: string,
    updater: (current: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
  ): Promise<boolean> {
    if (!onSaveNodeSettings) return false;
    const entry = remoteCache[nodeId];
    if (!entry?.state) return false;
    const closeEpoch = modalCloseEpoch;
    try {
      const res = await onSaveNodeSettings(nodeId, {
        expectedVersion: entry.state.version,
        settings: updater(entry.state.settings ?? {}),
      });
      if (open && closeEpoch === modalCloseEpoch) {
        remoteCache = {
          ...remoteCache,
          [nodeId]: { state: res, loading: false, error: null },
        };
      }
      return true;
    } catch (err) {
      if (!open || closeEpoch !== modalCloseEpoch) return false;
      const msg =
        err instanceof ApiError && err.status === 409
          ? "Настройки узла изменены в другом браузере. Обновите данные узла."
          : err instanceof Error && err.message
            ? err.message
            : "Не удалось сохранить настройки узла.";
      remoteCache = {
        ...remoteCache,
        [nodeId]: { state: entry.state, loading: false, error: msg },
      };
      return false;
    }
  }

  function handleRemoteSettingsUpdated(
    nodeId: string,
    updated: Schemas["NodeSettingsResponse"] | null,
  ): void {
    remoteCache = {
      ...remoteCache,
      [nodeId]: { state: updated, loading: false, error: null },
    };
  }

  async function handleSaveNodeIdentity(next: {
    readonly displayName?: string;
    readonly icon?: NodeIconId | "";
  }): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const node = currentNode;
    if (!node) return { ok: false, error: "Узел не выбран." };
    if (node.state !== "online" || node.supportsNodeSettings !== true) {
      return { ok: false, error: "Узел недоступен для записи." };
    }
    if (currentNodeIsLocal) {
      const res = await preferences.setNodeIdentity(next);
      if (res.ok) {
        await onRefreshNodes?.();
      }
      return res;
    }
    if (!onSaveNodeSettings) {
      return { ok: false, error: "Сохранение настроек удалённого узла недоступно." };
    }
    if (!remoteCache[node.nodeId]?.state) {
      await loadRemoteNodeSettings(node.nodeId, true);
    }
    const ok = await saveRemoteNodeSettings(node.nodeId, (cur) => ({
      ...cur,
      ...(next.displayName !== undefined ? { nodeDisplayName: next.displayName } : {}),
      ...(next.icon !== undefined ? { nodeIcon: next.icon } : {}),
    }));
    if (ok) {
      await onRefreshNodes?.();
      return { ok: true };
    }
    return {
      ok: false,
      error: remoteCache[node.nodeId]?.error ?? "Не удалось сохранить имя и иконку узла.",
    };
  }

  function navigate(next: SettingsRoute): void {
    route = next;
    if (next.kind === "node") {
      selectedNodeId = next.nodeId;
    }
    highlightedField = null;
    launchSync = null;
    pendingReset = null;
    mobView = "page";
    mobPickerOpen = false;
    if (scrollEl) scrollEl.scrollTop = 0;
  }

  function handleSelectFieldMatch(field: SettingCatalogField): void {
    searchQuery = "";
    const targetRoute = resolveRouteFromInitial(field.sectionId, field.id, null);
    navigate(targetRoute);
    highlightedField = field.id;
    void tick().then(() => {
      const target = scrollEl?.querySelector<HTMLElement>(
        `[data-setting-field="${field.id}"]`,
      );
      target?.scrollIntoView?.({ block: "nearest" });
    });
  }

  function handleSearchSubmit(): void {
    const first = searchMatches[0];
    if (first) {
      handleSelectFieldMatch(first);
    }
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
        clearUndoToast();
        undoConflictNotice = null;
        pendingReset = null;
        searchQuery = "";
        aboutNodeOpen = false;
        launchSync = null;
        const init = resolveRouteFromInitial(
          initialSectionId,
          initialFieldId,
          jiraLoginNodeId,
        );
        route = init;
        selectedNodeId = init.kind === "node" ? init.nodeId : defaultNodeId;
        highlightedField = jiraLoginNodeId ? "nodes.atlassian" : initialFieldId;
        mobView = "page";
      });
    } else if (!open && wasOpen) {
      wasOpen = false;
      untrack(() => {
        clearUndoToast();
        pendingReset = null;
        mobPickerOpen = false;
        modalCloseEpoch += 1;
        launchSync = null;
        remoteCache = {};
        for (const key of Object.keys(remoteLoadSeqByNode)) {
          remoteLoadSeqByNode[key] = (remoteLoadSeqByNode[key] ?? 0) + 1;
        }
        onAfterClose?.();
      });
    }
  });

  $effect(() => () => {
    undoTimer.destroy();
  });

  $effect(() => {
    if (!open || !currentNode || currentNodeIsLocal) return;
    const id = currentNode.nodeId;
    const online = currentNode.state === "online";
    const supported = currentNode.supportsNodeSettings === true;
    untrack(() => {
      if (online && supported) {
        void loadRemoteNodeSettings(id);
      }
    });
  });

  $effect(() => {
    if (!open || !updates || !currentNode || route.kind !== "node" || route.sub !== "node") {
      return;
    }
    const target = currentNode;
    untrack(() => {
      void updates.refreshStatuses([target]);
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
      class="fixed inset-0 bg-[var(--zavod-bg-scrim)] backdrop-blur-[2px]"
      style="z-index: var(--zavod-z-modal, 50);"
    />
    <Dialog.Content
      data-testid="settings-modal"
      onkeydown={handleDialogKeydown}
      class="fixed flex overflow-hidden bg-bg-canvas text-text-primary shadow-[0_24px_70px_rgba(0,0,0,0.65)] focus:!outline-none {isPhone
        ? 'inset-0 h-[100dvh] w-[100vw] rounded-none border-0'
        : 'top-1/2 left-1/2 h-[min(90dvh,52rem)] w-[min(96vw,68rem)] -translate-x-1/2 -translate-y-1/2 rounded-xl border border-border-default'}"
      style="z-index: var(--zavod-z-modal, 50);"
    >
      {#if !isPhone || mobView === "list"}
        <SettingsNavRail
          {route}
          {nodes}
          activeNodeId={route.kind === "node" ? route.nodeId : (currentNode?.nodeId ?? null)}
          localNodeId={effectiveLocalNodeId}
          {preferences}
          {isPhone}
          {searchQuery}
          {searchMatches}
          {updatesAvailableCount}
          bind:searchInputEl
          onSearchChange={(q) => (searchQuery = q)}
          onSearchSubmit={handleSearchSubmit}
          onSelectFieldMatch={handleSelectFieldMatch}
          onNavigate={navigate}
          {onClose}
        />
      {/if}

      {#if !isPhone || mobView === "page"}
        <div class="relative flex min-w-0 flex-1 flex-col bg-bg-canvas">
          <header class="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-border-subtle px-4 sm:px-6">
            <div class="flex min-w-0 items-center gap-2">
              {#if isPhone}
                <button
                  type="button"
                  aria-label="Назад к разделам"
                  data-testid="settings-mobile-back-btn"
                  onclick={() => (mobView = "list")}
                  class="inline-flex h-10 w-10 -ml-2 shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  <Icon name="chevron-left" size={18} />
                </button>
              {/if}
              <Dialog.Title class="truncate text-[0.8125rem] font-medium text-text-secondary">
                Настройки <span class="text-text-faint">/</span>
                <span class="text-text-primary">{breadcrumbCurrent}</span>
              </Dialog.Title>
            </div>

            <div class="flex shrink-0 items-center gap-1.5">
              {#if isPhone && route.kind === "node" && nodes.length > 1 && currentNode}
                <Popover.Root bind:open={mobPickerOpen}>
                  <Popover.Trigger>
                    {#snippet child({ props })}
                      <button
                        {...props}
                        type="button"
                        aria-label="Сменить узел"
                        class="inline-flex min-h-[36px] max-w-[10rem] items-center gap-1.5 rounded-md border border-border-default bg-bg-surface px-2 text-xs text-text-primary cursor-pointer"
                      >
                        <NodeIcon
                          icon={resolveNodeIcon(currentNode, effectiveLocalNodeId)}
                          size={13}
                          dim={currentNode.state !== "online"}
                        />
                        <span class="truncate">{currentNodeName}</span>
                        <Icon name="chevron-down" size={12} class="shrink-0 text-text-muted" />
                      </button>
                    {/snippet}
                  </Popover.Trigger>
                  <Popover.Portal>
                    <Popover.Content side="bottom" align="end" sideOffset={4}>
                      {#snippet child({ wrapperProps, props })}
                        <div
                          {...wrapperProps}
                          style={`${typeof wrapperProps.style === "string" ? wrapperProps.style : ""}; z-index: var(--zavod-z-popover-top, 65);`}
                        >
                          <div
                            {...props}
                            class="w-56 space-y-0.5 rounded-lg border border-border-strong bg-bg-elevated p-1 shadow-[0_12px_30px_rgba(0,0,0,0.55)]"
                          >
                            {#each nodes as n (n.nodeId)}
                              <button
                                type="button"
                                onclick={() =>
                                  navigate({
                                    kind: "node",
                                    nodeId: n.nodeId,
                                    sub: route.kind === "node" ? route.sub : "harnesses",
                                  })}
                                class="flex min-h-[44px] w-full items-center gap-2 rounded-md px-2.5 text-left text-xs {n.nodeId ===
                                currentNode.nodeId
                                  ? 'bg-bg-active font-medium text-text-primary'
                                  : 'text-text-secondary hover:bg-bg-hover'}"
                              >
                                <NodeIcon
                                  icon={resolveNodeIcon(n, effectiveLocalNodeId)}
                                  size={14}
                                  dim={n.state !== "online"}
                                />
                                <span class="truncate">{preferences.getNodeDisplayName(n)}</span>
                              </button>
                            {/each}
                          </div>
                        </div>
                      {/snippet}
                    </Popover.Content>
                  </Popover.Portal>
                </Popover.Root>
              {/if}

              {#if route.kind === "node" && route.sub !== "node" && currentNode}
                <Button
                  variant="ghost"
                  size="xs"
                  onclick={() => {
                    aboutNodeOpen = true;
                    navigate({ kind: "node", nodeId: currentNode.nodeId, sub: "node" });
                    void tick().then(() => {
                      document.getElementById("zvs-about-node")?.scrollIntoView?.({
                        block: "nearest",
                      });
                    });
                  }}
                >
                  Об узле
                </Button>
              {/if}

              {#if canReturnToSearch && onReturnToSearch}
                <Button variant="ghost" size="xs" onclick={onReturnToSearch}>
                  К поиску
                </Button>
              {/if}

              <Dialog.Close
                aria-label="Закрыть настройки"
                data-testid="settings-close-btn"
                class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'h-11 w-11 -mr-1.5'
                  : 'h-8 w-8'}"
              >
                <Icon name="x" size={16} />
              </Dialog.Close>
            </div>
          </header>

          {#if preferences.storageError}
            <div
              role="alert"
              class="mx-4 mt-3 rounded-lg border border-status-warning/35 bg-status-warning-soft/50 px-3.5 py-2 text-xs text-text-primary sm:mx-6"
            >
              {preferences.storageError}
            </div>
          {/if}

          {#if preferences.serverSyncConflict || preferences.serverSyncError}
            <div
              role="alert"
              class="mx-4 mt-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warning/35 bg-status-warning-soft/50 px-3.5 py-2 text-xs text-text-primary sm:mx-6"
            >
              <span>{preferences.serverSyncError ?? "Конфликт синхронизации настроек с узлом."}</span>
              <Button
                variant="secondary"
                size="xs"
                onclick={() => {
                  void preferences.reloadNodeSettings().then(() => onRefreshNodes?.());
                }}
              >
                Обновить с узла
              </Button>
            </div>
          {/if}

          {#if undoConflictNotice}
            <div
              role="alert"
              data-testid="settings-undo-conflict-alert"
              class="mx-4 mt-3 flex items-center justify-between gap-2 rounded-lg border border-status-warning/35 bg-status-warning-soft/50 px-3.5 py-2 text-xs text-text-primary sm:mx-6"
            >
              <span>{undoConflictNotice}</span>
              <button
                type="button"
                aria-label="Закрыть предупреждение"
                onclick={() => (undoConflictNotice = null)}
                class="text-text-muted hover:text-text-primary cursor-pointer"
              >
                <Icon name="x" size={13} />
              </button>
            </div>
          {/if}

          <SettingsUndoToast
            toast={undoToast}
            progress={undoProgress}
            paused={Boolean(undoTimer.entry?.paused)}
            {reducedMotion}
            busy={undoBusy}
            onUndo={() => void handleUndo()}
            onDismiss={clearUndoToast}
            onHoverStart={() => undoTimer.setHover(true)}
            onHoverEnd={() => undoTimer.setHover(false)}
            onFocusStart={() => undoTimer.setFocus(true)}
            onFocusEnd={() => undoTimer.setFocus(false)}
          />

          <div
            bind:this={scrollEl}
            class="flex-1 overflow-y-auto px-4 py-5 sm:px-7 sm:py-6"
          >
            <div class="mx-auto max-w-[46rem]">
              {#if route.kind === "delivery"}
                <GeneralSection
                  {preferences}
                  {isPhone}
                  {pendingReset}
                  onRequestReset={(p) => (pendingReset = p)}
                  onConfirmReset={handleConfirmReset}
                  onCancelReset={() => (pendingReset = null)}
                  onNotifySingleChange={handleNotifySingleChange}
                />
              {:else if route.kind === "display"}
                <AppearanceSection
                  {preferences}
                  {isPhone}
                  {pendingReset}
                  onRequestReset={(p) => (pendingReset = p)}
                  onConfirmReset={handleConfirmReset}
                  onCancelReset={() => (pendingReset = null)}
                  onNotifySingleChange={handleNotifySingleChange}
                />
              {:else if route.kind === "updates"}
                <NetworkUpdatesSection
                  {updates}
                  {nodes}
                  localNodeId={effectiveLocalNodeId}
                  {preferences}
                  {isPhone}
                  onOpenUpdatesModal={onOpenUpdates
                    ? () => {
                        onClose();
                        onOpenUpdates();
                      }
                    : undefined}
                />
              {:else if route.kind === "peers"}
                <NetworkPeersSection
                  {api}
                  {nodes}
                  localNodeId={effectiveLocalNodeId}
                  {preferences}
                  {isPhone}
                  onOpenNode={(nodeId) =>
                    navigate({ kind: "node", nodeId, sub: "harnesses" })}
                  onPeersChanged={() => void onRefreshNodes?.()}
                  onOpenPeersModal={onOpenPeers
                    ? () => {
                        onClose();
                        onOpenPeers();
                      }
                    : undefined}
                />
              {:else if route.kind === "node" && !currentNode}
                <div
                  data-setting-field={route.sub === "integrations" ? "nodes.atlassian" : undefined}
                  class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted"
                >
                  Узел недоступен. Выберите другой узел в боковом списке.
                </div>
              {:else if route.kind === "node" && currentNode}
                {#if route.sub === "harnesses"}
                  <NodeHarnessesSection
                    node={currentNode}
                    isLocal={currentNodeIsLocal}
                    nodeDisplayName={currentNodeName}
                    {preferences}
                    {session}
                    sessionIsOnThisNode={Boolean(session && activeNode?.nodeId === currentNode.nodeId)}
                    {isPhone}
                    {highlightedField}
                    {agySharedApi}
                    {onRestartAgy}
                    remoteSettings={currentRemoteEntry.state}
                    remoteLoading={currentRemoteEntry.loading}
                    remoteError={currentRemoteEntry.error}
                    onRetryRemoteLoad={() => {
                      void loadRemoteNodeSettings(currentNode.nodeId, true).then(() =>
                        onRefreshNodes?.(),
                      );
                    }}
                    onSaveRemoteSettings={(updater) =>
                      saveRemoteNodeSettings(currentNode.nodeId, updater)}
                    {pendingReset}
                    onRequestReset={(p) => (pendingReset = p)}
                    onConfirmReset={handleConfirmReset}
                    onCancelReset={() => (pendingReset = null)}
                    onNotifySingleChange={handleNotifySingleChange}
                    {onLoadHarnessLaunchConfig}
                    {onSaveHarnessLaunchConfig}
                    {onRefreshNodes}
                    externalLaunchSync={launchSync}
                    onLaunchSaved={({ nodeId, harness, previousHarnesses }) => {
                      launchSync = null;
                      showUndoToast(
                        {
                          kind: "harness_launch_save",
                          title: "Сохранено",
                          detail: `Запуск ${harness} обновлён на узле ${currentNodeName}`,
                          nodeId,
                          harness,
                          previousHarnesses,
                        },
                        6500,
                      );
                    }}
                  />
                {:else if route.sub === "integrations"}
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
                {:else}
                  <NodeDevicesSection
                    node={currentNode}
                    isLocal={currentNodeIsLocal}
                    localNodeId={effectiveLocalNodeId}
                    nodeDisplayName={currentNodeName}
                    {preferences}
                    {isPhone}
                    bind:aboutOpen={aboutNodeOpen}
                    {highlightedField}
                    {updates}
                    externalRemoteSettings={currentNodeIsLocal
                      ? undefined
                      : currentRemoteEntry.state}
                    externalRemoteLoading={!currentNodeIsLocal && currentRemoteEntry.loading}
                    externalRemoteError={!currentNodeIsLocal ? currentRemoteEntry.error : null}
                    onRemoteSettingsUpdated={handleRemoteSettingsUpdated}
                    {onLoadNodeSettings}
                    {onSaveNodeSettings}
                    canSaveToNode={currentNodeIsLocal
                      ? preferences.serverSyncLoaded &&
                        preferences.serverSyncNodeId === currentNode.nodeId &&
                        !preferences.serverSyncConflict
                      : Boolean(onSaveNodeSettings) &&
                        !currentRemoteEntry.loading &&
                        currentRemoteEntry.state !== null}
                    identitySyncNotice={currentNodeIsLocal
                      ? preferences.serverSyncConflict
                        ? "Обновите настройки узла перед изменением имени и иконки."
                        : preferences.serverSyncError
                          ? preferences.serverSyncError
                          : !preferences.serverSyncLoaded && currentNode.supportsNodeSettings === true
                            ? "Загрузка настроек узла…"
                            : null
                      : currentRemoteEntry.error
                        ? currentRemoteEntry.error
                        : currentRemoteEntry.loading && !currentRemoteEntry.state
                          ? "Загрузка настроек узла…"
                          : null}
                    onReloadNodeSettings={currentNodeIsLocal
                      ? async () => {
                          await preferences.reloadNodeSettings();
                          try {
                            await onRefreshNodes?.();
                          } catch {
                            // Reload succeeded; ignore best-effort node list refresh errors.
                          }
                        }
                      : onLoadNodeSettings
                        ? async () => {
                            await loadRemoteNodeSettings(currentNode.nodeId, true);
                            try {
                              await onRefreshNodes?.();
                            } catch {
                              // Reload succeeded; ignore best-effort node list refresh errors.
                            }
                          }
                        : undefined}
                    onSaveNodeIdentity={handleSaveNodeIdentity}
                    {onRefreshNodes}
                    onOpenUpdatesSection={() => navigate({ kind: "updates" })}
                  />
                {/if}
              {/if}
            </div>
          </div>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
