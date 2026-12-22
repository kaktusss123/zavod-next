<script lang="ts">
  import { untrack } from "svelte";
  import type { Capabilities, NodeInfo, Schemas } from "../../gen/client.js";
  import { ApiError } from "../../lib/api.js";
  import {
    pickDefaultModel,
    resolveThinkingLevelForModel,
  } from "../../lib/firstSendState.js";
  import { launchProblem } from "../../lib/harnessAvailability.js";
  import {
    MAX_AUTO_RENAME_STYLE_HINT_CHARS,
    normalizeAutoRenameSettings,
    type PreferencesStore,
  } from "../../stores/preferences.svelte.js";
  import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
  import type { ComposerParamsView } from "../feed/composerViewModel.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import Switch from "../ui/Switch.svelte";

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlighted?: boolean;
    externalRemoteSettings?: Schemas["NodeSettingsResponse"] | null;
    externalRemoteLoading?: boolean;
    externalRemoteError?: string | null;
    onReloadRemoteSettings?: () => Promise<void> | void;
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
    onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
  }

  let {
    node,
    isLocal,
    preferences,
    isPhone = false,
    highlighted = false,
    externalRemoteSettings,
    externalRemoteLoading = false,
    externalRemoteError = null,
    onReloadRemoteSettings,
    onRemoteSettingsUpdated,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onRefreshNodes,
  }: Props = $props();

  let internalRemoteState = $state<Schemas["NodeSettingsResponse"] | null>(null);
  let remoteLoading = $state(false);
  let remoteError = $state<string | null>(null);
  let remoteConflict = $state(false);
  let localError = $state<string | null>(null);
  let saving = $state(false);
  let refreshingModels = $state(false);
  let modelMenuOpen = $state(false);
  let loadSeq = 0;
  let saveSeq = 0;
  let loadedNodeId: string | null = null;
  let localAutoLoadAttemptedFor: string | null = null;

  const nodeId = $derived(node.nodeId);
  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const remoteState = $derived(
    externalRemoteSettings !== undefined
      ? externalRemoteSettings
      : internalRemoteState,
  );
  const localSyncedForNode = $derived(
    preferences.serverSyncLoaded && preferences.serverSyncNodeId === nodeId,
  );
  const localLoading = $derived(
    isLocal &&
      isOnline &&
      supportsSettings &&
      !localSyncedForNode &&
      preferences.serverSyncBusy &&
      preferences.serverSyncNodeId === nodeId,
  );
  const syncApiUnavailable = $derived(
    isOnline &&
      supportsSettings &&
      (isLocal
        ? !localSyncedForNode &&
          !localLoading &&
          (!onLoadNodeSettings || !onSaveNodeSettings) &&
          !preferences.serverSyncError
        : !onLoadNodeSettings || !onSaveNodeSettings),
  );
  const isLoading = $derived(
    isLocal ? localLoading : remoteLoading || externalRemoteLoading,
  );
  const isLoaded = $derived(
    isLocal ? localSyncedForNode : remoteState !== null,
  );
  const hasConflict = $derived(
    isLocal ? preferences.serverSyncConflict : remoteConflict,
  );
  const errorMessage = $derived(
    isLocal
      ? (localError ??
          (preferences.serverSyncNodeId === nodeId
            ? preferences.serverSyncError
            : null))
      : (remoteError ?? externalRemoteError),
  );
  const canEdit = $derived(
    isOnline &&
      supportsSettings &&
      isLoaded &&
      !isLoading &&
      !hasConflict &&
      (isLocal || Boolean(onSaveNodeSettings)),
  );

  const currentConfig = $derived<Schemas["AutoRenameSettings"] | undefined>(
    isLocal
      ? preferences.autoRename
      : normalizeAutoRenameSettings(remoteState?.settings.autoRename),
  );
  const currentEnabled = $derived(Boolean(currentConfig?.enabled));
  const currentHarness = $derived(currentConfig?.harness ?? null);
  const currentModelId = $derived(currentConfig?.modelId ?? null);
  const currentThinkingLevel = $derived(currentConfig?.thinkingLevel ?? null);
  const currentLanguage = $derived<"auto" | "ru" | "en">(
    currentConfig?.language === "ru" || currentConfig?.language === "en"
      ? currentConfig.language
      : "auto",
  );
  const currentStyleHint = $derived(currentConfig?.styleHint ?? "");

  let styleHintDraft = $state("");
  let lastSyncedStyleHint = "";
  let lastStyleHintNodeId = "";

  $effect(() => {
    const id = nodeId;
    const synced = currentStyleHint;
    untrack(() => {
      if (id !== lastStyleHintNodeId || synced !== lastSyncedStyleHint) {
        lastStyleHintNodeId = id;
        lastSyncedStyleHint = synced;
        styleHintDraft = synced;
      }
    });
  });

  const styleHintDirty = $derived(styleHintDraft.trim() !== currentStyleHint);

  const languageOptions: readonly SegmentedOption<"auto" | "ru" | "en">[] = [
    { value: "auto", label: "Как в диалоге", testId: "auto-rename-lang-auto" },
    { value: "ru", label: "Русский", testId: "auto-rename-lang-ru" },
    { value: "en", label: "Английский", testId: "auto-rename-lang-en" },
  ];

  function buildExtraStyleFields(): Partial<Schemas["AutoRenameSettings"]> {
    return {
      ...(currentLanguage !== "auto" ? { language: currentLanguage } : {}),
      ...(currentStyleHint ? { styleHint: currentStyleHint } : {}),
    };
  }

  const activeCapability = $derived(
    currentHarness
      ? node.capabilities.find((cap) => cap.harness === currentHarness)
      : undefined,
  );

  const pickerParams = $derived<ComposerParamsView>({
    capabilitiesList: node.capabilities,
    activeCapability,
    catalogKnown: isOnline,
    harness: currentHarness,
    modelId: currentModelId,
    thinkingLevel: currentThinkingLevel,
    serviceTier: null,
    permissionMode: null,
    permissionModeMetadataChanged: false,
  });

  const pickerDisabledReason = $derived.by<string | undefined>(() => {
    if (!isOnline) return "Узел сейчас недоступен";
    if (!supportsSettings) return "Узел не поддерживает сохранение этих настроек";
    if (isLoading) return "Загрузка настроек узла…";
    if (hasConflict) return "Обновите настройки с узла перед редактированием";
    if (saving) return "Сохранение настроек…";
    if (!canEdit) return "Настройки узла недоступны";
    return undefined;
  });

  const incompleteHint = $derived.by<string | null>(() => {
    if (!isOnline || !supportsSettings || !isLoaded || !currentEnabled) {
      return null;
    }
    if (!currentHarness || !currentModelId) {
      return "Выберите среду и модель — пока конфигурация неполная, автоматическое переименование не работает, а кнопка «Перегенерировать название» скрыта.";
    }
    if (!activeCapability) {
      return `Среда «${currentHarness}» не найдена на этом узле — автоматическое переименование и кнопка «Перегенерировать название» останутся недоступными до выбора доступной среды и модели.`;
    }
    const problem = launchProblem(activeCapability);
    if (problem) {
      return `Среда «${activeCapability.harness}»: ${problem}. Автопереименование включено, но запросы генерации будут завершаться ошибкой, пока среда не станет готова.`;
    }
    if (
      activeCapability.models.length > 0 &&
      !activeCapability.models.some((m) => m.id === currentModelId)
    ) {
      return `Модель «${currentModelId}» отсутствует в текущем каталоге среды «${activeCapability.harness}». Автопереименование включено, но запросы генерации будут завершаться ошибкой, пока не выбрана доступная модель.`;
    }
    return null;
  });

  const showActiveBadge = $derived(
    isOnline &&
      supportsSettings &&
      isLoaded &&
      currentEnabled &&
      incompleteHint === null,
  );

  function pickDefaultAutoRenameHarness(
    capabilities: readonly Capabilities[],
  ): Capabilities | null {
    return (
      capabilities.find(
        (cap) => cap.availability === "ready" && cap.models.length > 0,
      ) ??
      capabilities.find(
        (cap) => !launchProblem(cap) && cap.models.length > 0,
      ) ??
      capabilities.find((cap) => cap.models.length > 0) ??
      capabilities.find((cap) => cap.availability === "ready") ??
      capabilities.find((cap) => !launchProblem(cap)) ??
      capabilities[0] ??
      null
    );
  }

  async function loadRemoteSettings(targetNodeId: string): Promise<void> {
    if (!onLoadNodeSettings) return;
    const seq = ++loadSeq;
    remoteLoading = true;
    remoteError = null;
    remoteConflict = false;
    try {
      const res = await onLoadNodeSettings(targetNodeId);
      if (seq !== loadSeq || nodeId !== targetNodeId) return;
      internalRemoteState = res;
      onRemoteSettingsUpdated?.(targetNodeId, res);
    } catch (err) {
      if (seq !== loadSeq || nodeId !== targetNodeId) return;
      internalRemoteState = null;
      remoteError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки автопереименования.";
    } finally {
      if (seq === loadSeq && nodeId === targetNodeId) {
        remoteLoading = false;
      }
    }
  }

  async function reloadSettings(): Promise<void> {
    localError = null;
    if (isLocal) {
      if (preferences.serverSyncNodeId === nodeId && preferences.serverSyncLoaded) {
        await preferences.reloadNodeSettings();
        return;
      }
      if (onLoadNodeSettings && onSaveNodeSettings) {
        localAutoLoadAttemptedFor = nodeId;
        await preferences.loadNodeSettings(
          nodeId,
          {
            getNodeSettings: onLoadNodeSettings,
            updateNodeSettings: onSaveNodeSettings,
          },
          { forceOverwrite: true },
        );
      }
      return;
    }
    remoteError = null;
    if (onReloadRemoteSettings) {
      await onReloadRemoteSettings();
      if (!externalRemoteError) {
        remoteConflict = false;
      }
      return;
    }
    remoteConflict = false;
    await loadRemoteSettings(nodeId);
  }

  $effect(() => {
    const ext = externalRemoteSettings;
    const loading = externalRemoteLoading;
    const err = externalRemoteError;
    if (ext && !loading && !err) {
      untrack(() => {
        remoteError = null;
        remoteConflict = false;
      });
    }
  });

  $effect(() => {
    const targetNodeId = nodeId;
    const online = isOnline;
    const supported = supportsSettings;
    const local = isLocal;
    const loader = onLoadNodeSettings;
    const saver = onSaveNodeSettings;
    untrack(() => {
      if (loadedNodeId !== null && loadedNodeId !== targetNodeId) {
        loadSeq += 1;
        saveSeq += 1;
        internalRemoteState = null;
        remoteLoading = false;
        remoteError = null;
        remoteConflict = false;
        localError = null;
        saving = false;
      }
      loadedNodeId = targetNodeId;
      if (!online || !supported) {
        loadSeq += 1;
        remoteLoading = false;
        return;
      }
      if (local) {
        const alreadyLoaded =
          preferences.serverSyncLoaded &&
          preferences.serverSyncNodeId === targetNodeId;
        const alreadyLoadingThis =
          preferences.serverSyncBusy &&
          preferences.serverSyncNodeId === targetNodeId;
        if (
          !alreadyLoaded &&
          !alreadyLoadingThis &&
          loader &&
          saver &&
          localAutoLoadAttemptedFor !== targetNodeId
        ) {
          localAutoLoadAttemptedFor = targetNodeId;
          void preferences.loadNodeSettings(targetNodeId, {
            getNodeSettings: loader,
            updateNodeSettings: saver,
          });
        }
        return;
      }
      if (
        loader &&
        !remoteLoading &&
        !externalRemoteLoading &&
        !externalRemoteError &&
        remoteState === null &&
        remoteError === null
      ) {
        void loadRemoteSettings(targetNodeId);
      }
    });
    return () => {
      loadSeq += 1;
      remoteLoading = false;
    };
  });

  async function persistAutoRename(
    next: Schemas["AutoRenameSettings"],
  ): Promise<boolean> {
    if (!canEdit || saving) return false;
    const targetNodeId = nodeId;
    const seq = ++saveSeq;
    const normalized = normalizeAutoRenameSettings(next);
    saving = true;
    localError = null;
    remoteError = null;
    try {
      if (isLocal) {
        const result = await preferences.setAutoRename(normalized);
        if (seq !== saveSeq || nodeId !== targetNodeId) return false;
        if (!result.ok) {
          localError =
            result.error ?? "Не удалось сохранить настройки автопереименования.";
          return false;
        }
      } else {
        if (!onSaveNodeSettings || !remoteState) return false;
        const baseState = remoteState;
        const nextSettings: Schemas["NodeSettings"] = {
          ...baseState.settings,
        };
        if (normalized) {
          nextSettings.autoRename = normalized;
        } else {
          delete nextSettings.autoRename;
        }
        const updated = await onSaveNodeSettings(targetNodeId, {
          expectedVersion: baseState.version,
          settings: nextSettings,
        });
        onRemoteSettingsUpdated?.(targetNodeId, updated);
        if (seq !== saveSeq || nodeId !== targetNodeId) return false;
        internalRemoteState = updated;
        remoteConflict = false;
        remoteError = null;
      }
      try {
        await onRefreshNodes?.();
      } catch {
        // Save succeeded; node catalog will catch up on the next refresh.
      }
      return true;
    } catch (err) {
      if (seq !== saveSeq || nodeId !== targetNodeId) return false;
      if (err instanceof ApiError && err.status === 409) {
        remoteConflict = true;
        remoteError =
          "Настройки на узле изменены в другом браузере. Обновите их с узла, чтобы продолжить.";
      } else {
        remoteError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось сохранить настройки автопереименования.";
      }
      return false;
    } finally {
      if (seq === saveSeq && nodeId === targetNodeId) {
        saving = false;
      }
    }
  }

  async function handleToggle(): Promise<void> {
    if (!canEdit || saving) return;
    if (currentEnabled) {
      await persistAutoRename({
        enabled: false,
        ...(currentHarness ? { harness: currentHarness } : {}),
        ...(currentModelId ? { modelId: currentModelId } : {}),
        ...(currentThinkingLevel
          ? { thinkingLevel: currentThinkingLevel }
          : {}),
        ...buildExtraStyleFields(),
      });
      return;
    }

    let nextHarness = currentHarness;
    let nextModelId = currentModelId;
    let nextThinkingLevel = currentThinkingLevel;

    if (!nextHarness) {
      const pickedCap = pickDefaultAutoRenameHarness(node.capabilities);
      if (pickedCap) {
        const pickedModel = pickDefaultModel(pickedCap);
        nextHarness = pickedCap.harness;
        nextModelId = pickedModel?.id ?? null;
        nextThinkingLevel = resolveThinkingLevelForModel(
          pickedCap,
          pickedModel,
          null,
        );
      }
    } else if (!nextModelId && activeCapability) {
      const pickedModel = pickDefaultModel(activeCapability);
      nextModelId = pickedModel?.id ?? null;
      nextThinkingLevel = resolveThinkingLevelForModel(
        activeCapability,
        pickedModel,
        nextThinkingLevel,
      );
    }

    await persistAutoRename({
      enabled: true,
      ...(nextHarness ? { harness: nextHarness } : {}),
      ...(nextModelId ? { modelId: nextModelId } : {}),
      ...(nextThinkingLevel ? { thinkingLevel: nextThinkingLevel } : {}),
      ...buildExtraStyleFields(),
    });
  }

  function handleSelectHarness(nextHarness: string): void {
    if (!canEdit || saving) return;
    const cap = node.capabilities.find((entry) => entry.harness === nextHarness);
    const model = cap ? pickDefaultModel(cap) : null;
    const thinking = resolveThinkingLevelForModel(cap, model, null);
    void persistAutoRename({
      enabled: currentEnabled,
      harness: nextHarness,
      ...(model ? { modelId: model.id } : {}),
      ...(thinking ? { thinkingLevel: thinking } : {}),
      ...buildExtraStyleFields(),
    });
  }

  async function handleModelOrThinkingChange(
    field: "modelId" | "thinkingLevel" | "serviceTier",
    value: string | null,
  ): Promise<boolean> {
    if (!canEdit || saving || field === "serviceTier") return false;
    if (field === "modelId") {
      const model =
        value && activeCapability
          ? (activeCapability.models.find((entry) => entry.id === value) ?? null)
          : null;
      const nextThinking = value
        ? resolveThinkingLevelForModel(
            activeCapability,
            model,
            currentThinkingLevel,
          )
        : null;
      return persistAutoRename({
        enabled: currentEnabled,
        ...(currentHarness ? { harness: currentHarness } : {}),
        ...(value ? { modelId: value } : {}),
        ...(nextThinking ? { thinkingLevel: nextThinking } : {}),
        ...buildExtraStyleFields(),
      });
    }
    return persistAutoRename({
      enabled: currentEnabled,
      ...(currentHarness ? { harness: currentHarness } : {}),
      ...(currentModelId ? { modelId: currentModelId } : {}),
      ...(value ? { thinkingLevel: value } : {}),
      ...buildExtraStyleFields(),
    });
  }

  async function handleLanguageChange(nextLang: "auto" | "ru" | "en"): Promise<void> {
    if (!canEdit || saving || nextLang === currentLanguage) return;
    await persistAutoRename({
      enabled: currentEnabled,
      ...(currentHarness ? { harness: currentHarness } : {}),
      ...(currentModelId ? { modelId: currentModelId } : {}),
      ...(currentThinkingLevel ? { thinkingLevel: currentThinkingLevel } : {}),
      ...(nextLang !== "auto" ? { language: nextLang } : {}),
      ...(currentStyleHint ? { styleHint: currentStyleHint } : {}),
    });
  }

  async function handleSaveStyleHint(nextRaw: string): Promise<void> {
    if (!canEdit || saving) return;
    const trimmed = nextRaw.trim();
    const ok = await persistAutoRename({
      enabled: currentEnabled,
      ...(currentHarness ? { harness: currentHarness } : {}),
      ...(currentModelId ? { modelId: currentModelId } : {}),
      ...(currentThinkingLevel ? { thinkingLevel: currentThinkingLevel } : {}),
      ...(currentLanguage !== "auto" ? { language: currentLanguage } : {}),
      ...(trimmed ? { styleHint: trimmed } : {}),
    });
    if (ok) {
      styleHintDraft = currentStyleHint;
    }
  }

  async function handleRefreshModels(
    options?: { readonly refresh?: boolean },
  ): Promise<void> {
    if (!onRefreshNodes || refreshingModels) return;
    refreshingModels = true;
    try {
      await onRefreshNodes(options);
    } finally {
      refreshingModels = false;
    }
  }
