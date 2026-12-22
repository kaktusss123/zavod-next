<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo } from "../../gen/client.js";
  import type {
    InboundPeerInfo,
    OutboundPeerInfo,
    PeersListResponse,
    ZavodApi,
  } from "../../lib/api.js";
  import {
    normalizeNodeColorId,
    resolveNodeIcon,
    type NodeColorId,
    type NodeIconId,
  } from "../../lib/nodeIcons.js";
  import { formatBuildLabel, isUpdateAvailable } from "../../lib/updates.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import NodeDetailView from "./NodeDetailView.svelte";
  import OrphanPeersCard from "./OrphanPeersCard.svelte";
  import PeerConnectPanel from "./PeerConnectPanel.svelte";
  import type {
    NodeSettingsSliceId,
    PropagationNodeOutcome,
  } from "./remoteNodeSettings.svelte.js";
  import { nodeTileStyle } from "./routes.js";
  import { nodeIsLocal } from "./types.js";
  import type { Schemas } from "../../gen/client.js";

  interface Props {
    nodes: readonly NodeInfo[];
    detailNodeId: string | null;
    localNodeId?: string | null;
    preferences: PreferencesStore;
    updates?: UpdatesStore;
    api?: ZavodApi;
    isPhone?: boolean;
    highlightedField?: string | null;
    getRemoteSettings?: (nodeId: string) => Schemas["NodeSettingsResponse"] | null;
    getCanSaveToNode: (node: NodeInfo) => boolean;
    getIdentitySyncNotice: (node: NodeInfo) => string | null;
    onOpenDetail: (nodeId: string) => void;
    onOpenNodePage?: (
      nodeId: string,
      page: "agents" | "workspace" | "integrations",
    ) => void;
    onBackToList: () => void;
    onReloadNodeSettings: (node: NodeInfo) => Promise<void> | void;
    onSaveNodeIdentity: (
      node: NodeInfo,
      next: {
        readonly displayName?: string;
        readonly icon?: NodeIconId | "";
        readonly color?: NodeColorId | "";
      },
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onSaveRuntime?: (
      node: NodeInfo,
      next: Schemas["NodeRuntimeSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onSaveUpdates?: (
      node: NodeInfo,
      next: Schemas["NodeUpdateSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onPropagateSlices?: (
      sourceNode: NodeInfo,
      targetNodeIds: readonly string[],
      slices: readonly NodeSettingsSliceId[],
    ) => Promise<readonly PropagationNodeOutcome[]>;
    onOpenUpdates?: () => void;
    onPeersChanged?: () => Promise<void> | void;
  }

  let {
    nodes,
    detailNodeId,
    localNodeId = null,
    preferences,
    updates,
    api,
    isPhone = false,
    highlightedField = null,
    getRemoteSettings,
    getCanSaveToNode,
    getIdentitySyncNotice,
    onOpenDetail,
    onOpenNodePage,
    onBackToList,
    onReloadNodeSettings,
    onSaveNodeIdentity,
    onSaveRuntime,
    onSaveUpdates,
    onPropagateSlices,
    onOpenUpdates,
    onPeersChanged,
  }: Props = $props();

  let peersData = $state<PeersListResponse | null>(null);
  let peersLoading = $state(false);
  let peersError = $state<string | null>(null);
  let connectOpen = $state(false);
  let peersSeq = 0;

  const isSingleNode = $derived(nodes.length === 1);
  const localNode = $derived(
    nodes.find((n) => nodeIsLocal(n, localNodeId)) ?? nodes[0] ?? null,
  );
  const localLabel = $derived(
    localNode ? preferences.getNodeDisplayName(localNode) : "этот узел",
  );
  const detailNode = $derived.by(() => {
    if (isSingleNode) return nodes[0] ?? null;
    if (!detailNodeId) return null;
    return nodes.find((n) => n.nodeId === detailNodeId) ?? null;
  });

  function outboundFor(node: NodeInfo): OutboundPeerInfo | null {
    if (nodeIsLocal(node, localNodeId)) return null;
    return (
      peersData?.outbound?.find(
        (p) =>
          (p.hubNodeId && p.hubNodeId === node.nodeId) ||
          (!p.hubNodeId && p.name === node.name),
      ) ?? null
    );
  }

  function inboundFor(node: NodeInfo): InboundPeerInfo | null {
    if (nodeIsLocal(node, localNodeId)) return null;
    return (
      peersData?.inbound?.find(
        (p) => p.peerId === node.nodeId || (!p.peerId && p.name === node.name),
      ) ?? null
    );
  }

  const unmatchedOutbound = $derived.by(() => {
    const remoteNodes = nodes.filter((n) => !nodeIsLocal(n, localNodeId));
    return (peersData?.outbound ?? []).filter(
      (p) =>
        !remoteNodes.some(
          (n) =>
            (p.hubNodeId && p.hubNodeId === n.nodeId) ||
            (!p.hubNodeId && p.name === n.name),
        ),
    );
  });

  const unmatchedInbound = $derived.by(() => {
    const remoteNodes = nodes.filter((n) => !nodeIsLocal(n, localNodeId));
    return (peersData?.inbound ?? []).filter(
      (p) =>
        !remoteNodes.some(
          (n) => p.peerId === n.nodeId || (!p.peerId && p.name === n.name),
        ),
    );
  });

  function roleLine(node: NodeInfo): string {
    if (nodeIsLocal(node, localNodeId)) return "Этот узел";
    const out = outboundFor(node);
    if (out) {
      const host = out.hubUrl.replace(/^https?:\/\//, "");
      return `Этот узел подключён к нему · ${host}`;
    }
    if (inboundFor(node)) return "Подключается к этому узлу";
    return node.platform || "Удалённый узел";
  }

  async function loadPeers(): Promise<void> {
    if (!api) return;
    const seq = ++peersSeq;
    peersLoading = true;
    peersError = null;
    try {
      const res = await api.listPeers();
      if (seq !== peersSeq) return;
      peersData = res;
    } catch (err) {
      if (seq !== peersSeq) return;
      peersError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить подключения.";
    } finally {
      if (seq === peersSeq) peersLoading = false;
    }
  }

  async function handlePeersChanged(): Promise<void> {
    await loadPeers();
    await onPeersChanged?.();
  }

  $effect(() => {
    if (!api) return;
    untrack(() => {
      void loadPeers();
    });
  });

  $effect(() => {
    const store = updates;
    const list = nodes;
    if (!store || list.length === 0) return;
    untrack(() => {
      void store.refreshStatuses(list);
    });
  });
</script>

<div class="space-y-6" data-testid="settings-section-nodes">
  {#if detailNode}
    {#key detailNode.nodeId}
      <NodeDetailView
        node={detailNode}
        allNodes={nodes}
        isLocal={nodeIsLocal(detailNode, localNodeId)}
        {isSingleNode}
        {localNodeId}
        {localLabel}
        {preferences}
        {updates}
        {api}
        {peersData}
        outboundPeer={outboundFor(detailNode)}
        inboundPeer={inboundFor(detailNode)}
        remoteSettings={getRemoteSettings?.(detailNode.nodeId) ?? null}
        {isPhone}
        {highlightedField}
        canSaveToNode={getCanSaveToNode(detailNode)}
        identitySyncNotice={getIdentitySyncNotice(detailNode)}
        onBackToList={isSingleNode ? undefined : onBackToList}
        {onOpenNodePage}
        onReloadNodeSettings={() => onReloadNodeSettings(detailNode)}
        onSaveNodeIdentity={(next) => onSaveNodeIdentity(detailNode, next)}
        onSaveRuntime={onSaveRuntime
          ? (next) => onSaveRuntime(detailNode, next)
          : undefined}
        onSaveUpdates={onSaveUpdates
          ? (next) => onSaveUpdates(detailNode, next)
          : undefined}
        {onPropagateSlices}
        {onOpenUpdates}
        onPeersChanged={handlePeersChanged}
      />
    {/key}
  {:else}
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0 flex-1">
        <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
          Узлы
        </h2>
        <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
          Машины Завода и то, как они выглядят в списке сессий.
        </p>
      </div>
      {#if api}
        <Button
          variant={connectOpen ? "primary" : "secondary"}
          size="sm"
          data-testid="settings-nodes-connect-btn"
          onclick={() => (connectOpen = !connectOpen)}
        >
          Подключить узел
        </Button>
      {/if}
    </div>

    {#if connectOpen && api}
      <PeerConnectPanel
        {api}
        {peersData}
        {localLabel}
        {isPhone}
        onConnected={handlePeersChanged}
        onClose={() => (connectOpen = false)}
      />
    {/if}

    {#if peersError}
      <div
        role="alert"
        class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-danger/35 bg-status-danger-soft/50 px-3.5 py-2.5 text-xs text-status-danger"
      >
        <span>{peersError}</span>
        <Button variant="secondary" size="xs" disabled={peersLoading} onclick={() => void loadPeers()}>
          Повторить
        </Button>
      </div>
    {/if}

    {#if nodes.length === 0}
      <div
        data-setting-field="nodes.connections"
        class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted"
      >
        Нет подключённых узлов.
      </div>
    {:else}
      <div
        data-setting-field="nodes.connections"
        class="divide-y divide-border-subtle overflow-hidden rounded-lg border border-border-subtle bg-bg-surface {highlightedField === 'nodes.connections'
          ? 'ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
          : ''}"
      >
        {#each nodes as node (node.nodeId)}
          {@const color = normalizeNodeColorId(node.color)}
          {@const isOnline = node.state === "online"}
          {@const status = updates?.statusByNode[node.nodeId]}
          {@const hasUpd = isOnline && node.supportsUpdates === true && isUpdateAvailable(status)}
          <button
            type="button"
            data-testid="settings-node-row-{node.nodeId}"
            onclick={() => onOpenDetail(node.nodeId)}
            class="flex w-full items-center gap-3.5 px-4 py-3 text-left transition-colors hover:bg-bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
              ? 'min-h-[56px]'
              : ''}"
          >
            <span
              style={nodeTileStyle(color)}
              class="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border border-border-default bg-bg-elevated text-text-primary"
            >
              <NodeIcon
                icon={resolveNodeIcon(node, localNodeId)}
                {color}
                size={18}
                dim={!isOnline}
              />
            </span>

            <span class="min-w-0 flex-1">
              <span class="block truncate text-[0.8125rem] font-medium text-text-primary">
                {preferences.getNodeDisplayName(node)}
              </span>
              <span class="mt-0.5 block truncate text-xs text-text-muted">
                {roleLine(node)}
              </span>
            </span>

            <span class="hidden shrink-0 flex-col items-end gap-0.5 text-xs text-text-muted sm:flex">
              <span class="inline-flex items-center gap-1.5 font-mono text-xs">
                {status?.current
                  ? formatBuildLabel(status.current, status.channel)
                  : (node.platform ?? "—")}
              </span>
              {#if hasUpd}
                <span class="inline-flex items-center gap-1.5 text-[0.6875rem] text-accent">
                  <span aria-hidden="true" class="h-1.5 w-1.5 rounded-full bg-accent"></span>
                  <span>обновление</span>
                </span>
              {/if}
            </span>

            <span class="inline-flex shrink-0 items-center gap-1.5 text-xs text-text-muted">
              <span
                aria-hidden="true"
                class="h-1.5 w-1.5 rounded-full {isOnline ? 'bg-status-online' : 'bg-text-faint'}"
              ></span>
              <span class="hidden min-[480px]:inline">
                {isOnline ? "на связи" : "не в сети"}
              </span>
            </span>

            <Icon name="chevron-right" size={14} class="shrink-0 text-text-faint" />
          </button>
        {/each}
      </div>
    {/if}
  {/if}

  {#if (!detailNode || isSingleNode) && api && (unmatchedOutbound.length > 0 || unmatchedInbound.length > 0)}
    <OrphanPeersCard
      {api}
      outbound={unmatchedOutbound}
      inbound={unmatchedInbound}
      onPeersChanged={handlePeersChanged}
    />
  {/if}
</div>
