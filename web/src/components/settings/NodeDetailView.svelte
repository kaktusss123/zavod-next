<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo, Schemas } from "../../gen/client.js";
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
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";
  import Switch from "../ui/Switch.svelte";
  import NodeIdentityEditor from "./NodeIdentityEditor.svelte";
  import PeerConnectPanel from "./PeerConnectPanel.svelte";
  import PropagateSettingsPopover from "./PropagateSettingsPopover.svelte";
  import type {
    NodeSettingsSliceId,
    PropagationNodeOutcome,
  } from "./remoteNodeSettings.svelte.js";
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
    remoteSettings?: Schemas["NodeSettingsResponse"] | null;
    isPhone?: boolean;
    highlightedField?: string | null;
    canSaveToNode: boolean;
    identitySyncNotice?: string | null;
    onBackToList?: () => void;
    onOpenNodePage?: (
      nodeId: string,
      page: "agents" | "workspace" | "integrations",
    ) => void;
    onReloadNodeSettings?: () => Promise<void> | void;
    onSaveNodeIdentity: (next: {
      readonly displayName?: string;
      readonly icon?: NodeIconId | "";
      readonly color?: NodeColorId | "";
    }) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onSaveRuntime?: (
      next: Schemas["NodeRuntimeSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onSaveUpdates?: (
      next: Schemas["NodeUpdateSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onPropagateSlices?: (
      sourceNode: NodeInfo,
      targetNodeIds: readonly string[],
      slices: readonly NodeSettingsSliceId[],
    ) => Promise<readonly PropagationNodeOutcome[]>;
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
    remoteSettings = null,
    isPhone = false,
    highlightedField = null,
    canSaveToNode,
    identitySyncNotice = null,
    onBackToList,
    onOpenNodePage,
    onReloadNodeSettings,
    onSaveNodeIdentity,
    onSaveRuntime,
    onSaveUpdates,
    onPropagateSlices,
    onOpenUpdates,
    onPeersChanged,
  }: Props = $props();

  let copiedNodeId = $state(false);
  let showConnectPanel = $state(false);
  let confirmRemove = $state<"outbound" | "inbound" | null>(null);
  let removing = $state(false);
  let removeError = $state<string | null>(null);
  let savingRuntime = $state(false);
  let runtimeError = $state<string | null>(null);
  let savingUpdates = $state(false);
  let updatesPolicyError = $state<string | null>(null);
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
        savingRuntime = false;
        runtimeError = null;
        savingUpdates = false;
        updatesPolicyError = null;
        if (copyTimer !== null) {
          window.clearTimeout(copyTimer);
          copyTimer = null;
        }
      }
    });
  });

  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const updateStatus = $derived(updates?.statusByNode[node.nodeId]);
  const updateChecking = $derived(Boolean(updates?.checkingByNode[node.nodeId]));
  const channelSwitching = $derived(
    Boolean(updates?.switchingChannelByNode[node.nodeId]),
  );
  const updateBusy = $derived(Boolean(updates?.isBusy(updateStatus)));
  const updateAvail = $derived(
    isOnline && node.supportsUpdates === true && isUpdateAvailable(updateStatus),
  );
  const canSwitchChannel = $derived(
    isOnline &&
      node.supportsUpdates === true &&
      Boolean(updateStatus && updateStatus.channel !== "dev"),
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

  const effectiveRuntime = $derived<Schemas["NodeRuntimeSettings"] | undefined>(
    isLocal ? preferences.runtime : remoteSettings?.settings.runtime,
  );
  const effectiveUpdates = $derived<Schemas["NodeUpdateSettings"] | undefined>(
    isLocal ? preferences.updates : remoteSettings?.settings.updates,
  );
  const storageStats = $derived<Schemas["NodeStorageStats"] | undefined>(
    isLocal ? preferences.localNodeStorageStats : remoteSettings?.storageStats,
  );
  const effectiveDefaults = $derived<Schemas["NodeEffectiveDefaults"] | undefined>(
    isLocal ? preferences.localNodeEffectiveDefaults : remoteSettings?.effectiveDefaults,
  );

  const autoCheckEnabled = $derived(effectiveUpdates?.autoCheck ?? true);
  const autoResumeEnabled = $derived(effectiveUpdates?.autoResumeOnUpdate ?? true);

  const channelOptions: readonly SegmentedOption<"stable" | "edge">[] = [
    { value: "stable", label: "stable", testId: "settings-node-channel-stable" },
    { value: "edge", label: "edge", testId: "settings-node-channel-edge" },
  ];

  const idleSelectValue = $derived(
    effectiveRuntime?.harnessIdleTimeoutMinutes === undefined
      ? "default"
      : String(effectiveRuntime.harnessIdleTimeoutMinutes),
  );

  const idleOptions = $derived.by<readonly SelectMenuOption<string>[]>(() => {
    const defMin = effectiveDefaults?.harnessIdleTimeoutMinutes;
    const defLabel =
      defMin === undefined
        ? "По умолчанию узла"
        : defMin === 0
          ? "По умолчанию узла (не выгружать)"
          : `По умолчанию узла (${defMin} мин)`;
    const base: SelectMenuOption<string>[] = [
      { value: "default", label: defLabel },
      { value: "5", label: "5 мин" },
      { value: "15", label: "15 мин" },
      { value: "30", label: "30 мин" },
      { value: "60", label: "60 мин" },
      { value: "0", label: "Не выгружать" },
    ];
    const cur = effectiveRuntime?.harnessIdleTimeoutMinutes;
    if (cur !== undefined && !base.some((o) => o.value === String(cur))) {
      base.push({ value: String(cur), label: `${cur} мин` });
    }
    return base;
  });

  const coldArchiveSelectValue = $derived(
    effectiveRuntime?.coldArchiveAgeDays === undefined
      ? "default"
      : String(effectiveRuntime.coldArchiveAgeDays),
  );

  const coldArchiveOptions = $derived.by<readonly SelectMenuOption<string>[]>(() => {
    const defDays = effectiveDefaults?.coldArchiveAgeDays;
    const defLabel =
      defDays === undefined
        ? "По умолчанию узла"
        : defDays === 0
          ? "По умолчанию узла (не сжимать)"
          : `По умолчанию узла (${defDays} дн.)`;
    const base: SelectMenuOption<string>[] = [
      { value: "default", label: defLabel },
      { value: "7", label: "7 дней" },
      { value: "14", label: "14 дней" },
      { value: "30", label: "30 дней" },
      { value: "90", label: "90 дней" },
      { value: "0", label: "Не сжимать" },
    ];
    const cur = effectiveRuntime?.coldArchiveAgeDays;
    if (cur !== undefined && !base.some((o) => o.value === String(cur))) {
      base.push({ value: String(cur), label: `${cur} дн.` });
    }
    return base;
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

  function formatStorageBytes(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes < 0) return "0 Б";
    if (bytes < 1024) return `${Math.round(bytes)} Б`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} КБ`;
    if (bytes < 1024 * 1024 * 1024) {
      return `${(bytes / (1024 * 1024)).toFixed(1)} МБ`;
    }
    return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} ГБ`;
  }

  const storageSummaryText = $derived.by(() => {
    if (!storageStats) return null;
    const dbText = formatStorageBytes(storageStats.dbBytes);
    const freeText = formatStorageBytes(storageStats.freelistBytes);
    return `${dbText} · свободно ${freeText}`;
  });

  async function handleSaveRuntimePatch(
    patch: Partial<Schemas["NodeRuntimeSettings"]>,
  ): Promise<void> {
    if (!onSaveRuntime || !canSaveToNode || savingRuntime) return;
    savingRuntime = true;
    runtimeError = null;
    try {
      const next: Schemas["NodeRuntimeSettings"] = {
        ...(effectiveRuntime ?? {}),
        ...patch,
      };
      if ("harnessIdleTimeoutMinutes" in patch && patch.harnessIdleTimeoutMinutes === undefined) {
        delete next.harnessIdleTimeoutMinutes;
      }
      if ("coldArchiveAgeDays" in patch && patch.coldArchiveAgeDays === undefined) {
        delete next.coldArchiveAgeDays;
      }
      const res = await onSaveRuntime(next);
      if (!res.ok) {
        runtimeError = res.error ?? "Не удалось сохранить настройки ресурсов.";
      }
    } finally {
      savingRuntime = false;
    }
  }

  async function handleSaveUpdatesPatch(
    patch: Partial<Schemas["NodeUpdateSettings"]>,
  ): Promise<void> {
    if (!onSaveUpdates || !canSaveToNode || savingUpdates) return;
    savingUpdates = true;
    updatesPolicyError = null;
    try {
      const next: Schemas["NodeUpdateSettings"] = {
        ...(effectiveUpdates ?? {}),
        ...patch,
      };
      const res = await onSaveUpdates(next);
      if (!res.ok) {
        updatesPolicyError = res.error ?? "Не удалось сохранить политику обновлений.";
      }
    } finally {
      savingUpdates = false;
    }
  }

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
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-2">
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
    </div>

    {#if !isSingleNode && isOnline && supportsSettings && canSaveToNode && onPropagateSlices}
      <PropagateSettingsPopover
        sourceNode={node}
        nodes={allNodes}
        {localNodeId}
        {preferences}
        defaultSlices={["runtime_updates"]}
        {isPhone}
        onPropagate={onPropagateSlices}
      />
    {/if}
  </div>

  {#if !isOnline}
    <div
      role="status"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
    >
      Узел сейчас не в сети — имя, иконка, цвет и параметры узла недоступны для изменения.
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

  {#if allNodes.length >= 2 && onOpenNodePage}
    <div
      data-testid="settings-node-quick-jumps"
      class="flex flex-wrap items-center gap-1.5"
    >
      <span class="mr-1 text-xs text-text-muted">Разделы узла:</span>
      <Button
        variant="secondary"
        size="xs"
        data-testid="settings-node-jump-agents"
        onclick={() => onOpenNodePage(node.nodeId, "agents")}
      >
        <Icon name="bot" size={12} />
        <span>Агенты</span>
      </Button>
      <Button
        variant="secondary"
        size="xs"
        data-testid="settings-node-jump-workspace"
        onclick={() => onOpenNodePage(node.nodeId, "workspace")}
      >
        <Icon name="folder" size={12} />
        <span>Проекты и Git</span>
      </Button>
      <Button
        variant="secondary"
        size="xs"
        data-testid="settings-node-jump-integrations"
        onclick={() => onOpenNodePage(node.nodeId, "integrations")}
      >
        <Icon name="plug" size={12} />
        <span>Интеграции</span>
      </Button>
    </div>
  {/if}

  <SettingsSection
    title="Состояние и обновления"
    fieldId="nodes.updates"
    highlighted={highlightedField === "nodes.updates"}
    testId="settings-node-state-card"
  >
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

    {#if canSwitchChannel && updateStatus && updates}
      <SettingsRow
        title="Канал обновлений"
        description="Стабильные релизы (stable) или свежие сборки (edge)."
        {isPhone}
      >
        {#snippet control()}
          <SegmentedControl
            options={channelOptions}
            value={updateStatus.channel === "edge" ? "edge" : "stable"}
            ariaLabel="Канал обновлений узла"
            testId="settings-node-update-channel"
            disabled={channelSwitching || updateBusy || updateChecking}
            {isPhone}
            onChange={(next) => void updates.setChannel(node.nodeId, next)}
          />
        {/snippet}
      </SettingsRow>
    {/if}

    {#if supportsSettings && onSaveUpdates}
      {#if updatesPolicyError}
        <div role="alert" class="bg-status-danger-soft/45 px-4 py-2.5 text-xs text-status-danger">
          {updatesPolicyError}
        </div>
      {/if}

      <SettingsRow
        title="Фоновая проверка обновлений"
        description="Регулярно проверять наличие новых сборок на узле. Ручная проверка всегда доступна."
        {isPhone}
      >
        {#snippet control()}
          <Switch
            checked={autoCheckEnabled}
            ariaLabel="Фоновая проверка обновлений"
            testId="settings-updates-auto-check"
            disabled={!isOnline || !canSaveToNode || savingUpdates}
            {isPhone}
            onChange={(next) => void handleSaveUpdatesPatch({ autoCheck: next })}
          />
        {/snippet}
      </SettingsRow>

      <SettingsRow
        title="Автовозобновление ходов после обновления"
        description="После перезапуска бинаря автоматически продолжить ходы, остановленные для обновления."
        {isPhone}
      >
        {#snippet control()}
          <Switch
            checked={autoResumeEnabled}
            ariaLabel="Автовозобновление ходов после обновления"
            testId="settings-updates-auto-resume"
            disabled={!isOnline || !canSaveToNode || savingUpdates}
            {isPhone}
            onChange={(next) =>
              void handleSaveUpdatesPatch({ autoResumeOnUpdate: next })}
          />
        {/snippet}
      </SettingsRow>
    {/if}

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

  {#if supportsSettings && onSaveRuntime}
    <SettingsSection
      title="Ресурсы и хранилище"
      fieldId="nodes.runtime"
      highlighted={highlightedField === "nodes.runtime"}
      testId="settings-node-runtime-card"
    >
      {#if runtimeError}
        <div role="alert" class="bg-status-danger-soft/45 px-4 py-2.5 text-xs text-status-danger">
          {runtimeError}
        </div>
      {/if}

      <SettingsRow
        title="Выгрузка простаивающих агентов"
        description="Через сколько минут простоя завершать фоновый процесс CLI для освобождения памяти."
        {isPhone}
      >
        {#snippet control()}
          <SelectMenu
            options={idleOptions}
            value={idleSelectValue}
            ariaLabel="Таймаут выгрузки простаивающих процессов"
            testId="settings-runtime-idle-timeout"
            align="end"
            triggerClass="min-w-[12.5rem]"
            disabled={!isOnline || !canSaveToNode || savingRuntime}
            {isPhone}
            onChange={(val) =>
              void handleSaveRuntimePatch({
                harnessIdleTimeoutMinutes: val === "default" ? undefined : Number(val),
              })}
          />
        {/snippet}
      </SettingsRow>

      <SettingsRow
        title="Сжатие холодного архива"
        description="Через сколько дней после архивации сжимать историю диалога в SQLite."
        {isPhone}
      >
        {#snippet control()}
          <SelectMenu
            options={coldArchiveOptions}
            value={coldArchiveSelectValue}
            ariaLabel="Возраст архива для сжатия"
            testId="settings-runtime-cold-archive"
            align="end"
            triggerClass="min-w-[12.5rem]"
            disabled={!isOnline || !canSaveToNode || savingRuntime}
            {isPhone}
            onChange={(val) =>
              void handleSaveRuntimePatch({
                coldArchiveAgeDays: val === "default" ? undefined : Number(val),
              })}
          />
        {/snippet}
      </SettingsRow>

      {#if storageSummaryText}
        <SettingsRow
          title="База данных SQLite"
          description="Текущий размер файла истории и объём свободных страниц на этом узле."
          {isPhone}
        >
          {#snippet control()}
            <span
              data-testid="settings-node-storage-stats"
              class="font-mono text-xs tabular-nums text-text-secondary"
            >
              {storageSummaryText}
            </span>
          {/snippet}
        </SettingsRow>
      {/if}
    </SettingsSection>
  {/if}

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
