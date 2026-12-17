<script lang="ts">
  import type {
    Capabilities,
    NodeInfo,
    Schemas,
    Session,
  } from "../../gen/client.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import {
    getPermissionModeMeta,
    pickDefaultPermissionMode,
  } from "../../lib/permissionModes.js";
  import {
    formatLocalPreferenceValue,
    normalizePermissionRulesRecord,
    type HarnessPermissionRules,
    type PreferencesStore,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import AgySharedPermissions from "../sidebar/AgySharedPermissions.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";
  import type { PendingResetPreview } from "./types.js";

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    session?: Session | null;
    sessionIsOnThisNode?: boolean;
    isPhone?: boolean;
    agySharedApi?: AgySharedApi;
    onRestartAgy?: (nodeId: string, sessionId: string) => void | Promise<void>;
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
    onOpenLaunchHarness: (harness: string) => void;
  }

  let {
    node,
    isLocal,
    nodeDisplayName,
    preferences,
    session = null,
    sessionIsOnThisNode = false,
    isPhone = false,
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
    onOpenLaunchHarness,
  }: Props = $props();

  const BASE_HARNESSES = ["codex", "agy", "pi"] as const;

  let activeHarness = $state<string>("codex");
  let lastInitKey = "";
  let pendingElevatedMode = $state<{ readonly harness: string; readonly mode: string } | null>(
    null,
  );
  let savingRemote = $state(false);
  let ruleKind = $state<"allow" | "deny">("allow");
  let ruleDraft = $state("");
  let ruleError = $state<string | null>(null);
  let showRestartAgyPrompt = $state(false);
  let restartingAgy = $state(false);
  let legacyOpen = $state(true);

  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const localReady = $derived(
    !isLocal ||
      !supportsSettings ||
      !isOnline ||
      (preferences.serverSyncLoaded && preferences.serverSyncNodeId === node.nodeId) ||
      Boolean(preferences.serverSyncError),
  );
  const remoteReady = $derived(isLocal || remoteSettings !== null);
  const readOnly = $derived(
    !isLocal
      ? !isOnline || !supportsSettings || savingRemote || remoteLoading || !remoteReady
      : preferences.serverSyncConflict,
  );

  const effectiveModes = $derived<Readonly<Record<string, string>>>(
    isLocal
      ? preferences.harnessDefaultModes
      : (remoteSettings?.settings?.harnessDefaultModes ?? {}),
  );

  const effectiveRulesMap = $derived<Readonly<Record<string, HarnessPermissionRules>>>(
    isLocal
      ? preferences.permissionRules
      : normalizePermissionRulesRecord(remoteSettings?.settings?.permissionRules),
  );

  const capabilitiesByHarness = $derived.by(() => {
    const map: Record<string, Capabilities> = Object.create(null);
    for (const cap of node.capabilities ?? []) {
      map[cap.harness.toLowerCase()] = cap;
    }
    return map;
  });

  const harnessIds = $derived.by(() => {
    const out: string[] = [...BASE_HARNESSES];
    const seen: Record<string, true> = Object.create(null);
    for (const h of out) seen[h] = true;
    for (const cap of node.capabilities ?? []) {
      const k = cap.harness.toLowerCase();
      if (!seen[k]) {
        seen[k] = true;
        out.push(k);
      }
    }
    for (const k of Object.keys(effectiveRulesMap)) {
      if (!seen[k]) {
        seen[k] = true;
        out.push(k);
      }
    }
    return out;
  });

  $effect(() => {
    const id = node.nodeId;
    const sessHarness =
      session && sessionIsOnThisNode ? session.harness.toLowerCase() : "";
    const initKey = `${id}:${sessHarness}`;
    pendingElevatedMode = null;
    ruleDraft = "";
    ruleError = null;
    showRestartAgyPrompt = false;
    legacyOpen = true;
    if (initKey !== lastInitKey) {
      lastInitKey = initKey;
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
    } else if (!harnessIds.includes(activeHarness)) {
      activeHarness = harnessIds[0] ?? "codex";
    }
  });

  const activeCap = $derived<Capabilities | null>(
    capabilitiesByHarness[activeHarness] ?? null,
  );
  const activeNotice = $derived(harnessNotice(activeCap ?? undefined));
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

  const modeSelectOptions = $derived<readonly SelectMenuOption<string>[]>(
    availableModeIds.map((modeId) => {
      const meta = getPermissionModeMeta(modeId, activeCap?.permissionModeKinds);
      return {
        value: modeId,
        label: meta.label,
        description: meta.description,
        tone: meta.warmAccent ? "amber" : "default",
      };
    }),
  );

  const activeRules = $derived<HarnessPermissionRules>(
    effectiveRulesMap[activeHarness] ?? { allow: [], deny: [] },
  );
  const legacyAgyRules = $derived.by(() => {
    const entry = effectiveRulesMap["agy"];
    if (!entry) return [] as Array<{ kind: "allow" | "deny"; pattern: string }>;
    return [
      ...entry.deny.map((pattern) => ({ kind: "deny" as const, pattern })),
      ...entry.allow.map((pattern) => ({ kind: "allow" as const, pattern })),
    ];
  });

  const sessionModified = $derived(
    isLocal ? preferences.getModifiedFieldsForSection("session") : [],
  );
  const showingSessionReset = $derived(pendingReset?.target === "session");

  function ruleCountFor(h: string): number {
    const r = effectiveRulesMap[h];
    if (!r) return 0;
    return r.allow.length + r.deny.length;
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
    activeHarness = target;
    pendingElevatedMode = null;
    ruleError = null;
    const list = (event.currentTarget as HTMLElement | null)?.closest('[role="tablist"]');
    list?.querySelectorAll<HTMLButtonElement>('[role="tab"]')?.[nextIdx]?.focus();
  }

  async function commitMode(harness: string, nextMode: string): Promise<void> {
    if (readOnly) return;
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
      savingRemote = false;
    }
  }

  function handleModeSelect(nextMode: string): void {
    if (readOnly || nextMode === savedMode) {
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
      if (ok) ruleDraft = "";
    } finally {
      savingRemote = false;
    }
  }

  async function handleRemoveRule(
    harness: string,
    kind: "allow" | "deny",
    pattern: string,
  ): Promise<void> {
    if (readOnly) return;
    if (isLocal) {
      preferences.removePermissionRule(harness, kind, pattern);
      return;
    }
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
      savingRemote = false;
    }
  }

  async function handleRestartAgy(): Promise<void> {
    if (!onRestartAgy || !session || restartingAgy) return;
    restartingAgy = true;
    try {
      await onRestartAgy(node.nodeId, session.id);
      showRestartAgyPrompt = false;
    } finally {
      restartingAgy = false;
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
        Доступ <span class="font-normal text-text-faint">/</span> {nodeDisplayName}
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted">
        Режим по умолчанию для новых сессий и списки правил сред на узле {nodeDisplayName}.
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
    <div
      data-testid="settings-reset-preview"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/50 p-3.5 text-xs"
    >
      <div class="font-medium text-text-primary">{pendingReset.title}</div>
      <ul class="mt-2 space-y-1 text-text-secondary">
        {#each pendingReset.changes as change (change.field)}
          <li>
            {change.label}:
            <span class="text-text-muted">
              {formatLocalPreferenceValue(change.field, change.previousValue)}
            </span>
            →
            <span class="font-medium text-text-primary">
              {formatLocalPreferenceValue(change.field, change.nextValue)}
            </span>
          </li>
        {/each}
      </ul>
      <div class="mt-3 flex flex-wrap gap-2">
        <Button
          variant="warning"
          size="sm"
          data-testid="settings-reset-confirm-btn"
          onclick={onConfirmReset}
        >
          Сбросить по умолчанию
        </Button>
        <Button
          variant="secondary"
          size="sm"
          data-testid="settings-reset-cancel-btn"
          onclick={onCancelReset}
        >
          Отмена
        </Button>
      </div>
    </div>
  {/if}

  {#if !isOnline}
    <div
      role="status"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
    >
      Узел сейчас не в сети — настройки доступа открыты только для просмотра.
    </div>
  {:else if !isLocal && !supportsSettings}
    <div
      role="status"
      class="rounded-lg border border-border-default bg-bg-surface px-3.5 py-2.5 text-xs text-text-secondary"
    >
      Эта версия узла не поддерживает серверные настройки доступа. Обновите узел, чтобы редактировать их.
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

  {#if session && sessionIsOnThisNode}
    <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border-subtle bg-bg-panel px-3.5 py-2.5 text-xs">
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        <span class="text-text-muted">Открытая сессия:</span>
        <span class="truncate font-medium text-text-primary">{session.title || session.id}</span>
        <Badge tone="neutral" mono>{session.harness}</Badge>
        {#if session.permissionMode}
          <Badge tone="accent">
            {getPermissionModeMeta(
              session.permissionMode,
              capabilitiesByHarness[session.harness.toLowerCase()]?.permissionModeKinds,
            ).label}
          </Badge>
        {/if}
      </div>
      <span class="text-text-faint">Изменения ниже действуют на новые сессии</span>
    </div>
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
      {@const count = ruleCountFor(h)}
      <button
        type="button"
        role="tab"
        aria-selected={selected}
        tabindex={selected ? 0 : -1}
        data-testid="settings-access-tab-{h}"
        onclick={() => {
          activeHarness = h;
          pendingElevatedMode = null;
          ruleError = null;
        }}
        onkeydown={(e) => handleTabKeydown(e, idx)}
        class="inline-flex items-center gap-1.5 border-b-2 px-3 py-2 text-[0.8125rem] font-medium transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-focus-ring {isPhone
          ? 'min-h-[44px]'
          : ''} {selected
          ? 'border-text-primary text-text-primary'
          : 'border-transparent text-text-muted hover:text-text-secondary'}"
      >
        <ExecutorIcon harness={h} size={14} />
        <span>{h}</span>
        {#if count > 0}
          <span class="font-mono text-[0.6875rem] text-text-faint tabular-nums">{count}</span>
        {/if}
        {#if unavailable}
          <span
            aria-hidden="true"
            class="h-1.5 w-1.5 rounded-full {cap ? 'bg-status-warning' : 'bg-text-faint'}"
          ></span>
        {/if}
      </button>
    {/each}
  </div>

  {#if !activeCap || activeCap.availability === "missing"}
    <div class="rounded-lg border border-border-subtle bg-bg-surface p-4 text-xs">
      <div class="font-medium text-text-primary">
        На {nodeDisplayName} среда {activeHarness} не обнаружена
      </div>
      <p class="mt-1 text-text-muted">
        {activeNotice ?? `Установите ${activeHarness} на этом узле или укажите путь в «Запуске сред».`}
      </p>
      <div class="mt-3">
        <Button
          variant="secondary"
          size="sm"
          onclick={() => onOpenLaunchHarness(activeHarness)}
        >
          Открыть «Запуск сред»
        </Button>
      </div>
    </div>
  {:else}
    {#if activeNotice}
      <div
        role="status"
        class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
      >
        <span>{activeNotice}</span>
        <Button
          variant="secondary"
          size="xs"
          onclick={() => onOpenLaunchHarness(activeHarness)}
        >
          Запуск сред
        </Button>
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
        {#if defaultModePick && savedMode !== defaultModePick.mode && !readOnly && modeSelectOptions.length > 0}
          <button
            type="button"
            aria-label="Сбросить режим {activeHarness} по умолчанию"
            title="Сбросить режим по умолчанию"
            onclick={() => {
              pendingElevatedMode = null;
              void commitMode(activeHarness, defaultModePick.mode);
            }}
            class="inline-flex h-7 w-7 items-center justify-center rounded text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          >
            <Icon name="rotate-ccw" size={13} />
          </button>
        {/if}
      </div>

      <div class="rounded-lg border border-border-subtle bg-bg-surface p-4">
        {#if modeSelectOptions.length > 0}
          <div class="flex flex-wrap items-center justify-between gap-3">
            <SelectMenu
              options={modeSelectOptions}
              value={displayedMode}
              ariaLabel="Режим {activeHarness} для новых сессий"
              testId="pref-access-mode-{activeHarness}"
              disabled={readOnly || !localReady}
              triggerClass="min-w-[14rem]"
              {isPhone}
              onChange={handleModeSelect}
            />
            {#if displayedMode}
              <span class="text-xs text-text-muted">
                {getPermissionModeMeta(displayedMode, activeCap.permissionModeKinds).description}
              </span>
            {/if}
          </div>

          {#if pendingElevatedMode?.harness === activeHarness}
            {@const targetMeta = getPermissionModeMeta(
              pendingElevatedMode.mode,
              activeCap.permissionModeKinds,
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
                  disabled={readOnly}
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

  <section class="space-y-3" data-testid="settings-permission-rules">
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
          <div class="rounded-lg border border-border-subtle bg-bg-surface p-3.5">
            {#key node.nodeId}
              <AgySharedPermissions
                nodeId={node.nodeId}
                api={agySharedApi}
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
          <div class="rounded-lg border border-border-subtle bg-bg-surface px-3.5 py-3 text-xs text-text-muted">
            Этот узел не поддерживает редактирование общего профиля agy.
          </div>
        {/if}

        {#if legacyAgyRules.length > 0}
          <div class="rounded-lg border border-border-subtle bg-bg-surface">
            <button
              type="button"
              aria-expanded={legacyOpen}
              onclick={() => (legacyOpen = !legacyOpen)}
              class="flex w-full items-center justify-between gap-2 px-3.5 py-2.5 text-left text-xs font-medium text-text-secondary hover:bg-bg-hover cursor-pointer"
            >
              <span class="flex items-center gap-2">
                <Icon name={legacyOpen ? "chevron-down" : "chevron-right"} size={13} />
                <span>Прежние правила Завода для agy</span>
              </span>
              <Badge tone="neutral" mono>{legacyAgyRules.length}</Badge>
            </button>
            {#if legacyOpen}
              <div class="space-y-2 border-t border-border-subtle px-3.5 py-3 text-xs">
                <p class="text-text-muted">
                  Разрешающие шаблоны отключены для agy; запреты продолжают действовать на переданные запросы.
                </p>
                <div class="space-y-1">
                  {#each legacyAgyRules as item (`${item.kind}:${item.pattern}`)}
                    <div class="flex items-center justify-between gap-2 rounded-md border border-border-subtle bg-bg-field px-2.5 py-1.5">
                      <span class="min-w-0 font-mono text-xs break-words whitespace-pre-wrap text-text-secondary">
                        <span class={item.kind === "deny" ? "text-status-danger" : "text-text-muted"}>
                          {item.kind}:
                        </span>
                        &nbsp;{item.pattern}
                      </span>
                      <button
                        type="button"
                        disabled={readOnly}
                        aria-label="Удалить прежнее правило {item.pattern}"
                        onclick={() => void handleRemoveRule("agy", item.kind, item.pattern)}
                        class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded text-text-muted hover:bg-status-danger-soft hover:text-status-danger disabled:opacity-45 cursor-pointer"
                      >
                        <Icon name="x" size={13} />
                      </button>
                    </div>
                  {/each}
                </div>
              </div>
            {/if}
          </div>
        {/if}
      {:else}
        <form
          onsubmit={(e) => void handleAddRule(e)}
          class="flex flex-wrap items-center gap-2 rounded-lg border border-border-subtle bg-bg-surface p-3"
        >
          <div
            role="radiogroup"
            aria-label="Тип правила"
            class="inline-flex rounded-md border border-border-default bg-bg-field p-0.5 text-xs"
          >
            <button
              type="button"
              role="radio"
              aria-checked={ruleKind === "allow"}
              disabled={readOnly}
              onclick={() => (ruleKind = "allow")}
              class="rounded px-2.5 py-1 font-medium transition-colors cursor-pointer {ruleKind === 'allow'
                ? 'bg-status-online-soft text-status-online'
                : 'text-text-muted hover:text-text-primary'}"
            >
              Allow
            </button>
            <button
              type="button"
              role="radio"
              aria-checked={ruleKind === "deny"}
              disabled={readOnly}
              onclick={() => (ruleKind = "deny")}
              class="rounded px-2.5 py-1 font-medium transition-colors cursor-pointer {ruleKind === 'deny'
                ? 'bg-status-danger-soft text-status-danger'
                : 'text-text-muted hover:text-text-primary'}"
            >
              Deny
            </button>
          </div>

          <input
            type="text"
            bind:value={ruleDraft}
            disabled={readOnly}
            aria-label="Шаблон правила доступа"
            data-testid="settings-permission-rule-input"
            placeholder={ruleKind === "deny" ? "rm -rf* или execute" : "git status*"}
            class="min-w-[12rem] flex-1 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
              ? 'min-h-[44px] text-base'
              : ''}"
          />

          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={readOnly || !ruleDraft.trim()}
            data-testid="settings-permission-rule-add-btn"
          >
            <Icon name="plus" size={13} />
            <span>Добавить</span>
          </Button>
        </form>

        {#if ruleError}
          <div role="alert" class="text-xs text-status-danger">{ruleError}</div>
        {/if}

        <div class="grid gap-3">
          {#each [
            { kind: "deny" as const, title: "Deny · Запрещать", desc: "Всегда запрещает действие и перекрывает Allow.", tone: "text-diff-del-text" },
            { kind: "allow" as const, title: "Allow · Разрешать", desc: "Разрешает команды по шаблону, если нет совпадения в Deny.", tone: "text-diff-add-text" },
          ] as group (group.kind)}
            {@const list = activeRules[group.kind]}
            <div class="overflow-hidden rounded-lg border border-border-subtle bg-bg-surface">
              <div class="flex items-center justify-between gap-2 bg-bg-panel/60 px-3.5 py-2.5">
                <div>
                  <div class="flex items-center gap-2 text-xs font-semibold {group.tone}">
                    <span>{group.title}</span>
                    <Badge tone="neutral" mono>{list.length}</Badge>
                  </div>
                  <div class="mt-0.5 text-[0.75rem] text-text-muted">{group.desc}</div>
                </div>
              </div>
              <div class="divide-y divide-border-subtle">
                {#if list.length === 0}
                  <div class="px-3.5 py-2.5 text-xs text-text-faint">Правил пока нет.</div>
                {:else}
                  {#each list as pattern (pattern)}
                    <div class="flex items-center justify-between gap-2 px-3.5 py-2">
                      <code class="min-w-0 font-mono text-xs break-words whitespace-pre-wrap text-text-primary">
                        {pattern}
                      </code>
                      <button
                        type="button"
                        disabled={readOnly}
                        aria-label="Удалить правило {pattern}"
                        onclick={() => void handleRemoveRule(activeHarness, group.kind, pattern)}
                        class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded text-text-muted transition-colors hover:bg-status-danger-soft hover:text-status-danger disabled:opacity-45 cursor-pointer"
                      >
                        <Icon name="x" size={13} />
                      </button>
                    </div>
                  {/each}
                {/if}
              </div>
            </div>
          {/each}
        </div>
    {/if}
  </section>
</div>
