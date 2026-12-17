<script lang="ts">
  import { untrack } from "svelte";
  import type { Capabilities, NodeInfo, Schemas, Session } from "../../gen/client.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import {
    formatLaunchCommand,
    formatLaunchEnv,
    parseLaunchCommand,
    parseLaunchEnv,
  } from "../../lib/harnessLaunch.js";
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
  import ComposerAccessMenu from "../feed/ComposerAccessMenu.svelte";
  import AgySharedPermissions from "../sidebar/AgySharedPermissions.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
  import type { PendingResetPreview } from "./types.js";

  type HarnessLaunchEntry = Schemas["HarnessLaunchEntry"];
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
    remoteError: string | null;
    onRetryRemoteLoad: () => void;
    onSaveRemoteSettings: (
      updater: (current: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
    ) => Promise<boolean>;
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
    externalLaunchSync?: {
      readonly nodeId: string;
      readonly seq: number;
      readonly response: NodeHarnessLaunchResponse;
    } | null;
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
    remoteError,
    onRetryRemoteLoad,
    onSaveRemoteSettings,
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

  const BASE_HARNESSES = ["codex", "agy", "pi"] as const;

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

  // Access & rules state
  let activeHarness = $state<string>("codex");
  let pendingElevatedMode = $state<{ readonly harness: string; readonly mode: string } | null>(
    null,
  );
  let ruleKind = $state<"allow" | "deny">("allow");
  let ruleDraft = $state("");
  let ruleError = $state<string | null>(null);
  let savingRemote = $state(false);
  let remoteSaveSeq = 0;
  let showRestartAgyPrompt = $state(false);
  let restartingAgy = $state(false);
  let legacyOpen = $state(true);
  let lastInitNodeId = "";

  // Launch & environment state (loaded once per online node)
  let launchEntries = $state<HarnessLaunchEntry[]>([]);
  let launchLoaded = $state(false);
  let launchLoading = $state(false);
  let launchLoadError = $state<string | null>(null);
  let launchExpanded = $state(false);
  let cmdDraft = $state("");
  let envDraft = $state("");
  let pendingLaunchDrafts: Record<string, { cmd: string; env: string }> = Object.create(null);
  let savingHarness = $state<string | null>(null);
  let saveError = $state<string | null>(null);
  let loadSeq = 0;

  const anySavingLaunch = $derived(savingHarness !== null);
  const accessReadOnly = $derived(
    !isLocal
      ? !isOnline || !supportsSettings || savingRemote || remoteLoading || !remoteReady
      : !isOnline || preferences.serverSyncConflict,
  );
  const launchReadOnly = $derived(
    !isOnline ||
      !onSaveHarnessLaunchConfig ||
      !launchLoaded ||
      launchLoading ||
      Boolean(launchLoadError),
  );

  const capabilitiesByHarness = $derived.by(() => {
    const out: Record<string, Capabilities> = Object.create(null);
    for (const cap of node.capabilities ?? []) {
      out[cap.harness.toLowerCase()] = cap;
    }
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

  const harnessIds = $derived.by(() => {
    const ordered: string[] = [...BASE_HARNESSES];
    const extras: string[] = [];
    const addExtra = (h: string): void => {
      if (!ordered.includes(h) && !extras.includes(h)) extras.push(h);
    };
    for (const cap of node.capabilities ?? []) {
      addExtra(cap.harness.toLowerCase());
    }
    for (const h of Object.keys(effectiveModes)) {
      addExtra(h);
    }
    for (const h of Object.keys(effectiveRulesMap)) {
      addExtra(h);
    }
    for (const e of launchEntries) {
      addExtra(e.harness);
    }
    return [...ordered, ...extras.sort()];
  });

  function entryFor(harness: string): HarnessLaunchEntry {
    return (
      launchEntries.find((e) => e.harness === harness) ?? {
        harness,
        defaultBinary: harness,
        command: [],
        env: {},
      }
    );
  }

  function syncLaunchDraftFor(harness: string, options?: { readonly ignorePending?: boolean }): void {
    const pending = options?.ignorePending ? undefined : pendingLaunchDrafts[harness];
    if (pending) {
      cmdDraft = pending.cmd;
      envDraft = pending.env;
    } else {
      const cfg = entryFor(harness);
      cmdDraft = formatLaunchCommand(cfg.command);
      envDraft = formatLaunchEnv(cfg.env);
    }
    saveError = null;
  }

  function snapshotHarnesses(
    list: readonly HarnessLaunchEntry[],
  ): Record<string, HarnessLaunchSpec> {
    const out: Record<string, HarnessLaunchSpec> = {};
    for (const e of list) {
      out[e.harness] = {
        command: [...(e.command ?? [])],
        env: { ...(e.env ?? {}) },
      };
    }
    return out;
  }

  function launchSummary(cfg: HarnessLaunchEntry): string {
    const hasCmd = (cfg.command?.length ?? 0) > 0;
    const envCount = Object.keys(cfg.env ?? {}).length;
    if (!hasCmd && envCount === 0) return `стандартный запуск (${cfg.defaultBinary})`;
    const parts: string[] = [];
    if (hasCmd) {
      const cmdText = formatLaunchCommand(cfg.command);
      parts.push(/["'\\]/.test(cmdText) ? "особая команда" : cmdText);
    }
    if (envCount > 0) parts.push(`env: ${envCount}`);
    return parts.join(" · ");
  }

  async function loadLaunchConfig(targetNodeId: string): Promise<void> {
    if (!onLoadHarnessLaunchConfig || !isOnline) {
      loadSeq += 1;
      launchEntries = [];
      launchLoaded = false;
      launchLoading = false;
      launchLoadError = null;
      cmdDraft = "";
      envDraft = "";
      saveError = null;
      return;
    }
    const seq = ++loadSeq;
    launchEntries = [];
    launchLoaded = false;
    launchLoading = true;
    launchLoadError = null;
    cmdDraft = "";
    envDraft = "";
    saveError = null;
    try {
      const res = await onLoadHarnessLaunchConfig(targetNodeId);
      if (seq !== loadSeq || targetNodeId !== nodeId) return;
      launchEntries = [...(res.harnesses ?? [])];
      launchLoaded = true;
      syncLaunchDraftFor(activeHarness);
    } catch (err) {
      if (seq !== loadSeq || targetNodeId !== nodeId) return;
      launchEntries = [];
      launchLoaded = false;
      launchLoadError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки запуска сред.";
    } finally {
      if (seq === loadSeq) launchLoading = false;
    }
  }

  // Node switch / online state effect (tracks only primitive nodeId & isOnline)
  $effect(() => {
    const id = nodeId;
    const online = isOnline;
    untrack(() => {
      if (id !== lastInitNodeId) {
        lastInitNodeId = id;
        remoteSaveSeq += 1;
        savingRemote = false;
        pendingElevatedMode = null;
        ruleDraft = "";
        ruleError = null;
        showRestartAgyPrompt = false;
        legacyOpen = true;
        const sessHarness =
          session && sessionIsOnThisNode ? session.harness.toLowerCase() : "";
        const firstCapHarness = (node.capabilities ?? [])[0]?.harness.toLowerCase();
        if (sessHarness && harnessIds.includes(sessHarness)) {
          activeHarness = sessHarness;
        } else if (
          !capabilitiesByHarness[activeHarness] &&
          firstCapHarness &&
          harnessIds.includes(firstCapHarness)
        ) {
          activeHarness = firstCapHarness;
        } else if (!harnessIds.includes(activeHarness)) {
          activeHarness = harnessIds[0] ?? "codex";
        }
        const initCap = capabilitiesByHarness[activeHarness];
        launchExpanded =
          highlightedField === "nodes.harnessLaunch" ||
          !initCap ||
          initCap.availability === "missing";
      }
      launchEntries = [];
      launchLoaded = false;
      pendingLaunchDrafts = Object.create(null);
      cmdDraft = "";
      envDraft = "";
      savingHarness = null;
      saveError = null;
      if (online) {
        void loadLaunchConfig(id);
      } else {
        loadSeq += 1;
        launchLoading = false;
        launchLoadError = null;
      }
    });
  });

  // Expand launch disclosure when jumping directly via search to nodes.harnessLaunch
  $effect(() => {
    if (highlightedField === "nodes.harnessLaunch") {
      untrack(() => {
        launchExpanded = true;
      });
    }
  });

  let lastExternalSyncSeq = untrack(() => externalLaunchSync?.seq ?? 0);
  $effect(() => {
    const sync = externalLaunchSync;
    if (!sync || sync.nodeId !== nodeId || sync.seq === lastExternalSyncSeq) {
      return;
    }
    untrack(() => {
      lastExternalSyncSeq = sync.seq;
      loadSeq += 1;
      launchLoading = false;
      launchEntries = [...(sync.response.harnesses ?? [])];
      launchLoaded = true;
      launchLoadError = null;
      pendingLaunchDrafts = Object.create(null);
      syncLaunchDraftFor(activeHarness, { ignorePending: true });
    });
  });

  const activeCap = $derived<Capabilities | null>(
    capabilitiesByHarness[activeHarness] ?? null,
  );
  const activeNotice = $derived(harnessNotice(activeCap ?? undefined));
  const activeMissing = $derived(!activeCap || activeCap.availability === "missing");
  const availableModeIds = $derived<readonly string[]>(
    activeCap?.permissionModes ?? [],
  );
  const defaultModePick = $derived(pickDefaultPermissionMode(activeCap, undefined));
  const savedMode = $derived(
    effectiveModes[activeHarness] ?? defaultModePick?.mode ?? availableModeIds[0] ?? "",
  );
  const displayedMode = $derived(
    pendingElevatedMode?.harness === activeHarness
      ? pendingElevatedMode.mode
      : savedMode,
  );

  const activeRules = $derived<HarnessPermissionRules>(
    effectiveRulesMap[activeHarness] ?? { allow: [], deny: [] },
  );
  const currentRuleList = $derived(activeRules[ruleKind]);
  const ruleKindOptions = $derived<readonly SegmentedOption<"allow" | "deny">[]>([
    { value: "allow", label: "Allow", meta: String(activeRules.allow.length) },
    { value: "deny", label: "Deny", meta: String(activeRules.deny.length) },
  ]);
  const legacyAgyRules = $derived.by(() => {
    const entry = effectiveRulesMap["agy"];
    if (!entry) return [] as Array<{ kind: "allow" | "deny"; pattern: string }>;
    return [
      ...entry.deny.map((pattern) => ({ kind: "deny" as const, pattern })),
      ...entry.allow.map((pattern) => ({ kind: "allow" as const, pattern })),
    ];
  });

  const activeLaunchEntry = $derived(entryFor(activeHarness));
  const cmdParsed = $derived(parseLaunchCommand(cmdDraft));
  const envParsed = $derived(parseLaunchEnv(envDraft));
  const savedCmdText = $derived(formatLaunchCommand(activeLaunchEntry.command));
  const savedEnvText = $derived(formatLaunchEnv(activeLaunchEntry.env));
  const draftDirty = $derived(cmdDraft !== savedCmdText || envDraft !== savedEnvText);
  const activeLaunchConfigured = $derived(
    (activeLaunchEntry.command?.length ?? 0) > 0 ||
      Object.keys(activeLaunchEntry.env ?? {}).length > 0,
  );
  const validationError = $derived(
    (!cmdParsed.ok ? cmdParsed.error : null) ??
      (!envParsed.ok ? envParsed.error : null),
  );

  const sessionModified = $derived(
    isLocal ? preferences.getModifiedFieldsForSection("session") : [],
  );
  const showingSessionReset = $derived(pendingReset?.target === "session");

  function selectHarness(next: string): void {
    if (activeHarness === next) return;
    if (launchLoaded && draftDirty) {
      pendingLaunchDrafts[activeHarness] = { cmd: cmdDraft, env: envDraft };
    } else {
      delete pendingLaunchDrafts[activeHarness];
    }
    activeHarness = next;
    pendingElevatedMode = null;
    ruleError = null;
    const cap = capabilitiesByHarness[next];
    if (!cap || cap.availability === "missing") {
      launchExpanded = true;
    }
    syncLaunchDraftFor(next);
  }

  function handleTabKeydown(event: KeyboardEvent, idx: number): void {
    const count = harnessIds.length;
    if (count === 0) return;
    let nextIdx: number | null = null;
    if (event.key === "ArrowRight") nextIdx = (idx + 1) % count;
    else if (event.key === "ArrowLeft") nextIdx = (idx - 1 + count) % count;
    else if (event.key === "Home") nextIdx = 0;
    else if (event.key === "End") nextIdx = count - 1;
    if (nextIdx === null) return;
    event.preventDefault();
    const target = harnessIds[nextIdx];
    if (!target) return;
    selectHarness(target);
    const list = (event.currentTarget as HTMLElement | null)?.closest('[role="tablist"]');
    list?.querySelectorAll<HTMLButtonElement>('[role="tab"]')?.[nextIdx]?.focus();
  }

  async function commitMode(harness: string, nextMode: string): Promise<void> {
    if (accessReadOnly) return;
    const prevMode = effectiveModes[harness] ?? "";
    if (isLocal) {
      preferences.setHarnessDefaultMode(harness, nextMode);
      const label = getPermissionModeMeta(nextMode, activeCap?.permissionModeKinds).label;
      onNotifySingleChange(
        "Сохранено",
        `Режим ${harness} для новых сессий: ${label}`,
        {
          field: "harnessDefaultMode",
          harness,
          previousValue: prevMode,
          expectedValue: nextMode,
        },
      );
      return;
    }
    const targetNodeId = nodeId;
    const seq = ++remoteSaveSeq;
    savingRemote = true;
    try {
      await onSaveRemoteSettings((current) => ({
        ...current,
        harnessDefaultModes: {
          ...(current.harnessDefaultModes ?? {}),
          [harness]: nextMode,
        },
      }));
    } finally {
      if (seq === remoteSaveSeq && targetNodeId === nodeId) {
        savingRemote = false;
      }
    }
  }

  function handleModeSelect(nextMode: string | null): void {
    if (!nextMode || accessReadOnly || nextMode === savedMode) {
      pendingElevatedMode = null;
      return;
    }
    const meta = getPermissionModeMeta(nextMode, activeCap?.permissionModeKinds);
    if (meta.elevated) {
      pendingElevatedMode = { harness: activeHarness, mode: nextMode };
      return;
    }
    pendingElevatedMode = null;
    void commitMode(activeHarness, nextMode);
  }

  async function confirmElevatedMode(): Promise<void> {
    const pending = pendingElevatedMode;
    if (!pending) return;
    pendingElevatedMode = null;
    await commitMode(pending.harness, pending.mode);
  }

  async function handleAddRule(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (accessReadOnly) return;
    ruleError = null;
    const pattern = ruleDraft.trim();
    if (!pattern) {
      ruleError = "Введите шаблон правила (например, git status* или execute).";
      return;
    }
    if (pattern.length > 240) {
      ruleError = "Правило слишком длинное (максимум 240 символов).";
      return;
    }
    if (activeRules[ruleKind].includes(pattern)) {
      ruleError = "Такое правило уже есть в этом списке.";
      return;
    }
    if (activeRules[ruleKind].length >= 100) {
      ruleError = "Достигнут лимит 100 правил в списке.";
      return;
    }

    if (isLocal) {
      preferences.addPermissionRule(activeHarness, ruleKind, pattern);
      ruleDraft = "";
      return;
    }
    const targetNodeId = nodeId;
    const seq = ++remoteSaveSeq;
    savingRemote = true;
    try {
      const ok = await onSaveRemoteSettings((current) => {
        const prevMap = normalizePermissionRulesRecord(current.permissionRules);
        const cur = prevMap[activeHarness] ?? { allow: [], deny: [] };
        const nextEntry: HarnessPermissionRules = {
          allow: ruleKind === "allow" ? [...cur.allow, pattern] : [...cur.allow],
          deny: ruleKind === "deny" ? [...cur.deny, pattern] : [...cur.deny],
        };
        const out: Record<string, { allow: string[]; deny: string[] }> = {};
        for (const [k, v] of Object.entries({ ...prevMap, [activeHarness]: nextEntry })) {
          out[k] = { allow: [...v.allow], deny: [...v.deny] };
        }
        return { ...current, permissionRules: out };
      });
      if (ok && seq === remoteSaveSeq && targetNodeId === nodeId) {
        ruleDraft = "";
      }
    } finally {
      if (seq === remoteSaveSeq && targetNodeId === nodeId) {
        savingRemote = false;
      }
    }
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
    const targetNodeId = nodeId;
    const seq = ++remoteSaveSeq;
    savingRemote = true;
    try {
      await onSaveRemoteSettings((current) => {
        const prevMap = normalizePermissionRulesRecord(current.permissionRules);
        const cur = prevMap[harness] ?? { allow: [], deny: [] };
        const nextAllow =
          kind === "allow" ? cur.allow.filter((p) => p !== pattern) : [...cur.allow];
        const nextDeny =
          kind === "deny" ? cur.deny.filter((p) => p !== pattern) : [...cur.deny];
        const out: Record<string, { allow: string[]; deny: string[] }> = {};
        for (const [k, v] of Object.entries(prevMap)) {
          if (k === harness) continue;
          out[k] = { allow: [...v.allow], deny: [...v.deny] };
        }
        if (nextAllow.length > 0 || nextDeny.length > 0) {
          out[harness] = { allow: nextAllow, deny: nextDeny };
        }
        return { ...current, permissionRules: out };
      });
    } finally {
      if (seq === remoteSaveSeq && targetNodeId === nodeId) {
        savingRemote = false;
      }
    }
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

  function handleDiscardLaunchDraft(): void {
    delete pendingLaunchDrafts[activeHarness];
    syncLaunchDraftFor(activeHarness, { ignorePending: true });
  }

  function handleClearLaunchDraft(): void {
    cmdDraft = "";
    envDraft = "";
    saveError = null;
  }

  async function handleSaveLaunch(harness: string): Promise<void> {
    if (!onSaveHarnessLaunchConfig || launchReadOnly || anySavingLaunch || validationError) return;
    if (!cmdParsed.ok || !envParsed.ok) return;
    const targetNodeId = nodeId;
    const previousHarnesses = snapshotHarnesses(launchEntries);
    const nextHarnesses: Record<string, HarnessLaunchSpec> = {
      ...previousHarnesses,
      [harness]: {
        command: [...cmdParsed.argv],
        env: { ...envParsed.env },
      },
    };
    savingHarness = harness;
    saveError = null;
    try {
      const res = await onSaveHarnessLaunchConfig(targetNodeId, {
        harnesses: nextHarnesses,
      });
      if (targetNodeId !== nodeId) return;
      launchEntries = [...(res.harnesses ?? [])];
      launchLoaded = true;
      delete pendingLaunchDrafts[harness];
      if (activeHarness === harness) {
        syncLaunchDraftFor(harness, { ignorePending: true });
      }
      onLaunchSaved?.({ nodeId: targetNodeId, harness, previousHarnesses });
      try {
        await onRefreshNodes?.({ refresh: true });
      } catch {
        // Save already succeeded; refresh failure should not report save failure.
      }
    } catch (err) {
      if (targetNodeId !== nodeId) return;
      saveError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось сохранить настройки запуска.";
    } finally {
      if (targetNodeId === nodeId && savingHarness === harness) {
        savingHarness = null;
      }
    }
  }

  function openSessionReset(): void {
    const changes = preferences.getModifiedFieldsForSection("session");
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "session",
      target: "session",
      title: "Сбросить режимы и правила доступа?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-session">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
        Среды <span class="font-normal text-text-faint">/</span> {nodeDisplayName}
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted">
        Режим по умолчанию для новых сессий, правила доступа, обёртки запуска и переменные окружения на узле {nodeDisplayName}.
      </p>
    </div>
    {#if isLocal && sessionModified.length > 0 && !showingSessionReset}
      <Button
        variant="ghost"
        size="sm"
        data-testid="settings-reset-session-btn"
        onclick={openSessionReset}
      >
        <Icon name="rotate-ccw" size={13} />
        <span>Сбросить</span>
      </Button>
    {/if}
  </div>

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

  <div
    role="tablist"
    aria-label="Среды на узле"
    class="flex flex-wrap items-center gap-1 border-b border-border-subtle"
  >
    {#each harnessIds as h, idx (h)}
      {@const cap = capabilitiesByHarness[h]}
      {@const selected = activeHarness === h}
      {@const unavailable = cap ? cap.availability !== "ready" : true}
      <button
        type="button"
        role="tab"
        aria-selected={selected}
        tabindex={selected ? 0 : -1}
        data-testid="settings-access-tab-{h}"
        onclick={() => selectHarness(h)}
        onkeydown={(e) => handleTabKeydown(e, idx)}
        class="inline-flex items-center gap-1.5 border-b-2 px-3 py-2 text-[0.8125rem] font-medium transition-colors cursor-pointer focus-visible:!outline-2 focus-visible:!-outline-offset-2 focus-visible:!outline-focus-ring {isPhone
          ? 'min-h-[44px]'
          : ''} {selected
          ? 'border-text-primary text-text-primary'
          : 'border-transparent text-text-muted hover:text-text-secondary'}"
      >
        <ExecutorIcon harness={h} size={14} />
        <span>{h}</span>
        {#if unavailable}
          <span
            aria-hidden="true"
            class="h-1.5 w-1.5 rounded-full {cap ? 'bg-status-warning' : 'bg-text-faint'}"
          ></span>
        {/if}
      </button>
    {/each}
  </div>

  {#if activeMissing}
    <div
      role="status"
      class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-3.5 text-xs"
    >
      <div class="font-medium text-text-primary">
        На {nodeDisplayName} среда {activeHarness} не обнаружена
      </div>
      <p class="mt-1 text-text-muted">
        {activeNotice ?? `Установите ${activeHarness} на этом узле или укажите путь в блоке «Запуск и окружение» ниже.`}
      </p>
    </div>
  {:else}
    {#if activeNotice}
      <div
        role="status"
        class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
      >
        {activeNotice}
      </div>
    {/if}

    <section class="space-y-2.5">
      <div class="flex items-center justify-between gap-2">
        <div>
          <h3 class="text-[0.8125rem] font-medium text-text-secondary">
            Режим для новых сессий
          </h3>
          <p class="mt-0.5 text-xs text-text-muted">
            Только для новых сессий {activeHarness} на {nodeDisplayName}. Открытые сессии сохраняют свой режим.
          </p>
        </div>
        {#if defaultModePick && savedMode !== defaultModePick.mode && !accessReadOnly && availableModeIds.length > 0}
          <button
            type="button"
            aria-label="Сбросить режим {activeHarness} по умолчанию"
            title="Сбросить режим по умолчанию"
            onclick={() => {
              pendingElevatedMode = null;
              void commitMode(activeHarness, defaultModePick.mode);
            }}
            class="inline-flex items-center justify-center rounded text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'min-h-[44px] min-w-[44px]'
              : 'h-7 w-7'}"
          >
            <Icon name="rotate-ccw" size={13} />
          </button>
        {/if}
      </div>

      <div class="rounded-lg border border-border-subtle bg-bg-surface p-4">
        {#if availableModeIds.length > 0}
          <div class="flex flex-wrap items-center justify-between gap-3">
            <ComposerAccessMenu
              modes={availableModeIds}
              permissionModeKinds={activeCap?.permissionModeKinds}
              value={displayedMode || null}
              disabled={accessReadOnly || !localReady}
              popoverSide="bottom"
              popoverZIndexVar="--zavod-z-popover-top"
              triggerVariant="field"
              triggerTestId="pref-access-mode-{activeHarness}"
              menuTestId="pref-access-mode-{activeHarness}-menu"
              triggerClass="min-w-[14rem]"
              {isPhone}
              onChange={handleModeSelect}
            />
            {#if displayedMode}
              <span class="text-xs text-text-muted">
                {getPermissionModeMeta(displayedMode, activeCap?.permissionModeKinds).description}
              </span>
            {/if}
          </div>

          {#if pendingElevatedMode?.harness === activeHarness}
            {@const targetMeta = getPermissionModeMeta(
              pendingElevatedMode.mode,
              activeCap?.permissionModeKinds,
            )}
            <div
              data-testid="settings-elevated-mode-confirm"
              class="mt-3 rounded-md border border-status-warning/40 bg-status-warning-soft/45 p-3 text-xs"
            >
              <div class="font-medium text-text-primary">
                Включить «{targetMeta.label}» по умолчанию для новых сессий {activeHarness}?
              </div>
              <p class="mt-1 text-text-secondary">
                {targetMeta.description}. Открытые сессии не изменятся.
              </p>
              <div class="mt-2.5 flex flex-wrap gap-2">
                <Button
                  variant="warning"
                  size="sm"
                  disabled={accessReadOnly}
                  data-testid="settings-elevated-mode-confirm-btn"
                  onclick={() => void confirmElevatedMode()}
                >
                  Применить для новых сессий
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  onclick={() => (pendingElevatedMode = null)}
                >
                  Отмена
                </Button>
              </div>
            </div>
          {/if}
        {:else}
          <div class="text-xs text-text-muted">
            Режим доступа для {activeHarness} задаётся самой средой.
          </div>
        {/if}
      </div>
    </section>
  {/if}

  <section class="space-y-2.5" data-testid="settings-permission-rules">
    <div>
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">
        Правила доступа
      </h3>
      <p class="mt-0.5 text-xs text-text-muted">
        {#if activeHarness === "agy"}
          Общий профиль agy на узле {nodeDisplayName} (<code class="font-mono text-text-secondary">~/.gemini/config/config.json</code>).
        {:else}
          Шаблоны команд (например, <code class="font-mono text-text-secondary">git status*</code>) и типов действий (<code class="font-mono text-text-secondary">execute</code>, <code class="font-mono text-text-secondary">edit</code>, <code class="font-mono text-text-secondary">read</code>).
        {/if}
      </p>
    </div>

    {#if activeHarness === "agy"}
      {#if showRestartAgyPrompt && onRestartAgy}
        <div
          role="status"
          class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-accent/35 bg-accent-soft/60 px-3.5 py-2.5 text-xs"
        >
          <span class="text-text-primary">
            Общие правила agy сохранены. Чтобы применить их к открытой сессии, перезапустите agy.
          </span>
          <div class="flex items-center gap-2">
            <Button
              variant="primary"
              size="xs"
              disabled={!isOnline || restartingAgy}
              onclick={() => void handleRestartAgy()}
            >
              {restartingAgy ? "Перезапуск…" : "Перезапустить agy"}
            </Button>
            <Button
              variant="ghost"
              size="xs"
              onclick={() => (showRestartAgyPrompt = false)}
            >
              Позже
            </Button>
          </div>
        </div>
      {/if}

      {#if node.supportsAgySharedPermissions}
        <div class="rounded-lg border border-border-subtle bg-bg-surface p-4">
          {#key nodeId}
            <AgySharedPermissions
              {nodeId}
              api={agySharedApi}
              {isPhone}
              onSaved={() => {
                if (
                  onRestartAgy &&
                  session &&
                  sessionIsOnThisNode &&
                  session.harness.toLowerCase() === "agy"
                ) {
                  showRestartAgyPrompt = true;
                }
              }}
            />
          {/key}
        </div>
      {:else}
        <div class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-3 text-xs text-text-muted">
          Этот узел не поддерживает редактирование общего профиля agy.
        </div>
      {/if}

      {#if legacyAgyRules.length > 0}
        <div class="rounded-lg border border-border-subtle bg-bg-surface">
          <button
            type="button"
            aria-expanded={legacyOpen}
            onclick={() => (legacyOpen = !legacyOpen)}
            class="flex w-full items-center justify-between gap-2 px-4 py-2.5 text-left text-xs font-medium text-text-secondary hover:bg-bg-hover cursor-pointer"
          >
            <span class="flex items-center gap-2">
              <Icon name={legacyOpen ? "chevron-down" : "chevron-right"} size={13} />
              <span>Прежние правила Завода для agy</span>
            </span>
            <Badge tone="neutral" mono>{legacyAgyRules.length}</Badge>
          </button>
          {#if legacyOpen}
            <div class="space-y-2 border-t border-border-subtle px-4 py-3 text-xs">
              <p class="text-text-muted">
                Разрешающие шаблоны отключены для agy; запреты продолжают действовать на переданные запросы.
              </p>
              <ul class="divide-y divide-border-subtle">
                {#each legacyAgyRules as item (`${item.kind}:${item.pattern}`)}
                  <li class="flex items-center justify-between gap-2 py-1.5">
                    <code class="min-w-0 font-mono text-xs break-words whitespace-pre-wrap text-text-secondary">
                      <span class={item.kind === "deny" ? "text-diff-del-text" : "text-text-muted"}>
                        {item.kind}:
                      </span>
                      &nbsp;{item.pattern}
                    </code>
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={accessReadOnly}
                      aria-label="Удалить прежнее правило {item.pattern}"
                      class="!px-1.5 hover:!text-status-danger [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
                      onclick={() => void handleRemoveRule("agy", item.kind, item.pattern)}
                    >
                      <Icon name="trash-2" size={13} />
                    </Button>
                  </li>
                {/each}
              </ul>
            </div>
          {/if}
        </div>
      {/if}
    {:else}
      <div class="space-y-3 rounded-lg border border-border-subtle bg-bg-surface p-4 text-xs text-text-secondary">
        <div>
          <div class="text-[0.8125rem] font-medium text-text-primary">
            Правила {activeHarness}
          </div>
          <p class="mt-0.5 text-xs text-text-muted">
            Приоритет от высшего к низшему — Deny перекрывает Allow.
          </p>
        </div>

        <SegmentedControl
          options={ruleKindOptions}
          value={ruleKind}
          ariaLabel="Тип правила"
          disabled={accessReadOnly}
          {isPhone}
          onChange={(next) => {
            ruleKind = next;
            ruleError = null;
          }}
        >
          {#snippet optionContent(opt, _idx, active)}
            <span class={active ? (opt.value === "deny" ? "text-diff-del-text" : "text-diff-add-text") : ""}>
              {opt.label}
            </span>
            {#if opt.meta !== undefined}
              <span class="font-mono text-[0.6875rem] tabular-nums text-text-muted">{opt.meta}</span>
            {/if}
          {/snippet}
        </SegmentedControl>

        <form
          onsubmit={(e) => void handleAddRule(e)}
          class="flex flex-wrap items-center gap-2"
        >
          <input
            type="text"
            bind:value={ruleDraft}
            disabled={accessReadOnly}
            aria-label="Шаблон правила доступа"
            data-testid="settings-permission-rule-input"
            placeholder={ruleKind === "deny" ? "rm -rf* или execute" : "git status*"}
            class="h-[2.125rem] min-w-0 flex-[1_1_11rem] rounded-md border border-border-default bg-bg-field px-2.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
              ? 'min-h-[44px] text-base'
              : ''}"
          />
          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={accessReadOnly || !ruleDraft.trim()}
            data-testid="settings-permission-rule-add-btn"
          >
            Добавить
          </Button>
        </form>

        {#if ruleError}
          <div role="alert" class="text-xs text-status-danger">{ruleError}</div>
        {/if}

        <ul class="divide-y divide-border-subtle" aria-label="Правила {ruleKind === 'allow' ? 'Allow' : 'Deny'}">
          {#each currentRuleList as pattern (pattern)}
            <li class="flex items-center justify-between gap-2 py-1.5">
              <code class="min-w-0 flex-1 font-mono text-xs break-words whitespace-pre-wrap text-text-primary">
                {pattern}
              </code>
              <Button
                variant="ghost"
                size="sm"
                disabled={accessReadOnly}
                aria-label="Удалить правило {pattern}"
                class="!px-1.5 hover:!text-status-danger [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
                onclick={() => void handleRemoveRule(activeHarness, ruleKind, pattern)}
              >
                <Icon name="trash-2" size={13} />
              </Button>
            </li>
          {:else}
            <li class="py-1.5 text-text-faint">
              В {ruleKind === "allow" ? "Allow" : "Deny"} пока нет правил.
            </li>
          {/each}
        </ul>
      </div>
    {/if}
  </section>

  {#if onLoadHarnessLaunchConfig}
    <section
      data-testid="harness-launch-section"
      data-setting-field="nodes.harnessLaunch"
      class="space-y-2.5 {highlightedField === 'nodes.harnessLaunch'
        ? 'rounded-lg ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
        : ''}"
    >
      <div class="flex items-center justify-between gap-2">
        <h3 class="text-[0.8125rem] font-medium text-text-secondary">
          Запуск и окружение
        </h3>
        {#if launchLoadError}
          <Button
            variant="secondary"
            size="xs"
            data-testid="harness-launch-retry-btn"
            onclick={() => void loadLaunchConfig(nodeId)}
          >
            Повторить
          </Button>
        {/if}
      </div>

      {#if launchLoadError}
        <div
          role="alert"
          data-testid="harness-launch-load-error"
          class="rounded-lg border border-status-danger/35 bg-status-danger-soft/50 px-3.5 py-2.5 text-xs text-status-danger"
        >
          {launchLoadError}
        </div>
      {:else if isOnline && (!launchLoaded || launchLoading)}
        <div
          role="status"
          data-testid="harness-launch-loading"
          class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-3.5 text-xs text-text-muted"
        >
          Загрузка настроек запуска…
        </div>
      {:else}
        <div class="overflow-hidden rounded-lg border border-border-subtle bg-bg-surface">
          <button
            type="button"
            aria-expanded={launchExpanded}
            data-testid="harness-launch-toggle-{activeHarness}"
            onclick={() => {
              launchExpanded = !launchExpanded;
              if (launchExpanded) syncLaunchDraftFor(activeHarness);
            }}
            class="flex w-full flex-col gap-1 px-4 py-3 text-left transition-colors hover:bg-bg-hover focus-visible:!-outline-offset-2 sm:flex-row sm:items-center sm:justify-between cursor-pointer {isPhone
              ? 'min-h-[52px]'
              : ''}"
          >
            <span class="flex items-center gap-2 text-[0.8125rem] font-medium text-text-primary">
              <Icon
                name={launchExpanded ? "chevron-down" : "chevron-right"}
                size={13}
                class="text-text-muted"
              />
              <span>Команда запуска и переменные {activeHarness}</span>
            </span>
            <span class="truncate font-mono text-xs text-text-muted">
              {launchSummary(activeLaunchEntry)}
            </span>
          </button>

          {#if launchExpanded}
            {@const saving = savingHarness === activeHarness}
            <div class="space-y-3 border-t border-border-subtle bg-bg-panel/60 px-4 py-3.5">
              <div class="space-y-1">
                <label
                  for="zavod-launch-cmd-{activeHarness}"
                  class="block text-xs font-medium text-text-secondary"
                >
                  Команда запуска (обёртка или аргументы)
                </label>
                <input
                  id="zavod-launch-cmd-{activeHarness}"
                  type="text"
                  bind:value={cmdDraft}
                  disabled={launchReadOnly || anySavingLaunch}
                  data-testid="harness-launch-command-{activeHarness}"
                  placeholder="Стандартная команда"
                  class="w-full rounded-md border bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {!cmdParsed.ok
                    ? 'border-status-danger'
                    : 'border-border-default'} {isPhone ? 'min-h-[44px] text-base' : ''}"
                />
                {#if !cmdParsed.ok}
                  <div
                    role="alert"
                    data-testid="harness-launch-command-error-{activeHarness}"
                    class="text-xs text-status-danger"
                  >
                    {cmdParsed.error}
                  </div>
                {/if}
              </div>

              <div class="space-y-1">
                <label
                  for="zavod-launch-env-{activeHarness}"
                  class="block text-xs font-medium text-text-secondary"
                >
                  Переменные окружения (KEY=VALUE по строкам)
                </label>
                <textarea
                  id="zavod-launch-env-{activeHarness}"
                  rows="4"
                  bind:value={envDraft}
                  disabled={launchReadOnly || anySavingLaunch}
                  data-testid="harness-launch-env-{activeHarness}"
                  placeholder="Без дополнительных переменных"
                  class="w-full rounded-md border bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {!envParsed.ok
                    ? 'border-status-danger'
                    : 'border-border-default'} {isPhone ? 'text-base' : ''}"
                ></textarea>
                {#if !envParsed.ok}
                  <div
                    role="alert"
                    data-testid="harness-launch-env-error-{activeHarness}"
                    class="text-xs text-status-danger"
                  >
                    {envParsed.error}
                  </div>
                {/if}
                <p class="text-[0.75rem] text-text-muted">
                  Применяется к новым сессиям {activeHarness} на узле {nodeDisplayName}. Значения переменных не показываются в сводке.
                </p>
              </div>

              {#if saveError}
                <div role="alert" class="text-xs text-status-danger">
                  {saveError}
                </div>
              {/if}

              <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
                <Button
                  variant="primary"
                  size="sm"
                  disabled={launchReadOnly || anySavingLaunch || !draftDirty || Boolean(validationError)}
                  data-testid="harness-launch-save-{activeHarness}"
                  onclick={() => void handleSaveLaunch(activeHarness)}
                >
                  {saving ? "Сохранение…" : "Сохранить и обновить модели"}
                </Button>
                {#if !launchReadOnly && draftDirty}
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={anySavingLaunch}
                    data-testid="harness-launch-reset-draft-{activeHarness}"
                    onclick={handleDiscardLaunchDraft}
                  >
                    Отменить правки
                  </Button>
                {:else if !launchReadOnly && (activeLaunchConfigured || cmdDraft.trim() || envDraft.trim())}
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={anySavingLaunch}
                    data-testid="harness-launch-reset-draft-{activeHarness}"
                    onclick={handleClearLaunchDraft}
                  >
                    Очистить настройки
                  </Button>
                {/if}
              </div>
            </div>
          {/if}
        </div>
      {/if}
    </section>
  {/if}
</div>
