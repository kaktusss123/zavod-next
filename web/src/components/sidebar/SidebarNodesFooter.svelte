<script lang="ts">
  import type { NodeCursor, NodeInfo } from "../../gen/client.js";
  import { formatNodesConnectionDetail } from "../../lib/nodeDiagnostics.js";
  import type { WSConnectionStatus } from "../../stores/ws.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    wsStatus: WSConnectionStatus;
    nodes: readonly NodeInfo[];
    localNodeId: string | null;
    shellCursor: Readonly<Record<string, NodeCursor>>;
    offlineNodeCount: number;
    isPhone?: boolean;
    onOpenPeers?: (triggerEl?: HTMLElement | null) => void;
    onOpenSettings?: (triggerEl?: HTMLElement | null) => void;
    peersButtonEl?: HTMLButtonElement | null;
    settingsButtonEl?: HTMLButtonElement | null;
  }

  let {
    wsStatus,
    nodes,
    localNodeId,
    shellCursor,
    offlineNodeCount,
    isPhone = false,
    onOpenPeers,
    onOpenSettings,
    peersButtonEl = $bindable(null),
    settingsButtonEl = $bindable(null),
  }: Props = $props();

  const wsDiagText = $derived(
    formatNodesConnectionDetail({
      wsStatus,
      nodes,
      localNodeId,
      shellCursor,
      offlineNodeCount,
    }),
  );
</script>

<div
  data-testid="sidebar-nodes-footer"
  class="zavod-sidebar-footer shrink-0 space-y-0.5 border-t border-border-subtle px-2 py-1.5"
>
  {#if onOpenSettings}
    <button
      bind:this={settingsButtonEl}
      type="button"
      onclick={(e) => onOpenSettings(e.currentTarget)}
      aria-label="Настройки"
      data-testid="sidebar-settings-btn"
      class="flex w-full items-center gap-2 rounded-md px-1.5 text-left text-[0.8125rem] leading-[1.25rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
        ? 'min-h-[44px] py-2'
        : 'h-8 py-1'}"
    >
      <Icon name="settings" size={14} class="shrink-0 text-text-muted" />
      <span class="truncate">Настройки</span>
    </button>
  {/if}
  {#snippet statusBadge()}
    <span
      data-testid="ws-status-badge"
      class="inline-flex shrink-0 items-center gap-1.5 text-[0.6875rem] font-medium whitespace-nowrap {wsStatus === 'connected'
        ? offlineNodeCount > 0
          ? 'text-status-warning'
          : 'text-text-muted'
        : wsStatus === 'reconnecting' || wsStatus === 'connecting'
          ? 'text-status-warning'
          : 'text-status-danger'}"
    >
      {#if wsStatus === "connected"}
        <span
          class="h-1.5 w-1.5 rounded-full {offlineNodeCount > 0
            ? 'bg-status-warning'
            : 'bg-status-online'}"
        ></span>
        {offlineNodeCount > 0 ? `нет связи: ${offlineNodeCount}` : "в сети"}
      {:else if wsStatus === "reconnecting" || wsStatus === "connecting"}
        <Icon name="wifi" size={11} class="animate-pulse" />
        связь...
      {:else}
        <Icon name="wifi-off" size={11} />
        нет связи
      {/if}
    </span>
  {/snippet}

  {#if onOpenPeers}
    <Tooltip text="Узлы и подключение" detail={wsDiagText} placement="top" class="w-full">
      <button
        bind:this={peersButtonEl}
        type="button"
        onclick={(e) => onOpenPeers(e.currentTarget)}
        aria-label="Nodes and peers"
        data-testid="sidebar-peers-btn"
        class="flex w-full items-center justify-between gap-2 rounded-md px-1.5 text-left text-[0.8125rem] leading-[1.25rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'min-h-[44px] py-2'
          : 'h-8 py-1'}"
      >
        <span class="flex min-w-0 items-center gap-2">
          <Icon name="network" size={14} class="shrink-0 text-text-muted" />
          <span class="truncate">Узлы</span>
        </span>
        {@render statusBadge()}
      </button>
    </Tooltip>
  {:else}
    <Tooltip text="Состояние соединения" detail={wsDiagText} placement="top" class="w-full">
      <div
        class="flex w-full items-center justify-between gap-2 rounded-md px-1.5 text-[0.8125rem] leading-[1.25rem] text-text-secondary {isPhone
          ? 'min-h-[44px] py-2'
          : 'py-1'}"
      >
        <span class="flex min-w-0 items-center gap-2">
          <Icon name="network" size={14} class="shrink-0 text-text-muted" />
          <span class="truncate">Узлы</span>
        </span>
        {@render statusBadge()}
      </div>
    </Tooltip>
  {/if}
</div>

<style>
  @media (max-height: 500px) {
    .zavod-sidebar-footer {
      padding-top: 0px;
      padding-bottom: 0px;
    }
  }
</style>
