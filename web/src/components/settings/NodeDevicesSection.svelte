<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo, Schemas } from "../../gen/client.js";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import {
    defaultNodeIcon,
    getNodeIconLabel,
    NODE_ICON_OPTIONS,
    normalizeNodeIconId,
    resolveNodeIcon,
    type NodeIconId,
  } from "../../lib/nodeIcons.js";
  import {
    formatBuildLabel,
    formatChannelLabel,
    formatNodeUpdateSummary,
    formatUpdateCheckTime,
    isUpdateBusy,
  } from "../../lib/updates.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import AutoRenameSection from "../sidebar/AutoRenameSection.svelte";
  import Devices from "../sidebar/Devices.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
    localNodeId?: string | null;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    isPhone?: boolean;
    aboutOpen?: boolean;
    highlightedField?: string | null;
    updates?: UpdatesStore;
    externalRemoteSettings?: Schemas["NodeSettingsResponse"] | null;
    externalRemoteLoading?: boolean;
    externalRemoteError?: string | null;
    onRemoteSettingsUpdated?: (
      nodeId: string,
      updated: Schemas["NodeSettingsResponse"] | null,
    ) => void;
    onLoadNodeSettings?: (nodeId: string) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveNodeSettings?: (
      nodeId: string,
      body: Schemas["UpdateNodeSettingsRequest"],
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    canSaveToNode: boolean;
    identitySyncNotice?: string | null;
    onReloadNodeSettings?: () => Promise<void> | void;
    onSaveNodeIdentity: (next: {
      readonly displayName?: string;
      readonly icon?: NodeIconId | "";
    }) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
    onOpenUpdatesSection: () => void;
  }

  let {
    node,
    isLocal,
    localNodeId = null,
    nodeDisplayName,
    preferences,
    isPhone = false,
    aboutOpen = $bindable(false),
    highlightedField = null,
    updates,
    externalRemoteSettings,
    externalRemoteLoading = false,
    externalRemoteError = null,
    onRemoteSettingsUpdated,
    onLoadNodeSettings,
    onSaveNodeSettings,
    canSaveToNode,
    identitySyncNotice = null,
    onReloadNodeSettings,
    onSaveNodeIdentity,
    onRefreshNodes,
    onOpenUpdatesSection,
  }: Props = $props();

  let confirmedDisplayName = $state<string | null>(null);
  let confirmedIcon = $state<NodeIconId | "" | null>(null);
  let nameDraft = $state("");
  let savingIdentity = $state(false);
  let identityError = $state<string | null>(null);
  let identitySavedNote = $state<string | null>(null);
  let copiedKey = $state<string | null>(null);
  let refreshingNode = $state(false);

  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const identityReadOnly = $derived(!isOnline || !supportsSettings || !canSaveToNode);
  const defIcon = $derived(defaultNodeIcon(node.platform, isLocal));
  const savedIcon = $derived<NodeIconId | "">(
    confirmedIcon !== null ? confirmedIcon : normalizeNodeIconId(node.icon),
  );
  const activeIcon = $derived<NodeIconId>(
    savedIcon || resolveNodeIcon({ ...node, icon: undefined }, localNodeId),
  );
  const isCustomIcon = $derived(Boolean(savedIcon && savedIcon !== defIcon));

  let lastNodeId = "";
  let lastPropDisplayName = "";
  let lastPropIcon = "";
  let identitySaveSeq = 0;

  $effect(() => {
    const currentId = node.nodeId;
    const currentDisplay = node.displayName?.trim() || "";
    const propIcon = node.icon ?? "";
    untrack(() => {
      if (currentId !== lastNodeId) {
        lastNodeId = currentId;
        lastPropDisplayName = currentDisplay;
        lastPropIcon = propIcon;
        identitySaveSeq += 1;
        confirmedDisplayName = null;
        confirmedIcon = null;
        nameDraft = currentDisplay;
        savingIdentity = false;
        identityError = null;
        identitySavedNote = null;
        return;
      }
      if (currentDisplay !== lastPropDisplayName) {
        const wasDirty =
          nameDraft.trim() !==
          (confirmedDisplayName !== null ? confirmedDisplayName : lastPropDisplayName);
        lastPropDisplayName = currentDisplay;
        confirmedDisplayName = null;
        if (!wasDirty) {
          nameDraft = currentDisplay;
        }
      }
      if (propIcon !== lastPropIcon) {
        lastPropIcon = propIcon;
        confirmedIcon = null;
      }
    });
  });

  const savedCustomName = $derived(
    confirmedDisplayName !== null ? confirmedDisplayName : (node.displayName?.trim() || ""),
  );
  const nameDirty = $derived(nameDraft.trim() !== savedCustomName);

  const updateStatus = $derived(updates?.statusByNode[node.nodeId]);
  const updateChecking = $derived(Boolean(updates?.checkingByNode[node.nodeId]));
  const updateBusy = $derived(isUpdateBusy(updateStatus));
  const updateError = $derived(
    updates?.errorByNode[node.nodeId] || updateStatus?.lastError || null,
  );
  const updateSummary = $derived(
    formatNodeUpdateSummary(updateStatus, isOnline, updateChecking),
  );

  async function saveIdentityPatch(patch: {
    readonly displayName?: string;
    readonly icon?: NodeIconId | "";
  }): Promise<void> {
    if (identityReadOnly || savingIdentity) return;
    const targetNodeId = node.nodeId;
    const seq = ++identitySaveSeq;
    savingIdentity = true;
    identityError = null;
    identitySavedNote = null;
    try {
      const normalizedPatch = {
        ...(patch.displayName !== undefined
          ? { displayName: patch.displayName.trim() }
          : {}),
        ...(patch.icon !== undefined ? { icon: patch.icon } : {}),
      };
      const res = await onSaveNodeIdentity(normalizedPatch);
      if (seq !== identitySaveSeq || targetNodeId !== node.nodeId) return;
      if (!res.ok) {
        identityError = res.error ?? "Не удалось сохранить имя и иконку узла.";
      } else {
        if (normalizedPatch.displayName !== undefined) {
          confirmedDisplayName = normalizedPatch.displayName;
          nameDraft = normalizedPatch.displayName;
        }
        if (normalizedPatch.icon !== undefined) {
          confirmedIcon = normalizedPatch.icon;
        }
        identitySavedNote = "Сохранено на узле.";
      }
    } finally {
      if (seq === identitySaveSeq && targetNodeId === node.nodeId) {
        savingIdentity = false;
      }
    }
  }

  function handleNameSubmit(event: SubmitEvent): void {
    event.preventDefault();
    void saveIdentityPatch({ displayName: nameDraft });
  }

  function handlePickIcon(nextId: NodeIconId): void {
    if (identityReadOnly || savingIdentity) return;
    const stored: NodeIconId | "" = nextId === defIcon ? "" : nextId;
    if (stored === savedIcon) return;
    void saveIdentityPatch({ icon: stored });
  }

  function handleIconKeydown(event: KeyboardEvent, idx: number): void {
    if (identityReadOnly) return;
    const count = NODE_ICON_OPTIONS.length;
    let nextIdx: number | null = null;
    if (event.key === "ArrowRight" || event.key === "ArrowDown") {
      nextIdx = (idx + 1) % count;
    } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
      nextIdx = (idx - 1 + count) % count;
    } else if (event.key === "Home") {
      nextIdx = 0;
    } else if (event.key === "End") {
      nextIdx = count - 1;
    }
    if (nextIdx === null) return;
    event.preventDefault();
    const target = NODE_ICON_OPTIONS[nextIdx];
    if (!target) return;
    handlePickIcon(target.id);
    const group = (event.currentTarget as HTMLElement | null)?.closest('[role="radiogroup"]');
    group?.querySelectorAll<HTMLButtonElement>('[role="radio"]')?.[nextIdx]?.focus();
  }

  async function copyValue(key: string, value: string): Promise<void> {
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(value);
        copiedKey = key;
        window.setTimeout(() => {
          if (copiedKey === key) copiedKey = null;
        }, 1500);
      }
    } catch {
      // Clipboard unavailable in restricted context
    }
  }

  async function handleRefreshNode(): Promise<void> {
    if (!onRefreshNodes || refreshingNode) return;
    refreshingNode = true;
    try {
      await onRefreshNodes({ refresh: true });
    } finally {
      refreshingNode = false;
    }
  }
