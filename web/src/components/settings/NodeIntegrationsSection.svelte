<script lang="ts">
  import type { NodeInfo, Schemas } from "../../gen/client.js";
  import type { AtlassianApi } from "../../lib/api.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import AtlassianSection from "../sidebar/AtlassianSection.svelte";
  import ForgeIntegrationsSection from "../sidebar/ForgeIntegrationsSection.svelte";
  import NodeScopeBar from "./NodeScopeBar.svelte";

  type AtlassianProduct = Schemas["AtlassianProduct"];
  type NodeForgeStatusResponse = Schemas["NodeForgeStatusResponse"];
  type UpdateForgeConfigRequest = Schemas["UpdateForgeConfigRequest"];
  type ForgeAuthLoginRequest = Schemas["ForgeAuthLoginRequest"];
  type ForgeAuthLogoutRequest = Schemas["ForgeAuthLogoutRequest"];

  interface Props {
    node: NodeInfo | null;
    nodes: readonly NodeInfo[];
    selectedNodeId: string | null;
    isLocal: boolean;
    localNodeId?: string | null;
    activeSessionNodeId?: string | null;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlightedField?: string | null;
    jiraLoginNodeId?: string | null;
    atlassian?: AtlassianApi;
    onSelectScopeNode: (nodeId: string) => void;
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
  }

  let {
    node,
    nodes,
    selectedNodeId,
    isLocal,
    localNodeId = null,
    activeSessionNodeId = null,
    nodeDisplayName,
    preferences,
    isPhone = false,
    highlightedField = null,
    jiraLoginNodeId = null,
    atlassian,
    onSelectScopeNode,
    onAtlassianChanged,
    onLoadForgeStatus,
    onSaveForgeConfig,
    onLoginForgeHost,
    onLogoutForgeHost,
  }: Props = $props();

  const isOnline = $derived(node?.state === "online");
</script>

<div class="space-y-6" data-testid="settings-section-integrations">
  <div>
    <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
      Интеграции
    </h2>
    <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
      {#if node}
        Трекеры через zavod mcp и CLI gh / glab на {nodeDisplayName}. Токены хранятся на узле зашифрованными.
      {:else}
        Трекеры через zavod mcp и CLI gh / glab.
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
      data-setting-field="nodes.atlassian"
      class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted"
    >
      Узел недоступен. Выберите другой узел выше.
    </div>
  {:else}
    {#if !isOnline}
      <div
        role="status"
        class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
      >
        Узел сейчас не в сети — подключения интеграций доступны только для просмотра.
      </div>
    {/if}

    {#if atlassian}
      {#key node.nodeId}
        <AtlassianSection
          api={atlassian}
          nodeId={node.nodeId}
          online={isOnline}
          remote={!isLocal}
          highlighted={highlightedField === "nodes.atlassian"}
          loginRequested={jiraLoginNodeId === node.nodeId}
          onConnectionChanged={onAtlassianChanged}
        />
      {/key}
    {/if}

    {#if onLoadForgeStatus}
      {#key node.nodeId}
        <ForgeIntegrationsSection
          nodeId={node.nodeId}
          {isOnline}
          highlighted={highlightedField === "nodes.forgeIntegrations"}
          onLoadStatus={onLoadForgeStatus}
          onSaveConfig={onSaveForgeConfig}
          onLoginHost={onLoginForgeHost}
          onLogoutHost={onLogoutForgeHost}
        />
      {/key}
    {/if}
  {/if}
</div>
