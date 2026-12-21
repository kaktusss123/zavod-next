<script lang="ts">
  import type { NodeInfo, Schemas, Session } from "../../gen/client.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import type {
    PreferencesStore,
    SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import AutoRenameSection from "../sidebar/AutoRenameSection.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import AgentsHarnessesCard from "./AgentsHarnessesCard.svelte";
  import NewSessionDefaultsCard from "./NewSessionDefaultsCard.svelte";
  import NodeScopeBar from "./NodeScopeBar.svelte";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
  import TriggerModelCard from "./TriggerModelCard.svelte";
  import type { ExternalLaunchSync, PendingResetPreview } from "./types.js";

  type HarnessLaunchSpec = Schemas["HarnessLaunchSpec"];
  type NodeHarnessLaunchResponse = Schemas["NodeHarnessLaunchConfigResponse"];
  type UpdateHarnessLaunchRequest = Schemas["UpdateHarnessLaunchConfigRequest"];

  interface Props {
    node: NodeInfo | null;
    nodes: readonly NodeInfo[];
    selectedNodeId: string | null;
    isLocal: boolean;
    localNodeId?: string | null;
    activeSessionNodeId?: string | null;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    session?: Session | null;
    sessionIsOnThisNode?: boolean;
    isPhone?: boolean;
    highlightedField?: string | null;
    agySharedApi?: AgySharedApi;
    onRestartAgy?: (nodeId: string, sessionId: string) => Promise<void> | void;
    remoteSettings: Schemas["NodeSettingsResponse"] | null;
    remoteLoading: boolean;
    remoteError: string | null;
    onSelectScopeNode: (nodeId: string) => void;
    onRetryRemoteLoad: () => void;
    onRemoteSettingsUpdated?: (
      nodeId: string,
      updated: Schemas["NodeSettingsResponse"] | null,
    ) => void;
    onLoadNodeSettings?: (nodeId: string) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveNodeSettings?: (
      nodeId: string,
      body: Schemas["UpdateNodeSettingsRequest"],
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveRemoteSettings: (
      updater: (current: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
    ) => Promise<boolean>;
    onSaveNewSessionDefaults: (
      next: Schemas["NewSessionDefaults"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onSaveTriggerModel: (
      next: Schemas["TriggerModel"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    pendingReset: PendingResetPreview | null;
    onRequestReset: (preview: PendingResetPreview) => void;
    onConfirmReset: () => void;
    onCancelReset: () => void;
    onNotifySingleChange: (title: string, detail: string, spec: SinglePreferenceUndoSpec) => void;
    onLoadHarnessLaunchConfig?: (nodeId: string) => Promise<NodeHarnessLaunchResponse>;
    onSaveHarnessLaunchConfig?: (
      nodeId: string,
      body: UpdateHarnessLaunchRequest,
    ) => Promise<NodeHarnessLaunchResponse>;
    onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
    externalLaunchSync?: ExternalLaunchSync | null;
    onLaunchSaved?: (info: {
      readonly nodeId: string;
      readonly harness: string;
      readonly previousHarnesses: Record<string, HarnessLaunchSpec>;
    }) => void;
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
    session = null,
    sessionIsOnThisNode = false,
    isPhone = false,
    highlightedField = null,
    agySharedApi,
    onRestartAgy,
    remoteSettings,
    remoteLoading,
    remoteError,
    onSelectScopeNode,
    onRetryRemoteLoad,
    onRemoteSettingsUpdated,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onSaveRemoteSettings,
    onSaveNewSessionDefaults,
    onSaveTriggerModel,
    pendingReset,
    onRequestReset,
    onConfirmReset,
    onCancelReset,
    onNotifySingleChange,
    onLoadHarnessLaunchConfig,
    onSaveHarnessLaunchConfig,
    onRefreshNodes,
    externalLaunchSync = null,
    onLaunchSaved,
  }: Props = $props();

  const isOnline = $derived(node?.state === "online");
  const supportsSettings = $derived(node?.supportsNodeSettings === true);
  const remoteReady = $derived(isLocal || remoteSettings !== null);
  const sessionModified = $derived(
    node && isLocal ? preferences.getModifiedFieldsForSection("session") : [],
  );
  const showingSessionReset = $derived(pendingReset?.target === "session");
</script>

<div class="space-y-6" data-testid="settings-section-agents">
  <div>
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0 flex-1">
        <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
          Агенты
        </h2>
        <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
          {#if node}
            Новые сессии на {nodeDisplayName} стартуют с этими настройками. Открытые сессии их не меняют.
          {:else}
            Новые сессии стартуют с этими настройками. Открытые сессии их не меняют.
          {/if}
        </p>
      </div>
      {#if node && isLocal && sessionModified.length > 0 && !showingSessionReset}
        <Button
          variant="ghost"
          size="sm"
          data-testid="settings-reset-session-btn"
          onclick={() => {
            const changes = preferences.getModifiedFieldsForSection("session");
            if (changes.length === 0) return;
            onRequestReset({
              sectionId: "session",
              target: "session",
              title: "Сбросить режимы и правила доступа?",
              changes,
            });
          }}
        >
          <Icon name="rotate-ccw" size={13} />
          <span>Сбросить</span>
        </Button>
      {/if}
    </div>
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
    <div class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted">
      {nodes.length > 0
        ? "Узел недоступен. Выберите другой узел выше."
        : "Нет доступных узлов для настройки агентов."}
    </div>
  {:else}
    {#if showingSessionReset && pendingReset}
      <SettingsResetPreview
        preview={pendingReset}
        onConfirm={onConfirmReset}
        onCancel={onCancelReset}
      />
    {/if}

    {#if !isOnline}
      <div
        role="status"
        data-testid="harness-launch-offline-notice"
        class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
      >
        Узел сейчас не в сети — настройки сред открыты только для просмотра.
      </div>
    {:else if !isLocal && !supportsSettings}
      <div
        role="status"
        class="rounded-lg border border-border-default bg-bg-surface px-3.5 py-2.5 text-xs text-text-secondary"
      >
        Эта версия узла не поддерживает серверные настройки сред. Обновите узел, чтобы редактировать их.
      </div>
    {:else if !isLocal && remoteError}
      <div
        role="alert"
        class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-danger/35 bg-status-danger-soft/50 px-3.5 py-2.5 text-xs text-status-danger"
      >
        <span>{remoteError}</span>
        <Button variant="secondary" size="xs" onclick={onRetryRemoteLoad}>
          Повторить
        </Button>
      </div>
    {:else if !isLocal && remoteLoading && !remoteReady}
      <div class="text-xs text-text-muted">Загрузка настроек узла…</div>
    {/if}

    <AgentsHarnessesCard
      {node}
      {isLocal}
      {nodeDisplayName}
      {preferences}
      {session}
      {sessionIsOnThisNode}
      {isPhone}
      {highlightedField}
      {agySharedApi}
      {onRestartAgy}
      {remoteSettings}
      {remoteLoading}
      {onSaveRemoteSettings}
      {onNotifySingleChange}
      {onLoadHarnessLaunchConfig}
      {onSaveHarnessLaunchConfig}
      {onRefreshNodes}
      {externalLaunchSync}
      {onLaunchSaved}
    />

    <NewSessionDefaultsCard
      {node}
      {isLocal}
      {preferences}
      {isPhone}
      highlighted={highlightedField === "nodes.newSessionDefaults"}
      {remoteSettings}
      {remoteLoading}
      {remoteError}
      onSaveDefaults={onSaveNewSessionDefaults}
      {onRefreshNodes}
    />

    {#key node.nodeId}
      <AutoRenameSection
        {node}
        {isLocal}
        {preferences}
        {isPhone}
        highlighted={highlightedField === "nodes.autoRename"}
        externalRemoteSettings={isLocal ? undefined : remoteSettings}
        externalRemoteLoading={!isLocal && remoteLoading}
        externalRemoteError={!isLocal ? remoteError : null}
        onReloadRemoteSettings={!isLocal ? onRetryRemoteLoad : undefined}
        {onRemoteSettingsUpdated}
        {onLoadNodeSettings}
        {onSaveNodeSettings}
        {onRefreshNodes}
      />
    {/key}

    <TriggerModelCard
      {node}
      {isLocal}
      {preferences}
      {isPhone}
      highlighted={highlightedField === "nodes.triggerModel"}
      {remoteSettings}
      {remoteLoading}
      {remoteError}
      {onSaveTriggerModel}
      {onRefreshNodes}
    />
  {/if}
</div>
