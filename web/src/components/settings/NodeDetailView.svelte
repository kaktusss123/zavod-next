<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo } from "../../gen/client.js";
  import type {
    InboundPeerInfo,
    OutboundPeerInfo,
    PeersListResponse,
    ZavodApi,
  } from "../../lib/api.js";
  import type { NodeColorId, NodeIconId } from "../../lib/nodeIcons.js";
  import {
    formatBuildLabel,
    formatNodeUpdateSummary,
    isUpdateAvailable,
  } from "../../lib/updates.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIdentityEditor from "./NodeIdentityEditor.svelte";
  import PeerConnectPanel from "./PeerConnectPanel.svelte";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";

  interface Props {
    node: NodeInfo;
    allNodes: readonly NodeInfo[];
    isLocal: boolean;
    isSingleNode: boolean;
    localNodeId?: string | null;
    localLabel: string;
    preferences: PreferencesStore;
    updates?: UpdatesStore;
    api?: ZavodApi;
    peersData: PeersListResponse | null;
    outboundPeer: OutboundPeerInfo | null;
    inboundPeer: InboundPeerInfo | null;
    isPhone?: boolean;
    highlightedField?: string | null;
    canSaveToNode: boolean;
    identitySyncNotice?: string | null;
    onBackToList?: () => void;
    onReloadNodeSettings?: () => Promise<void> | void;
    onSaveNodeIdentity: (next: {
      readonly displayName?: string;
      readonly icon?: NodeIconId | "";
      readonly color?: NodeColorId | "";
    }) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onOpenUpdates?: () => void;
    onPeersChanged: () => Promise<void> | void;
  }

  let {
    node,
    allNodes,
    isLocal,
    isSingleNode,
    localNodeId = null,
    localLabel,
    preferences,
    updates,
    api,
    peersData,
    outboundPeer,
    inboundPeer,
    isPhone = false,
    highlightedField = null,
    canSaveToNode,
    identitySyncNotice = null,
    onBackToList,
    onReloadNodeSettings,
    onSaveNodeIdentity,
    onOpenUpdates,
    onPeersChanged,
  }: Props = $props();

  let copiedNodeId = $state(false);
  let showConnectPanel = $state(false);
  let confirmRemove = $state<"outbound" | "inbound" | null>(null);
  let removing = $state(false);
  let removeError = $state<string | null>(null);
  let copyTimer: number | null = null;
  let lastNodeId = "";
  let destroyed = false;

  $effect(() => () => {
    destroyed = true;
    if (copyTimer !== null) {
      window.clearTimeout(copyTimer);
      copyTimer = null;
    }
  });

  $effect(() => {
    const id = node.nodeId;
    untrack(() => {
      if (id !== lastNodeId) {
        lastNodeId = id;
        copiedNodeId = false;
        showConnectPanel = false;
        confirmRemove = null;
        removing = false;
        removeError = null;
        if (copyTimer !== null) {
          window.clearTimeout(copyTimer);
          copyTimer = null;
        }
      }
    });
  });

  const isOnline = $derived(node.state === "online");
  const updateStatus = $derived(updates?.statusByNode[node.nodeId]);
  const updateChecking = $derived(Boolean(updates?.checkingByNode[node.nodeId]));
  const updateAvail = $derived(
    isOnline && node.supportsUpdates === true && isUpdateAvailable(updateStatus),
  );
  const updateError = $derived(
    updates?.errorByNode[node.nodeId] || updateStatus?.lastError || null,
  );
  const versionLabel = $derived(
    updateStatus?.current
      ? formatBuildLabel(updateStatus.current, updateStatus.channel)
      : null,
  );
  const versionDetail = $derived.by(() => {
    if (updateStatus) {
      if (updateAvail && updateStatus.available) {
        return `Доступна ${formatBuildLabel(updateStatus.available, updateStatus.channel)}`;
      }
      return formatNodeUpdateSummary(updateStatus, isOnline, updateChecking);
    }
    return isOnline ? "Сведения о версии обновляются в центре обновлений" : "Узел не в сети";
  });

  const roleText = $derived.by(() => {
    if (isLocal) return "Этот узел";
    if (outboundPeer) return "Этот узел подключён к нему";
    if (inboundPeer) return "Подключается к этому узлу";
    return "Удалённый узел";
  });

  const roleSubtitle = $derived(
    [roleText, node.platform].filter(Boolean).join(" · "),
  );

  async function copyNodeId(): Promise<void> {
    const targetNodeId = node.nodeId;
    try {
      await navigator.clipboard?.writeText(targetNodeId);
      if (destroyed || targetNodeId !== node?.nodeId) return;
      copiedNodeId = true;
      if (copyTimer !== null) window.clearTimeout(copyTimer);
      copyTimer = window.setTimeout(() => {
        copyTimer = null;
        if (!destroyed && targetNodeId === node?.nodeId) {
          copiedNodeId = false;
        }
      }, 1500);
    } catch {
      // Clipboard unavailable
    }
  }

  async function executeRemove(): Promise<void> {
    if (!api || !confirmRemove || removing) return;
    const targetNodeId = node.nodeId;
    const kind = confirmRemove;
    removing = true;
    removeError = null;
    try {
      if (kind === "outbound" && outboundPeer) {
        const targetId =
          outboundPeer.id || outboundPeer.hubNodeId || outboundPeer.peerId || "";
        await api.removePeer(targetId, "outbound", outboundPeer.bindingId);
      } else if (kind === "inbound" && inboundPeer) {
        await api.removePeer(inboundPeer.peerId, "inbound", inboundPeer.bindingId);
      }
      if (destroyed || targetNodeId !== node?.nodeId) return;
      confirmRemove = null;
      await onPeersChanged();
      if (destroyed || targetNodeId !== node?.nodeId) return;
      onBackToList?.();
    } catch (err) {
      if (destroyed || targetNodeId !== node?.nodeId) return;
      removeError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось разорвать подключение.";
    } finally {
      if (!destroyed && targetNodeId === node?.nodeId) {
        removing = false;
      }
    }
  }
