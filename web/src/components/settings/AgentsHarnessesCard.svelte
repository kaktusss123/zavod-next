<script lang="ts">
  import { untrack } from "svelte";
  import type { Capabilities, NodeInfo, Schemas, Session } from "../../gen/client.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import {
    getPermissionModeMeta,
    pickDefaultPermissionMode,
  } from "../../lib/permissionModes.js";
  import {
    normalizePermissionRulesRecord,
    type HarnessPermissionRules,
    type PreferencesStore,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import {
    buildOrderedHarnessIds,
    extractLegacyAgyRules,
    withAddedRemoteRule,
    withRemovedRemoteRule,
    withUpdatedRemoteMode,
  } from "./agentsHelpers.js";
  import { HarnessLaunchController } from "./harnessLaunch.svelte.js";
  import HarnessLaunchEditor from "./HarnessLaunchEditor.svelte";
  import HarnessRow from "./HarnessRow.svelte";
  import HarnessRulesEditor from "./HarnessRulesEditor.svelte";
  import { getDenyOnlyModeInfo } from "./routes.js";
  import SettingsSection from "./SettingsSection.svelte";
  import type { ExternalLaunchSync } from "./types.js";
  import Switch from "../ui/Switch.svelte";

  type HarnessLaunchSpec = Schemas["HarnessLaunchSpec"];
  type NodeHarnessLaunchResponse = Schemas["NodeHarnessLaunchConfigResponse"];
  type UpdateHarnessLaunchRequest = Schemas["UpdateHarnessLaunchConfigRequest"];

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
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
    onSaveRemoteSettings: (
      updater: (current: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
    ) => Promise<boolean>;
    onSaveRuntime?: (
      next: Schemas["NodeRuntimeSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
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
    isLocal,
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
    onSaveRemoteSettings,
    onSaveRuntime,
    onNotifySingleChange,
    onLoadHarnessLaunchConfig,
    onSaveHarnessLaunchConfig,
    onRefreshNodes,
    externalLaunchSync = null,
    onLaunchSaved,
  }: Props = $props();

  const nodeId = $derived(node.nodeId);
  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const remoteReady = $derived(isLocal || remoteSettings !== null);
  const localReady = $derived(
    !isLocal ||
      !supportsSettings ||
      !isOnline ||
      (preferences.serverSyncLoaded && preferences.serverSyncNodeId === nodeId) ||
      Boolean(preferences.serverSyncError),
  );

  let expandedHarness = $state<string | null>(null);
  let pendingElevatedMode = $state<{ readonly harness: string; readonly mode: string } | null>(
    null,
  );
  let savingRemote = $state(false);
  let savingCodexShare = $state(false);
  let codexShareError = $state<string | null>(null);
  let remoteSaveSeq = 0;
  let showRestartAgyPrompt = $state(false);
  let restartingAgy = $state(false);
  let lastInitNodeId = "";

  const launch = new HarnessLaunchController({
    getNodeId: () => nodeId,
    isOnline: () => isOnline,
    getExpandedHarness: () => expandedHarness,
    getOnLoad: () => onLoadHarnessLaunchConfig,
    getOnSave: () => onSaveHarnessLaunchConfig,
    getOnRefreshNodes: () => onRefreshNodes,
    getOnLaunchSaved: () => onLaunchSaved,
  });

  const accessReadOnly = $derived(
    !isLocal
      ? !isOnline || !supportsSettings || savingRemote || remoteLoading || !remoteReady
      : !isOnline || preferences.serverSyncConflict,
  );

  const capabilitiesByHarness = $derived.by(() => {
    const out: Record<string, Capabilities> = Object.create(null);
    for (const cap of node.capabilities ?? []) out[cap.harness.toLowerCase()] = cap;
    return out;
  });

  const effectiveModes = $derived<Readonly<Record<string, string>>>(
    isLocal
      ? preferences.harnessDefaultModes
      : (remoteSettings?.settings.harnessDefaultModes ?? {}),
  );

  const effectiveRulesMap = $derived<Readonly<Record<string, HarnessPermissionRules>>>(
    isLocal
      ? preferences.permissionRules
      : normalizePermissionRulesRecord(remoteSettings?.settings.permissionRules),
  );

  const harnessIds = $derived(
    buildOrderedHarnessIds({
      capabilities: node.capabilities,
      modes: effectiveModes,
      rules: effectiveRulesMap,
      launchHarnesses: launch.entries.map((e) => e.harness),
    }),
  );

  const effectiveRuntime = $derived<Schemas["NodeRuntimeSettings"] | undefined>(
    isLocal ? preferences.runtime : remoteSettings?.settings.runtime,
  );
  const effectiveDefaults = $derived<Schemas["NodeEffectiveDefaults"] | undefined>(
    isLocal ? preferences.localNodeEffectiveDefaults : remoteSettings?.effectiveDefaults,
  );
  const effectiveShareCodexDefault = $derived(
    effectiveDefaults?.shareCodexAppServer ?? false,
  );
  const shareCodexChecked = $derived(
    effectiveRuntime?.shareCodexAppServer ?? effectiveShareCodexDefault,
  );
  const shareCodexExplicit = $derived(
    effectiveRuntime?.shareCodexAppServer !== undefined,
  );

  async function handleToggleShareCodex(next: boolean): Promise<void> {
    if (!onSaveRuntime || accessReadOnly || savingCodexShare) return;
    savingCodexShare = true;
    codexShareError = null;
    try {
      const res = await onSaveRuntime({
        ...(effectiveRuntime ?? {}),
        shareCodexAppServer: next,
      });
      if (!res.ok) {
        codexShareError = res.error ?? "Не удалось сохранить настройку сервера Codex.";
      }
    } finally {
      savingCodexShare = false;
    }
  }

  const legacyAgyRules = $derived(extractLegacyAgyRules(effectiveRulesMap));

  function pickDefaultExpandHarness(requireRules = false): string {
    const accepts = (h: string): boolean => !requireRules || h !== "pi";
    const sessHarness =
      session && sessionIsOnThisNode ? session.harness.toLowerCase() : "";
    if (sessHarness && harnessIds.includes(sessHarness) && accepts(sessHarness)) {
      return sessHarness;
    }
    for (const cap of node.capabilities ?? []) {
      const capId = cap.harness.toLowerCase();
      if (harnessIds.includes(capId) && accepts(capId)) return capId;
    }
    return harnessIds.find(accepts) ?? harnessIds[0] ?? "codex";
  }

  function toggleHarness(harness: string): void {
    launch.stashDraft(expandedHarness);
    if (expandedHarness === harness) {
      expandedHarness = null;
      launch.syncDraftFor(null);
      return;
    }
    expandedHarness = harness;
    launch.syncDraftFor(harness);
  }

  $effect(() => {
    const id = nodeId;
    const online = isOnline;
    untrack(() => {
      if (id !== lastInitNodeId) {
        lastInitNodeId = id;
        remoteSaveSeq += 1;
        savingRemote = false;
        pendingElevatedMode = null;
        showRestartAgyPrompt = false;
        if (highlightedField === "nodes.shareCodexAppServer") {
          expandedHarness = "codex";
        } else if (
          highlightedField === "nodes.harnessLaunch" ||
          highlightedField === "permissionRules"
        ) {
          expandedHarness = pickDefaultExpandHarness(
            highlightedField === "permissionRules",
          );
        } else if (expandedHarness && !harnessIds.includes(expandedHarness)) {
          expandedHarness = null;
        }
      }
      launch.resetForNode(id, online);
    });
  });

  $effect(() => {
    const field = highlightedField;
    if (
      field !== "nodes.harnessLaunch" &&
      field !== "permissionRules" &&
      field !== "nodes.shareCodexAppServer"
    ) {
      return;
    }
    const requireRules = field === "permissionRules";
    untrack(() => {
      if (field === "nodes.shareCodexAppServer") {
        if (expandedHarness !== "codex" && harnessIds.includes("codex")) {
          launch.stashDraft(expandedHarness);
          expandedHarness = "codex";
          launch.syncDraftFor("codex");
        }
        return;
      }
      if (!expandedHarness || (requireRules && expandedHarness === "pi")) {
        const target = pickDefaultExpandHarness(requireRules);
        if (target !== expandedHarness) {
          launch.stashDraft(expandedHarness);
          expandedHarness = target;
          launch.syncDraftFor(target);
        }
      }
    });
  });

  let lastExternalSyncSeq = untrack(() => externalLaunchSync?.seq ?? 0);
  $effect(() => {
    const sync = externalLaunchSync;
    if (!sync || sync.nodeId !== nodeId || sync.seq === lastExternalSyncSeq) return;
    untrack(() => {
      lastExternalSyncSeq = sync.seq;
      launch.applyExternalSync(sync);
    });
  });

  async function runRemoteSave(
    updater: (current: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
  ): Promise<boolean> {
    const targetNodeId = nodeId;
    const seq = ++remoteSaveSeq;
    savingRemote = true;
    try {
      return await onSaveRemoteSettings(updater);
    } finally {
      if (seq === remoteSaveSeq && targetNodeId === nodeId) savingRemote = false;
    }
  }

  async function commitMode(harness: string, nextMode: string): Promise<void> {
    if (accessReadOnly) return;
    const prevMode = effectiveModes[harness] ?? "";
    const cap = capabilitiesByHarness[harness];
    if (isLocal) {
      preferences.setHarnessDefaultMode(harness, nextMode);
      const label = getPermissionModeMeta(nextMode, cap?.permissionModeKinds).label;
      onNotifySingleChange("Сохранено", `Режим ${harness} для новых сессий: ${label}`, {
        field: "harnessDefaultMode",
        harness,
        previousValue: prevMode,
        expectedValue: nextMode,
      });
      return;
    }
    await runRemoteSave((current) => withUpdatedRemoteMode(current, harness, nextMode));
  }

  function handleModeSelect(harness: string, savedMode: string, nextMode: string | null): void {
    if (!nextMode || accessReadOnly || nextMode === savedMode) {
      if (pendingElevatedMode?.harness === harness) pendingElevatedMode = null;
      return;
    }
    const meta = getPermissionModeMeta(nextMode, capabilitiesByHarness[harness]?.permissionModeKinds);
    if (meta.elevated) {
      pendingElevatedMode = { harness, mode: nextMode };
      return;
    }
    pendingElevatedMode = null;
    void commitMode(harness, nextMode);
  }

  async function handleAddRule(
    harness: string,
    kind: "allow" | "deny",
    pattern: string,
  ): Promise<boolean> {
    if (accessReadOnly) return false;
    if (isLocal) {
      preferences.addPermissionRule(harness, kind, pattern);
      return true;
    }
    return runRemoteSave((current) => withAddedRemoteRule(current, harness, kind, pattern));
  }

  async function handleRemoveRule(
    harness: string,
    kind: "allow" | "deny",
    pattern: string,
  ): Promise<void> {
    if (accessReadOnly) return;
    if (isLocal) {
      preferences.removePermissionRule(harness, kind, pattern);
      return;
    }
    await runRemoteSave((current) => withRemovedRemoteRule(current, harness, kind, pattern));
  }

  async function handleRestartAgy(): Promise<void> {
    if (!onRestartAgy || !session || restartingAgy) return;
    restartingAgy = true;
    try {
      await onRestartAgy(nodeId, session.id);
      showRestartAgyPrompt = false;
    } finally {
      restartingAgy = false;
    }
  }
</script>

<SettingsSection
  title="Среды"
  fieldId="harnessDefaultModes"
  highlighted={highlightedField === "harnessDefaultModes"}
  overflowVisible={true}
>
  {#each harnessIds as h (h)}
    {@const cap = capabilitiesByHarness[h] ?? null}
    {@const availableModes = cap?.permissionModes ?? []}
    {@const defaultPick = pickDefaultPermissionMode(cap, undefined)}
    {@const savedMode = effectiveModes[h] ?? defaultPick?.mode ?? availableModes[0] ?? ""}
    {@const displayedMode =
      pendingElevatedMode?.harness === h ? pendingElevatedMode.mode : savedMode}
    {@const denyInfo = getDenyOnlyModeInfo(savedMode, cap?.permissionModeKinds)}
    {@const launchEntry = launch.entryFor(h)}
    <HarnessRow
      harness={h}
      capability={cap}
      {isPhone}
      expanded={expandedHarness === h}
      availableModeIds={availableModes}
      {savedMode}
      defaultMode={defaultPick?.mode ?? null}
      {displayedMode}
      {accessReadOnly}
      {localReady}
      pendingElevatedMode={pendingElevatedMode?.harness === h ? pendingElevatedMode.mode : null}
      customLaunchHint={launch.loaded ? launch.customBadge(launchEntry) : null}
      onToggle={() => toggleHarness(h)}
      onModeSelect={(next) => handleModeSelect(h, savedMode, next)}
      onConfirmElevated={() => {
        const pending = pendingElevatedMode;
        pendingElevatedMode = null;
        if (pending) void commitMode(pending.harness, pending.mode);
      }}
      onCancelElevated={() => (pendingElevatedMode = null)}
      onResetMode={() => {
        if (defaultPick) {
          pendingElevatedMode = null;
          void commitMode(h, defaultPick.mode);
        }
      }}
    >
      {#if h !== "pi"}
        <HarnessRulesEditor
          harness={h}
          {nodeId}
          supportsAgySharedPermissions={Boolean(node.supportsAgySharedPermissions)}
          {isOnline}
          {isPhone}
          {accessReadOnly}
          rules={effectiveRulesMap[h] ?? { allow: [], deny: [] }}
          {legacyAgyRules}
          denyOnly={denyInfo.denyOnly}
          denyOnlyNote={denyInfo.note}
          {agySharedApi}
          {showRestartAgyPrompt}
          {restartingAgy}
          highlighted={highlightedField === "permissionRules"}
          onAgySharedSaved={() => {
            if (
              onRestartAgy &&
              session &&
              sessionIsOnThisNode &&
              session.harness.toLowerCase() === "agy"
            ) {
              showRestartAgyPrompt = true;
            }
          }}
          onRestartAgy={onRestartAgy ? () => void handleRestartAgy() : undefined}
          onDismissRestartAgy={() => (showRestartAgyPrompt = false)}
          onAddRule={(kind, pattern) => handleAddRule(h, kind, pattern)}
          onRemoveRule={handleRemoveRule}
        />
      {/if}

      {#if h === "codex" && onSaveRuntime && supportsSettings}
        <div
          data-setting-field="nodes.shareCodexAppServer"
          class="flex items-center justify-between gap-4 border-t border-border-subtle pt-3.5 {highlightedField === 'nodes.shareCodexAppServer'
            ? 'rounded-md ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-surface'
            : ''}"
        >
          <div class="min-w-0 flex-1">
            <div class="text-[0.8125rem] font-medium text-text-primary">
              Общий сервер Codex для одного проекта
            </div>
            <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
              Экономит память, объединяя сессии с одинаковым набором проектов в один процесс app-server.
              {#if !shareCodexExplicit}
                По умолчанию узла: {effectiveShareCodexDefault ? "включено" : "выключено"}.
              {/if}
            </p>
            {#if codexShareError}
              <p role="alert" class="mt-1 text-xs text-status-danger">{codexShareError}</p>
            {/if}
          </div>
          <Switch
            checked={shareCodexChecked}
            ariaLabel="Общий сервер Codex для одного проекта"
            testId="settings-share-codex-app-server"
            disabled={accessReadOnly || !localReady || savingCodexShare}
            {isPhone}
            onChange={(next) => void handleToggleShareCodex(next)}
          />
        </div>
      {/if}

      {#if onLoadHarnessLaunchConfig}
        <HarnessLaunchEditor
          harness={h}
          {nodeDisplayName}
          {isOnline}
          {isPhone}
          entry={launchEntry}
          launchSummaryText={launch.summary(launchEntry)}
          launchLoaded={launch.loaded}
          launchLoading={launch.loading}
          launchLoadError={launch.loadError}
          launchReadOnly={launch.readOnly}
          cmdDraft={launch.cmdDraft}
          envDraft={launch.envDraft}
          saving={launch.savingHarness === h}
          anySaving={launch.anySaving}
          saveError={launch.saveError}
          highlighted={highlightedField === "nodes.harnessLaunch"}
          onCmdChange={(next) => (launch.cmdDraft = next)}
          onEnvChange={(next) => (launch.envDraft = next)}
          onSave={() => void launch.save(h)}
          onDiscard={() => launch.discardDraft(h)}
          onClear={() => launch.clearDraft()}
          onRetryLoad={() => void launch.load(nodeId)}
        />
      {/if}
    </HarnessRow>
  {/each}
</SettingsSection>