</script>

<section class="space-y-2.5">
  <h3 id="auto-rename-title" class="text-[0.8125rem] font-medium text-text-secondary">
    Названия сессий
  </h3>
  <div
    class="divide-y divide-border-subtle overflow-hidden rounded-lg border border-border-subtle bg-bg-surface {highlighted
      ? 'arHit ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
      : ''}"
    data-setting-field="nodes.autoRename"
    data-testid="auto-rename-section"
    role="group"
    aria-labelledby="auto-rename-title"
    tabindex="-1"
  >
    {#if !isOnline}
      <div
        data-testid="auto-rename-offline-notice"
        class="px-4 py-3 text-xs text-text-muted"
      >
        Узел сейчас недоступен. Настройка автопереименования станет доступна после восстановления связи.
      </div>
    {:else if !supportsSettings}
      <div
        data-testid="auto-rename-unsupported-notice"
        class="px-4 py-3 text-xs text-text-muted"
      >
        Этот узел не поддерживает сохранение настроек автопереименования. Обновите Завод на узле.
      </div>
    {:else if syncApiUnavailable}
      <div
        data-testid="auto-rename-unavailable-notice"
        class="px-4 py-3 text-xs text-text-muted"
      >
        Управление настройками автопереименования недоступно в текущем режиме.
      </div>
    {:else if isLoading && !isLoaded}
      <div
        data-testid="auto-rename-loading"
        class="flex items-center gap-2 px-4 py-3 text-xs text-text-muted"
        role="status"
      >
        <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
        <span>Загрузка настроек автопереименования…</span>
      </div>
    {/if}

    {#if errorMessage}
      <div
        role="alert"
        data-testid="auto-rename-error"
        class="flex flex-wrap items-center justify-between gap-2 bg-status-danger-soft/45 px-4 py-2.5 text-xs text-status-danger"
      >
        <span>{errorMessage}</span>
        {#if isOnline && supportsSettings}
          <Button
            variant="secondary"
            size="xs"
            data-testid="auto-rename-reload-btn"
            disabled={isLoading || saving}
            onclick={() => void reloadSettings()}
          >
            {hasConflict ? "Обновить с узла" : "Повторить"}
          </Button>
        {/if}
      </div>
    {/if}

    {#if isOnline && supportsSettings && isLoaded}
      <div class="flex items-center justify-between gap-4 px-4 py-3.5">
        <div class="min-w-0 flex-1">
          <div class="flex flex-wrap items-center gap-2">
            <span class="text-[0.8125rem] font-medium text-text-primary">
              Автогенерация названий
            </span>
            {#if showActiveBadge}
              <span data-testid="auto-rename-active-badge">
                <Badge tone="online">Активно</Badge>
              </span>
            {/if}
          </div>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            Агент придумывает короткое название новой сессии
          </p>
        </div>
        <Switch
          checked={currentEnabled}
          ariaLabel="Автогенерация названий"
          testId="auto-rename-toggle"
          disabled={!canEdit || saving}
          {isPhone}
          onChange={() => void handleToggle()}
        />
      </div>

      <div class="flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
        <div class="min-w-0 flex-1">
          <div class="text-[0.8125rem] font-medium text-text-primary">Среда и модель</div>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            Исполнитель, модель и глубина рассуждения для генерации заголовков на этом узле.
          </p>
        </div>
        <div class="shrink-0">
          {#if node.capabilities.length > 0 || Boolean(currentHarness)}
            <div class="inline-flex max-w-full items-center rounded-md border border-border-default bg-bg-field p-[1px] transition-colors hover:border-border-strong">
              <ComposerModelMenu
                bind:open={modelMenuOpen}
                mode="draft"
                params={pickerParams}
                disabled={!canEdit || saving}
                disabledReason={pickerDisabledReason}
                refreshingCapabilities={refreshingModels}
                onRefreshCapabilities={onRefreshNodes ? handleRefreshModels : undefined}
                showServiceTier={false}
                {isPhone}
                popoverSide="bottom"
                popoverZIndexVar="--zavod-z-popover-top"
                triggerTestId="auto-rename-model-trigger"
                menuTestId="auto-rename-model-menu"
                onSelectHarness={handleSelectHarness}
                onChange={handleModelOrThinkingChange}
              />
            </div>
          {:else}
            <div class="inline-flex items-center gap-2">
              <span class="text-xs text-text-muted">Нет доступных сред</span>
              {#if onRefreshNodes}
                <Button
                  variant="secondary"
                  size="xs"
                  data-testid="auto-rename-refresh-models-btn"
                  disabled={refreshingModels}
                  onclick={() => void handleRefreshModels({ refresh: true })}
                >
                  {refreshingModels ? "Обновление…" : "Обновить"}
                </Button>
              {/if}
            </div>
          {/if}
        </div>
      </div>

      <div class="flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
        <div class="min-w-0 flex-1">
          <div class="text-[0.8125rem] font-medium text-text-primary">Язык заголовков</div>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            Язык, на котором модель формулирует названия сессий.
          </p>
        </div>
        <div class="shrink-0">
          <SegmentedControl
            options={languageOptions}
            value={currentLanguage}
            ariaLabel="Язык заголовков"
            testId="auto-rename-language"
            disabled={!canEdit || saving}
            {isPhone}
            onChange={(next) => void handleLanguageChange(next)}
          />
        </div>
      </div>

      <div class="space-y-2 px-4 py-3.5">
        <div>
          <label
            for="auto-rename-style-hint"
            class="text-[0.8125rem] font-medium text-text-primary"
          >
            Подсказка стиля
          </label>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            Необязательная короткая инструкция (до {MAX_AUTO_RENAME_STYLE_HINT_CHARS} символов), например: «Начинай с имени сервиса».
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <input
            id="auto-rename-style-hint"
            type="text"
            maxlength={MAX_AUTO_RENAME_STYLE_HINT_CHARS}
            data-testid="auto-rename-style-hint-input"
            bind:value={styleHintDraft}
            disabled={!canEdit || saving}
            placeholder="Например: Без кавычек, коротко в повелительном наклонении"
            onkeydown={(e) => {
              if (e.key === "Enter" && styleHintDirty) {
                e.preventDefault();
                void handleSaveStyleHint(styleHintDraft);
              }
            }}
            class="min-w-[12rem] flex-1 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-50 {isPhone
              ? 'min-h-[44px] text-base'
              : 'h-8'}"
          />
          {#if styleHintDirty}
            <Button
              variant="primary"
              size="sm"
              disabled={!canEdit || saving}
              data-testid="auto-rename-style-hint-save-btn"
              onclick={() => void handleSaveStyleHint(styleHintDraft)}
            >
              Сохранить
            </Button>
          {/if}
          {#if currentStyleHint && !styleHintDirty}
            <Button
              variant="ghost"
              size="sm"
              disabled={!canEdit || saving}
              data-testid="auto-rename-style-hint-clear-btn"
              onclick={() => void handleSaveStyleHint("")}
            >
              Очистить
            </Button>
          {/if}
        </div>
      </div>

      {#if incompleteHint}
        <div
          role="status"
          data-testid="auto-rename-incomplete-hint"
          class="flex items-start gap-2 bg-status-warning-soft/35 px-4 py-2.5 text-xs leading-relaxed text-status-warning-text"
        >
          <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
          <span>{incompleteHint}</span>
        </div>
      {/if}
    {/if}
  </div>
</section>