</script>

<div class="space-y-6" data-testid="settings-node-detail">
  {#if !isSingleNode && onBackToList}
    <button
      type="button"
      data-testid="settings-node-back-btn"
      onclick={onBackToList}
      class="inline-flex items-center gap-1 text-xs text-text-muted transition-colors hover:text-text-primary cursor-pointer {isPhone
        ? 'min-h-[44px]'
        : ''}"
    >
      <Icon name="chevron-left" size={14} />
      <span>Все узлы</span>
    </button>
  {/if}

  {#if !isOnline}
    <div
      role="status"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
    >
      Узел сейчас не в сети — имя, иконка и цвет недоступны для изменения.
    </div>
  {/if}

  <NodeIdentityEditor
    {node}
    {allNodes}
    {isLocal}
    {localNodeId}
    {roleSubtitle}
    {preferences}
    {isPhone}
    highlighted={highlightedField === "nodes.identity"}
    {canSaveToNode}
    {identitySyncNotice}
    {onReloadNodeSettings}
    {onSaveNodeIdentity}
  />

  <SettingsSection title="Состояние" testId="settings-node-state-card">
    <SettingsRow
      title={versionLabel ? `Версия · ${versionLabel}` : "Версия"}
      description={versionDetail}
      {isPhone}
    >
      {#snippet badge()}
        {#if updateAvail}
          <span
            aria-label="Доступно обновление"
            class="inline-block h-2 w-2 rounded-full bg-accent"
          ></span>
        {/if}
      {/snippet}
      {#snippet control()}
        {#if onOpenUpdates}
          <Button
            variant="ghost"
            size="sm"
            data-testid="settings-open-updates-btn"
            class="text-accent hover:text-accent"
            onclick={onOpenUpdates}
          >
            Центр обновлений →
          </Button>
        {/if}
      {/snippet}
      {#if updateError && !updateChecking}
        <div role="alert" class="text-xs text-status-danger">{updateError}</div>
      {/if}
    </SettingsRow>

    <SettingsRow
      title={isOnline ? "На связи" : "Не в сети"}
      description={outboundPeer?.hubUrl || roleText}
      {isPhone}
    >
      {#snippet badge()}
        <span
          aria-hidden="true"
          class="inline-block h-2 w-2 rounded-full {isOnline ? 'bg-status-online' : 'bg-text-faint'}"
        ></span>
      {/snippet}
      {#snippet control()}
        <div class="flex flex-wrap items-center gap-1.5">
          <Button
            variant="ghost"
            size="sm"
            data-testid="settings-copy-node-id-btn"
            onclick={() => void copyNodeId()}
          >
            <Icon name={copiedNodeId ? "copy-check" : "copy"} size={13} />
            <span>{copiedNodeId ? "Скопировано" : "Скопировать nodeId"}</span>
          </Button>
          {#if api && outboundPeer}
            <Button
              variant="danger"
              size="sm"
              data-testid="settings-node-disconnect-btn"
              onclick={() => {
                removeError = null;
                confirmRemove = "outbound";
              }}
            >
              Отключить узел
            </Button>
          {/if}
          {#if api && inboundPeer}
            <Button
              variant="danger"
              size="sm"
              data-testid="settings-node-revoke-btn"
              onclick={() => {
                removeError = null;
                confirmRemove = "inbound";
              }}
            >
              Отозвать доступ
            </Button>
          {/if}
        </div>
      {/snippet}

      {#if confirmRemove}
        <div
          data-testid="settings-node-remove-confirm"
          class="rounded-md border border-status-danger/35 bg-status-danger-soft/45 p-3 text-xs"
        >
          <div class="text-text-primary">
            {#if confirmRemove === "outbound"}
              Отключить исходящую связь с <strong>{preferences.getNodeDisplayName(node)}</strong>?
            {:else}
              Отозвать входящий доступ для <strong>{preferences.getNodeDisplayName(node)}</strong>?
            {/if}
          </div>
          {#if removeError}
            <div role="alert" class="mt-1.5 text-status-danger">{removeError}</div>
          {/if}
          <div class="mt-2.5 flex flex-wrap gap-2">
            <Button
              variant="danger"
              size="xs"
              disabled={removing}
              data-testid="settings-node-remove-confirm-btn"
              onclick={() => void executeRemove()}
            >
              {removing
                ? "Удаление…"
                : confirmRemove === "outbound"
                  ? "Подтвердить отключение"
                  : "Подтвердить отзыв"}
            </Button>
            <Button
              variant="secondary"
              size="xs"
              onclick={() => {
                confirmRemove = null;
                removeError = null;
              }}
            >
              Отмена
            </Button>
          </div>
        </div>
      {/if}
    </SettingsRow>
  </SettingsSection>

  {#if isSingleNode && api}
    <SettingsSection
      title="Другие машины"
      fieldId="nodes.connections"
      highlighted={highlightedField === "nodes.connections"}
      testId="settings-single-node-connect-card"
    >
      <SettingsRow
        title="Подключить ещё узел"
        description="Сервер или вторая машина: сессии на ней видны здесь же, рядом с локальными."
        {isPhone}
      >
        {#snippet control()}
          <Button
            variant="secondary"
            size="sm"
            data-testid="settings-single-node-connect-btn"
            onclick={() => (showConnectPanel = !showConnectPanel)}
          >
            Подключить узел
          </Button>
        {/snippet}
      </SettingsRow>
    </SettingsSection>

    {#if showConnectPanel}
      <PeerConnectPanel
        {api}
        {peersData}
        {localLabel}
        {isPhone}
        onConnected={onPeersChanged}
        onClose={() => (showConnectPanel = false)}
      />
    {/if}
  {/if}
</div>
