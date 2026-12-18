<script lang="ts">
  import type { NodeInfo } from "../../gen/client.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import Devices from "../sidebar/Devices.svelte";
  import NodeScopeBar from "./NodeScopeBar.svelte";

  interface Props {
    node: NodeInfo | null;
    nodes: readonly NodeInfo[];
    selectedNodeId: string | null;
    localNodeId?: string | null;
    activeSessionNodeId?: string | null;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlightedField?: string | null;
    onSelectScopeNode: (nodeId: string) => void;
  }

  let {
    node,
    nodes,
    selectedNodeId,
    localNodeId = null,
    activeSessionNodeId = null,
    nodeDisplayName,
    preferences,
    isPhone = false,
    highlightedField = null,
    onSelectScopeNode,
  }: Props = $props();

  const isOnline = $derived(node?.state === "online");
  const highlighted = $derived(highlightedField === "nodes.devices");
</script>

<div class="space-y-6" data-testid="settings-section-devices">
  <div>
    <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
      Вход с устройств
    </h2>
    <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
      {#if node}
        Браузеры с доступом и вход с телефона по QR на узле {nodeDisplayName}. Для QR узлу нужен HTTPS-адрес.
      {:else}
        Браузеры с доступом и вход с телефона по QR. Для QR узлу нужен HTTPS-адрес.
      {/if}
    </p>
    <NodeScopeBar
      {nodes}
      {selectedNodeId}
      {activeSessionNodeId}
      {localNodeId}
      {preferences}
      {isPhone}
      forceShowWhenMissing={!node}
      onSelectNode={onSelectScopeNode}
    />
  </div>

  {#if !node}
    <div
      data-setting-field="nodes.devices"
      class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted"
    >
      Узел недоступен. Выберите другой узел выше.
    </div>
  {:else if !isOnline}
    <div
      role="status"
      data-setting-field="nodes.devices"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary {highlighted
        ? 'ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
        : ''}"
    >
      Узел сейчас не в сети — управление браузерами и QR-вход недоступны.
    </div>
  {:else}
    <div
      class={highlighted
        ? "rounded-xl ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas"
        : ""}
    >
      {#key node.nodeId}
        <Devices nodeId={node.nodeId} />
      {/key}
    </div>
  {/if}
</div>