</script>

<div class="space-y-6" data-testid="settings-section-devices">
  <div>
    <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
      Узел <span class="font-normal text-text-faint">/</span> {nodeDisplayName}
    </h2>
    <p class="mt-1 text-[0.8125rem] text-text-muted">
      Имя и иконка узла, автопереименование сессий, подключённые браузеры и технические сведения.
    </p>
  </div>

  {#if !isOnline}
    <div
      role="status"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
    >
      Узел сейчас не в сети — настройки узла, имя, иконка и QR-вход недоступны для изменения.
    </div>
  {/if}

  <section
    id="zvs-node-identity"
    data-testid="settings-node-identity-section"
    class="space-y-2.5 {highlightedField === 'nodes.identity'
      ? 'rounded-lg ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
      : ''}"
  >
    <div>
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">
        Имя и иконка узла
      </h3>
      <p class="mt-0.5 text-xs text-text-muted">
        Хранятся на узле {nodeDisplayName} и отображаются во всех подключённых браузерах.
      </p>
    </div>

    <div class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-bg-surface">
      <form onsubmit={handleNameSubmit} class="space-y-2.5 px-4 py-3.5">
        <div class="flex items-center justify-between gap-2">
          <label
            for="zvs-node-alias"
            class="text-xs font-medium text-text-secondary"
          >
            Имя узла
          </label>
          {#if savedCustomName && !identityReadOnly}
            <button
              type="button"
              disabled={savingIdentity}
              aria-label="Вернуть исходное имя узла"
              title="Вернуть исходное имя ({node.name})"
              onclick={() => {
                nameDraft = "";
                void saveIdentityPatch({ displayName: "" });
              }}
              class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-2'
                : 'h-6 w-6'}"
            >
              <Icon name="rotate-ccw" size={12} />
            </button>
          {/if}
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <span
            aria-hidden="true"
            class="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-md border border-border-default bg-bg-field text-text-primary {isPhone
              ? 'h-[44px] w-[44px]'
              : ''}"
          >
            <NodeIcon icon={activeIcon} size={17} dim={!isOnline} />
          </span>
          <input
            id="zvs-node-alias"
            type="text"
            maxlength="80"
            bind:value={nameDraft}
            disabled={identityReadOnly || savingIdentity}
            data-testid="settings-node-name-input"
            placeholder={node.name}
            class="min-w-[10rem] flex-1 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 text-[0.8125rem] text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
              ? 'min-h-[44px] text-base'
              : 'h-9'}"
          />
          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={identityReadOnly || savingIdentity || !nameDirty}
            data-testid="settings-node-name-save-btn"
          >
            {savingIdentity ? "Сохранение…" : "Сохранить"}
          </Button>
        </div>
      </form>

      <div class="space-y-3 px-4 py-3.5">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-medium text-text-secondary">
            Иконка узла · {isCustomIcon
              ? getNodeIconLabel(activeIcon)
              : `по платформе (${getNodeIconLabel(defIcon)})`}
          </span>
          {#if isCustomIcon && !identityReadOnly}
            <button
              type="button"
              disabled={savingIdentity}
              aria-label="Вернуть иконку по платформе"
              title="Вернуть иконку по платформе"
              data-testid="settings-node-icon-reset-btn"
              onclick={() => void saveIdentityPatch({ icon: "" })}
              class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-2'
                : 'h-6 w-6'}"
            >
              <Icon name="rotate-ccw" size={12} />
            </button>
          {/if}
        </div>

        <div
          role="radiogroup"
          aria-label="Иконка узла {nodeDisplayName}"
          aria-busy={savingIdentity}
          class="grid gap-1.5 {isPhone ? 'grid-cols-2' : 'grid-cols-5'}"
        >
          {#each NODE_ICON_OPTIONS as opt, idx (opt.id)}
            {@const selected = opt.id === activeIcon}
            {@const isDef = opt.id === defIcon}
            <button
              type="button"
              role="radio"
              aria-checked={selected}
              tabindex={selected ? 0 : -1}
              disabled={identityReadOnly}
              data-testid="settings-node-icon-{opt.id}"
              title={`${opt.label}${isDef ? " (по умолчанию)" : ""}`}
              onclick={() => handlePickIcon(opt.id)}
              onkeydown={(e) => handleIconKeydown(e, idx)}
              class="relative flex items-center rounded-md border transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed {isPhone
                ? 'min-h-[44px] flex-row justify-start gap-2 px-2.5 py-2 pr-7 text-left'
                : 'min-h-[3.375rem] flex-col justify-center gap-1 px-1.5 py-2 text-center'} {selected
                ? 'border-card-active-border bg-bg-elevated font-medium text-text-primary shadow-[inset_0_0_0_1px_rgba(184,186,182,0.2)] disabled:opacity-80'
                : 'border-border-subtle bg-bg-field text-text-secondary hover:border-border-default hover:bg-bg-hover hover:text-text-primary disabled:opacity-45'}"
            >
              {#if selected}
                <span
                  aria-hidden="true"
                  class="pointer-events-none absolute text-text-primary {isPhone
                    ? 'top-1/2 right-2 -translate-y-1/2'
                    : 'top-1 right-1'}"
                >
                  <Icon name="check" size={11} />
                </span>
              {/if}
              <NodeIcon icon={opt.id} size={17} />
              <span class="max-w-full truncate text-[0.6875rem] leading-tight">
                {opt.label}
              </span>
            </button>
          {/each}
        </div>

        <p class="text-xs text-text-muted">
          По умолчанию используются исходное имя машины (<code class="font-mono text-text-secondary">{node.name}</code>) и иконка по платформе ({node.platform || "ОС"}); <code class="font-mono text-text-secondary">nodeId</code> и место выполнения задач не меняются.
        </p>

        {#if identityError || identitySyncNotice}
          <div
            role={identityError ? "alert" : "status"}
            class="flex flex-wrap items-center justify-between gap-2 text-xs {identityError
              ? 'text-status-danger'
              : 'text-text-muted'}"
          >
            <span>{identityError ?? identitySyncNotice}</span>
            {#if onReloadNodeSettings && (identityError || !canSaveToNode)}
              <Button
                variant="secondary"
                size="xs"
                data-testid="settings-node-identity-reload-btn"
                onclick={() => {
                  identityError = null;
                  void onReloadNodeSettings();
                }}
              >
                Обновить настройки
              </Button>
            {/if}
          </div>
        {:else if identitySavedNote}
          <div role="status" class="text-xs text-status-online">{identitySavedNote}</div>
        {/if}
      </div>
    </div>
  </section>

  {#key node.nodeId}
    <AutoRenameSection
      {node}
      {isLocal}
      {preferences}
      {isPhone}
      highlighted={highlightedField === "nodes.autoRename"}
      {externalRemoteSettings}
      {externalRemoteLoading}
      {externalRemoteError}
      onReloadRemoteSettings={!isLocal ? onReloadNodeSettings : undefined}
      {onRemoteSettingsUpdated}
      {onLoadNodeSettings}
      {onSaveNodeSettings}
      {onRefreshNodes}
    />
  {/key}

  {#if isOnline}
    <section class="space-y-2.5">
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">
        Браузеры и QR-вход
      </h3>
      {#key node.nodeId}
        <Devices nodeId={node.nodeId} />
      {/key}
    </section>
  {/if}

  {#if updates}
    <section
      data-testid="settings-node-updates-card"
      class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-3.5"
    >
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="min-w-0 flex-1 space-y-1">
          <div class="flex flex-wrap items-center gap-2">
            <span class="text-[0.8125rem] font-medium text-text-primary">Обновления</span>
            {#if updateStatus}
              <Badge tone="neutral" mono>{formatChannelLabel(updateStatus.channel)}</Badge>
              <span class="font-mono text-xs text-text-muted">
                {formatBuildLabel(updateStatus.current)}
              </span>
            {/if}
          </div>
          <div class="text-xs text-text-muted">
            {updateSummary}
            {#if updateStatus?.lastCheckedAt}
              · проверено {formatUpdateCheckTime(updateStatus.lastCheckedAt)}
            {/if}
          </div>
          {#if updateError}
            <div role="alert" class="text-xs text-status-danger">{updateError}</div>
          {/if}
        </div>
        <div class="flex shrink-0 flex-wrap items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            disabled={!isOnline || node.supportsUpdates !== true || updateChecking || updateBusy}
            data-testid="settings-check-updates-btn"
            onclick={() => void updates.checkNode(node.nodeId)}
          >
            {updateChecking ? "Проверка…" : "Проверить"}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            data-testid="settings-open-updates-btn"
            onclick={onOpenUpdatesSection}
          >
            Открыть обновления →
          </Button>
        </div>
      </div>
    </section>
  {/if}

  <section id="zvs-about-node" class="overflow-hidden rounded-lg border border-border-subtle bg-bg-surface">
    <button
      type="button"
      aria-expanded={aboutOpen}
      data-testid="settings-about-node-toggle"
      onclick={() => (aboutOpen = !aboutOpen)}
      class="flex w-full items-center justify-between gap-2 px-4 py-3 text-left text-[0.8125rem] font-medium text-text-primary transition-colors hover:bg-bg-hover focus-visible:!-outline-offset-2 cursor-pointer {isPhone
        ? 'min-h-[44px]'
        : ''}"
    >
      <span class="flex items-center gap-2">
        <Icon
          name={aboutOpen ? "chevron-down" : "chevron-right"}
          size={13}
          class="text-text-muted"
        />
        <span>Об узле</span>
      </span>
      <span class="font-mono text-xs text-text-muted">
        {node.platform || node.nodeId.slice(0, 8)}
      </span>
    </button>

    {#if aboutOpen}
      <div class="divide-y divide-border-subtle border-t border-border-subtle px-4 text-xs">
        <div class="flex items-center justify-between gap-3 py-2.5">
          <span class="text-text-muted">Исходное имя</span>
          <span class="truncate font-mono text-text-primary">{node.name}</span>
        </div>
        <div class="flex items-center justify-between gap-3 py-2.5">
          <span class="text-text-muted">Связь</span>
          <div class="flex items-center gap-2">
            <Badge tone={isOnline ? "online" : "warning"}>
              {isOnline ? "На связи" : "Не в сети"}
            </Badge>
            {#if onRefreshNodes}
              <Button
                variant="ghost"
                size="xs"
                disabled={refreshingNode}
                onclick={() => void handleRefreshNode()}
              >
                <Icon name="refresh-cw" size={12} class={refreshingNode ? "animate-spin" : ""} />
                <span>Обновить</span>
              </Button>
            {/if}
          </div>
        </div>
        <div class="flex items-center justify-between gap-3 py-2.5">
          <span class="text-text-muted">nodeId</span>
          <div class="flex min-w-0 items-center gap-1.5">
            <span class="truncate font-mono text-text-secondary">{node.nodeId}</span>
            <button
              type="button"
              aria-label="Копировать nodeId"
              onclick={() => void copyValue("nodeId", node.nodeId)}
              class="inline-flex shrink-0 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11 -mr-2'
                : 'h-6 w-6'}"
            >
              <Icon name={copiedKey === "nodeId" ? "copy-check" : "copy"} size={12} />
            </button>
          </div>
        </div>
        {#if node.nodeEpoch}
          <div class="flex items-center justify-between gap-3 py-2.5">
            <span class="text-text-muted">nodeEpoch</span>
            <div class="flex min-w-0 items-center gap-1.5">
              <span class="truncate font-mono text-text-secondary">{node.nodeEpoch}</span>
              <button
                type="button"
                aria-label="Копировать nodeEpoch"
                onclick={() => void copyValue("nodeEpoch", node.nodeEpoch ?? "")}
                class="inline-flex shrink-0 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'h-11 w-11 -mr-2'
                  : 'h-6 w-6'}"
              >
                <Icon name={copiedKey === "nodeEpoch" ? "copy-check" : "copy"} size={12} />
              </button>
            </div>
          </div>
        {/if}
        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
          <span class="text-text-muted">Среды</span>
          <div class="flex flex-wrap gap-1.5">
            {#each node.capabilities ?? [] as cap (cap.harness)}
              {@const notice = harnessNotice(cap)}
              <Badge tone={cap.availability === "ready" ? "neutral" : "warning"}>
                <ExecutorIcon harness={cap.harness} size={12} />
                <span>{cap.harness}</span>
                {#if notice}
                  <span class="text-status-warning">· !</span>
                {/if}
              </Badge>
            {/each}
          </div>
        </div>
      </div>
    {/if}
  </section>
</div>
