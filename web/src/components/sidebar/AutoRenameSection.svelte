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
    normalizeAutoRenameSettings,
    type PreferencesStore,
  } from "../../stores/preferences.svelte.js";
  import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
  import type { ComposerParamsView } from "../feed/composerViewModel.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlighted?: boolean;
    onLoadNodeSettings?: (
      nodeId: string,
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onSaveNodeSettings?: (
      nodeId: string,
      body: Schemas["UpdateNodeSettingsRequest"],
    ) => Promise<Schemas["NodeSettingsResponse"]>;
    onRefreshNodes?: () => Promise<void> | void;
  }

  let {
    node,
    isLocal,
    preferences,
    isPhone = false,
    highlighted = false,
    onLoadNodeSettings,
    onSaveNodeSettings,
    onRefreshNodes,
  }: Props = $props();

  let remoteState = $state<Schemas["NodeSettingsResponse"] | null>(null);
  let remoteLoading = $state(false);
  let remoteError = $state<string | null>(null);
  let remoteConflict = $state(false);
  let localError = $state<string | null>(null);
  let saving = $state(false);
  let refreshingModels = $state(false);
  let modelMenuOpen = $state(false);
  let reqSeq = 0;
  let localAutoLoadAttemptedFor: string | null = null;

  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const localSyncedForNode = $derived(
    preferences.serverSyncLoaded && preferences.serverSyncNodeId === node.nodeId,
  );
  const localLoading = $derived(
    isLocal &&
      isOnline &&
      supportsSettings &&
      !localSyncedForNode &&
      preferences.serverSyncBusy &&
      preferences.serverSyncNodeId === node.nodeId,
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
  const isLoading = $derived(isLocal ? localLoading : remoteLoading);
  const isLoaded = $derived(
    isLocal ? localSyncedForNode : remoteState !== null,
  );
  const hasConflict = $derived(
    isLocal ? preferences.serverSyncConflict : remoteConflict,
  );
  const errorMessage = $derived(
    isLocal
      ? (localError ??
          (preferences.serverSyncNodeId === node.nodeId
            ? preferences.serverSyncError
            : null))
      : remoteError,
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
      return "Выберите среду и модель — пока конфигурация неполная, автоматическое переименование и кнопка «Перегенерировать название» останутся неактивными.";
    }
    if (!activeCapability) {
      return `Среда «${currentHarness}» недоступна на этом узле — автоматическое переименование и кнопка «Перегенерировать название» останутся неактивными до выбора доступной среды и модели.`;
    }
    const problem = launchProblem(activeCapability);
    if (problem) {
      return `Среда «${activeCapability.harness}»: ${problem}. Автоматическое переименование и кнопка «Перегенерировать название» останутся неактивными до устранения проблемы.`;
    }
    if (
      activeCapability.models.length > 0 &&
      !activeCapability.models.some((m) => m.id === currentModelId)
    ) {
      return `Модель «${currentModelId}» больше недоступна в среде «${activeCapability.harness}» — выберите доступную модель для автоматического переименования и «Перегенерировать название».`;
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
    const seq = ++reqSeq;
    remoteLoading = true;
    remoteError = null;
    remoteConflict = false;
    try {
      const res = await onLoadNodeSettings(targetNodeId);
      if (seq !== reqSeq || node.nodeId !== targetNodeId) return;
      remoteState = res;
    } catch (err) {
      if (seq !== reqSeq || node.nodeId !== targetNodeId) return;
      remoteState = null;
      remoteError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки автопереименования.";
    } finally {
      if (seq === reqSeq && node.nodeId === targetNodeId) {
        remoteLoading = false;
      }
    }
  }

  async function reloadSettings(): Promise<void> {
    localError = null;
    if (isLocal) {
      if (preferences.serverSyncNodeId === node.nodeId && preferences.serverSyncLoaded) {
        await preferences.reloadNodeSettings();
        return;
      }
      if (onLoadNodeSettings && onSaveNodeSettings) {
        localAutoLoadAttemptedFor = node.nodeId;
        await preferences.loadNodeSettings(
          node.nodeId,
          {
            getNodeSettings: onLoadNodeSettings,
            updateNodeSettings: onSaveNodeSettings,
          },
          { forceOverwrite: true },
        );
      }
      return;
    }
    await loadRemoteSettings(node.nodeId);
  }

  $effect(() => {
    const targetNodeId = node.nodeId;
    const online = isOnline;
    const supported = supportsSettings;
    const local = isLocal;
    const loader = onLoadNodeSettings;
    const saver = onSaveNodeSettings;
    untrack(() => {
      if (!online || !supported) {
        reqSeq += 1;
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
        remoteState === null &&
        remoteError === null
      ) {
        void loadRemoteSettings(targetNodeId);
      }
    });
    return () => {
      reqSeq += 1;
    };
  });

  async function persistAutoRename(
    next: Schemas["AutoRenameSettings"],
  ): Promise<boolean> {
    if (!canEdit || saving) return false;
    const targetNodeId = node.nodeId;
    const normalized = normalizeAutoRenameSettings(next);
    saving = true;
    localError = null;
    remoteError = null;
    try {
      if (isLocal) {
        const result = await preferences.setAutoRename(normalized);
        if (node.nodeId !== targetNodeId) return false;
        if (!result.ok) {
          localError =
            result.error ?? "Не удалось сохранить настройки автопереименования.";
          return false;
        }
      } else {
        if (!onSaveNodeSettings || !remoteState) return false;
        const seq = ++reqSeq;
        const nextSettings: Schemas["NodeSettings"] = {
          ...remoteState.settings,
        };
        if (normalized) {
          nextSettings.autoRename = normalized;
        } else {
          delete nextSettings.autoRename;
        }
        const updated = await onSaveNodeSettings(targetNodeId, {
          expectedVersion: remoteState.version,
          settings: nextSettings,
        });
        if (seq !== reqSeq || node.nodeId !== targetNodeId) return false;
        remoteState = updated;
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
      if (node.nodeId !== targetNodeId) return false;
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
      if (node.nodeId === targetNodeId) {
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
    });
  }

  async function handleModelOrThinkingChange(
    field: "modelId" | "thinkingLevel",
    value: string | null,
  ): Promise<boolean> {
    if (!canEdit || saving) return false;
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
      });
    }
    return persistAutoRename({
      enabled: currentEnabled,
      ...(currentHarness ? { harness: currentHarness } : {}),
      ...(currentModelId ? { modelId: currentModelId } : {}),
      ...(value ? { thinkingLevel: value } : {}),
    });
  }

  async function handleRefreshModels(): Promise<void> {
    if (!onRefreshNodes || refreshingModels) return;
    refreshingModels = true;
    try {
      await onRefreshNodes();
    } finally {
      refreshingModels = false;
    }
  }
