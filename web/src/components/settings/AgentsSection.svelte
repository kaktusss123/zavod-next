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
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import AgentsHarnessesCard from "./AgentsHarnessesCard.svelte";
  import NewSessionDefaultsCard from "./NewSessionDefaultsCard.svelte";
  import PropagateSettingsPopover from "./PropagateSettingsPopover.svelte";
  import type {
    NodeSettingsSliceId,
    PropagationNodeOutcome,
  } from "./remoteNodeSettings.svelte.js";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";
  import TriggerModelCard from "./TriggerModelCard.svelte";
  import type { ExternalLaunchSync, PendingResetPreview } from "./types.js";

  type HarnessLaunchSpec = Schemas["HarnessLaunchSpec"];
  type NodeHarnessLaunchResponse = Schemas["NodeHarnessLaunchConfigResponse"];
  type UpdateHarnessLaunchRequest = Schemas["UpdateHarnessLaunchConfigRequest"];
  type MCPAccessMode = "full" | "read_only" | "disabled";
  type SubagentWakeMode = "steer" | "queue";

  interface Props {
    node: NodeInfo | null;
    nodes: readonly NodeInfo[];
    isLocal: boolean;
    localNodeId?: string | null;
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
    onSaveMCP: (
      next: Schemas["MCPSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onSaveRuntime: (
      next: Schemas["NodeRuntimeSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onPropagateSlices?: (
      sourceNode: NodeInfo,
      targetNodeIds: readonly string[],
      slices: readonly NodeSettingsSliceId[],
    ) => Promise<readonly PropagationNodeOutcome[]>;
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
    isLocal,
    localNodeId = null,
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
    onRetryRemoteLoad,
    onRemoteSettingsUpdated,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onSaveRemoteSettings,
    onSaveNewSessionDefaults,
    onSaveTriggerModel,
    onSaveMCP,
    onSaveRuntime,
    onPropagateSlices,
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

  let savingMCP = $state(false);
  let mcpError = $state<string | null>(null);

  const isOnline = $derived(node?.state === "online");
  const supportsSettings = $derived(node?.supportsNodeSettings === true);
  const remoteReady = $derived(isLocal || remoteSettings !== null);
  const localReady = $derived(
    !isLocal ||
      !supportsSettings ||
      !isOnline ||
      (preferences.serverSyncLoaded && preferences.serverSyncNodeId === node?.nodeId) ||
      Boolean(preferences.serverSyncError),
  );
  const mcpReadOnly = $derived(
    !isOnline ||
      !supportsSettings ||
      savingMCP ||
      (!isLocal && (remoteLoading || !remoteReady)) ||
      (isLocal && (preferences.serverSyncConflict || !localReady)),
  );
  const canPropagate = $derived(
    Boolean(node && isOnline && supportsSettings && onPropagateSlices) &&
      (isLocal
        ? preferences.serverSyncLoaded &&
          preferences.serverSyncNodeId === node?.nodeId &&
          !preferences.serverSyncConflict
        : remoteSettings !== null && !remoteLoading),
  );
  const sessionModified = $derived(
    node && isLocal ? preferences.getModifiedFieldsForSection("session") : [],
  );
  const showingSessionReset = $derived(pendingReset?.target === "session");

  const effectiveMCP = $derived<Schemas["MCPSettings"] | undefined>(
    isLocal ? preferences.mcp : remoteSettings?.settings.mcp,
  );
  const currentMCPAccess = $derived<MCPAccessMode>(
    effectiveMCP?.accessMode ?? "full",
  );
  const currentWakeMode = $derived<SubagentWakeMode>(
    effectiveMCP?.subagentWakeMode ?? "steer",
  );

  const mcpAccessOptions: readonly SegmentedOption<MCPAccessMode>[] = [
    { value: "full", label: "Полный доступ", testId: "settings-mcp-access-full" },
    { value: "read_only", label: "Только чтение", testId: "settings-mcp-access-read-only" },
    { value: "disabled", label: "Выключено", testId: "settings-mcp-access-disabled" },
  ];

  const wakeModeOptions: readonly SegmentedOption<SubagentWakeMode>[] = [
    { value: "steer", label: "Вклинить сразу", testId: "settings-mcp-wake-steer" },
    { value: "queue", label: "Поставить в очередь", testId: "settings-mcp-wake-queue" },
  ];

  async function persistMCP(patch: Partial<Schemas["MCPSettings"]>): Promise<void> {
    if (mcpReadOnly) return;
    savingMCP = true;
    mcpError = null;
    try {
      const next: Schemas["MCPSettings"] = {
        accessMode: patch.accessMode ?? currentMCPAccess,
        subagentWakeMode: patch.subagentWakeMode ?? currentWakeMode,
      };
      const res = await onSaveMCP(next);
      if (!res.ok) {
        mcpError = res.error ?? "Не удалось сохранить настройки Zavod MCP.";
      }
    } finally {
      savingMCP = false;
    }
  }
</script>

<div class="space-y-6" data-testid="settings-section-agents">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div class="min-w-0 flex-1">
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
        Агенты
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
        {#if node}
          Настройки узла {nodeDisplayName}. Действуют во всех браузерах, подключённых к этому узлу.
        {:else}
          Новые сессии стартуют с этими настройками. Открытые сессии их не меняют.
        {/if}
      </p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if node && canPropagate && onPropagateSlices}
        <PropagateSettingsPopover
          sourceNode={node}
          {nodes}
          {localNodeId}
          {preferences}
          defaultSlices={[
            "agents_access",
            "agents_defaults",
            "agents_autorename",
            "agents_trigger_model",
            "agents_mcp",
          ]}
          {isPhone}
          onPropagate={onPropagateSlices}
        />
      {/if}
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
      {onSaveRuntime}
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

    <SettingsSection
      title="Zavod MCP и субагенты"
      fieldId="nodes.mcp"
      highlighted={highlightedField === "nodes.mcp"}
      testId="settings-mcp-card"
    >
      {#if mcpError}
        <div role="alert" class="bg-status-danger-soft/45 px-4 py-2.5 text-xs text-status-danger">
          {mcpError}
        </div>
      {/if}

      <SettingsRow
        title="Доступ к инструментам сессий (zavod mcp)"
        description="Полный доступ разрешает создание и управление субагентами, чтение — только просмотр узлов и сессий. Понижение прав действует сразу даже для запущенных сессий."
        stacked={true}
        {isPhone}
      >
        {#snippet control()}
          <SegmentedControl
            options={mcpAccessOptions}
            value={currentMCPAccess}
            ariaLabel="Доступ к инструментам Zavod MCP"
            testId="settings-mcp-access-mode"
            layout="equal"
            maxColumns={3}
            disabled={mcpReadOnly}
            {isPhone}
            onChange={(next) => void persistMCP({ accessMode: next })}
          />
        {/snippet}
      </SettingsRow>

      <SettingsRow
        title="Уведомления от субагентов во время хода"
        description="Как доставлять отчёт завершившегося субагента, когда родительский агент занят."
        stacked={true}
        {isPhone}
      >
        {#snippet control()}
          <SegmentedControl
            options={wakeModeOptions}
            value={currentWakeMode}
            ariaLabel="Доставка уведомлений от субагентов"
            testId="settings-mcp-wake-mode"
            layout="equal"
            maxColumns={2}
            disabled={mcpReadOnly}
            {isPhone}
            onChange={(next) => void persistMCP({ subagentWakeMode: next })}
          />
        {/snippet}
      </SettingsRow>
    </SettingsSection>
  {/if}
</div>
