<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, tick, untrack } from "svelte";
  import type { NodeInfo, Schemas, Session } from "../../gen/client.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import AgySharedPermissions from "./AgySharedPermissions.svelte";
  import { isTouchPhoneInput } from "../../lib/composerActions.js";
  import {
    getBrowserNotificationPermission,
    requestBrowserNotificationPermission,
  } from "../../lib/backgroundNotifications.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import { formatServiceTierLabel } from "../../lib/firstSendState.js";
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
    SETTINGS_FIELDS,
    SETTINGS_SECTIONS,
    type SettingsSectionId,
  } from "../../lib/settingsCatalog.js";
  import {
    formatLocalPreferenceValue,
    parseActionGroupDefault,
    parseBusySubmitPreference,
    parseFeedColumnWidth,
    parseReadingFont,
    type ActionGroupDefaultPreference,
    type BusySubmitPreference,
    type FeedColumnWidthPreference,
    type LocalFieldChange,
    type PreferencesStore,
    type ReadingFontPreference,
    type SectionResetBatch,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import { VisibleUndoTimer } from "../../stores/undoTimer.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import {
    formatBuildLabel,
    formatChannelLabel,
    formatNodeUpdateSummary,
    formatUpdateCheckTime,
    isUpdateAvailable,
    isUpdateBusy,
  } from "../../lib/updates.js";
  import Devices from "./Devices.svelte";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import type { AtlassianApi } from "../../lib/api.js";
  import AtlassianSection from "./AtlassianSection.svelte";
  import AutoRenameSection from "./AutoRenameSection.svelte";
  import ForgeIntegrationsSection from "./ForgeIntegrationsSection.svelte";

  interface Props {
    open: boolean;
    preferences: PreferencesStore;
    isPhone?: boolean;
    initialSectionId?: SettingsSectionId;
    initialFieldId?: string | null;
    jiraLoginNodeId?: string | null;
    session?: Session | null;
    activeNode?: NodeInfo;
    localNodeId?: string | null;
    nodes?: readonly NodeInfo[];
    canReturnToSearch?: boolean;
    onReturnToSearch?: () => void;
    onOpenPeers?: () => void;
    onOpenUpdates?: () => void;
    updates?: UpdatesStore;
    onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
    onLoadHarnessLaunchConfig?: (
      nodeId: string,
    ) => Promise<Schemas["NodeHarnessLaunchConfigResponse"]>;
    onSaveHarnessLaunchConfig?: (
      nodeId: string,
      body: Schemas["UpdateHarnessLaunchConfigRequest"],
    ) => Promise<Schemas["NodeHarnessLaunchConfigResponse"]>;
    atlassian?: AtlassianApi;
    onAtlassianChanged?: (
      nodeId: string,
      product: Schemas["AtlassianProduct"],
      connected: boolean,
    ) => void;
    onLoadForgeStatus?: (
      nodeId: string,
      force?: boolean,
    ) => Promise<Schemas["NodeForgeStatusResponse"]>;
    onSaveForgeConfig?: (
      nodeId: string,
      body: Schemas["UpdateForgeConfigRequest"],
    ) => Promise<Schemas["NodeForgeStatusResponse"]>;
    onLoginForgeHost?: (
      nodeId: string,
      body: Schemas["ForgeAuthLoginRequest"],
    ) => Promise<Schemas["NodeForgeStatusResponse"]>;
    onLogoutForgeHost?: (
      nodeId: string,
      body: Schemas["ForgeAuthLogoutRequest"],
    ) => Promise<Schemas["NodeForgeStatusResponse"]>;
    agySharedApi?: AgySharedApi;
    onRestartAgy?: (nodeId: string, sessionId: string) => void;
    onLoadNodeSettings?: (
      nodeId: string,
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveNodeSettings?: (
      nodeId: string,
      body: Schemas["UpdateNodeSettingsRequest"],
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(),
    preferences,
    isPhone = false,
    initialSectionId = "delivery",
    initialFieldId = null,
    jiraLoginNodeId = null,
    session = null,
    activeNode,
    localNodeId = null,
    nodes = [],
    canReturnToSearch = false,
    onReturnToSearch,
    onOpenPeers,
    onOpenUpdates,
    updates,
    onRefreshNodes,
    onLoadHarnessLaunchConfig,
    onSaveHarnessLaunchConfig,
    atlassian,
    onAtlassianChanged,
    onLoadForgeStatus,
    onSaveForgeConfig,
    onLoginForgeHost,
    onLogoutForgeHost,
    agySharedApi,
    onRestartAgy,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onClose,
    onAfterClose,
  }: Props = $props();

  const uid = $props.id();
  const busyModeSelectId = `${uid}-busy-mode`;
  const busyModeDescId = `${uid}-busy-mode-desc`;
  const groupDefaultSelectId = `${uid}-group-default`;
  const groupDefaultDescId = `${uid}-group-default-desc`;
  const railSearchInputId = `${uid}-rail-search`;
  const undoPauseOwner = Symbol("settings-reset-undo");
  const LAUNCH_ENV_PLACEHOLDER =
    "HTTPS_PROXY=http://proxy:8080\nNO_PROXY=localhost,127.0.0.1";

  type SettingsResetTarget = "delivery" | "feed" | "readingFont" | "session";

  type SettingsToastPayload =
    | {
        readonly kind: "section_reset";
        readonly batch: SectionResetBatch;
      }
    | {
        readonly kind: "single_change";
        readonly spec: SinglePreferenceUndoSpec;
      }
    | {
        readonly kind: "harness_launch_save";
        readonly nodeId: string;
        readonly previous: Schemas["UpdateHarnessLaunchConfigRequest"];
      }
    | {
        readonly kind: "reverted";
      };

  type HarnessLaunchEntry = Schemas["HarnessLaunchEntry"];
  interface HarnessLaunchDraft {
    commandText: string;
    envText: string;
  }

  let dialogEl = $state<HTMLElement | null>(null);
  let paneEl = $state<HTMLDivElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);
  let railSearchEl = $state<HTMLInputElement | null>(null);
  let undoToastEl = $state<HTMLDivElement | null>(null);
  let activeSection = $state<SettingsSectionId>("delivery");
  let selectedNodeId = $state<string | null>(null);
  let railQuery = $state("");
  let mobileShowingNav = $state(false);
  let highlightedFieldId = $state<string | null>(null);
  let confirmingResetSection = $state<SettingsResetTarget | null>(null);
  let pendingLeaveAction = $state<(() => void) | null>(null);
  let undoConflictNotice = $state<string | null>(null);

  const resetUndoTimer = new VisibleUndoTimer<SettingsToastPayload>();
  let wasOpen = false;

  onDestroy(() => {
    resetUndoTimer.destroy();
  });

  $effect(() => {
    if (!undoToastEl) return;
    return () => {
      untrack(() => {
        resetUndoTimer.setHover(false, undoPauseOwner);
        resetUndoTimer.setFocus(false, undoPauseOwner);
      });
    };
  });

  $effect(() => {
    if (!open) {
      wasOpen = false;
      confirmingResetSection = null;
      pendingLeaveAction = null;
      highlightedFieldId = null;
      railQuery = "";
      mobileShowingNav = false;
      undoConflictNotice = null;
      untrack(() => {
        resetUndoTimer.setHover(false, undoPauseOwner);
        resetUndoTimer.setFocus(false, undoPauseOwner);
        resetUndoTimer.dismiss();
        resetLaunchConfigState();
        remoteNodeSettingsById = {};
        resetRemotePermState();
      });
      return;
    }
    if (wasOpen) return;
    wasOpen = true;
    untrack(() => {
      activeSection = initialSectionId;
      highlightedFieldId = initialFieldId;
      mobileShowingNav = false;
      if (initialSectionId === "nodes") {
        if (initialFieldId?.startsWith("node:")) {
          selectedNodeId = initialFieldId.slice("node:".length);
        } else {
          selectedNodeId = jiraLoginNodeId ?? activeNode?.nodeId ?? nodes[0]?.nodeId ?? null;
        }
      } else if (!selectedNodeId && nodes.length > 0) {
        selectedNodeId = activeNode?.nodeId ?? nodes[0]?.nodeId ?? null;
      }
    });
  });

  $effect(() => {
    const fieldId = highlightedFieldId;
    const currentNode = selectedNodeId;
    const isLaunchReady = launchLoaded;
    if (!open || !fieldId || !dialogEl) return;
    void currentNode;
    void isLaunchReady;
    let cancelled = false;
    void tick().then(() => {
      if (cancelled) return;
      const scrollTarget = () => {
        if (cancelled) return;
        const target = dialogEl?.querySelector<HTMLElement>(
          `[data-setting-field="${fieldId}"]`,
        );
        target?.scrollIntoView?.({ block: "start" });
      };
      scrollTarget();
      if (typeof requestAnimationFrame === "function") {
        requestAnimationFrame(scrollTarget);
      }
    });
    return () => {
      cancelled = true;
    };
  });

  $effect(() => {
    if (!open || activeSection !== "nodes" || !updates) return;
    const node = selectedNode;
    if (!node || node.state !== "online" || node.supportsUpdates !== true) return;
    untrack(() => {
      void updates.refreshStatuses([node]);
    });
  });

  const FORGE_SEARCH_RE = /(github|gitlab|\bgh\b|\bglab\b|crq|forge|интеграц)/i;
  const AUTO_RENAME_SEARCH_RE =
    /(автопереименован|переименован|перегенерир|auto-?rename|\brename\b|\btitle\b|заголов)/i;

  function integrationField(query: string) {
    if (/(jira|confluence|atlassian|mcp|cloud|data center|джира|конфлюенс)/i.test(query)) return "nodes.atlassian";
    if (AUTO_RENAME_SEARCH_RE.test(query)) return "nodes.autoRename";
    return FORGE_SEARCH_RE.test(query) ? "nodes.forgeIntegrations" : null;
  }

  $effect(() => {
    const q = railNeedle;
    const field = integrationField(q);
    if (!open || !field) return;
    untrack(() => {
      if (activeSection !== "nodes") {
        activeSection = "nodes";
      }
      if (!selectedNodeId && nodes.length > 0) {
        selectedNodeId = activeNode?.nodeId ?? nodes[0]?.nodeId ?? null;
      }
      highlightedFieldId = field;
    });
  });

  const readingFont = $derived(preferences.readingFont);
  const feedColumnWidth = $derived(preferences.feedColumnWidth);
  const notificationsEnabled = $derived(preferences.notificationsEnabled);
  const notificationsSound = $derived(preferences.notificationsSound);
  const harnessDefaultModes = $derived(preferences.harnessDefaultModes);
  const permissionRules = $derived(preferences.permissionRules);
  let remoteNodeSettingsById = $state<
    Record<string, Schemas["NodeSettingsResponse"]>
  >({});
  let remotePermNodeId = $state<string | null>(null);
  const remotePermState = $derived(
    remotePermNodeId ? (remoteNodeSettingsById[remotePermNodeId] ?? null) : null,
  );
  let remotePermLoading = $state(false);
  let remotePermSaving = $state(false);
  let remotePermError = $state<string | null>(null);
  let remotePermReqSeq = 0;
  let browserNotifPermission = $state<NotificationPermission | "unsupported">(
    getBrowserNotificationPermission(),
  );
  let notifRequestBusy = $state(false);
  let permRuleHarness = $state<string>("codex");
  let sharedSavedFor = $state<string | null>(null);
  let permRuleKind = $state<"allow" | "deny">("allow");
  let permRuleDraft = $state<string>("");
  let nodeRefreshing = $state(false);
  let nodeNameDrafts = $state<Record<string, string>>({});

  $effect(() => {
    if (!open) {
      sharedSavedFor = null;
      return;
    }
    browserNotifPermission = getBrowserNotificationPermission();
    if (session?.harness) {
      const h = session.harness.toLowerCase();
      if (PERMISSION_RULE_HARNESSES.includes(h)) {
        untrack(() => {
          permRuleHarness = h;
        });
      }
    }
  });

  let launchConfigNodeId = $state<string | null>(null);
  let launchEntries = $state<HarnessLaunchEntry[]>([]);
  let launchDrafts = $state<Record<string, HarnessLaunchDraft>>({});
  let launchLoading = $state(false);
  let launchLoaded = $state(false);
  let launchLoadError = $state<string | null>(null);
  let launchSaving = $state(false);
  let launchSaveError = $state<string | null>(null);
  let launchRequestSeq = 0;
  let launchSaveSeq = 0;

  function resetLaunchConfigState(): void {
    launchRequestSeq += 1;
    launchSaveSeq += 1;
    launchConfigNodeId = null;
    launchEntries = [];
    launchDrafts = {};
    launchLoading = false;
    launchLoaded = false;
    launchLoadError = null;
    launchSaving = false;
    launchSaveError = null;
  }

  function buildDraftsFromEntries(
    entries: readonly HarnessLaunchEntry[],
  ): Record<string, HarnessLaunchDraft> {
    const drafts: Record<string, HarnessLaunchDraft> = {};
    for (const entry of entries) {
      drafts[entry.harness] = {
        commandText: formatLaunchCommand(entry.command),
        envText: formatLaunchEnv(entry.env),
      };
    }
    return drafts;
  }

  function buildRequestFromEntries(
    entries: readonly HarnessLaunchEntry[],
  ): Schemas["UpdateHarnessLaunchConfigRequest"] {
    const harnesses: Schemas["UpdateHarnessLaunchConfigRequest"]["harnesses"] = {};
    for (const entry of entries) {
      harnesses[entry.harness] = {
        command: [...entry.command],
        env: { ...entry.env },
      };
    }
    return { harnesses };
  }

  function stringArraysEqual(a: readonly string[], b: readonly string[]): boolean {
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i += 1) {
      if (a[i] !== b[i]) return false;
    }
    return true;
  }

  function stringRecordsEqual(
    a: Record<string, string>,
    b: Record<string, string>,
  ): boolean {
    const keysA = Object.keys(a);
    const keysB = Object.keys(b);
    if (keysA.length !== keysB.length) return false;
    for (const key of keysA) {
      if (!Object.hasOwn(b, key) || a[key] !== b[key]) return false;
    }
    return true;
  }

  async function loadHarnessLaunchConfig(nodeId: string): Promise<void> {
    if (!onLoadHarnessLaunchConfig) return;
    const seq = ++launchRequestSeq;
    launchConfigNodeId = nodeId;
    launchEntries = [];
    launchDrafts = {};
    launchLoading = true;
    launchLoaded = false;
    launchLoadError = null;
    launchSaveError = null;
    try {
      const res = await onLoadHarnessLaunchConfig(nodeId);
      if (seq !== launchRequestSeq || !open) return;
      const entries = res.harnesses ?? [];
      launchEntries = entries;
      launchDrafts = buildDraftsFromEntries(entries);
      launchLoaded = true;
    } catch (err) {
      if (seq !== launchRequestSeq || !open) return;
      launchLoadError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки запуска сред.";
    } finally {
      if (seq === launchRequestSeq) {
        launchLoading = false;
      }
    }
  }

  function getSavedNodeName(node: NodeInfo): string {
    return preferences.getNodeDisplayName(node);
  }

  function getNodeNameDraft(node: NodeInfo): string {
    return Object.hasOwn(nodeNameDrafts, node.nodeId)
      ? nodeNameDrafts[node.nodeId]!
      : getSavedNodeName(node);
  }

  function setNodeNameDraft(nodeId: string, value: string): void {
    nodeNameDrafts = { ...nodeNameDrafts, [nodeId]: value };
  }

  function openSingleUndoToast(spec: SinglePreferenceUndoSpec): void {
    undoConflictNotice = null;
    resetUndoTimer.open({ kind: "single_change", spec });
  }

  function saveNodeName(node: NodeInfo): void {
    const prevAlias = preferences.nodeAliases[node.nodeId] ?? "";
    const nextDraft = getNodeNameDraft(node);
    preferences.setNodeAlias(node.nodeId, nextDraft, node.name);
    const nextAlias = preferences.nodeAliases[node.nodeId] ?? "";
    const nextDrafts = { ...nodeNameDrafts };
    delete nextDrafts[node.nodeId];
    nodeNameDrafts = nextDrafts;
    if (nextAlias !== prevAlias) {
      openSingleUndoToast({
        field: "nodeAlias",
        nodeId: node.nodeId,
        defaultName: node.name,
        previousValue: prevAlias,
        expectedValue: nextAlias,
      });
    }
  }

  function setReadingFont(next: ReadingFontPreference): void {
    const validated = parseReadingFont(next);
    const prev = preferences.readingFont;
    preferences.setReadingFont(validated);
    confirmingResetSection = null;
    if (validated !== prev) {
      openSingleUndoToast({
        field: "readingFont",
        previousValue: prev,
        expectedValue: validated,
      });
    }
  }

  function setFeedColumnWidth(next: FeedColumnWidthPreference): void {
    const validated = parseFeedColumnWidth(next);
    const prev = preferences.feedColumnWidth;
    preferences.setFeedColumnWidth(validated);
    confirmingResetSection = null;
    if (validated !== prev) {
      openSingleUndoToast({
        field: "feedColumnWidth",
        previousValue: prev,
        expectedValue: validated,
      });
    }
  }

  async function handleToggleNotificationsEnabled(next: boolean): Promise<void> {
    const prev = preferences.notificationsEnabled;
    if (next && browserNotifPermission === "default") {
      notifRequestBusy = true;
      try {
        browserNotifPermission = await requestBrowserNotificationPermission();
      } finally {
        notifRequestBusy = false;
      }
    }
    preferences.setNotificationsEnabled(next);
    confirmingResetSection = null;
    if (next !== prev) {
      openSingleUndoToast({
        field: "notificationsEnabled",
        previousValue: prev,
        expectedValue: next,
      });
    }
  }

  function handleToggleNotificationsSound(next: boolean): void {
    const prev = preferences.notificationsSound;
    preferences.setNotificationsSound(next);
    confirmingResetSection = null;
    if (next !== prev) {
      openSingleUndoToast({
        field: "notificationsSound",
        previousValue: prev,
        expectedValue: next,
      });
    }
  }

  async function handleRequestBrowserNotifPermission(): Promise<void> {
    notifRequestBusy = true;
    try {
      browserNotifPermission = await requestBrowserNotificationPermission();
    } finally {
      notifRequestBusy = false;
    }
  }

  function setRemoteNodeSettings(
    nodeId: string,
    next: Schemas["NodeSettingsResponse"] | null,
  ): void {
    if (next === null) {
      if (!Object.hasOwn(remoteNodeSettingsById, nodeId)) return;
      const copy = { ...remoteNodeSettingsById };
      delete copy[nodeId];
      remoteNodeSettingsById = copy;
      return;
    }
    remoteNodeSettingsById = {
      ...remoteNodeSettingsById,
      [nodeId]: next,
    };
  }

  function handleRemoteSettingsUpdated(
    nodeId: string,
    updated: Schemas["NodeSettingsResponse"] | null,
  ): void {
    if (!open) return;
    setRemoteNodeSettings(nodeId, updated);
    if (updated !== null && remotePermNodeId === nodeId) {
      remotePermError = null;
    }
  }

  function resetRemotePermState(): void {
    remotePermReqSeq += 1;
    remotePermNodeId = null;
    remotePermLoading = false;
    remotePermSaving = false;
    remotePermError = null;
  }

  async function saveRemotePermissionRules(
    nextRules: Record<string, { allow: string[]; deny: string[] }>,
  ): Promise<void> {
    if (!permTargetNode || !onSaveNodeSettings || !remotePermState || !remotePermReady) return;
    const nodeId = permTargetNode.nodeId;
    const currentState = remotePermState;
    const reqSeq = remotePermReqSeq;
    remotePermSaving = true;
    remotePermError = null;
    try {
      const updated = await onSaveNodeSettings(nodeId, {
        expectedVersion: currentState.version,
        settings: {
          ...currentState.settings,
          permissionRules: nextRules,
        },
      });
      if (reqSeq === remotePermReqSeq && remotePermNodeId === nodeId && open) {
        setRemoteNodeSettings(nodeId, updated);
      }
    } catch (err) {
      if (reqSeq === remotePermReqSeq && remotePermNodeId === nodeId && open) {
        remotePermError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось сохранить правила на удалённом узле.";
      }
    } finally {
      if (reqSeq === remotePermReqSeq) {
        remotePermSaving = false;
      }
    }
  }

  function handleAddPermissionRule(): void {
    const pattern = permRuleDraft.trim();
    if (!pattern) return;
    if (isRemotePermTarget) {
      if (!remotePermReady || !remotePermState || remotePermSaving) return;
      const key = permRuleHarness.trim().toLowerCase();
      const existing = remotePermState.settings.permissionRules ?? {};
      const cur = existing[key] ?? { allow: [], deny: [] };
      const list = permRuleKind === "allow" ? cur.allow : cur.deny;
      if (list.includes(pattern)) return;
      const nextRules: Record<string, { allow: string[]; deny: string[] }> = {};
      for (const [k, v] of Object.entries(existing)) {
        nextRules[k] = { allow: [...v.allow], deny: [...v.deny] };
      }
      nextRules[key] =
        permRuleKind === "allow"
          ? { allow: [...cur.allow, pattern], deny: [...cur.deny] }
          : { allow: [...cur.allow], deny: [...cur.deny, pattern] };
      permRuleDraft = "";
      void saveRemotePermissionRules(nextRules);
      return;
    }
    if (preferences.addPermissionRule(permRuleHarness, permRuleKind, pattern)) {
      permRuleDraft = "";
      confirmingResetSection = null;
    }
  }

  function handleRemovePermissionRule(
    kind: "allow" | "deny",
    pattern: string,
  ): void {
    if (isRemotePermTarget) {
      if (!remotePermReady || !remotePermState || remotePermSaving) return;
      const key = permRuleHarness.trim().toLowerCase();
      const existing = remotePermState.settings.permissionRules ?? {};
      const cur = existing[key];
      if (!cur) return;
      const nextRules: Record<string, { allow: string[]; deny: string[] }> = {};
      for (const [k, v] of Object.entries(existing)) {
        nextRules[k] = { allow: [...v.allow], deny: [...v.deny] };
      }
      const nextAllow =
        kind === "allow" ? cur.allow.filter((p) => p !== pattern) : [...cur.allow];
      const nextDeny =
        kind === "deny" ? cur.deny.filter((p) => p !== pattern) : [...cur.deny];
      if (nextAllow.length === 0 && nextDeny.length === 0) {
        delete nextRules[key];
      } else {
        nextRules[key] = { allow: nextAllow, deny: nextDeny };
      }
      void saveRemotePermissionRules(nextRules);
      return;
    }
    preferences.removePermissionRule(permRuleHarness, kind, pattern);
    confirmingResetSection = null;
  }

  function setHarnessDefaultMode(harness: string, mode: string): void {
    const prevValue = preferences.harnessDefaultModes[harness] ?? "";
    preferences.setHarnessDefaultMode(harness, mode);
    confirmingResetSection = null;
    const nextValue = preferences.harnessDefaultModes[harness] ?? "";
    if (nextValue !== prevValue) {
      openSingleUndoToast({
        field: "harnessDefaultMode",
        harness,
        previousValue: prevValue,
        expectedValue: nextValue,
      });
    }
  }

  const BUSY_OPTIONS: readonly {
    readonly value: BusySubmitPreference;
    readonly label: string;
    readonly desktopDescription: string;
    readonly touchDescription: string;
  }[] = [
    {
      value: "steer",
      label: "Уточнить сейчас",
      desktopDescription:
        "Агент получит сообщение между шагами текущего хода. ⌘ Enter отправит другим способом.",
      touchDescription:
        "Агент получит сообщение между шагами текущего хода. Удержание кнопки откроет разовый выбор.",
    },
    {
      value: "queue",
      label: "Поставить в очередь",
      desktopDescription:
        "Сообщение пойдёт после текущего хода. ⌘ Enter отправит другим способом.",
      touchDescription:
        "Сообщение пойдёт после текущего хода. Удержание кнопки откроет разовый выбор.",
    },
  ];

  const GROUP_DEFAULT_OPTIONS: readonly {
    readonly value: ActionGroupDefaultPreference;
    readonly label: string;
    readonly description: string;
  }[] = [
    {
      value: "collapsed",
      label: "Свёрнуты",
      description:
        "Группы шагов исполнителя показаны одной строкой до явного раскрытия.",
    },
    {
      value: "expanded",
      label: "Развёрнуты",
      description:
        "Группы шагов открыты по умолчанию. Явное сворачивание в разговоре сохраняется.",
    },
  ];

  const BROWSER_SECTIONS = SETTINGS_SECTIONS.filter((s) => s.id !== "nodes");

  const activeBusyOption = $derived(
    BUSY_OPTIONS.find((opt) => opt.value === preferences.busySubmitMode) ??
      BUSY_OPTIONS[0],
  );
  const activeGroupOption = $derived(
    GROUP_DEFAULT_OPTIONS.find(
      (opt) => opt.value === preferences.actionGroupDefault,
    ) ?? GROUP_DEFAULT_OPTIONS[0],
  );
  const useTouchHint = $derived(isPhone || isTouchPhoneInput(isPhone));
  const activeBusyDescription = $derived(
    useTouchHint
      ? activeBusyOption.touchDescription
      : activeBusyOption.desktopDescription,
  );

  const deliveryModifiedFields = $derived(
    preferences.getModifiedFieldsForSection("delivery", ["busySubmitMode"]),
  );
  const feedModifiedFields = $derived(
    preferences.getModifiedFieldsForSection("display", ["actionGroupDefault"]),
  );
  const readingFontModifiedFields = $derived(
    preferences.getModifiedFieldsForSection("display", [
      "readingFont",
      "feedColumnWidth",
    ]),
  );
  const sessionModifiedFields = $derived(
    preferences.getModifiedFieldsForSection("session"),
  );

  const duplicateNodeNames = $derived.by<Record<string, true>>(() => {
    const counts: Record<string, number> = Object.create(null);
    for (const n of nodes) {
      const k = n.name.trim().toLowerCase();
      counts[k] = (counts[k] ?? 0) + 1;
    }
    const dupes: Record<string, true> = Object.create(null);
    for (const [k, c] of Object.entries(counts)) {
      if (c > 1) dupes[k] = true;
    }
    return dupes;
  });

  // Never offer a different node's login form if the composer target disappears.
  const selectedNode = $derived(
    nodes.find((n) => n.nodeId === selectedNodeId) ??
      (jiraLoginNodeId ? null : activeNode ?? nodes[0] ?? null),
  );
  const isSelectedNodeOnline = $derived(selectedNode?.state === "online");
  const accessNode = $derived(activeNode ?? selectedNode);
  const permTargetNode = $derived(accessNode ?? null);
  const effectiveLocalNodeId = $derived(
    localNodeId ?? preferences.serverSyncNodeId ?? null,
  );
  const isSelectedNodeLocal = $derived(
    Boolean(
      selectedNode &&
        (effectiveLocalNodeId !== null
          ? selectedNode.nodeId === effectiveLocalNodeId
          : selectedNode.role === "local"),
    ),
  );
  const isRemotePermTarget = $derived(
    Boolean(
      permTargetNode &&
        (effectiveLocalNodeId !== null
          ? permTargetNode.nodeId !== effectiveLocalNodeId
          : permTargetNode.role !== "local"),
    ),
  );
  const remoteSupportsNodeSettings = $derived(
    Boolean(
      isRemotePermTarget &&
        permTargetNode?.supportsNodeSettings &&
        onLoadNodeSettings &&
        onSaveNodeSettings,
    ),
  );
  const isRemotePermNode = $derived(isRemotePermTarget && remoteSupportsNodeSettings);
  const remotePermReady = $derived(
    Boolean(
      isRemotePermNode &&
        permTargetNode?.state === "online" &&
        remotePermNodeId === permTargetNode.nodeId &&
        remotePermState !== null,
    ),
  );
  const permRulesReadOnly = $derived(
    isRemotePermTarget &&
      (!remotePermReady || remotePermLoading || remotePermSaving),
  );
  const effectivePermissionRules = $derived.by(() => {
    if (isRemotePermTarget) {
      return remotePermReady
        ? (remotePermState!.settings.permissionRules ?? {})
        : {};
    }
    return permissionRules;
  });

  const PERMISSION_RULE_HARNESSES = $derived.by(() => {
    const out = ["codex", "agy", "pi"];
    const seen: Record<string, true> = Object.create(null);
    for (const h of out) seen[h] = true;
    for (const cap of accessNode?.capabilities ?? []) {
      const h = cap.harness?.toLowerCase();
      if (h && !seen[h]) {
        seen[h] = true;
        out.push(h);
      }
    }
    for (const key of Object.keys(effectivePermissionRules)) {
      if (key && !seen[key]) {
        seen[key] = true;
        out.push(key);
      }
    }
    return out;
  });

  const showShared = $derived(permRuleHarness === "agy");
  const activeHarnessRules = $derived(
    effectivePermissionRules[permRuleHarness] ?? { allow: [], deny: [] },
  );

  async function loadRemotePermissionSettings(nodeId: string): Promise<void> {
    if (!onLoadNodeSettings) return;
    const seq = ++remotePermReqSeq;
    remotePermNodeId = nodeId;
    setRemoteNodeSettings(nodeId, null);
    remotePermLoading = true;
    remotePermError = null;
    try {
      const res = await onLoadNodeSettings(nodeId);
      if (seq !== remotePermReqSeq || !open) return;
      setRemoteNodeSettings(nodeId, res);
    } catch (err) {
      if (seq !== remotePermReqSeq || !open) return;
      setRemoteNodeSettings(nodeId, null);
      remotePermError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить правила разрешений удалённого узла.";
    } finally {
      if (seq === remotePermReqSeq) {
        remotePermLoading = false;
      }
    }
  }

  $effect(() => {
    if (!open || activeSection !== "session" || !isRemotePermTarget || !permTargetNode) {
      return;
    }
    const targetId = permTargetNode.nodeId;
    if (!isRemotePermNode || permTargetNode.state !== "online") {
      untrack(() => {
        setRemoteNodeSettings(targetId, null);
        if (remotePermNodeId !== null || remotePermLoading || remotePermError !== null) {
          resetRemotePermState();
        }
      });
      return;
    }
    untrack(() => {
      if (remotePermNodeId !== targetId) {
        if (Object.hasOwn(remoteNodeSettingsById, targetId)) {
          remotePermNodeId = targetId;
          remotePermError = null;
          return;
        }
        void loadRemotePermissionSettings(targetId);
        return;
      }
      if (remotePermLoading || remotePermState !== null || remotePermError !== null) {
        return;
      }
      void loadRemotePermissionSettings(targetId);
    });
  });

  $effect(() => {
    if (!open || activeSection !== "nodes" || !onLoadHarnessLaunchConfig) return;
    const node = selectedNode;
    if (!node) return;
    if (node.state !== "online") {
      untrack(() => {
        if (launchConfigNodeId !== node.nodeId) {
          launchRequestSeq += 1;
          launchConfigNodeId = node.nodeId;
          launchEntries = [];
          launchDrafts = {};
          launchLoading = false;
          launchLoaded = false;
          launchLoadError = null;
          launchSaveError = null;
        } else if (launchLoading) {
          launchRequestSeq += 1;
          launchLoading = false;
        }
      });
      return;
    }
    untrack(() => {
      if (
        launchConfigNodeId === node.nodeId &&
        (launchLoading || launchLoaded || launchLoadError !== null)
      ) {
        return;
      }
      void loadHarnessLaunchConfig(node.nodeId);
    });
  });

  const launchParsedByHarness = $derived.by(() => {
    const byHarness: Record<
      string,
      {
        command: string[];
        env: Record<string, string>;
        commandError: string | null;
        envError: string | null;
        dirty: boolean;
        hasSavedCustom: boolean;
      }
    > = {};
    for (const entry of launchEntries) {
      const draft = launchDrafts[entry.harness] ?? {
        commandText: formatLaunchCommand(entry.command),
        envText: formatLaunchEnv(entry.env),
      };
      const cmd = parseLaunchCommand(draft.commandText);
      const env = parseLaunchEnv(draft.envText);
      const dirty =
        !cmd.ok ||
        !env.ok ||
        !stringArraysEqual(cmd.argv, entry.command) ||
        !stringRecordsEqual(env.env, entry.env);
      byHarness[entry.harness] = {
        command: cmd.ok ? cmd.argv : [],
        env: env.ok ? env.env : {},
        commandError: cmd.ok ? null : cmd.error,
        envError: env.ok ? null : env.error,
        dirty,
        hasSavedCustom:
          entry.command.length > 0 || Object.keys(entry.env).length > 0,
      };
    }
    return byHarness;
  });

  const launchHasErrors = $derived(
    launchEntries.some((entry) => {
      const parsed = launchParsedByHarness[entry.harness];
      return Boolean(parsed && (parsed.commandError || parsed.envError));
    }),
  );

  const launchDirty = $derived(
    launchEntries.some((entry) => Boolean(launchParsedByHarness[entry.harness]?.dirty)),
  );

  const launchHasSavedConfig = $derived(
    launchEntries.some((entry) =>
      Boolean(launchParsedByHarness[entry.harness]?.hasSavedCustom),
    ),
  );

  function updateLaunchDraft(
    harness: string,
    field: "commandText" | "envText",
    value: string,
  ): void {
    const current = launchDrafts[harness] ?? { commandText: "", envText: "" };
    launchDrafts = {
      ...launchDrafts,
      [harness]: {
        ...current,
        [field]: value,
      },
    };
    launchSaveError = null;
  }

  function handleResetOrClearLaunchDraft(): void {
    launchSaveError = null;
    if (launchDirty) {
      launchDrafts = buildDraftsFromEntries(launchEntries);
      return;
    }
    if (launchHasSavedConfig) {
      const cleared: Record<string, HarnessLaunchDraft> = {};
      for (const entry of launchEntries) {
        cleared[entry.harness] = { commandText: "", envText: "" };
      }
      launchDrafts = cleared;
    }
  }

  async function saveHarnessLaunchConfig(): Promise<void> {
    if (
      !selectedNode ||
      selectedNode.state !== "online" ||
      !onSaveHarnessLaunchConfig ||
      launchSaving ||
      !launchLoaded ||
      !launchDirty ||
      launchHasErrors
    ) {
      return;
    }
    const nodeId = selectedNode.nodeId;
    const previous = buildRequestFromEntries(launchEntries);
    const harnesses: Schemas["UpdateHarnessLaunchConfigRequest"]["harnesses"] = {};
    for (const entry of launchEntries) {
      const parsed = launchParsedByHarness[entry.harness];
      harnesses[entry.harness] = {
        command: parsed ? [...parsed.command] : [...entry.command],
        env: parsed ? { ...parsed.env } : { ...entry.env },
      };
    }
    const saveSeq = ++launchSaveSeq;
    launchSaving = true;
    launchSaveError = null;
    try {
      const updated = await onSaveHarnessLaunchConfig(nodeId, { harnesses });
      if (open && launchConfigNodeId === nodeId && saveSeq === launchSaveSeq) {
        const entries = updated.harnesses ?? [];
        launchEntries = entries;
        launchDrafts = buildDraftsFromEntries(entries);
        launchLoaded = true;
      }
      try {
        await onRefreshNodes?.({ refresh: true });
      } catch {
        // Save succeeded; node catalog will catch up on the next refresh.
      }
      if (open && saveSeq === launchSaveSeq) {
        undoConflictNotice = null;
        resetUndoTimer.open({
          kind: "harness_launch_save",
          nodeId,
          previous,
        });
      }
    } catch (err) {
      if (open && launchConfigNodeId === nodeId && saveSeq === launchSaveSeq) {
        launchSaveError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось сохранить настройки запуска сред.";
      }
    } finally {
      if (saveSeq === launchSaveSeq) {
        launchSaving = false;
      }
    }
  }

  async function revertHarnessLaunchSave(
    nodeId: string,
    previous: Schemas["UpdateHarnessLaunchConfigRequest"],
  ): Promise<void> {
    if (!onSaveHarnessLaunchConfig || launchSaving) return;
    const saveSeq = ++launchSaveSeq;
    launchSaving = true;
    launchSaveError = null;
    try {
      const reverted = await onSaveHarnessLaunchConfig(nodeId, previous);
      if (open && launchConfigNodeId === nodeId && saveSeq === launchSaveSeq) {
        const entries = reverted.harnesses ?? [];
        launchEntries = entries;
        launchDrafts = buildDraftsFromEntries(entries);
        launchLoaded = true;
      }
      try {
        await onRefreshNodes?.({ refresh: true });
      } catch {
        // Revert succeeded; node catalog will catch up on the next refresh.
      }
      if (open && saveSeq === launchSaveSeq) {
        undoConflictNotice = null;
        resetUndoTimer.open({ kind: "reverted" }, 2500);
      }
    } catch (err) {
      if (open && launchConfigNodeId === nodeId && saveSeq === launchSaveSeq) {
        launchSaveError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось вернуть прежние настройки запуска сред.";
      }
    } finally {
      if (saveSeq === launchSaveSeq) {
        launchSaving = false;
      }
    }
  }

  const railNeedle = $derived(railQuery.trim().toLowerCase());

  const filteredBrowserSections = $derived.by(() => {
    if (!railNeedle) return BROWSER_SECTIONS;
    return BROWSER_SECTIONS.filter((section) => {
      const sectionHaystack = [
        section.title,
        section.description,
        section.scopeLabel,
        section.id === "delivery" ? "отправка лента действия" : "",
        section.id === "display" ? "тема шрифт плотность лента" : "",
        section.id === "session" ? "доступ права модель глубина сессия" : "",
      ]
        .join(" ")
        .toLowerCase();
      if (sectionHaystack.includes(railNeedle)) return true;
      return SETTINGS_FIELDS.some(
        (field) =>
          field.sectionId === section.id &&
          [field.label, field.description, ...field.keywords]
            .join(" ")
            .toLowerCase()
            .includes(railNeedle),
      );
    });
  });

  const filteredNodes = $derived.by(() => {
    if (!railNeedle) return nodes;
    return nodes.filter((node) => {
      const haystack = [
        getSavedNodeName(node),
        node.name,
        node.nodeId,
        node.role,
        node.role === "local" ? "локальный этот mac" : "удалённый",
        "узлы узел машины подключения устройства браузеры телефон QR-код peers обновления обновление проверить версия релиз update updates channel edge stable автопереименование переименование перегенерировать название заголовок auto-rename autorename rename title regenerate запуск сред прокси proxy http_proxy https_proxy all_proxy env переменные окружения лаунчер обёртка wrapper бинарь команда agy codex pi github gitlab gh glab pr mr crq ci pipeline токен token интеграции запросы jira confluence atlassian mcp cloud data center джира конфлюенс",
      ]
        .join(" ")
        .toLowerCase();
      return haystack.includes(railNeedle);
    });
  });

  const breadcrumbCurrent = $derived.by(() => {
    if (activeSection === "nodes") {
      return selectedNode ? getSavedNodeName(selectedNode) : "Узлы";
    }
    return (
      SETTINGS_SECTIONS.find((s) => s.id === activeSection)?.title ?? "Общие"
    );
  });

  function prefersReducedMotion(): boolean {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
      return false;
    }
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  const undoEntry = $derived(resetUndoTimer.entry);
  const undoProgressPercent = $derived.by(() => {
    if (!undoEntry) return 0;
    const ratio = Math.max(
      0,
      Math.min(1, undoEntry.remainingMs / undoEntry.durationMs),
    );
    if (prefersReducedMotion()) {
      return (Math.ceil(ratio * 13) / 13) * 100;
    }
    return Math.round(ratio * 100);
  });

  function shortNodeId(id: string): string {
    return id.length > 8 ? id.slice(-8) : id;
  }

  function handleBusyModeChange(event: Event): void {
    const target = event.currentTarget as HTMLSelectElement;
    const prev = preferences.busySubmitMode;
    const next = parseBusySubmitPreference(target.value);
    preferences.setBusySubmitMode(next);
    confirmingResetSection = null;
    if (next !== prev) {
      openSingleUndoToast({
        field: "busySubmitMode",
        previousValue: prev,
        expectedValue: next,
      });
    }
  }

  function handleGroupDefaultChange(event: Event): void {
    const target = event.currentTarget as HTMLSelectElement;
    const prev = preferences.actionGroupDefault;
    const next = parseActionGroupDefault(target.value);
    preferences.setActionGroupDefault(next);
    confirmingResetSection = null;
    if (next !== prev) {
      openSingleUndoToast({
        field: "actionGroupDefault",
        previousValue: prev,
        expectedValue: next,
      });
    }
  }

  function requestLeaveOrRun(action: () => void): void {
    if (confirmingResetSection !== null) {
      pendingLeaveAction = action;
      return;
    }
    action();
  }

  function selectSection(next: SettingsSectionId): void {
    requestLeaveOrRun(() => {
      activeSection = next;
      highlightedFieldId = null;
      confirmingResetSection = null;
      pendingLeaveAction = null;
      mobileShowingNav = false;
      if (paneEl) {
        paneEl.scrollTop = 0;
      }
    });
  }

  function selectNode(nodeId: string): void {
    requestLeaveOrRun(() => {
      activeSection = "nodes";
      selectedNodeId = nodeId;
      highlightedFieldId = integrationField(railNeedle);
      confirmingResetSection = null;
      pendingLeaveAction = null;
      mobileShowingNav = false;
      if (paneEl) {
        paneEl.scrollTop = 0;
      }
    });
  }

  function startResetPreview(targetSection: SettingsResetTarget): void {
    const modified =
      targetSection === "delivery"
        ? deliveryModifiedFields
        : targetSection === "session"
          ? sessionModifiedFields
          : targetSection === "feed"
            ? feedModifiedFields
            : readingFontModifiedFields;
    if (modified.length === 0) return;
    undoConflictNotice = null;
    confirmingResetSection = targetSection;
  }

  function confirmSectionReset(): void {
    if (!confirmingResetSection) return;
    const batch =
      confirmingResetSection === "feed"
        ? preferences.resetSection("display", ["actionGroupDefault"])
        : confirmingResetSection === "readingFont"
          ? preferences.resetSection("display", [
              "readingFont",
              "feedColumnWidth",
            ])
          : confirmingResetSection === "delivery"
            ? preferences.resetSection("delivery", ["busySubmitMode"])
            : preferences.resetSection(confirmingResetSection);
    confirmingResetSection = null;
    pendingLeaveAction = null;
    if (batch) {
      undoConflictNotice = null;
      resetUndoTimer.open({ kind: "section_reset", batch });
    }
  }

  function handleUndoToastAction(): void {
    const current = resetUndoTimer.entry;
    if (!current) return;
    if (current.payload.kind === "section_reset") {
      const outcome = preferences.undoSectionReset(current.payload.batch);
      resetUndoTimer.dismiss(current.id);
      if (outcome.skippedConcurrent.length > 0) {
        undoConflictNotice =
          "Некоторые параметры были изменены параллельно (в этой или другой вкладке) и не были перезаписаны при отмене сброса.";
      } else {
        undoConflictNotice = null;
      }
      return;
    }
    if (current.payload.kind === "single_change") {
      const outcome = preferences.undoFieldChange(current.payload.spec);
      if (outcome.conflict) {
        resetUndoTimer.dismiss(current.id);
        undoConflictNotice =
          "Параметр был изменён параллельно (в этой или другой вкладке) и не был перезаписан при отмене.";
      } else {
        undoConflictNotice = null;
        resetUndoTimer.open({ kind: "reverted" }, 2500);
      }
      return;
    }
    if (current.payload.kind === "harness_launch_save") {
      if (launchSaving) return;
      const { nodeId, previous } = current.payload;
      resetUndoTimer.dismiss(current.id);
      void revertHarnessLaunchSave(nodeId, previous);
    }
  }

  function handleDialogKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (
      event.key === "/" &&
      !event.metaKey &&
      !event.ctrlKey &&
      !event.altKey
    ) {
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName;
      if (
        tag === "INPUT" ||
        tag === "TEXTAREA" ||
        tag === "SELECT" ||
        target?.isContentEditable
      ) {
        return;
      }
      event.preventDefault();
      if (isPhone) {
        mobileShowingNav = true;
      }
      void tick().then(() => {
        railSearchEl?.focus();
        railSearchEl?.select();
      });
    }
  }

  function handleRailSearchKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (event.key === "Escape" && railQuery.length > 0) {
      event.preventDefault();
      event.stopPropagation();
      railQuery = "";
      return;
    }
    if (event.key === "Enter") {
      if (filteredBrowserSections.length > 0) {
        event.preventDefault();
        selectSection(filteredBrowserSections[0]!.id);
      } else if (filteredNodes.length > 0) {
        event.preventDefault();
        selectNode(filteredNodes[0]!.nodeId);
      }
    }
  }

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (highlightedFieldId) {
      const control = dialogEl.querySelector<HTMLElement>(
        `[data-setting-field="${highlightedFieldId}"][tabindex="-1"], [data-setting-field="${highlightedFieldId}"] select:not(:disabled), [data-setting-field="${highlightedFieldId}"] input:not(:disabled), [data-setting-field="${highlightedFieldId}"] button:not(:disabled)`,
      );
      if (control) {
        restoreFocusWithoutTooltip(control);
        return;
      }
    }
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }
</script>

