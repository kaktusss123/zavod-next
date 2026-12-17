<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo, Schemas } from "../../gen/client.js";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import {
    formatLaunchCommand,
    formatLaunchEnv,
    parseLaunchCommand,
    parseLaunchEnv,
  } from "../../lib/harnessLaunch.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import AutoRenameSection from "../sidebar/AutoRenameSection.svelte";
  import Button from "../ui/Button.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";

  type NodeHarnessLaunchResponse = Schemas["NodeHarnessLaunchConfigResponse"];
  type HarnessLaunchEntry = Schemas["HarnessLaunchEntry"];
  type HarnessLaunchSpec = Schemas["HarnessLaunchSpec"];
  type UpdateHarnessLaunchRequest = Schemas["UpdateHarnessLaunchConfigRequest"];

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    isPhone?: boolean;
    initialHarness?: string | null;
    highlightedField?: string | null;
    externalRemoteSettings?: Schemas["NodeSettingsResponse"] | null;
    onRemoteSettingsUpdated?: (
      nodeId: string,
      updated: Schemas["NodeSettingsResponse"] | null,
    ) => void;
    onLoadNodeSettings?: (
      nodeId: string,
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveNodeSettings?: (
      nodeId: string,
      body: Schemas["UpdateNodeSettingsRequest"],
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onLoadHarnessLaunchConfig?: (
      nodeId: string,
    ) => Promise<NodeHarnessLaunchResponse>;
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
    isPhone = false,
    initialHarness = null,
    highlightedField = null,
    externalRemoteSettings,
    onRemoteSettingsUpdated,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onLoadHarnessLaunchConfig,
    onSaveHarnessLaunchConfig,
    onRefreshNodes,
    externalLaunchSync = null,
    onLaunchSaved,
  }: Props = $props();

  const HARNESSES = ["codex", "agy", "pi"] as const;

  let entries = $state<HarnessLaunchEntry[]>([]);
  let loaded = $state(false);
  let loading = $state(false);
  let loadError = $state<string | null>(null);
  let openHarness = $state<string | null>(null);
  let cmdDraft = $state("");
  let envDraft = $state("");
  let savingHarness = $state<string | null>(null);
  let saveError = $state<string | null>(null);
  let loadSeq = 0;

  const nodeId = $derived(node.nodeId);
  const isOnline = $derived(node.state === "online");
  const anySaving = $derived(savingHarness !== null);
  const readOnly = $derived(
    !isOnline || !onSaveHarnessLaunchConfig || !loaded || loading || Boolean(loadError),
  );

  const harnessList = $derived.by(() => {
    const out: string[] = [...HARNESSES];
    for (const e of entries) {
      if (!out.includes(e.harness)) out.push(e.harness);
    }
    return out;
  });

  function entryFor(harness: string): HarnessLaunchEntry {
    return (
      entries.find((e) => e.harness === harness) ?? {
        harness,
        defaultBinary: harness,
        command: [],
        env: {},
      }
    );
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

  function openDrawer(harness: string): void {
    if (openHarness === harness) {
      openHarness = null;
      saveError = null;
      return;
    }
    openHarness = harness;
    const cfg = entryFor(harness);
    cmdDraft = formatLaunchCommand(cfg.command);
    envDraft = formatLaunchEnv(cfg.env);
    saveError = null;
  }

  async function loadLaunchConfig(targetNodeId: string): Promise<void> {
    if (!onLoadHarnessLaunchConfig || !isOnline) {
      loadSeq += 1;
      entries = [];
      loaded = false;
      loading = false;
      loadError = null;
      cmdDraft = "";
      envDraft = "";
      saveError = null;
      return;
    }
    const seq = ++loadSeq;
    entries = [];
    loaded = false;
    loading = true;
    loadError = null;
    cmdDraft = "";
    envDraft = "";
    saveError = null;
    try {
      const res = await onLoadHarnessLaunchConfig(targetNodeId);
      if (seq !== loadSeq || targetNodeId !== nodeId) return;
      entries = [...(res.harnesses ?? [])];
      loaded = true;
      if (openHarness) {
        const cfg = entryFor(openHarness);
        cmdDraft = formatLaunchCommand(cfg.command);
        envDraft = formatLaunchEnv(cfg.env);
      }
    } catch (err) {
      if (seq !== loadSeq || targetNodeId !== nodeId) return;
      entries = [];
      loaded = false;
      loadError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки запуска сред.";
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  $effect(() => {
    const id = nodeId;
    const online = isOnline;
    untrack(() => {
      const preOpen = initialHarness;
      entries = [];
      loaded = false;
      cmdDraft = "";
      envDraft = "";
      savingHarness = null;
      openHarness =
        preOpen && HARNESSES.includes(preOpen as (typeof HARNESSES)[number])
          ? preOpen
          : null;
      saveError = null;
      if (online) {
        void loadLaunchConfig(id);
      } else {
        loadSeq += 1;
        loading = false;
        loadError = null;
      }
    });
  });

  $effect(() => {
    const preOpen = initialHarness;
    if (!preOpen || !HARNESSES.includes(preOpen as (typeof HARNESSES)[number])) {
      return;
    }
    untrack(() => {
      if (openHarness !== preOpen) {
        openHarness = preOpen;
        const cfg = entryFor(preOpen);
        cmdDraft = formatLaunchCommand(cfg.command);
        envDraft = formatLaunchEnv(cfg.env);
        saveError = null;
      }
    });
  });

  const cmdParsed = $derived(parseLaunchCommand(cmdDraft));
  const envParsed = $derived(parseLaunchEnv(envDraft));
  const activeEntry = $derived(openHarness ? entryFor(openHarness) : null);
  const savedCmdText = $derived(
    activeEntry ? formatLaunchCommand(activeEntry.command) : "",
  );
  const savedEnvText = $derived(
    activeEntry ? formatLaunchEnv(activeEntry.env) : "",
  );
  const draftDirty = $derived(
    openHarness !== null &&
      (cmdDraft !== savedCmdText || envDraft !== savedEnvText),
  );
  const activeEntryConfigured = $derived(
    activeEntry !== null &&
      ((activeEntry.command?.length ?? 0) > 0 ||
        Object.keys(activeEntry.env ?? {}).length > 0),
  );
  const validationError = $derived(
    (!cmdParsed.ok ? cmdParsed.error : null) ??
      (!envParsed.ok ? envParsed.error : null),
  );

  let lastExternalSyncSeq = untrack(() => externalLaunchSync?.seq ?? 0);
  $effect(() => {
    const sync = externalLaunchSync;
    if (!sync || sync.nodeId !== nodeId || sync.seq === lastExternalSyncSeq) {
      return;
    }
    untrack(() => {
      lastExternalSyncSeq = sync.seq;
      loadSeq += 1;
      loading = false;
      entries = [...(sync.response.harnesses ?? [])];
      loaded = true;
      loadError = null;
      if (openHarness) {
        const cfg = entryFor(openHarness);
        cmdDraft = formatLaunchCommand(cfg.command);
        envDraft = formatLaunchEnv(cfg.env);
        saveError = null;
      }
    });
  });

  function handleDiscardDraft(): void {
    if (!openHarness) return;
    const cfg = entryFor(openHarness);
    cmdDraft = formatLaunchCommand(cfg.command);
    envDraft = formatLaunchEnv(cfg.env);
    saveError = null;
  }

  async function handleSave(harness: string): Promise<void> {
    if (!onSaveHarnessLaunchConfig || readOnly || anySaving || validationError) return;
    if (!cmdParsed.ok || !envParsed.ok) return;
    const targetNodeId = nodeId;
    const previousHarnesses = snapshotHarnesses(entries);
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
      entries = [...(res.harnesses ?? [])];
      loaded = true;
      if (openHarness === harness) {
        const updated = entryFor(harness);
        cmdDraft = formatLaunchCommand(updated.command);
        envDraft = formatLaunchEnv(updated.env);
      }
      onLaunchSaved?.({ nodeId: targetNodeId, harness, previousHarnesses });
      await onRefreshNodes?.({ refresh: true });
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

  function handleClearDraft(): void {
    cmdDraft = "";
    envDraft = "";
    saveError = null;
  }
</script>

<div class="space-y-6" data-testid="settings-section-launch">
  <div>
    <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
      Запуск сред <span class="font-normal text-text-faint">/</span> {nodeDisplayName}
    </h2>
    <p class="mt-1 text-[0.8125rem] text-text-muted">
      Обёртки запуска, переменные окружения и автопереименование сессий на узле {nodeDisplayName}.
    </p>
  </div>

  {#if !isOnline}
    <div
      role="status"
      data-testid="harness-launch-offline-notice"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
    >
      Узел сейчас не в сети — настройки запуска доступны только для просмотра.
    </div>
  {/if}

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
          Команды запуска и переменные окружения
        </h3>
        {#if loadError}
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

      {#if loadError}
        <div
          role="alert"
          data-testid="harness-launch-load-error"
          class="rounded-lg border border-status-danger/35 bg-status-danger-soft/50 px-3.5 py-2.5 text-xs text-status-danger"
        >
          {loadError}
        </div>
      {:else if isOnline && (!loaded || loading)}
        <div
          role="status"
          data-testid="harness-launch-loading"
          class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted"
        >
          Загрузка настроек запуска…
        </div>
      {:else}
        <div class="divide-y divide-border-subtle overflow-hidden rounded-lg border border-border-subtle bg-bg-surface">
        {#each harnessList as harness (harness)}
          {@const cfg = entryFor(harness)}
          {@const cap = (node.capabilities ?? []).find((c) => c.harness.toLowerCase() === harness)}
          {@const notice = harnessNotice(cap)}
          {@const open = openHarness === harness}
          {@const saving = savingHarness === harness}
          <div>
            <button
              type="button"
              aria-expanded={open}
              data-testid="harness-launch-toggle-{harness}"
              onclick={() => openDrawer(harness)}
              class="flex w-full flex-col gap-1 px-4 py-3 text-left transition-colors hover:bg-bg-hover sm:flex-row sm:items-center sm:justify-between cursor-pointer {isPhone
                ? 'min-h-[52px]'
                : ''}"
            >
              <span class="flex items-center gap-2 text-[0.8125rem] font-medium text-text-primary">
                <Icon
                  name={open ? "chevron-down" : "chevron-right"}
                  size={13}
                  class="text-text-muted"
                />
                <ExecutorIcon {harness} size={15} />
                <span>{harness}</span>
              </span>
              <span class="truncate font-mono text-xs text-text-muted">
                {launchSummary(cfg)}
              </span>
            </button>

            {#if open}
              <div class="space-y-3 border-t border-border-subtle bg-bg-panel/60 px-4 py-3.5">
                {#if notice}
                  <div
                    role="status"
                    class="rounded-md border border-status-warning/35 bg-status-warning-soft/45 px-3 py-2 text-xs text-text-primary"
                  >
                    {notice}
                  </div>
                {/if}

                <div class="space-y-1">
                  <label
                    for="zavod-launch-cmd-{harness}"
                    class="block text-xs font-medium text-text-secondary"
                  >
                    Команда запуска (обёртка или аргументы)
                  </label>
                  <input
                    id="zavod-launch-cmd-{harness}"
                    type="text"
                    bind:value={cmdDraft}
                    disabled={readOnly || anySaving}
                    data-testid="harness-launch-command-{harness}"
                    placeholder="Стандартная команда"
                    class="w-full rounded-md border bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {!cmdParsed.ok
                      ? 'border-status-danger'
                      : 'border-border-default'} {isPhone ? 'min-h-[44px] text-base' : ''}"
                  />
                  {#if !cmdParsed.ok}
                    <div
                      role="alert"
                      data-testid="harness-launch-command-error-{harness}"
                      class="text-xs text-status-danger"
                    >
                      {cmdParsed.error}
                    </div>
                  {/if}
                </div>

                <div class="space-y-1">
                  <label
                    for="zavod-launch-env-{harness}"
                    class="block text-xs font-medium text-text-secondary"
                  >
                    Переменные окружения (KEY=VALUE по строкам)
                  </label>
                  <textarea
                    id="zavod-launch-env-{harness}"
                    rows="4"
                    bind:value={envDraft}
                    disabled={readOnly || anySaving}
                    data-testid="harness-launch-env-{harness}"
                    placeholder="Без дополнительных переменных"
                    class="w-full rounded-md border bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {!envParsed.ok
                      ? 'border-status-danger'
                      : 'border-border-default'} {isPhone ? 'text-base' : ''}"
                  ></textarea>
                  {#if !envParsed.ok}
                    <div
                      role="alert"
                      data-testid="harness-launch-env-error-{harness}"
                      class="text-xs text-status-danger"
                    >
                      {envParsed.error}
                    </div>
                  {/if}
                  <p class="text-[0.75rem] text-text-muted">
                    Применяется к новым сессиям на узле {nodeDisplayName}. Значения переменных не показываются в сводке.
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
                    disabled={readOnly || anySaving || !draftDirty || Boolean(validationError)}
                    data-testid="harness-launch-save-{harness}"
                    onclick={() => void handleSave(harness)}
                  >
                    {saving ? "Сохранение…" : "Сохранить и обновить модели"}
                  </Button>
                  {#if !readOnly && draftDirty}
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={anySaving}
                      data-testid="harness-launch-reset-draft-{harness}"
                      onclick={handleDiscardDraft}
                    >
                      Отменить правки
                    </Button>
                  {:else if !readOnly && (activeEntryConfigured || cmdDraft.trim() || envDraft.trim())}
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={anySaving}
                      data-testid="harness-launch-reset-draft-{harness}"
                      onclick={handleClearDraft}
                    >
                      Очистить настройки
                    </Button>
                  {/if}
                </div>
              </div>
            {/if}
          </div>
        {/each}
        </div>
      {/if}
    </section>
  {/if}

  {#key node.nodeId}
    <AutoRenameSection
      {node}
      {isLocal}
      {preferences}
      {isPhone}
      highlighted={highlightedField === "nodes.autoRename"}
      {externalRemoteSettings}
      {onRemoteSettingsUpdated}
      {onLoadNodeSettings}
      {onSaveNodeSettings}
      {onRefreshNodes}
    />
  {/key}
</div>
