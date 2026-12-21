<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo, Schemas } from "../../gen/client.js";
  import {
    pickDefaultModel,
    resolveThinkingLevelForModel,
  } from "../../lib/firstSendState.js";
  import { launchProblem } from "../../lib/harnessAvailability.js";
  import {
    normalizeTriggerModel,
    type PreferencesStore,
  } from "../../stores/preferences.svelte.js";
  import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
  import type { ComposerParamsView } from "../feed/composerViewModel.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";

  interface Props {
    node: NodeInfo;
    isLocal: boolean;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlighted?: boolean;
    remoteSettings: Schemas["NodeSettingsResponse"] | null;
    remoteLoading: boolean;
    remoteError: string | null;
    onSaveTriggerModel: (
      next: Schemas["TriggerModel"] | null,
    ) => Promise<{ readonly ok: boolean; readonly error?: string }>;
    onRefreshNodes?: (options?: { readonly refresh?: boolean }) => Promise<void> | void;
  }

  let {
    node,
    isLocal,
    preferences,
    isPhone = false,
    highlighted = false,
    remoteSettings,
    remoteLoading,
    remoteError,
    onSaveTriggerModel,
    onRefreshNodes,
  }: Props = $props();

  let modelMenuOpen = $state(false);
  let saving = $state(false);
  let saveError = $state<string | null>(null);
  let refreshingModels = $state(false);
  let lastNodeId = "";
  let saveSeq = 0;
  let destroyed = false;

  $effect(() => () => {
    destroyed = true;
  });

  $effect(() => {
    const id = node.nodeId;
    untrack(() => {
      if (id !== lastNodeId) {
        lastNodeId = id;
        saveSeq += 1;
        modelMenuOpen = false;
        saving = false;
        saveError = null;
      }
    });
  });

  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const localLoaded = $derived(
    preferences.serverSyncLoaded && preferences.serverSyncNodeId === node.nodeId,
  );
  const isLoaded = $derived(isLocal ? localLoaded : remoteSettings !== null);
  const hasConflict = $derived(isLocal && preferences.serverSyncConflict);
  const canEdit = $derived(
    isOnline &&
      supportsSettings &&
      isLoaded &&
      !remoteLoading &&
      !hasConflict &&
      !saving,
  );

  const currentModel = $derived<Schemas["TriggerModel"] | undefined>(
    isLocal
      ? preferences.triggerModel
      : normalizeTriggerModel(remoteSettings?.settings?.triggerModel),
  );
  const currentHarness = $derived(currentModel?.harness ?? null);
  const currentModelId = $derived(currentModel?.modelId ?? null);
  const currentThinkingLevel = $derived(currentModel?.thinkingLevel ?? null);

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

  const disabledReason = $derived.by<string | undefined>(() => {
    if (!isOnline) return "Узел сейчас недоступен";
    if (!supportsSettings) return "Узел не поддерживает сохранение модели для триггеров";
    if (remoteLoading || !isLoaded) return "Загрузка настроек узла…";
    if (hasConflict) return "Обновите настройки с узла перед редактированием";
    if (saving) return "Сохранение настроек…";
    return undefined;
  });

  const availabilityHint = $derived.by<string | null>(() => {
    if (!currentModel || !isOnline) return null;
    if (!activeCapability) {
      return `Среда «${currentModel.harness}» не найдена на этом узле — фильтрация триггеров вернёт уведомление без автоматического запуска и не будет расходовать модель чата.`;
    }
    const problem = launchProblem(activeCapability);
    if (problem) {
      return `Среда «${activeCapability.harness}»: ${problem}. Пока среда не готова, фильтрация триггеров не будет переключаться на основную модель чата.`;
    }
    if (
      activeCapability.models.length > 0 &&
      !activeCapability.models.some((m) => m.id === currentModel.modelId)
    ) {
      return `Модель «${currentModel.modelId}» отсутствует в текущем каталоге «${activeCapability.harness}».`;
    }
    return null;
  });

  async function persist(next: Schemas["TriggerModel"] | null): Promise<boolean> {
    if (!canEdit) return false;
    const targetNodeId = node.nodeId;
    const seq = ++saveSeq;
    saving = true;
    saveError = null;
    try {
      const res = await onSaveTriggerModel(next);
      if (destroyed || seq !== saveSeq || targetNodeId !== node?.nodeId) return false;
      if (!res.ok) {
        saveError = res.error ?? "Не удалось сохранить модель для триггеров.";
        return false;
      }
      return true;
    } catch (err) {
      if (destroyed || seq !== saveSeq || targetNodeId !== node?.nodeId) return false;
      saveError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось сохранить модель для триггеров.";
      return false;
    } finally {
      if (!destroyed && seq === saveSeq && targetNodeId === node?.nodeId) {
        saving = false;
      }
    }
  }

  function handleSelectHarness(nextHarness: string): void {
    const cap = node.capabilities.find((entry) => entry.harness === nextHarness);
    const model = cap ? pickDefaultModel(cap) : null;
    if (!model) {
      saveError = `Для среды «${nextHarness}» нет доступных моделей в каталоге — обновите список моделей или выберите другую среду.`;
      return;
    }
    const thinking = resolveThinkingLevelForModel(cap, model, null);
    void persist({
      harness: nextHarness,
      modelId: model.id,
      ...(thinking ? { thinkingLevel: thinking } : {}),
    });
  }

  async function handleModelOrThinkingChange(
    field: "modelId" | "thinkingLevel" | "serviceTier",
    value: string | null,
  ): Promise<boolean> {
    if (field === "serviceTier" || !currentHarness) return false;
    if (field === "modelId") {
      if (!value) return persist(null);
      const model =
        activeCapability?.models.find((entry) => entry.id === value) ?? null;
      const nextThinking = resolveThinkingLevelForModel(
        activeCapability,
        model,
        currentThinkingLevel,
      );
      return persist({
        harness: currentHarness,
        modelId: value,
        ...(nextThinking ? { thinkingLevel: nextThinking } : {}),
      });
    }
    if (!currentModelId) return false;
    return persist({
      harness: currentHarness,
      modelId: currentModelId,
      ...(value ? { thinkingLevel: value } : {}),
    });
  }

  async function handleRefreshModels(
    options?: { readonly refresh?: boolean },
  ): Promise<void> {
    if (!onRefreshNodes || refreshingModels) return;
    refreshingModels = true;
    try {
      await onRefreshNodes(options);
    } finally {
      if (!destroyed) refreshingModels = false;
    }
  }
