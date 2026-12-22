<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo, Schemas } from "../../gen/client.js";
  import {
    MAX_PROJECT_ROOTS,
    type PreferencesStore,
  } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import Switch from "../ui/Switch.svelte";
  import PropagateSettingsPopover from "./PropagateSettingsPopover.svelte";
  import type {
    NodeSettingsSliceId,
    PropagationNodeOutcome,
  } from "./remoteNodeSettings.svelte.js";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";

  type GitMode = "checkout" | "worktree";

  interface Props {
    node: NodeInfo | null;
    nodes: readonly NodeInfo[];
    isLocal: boolean;
    localNodeId?: string | null;
    nodeDisplayName: string;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlightedField?: string | null;
    remoteSettings: Schemas["NodeSettingsResponse"] | null;
    remoteLoading: boolean;
    remoteError: string | null;
    onRetryRemoteLoad: () => void;
    onSaveWorkspace: (
      next: Schemas["WorkspaceSettings"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onPropagateSlices?: (
      sourceNode: NodeInfo,
      targetNodeIds: readonly string[],
      slices: readonly NodeSettingsSliceId[],
    ) => Promise<readonly PropagationNodeOutcome[]>;
  }

  let {
    node,
    nodes,
    isLocal,
    localNodeId = null,
    nodeDisplayName,
    preferences,
    isPhone = false,
    highlightedField = null,
    remoteSettings,
    remoteLoading,
    remoteError,
    onRetryRemoteLoad,
    onSaveWorkspace,
    onPropagateSlices,
  }: Props = $props();

  let newRootDraft = $state("");
  let cloneDirDraft = $state("");
  let lastCloneDirSynced = "";
  let lastNodeId = "";
  let saving = $state(false);
  let saveError = $state<string | null>(null);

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
  const readOnly = $derived(
    !node ||
      !isOnline ||
      !supportsSettings ||
      saving ||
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

  const effectiveWorkspace = $derived<Schemas["WorkspaceSettings"] | undefined>(
    isLocal ? preferences.workspace : remoteSettings?.settings.workspace,
  );
  const projectRoots = $derived<readonly string[]>(
    effectiveWorkspace?.projectRoots ?? [],
  );
  const cloneTargetDir = $derived<string>(
    effectiveWorkspace?.cloneTargetDir ?? "",
  );
  const defaultGitMode = $derived<GitMode>(
    effectiveWorkspace?.defaultGitMode === "worktree" ? "worktree" : "checkout",
  );
  const syncReposWorktree = $derived<boolean>(
    Boolean(effectiveWorkspace?.syncReposWorktree),
  );
  const syncReposCheckout = $derived<boolean>(
    Boolean(effectiveWorkspace?.syncReposCheckout),
  );

  $effect(() => {
    const id = node?.nodeId ?? "";
    const synced = cloneTargetDir;
    untrack(() => {
      if (id !== lastNodeId || synced !== lastCloneDirSynced) {
        lastNodeId = id;
        lastCloneDirSynced = synced;
        cloneDirDraft = synced;
        newRootDraft = "";
        saveError = null;
      }
    });
  });

  const cloneDirDirty = $derived(cloneDirDraft.trim() !== cloneTargetDir);

  const gitModeOptions: readonly SegmentedOption<GitMode>[] = [
    { value: "checkout", label: "Обычная папка", testId: "settings-git-mode-checkout" },
    { value: "worktree", label: "Отдельный worktree", testId: "settings-git-mode-worktree" },
  ];

  async function persistWorkspace(
    patch: Partial<Schemas["WorkspaceSettings"]>,
  ): Promise<boolean> {
    if (readOnly) return false;
    saving = true;
    saveError = null;
    try {
      const next: Schemas["WorkspaceSettings"] = {
        ...(effectiveWorkspace ?? {}),
        ...patch,
      };
      const res = await onSaveWorkspace(next);
      if (!res.ok) {
        saveError = res.error ?? "Не удалось сохранить настройки проектов и Git.";
        return false;
      }
      return true;
    } finally {
      saving = false;
    }
  }

  async function handleAddRoot(): Promise<void> {
    const trimmed = newRootDraft.trim();
    if (!trimmed || readOnly) return;
    if (projectRoots.length >= MAX_PROJECT_ROOTS) {
      saveError = `Можно указать не более ${MAX_PROJECT_ROOTS} папок.`;
      return;
    }
    if (projectRoots.includes(trimmed)) {
      newRootDraft = "";
      return;
    }
    const ok = await persistWorkspace({
      projectRoots: [...projectRoots, trimmed],
    });
    if (ok) {
      newRootDraft = "";
    }
  }

  async function handleRemoveRoot(root: string): Promise<void> {
    if (readOnly) return;
    await persistWorkspace({
      projectRoots: projectRoots.filter((r) => r !== root),
    });
  }

  async function handleSaveCloneDir(value: string): Promise<void> {
    if (readOnly) return;
    const ok = await persistWorkspace({ cloneTargetDir: value.trim() });
    if (ok) {
      cloneDirDraft = value.trim();
    }
  }
</script>

<div class="space-y-6" data-testid="settings-section-workspace">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div class="min-w-0 flex-1">
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
        Проекты и Git
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
        {#if node}
          Настройки узла {nodeDisplayName}. Действуют во всех браузерах, подключённых к этому узлу.
        {:else}
          Корни поиска проектов, папка клонирования и поведение Git в новых сессиях.
        {/if}
      </p>
    </div>
    {#if node && canPropagate && onPropagateSlices}
      <PropagateSettingsPopover
        sourceNode={node}
        {nodes}
        {localNodeId}
        {preferences}
        defaultSlices={["workspace"]}
        {isPhone}
        onPropagate={onPropagateSlices}
      />
    {/if}
  </div>

  {#if !node}
    <div class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted">
      {nodes.length > 0
        ? "Узел недоступен. Выберите другой узел выше."
        : "Нет доступных узлов для настройки проектов."}
    </div>
  {:else}
    {#if !isOnline}
      <div
        role="status"
        class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
      >
        Узел сейчас не в сети — настройки проектов и Git открыты только для просмотра.
      </div>
    {:else if !isLocal && !supportsSettings}
      <div
        role="status"
        class="rounded-lg border border-border-default bg-bg-surface px-3.5 py-2.5 text-xs text-text-secondary"
      >
        Эта версия узла не поддерживает серверные настройки проектов. Обновите узел, чтобы редактировать их.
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

    {#if saveError}
      <div
        role="alert"
        data-testid="settings-workspace-error"
        class="rounded-lg border border-status-danger/35 bg-status-danger-soft/50 px-3.5 py-2.5 text-xs text-status-danger"
      >
        {saveError}
      </div>
    {/if}

    <SettingsSection title="Поиск и клонирование" testId="settings-workspace-discovery-card">
      <SettingsRow
        title="Папки для поиска проектов"
        description="Эти каталоги показываются первыми при выборе репозитория (поддерживается ~/, до {MAX_PROJECT_ROOTS} путей)."
        fieldId="nodes.projectRoots"
        highlighted={highlightedField === "nodes.projectRoots"}
        stacked={true}
        {isPhone}
      >
        {#snippet control()}
          <div class="w-full space-y-2.5">
            {#if projectRoots.length > 0}
              <div class="flex flex-wrap gap-1.5" data-testid="settings-project-roots-list">
                {#each projectRoots as root (root)}
                  <span
                    data-testid="settings-project-root-chip"
                    class="inline-flex max-w-full items-center gap-1.5 rounded-md border border-border-default bg-bg-elevated py-1 pr-1.5 pl-2.5 font-mono text-xs text-text-primary"
                  >
                    <span class="truncate">{root}</span>
                    <button
                      type="button"
                      disabled={readOnly}
                      aria-label="Удалить путь {root}"
                      data-testid="settings-project-root-remove"
                      onclick={() => void handleRemoveRoot(root)}
                      class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer"
                    >
                      <Icon name="x" size={12} />
                    </button>
                  </span>
                {/each}
              </div>
            {:else}
              <p class="text-xs text-text-muted">
                Дополнительные папки не заданы — используются стандартные каталоги узла.
              </p>
            {/if}

            <div class="flex flex-wrap items-center gap-2">
              <input
                type="text"
                bind:value={newRootDraft}
                disabled={readOnly || projectRoots.length >= MAX_PROJECT_ROOTS}
                data-testid="settings-project-root-input"
                aria-label="Добавить папку для поиска проектов"
                placeholder="~/work/repos или /srv/projects"
                onkeydown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    void handleAddRoot();
                  }
                }}
                class="min-w-[12rem] flex-1 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-50 {isPhone
                  ? 'min-h-[44px] text-base'
                  : 'h-8'}"
              />
              <Button
                variant="secondary"
                size="sm"
                disabled={readOnly || !newRootDraft.trim() || projectRoots.length >= MAX_PROJECT_ROOTS}
                data-testid="settings-project-root-add-btn"
                onclick={() => void handleAddRoot()}
              >
                <Icon name="plus" size={13} />
                <span>Добавить</span>
              </Button>
            </div>
          </div>
        {/snippet}
      </SettingsRow>

      <SettingsRow
        title="Папка клонирования по умолчанию"
        description="Куда клонировать новые Git-репозитории, если целевая папка не указана вручную."
        fieldId="nodes.cloneTargetDir"
        highlighted={highlightedField === "nodes.cloneTargetDir"}
        stacked={true}
        {isPhone}
      >
        {#snippet control()}
          <div class="flex w-full flex-wrap items-center gap-2">
            <input
              type="text"
              bind:value={cloneDirDraft}
              disabled={readOnly}
              data-testid="settings-clone-target-dir-input"
              aria-label="Папка клонирования по умолчанию"
              placeholder="Авто (~ / стандартные папки)"
              onkeydown={(e) => {
                if (e.key === "Enter" && cloneDirDirty) {
                  e.preventDefault();
                  void handleSaveCloneDir(cloneDirDraft);
                }
              }}
              class="min-w-[12rem] flex-1 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-50 {isPhone
                ? 'min-h-[44px] text-base'
                : 'h-8'}"
            />
            {#if cloneDirDirty}
              <Button
                variant="primary"
                size="sm"
                disabled={readOnly}
                data-testid="settings-clone-target-dir-save-btn"
                onclick={() => void handleSaveCloneDir(cloneDirDraft)}
              >
                Сохранить
              </Button>
            {/if}
            {#if cloneTargetDir && !cloneDirDirty}
              <Button
                variant="ghost"
                size="sm"
                disabled={readOnly}
                data-testid="settings-clone-target-dir-reset-btn"
                onclick={() => void handleSaveCloneDir("")}
              >
                Сбросить
              </Button>
            {/if}
          </div>
        {/snippet}
      </SettingsRow>
    </SettingsSection>

    <SettingsSection
      title="Git в новой сессии"
      fieldId="nodes.gitDefaults"
      highlighted={highlightedField === "nodes.gitDefaults"}
      testId="settings-workspace-git-card"
    >
      <SettingsRow
        title="Режим по умолчанию"
        description="Какую вкладку открывать в настройках Git новой сессии."
        stacked={true}
        {isPhone}
      >
        {#snippet control()}
          <SegmentedControl
            options={gitModeOptions}
            value={defaultGitMode}
            ariaLabel="Режим Git по умолчанию"
            testId="settings-workspace-default-git-mode"
            layout="equal"
            maxColumns={2}
            disabled={readOnly}
            {isPhone}
            onChange={(next) => void persistWorkspace({ defaultGitMode: next })}
          />
        {/snippet}
      </SettingsRow>

      <SettingsRow
        title="git fetch перед созданием worktree"
        description="Обновлять удалённые ветки перед созданием отдельного worktree в новой сессии."
        {isPhone}
      >
        {#snippet control()}
          <Switch
            checked={syncReposWorktree}
            ariaLabel="Выполнять git fetch перед созданием worktree"
            testId="settings-workspace-sync-worktree"
            disabled={readOnly}
            {isPhone}
            onChange={(next) => void persistWorkspace({ syncReposWorktree: next })}
          />
        {/snippet}
      </SettingsRow>

      <SettingsRow
        title="git pull --ff-only в рабочей копии"
        description="Обновлять текущую ветку перед запуском новой сессии в обычной папке."
        {isPhone}
      >
        {#snippet control()}
          <Switch
            checked={syncReposCheckout}
            ariaLabel="Выполнять git pull --ff-only в рабочей копии"
            testId="settings-workspace-sync-checkout"
            disabled={readOnly}
            {isPhone}
            onChange={(next) => void persistWorkspace({ syncReposCheckout: next })}
          />
        {/snippet}
      </SettingsRow>
    </SettingsSection>
  {/if}
</div>