</script>

<h3 id="auto-rename-title" class="arHeading">Автопереименование сессий</h3>
<div
  class="arBox"
  class:arHit={highlighted}
  data-setting-field="nodes.autoRename"
  data-testid="auto-rename-section"
  role="group"
  aria-labelledby="auto-rename-title"
  tabindex="-1"
>
  {#if !isOnline}
    <div data-testid="auto-rename-offline-notice" class="arStatus">
      Узел сейчас недоступен. Настройка автопереименования станет доступна после восстановления связи.
    </div>
  {:else if !supportsSettings}
    <div data-testid="auto-rename-unsupported-notice" class="arStatus">
      Этот узел не поддерживает сохранение настроек автопереименования. Обновите Завод на узле.
    </div>
  {:else if syncApiUnavailable}
    <div data-testid="auto-rename-unavailable-notice" class="arStatus">
      Управление настройками автопереименования недоступно в текущем режиме.
    </div>
  {:else if isLoading && !isLoaded}
    <div data-testid="auto-rename-loading" class="arStatus" role="status">
      <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
      <span>Загрузка настроек автопереименования…</span>
    </div>
  {/if}

  {#if errorMessage}
    <div role="alert" data-testid="auto-rename-error" class="arErrBar">
      <span>{errorMessage}</span>
      {#if isOnline && supportsSettings}
        <button
          type="button"
          data-testid="auto-rename-reload-btn"
          class="arBtn"
          disabled={isLoading || saving}
          onclick={() => void reloadSettings()}
        >
          {hasConflict ? "Обновить с узла" : "Повторить"}
        </button>
      {/if}
    </div>
  {/if}

  {#if isOnline && supportsSettings && isLoaded}
    <div class="arRow">
      <div class="arTxt">
        <div class="arTtl">
          <span>Автоматическое переименование</span>
          {#if showActiveBadge}
            <span data-testid="auto-rename-active-badge" class="arBadge">
              Активно
            </span>
          {/if}
        </div>
        <p class="arHint">
          Задаёт короткое название новой сессии по первому сообщению и включает кнопку «Перегенерировать название» в шапке.
        </p>
      </div>
      <div class="arCtl">
        <button
          type="button"
          role="switch"
          aria-checked={currentEnabled}
          aria-label="Автоматическое переименование сессий"
          data-testid="auto-rename-toggle"
          disabled={!canEdit || saving}
          onclick={() => void handleToggle()}
          class="arSwitch {isPhone ? 'min-h-[44px]' : ''}"
        >
          <span
            class="arSwitchTrack"
            data-checked={currentEnabled ? "true" : "false"}
            aria-hidden="true"
          >
            <span class="arSwitchThumb"></span>
          </span>
          <span class="arSwitchLabel">
            {currentEnabled ? "Включено" : "Выключено"}
          </span>
        </button>
      </div>
    </div>

    <div class="arRow">
      <div class="arTxt">
        <div class="arTtl">Среда и модель</div>
        <p class="arHint">
          Исполнитель, модель и глубина рассуждения для генерации заголовков на этом узле.
        </p>
      </div>
      <div class="arCtl">
        {#if node.capabilities.length > 0 || Boolean(currentHarness)}
          <div class="arPickerBox">
            <ComposerModelMenu
              bind:open={modelMenuOpen}
              mode="draft"
              params={pickerParams}
              disabled={!canEdit || saving}
              disabledReason={pickerDisabledReason}
              {refreshingModels}
              onRefreshModels={onRefreshNodes ? handleRefreshModels : undefined}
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
          <div class="arEmptyModels">
            <span class="arMuted">Нет доступных сред</span>
            {#if onRefreshNodes}
              <button
                type="button"
                data-testid="auto-rename-refresh-models-btn"
                class="arBtn"
                disabled={refreshingModels}
                onclick={() => void handleRefreshModels()}
              >
                {refreshingModels ? "Обновление…" : "Обновить"}
              </button>
            {/if}
          </div>
        {/if}
      </div>
    </div>

    {#if incompleteHint}
      <div
        role="status"
        data-testid="auto-rename-incomplete-hint"
        class="arWarnBar"
      >
        <Icon name="triangle-alert" size={14} class="arWarnIcon" />
        <span>{incompleteHint}</span>
      </div>
    {/if}
  {/if}
</div>

<style>
  .arHeading {
    margin: 1.25rem 0 0.5rem;
    padding: 0 1.25rem;
    font-size: 0.8125rem;
    font-weight: 500;
    color: #aaa9a2;
  }

  .arBox {
    scroll-margin-block-start: 2.5rem;
    border: 1px solid rgba(240, 236, 224, 0.08);
    border-radius: 0.75rem;
    background: #10100f;
    overflow: hidden;
    transition: background-color 0.6s;
  }

  .arBox.arHit {
    box-shadow: inset 2px 0 0 var(--zavod-accent);
  }

  .arRow {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: center;
    column-gap: 1.75rem;
    row-gap: 0.75rem;
    min-height: 4.5rem;
    padding: 1.125rem 1.25rem;
  }

  .arRow + .arRow {
    border-top: 1px solid rgba(240, 236, 224, 0.07);
  }

  .arTxt {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .arTtl {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.5rem;
    font-size: 1rem;
    font-weight: 500;
    color: var(--zavod-text-primary);
  }

  .arHint {
    margin: 0.25rem 0 0;
    font-size: 0.875rem;
    color: #a5a5a5;
    text-wrap: pretty;
  }

  .arCtl {
    display: flex;
    align-items: center;
    justify-self: end;
    min-width: 0;
  }

  .arBadge {
    display: inline-flex;
    align-items: center;
    padding: 2px 0.5rem;
    border-radius: 999px;
    border: 1px solid rgba(118, 183, 146, 0.35);
    background: rgba(118, 183, 146, 0.12);
    color: #9ed4b4;
    font-size: 0.71875rem;
    font-weight: 500;
    white-space: nowrap;
  }

  .arSwitch {
    display: inline-flex;
    align-items: center;
    gap: 0.5625rem;
    height: 2.125rem;
    padding: 0 0.75rem 0 0.5rem;
    border: 1px solid rgba(240, 236, 224, 0.12);
    border-radius: 0.5rem;
    background: #151514;
    color: var(--zavod-text-primary);
    font-size: 0.875rem;
    cursor: pointer;
    transition: border-color 0.15s, background-color 0.15s;
  }

  .arSwitch:hover:not(:disabled) {
    border-color: rgba(255, 255, 255, 0.2);
    background: #1a1a18;
  }

  .arSwitch:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .arSwitchTrack {
    position: relative;
    display: inline-flex;
    align-items: center;
    width: 2rem;
    height: 1.125rem;
    padding: 2px;
    border-radius: 999px;
    background: #30302e;
    transition: background-color 0.16s ease;
    flex: none;
  }

  .arSwitchTrack[data-checked="true"] {
    background: #3d9a72;
  }

  .arSwitchThumb {
    width: 0.875rem;
    height: 0.875rem;
    border-radius: 999px;
    background: #f0efe9;
    transform: translateX(0);
    transition: transform 0.16s ease;
  }

  .arSwitchTrack[data-checked="true"] .arSwitchThumb {
    transform: translateX(0.875rem);
  }

  .arSwitchLabel {
    white-space: nowrap;
  }

  .arPickerBox {
    display: inline-flex;
    align-items: center;
    max-width: 100%;
    border: 1px solid rgba(240, 236, 224, 0.12);
    border-radius: 0.5rem;
    background: #151514;
    padding: 1px;
  }

  .arPickerBox:hover {
    border-color: rgba(255, 255, 255, 0.2);
  }

  .arEmptyModels {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
  }

  .arMuted {
    font-size: 0.84375rem;
    color: var(--zavod-text-muted);
  }

  .arStatus {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.875rem 1.25rem;
    color: var(--zavod-text-muted);
    font-size: 0.84375rem;
    line-height: 1.45;
  }

  .arWarnBar {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    padding: 0.75rem 1.25rem;
    border-top: 1px solid rgba(240, 236, 224, 0.07);
    background: rgba(227, 163, 59, 0.08);
    color: #efb17e;
    font-size: 0.8125rem;
    line-height: 1.45;
  }

  .arWarnBar :global(.arWarnIcon) {
    flex: none;
    margin-top: 2px;
  }

  .arErrBar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    flex-wrap: wrap;
    padding: 0.75rem 1.25rem;
    border-top: 1px solid rgba(240, 236, 224, 0.07);
    background: rgba(255, 157, 143, 0.06);
    color: var(--zavod-status-danger);
    font-size: 0.84375rem;
    line-height: 1.45;
  }

  .arBtn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    height: 1.875rem;
    padding: 0 0.75rem;
    border: 1px solid rgba(255, 255, 255, 0.12);
    border-radius: 0.5rem;
    background: transparent;
    color: #d4d4d4;
    font-size: 0.8125rem;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }

  .arBtn:hover:not(:disabled) {
    background: #151515;
  }

  .arBtn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  @media (max-width: 640px) {
    .arRow {
      grid-template-columns: minmax(0, 1fr);
    }

    .arCtl {
      justify-self: start;
    }
  }
</style>