{#snippet resetPreviewBox(
  sectionLabel: string,
  changes: readonly LocalFieldChange[],
)}
  <div data-testid="settings-reset-preview" class="resetBoxM">
    <div class="resetTitleM">
      Сбросить изменённые параметры раздела «{sectionLabel}»?
    </div>
    <ul class="resetListM">
      {#each changes as change (change.field)}
        <li class="resetLineM">
          <span>{change.label}</span>
          <span>
            {formatLocalPreferenceValue(change.field, change.previousValue)}
            <span aria-hidden="true"> → </span>
            <strong>
              {formatLocalPreferenceValue(change.field, change.nextValue)}
            </strong>
          </span>
        </li>
      {/each}
    </ul>
    <div class="resetActionsM">
      <button
        type="button"
        data-testid="settings-reset-cancel-btn"
        class="noM"
        onclick={() => (confirmingResetSection = null)}
      >
        Отмена
      </button>
      <button
        type="button"
        data-testid="settings-reset-confirm-btn"
        class="goM"
        onclick={confirmSectionReset}
      >
        Сбросить
      </button>
    </div>
  </div>
{/snippet}

{#snippet feedActionsCard(resetTestId: string, showResetControls = true)}
  {@const highlighted = highlightedFieldId === "actionGroupDefault"}
  {@const expandedPreview = preferences.actionGroupDefault === "expanded"}
  <section class="secM" aria-labelledby="settings-feed-heading">
    <div class="secHeadM">
      <h3 id="settings-feed-heading">Лента</h3>
      {#if showResetControls && feedModifiedFields.length > 0 && confirmingResetSection !== "feed"}
        <button
          type="button"
          data-testid={resetTestId}
          class="txbM resetM"
          onclick={() => startResetPreview("feed")}
        >
          <span>Сбросить раздел</span>
        </button>
      {/if}
    </div>

    <div class="boxM">
      <div
        data-testid="pref-group-default-row"
        data-setting-field="actionGroupDefault"
        class="rowM {highlighted ? 'hitM' : ''}"
      >
        <div class="txtM">
          <label for={groupDefaultSelectId} class="ttlM">
            Действия в ленте
          </label>
          <p id={groupDefaultDescId} class="hintM">
            {activeGroupOption.description}
          </p>
        </div>

        <div class="ctlM">
          <div class="selM">
            <select
              id={groupDefaultSelectId}
              aria-describedby={groupDefaultDescId}
              data-testid="pref-group-default-select"
              value={preferences.actionGroupDefault}
              onchange={handleGroupDefaultChange}
            >
              {#each GROUP_DEFAULT_OPTIONS as option (option.value)}
                <option value={option.value}>{option.label}</option>
              {/each}
            </select>
            <span class="selChevM" aria-hidden="true">
              <Icon name="chevron-down" size={16} />
            </span>
          </div>
        </div>
      </div>

      <div
        data-testid="pref-feed-preview"
        data-group-mode={preferences.actionGroupDefault}
        class="exM feedSampleM"
      >
        <div class="capxM">Пример</div>

        <div class="exTurnsM">
          <div class="exTurnM">
            <div class="exTurnLabelM">Предыдущий ход</div>
            <div class="exStripM">
              <span aria-hidden="true" class="exTicksM">
                <i class="exTickBrightM"></i>
                <i></i>
              </span>
              <span class="exCountStrongM">2 шага</span>
              <span class="exToolsM">· bash, read</span>
              <Icon
                name={expandedPreview ? "chevron-down" : "chevron-right"}
                size={13}
                class="exChevM"
              />
            </div>

            {#if expandedPreview}
              <div class="exDetailListM">
                <div class="exDetailItemM">
                  <span aria-hidden="true" class="exDotM"></span>
                  <span class="exVerbM">READ</span>
                  <span class="exCmdTextM">stores/composer.ts</span>
                </div>
                <div class="exDetailItemM">
                  <span aria-hidden="true" class="exDotM"></span>
                  <span class="exVerbM">BASH</span>
                  <span class="exCmdTextM">git · status</span>
                </div>
              </div>
            {/if}
          </div>

          <div class="exTurnM">
            <div class="exTurnLabelM">Последний ход</div>
            <div class="exStripM">
              <span aria-hidden="true" class="exTicksM">
                <i class="exTickBrightM"></i>
              </span>
              <span>1 шаг</span>
              <span class="exToolsM">· bash</span>
              <Icon
                name={expandedPreview ? "chevron-down" : "chevron-right"}
                size={13}
                class="exChevM"
              />
            </div>

            {#if expandedPreview}
              <div class="exExpandedCardM">
                <div class="exExpandedHeadM">
                  <div class="exDetailItemM">
                    <span aria-hidden="true" class="exDotM"></span>
                    <span class="exVerbM">BASH</span>
                    <span class="exCmdTextM">npm · run test</span>
                  </div>
                  <div class="exExpandedMetaM">
                    <span class="exExitM">exit 0</span>
                    <span class="exMoreM">more</span>
                  </div>
                </div>

                <div class="exShellLineM">
                  <span class="exPromptM">$ </span>
                  <span class="exCmdTextM">npm</span> run test -- composer-persistence --run
                </div>

                <div class="exOutputBoxM">12 runs per scenario</div>
              </div>
            {/if}
          </div>
        </div>
      </div>
    </div>

    {#if showResetControls && confirmingResetSection === "feed" && feedModifiedFields.length > 0}
      {@render resetPreviewBox("Лента", feedModifiedFields)}
    {/if}
  </section>
{/snippet}

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) {
      if (confirmingResetSection !== null) {
        open = true;
        pendingLeaveAction = () => {
          confirmingResetSection = null;
          pendingLeaveAction = null;
          onClose();
        };
        return;
      }
      onClose();
    }
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="zavod-settings-backdrop"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      data-testid="settings-modal"
      onkeydown={handleDialogKeydown}
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: var(--zavod-z-modal);"
      class="zavod-settings-dialog {isPhone ? 'is-phone' : ''}"
    >
      <div class="shellM {mobileShowingNav ? 'listV' : 'pageV'}">
        <!-- Left navigation rail (uses <nav>, never <aside>) -->
        <nav
          aria-label="Разделы настроек"
          data-testid="settings-nav-rail"
          class="navM"
        >
          <label class="findM" for={railSearchInputId}>
            <Icon name="search" size={16} />
            <input
              bind:this={railSearchEl}
              id={railSearchInputId}
              type="text"
              data-testid="settings-rail-search"
              aria-label="Поиск по настройкам"
              value={railQuery}
              oninput={(event) => {
                railQuery = event.currentTarget.value;
              }}
              onkeydown={handleRailSearchKeydown}
              placeholder="Поиск"
              class="qM"
            />
            {#if railQuery}
              <button
                type="button"
                aria-label="Очистить поиск настроек"
                onclick={() => {
                  railQuery = "";
                  railSearchEl?.focus();
                }}
                class="clearFindM"
              >
                <Icon name="x" size={14} />
              </button>
            {:else}
              <kbd aria-hidden="true">/</kbd>
            {/if}
          </label>

          <div class="listM">
            {#if filteredBrowserSections.length > 0}
              <div class="capM">Основные</div>
              {#each filteredBrowserSections as section (section.id)}
                {@const selected = activeSection === section.id}
                <button
                  type="button"
                  aria-current={selected ? "page" : undefined}
                  data-testid="settings-section-tab-{section.id}"
                  onclick={() => selectSection(section.id)}
                  class="itM"
                >
                  <Icon name={section.icon} size={16} />
                  <span class="lbM">{section.title}</span>
                  <span class="chvM" aria-hidden="true">
                    <Icon name="chevron-right" size={16} />
                  </span>
                </button>
              {/each}
            {/if}

            {#if filteredNodes.length > 0 || (nodes.length === 0 && (!railNeedle || "узлы подключения машины".includes(railNeedle)))}
              <div class="capM">Узлы</div>
              {#if nodes.length === 0}
                <button
                  type="button"
                  aria-current={activeSection === "nodes" ? "page" : undefined}
                  data-testid="settings-section-tab-nodes"
                  onclick={() => selectSection("nodes")}
                  class="itM"
                >
                  <Icon name="server" size={16} />
                  <span class="lbM">Подключения</span>
                  <span class="chvM" aria-hidden="true">
                    <Icon name="chevron-right" size={16} />
                  </span>
                </button>
              {:else}
                {#each filteredNodes as node (node.nodeId)}
                  {@const selected =
                    activeSection === "nodes" &&
                    selectedNode?.nodeId === node.nodeId}
                  <button
                    type="button"
                    aria-current={selected ? "page" : undefined}
                    data-testid="settings-node-tab-{node.nodeId}"
                    onclick={() => selectNode(node.nodeId)}
                    class="itM"
                  >
                    <Icon
                      name={node.role === "local" ? "laptop" : "server"}
                      size={16}
                    />
                    <span class="lbM">
                      {getSavedNodeName(node)}
                      {#if node.role === "local"}
                        <span class="subM"> · локальный</span>
                      {:else if duplicateNodeNames[node.name.trim().toLowerCase()]}
                        <span class="subM monoSubM">
                          · {shortNodeId(node.nodeId)}
                        </span>
                      {/if}
                    </span>
                    <span
                      aria-label={node.state === "online"
                        ? "В сети"
                        : "Недоступен"}
                      class="lampN {node.state === 'online' ? 'up' : ''}"
                    ></span>
                    <span class="chvM" aria-hidden="true">
                      <Icon name="chevron-right" size={16} />
                    </span>
                  </button>
                {/each}
              {/if}
            {/if}

            {#if railNeedle && filteredBrowserSections.length === 0 && filteredNodes.length === 0}
              <div class="emptyM">Ничего не найдено</div>
            {/if}
          </div>
        </nav>

        <!-- Right content pane -->
        <div class="mainM">
          <div class="barM">
            <button
              type="button"
              data-testid="settings-mobile-nav-btn"
              aria-label="Разделы настроек"
              onclick={() => (mobileShowingNav = true)}
              class="zavod-settings-icon-btn upM"
            >
              <Icon name="chevron-left" size={18} />
            </button>

            <Dialog.Title class="zavod-settings-crumb">
              <span class="crumbRootM">Настройки</span>
              <span aria-hidden="true" class="sepM">/</span>
              <span class="hereM">{breadcrumbCurrent}</span>
            </Dialog.Title>

            {#if canReturnToSearch && onReturnToSearch}
              <button
                type="button"
                data-testid="settings-return-search-btn"
                onclick={() => requestLeaveOrRun(onReturnToSearch)}
                class="txbM"
              >
                <Icon name="search" size={15} />
                <span>К поиску</span>
              </button>
            {/if}

            <Dialog.Close
              bind:ref={closeButtonEl}
              class="zavod-settings-icon-btn"
              aria-label="Закрыть настройки"
            >
              <Icon name="x" size={18} />
            </Dialog.Close>
          </div>

          {#if pendingLeaveAction}
            <div
              role="alert"
              data-testid="settings-unsaved-confirm"
              class="askM"
            >
              <p>
                Незавершённое подтверждение сброса. Продолжить или отбросить?
              </p>
              <div class="actionsN">
                <button
                  type="button"
                  class="noM"
                  onclick={() => (pendingLeaveAction = null)}
                >
                  Продолжить
                </button>
                <button
                  type="button"
                  class="goM"
                  onclick={() => {
                    const fn = pendingLeaveAction;
                    confirmingResetSection = null;
                    pendingLeaveAction = null;
                    fn?.();
                  }}
                >
                  Отбросить
                </button>
              </div>
            </div>
          {/if}

          <div bind:this={paneEl} class="paneM pb-24">
            <div class="colM">
              {#if preferences.storageError}
                <div
                  role="alert"
                  data-testid="settings-storage-error"
                  class="noteM warnNoteM"
                >
                  <p>{preferences.storageError}</p>
                </div>
              {/if}

              {#if preferences.serverSyncConflict || preferences.serverSyncError}
                <div
                  role="alert"
                  data-testid="settings-server-sync-banner"
                  class="noteM {preferences.serverSyncConflict ? 'badNoteM' : 'warnNoteM'}"
                >
                  <p>{preferences.serverSyncError}</p>
                  <button
                    type="button"
                    data-testid="settings-server-sync-reload-btn"
                    class="noM"
                    disabled={preferences.serverSyncBusy}
                    onclick={() => void preferences.reloadNodeSettings()}
                  >
                    {preferences.serverSyncBusy ? "Обновление…" : "Обновить с узла"}
                  </button>
                </div>
              {/if}

              {#if undoConflictNotice}
                <div
                  role="alert"
                  data-testid="settings-undo-conflict-alert"
                  class="noteM badNoteM"
                >
                  <p>{undoConflictNotice}</p>
                  <button
                    type="button"
                    class="noM"
                    onclick={() => (undoConflictNotice = null)}
                  >
                    Понятно
                  </button>
                </div>
              {/if}

              {#if activeSection === "delivery"}
                {@const busyHighlighted =
                  highlightedFieldId === "busySubmitMode"}
                <section
                  class="secM"
                  aria-labelledby="settings-delivery-heading"
                >
                  <div class="secHeadM">
                    <h3 id="settings-delivery-heading">Отправка</h3>
                    {#if deliveryModifiedFields.length > 0 && confirmingResetSection !== "delivery"}
                      <button
                        type="button"
                        data-testid="settings-reset-section-btn"
                        class="txbM resetM"
                        onclick={() => startResetPreview("delivery")}
                      >
                        <span>Сбросить раздел</span>
                      </button>
                    {/if}
                  </div>

                  <div class="boxM">
                    <div
                      data-testid="pref-busy-mode-row"
                      data-setting-field="busySubmitMode"
                      class="rowM {busyHighlighted ? 'hitM' : ''}"
                    >
                      <div class="txtM">
                        <label for={busyModeSelectId} class="ttlM">
                          Отправка во время работы
                        </label>
                        <Dialog.Description
                          id={busyModeDescId}
                          class="zavod-settings-hint"
                        >
                          {activeBusyDescription}
                        </Dialog.Description>
                      </div>

                      <div class="ctlM">
                        <div class="selM">
                          <select
                            id={busyModeSelectId}
                            aria-describedby={busyModeDescId}
                            data-testid="pref-busy-mode-select"
                            value={preferences.busySubmitMode}
                            onchange={handleBusyModeChange}
                          >
                            {#each BUSY_OPTIONS as option (option.value)}
                              <option value={option.value}>
                                {option.label}
                              </option>
                            {/each}
                          </select>
                          <span class="selChevM" aria-hidden="true">
                            <Icon name="chevron-down" size={16} />
                          </span>
                        </div>
                      </div>
                    </div>
                  </div>

                  {#if confirmingResetSection === "delivery" && deliveryModifiedFields.length > 0}
                    {@render resetPreviewBox(
                      "Отправка",
                      deliveryModifiedFields,
                    )}
                  {/if}
                </section>

                {@render feedActionsCard("settings-reset-display-btn")}

                {@const notifHighlighted =
                  highlightedFieldId === "notificationsEnabled"}
                <section
                  class="secM"
                  data-testid="settings-notifications-section"
                  aria-labelledby="settings-notifications-heading"
                >
                  <div class="secHeadM">
                    <h3 id="settings-notifications-heading">Уведомления в фоне</h3>
                  </div>

                  <div class="boxM">
                    <div
                      data-setting-field="notificationsEnabled"
                      class="rowM {notifHighlighted ? 'hitM' : ''}"
                    >
                      <div class="txtM">
                        <div class="ttlM">Уведомления браузера</div>
                        <p class="hintM">
                          Показывать уведомление в свёрнутой вкладке, когда агент ждёт ответа/разрешения или завершился с ошибкой.
                        </p>
                      </div>
                      <div class="ctlM">
                        <div class="selM">
                          <select
                            aria-label="Уведомления браузера в фоне"
                            data-testid="settings-notifications-enabled"
                            value={notificationsEnabled ? "on" : "off"}
                            disabled={notifRequestBusy}
                            onchange={(e) =>
                              void handleToggleNotificationsEnabled(
                                e.currentTarget.value === "on",
                              )}
                          >
                            <option value="off">Выключены</option>
                            <option value="on">Включены</option>
                          </select>
                          <span class="selChevM" aria-hidden="true">
                            <Icon name="chevron-down" size={16} />
                          </span>
                        </div>
                      </div>
                    </div>

                    <div class="rowM">
                      <div class="txtM">
                        <div class="ttlM">Тихий звуковой сигнал</div>
                        <p class="hintM">
                          Короткий негромкий сигнал при появлении янтарного или красного статуса в фоне.
                        </p>
                      </div>
                      <div class="ctlM">
                        <div class="selM">
                          <select
                            aria-label="Тихий звуковой сигнал уведомлений"
                            data-testid="settings-notifications-sound"
                            value={notificationsSound ? "on" : "off"}
                            onchange={(e) =>
                              handleToggleNotificationsSound(
                                e.currentTarget.value === "on",
                              )}
                          >
                            <option value="off">Без звука</option>
                            <option value="on">Включён</option>
                          </select>
                          <span class="selChevM" aria-hidden="true">
                            <Icon name="chevron-down" size={16} />
                          </span>
                        </div>
                      </div>
                    </div>

                    {#if notificationsEnabled && browserNotifPermission !== "granted"}
                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Доступ браузера</div>
                          <p class="hintM">
                            {#if browserNotifPermission === "denied"}
                              Уведомления заблокированы в настройках браузера — разрешите их для этого сайта.
                            {:else if browserNotifPermission === "unsupported"}
                              Этот браузер не поддерживает системные уведомления.
                            {:else}
                              Разрешите браузеру показывать системные уведомления.
                            {/if}
                          </p>
                        </div>
                        {#if browserNotifPermission === "default"}
                          <div class="ctlM">
                            <button
                              type="button"
                              data-testid="settings-notifications-request-btn"
                              class="noM"
                              disabled={notifRequestBusy}
                              onclick={() =>
                                void handleRequestBrowserNotifPermission()}
                            >
                              {notifRequestBusy ? "Запрос…" : "Разрешить"}
                            </button>
                          </div>
                        {/if}
                      </div>
                    {/if}
                  </div>
                </section>
              {:else if activeSection === "display"}
                {@const fontHighlighted = highlightedFieldId === "readingFont"}
                <section
                  class="secM"
                  aria-labelledby="settings-appearance-heading"
                >
                  <div class="secHeadM">
                    <h3 id="settings-appearance-heading">Ответы</h3>
                    {#if readingFontModifiedFields.length > 0 && confirmingResetSection !== "readingFont"}
                      <button
                        type="button"
                        data-testid="settings-reset-section-btn"
                        class="txbM resetM"
                        onclick={() => startResetPreview("readingFont")}
                      >
                        <span>Сбросить раздел</span>
                      </button>
                    {/if}
                  </div>

                  <div class="boxM">
                    <div
                      data-testid="pref-reading-font-row"
                      data-setting-field="readingFont"
                      class="rowM {fontHighlighted ? 'hitM' : ''}"
                    >
                      <div class="txtM">
                        <div class="ttlM">Шрифт ответов</div>
                        <div class="hintM">
                          Гарнитура текста сообщений и ответов агента в ленте.
                        </div>
                      </div>
                      <div class="ctlM">
                        <div class="selM">
                          <select
                            aria-label="Шрифт ответов"
                            data-testid="pref-reading-font-select"
                            value={readingFont}
                            onchange={(e) =>
                              setReadingFont(
                                e.currentTarget.value as "system" | "sans" | "mono",
                              )}
                          >
                            <option value="system">Системный</option>
                            <option value="sans">Avenir Next</option>
                            <option value="mono">Моноширинный</option>
                          </select>
                          <span class="selChevM" aria-hidden="true">
                            <Icon name="chevron-down" size={16} />
                          </span>
                        </div>
                      </div>
                    </div>
                    <div
                      data-testid="pref-feed-column-width-row"
                      data-setting-field="feedColumnWidth"
                      class="rowM {highlightedFieldId === 'feedColumnWidth'
                        ? 'hitM'
                        : ''}"
                    >
                      <div class="txtM">
                        <div class="ttlM">Ширина колонки ленты</div>
                        <div class="hintM">
                          Максимальная ширина центральной ленты диалога и панели ввода.
                        </div>
                      </div>
                      <div class="ctlM">
                        <div class="selM">
                          <select
                            aria-label="Ширина колонки ленты"
                            data-testid="settings-feed-column-width"
                            value={feedColumnWidth}
                            onchange={(e) =>
                              setFeedColumnWidth(
                                e.currentTarget.value as FeedColumnWidthPreference,
                              )}
                          >
                            <option value="narrow">Узкая</option>
                            <option value="normal">Обычная</option>
                            <option value="wide">Широкая</option>
                            <option value="full">Во всю ширину</option>
                          </select>
                          <span class="selChevM" aria-hidden="true">
                            <Icon name="chevron-down" size={16} />
                          </span>
                        </div>
                      </div>
                    </div>
                    <div class="rowM">
                      <div class="txtM">
                        <div class="mb-1.5 text-[0.75rem] text-[#999992]">Пример</div>
                        <div
                          class="text-[0.90625rem] leading-[1.55] text-[#ecebe6]"
                          style="font-family: {readingFont === 'mono'
                            ? 'var(--font-mono)'
                            : readingFont === 'sans'
                              ? 'Avenir Next, Inter, system-ui, sans-serif'
                              : 'var(--font-sans)'};"
                        >
                          Проверки прошли: <code class="rounded bg-white/[0.07] px-1 py-0.5 font-mono text-[0.8125rem]">git status --short</code> чистый, сборка <code class="rounded bg-white/[0.07] px-1 py-0.5 font-mono text-[0.8125rem]">web</code> и <code class="rounded bg-white/[0.07] px-1 py-0.5 font-mono text-[0.8125rem]">go test</code> зелёные.
                        </div>
                      </div>
                    </div>
                  </div>

                  {#if confirmingResetSection === "readingFont" && readingFontModifiedFields.length > 0}
                    {@render resetPreviewBox("Ответы", readingFontModifiedFields)}
                  {/if}
                </section>

                {@render feedActionsCard("settings-reset-display-btn")}

                {#if session}
                  <section
                    class="secM"
                    aria-labelledby="settings-display-session-heading"
                  >
                    <h3 id="settings-display-session-heading">
                      Активная сессия
                    </h3>
                    <div class="boxM">
                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Среда</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM executorValM">
                            <ExecutorIcon harness={session.harness} size={16} />
                            <span>{session.harness}</span>
                          </span>
                        </div>
                      </div>
                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Модель</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM">
                            {session.modelId || "По умолчанию среды"}
                          </span>
                        </div>
                      </div>
                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Глубина рассуждения</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM">
                            {session.thinkingLevel || "По умолчанию"}
                          </span>
                        </div>
                      </div>
                      {#if session.serviceTier}
                        {@const overviewCap = accessNode?.capabilities.find((cap) => cap.harness === session.harness)}
                        {@const overviewModel = overviewCap?.models.find((m) => m.id === session.modelId)}
                        <div class="rowM">
                          <div class="txtM">
                            <div class="ttlM">Скорость</div>
                          </div>
                          <div class="ctlM">
                            <span class="valM monoM">
                              {formatServiceTierLabel(session.serviceTier, overviewModel, overviewCap)}
                            </span>
                          </div>
                        </div>
                      {/if}
                    </div>
                  </section>
                {/if}
              {:else if activeSection === "session"}
                <section
                  class="secM"
                  aria-labelledby="settings-session-heading"
                >
                  <h3 id="settings-session-heading">
                    Доступ и параметры сессии
                  </h3>

                  {#if session}
                    {@const currentCap = accessNode?.capabilities.find((cap) => cap.harness === session.harness)}
                    {@const modeMeta = session.permissionMode && getPermissionModeMeta(session.permissionMode, currentCap?.permissionModeKinds)}
                    <div class="boxM">
                      <div
                        data-setting-field="session.permissionMode"
                        class="rowM {highlightedFieldId ===
                        'session.permissionMode'
                          ? 'hitM'
                          : ''}"
                      >
                        <div class="txtM">
                          <div class="ttlM">Режим доступа</div>
                          <div class="hintM">
                            {modeMeta ? modeMeta.description : "Политика выполнения команд и правок для текущей задачи."}
                          </div>
                        </div>
                        <div class="ctlM">
                          <span class="pillM" class:warmModeM={modeMeta && modeMeta.warmAccent}>
                            {modeMeta ? modeMeta.label : "По умолчанию"}
                          </span>
                        </div>
                      </div>

                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Задача</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM">
                            {session.title || session.id}
                          </span>
                        </div>
                      </div>

                      {#if activeNode}
                        <div class="rowM">
                          <div class="txtM">
                            <div class="ttlM">Узел</div>
                          </div>
                          <div class="ctlM">
                            <span class="valM monoM">
                              {getSavedNodeName(activeNode)} ({activeNode.nodeId})
                            </span>
                          </div>
                        </div>
                      {/if}

                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Среда</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM executorValM">
                            <ExecutorIcon harness={session.harness} size={16} />
                            <span>{session.harness}</span>
                          </span>
                        </div>
                      </div>

                      <div
                        data-setting-field="session.modelId"
                        class="rowM {highlightedFieldId === 'session.modelId'
                          ? 'hitM'
                          : ''}"
                      >
                        <div class="txtM">
                          <div class="ttlM">Модель</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM">
                            {session.modelId || "По умолчанию среды"}
                          </span>
                        </div>
                      </div>

                      <div
                        data-setting-field="session.thinkingLevel"
                        class="rowM {highlightedFieldId ===
                        'session.thinkingLevel'
                          ? 'hitM'
                          : ''}"
                      >
                        <div class="txtM">
                          <div class="ttlM">Глубина рассуждения</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM">
                            {session.thinkingLevel || "По умолчанию"}
                          </span>
                        </div>
                      </div>

                      {#if session.serviceTier}
                        {@const currentModel = currentCap?.models.find((m) => m.id === session.modelId)}
                        <div class="rowM">
                          <div class="txtM">
                            <div class="ttlM">Скорость</div>
                          </div>
                          <div class="ctlM">
                            <span class="valM monoM">
                              {formatServiceTierLabel(session.serviceTier, currentModel, currentCap)}
                            </span>
                          </div>
                        </div>
                      {/if}

                      <div class="noticeN">
                        Изменение модели, глубины рассуждения, скорости и режима доступа выполняется в панели ввода задачи и проверяется узлом-владельцем.
                      </div>
                    </div>
                  {:else}
                    <div class="noteM">
                      <p>
                        Откройте задачу, чтобы увидеть параметры доступа и настройки конкретной сессии.
                      </p>
                    </div>
                  {/if}
                </section>

                {#if (accessNode && accessNode.capabilities.length > 0) || sessionModifiedFields.length > 0}
                  {@const accessHighlighted =
                    highlightedFieldId === "harnessDefaultModes"}
                  <section
                    class="secM"
                    aria-labelledby="settings-access-executors-heading"
                  >
                    <div class="secHeadM">
                      <h3 id="settings-access-executors-heading">
                        Новые сессии
                      </h3>
                      {#if sessionModifiedFields.length > 0 && confirmingResetSection !== "session"}
                        <button
                          type="button"
                          data-testid="settings-reset-section-btn"
                          class="txbM resetM"
                          onclick={() => startResetPreview("session")}
                        >
                          <span>Сбросить раздел</span>
                        </button>
                      {/if}
                    </div>
                    {#if accessNode && accessNode.capabilities.length > 0}
                      <div
                        data-setting-field="harnessDefaultModes"
                        class="boxM"
                      >
                        {#each accessNode.capabilities as cap (cap.harness)}
                          {@const picked = pickDefaultPermissionMode(cap, harnessDefaultModes)}
                          {@const selectedDefault = picked?.mode ?? ""}
                          {@const selectedMeta = picked && getPermissionModeMeta(picked.mode, cap.permissionModeKinds)}
                          <div class="rowM {accessHighlighted ? 'hitM' : ''}">
                            <div class="txtM">
                              <div class="ttlM">
                                <ExecutorIcon harness={cap.harness} size={16} />
                                <span>{cap.harness}</span>
                              </div>
                              <div class="hintM">
                                {#if selectedMeta}
                                  {selectedMeta.description}
                                  {#if picked?.kind === "zavod_auto_approve"}
                                    Для всех новых сессий agy на узлах с этим режимом.
                                  {/if}
                                {:else if cap.permissionModes.length > 0}
                                  Выберите режим перед отправкой.
                                {:else}
                                  Среда сама управляет разрешениями.
                                {/if}
                              </div>
                            </div>
                            <div class="ctlM">
                              {#if cap.permissionModes.length > 0}
                                <div class="selM">
                                  <select
                                    aria-label="Режим доступа по умолчанию для {cap.harness}"
                                    data-testid="pref-access-mode-{cap.harness}"
                                    class:warmModeM={selectedMeta?.warmAccent}
                                    value={selectedDefault}
                                    onchange={(e) =>
                                      setHarnessDefaultMode(
                                        cap.harness,
                                        e.currentTarget.value,
                                      )}
                                  >
                                    {#if !selectedDefault}
                                      <option value="" disabled>Выбрать доступ</option>
                                    {/if}
                                    {#each cap.permissionModes as modeOpt (modeOpt)}
                                      <option value={modeOpt}>
                                        {getPermissionModeMeta(modeOpt, cap.permissionModeKinds).label}
                                      </option>
                                    {/each}
                                  </select>
                                  <span class="selChevM" aria-hidden="true">
                                    <Icon name="chevron-down" size={16} />
                                  </span>
                                </div>
                              {:else}
                                <span class="valM">Задаёт среда</span>
                              {/if}
                            </div>
                          </div>
                        {/each}
                      </div>
                    {/if}

                    {#if confirmingResetSection === "session" && sessionModifiedFields.length > 0}
                      {@render resetPreviewBox("Доступ", sessionModifiedFields)}
                    {/if}
                  </section>
                {/if}

                {@const rulesHighlighted =
                  highlightedFieldId === "permissionRules"}
                <section
                  class="secM"
                  data-testid="settings-permission-rules"
                  aria-labelledby="settings-permission-rules-heading"
                >
                  <div class="secHeadM">
                    <h3 id="settings-permission-rules-heading">
                      Правила разрешений
                    </h3>
                  </div>
                  <div
                    data-setting-field="permissionRules"
                    class="boxM {rulesHighlighted ? 'hitM' : ''}"
                  >
                    <div class="permIntroM">
                      {#if showShared}
                        <p class="hintM">
                          Профиль agy{permTargetNode ? ` на узле «${getSavedNodeName(permTargetNode)}»` : ""}
                          · <code class="monoInlineM">~/.gemini/config/config.json</code>
                        </p>
                      {:else}
                        <p class="hintM">
                          Шаблоны со звёздочкой <code class="monoInlineM">*</code> автоматически одобряют или отклоняют запросы выбранной среды{permTargetNode ? ` на узле «${getSavedNodeName(permTargetNode)}»` : ""}.
                          Правила <strong class="permDenyTextM">deny</strong> имеют приоритет над <strong class="permAllowTextM">allow</strong>.
                        </p>
                      {/if}
                      {#if !showShared && isRemotePermTarget && !remoteSupportsNodeSettings}
                        <p class="hintM" data-testid="settings-remote-perm-unsupported">
                          Узел «{permTargetNode ? getSavedNodeName(permTargetNode) : ""}» не поддерживает удалённое редактирование правил разрешений.
                        </p>
                      {:else if isRemotePermTarget && permTargetNode?.state !== "online"}
                        <p class="hintM" data-testid="settings-remote-perm-offline">
                          Узел «{permTargetNode ? getSavedNodeName(permTargetNode) : ""}» сейчас не в сети — правила разрешений недоступны для редактирования.
                        </p>
                      {:else if isRemotePermNode && remotePermLoading}
                        <p class="hintM" data-testid="settings-remote-perm-loading">
                          Загрузка правил Завода…
                        </p>
                      {:else if isRemotePermNode && remotePermError}
                        <div class="flex flex-wrap items-center gap-2">
                          <p class="launchFieldErrM">{remotePermError}</p>
                          {#if permTargetNode}
                            <button
                              type="button"
                              class="secResetBtnM"
                              onclick={() => void loadRemotePermissionSettings(permTargetNode.nodeId)}
                            >
                              Повторить
                            </button>
                          {/if}
                        </div>
                      {/if}
                      <div class="permTabsM" role="tablist" aria-label="Среда для правил разрешений">
                        {#each PERMISSION_RULE_HARNESSES as harness (harness)}
                          {@const hRules = effectivePermissionRules[harness]}
                          {@const hCount =
                            (hRules?.allow.length ?? 0) +
                            (hRules?.deny.length ?? 0)}
                          <button
                            type="button"
                            role="tab"
                            aria-selected={permRuleHarness === harness}
                            data-testid="settings-perm-harness-{harness}"
                            class="permTabM {permRuleHarness === harness
                              ? 'isActive'
                              : ''}"
                            onclick={() => (permRuleHarness = harness)}
                          >
                            <ExecutorIcon {harness} size={14} />
                            <span>{harness}</span>
                            {#if harness !== "agy" && hCount > 0}
                              <span class="permTabCountM">{hCount}</span>
                            {/if}
                          </button>
                        {/each}
                      </div>
                    </div>

                    <div class="permBodyM">
                      {#if showShared}
                        {#if !permTargetNode || permTargetNode.state !== "online"}
                          {#if !isRemotePermTarget}
                            <p class="permEmptyM">Для работы с Shared подключитесь к узлу.</p>
                          {/if}
                        {:else if !permTargetNode.supportsAgySharedPermissions}
                          <p class="permEmptyM">Этот узел не поддерживает редактирование Shared. Обновите Завод на узле.</p>
                        {:else}
                          {#key permTargetNode.nodeId}
                            <AgySharedPermissions
                              nodeId={permTargetNode.nodeId}
                              api={agySharedApi}
                              onSaved={() => (sharedSavedFor = session?.harness === "agy" ? session.id : null)}
                            />
                            {#if onRestartAgy && session && session.id === sharedSavedFor && session.harness === "agy"}
                              <div class="noteM">
                                <p>Если agy не подхватил изменения, перезапустите процесс этой сессии.</p>
                                <button type="button" class="secResetBtnM" onclick={() => {
                                  onRestartAgy?.(permTargetNode.nodeId, session.id);
                                  sharedSavedFor = null;
                                }}>
                                  Перезапустить agy
                                </button>
                              </div>
                            {/if}
                          {/key}
                        {/if}
                        {#if activeHarnessRules.allow.length || activeHarnessRules.deny.length}
                          <div class="legacyRulesM">
                            <div class="ttlM">Прежние правила Завода</div>
                            <p class="hintM">
                              {#if permTargetNode?.supportsAgySharedPermissions}
                                Разрешающие шаблоны отключены. Запреты действуют на запросы, которые agy передаёт Заводу.
                              {:else}
                                На старом узле эти шаблоны могут по-прежнему обрабатывать запросы agy.
                              {/if}
                            </p>
                          </div>
                        {/if}
                      {:else}
                        <form
                          class="permFormM"
                          onsubmit={(e) => {
                            e.preventDefault();
                            handleAddPermissionRule();
                          }}
                        >
                          <div class="selM permKindSelM">
                            <select
                              aria-label="Тип правила"
                              data-testid="settings-permission-rule-kind"
                              value={permRuleKind}
                              disabled={permRulesReadOnly}
                              onchange={(e) =>
                                (permRuleKind =
                                  e.currentTarget.value === "deny"
                                    ? "deny"
                                    : "allow")}
                            >
                              <option value="allow">Allow</option>
                              <option value="deny">Deny</option>
                            </select>
                            <span class="selChevM" aria-hidden="true">
                              <Icon name="chevron-down" size={16} />
                            </span>
                          </div>
                          <input
                            type="text"
                            aria-label="Шаблон правила разрешений"
                            data-testid="settings-permission-rule-input"
                            value={permRuleDraft}
                            disabled={permRulesReadOnly}
                            oninput={(e) =>
                              (permRuleDraft = e.currentTarget.value)}
                            placeholder="Например: git status* или rm -rf*"
                            class="inM permInputM monoM"
                          />
                          <button
                            type="submit"
                            data-testid="settings-permission-rule-add-btn"
                            class="goM"
                            disabled={permRuleDraft.trim().length === 0 || permRulesReadOnly}
                          >
                            {remotePermSaving ? "Сохранение…" : "Добавить"}
                          </button>
                        </form>
                      {/if}

                      {#if activeHarnessRules.allow.length === 0 && activeHarnessRules.deny.length === 0}
                        {#if !showShared}
                          <p class="permEmptyM">Для <code>{permRuleHarness}</code> нет шаблонов Завода.</p>
                        {/if}
                      {:else}
                        <div class="permListsM">
                          {#if activeHarnessRules.deny.length > 0}
                            <div class="permGroupM">
                              <span class="permGroupLabelM permDenyTextM">
                                Deny (запретить)
                              </span>
                              <div class="permChipsM">
                                {#each activeHarnessRules.deny as pattern (pattern)}
                                  <span
                                    class="permChipM permChipDenyM"
                                    data-testid="settings-perm-rule-deny"
                                  >
                                    <code class="monoM">{pattern}</code>
                                    <button
                                      type="button"
                                      aria-label="Удалить правило deny: {pattern}"
                                      class="permChipRemoveM"
                                      disabled={permRulesReadOnly}
                                      onclick={() =>
                                        handleRemovePermissionRule("deny", pattern)}
                                    >
                                      <Icon name="x" size={12} />
                                    </button>
                                  </span>
                                {/each}
                              </div>
                            </div>
                          {/if}

                          {#if activeHarnessRules.allow.length > 0}
                            <div class="permGroupM">
                              <span class="permGroupLabelM" class:permAllowTextM={!showShared}>
                                {showShared && permTargetNode?.supportsAgySharedPermissions ? "Allow (отключены)" : "Allow (разрешить)"}
                              </span>
                              <div class="permChipsM">
                                {#each activeHarnessRules.allow as pattern (pattern)}
                                  <span
                                    class="permChipM" class:permChipAllowM={!showShared}
                                    data-testid="settings-perm-rule-allow"
                                  >
                                    <code class="monoM">{pattern}</code>
                                    <button
                                      type="button"
                                      aria-label="Удалить правило allow: {pattern}"
                                      class="permChipRemoveM"
                                      disabled={permRulesReadOnly}
                                      onclick={() =>
                                        handleRemovePermissionRule("allow", pattern)}
                                    >
                                      <Icon name="x" size={12} />
                                    </button>
                                  </span>
                                {/each}
                              </div>
                            </div>
                          {/if}
                        </div>
                      {/if}
                    </div>
                  </div>
                </section>
              {:else}
                <section class="secM" aria-labelledby="settings-nodes-heading">
                  <div class="secHeadM">
                    <h3 id="settings-nodes-heading">
                      {selectedNode ? getSavedNodeName(selectedNode) : "Узлы и подключения"}
                    </h3>
                    {#if onOpenPeers}
                      <button
                        type="button"
                        data-testid="settings-open-peers-btn"
                        class="noM"
                        onclick={() => {
                          onClose();
                          onOpenPeers();
                        }}
                      >
                        Управление подключениями
                      </button>
                    {/if}
                  </div>

                  {#if selectedNode}
                    {@const savedNodeName = getSavedNodeName(selectedNode)}
                    {@const nodeNameDraft = getNodeNameDraft(selectedNode)}
                    {@const nodeNameDirty =
                      nodeNameDraft.trim().length > 0 &&
                      nodeNameDraft.trim() !== savedNodeName}
                    <h3 class="mt-2 mb-2 text-[0.8125rem] font-medium text-[#aaa9a2]">Подключение</h3>
                    <div class="boxM mb-5">
                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM flex items-center gap-2">
                            <span
                              aria-hidden="true"
                              class="lampN {selectedNode.state === 'online'
                                ? 'up'
                                : ''}"
                            ></span>
                            <span>
                              {selectedNode.state === "online"
                                ? "На связи"
                                : "Недоступен"} · {selectedNode.role === "local" ? "этот узел" : "удалённый узел"}
                            </span>
                          </div>
                        </div>
                        <div class="ctlM">
                          {#if onRefreshNodes}
                            <button
                              type="button"
                              data-testid="settings-refresh-node-btn"
                              disabled={nodeRefreshing}
                              onclick={() => {
                                nodeRefreshing = true;
                                void Promise.resolve(onRefreshNodes({ refresh: true })).finally(() => {
                                  nodeRefreshing = false;
                                });
                              }}
                              class="noM"
                            >
                              {nodeRefreshing ? "Обновление…" : "Обновить"}
                            </button>
                          {/if}
                        </div>
                      </div>
                    </div>

                    {#if open && selectedNode.state === "online"}
                      {#key selectedNode.nodeId}
                        <Devices nodeId={selectedNode.nodeId} />
                      {/key}
                    {/if}

                    <h3 class="mt-2 mb-2 text-[0.8125rem] font-medium text-[#aaa9a2]">Узел</h3>
                    <div
                      data-setting-field="node:{selectedNode.nodeId}"
                      class="boxM"
                    >
                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Название</div>
                          <div class="hintM">
                            Имя в списке и поиске. ID и место запуска задач не меняются.
                          </div>
                        </div>
                        <div class="ctlM gap-2">
                          <input
                            type="text"
                            aria-label="Название узла"
                            data-testid="settings-node-name-input"
                            value={nodeNameDraft}
                            oninput={(e) =>
                              setNodeNameDraft(
                                selectedNode.nodeId,
                                e.currentTarget.value,
                              )}
                            onkeydown={(e) => {
                              if (e.key === "Enter" && nodeNameDirty) {
                                e.preventDefault();
                                saveNodeName(selectedNode);
                              }
                            }}
                            class="inM"
                          />
                          {#if nodeNameDirty}
                            <button
                              type="button"
                              data-testid="settings-node-name-save-btn"
                              onclick={() => saveNodeName(selectedNode)}
                              class="noM"
                            >
                              Сохранить
                            </button>
                          {/if}
                        </div>
                      </div>

                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">ID</div>
                          <div class="hintM">Не меняется при переименовании.</div>
                        </div>
                        <div class="ctlM">
                          <span class="valM monoM">{selectedNode.nodeId}</span>
                        </div>
                      </div>

                      {#if selectedNode.nodeEpoch}
                        <div class="rowM">
                          <div class="txtM">
                            <div class="ttlM">Эпоха узла</div>
                          </div>
                          <div class="ctlM">
                            <span class="valM monoM">
                              {selectedNode.nodeEpoch.slice(0, 8)}
                            </span>
                          </div>
                        </div>
                      {/if}

                      <div class="rowM">
                        <div class="txtM">
                          <div class="ttlM">Доступные среды</div>
                        </div>
                        <div class="ctlM">
                          {#if selectedNode.capabilities.length > 0}
                            <div class="capListM">
                              {#each selectedNode.capabilities as cap (cap.harness)}
                                <span class="pillM monoM">
                                  <ExecutorIcon harness={cap.harness} size={16} />
                                  <span>{cap.harness}</span>
                                  {#if harnessNotice(cap)}
                                    <span class="text-[#efb17e]">{harnessNotice(cap)}</span>
                                  {/if}
                                </span>
                              {/each}
                            </div>
                          {:else}
                            <span class="valM">Нет данных</span>
                          {/if}
                        </div>
                      </div>
                    </div>

                    {#if updates || onOpenUpdates}
                      {@const nodeUpdateStatus = updates?.statusByNode[selectedNode.nodeId]}
                      {@const nodeUpdateChecking = Boolean(
                        updates?.checkingByNode[selectedNode.nodeId],
                      )}
                      {@const nodeUpdateLoading = Boolean(
                        updates?.loadingByNode[selectedNode.nodeId],
                      )}
                      {@const nodeUpdateError =
                        updates?.errorByNode[selectedNode.nodeId] ||
                        nodeUpdateStatus?.lastError ||
                        null}
                      {@const lastCheckedLabel = formatUpdateCheckTime(
                        nodeUpdateStatus?.lastCheckedAt,
                      )}
                      {@const nextCheckLabel = formatUpdateCheckTime(
                        nodeUpdateStatus?.nextCheckAt,
                      )}
                      <h3 class="mt-5 mb-2 text-[0.8125rem] font-medium text-[#aaa9a2]">
                        Обновления
                      </h3>
                      <div
                        data-setting-field="nodes.updates"
                        data-testid="settings-node-updates-card"
                        class="boxM mb-5"
                      >
                        <div class="rowM">
                          <div class="txtM">
                            <div class="ttlM flex flex-wrap items-center gap-2">
                              <span>
                                {#if !isSelectedNodeOnline}
                                  Узел не в сети
                                {:else if selectedNode.supportsUpdates !== true}
                                  Обновление не поддерживается на этой версии узла
                                {:else if !nodeUpdateStatus && nodeUpdateLoading}
                                  Загрузка статуса…
                                {:else if nodeUpdateError && !nodeUpdateChecking && nodeUpdateStatus?.state !== "checking" && !isUpdateAvailable(nodeUpdateStatus) && !isUpdateBusy(nodeUpdateStatus)}
                                  Ошибка проверки обновлений
                                {:else}
                                  {formatNodeUpdateSummary(
                                    nodeUpdateStatus,
                                    isSelectedNodeOnline,
                                    nodeUpdateChecking,
                                  )}
                                {/if}
                              </span>
                              {#if nodeUpdateStatus}
                                <span class="pillM monoM">
                                  {formatChannelLabel(nodeUpdateStatus.channel)}
                                </span>
                              {/if}
                            </div>
                            <div class="hintM flex flex-wrap items-center gap-x-2.5 gap-y-0.5">
                              {#if nodeUpdateStatus}
                                <span class="monoM">
                                  {formatBuildLabel(nodeUpdateStatus.current)}
                                </span>
                              {/if}
                              {#if lastCheckedLabel}
                                <span>Проверено: {lastCheckedLabel}</span>
                              {/if}
                              {#if nextCheckLabel}
                                <span>Следующая проверка: {nextCheckLabel}</span>
                              {/if}
                            </div>
                          </div>

                          <div class="ctlM flex-wrap gap-2">
                            {#if updates}
                              <button
                                type="button"
                                data-testid="settings-check-updates-btn"
                                disabled={!isSelectedNodeOnline ||
                                  selectedNode.supportsUpdates !== true ||
                                  nodeUpdateChecking}
                                onclick={() =>
                                  void updates.checkNode(selectedNode.nodeId)}
                                class="noM"
                              >
                                {nodeUpdateChecking
                                  ? "Проверка…"
                                  : "Проверить обновления"}
                              </button>
                            {/if}
                            {#if onOpenUpdates}
                              <button
                                type="button"
                                data-testid="settings-open-updates-btn"
                                onclick={() => {
                                  onClose();
                                  onOpenUpdates();
                                }}
                                class="noM"
                              >
                                Открыть обновления
                              </button>
                            {/if}
                          </div>
                        </div>

                        {#if nodeUpdateError}
                          <div
                            role="alert"
                            data-testid="settings-node-updates-error"
                            class="launchErrBarM"
                          >
                            <span>{nodeUpdateError}</span>
                          </div>
                        {/if}
                      </div>
                    {/if}

                    {#key selectedNode.nodeId}
                      <AutoRenameSection
                        node={selectedNode}
                        isLocal={isSelectedNodeLocal}
                        {preferences}
                        {isPhone}
                        highlighted={highlightedFieldId === "nodes.autoRename"}
                        externalRemoteSettings={isSelectedNodeLocal
                          ? undefined
                          : (remoteNodeSettingsById[selectedNode.nodeId] ?? null)}
                        onRemoteSettingsUpdated={handleRemoteSettingsUpdated}
                        {onLoadNodeSettings}
                        {onSaveNodeSettings}
                        {onRefreshNodes}
                      />
                    {/key}

                    {#if onLoadHarnessLaunchConfig || onSaveHarnessLaunchConfig}
                      {@const launchHighlighted =
                        highlightedFieldId === "nodes.harnessLaunch"}
                      <h3 class="launchHeadingM">
                        Запуск сред
                      </h3>
                      <div
                        data-setting-field="nodes.harnessLaunch"
                        data-testid="harness-launch-section"
                        class="boxM {launchHighlighted ? 'launchHitM' : ''}"
                      >
                        <div class="launchIntroM">
                          <p class="hintM launchSubM">
                            Необязательная обёртка запуска и переменные окружения на этом узле. Действует для новых сессий и обновления моделей.
                          </p>
                        </div>

                        {#if !isSelectedNodeOnline}
                          <div
                            data-testid="harness-launch-offline-notice"
                            class="launchOfflineM"
                          >
                            Узел сейчас недоступен. Редактирование настроек запуска станет доступно после восстановления связи.
                          </div>
                        {/if}

                        {#if launchLoading}
                          <div
                            data-testid="harness-launch-loading"
                            class="launchStatusM"
                          >
                            Загрузка настроек запуска…
                          </div>
                        {:else if launchLoadError}
                          <div
                            role="alert"
                            data-testid="harness-launch-load-error"
                            class="launchErrBarM"
                          >
                            <span>{launchLoadError}</span>
                            {#if isSelectedNodeOnline && onLoadHarnessLaunchConfig}
                              <button
                                type="button"
                                data-testid="harness-launch-retry-btn"
                                onclick={() =>
                                  void loadHarnessLaunchConfig(selectedNode.nodeId)}
                                class="noM"
                              >
                                Повторить
                              </button>
                            {/if}
                          </div>
                        {/if}

                        {#if launchEntries.length > 0}
                          {#each launchEntries as entry (entry.harness)}
                            {@const draft = launchDrafts[entry.harness] ?? {
                              commandText: formatLaunchCommand(entry.command),
                              envText: formatLaunchEnv(entry.env),
                            }}
                            {@const parsed = launchParsedByHarness[entry.harness]}
                            {@const cmdInputId = `${uid}-launch-cmd-${entry.harness}`}
                            {@const envInputId = `${uid}-launch-env-${entry.harness}`}
                            <div
                              data-testid="harness-launch-entry-{entry.harness}"
                              class="launchEntryM"
                            >
                              <div class="launchEntryHeadM">
                                <div class="launchEntryTitleM">
                                  <span class="ttlM">
                                    <ExecutorIcon harness={entry.harness} size={16} />
                                    <span>{entry.harness}</span>
                                  </span>
                                  <span class="launchDefaultBinM">
                                    по умолчанию:
                                    <code class="monoM">{entry.defaultBinary}</code>
                                  </span>
                                </div>
                                {#if parsed?.hasSavedCustom}
                                  <span
                                    data-testid="harness-launch-configured-badge-{entry.harness}"
                                    class="launchBadgeM"
                                  >
                                    Настроено
                                  </span>
                                {/if}
                              </div>

                              <div class="launchFieldsM">
                                <div class="launchFieldM">
                                  <label for={cmdInputId} class="launchLabelM">
                                    Команда запуска
                                  </label>
                                  <input
                                    id={cmdInputId}
                                    type="text"
                                    data-testid="harness-launch-command-{entry.harness}"
                                    value={draft.commandText}
                                    disabled={!isSelectedNodeOnline || launchSaving}
                                    placeholder="proxychains4 -q {entry.defaultBinary}"
                                    aria-invalid={parsed?.commandError ? "true" : undefined}
                                    oninput={(e) =>
                                      updateLaunchDraft(
                                        entry.harness,
                                        "commandText",
                                        e.currentTarget.value,
                                      )}
                                    class="inM launchInputM monoM"
                                  />
                                  <div class="hintM launchFieldHintM">
                                    Аргументы протокола добавляются автоматически
                                  </div>
                                  {#if parsed?.commandError}
                                    <div
                                      role="alert"
                                      data-testid="harness-launch-command-error-{entry.harness}"
                                      class="launchFieldErrM"
                                    >
                                      {parsed.commandError}
                                    </div>
                                  {/if}
                                </div>

                                <div class="launchFieldM">
                                  <label for={envInputId} class="launchLabelM">
                                    Переменные окружения
                                  </label>
                                  <textarea
                                    id={envInputId}
                                    rows={3}
                                    data-testid="harness-launch-env-{entry.harness}"
                                    value={draft.envText}
                                    disabled={!isSelectedNodeOnline || launchSaving}
                                    placeholder={LAUNCH_ENV_PLACEHOLDER}
                                    aria-invalid={parsed?.envError ? "true" : undefined}
                                    oninput={(e) =>
                                      updateLaunchDraft(
                                        entry.harness,
                                        "envText",
                                        e.currentTarget.value,
                                      )}
                                    class="launchTextareaM monoM"
                                  ></textarea>
                                  <div class="hintM launchFieldHintM">
                                    По одной на строку в формате KEY=VALUE
                                  </div>
                                  {#if parsed?.envError}
                                    <div
                                      role="alert"
                                      data-testid="harness-launch-env-error-{entry.harness}"
                                      class="launchFieldErrM"
                                    >
                                      {parsed.envError}
                                    </div>
                                  {/if}
                                </div>
                              </div>
                            </div>
                          {/each}
                        {:else if isSelectedNodeOnline && launchLoaded && !launchLoading && !launchLoadError}
                          <div class="launchStatusM">
                            На этом узле нет сред с настраиваемым запуском.
                          </div>
                        {/if}

                        {#if launchSaveError}
                          <div
                            role="alert"
                            data-testid="harness-launch-save-error"
                            class="launchErrBarM"
                          >
                            <span>{launchSaveError}</span>
                          </div>
                        {/if}

                        {#if !isSelectedNodeOnline || (launchLoaded && launchEntries.length > 0)}
                          <div class="launchFooterM">
                            {#if launchDirty || launchHasSavedConfig}
                              <button
                                type="button"
                                data-testid="harness-launch-reset-draft-btn"
                                disabled={!isSelectedNodeOnline || launchSaving}
                                onclick={handleResetOrClearLaunchDraft}
                                class="noM"
                              >
                                {launchDirty ? "Отменить правки" : "Очистить настройки"}
                              </button>
                            {/if}
                            <button
                              type="button"
                              data-testid="harness-launch-save-btn"
                              disabled={!isSelectedNodeOnline ||
                                launchLoading ||
                                launchSaving ||
                                !launchLoaded ||
                                !launchDirty ||
                                launchHasErrors ||
                                !onSaveHarnessLaunchConfig}
                              onclick={() => void saveHarnessLaunchConfig()}
                              class="goM"
                            >
                              {launchSaving
                                ? "Сохранение…"
                                : "Сохранить и обновить модели"}
                            </button>
                          </div>
                        {/if}
                      </div>
                    {/if}

                    {#if atlassian}
                      {#key selectedNode.nodeId}
                        <AtlassianSection
                          api={atlassian}
                          nodeId={selectedNode.nodeId}
                          online={isSelectedNodeOnline}
                          remote={effectiveLocalNodeId !== null ? selectedNode.nodeId !== effectiveLocalNodeId : selectedNode.role === "node"}
                          highlighted={highlightedFieldId === "nodes.atlassian"}
                          loginRequested={jiraLoginNodeId === selectedNode.nodeId && highlightedFieldId === "nodes.atlassian"}
                          onConnectionChanged={onAtlassianChanged}
                        />
                      {/key}
                    {/if}

                    {#if onLoadForgeStatus || onSaveForgeConfig || onLoginForgeHost || onLogoutForgeHost}
                      {#key selectedNode.nodeId}
                        <ForgeIntegrationsSection
                          nodeId={selectedNode.nodeId}
                          isOnline={isSelectedNodeOnline}
                          highlighted={highlightedFieldId === "nodes.forgeIntegrations"}
                          onLoadStatus={onLoadForgeStatus}
                          onSaveConfig={onSaveForgeConfig}
                          onLoginHost={onLoginForgeHost}
                          onLogoutHost={onLogoutForgeHost}
                        />
                      {/key}
                    {/if}
                  {:else if jiraLoginNodeId}
                    <div class="noteM" data-setting-field="nodes.atlassian" role="alert" tabindex="-1">
                      <strong>Jira и Confluence</strong>
                      <p>Узел недоступен. Дождитесь подключения или выберите другой узел в настройках.</p>
                    </div>
                  {:else}
                    <div
                      data-setting-field="nodes.connections"
                      class="noteM"
                    >
                      <p>Узлы пока не загружены.</p>
                    </div>
                  {/if}
                </section>
              {/if}
            </div>
          </div>

          <!-- Floating visible-time Undo toast -->
          {#if undoEntry}
            {@const isSectionReset = undoEntry.payload.kind === "section_reset"}
            {@const isReverted = undoEntry.payload.kind === "reverted"}
            <div
              bind:this={undoToastEl}
              role="status"
              aria-live="polite"
              data-testid={isSectionReset
                ? "settings-reset-undo-toast"
                : "settings-undo-toast"}
              data-toast-kind={undoEntry.payload.kind}
              data-paused={undoEntry.paused ? "true" : "false"}
              onpointerenter={() =>
                resetUndoTimer.setHover(true, undoPauseOwner)}
              onpointerleave={() =>
                resetUndoTimer.setHover(false, undoPauseOwner)}
              onfocusin={() => resetUndoTimer.setFocus(true, undoPauseOwner)}
              onfocusout={(event) => {
                const current = event.currentTarget as HTMLElement | null;
                const related = event.relatedTarget as Node | null;
                if (current && related && current.contains(related)) return;
                resetUndoTimer.setFocus(false, undoPauseOwner);
              }}
              class="stM floatM timedM"
            >
              <span class="receiptM">
                {#if isSectionReset}
                  Настройки раздела сброшены
                {:else if isReverted}
                  Изменение отменено
                {:else}
                  Сохранено
                {/if}
              </span>
              <div class="floatActionsM">
                {#if !isReverted}
                  <button
                    type="button"
                    data-testid={isSectionReset
                      ? "settings-reset-undo-btn"
                      : "settings-undo-btn"}
                    onclick={handleUndoToastAction}
                    class="noM"
                  >
                    Вернуть
                  </button>
                {/if}
                <button
                  type="button"
                  data-testid="settings-reset-undo-dismiss-btn"
                  aria-label="Скрыть уведомление"
                  onclick={() => resetUndoTimer.dismiss(undoEntry.id)}
                  class="zavod-settings-icon-btn toastCloseM"
                >
                  <Icon name="x" size={14} />
                </button>
              </div>
              <div aria-hidden="true" class="timedTrackM">
                <div
                  data-testid="settings-reset-undo-progress"
                  style="width: {undoProgressPercent}%;"
                  class="timedBarM"
                ></div>
              </div>
            </div>
          {/if}
        </div>
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  :global(.zavod-settings-backdrop) {
    position: fixed;
    inset: 0;
    background: rgba(0, 0, 0, 0.55);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
  }

  :global(.zavod-settings-dialog) {
    --soot: #050505;
    --rail: #111111;
    --lift: #1d1e1c;
    --seam: rgba(240, 236, 224, 0.08);
    --seam2: rgba(240, 236, 224, 0.07);
    --chalk: #ededed;
    --ash: #8e8e8e;
    --dust: #6b6b6b;
    --well: #0b0b0b;
    --ring: #8fb0ff;
    --rust: #ff9d8f;
    --vx: clamp(12px, calc(8.6vw - 72px), 72px);
    --vy: clamp(12px, calc(18dvh - 120px), 132px);
    position: fixed;
    top: 50%;
    left: 50%;
    transform: translate(-50%, -50%);
    display: flex;
    margin: 0;
    padding: 0;
    width: calc(100vw - 2 * var(--vx));
    height: calc(100dvh - 2 * var(--vy));
    max-width: 80rem;
    max-height: 60rem;
    border: 1px solid #2a2a2a;
    border-radius: 1.125rem;
    background: var(--soot);
    color: var(--chalk);
    font: 0.875rem/1.45 system-ui, -apple-system, "Segoe UI", sans-serif;
    color-scheme: dark;
    overflow: hidden;
    box-shadow: 0 30px 120px rgba(0, 0, 0, 0.7);
    -webkit-font-smoothing: antialiased;
  }

  :global(.zavod-settings-dialog *) {
    box-sizing: border-box;
  }

  @layer base {
    :global(.zavod-settings-dialog button) {
      font: inherit;
      color: inherit;
      background: none;
      border: 0;
      margin: 0;
      padding: 0;
      cursor: pointer;
      text-align: left;
    }
  }

  :global(.zavod-settings-dialog :focus-visible) {
    outline: 2px solid var(--ring);
    outline-offset: 2px;
  }

  .shellM {
    flex: 1;
    min-width: 0;
    min-height: 0;
    display: grid;
    grid-template-columns: 240px minmax(0, 1fr);
    grid-template-rows: minmax(0, 1fr);
    position: relative;
  }

  .navM {
    display: flex;
    flex-direction: column;
    min-height: 0;
    background: var(--rail);
    border-right: 1px solid var(--seam2);
  }

  .findM {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    height: 2.5rem;
    margin: 0.75rem 0.625rem 0.375rem;
    padding: 0 0.5625rem 0 0.75rem;
    border-radius: 0.5625rem;
    color: var(--ash);
    cursor: text;
    flex: none;
  }

  .findM:hover {
    background: #151515;
  }

  .findM:focus-within {
    background: var(--lift);
    box-shadow: inset 0 0 0 1px rgba(143, 176, 255, 0.35);
  }

  .qM {
    flex: 1;
    min-width: 0;
    height: 100%;
    background: none;
    border: 0;
    outline: 0;
    color: var(--chalk);
    font: inherit;
    font-size: 0.9375rem;
  }

  .qM::placeholder {
    color: var(--ash);
  }

  .qM:focus,
  .qM:focus-visible {
    outline: 0;
  }

  .qM::-webkit-search-cancel-button {
    -webkit-appearance: none;
  }

  .findM kbd {
    min-width: 1.375rem;
    height: 1.375rem;
    display: grid;
    place-items: center;
    border: 1px solid rgba(255, 255, 255, 0.1);
    border-radius: 0.375rem;
    background: #1a1a1a;
    font: 0.75rem/1 ui-monospace, monospace;
    color: var(--ash);
    flex: none;
  }

  .findM:focus-within kbd {
    visibility: hidden;
  }

  .clearFindM {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.375rem;
    height: 1.375rem;
    border-radius: 0.375rem;
    color: var(--ash);
    flex: none;
  }

  .clearFindM:hover {
    color: var(--chalk);
  }

  .listM {
    flex: 1;
    min-height: 0;
    overflow: auto;
    overscroll-behavior: contain;
    padding: 2px 0.625rem 1rem;
  }

  .capM {
    margin: 1.375rem 0.75rem 0.375rem;
    font-size: 0.8125rem;
    color: var(--dust);
  }

  .capM:first-child {
    margin-top: 0.5rem;
  }

  .itM {
    display: flex;
    align-items: center;
    gap: 0.6875rem;
    width: 100%;
    min-height: 2.5rem;
    margin-bottom: 2px;
    padding: 0.5rem 0.75rem;
    border-radius: 0.5625rem;
    color: #999;
    font-size: 0.90625rem;
  }

  .itM:hover {
    background: #161616;
    color: #d6d6d6;
  }

  .itM[aria-current="page"] {
    background: var(--lift);
    color: #fff;
  }

  .lbM {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .subM {
    color: #aaa;
    font-size: 0.78125rem;
  }

  .monoSubM {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.6875rem;
  }

  .lampN {
    width: 0.4375rem;
    height: 0.4375rem;
    border-radius: 50%;
    background: #d9ab67;
    flex: none;
  }

  .lampN.up {
    background: #76b792;
  }

  .chvM {
    display: none;
    margin-left: auto;
    color: var(--dust);
    flex: none;
  }

  .emptyM {
    padding: 0.875rem 0.75rem;
    color: var(--ash);
    font-size: 0.875rem;
  }

  .mainM {
    display: flex;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
    position: relative;
    background: var(--soot);
  }

  .barM {
    flex: none;
    display: flex;
    align-items: center;
    gap: 0.375rem;
    height: 3.5rem;
    padding: 0 0.75rem 0 1.5rem;
    border-bottom: 1px solid var(--seam2);
  }

  :global(.zavod-settings-crumb) {
    flex: 1;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: 0.625rem;
    margin: 0;
    font-size: 0.9375rem;
    font-weight: 400;
    white-space: nowrap;
    overflow: hidden;
  }

  .crumbRootM {
    color: var(--ash);
    flex: none;
  }

  .sepM {
    color: #4a4a4a;
    flex: none;
  }

  .hereM {
    color: var(--chalk);
    font-weight: 500;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  :global(.zavod-settings-icon-btn) {
    display: grid;
    place-items: center;
    width: 2.125rem;
    height: 2.125rem;
    border-radius: 0.5rem;
    color: var(--ash);
    flex: none;
  }

  :global(.zavod-settings-icon-btn:hover),
  .txbM:hover {
    background: #151515;
    color: var(--chalk);
  }

  .txbM {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    height: 2rem;
    padding: 0 0.625rem;
    border-radius: 0.5rem;
    color: #cfcfcf;
    font-size: 0.875rem;
    white-space: nowrap;
    flex: none;
  }

  .resetM {
    white-space: nowrap;
  }

  :global(.zavod-settings-icon-btn.upM) {
    display: none;
  }

  .askM {
    flex: none;
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.625rem 0.75rem;
    padding: 0.75rem 1.5rem;
    border-bottom: 1px solid var(--seam2);
    background: #0c0c0c;
    font-size: 0.875rem;
    overflow-wrap: anywhere;
  }

  .askM p {
    margin: 0;
    flex: 1;
    min-width: 11.25rem;
  }

  .actionsN {
    display: flex;
    gap: 0.625rem;
    flex-wrap: wrap;
    align-items: center;
  }

  .paneM {
    flex: 1;
    min-height: 0;
    overflow: auto;
    overscroll-behavior: contain;
    scroll-padding: 1.5rem;
  }

  .colM {
    max-width: 63.5rem;
    margin: 0 auto;
    padding: 2.5rem 3.5rem 6rem;
  }

  .secM + .secM {
    margin-top: 2.5rem;
  }

  .secHeadM {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    margin: 0 0 0.875rem;
    padding: 0 1.25rem;
  }

  .secM h3 {
    margin: 0 0 0.875rem;
    padding: 0 1.25rem;
    font-size: 1.1875rem;
    font-weight: 600;
    letter-spacing: -0.01em;
    color: #f3f3f3;
    text-wrap: balance;
  }

  .secHeadM h3 {
    margin: 0;
    padding: 0;
  }

  .boxM {
    border: 1px solid rgba(240, 236, 224, 0.08);
    border-radius: 0.75rem;
    background: #10100f;
    overflow: hidden;
  }

  .rowM {
    position: relative;
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: center;
    column-gap: 1.75rem;
    min-height: 4.75rem;
    min-width: 0;
    padding: 1.125rem 1.25rem;
    transition: background-color 0.6s;
  }

  .rowM + .rowM {
    border-top: 1px solid var(--seam2);
  }

  .rowM.hitM {
    background: #0d1017;
  }

  .rowM.hitM::before {
    content: "";
    position: absolute;
    left: 0;
    top: 0.875rem;
    bottom: 0.875rem;
    width: 2px;
    border-radius: 2px;
    background: var(--ring);
  }

  .txtM {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .ttlM {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 1rem;
    font-weight: 500;
    color: var(--chalk);
  }

  .hintM,
  :global(.zavod-settings-hint) {
    margin: 0.25rem 0 0;
    font-size: 0.875rem;
    color: #a5a5a5;
    text-wrap: pretty;
  }

  .ctlM {
    display: flex;
    align-items: center;
    justify-self: end;
    min-width: 0;
  }

  .selM {
    position: relative;
    display: inline-flex;
    max-width: 100%;
  }

  .selM select {
    appearance: none;
    -webkit-appearance: none;
    width: 100%;
    max-width: 100%;
    height: 2.125rem;
    padding: 0 2.125rem 0 0.75rem;
    border: 1px solid rgba(240, 236, 224, 0.12);
    border-radius: 0.5rem;
    background: #151514;
    color: var(--chalk);
    font: inherit;
    font-size: 0.90625rem;
    cursor: pointer;
    text-overflow: ellipsis;
  }

  .selM select.warmModeM,
  .pillM.warmModeM {
    color: #efb17e;
  }

  .selM select:hover {
    border-color: rgba(255, 255, 255, 0.2);
  }

  .inM {
    width: min(15rem, 100%);
    height: 2.125rem;
    padding: 0 0.75rem;
    border: 1px solid rgba(240, 236, 224, 0.12);
    border-radius: 0.5rem;
    background: #151514;
    color: var(--chalk);
    font: inherit;
    font-size: 0.90625rem;
  }

  .inM:hover {
    border-color: rgba(255, 255, 255, 0.2);
  }

  .inM:focus {
    outline: none;
    border-color: var(--line-focus, rgba(240, 236, 224, 0.35));
  }

  .selChevM {
    position: absolute;
    right: 0.625rem;
    top: 50%;
    width: 1rem;
    height: 1rem;
    margin-top: -0.5rem;
    pointer-events: none;
    color: var(--ash);
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }

  .valM {
    color: #bdbdbd;
    font-size: 0.90625rem;
    text-align: right;
    overflow-wrap: anywhere;
  }

  .executorValM {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
  }

  .monoM {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.84375rem;
  }

  .pillM {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.25rem 0.625rem;
    border-radius: 0.5rem;
    border: 1px solid rgba(240, 236, 224, 0.1);
    background: #151514;
    color: var(--chalk);
    font-size: 0.78125rem;
    white-space: nowrap;
  }

  .capListM {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.375rem;
  }

  .noticeN {
    padding: 0.75rem 1rem;
    border-top: 1px solid var(--seam);
    color: #d3c6a9;
    font: 0.8125rem/1.5 system-ui, -apple-system, sans-serif;
    overflow-wrap: anywhere;
  }

  .goM,
  .noM {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    height: 1.875rem;
    padding: 0 0.75rem;
    border-radius: 0.5rem;
    font-size: 0.84375rem;
    font-weight: 500;
    white-space: nowrap;
  }

  .goM {
    background: #ececec;
    color: #111;
  }

  .goM:hover {
    background: #fff;
  }

  .noM {
    border: 1px solid rgba(255, 255, 255, 0.12);
    color: #d4d4d4;
  }

  .noM:hover {
    background: #151515;
  }

  .goM:disabled,
  .noM:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .goM:disabled:hover {
    background: #ececec;
  }

  .noM:disabled:hover {
    background: none;
  }

  .launchHitM {
    box-shadow: inset 2px 0 0 var(--ring);
  }

  .secM h3.launchHeadingM,
  :global(.zavod-settings-dialog.is-phone) .secM h3.launchHeadingM {
    margin: 1.25rem 0 0.5rem;
    font-size: 0.8125rem;
    font-weight: 500;
    color: #aaa9a2;
  }

  .launchIntroM {
    padding: 0.875rem 1.25rem;
    background: var(--well);
    border-bottom: 1px solid var(--seam2);
  }

  .launchSubM {
    margin: 0;
  }

  .launchOfflineM,
  .launchStatusM {
    padding: 0.875rem 1.25rem;
    border-bottom: 1px solid var(--seam2);
    color: var(--ash);
    font-size: 0.84375rem;
    line-height: 1.45;
  }

  .launchErrBarM {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    flex-wrap: wrap;
    padding: 0.75rem 1.25rem;
    border-top: 1px solid var(--seam2);
    background: rgba(255, 157, 143, 0.06);
    color: var(--rust);
    font-size: 0.84375rem;
  }

  .launchEntryM {
    padding: 1rem 1.25rem;
  }

  .launchEntryM + .launchEntryM {
    border-top: 1px solid var(--seam2);
  }

  .launchEntryHeadM {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    flex-wrap: wrap;
    margin-bottom: 0.75rem;
  }

  .launchEntryTitleM {
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: 0.5rem 0.75rem;
    min-width: 0;
  }

  .launchDefaultBinM {
    font-size: 0.78125rem;
    color: var(--ash);
    overflow-wrap: anywhere;
  }

  .launchDefaultBinM code {
    color: #bdbdbd;
    font-size: 0.75rem;
  }

  .launchBadgeM {
    display: inline-flex;
    align-items: center;
    padding: 2px 0.5rem;
    border-radius: 62.4375rem;
    border: 1px solid rgba(118, 183, 146, 0.35);
    background: rgba(118, 183, 146, 0.12);
    color: #9ed4b4;
    font-size: 0.71875rem;
    font-weight: 500;
    white-space: nowrap;
  }

  .launchFieldsM {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }

  .launchFieldM {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    min-width: 0;
  }

  .launchLabelM {
    font-size: 0.78125rem;
    font-weight: 500;
    color: #cfcfcf;
  }

  .launchInputM {
    width: 100%;
    max-width: 100%;
  }

  .launchTextareaM {
    width: 100%;
    min-height: 4.75rem;
    padding: 0.5rem 0.75rem;
    border: 1px solid rgba(240, 236, 224, 0.12);
    border-radius: 0.5rem;
    background: #151514;
    color: var(--chalk);
    line-height: 1.45;
    resize: vertical;
  }

  .launchTextareaM:hover {
    border-color: rgba(255, 255, 255, 0.2);
  }

  .launchTextareaM:focus {
    outline: none;
    border-color: var(--line-focus, rgba(240, 236, 224, 0.35));
  }

  .launchInputM:disabled,
  .launchTextareaM:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .launchFieldHintM {
    margin: 0;
    font-size: 0.75rem;
    color: var(--ash);
  }

  .launchFieldErrM {
    margin-top: 2px;
    font-size: 0.78125rem;
    color: var(--rust);
    overflow-wrap: anywhere;
  }

  .launchFooterM {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    flex-wrap: wrap;
    gap: 0.625rem;
    padding: 0.75rem 1.25rem;
    border-top: 1px solid var(--seam2);
    background: var(--well);
  }

  .exM {
    padding: 0.875rem 1.25rem 1rem;
    border-top: 1px solid var(--seam2);
    background: #0c0c0b;
  }

  .feedSampleM {
    min-width: 0;
    overflow: hidden;
  }

  .capxM {
    margin-bottom: 0.625rem;
    font-size: 0.78125rem;
    color: var(--dust);
  }

  .exTurnsM {
    display: flex;
    flex-direction: column;
    gap: 1rem;
    padding-left: 0.5rem;
  }

  .exTurnM {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
  }

  .exTurnLabelM {
    font-size: 0.75rem;
    color: var(--ash);
  }

  .exStripM {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.8125rem;
    color: #c4c4c4;
  }

  .exTicksM {
    display: inline-flex;
    align-items: center;
    gap: 2px;
  }

  .exTicksM i {
    display: block;
    width: 2px;
    height: 0.75rem;
    border-radius: 62.4375rem;
    background: rgba(255, 255, 255, 0.2);
  }

  .exTicksM i.exTickBrightM {
    background: rgba(255, 255, 255, 0.38);
  }

  .exCountStrongM {
    font-weight: 400;
    color: #c4c4c4;
  }

  .exToolsM {
    color: var(--ash);
  }

  .exStripM :global(.exChevM) {
    color: var(--ash);
  }

  .exDetailListM {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
    padding: 0.25rem 0 0 1rem;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.71875rem;
  }

  .exDetailItemM {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }

  .exDotM {
    width: 0.375rem;
    height: 0.375rem;
    border-radius: 50%;
    background: rgba(255, 255, 255, 0.35);
    flex: none;
  }

  .exVerbM {
    font-size: 0.6875rem;
    letter-spacing: 0.04em;
    color: var(--ash);
  }

  .exCmdTextM {
    color: var(--chalk);
  }

  .exExpandedCardM {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding-top: 0.25rem;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.75rem;
  }

  .exExpandedHeadM {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .exExpandedMetaM {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.6875rem;
    color: var(--ash);
  }

  .exExitM {
    padding: 2px 0.375rem;
    border-radius: 0.3125rem;
    border: 1px solid rgba(255, 255, 255, 0.1);
    background: rgba(255, 255, 255, 0.03);
    color: #c4c4c4;
  }

  .exMoreM {
    text-decoration: underline;
    text-decoration-color: rgba(255, 255, 255, 0.25);
    text-underline-offset: 2px;
  }

  .exShellLineM {
    padding-left: 1.5rem;
    color: #c4c4c4;
  }

  .exPromptM {
    color: var(--dust);
  }

  .exOutputBoxM {
    margin-left: 1.5rem;
    padding: 0.5rem 0.75rem;
    border-radius: 0.5rem;
    border: 1px solid var(--seam);
    background: #0d0d0d;
    color: #c4c4c4;
  }

  .noteM {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.625rem 0.75rem;
    margin: 0 0 1.5rem;
    padding: 0.875rem 1.125rem;
    border: 1px solid var(--seam);
    border-radius: 0.75rem;
    background: #0b0b0b;
    color: #cfcfcf;
    font-size: 0.875rem;
  }

  .noteM p {
    margin: 0;
    flex: 1;
    min-width: 12.5rem;
  }

  .warnNoteM {
    border-color: rgba(217, 171, 103, 0.32);
    color: #e6c692;
  }

  .badNoteM {
    border-color: rgba(255, 157, 143, 0.35);
    color: var(--rust);
  }

  .resetBoxM {
    margin-top: 0.75rem;
    padding: 1rem;
    border: 1px solid #383837;
    border-radius: 0.75rem;
    background: #101010;
    color: var(--chalk);
    font: 0.875rem/1.5 system-ui, -apple-system, sans-serif;
    overflow-wrap: anywhere;
  }

  .resetTitleM {
    font-weight: 500;
    color: var(--chalk);
  }

  .resetListM {
    list-style: none;
    margin: 0;
    padding: 0;
  }

  .resetLineM {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem 1rem;
    flex-wrap: wrap;
    margin-top: 0.625rem;
    font-size: 0.84375rem;
  }

  .resetLineM span:last-child {
    color: #bebeb9;
  }

  .resetLineM strong {
    color: var(--chalk);
    font-weight: 500;
  }

  .resetActionsM {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 0.625rem;
    margin-top: 0.875rem;
  }

  .stM.floatM {
    position: absolute;
    z-index: 4;
    bottom: max(1.125rem, env(safe-area-inset-bottom));
    left: 50%;
    transform: translateX(-50%);
    width: max-content;
    max-width: calc(100% - 2rem);
    margin: 0;
    padding: 0.5625rem 0.75rem 0.625rem 1rem;
    display: flex;
    align-items: center;
    gap: 1.375rem;
    background: #242423;
    color: #eee;
    border: 1px solid #444442;
    border-radius: 0.8125rem;
    box-shadow: 0 6px 26px rgba(0, 0, 0, 0.6);
    overflow: hidden;
    font-size: 0.84375rem;
  }

  .receiptM {
    color: inherit;
    white-space: nowrap;
  }

  .floatActionsM {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex: none;
  }

  :global(.zavod-settings-icon-btn.toastCloseM) {
    width: 1.75rem;
    height: 1.75rem;
  }

  .timedTrackM {
    position: absolute;
    inset: auto 0 0;
    height: 2px;
    background: rgba(255, 255, 255, 0.08);
    pointer-events: none;
  }

  .timedBarM {
    height: 100%;
    background: #9bc6b2;
    transition: width 75ms linear;
  }

  @media (max-width: 1180px) {
    .shellM {
      grid-template-columns: 252px minmax(0, 1fr);
    }

    .colM {
      padding: 2rem 2.25rem 6rem;
    }

    .rowM {
      min-height: 4.5rem;
    }
  }

  @media (max-height: 900px) and (min-width: 701px) {
    .colM {
      padding-top: 1.75rem;
    }

    .secM + .secM {
      margin-top: 2rem;
    }
  }

  /* Desktop compact rules */
  @media (min-width: 801px) {
    :global(.zavod-settings-dialog) {
      max-width: 80rem;
      max-height: 60rem;
      border-radius: 1rem;
    }

    .shellM {
      grid-template-columns: 240px minmax(0, 1fr);
    }

    .itM {
      min-height: 2rem;
      font-size: 0.875rem;
      line-height: 1.25rem;
      padding: 0.375rem 0.625rem;
      gap: 0.625rem;
    }

    .capM {
      margin: 1rem 0.625rem 0.3125rem;
      font-size: 0.6875rem;
    }

    .findM {
      height: 2rem;
      margin: 0.5rem 0.625rem;
    }

    .qM,
    :global(.zavod-settings-crumb) {
      font-size: 0.875rem;
    }

    .barM {
      height: 3rem;
    }

    .colM {
      max-width: 56rem;
      padding: 1.5rem 1.5rem 6rem;
    }

    .secM + .secM {
      margin-top: 2rem;
    }

    .secHeadM {
      padding: 0 1rem;
      margin-bottom: 0.625rem;
    }

    .secM h3 {
      font-size: 1rem;
      line-height: 1.75rem;
      padding: 0 1rem;
      margin-bottom: 0.625rem;
    }

    .secHeadM h3 {
      padding: 0;
      margin-bottom: 0;
    }

    .rowM {
      padding: 0.75rem 1rem;
      min-height: 44px;
    }

    .launchIntroM,
    .launchOfflineM,
    .launchStatusM,
    .launchErrBarM,
    .launchEntryM,
    .launchFooterM {
      padding-left: 1rem;
      padding-right: 1rem;
    }

    .ttlM {
      font-size: 0.875rem;
      line-height: 1.25rem;
    }

    .hintM,
    :global(.zavod-settings-hint) {
      font-size: 0.75rem;
      line-height: 1rem;
    }

    .selM select {
      min-width: 10rem;
      height: 2rem;
      font-size: 0.875rem;
    }
  }

  /* Mobile layout for narrow viewports and explicit isPhone prop */
  :global(.zavod-settings-dialog.is-phone) {
    width: 100vw;
    height: 100dvh;
    max-width: none;
    max-height: none;
    border: 0;
    border-radius: 0;
  }

  :global(.zavod-settings-dialog.is-phone) .shellM {
    display: flex;
    flex-direction: column;
  }

  :global(.zavod-settings-dialog.is-phone) .navM {
    flex: 1;
    border: 0;
    background: var(--soot);
  }

  :global(.zavod-settings-dialog.is-phone) .listV .mainM {
    order: -1;
    flex: none;
  }

  :global(.zavod-settings-dialog.is-phone) .listV .paneM,
  :global(.zavod-settings-dialog.is-phone) .listV .sepM,
  :global(.zavod-settings-dialog.is-phone) .listV .hereM {
    display: none;
  }

  :global(.zavod-settings-dialog.is-phone) .pageV .navM {
    display: none;
  }

  :global(.zavod-settings-dialog.is-phone) .pageV .mainM {
    flex: 1;
  }

  :global(.zavod-settings-dialog.is-phone) .pageV :global(.zavod-settings-icon-btn.upM) {
    display: grid;
  }

  :global(.zavod-settings-dialog.is-phone) .pageV .crumbRootM,
  :global(.zavod-settings-dialog.is-phone) .pageV .sepM {
    display: none;
  }

  :global(.zavod-settings-dialog.is-phone) .barM {
    height: 3.25rem;
    padding: 0 0.25rem 0 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .pageV .barM {
    padding-left: 0.25rem;
  }

  :global(.zavod-settings-dialog.is-phone .zavod-settings-icon-btn) {
    width: 44px;
    height: 44px;
  }

  :global(.zavod-settings-dialog.is-phone) .txbM {
    height: 44px;
  }

  :global(.zavod-settings-dialog.is-phone) .findM {
    height: 44px;
    margin: 0.75rem 1rem 0.5rem;
    background: #111;
  }

  :global(.zavod-settings-dialog.is-phone) .findM kbd {
    display: none;
  }

  :global(.zavod-settings-dialog.is-phone) .listM {
    padding: 0 0.75rem 1.5rem;
  }

  :global(.zavod-settings-dialog.is-phone) .itM {
    min-height: 3rem;
    font-size: 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .chvM {
    display: flex;
  }

  :global(.zavod-settings-dialog.is-phone) .colM {
    padding: 1.25rem 1rem 6rem;
  }

  :global(.zavod-settings-dialog.is-phone) .secM + .secM {
    margin-top: 1.75rem;
  }

  :global(.zavod-settings-dialog.is-phone) .secHeadM,
  :global(.zavod-settings-dialog.is-phone) .secM h3 {
    padding: 0 1rem;
    font-size: 1.0625rem;
  }

  :global(.zavod-settings-dialog.is-phone) .secHeadM h3 {
    padding: 0;
  }

  :global(.zavod-settings-dialog.is-phone) .rowM {
    grid-template-columns: minmax(0, 1fr);
    row-gap: 0.75rem;
    padding: 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .ctlM {
    justify-self: stretch;
  }

  :global(.zavod-settings-dialog.is-phone) .selM,
  :global(.zavod-settings-dialog.is-phone) .selM select {
    width: 100%;
    max-width: none;
  }

  :global(.zavod-settings-dialog.is-phone) .selM select {
    height: 44px;
    font-size: 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .valM {
    text-align: left;
  }

  :global(.zavod-settings-dialog.is-phone) .goM,
  :global(.zavod-settings-dialog.is-phone) .noM {
    min-height: 44px;
  }

  :global(.zavod-settings-dialog.is-phone) .exM {
    padding: 0.875rem 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .askM {
    padding: 0.75rem 1rem;
  }

  @media (max-width: 700px) {
    :global(.zavod-settings-dialog) {
      width: 100vw;
      height: 100dvh;
      max-width: none;
      max-height: none;
      border: 0;
      border-radius: 0;
    }

    .shellM {
      display: flex;
      flex-direction: column;
    }

    .navM {
      flex: 1;
      border: 0;
      background: var(--soot);
    }

    .listV .mainM {
      order: -1;
      flex: none;
    }

    .listV .paneM,
    .listV .sepM,
    .listV .hereM {
      display: none;
    }

    .pageV .navM {
      display: none;
    }

    .pageV .mainM {
      flex: 1;
    }

    .pageV :global(.zavod-settings-icon-btn.upM) {
      display: grid;
    }

    .pageV .crumbRootM,
    .pageV .sepM {
      display: none;
    }

    .barM {
      height: 3.25rem;
      padding: 0 0.25rem 0 1rem;
    }

    .pageV .barM {
      padding-left: 0.25rem;
    }

    :global(.zavod-settings-icon-btn) {
      width: 44px;
      height: 44px;
    }

    .txbM {
      height: 44px;
    }

    .findM {
      height: 44px;
      margin: 0.75rem 1rem 0.5rem;
      background: #111;
    }

    .findM kbd {
      display: none;
    }

    .listM {
      padding: 0 0.75rem 1.5rem;
    }

    .itM {
      min-height: 3rem;
      font-size: 1rem;
    }

    .chvM {
      display: flex;
    }

    .colM {
      padding: 1.25rem 1rem 6rem;
    }

    .secM + .secM {
      margin-top: 1.75rem;
    }

    .secHeadM,
    .secM h3 {
      padding: 0 1rem;
      font-size: 1.0625rem;
    }

    .secHeadM h3 {
      padding: 0;
    }

    .rowM {
      grid-template-columns: minmax(0, 1fr);
      row-gap: 0.75rem;
      padding: 1rem;
    }

    .ctlM {
      justify-self: stretch;
    }

    .selM,
    .selM select {
      width: 100%;
      max-width: none;
    }

    .selM select {
      height: 44px;
      font-size: 1rem;
    }

    .valM {
      text-align: left;
    }

    .goM,
    .noM {
      height: 2.5rem;
    }

    .exM {
      padding: 0.875rem 1rem;
    }

    .askM {
      padding: 0.75rem 1rem;
    }
  }

  @media (pointer: coarse) {
    :global(.zavod-settings-icon-btn),
    :global(.zavod-settings-icon-btn.toastCloseM),
    .clearFindM {
      width: 44px;
      height: 44px;
      min-width: 44px;
      min-height: 44px;
    }

    .txbM,
    .goM,
    .noM,
    .itM {
      min-height: 44px;
    }
  }

  .monoInlineM {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.78125rem;
    padding: 0.0625rem 0.3125rem;
    border-radius: 0.25rem;
    background: rgba(255, 255, 255, 0.06);
    color: var(--chalk);
  }

  .permIntroM {
    padding: 0.875rem 1.25rem;
    border-bottom: 1px solid var(--seam2);
    background: var(--well);
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }

  .permIntroM .hintM {
    margin: 0;
  }

  .permTabsM {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }

  .permTabM {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.375rem 0.6875rem;
    border-radius: 0.5rem;
    border: 1px solid rgba(255, 255, 255, 0.09);
    background: rgba(255, 255, 255, 0.02);
    color: var(--ash);
    font-size: 0.8125rem;
    font-weight: 500;
    transition: background-color 120ms ease, color 120ms ease, border-color 120ms ease;
  }

  .permTabM:hover {
    background: rgba(255, 255, 255, 0.05);
    color: var(--chalk);
  }

  .permTabM.isActive {
    background: rgba(255, 255, 255, 0.09);
    border-color: rgba(255, 255, 255, 0.22);
    color: var(--chalk);
  }

  .permTabCountM {
    font-size: 0.6875rem;
    padding: 0 0.3125rem;
    border-radius: 999px;
    background: rgba(255, 255, 255, 0.1);
    color: var(--chalk);
    font-variant-numeric: tabular-nums;
  }

  .permBodyM {
    padding: 1rem 1.25rem;
    display: flex;
    flex-direction: column;
    gap: 0.875rem;
  }

  .legacyRulesM {
    border-top: 1px solid var(--seam2);
    padding-top: 0.875rem;
  }

  .permFormM {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }

  .permKindSelM {
    flex: none;
    width: 6.5rem;
  }

  .permKindSelM select {
    width: 100%;
    min-width: 0;
  }

  .permInputM {
    flex: 1 1 12rem;
    min-width: 0;
  }

  .permEmptyM {
    margin: 0;
    font-size: 0.8125rem;
    color: var(--ash);
  }

  .permEmptyM code {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    color: var(--chalk);
  }

  .permListsM {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }

  .permGroupM {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
  }

  .permGroupLabelM {
    font-size: 0.75rem;
    font-weight: 500;
  }

  .permAllowTextM {
    color: #9ed4b4;
    font-weight: 500;
  }

  .permDenyTextM {
    color: #f3a195;
    font-weight: 500;
  }

  .permChipsM {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }

  .permChipM {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    max-width: 100%;
    padding: 0.25rem 0.375rem 0.25rem 0.5625rem;
    border-radius: 0.5rem;
    font-size: 0.78125rem;
    line-height: 1.3;
  }

  .permChipM code {
    overflow-wrap: anywhere;
  }

  .permChipAllowM {
    border: 1px solid rgba(118, 183, 146, 0.3);
    background: rgba(118, 183, 146, 0.1);
    color: #b7e4c7;
  }

  .permChipDenyM {
    border: 1px solid rgba(255, 134, 118, 0.3);
    background: rgba(255, 134, 118, 0.1);
    color: #f7b6ad;
  }

  .permChipRemoveM {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.375rem;
    height: 1.375rem;
    border-radius: 0.375rem;
    color: inherit;
    opacity: 0.75;
    flex: none;
  }

  .permChipRemoveM:hover {
    opacity: 1;
    background: rgba(255, 255, 255, 0.1);
  }

  :global(.zavod-settings-dialog.is-phone) .permIntroM,
  :global(.zavod-settings-dialog.is-phone) .permBodyM {
    padding-left: 1rem;
    padding-right: 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .permTabM,
  :global(.zavod-settings-dialog.is-phone) .permChipRemoveM {
    min-height: 44px;
    min-width: 44px;
  }

  :global(.zavod-settings-dialog.is-phone) .permInputM {
    min-height: 44px;
    font-size: 1rem;
  }

  :global(.zavod-settings-dialog.is-phone) .permChipM {
    padding: 0 0 0 0.75rem;
  }

  :global(.zavod-settings-dialog.is-phone) .permKindSelM {
    width: 100%;
  }

  :global(.zavod-settings-dialog.is-phone) .clearFindM {
    width: 44px;
    height: 44px;
    min-width: 44px;
    min-height: 44px;
  }

  @media (prefers-reduced-motion: reduce) {
    .rowM,
    .timedBarM {
      transition: none;
    }
  }
</style>