</script>

<SettingsSection
  title="Оценка триггеров"
  testId="trigger-model-section"
  overflowVisible={true}
>
  <SettingsRow
    title="Модель для триггеров"
    description="Оценивает новые события в PR/MR по условию триггера до запуска основного чата. Если не задана — используется модель самого чата."
    fieldId="nodes.triggerModel"
    {highlighted}
    modified={Boolean(currentModel) && canEdit}
    resetLabel="Использовать модель чата"
    resetTestId="trigger-model-reset-btn"
    onReset={() => void persist(null)}
    {isPhone}
  >
    {#snippet control()}
      <div class="flex flex-wrap items-center gap-1.5">
        {#if node.capabilities.length > 0 || Boolean(currentHarness)}
          <div class="inline-flex max-w-full items-center rounded-[0.4375rem] border border-border-default bg-bg-field p-[1px] transition-colors hover:border-border-strong">
            <ComposerModelMenu
              bind:open={modelMenuOpen}
              mode="draft"
              params={pickerParams}
              emptyLabel="Модель чата"
              disabled={!canEdit}
              {disabledReason}
              refreshingCapabilities={refreshingModels}
              onRefreshCapabilities={onRefreshNodes ? handleRefreshModels : undefined}
              showServiceTier={false}
              {isPhone}
              popoverSide="bottom"
              popoverZIndexVar="--zavod-z-popover-top"
              triggerTestId="trigger-model-trigger"
              menuTestId="trigger-model-menu"
              onSelectHarness={handleSelectHarness}
              onChange={handleModelOrThinkingChange}
            />
          </div>
        {:else}
          <span class="text-xs text-text-muted">Модель чата</span>
        {/if}
        {#if currentModel && canEdit}
          <Button
            variant="ghost"
            size="xs"
            data-testid="trigger-model-chat-btn"
            onclick={() => void persist(null)}
          >
            Модель чата
          </Button>
        {/if}
      </div>
    {/snippet}

    {#if saveError || (!isLocal && remoteError)}
      <div role="alert" class="text-xs text-status-danger">
        {saveError ?? remoteError}
      </div>
    {:else if availabilityHint}
      <div
        role="status"
        data-testid="trigger-model-hint"
        class="flex items-start gap-2 rounded-md border border-status-warning/35 bg-status-warning-soft/35 px-3 py-2 text-xs text-status-warning"
      >
        <Icon name="triangle-alert" size={13} class="mt-0.5 shrink-0" />
        <span>{availabilityHint}</span>
      </div>
    {/if}
  </SettingsRow>
</SettingsSection>
