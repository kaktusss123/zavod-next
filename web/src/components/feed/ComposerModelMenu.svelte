<script lang="ts">
  import { untrack } from "svelte";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import { Popover } from "bits-ui";
  import type { Capabilities } from "../../gen/client.js";
  import {
    EMPTY_PARAM_FIELD_STATE,
    type ParamFieldState,
  } from "../../lib/composerSessionParams.svelte.js";
  import {
    formatServiceTierLabel,
    getAllowedServiceTierOptions,
    getAllowedThinkingLevels,
    STANDARD_SERVICE_TIER_ID,
    type ServiceTierChoice,
  } from "../../lib/firstSendState.js";
  import { mergeFloatingStyle } from "../../lib/floating.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    countModelsByProvider,
    extractProviderOrder,
    groupModelsByProvider,
    matchesModelSearch,
    resolveModelProvider,
  } from "../../lib/modelProvider.js";
  import type { ProcessRestartAvailability } from "../../lib/queuePresentation.js";
  import type { SessionLaunchComparison } from "../../lib/sessionRuntimeSettings.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import type { ComposerParamsView } from "./composerViewModel.js";
  import SessionRuntimeSettingsSection from "./SessionRuntimeSettingsSection.svelte";

  interface Props {
    open?: boolean;
    mode: "draft" | "session";
    params: ComposerParamsView;
    disabled?: boolean;
    disabledReason?: string;
    modelState?: ParamFieldState;
    thinkingState?: ParamFieldState;
    serviceTierState?: ParamFieldState;
    runtimeComparison?: SessionLaunchComparison | null;
    restartAvailability?: ProcessRestartAvailability;
    refreshingCapabilities?: boolean;
    onRefreshCapabilities?: (options?: { readonly refresh?: boolean }) => void | Promise<void>;
    showServiceTier?: boolean;
    isPhone?: boolean;
    popoverSide?: "top" | "bottom";
    popoverZIndexVar?: string;
    triggerTestId?: string;
    menuTestId?: string;
    onRequestApplyRestart?: (triggerEl?: HTMLElement | null) => void;
    onSelectHarness?: (harness: string) => void;
    onChange: (
      field: "modelId" | "thinkingLevel" | "serviceTier",
      value: string | null,
    ) => void | Promise<boolean>;
  }

  let {
    open = $bindable(false),
    mode,
    params,
    disabled = false,
    disabledReason,
    modelState = EMPTY_PARAM_FIELD_STATE,
    thinkingState = EMPTY_PARAM_FIELD_STATE,
    serviceTierState = EMPTY_PARAM_FIELD_STATE,
    runtimeComparison = null,
    restartAvailability,
    refreshingCapabilities = false,
    onRefreshCapabilities,
    showServiceTier = true,
    isPhone = false,
    popoverSide = "top",
    popoverZIndexVar = "--zavod-z-menu",
    triggerTestId = "composer-model",
    menuTestId = "composer-model-menu",
    onRequestApplyRestart,
    onSelectHarness,
    onChange,
  }: Props = $props();

  let triggerEl = $state<HTMLButtonElement | null>(null);
  let modelSearchEl = $state<HTMLInputElement | null>(null);
  let menuContentEl = $state<HTMLElement | null>(null);
  let modelListEl = $state<HTMLDivElement | null>(null);
  let providerListEl = $state<HTMLDivElement | null>(null);
  let skipCloseFocusRestore = false;
  let modelSearch = $state("");
  let selectedProvider = $state<string | null>(null);
  let phoneProviderExpanded = $state(false);
  let trackedSearchHarness: string | null = null;

  const capabilitiesList = $derived(params.capabilitiesList);
  const activeCapability = $derived(params.activeCapability);
  const catalogKnown = $derived(params.catalogKnown);
  const harness = $derived(params.harness);
  const modelId = $derived(params.modelId);
  const thinkingLevel = $derived(params.thinkingLevel);
  const serviceTier = $derived(params.serviceTier);

  const modelIssue = $derived(modelState.issue);
  const thinkingIssue = $derived(thinkingState.issue);
  const serviceTierIssue = $derived(serviceTierState.issue);
  const modelSaving = $derived(modelState.pending !== null);
  const thinkingSaving = $derived(thinkingState.pending !== null);
  const serviceTierSaving = $derived(serviceTierState.pending !== null);
  const anySaving = $derived(modelSaving || thinkingSaving || serviceTierSaving);
  const errorSummary = $derived(
    [modelIssue?.message, thinkingIssue?.message, serviceTierIssue?.message]
      .filter((msg): msg is string => Boolean(msg))
      .join(" ") || null,
  );

  const models = $derived(activeCapability?.models ?? []);
  const selectedModel = $derived(
    models.find((m) => m.id === modelId) ?? null,
  );
  const fallbackModel = $derived(
    modelId === null && models.length > 0
      ? (models.find((m) => m.id === activeCapability?.defaultModelId) ?? models[0])
      : null,
  );
  const activeModelProvider = $derived.by(() => {
    if (selectedModel) return resolveModelProvider(selectedModel, harness);
    if (modelId) return resolveModelProvider(modelId, harness);
    if (fallbackModel) return resolveModelProvider(fallbackModel, harness);
    return null;
  });
  const activeModelFullId = $derived(
    selectedModel?.id ?? modelId ?? fallbackModel?.id ?? null,
  );
  const thinkingLevels = $derived<readonly string[]>(
    getAllowedThinkingLevels(activeCapability, selectedModel ?? fallbackModel),
  );
  const serviceTierOptions = $derived<readonly ServiceTierChoice[]>(
    showServiceTier
      ? getAllowedServiceTierOptions(activeCapability, selectedModel ?? fallbackModel)
      : [],
  );
  const allowedServiceTierIds = $derived<readonly string[]>(
    serviceTierOptions.map((tier) => tier.id),
  );
  const harnessUnavailable = $derived(
    mode === "draft" &&
      catalogKnown &&
      harness !== null &&
      !activeCapability,
  );
  const modelUnavailable = $derived(
    Boolean(activeCapability) &&
      models.length > 0 &&
      modelId !== null &&
      !selectedModel,
  );
  const thinkingUnavailable = $derived(
    Boolean(activeCapability) &&
      models.length > 0 &&
      thinkingLevel !== null &&
      !thinkingLevels.includes(thinkingLevel),
  );
  const serviceTierUnavailable = $derived(
    showServiceTier &&
      Boolean(activeCapability) &&
      models.length > 0 &&
      serviceTier !== null &&
      !allowedServiceTierIds.includes(serviceTier),
  );
  const notice = $derived(harnessNotice(activeCapability));
  const hasConflict = $derived(
    harnessUnavailable || modelUnavailable || thinkingUnavailable || serviceTierUnavailable,
  );
  const canClearModel = $derived(
    mode === "draft" &&
      Boolean(activeCapability) &&
      modelId !== null &&
      models.length === 0,
  );
  const canClearThinking = $derived(
    mode === "draft" &&
      !harnessUnavailable &&
      !modelUnavailable &&
      thinkingUnavailable &&
      thinkingLevels.length === 0,
  );
  const canClearServiceTier = $derived(
    !harnessUnavailable &&
      !modelUnavailable &&
      serviceTierUnavailable &&
      serviceTierOptions.length === 0,
  );
  const canSwitchHarness = $derived(
    Boolean(onSelectHarness) &&
      capabilitiesList.some((c) => c.harness !== harness),
  );
  const hasAnyOptions = $derived(
    canSwitchHarness ||
      models.length > 0 ||
      thinkingLevels.length > 0 ||
      serviceTierOptions.length > 0 ||
      canClearModel ||
      canClearThinking ||
      canClearServiceTier ||
      harnessUnavailable,
  );
  const isDisabled = $derived(
    disabled ||
      (mode === "draft" && !hasAnyOptions && !activeCapability && capabilitiesList.length === 0),
  );
  const effectiveDisabledReason = $derived(
    disabledReason ??
      (anySaving
        ? "Сохранение параметров модели…"
        : !activeCapability && capabilitiesList.length === 0 && !harnessUnavailable
          ? "Нет доступных возможностей на выбранной машине"
          : undefined),
  );

  const modelLabel = $derived.by(() => {
    if (selectedModel) return selectedModel.displayName;
    if (modelId) return modelId;
    if (fallbackModel) return fallbackModel.displayName;
    if (activeCapability && models.length === 0) return "По умолчанию";
    if (harness) return harness;
    return "Модель";
  });

  const showExecutorRail = $derived(
    mode === "draft"
      ? capabilitiesList.length > 0
      : Boolean(onSelectHarness) && capabilitiesList.length > 1,
  );
  const showDepthColumn = $derived(thinkingLevels.length > 0);
  const showSpeedSection = $derived(serviceTierOptions.length > 0);
  const showRightColumn = $derived(showDepthColumn || showSpeedSection);
  const activeServiceTierOption = $derived(
    serviceTierOptions.find((tier) => tier.id === serviceTier) ?? null,
  );
  const activeServiceTierName = $derived(
    activeServiceTierOption?.name ??
      (serviceTier
        ? formatServiceTierLabel(
            serviceTier,
            selectedModel ?? fallbackModel,
            activeCapability,
          )
        : null),
  );
  const isActiveSpeedElevated = $derived(
    serviceTier !== null && serviceTier !== STANDARD_SERVICE_TIER_ID,
  );
  const activeSpeedBadge = $derived(
    showServiceTier && serviceTier !== null && serviceTier !== STANDARD_SERVICE_TIER_ID
      ? formatServiceTierLabel(
          serviceTier,
          selectedModel ?? fallbackModel,
          activeCapability,
        )
      : null,
  );
  const providers = $derived(extractProviderOrder(models, harness));
  const hasMultiProviders = $derived(providers.length >= 2);
  const showProviderColumn = $derived(!isPhone && hasMultiProviders && models.length > 0);
  const effectiveSelectedProvider = $derived(
    selectedProvider && providers.includes(selectedProvider) ? selectedProvider : null,
  );
  const searchMatchedModels = $derived.by(() =>
    models.filter((m) => matchesModelSearch(m, modelSearch, harness)),
  );
  const providerMatchCounts = $derived(
    countModelsByProvider(searchMatchedModels, harness),
  );
  const filteredModels = $derived.by(() => {
    if (!effectiveSelectedProvider) return searchMatchedModels;
    return searchMatchedModels.filter(
      (m) => resolveModelProvider(m, harness) === effectiveSelectedProvider,
    );
  });
  const groupedModels = $derived.by(() =>
    hasMultiProviders && effectiveSelectedProvider === null
      ? groupModelsByProvider(filteredModels, harness)
      : null,
  );
  const currentProviderMatchCount = $derived(
    effectiveSelectedProvider
      ? (providerMatchCounts[effectiveSelectedProvider] ?? 0)
      : searchMatchedModels.length,
  );
  const popoverWidthClass = $derived(
    showProviderColumn
      ? showExecutorRail
        ? "w-[min(35.5rem,calc(100vw-16px))]"
        : "w-[min(32rem,calc(100vw-16px))]"
      : showExecutorRail
        ? "w-[min(27.625rem,calc(100vw-16px))]"
        : "w-[min(23.25rem,calc(100vw-16px))]",
  );
  const hasRuntimeSection = $derived(
    mode === "session" &&
      Boolean(
        runtimeComparison &&
          runtimeComparison.hasLaunch &&
          runtimeComparison.differences.length > 0 &&
          restartAvailability &&
          onRequestApplyRestart,
      ),
  );

  const AUTO_REFRESH_COOLDOWN_MS = 20_000;
  let lastAutoRefreshMs = 0;

  $effect(() => {
    const isOpen = open;
    const currentHarness = harness;
    if (!isOpen || currentHarness !== trackedSearchHarness) {
      trackedSearchHarness = currentHarness;
      modelSearch = "";
      selectedProvider = null;
      phoneProviderExpanded = false;
    }
  });

  $effect(() => {
    if (!open) return;
    const listEl = modelListEl;
    if (!listEl) return;
    const raf = requestAnimationFrame(() => {
      const activeBtn = listEl.querySelector<HTMLElement>('[data-active-model="true"]');
      if (activeBtn && typeof activeBtn.scrollIntoView === "function") {
        activeBtn.scrollIntoView({ block: "nearest" });
      }
    });
    return () => cancelAnimationFrame(raf);
  });

  $effect(() => {
    if (!open || !onRefreshCapabilities) return;
    untrack(() => {
      if (refreshingCapabilities) return;
      const now = Date.now();
      if (now - lastAutoRefreshMs < AUTO_REFRESH_COOLDOWN_MS) return;
      lastAutoRefreshMs = now;
      void onRefreshCapabilities();
    });
  });

  const triggerAriaLabel = $derived(
    [
      "Модель и рассуждение",
      harness ?? "",
      activeModelProvider ?? "",
      modelLabel,
      thinkingLevel ?? "",
      activeSpeedBadge ?? "",
      hasConflict ? "требуется выбор доступного варианта" : "",
    ]
      .filter(Boolean)
      .join(": "),
  );

  function selectProvider(provider: string | null): void {
    selectedProvider = provider;
    phoneProviderExpanded = false;
  }

  function handleProviderKeydown(event: KeyboardEvent): void {
    if (!providerListEl) return;
    const buttons = Array.from(
      providerListEl.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
    );
    if (buttons.length === 0) return;
    const currentIdx = buttons.indexOf(event.currentTarget as HTMLButtonElement);
    let nextIdx = -1;
    switch (event.key) {
      case "ArrowDown":
        nextIdx = currentIdx < 0 ? 0 : (currentIdx + 1) % buttons.length;
        break;
      case "ArrowUp":
        nextIdx = currentIdx <= 0 ? buttons.length - 1 : currentIdx - 1;
        break;
      case "Home":
        nextIdx = 0;
        break;
      case "End":
        nextIdx = buttons.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    buttons[nextIdx]?.focus();
  }

  async function handleModelClick(
    targetModel: Capabilities["models"][number],
  ): Promise<void> {
    const hasSecondaryOptions =
      getAllowedThinkingLevels(activeCapability, targetModel).length > 0 ||
      (showServiceTier &&
        getAllowedServiceTierOptions(activeCapability, targetModel).length > 0);
    if (targetModel.id === modelId && !modelIssue) {
      if (!hasSecondaryOptions) {
        open = false;
      }
      return;
    }
    const res = await onChange("modelId", targetModel.id);
    if (res === false) return;
    if (!hasSecondaryOptions) {
      open = false;
    }
  }

  async function handleThinkingClick(level: string): Promise<void> {
    if (level === thinkingLevel && !thinkingIssue) {
      open = false;
      return;
    }
    const res = await onChange("thinkingLevel", level);
    if (res !== false) {
      open = false;
    }
  }

  async function handleServiceTierClick(tierId: string): Promise<void> {
    if (tierId === serviceTier && !serviceTierIssue) {
      return;
    }
    await onChange("serviceTier", tierId);
  }

  const serviceTierSegmentedOptions = $derived<readonly SegmentedOption<string>[]>(
    serviceTierOptions.map((tier) => ({
      value: tier.id,
      label: tier.name,
      description: tier.description,
      tone: tier.id !== STANDARD_SERVICE_TIER_ID ? "amber" : "default",
      testId: "composer-speed-option",
      dataAttrs: { "data-service-tier": tier.id },
    })),
  );

  function speedIconKind(tierId: string, idx: number): "standard" | "fast" | "ultrafast" {
    if (tierId === STANDARD_SERVICE_TIER_ID) return "standard";
    const normalized = tierId.toLowerCase();
    if (normalized.includes("ultra") || idx >= 2) return "ultrafast";
    return "fast";
  }

  function handleClear(field: "modelId" | "thinkingLevel" | "serviceTier"): void {
    const saving =
      field === "modelId"
        ? modelSaving
        : field === "thinkingLevel"
          ? thinkingSaving
          : serviceTierSaving;
    if (disabled || saving) return;
    void onChange(field, null);
    open = false;
  }

</script>

{#snippet modelRow(model: Capabilities["models"][number])}
  {@const active = model.id === modelId}
  {@const attempted = modelIssue?.attemptedValue === model.id && !active}
  {@const attemptedUncertain = modelIssue?.uncertain ?? false}
  <button
    type="button"
    data-model-id={model.id}
    data-active-model={active ? "true" : undefined}
    aria-pressed={active}
    disabled={disabled || modelSaving}
    onclick={() => void handleModelClick(model)}
    class="flex w-full items-center justify-between gap-[0.3125rem] rounded-[0.4375rem] px-[0.5625rem] py-[0.375rem] text-left text-[0.84375rem] leading-[1.1875rem] font-normal transition-colors hover:bg-[#303030] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] disabled:opacity-45 cursor-pointer {isPhone
      ? 'min-h-[44px]'
      : 'min-h-[2.0625rem]'} {active
      ? 'bg-[#252525] text-white'
      : attempted
        ? attemptedUncertain
          ? 'border border-status-uncertain/40 bg-status-uncertain-soft/35 text-[#e5e5e5]'
          : 'border border-status-danger/35 bg-status-danger-soft/40 text-[#e5e5e5]'
        : 'bg-transparent text-[#e5e5e5]'}"
  >
    <span class="min-w-0 break-words [overflow-wrap:anywhere]">{model.displayName}</span>
    {#if active}
      <Icon name="check" size={15} class="shrink-0 text-[#eaeaea]" />
    {:else if attempted}
      <span
        class="shrink-0 text-[0.625rem] {attemptedUncertain
          ? 'text-status-uncertain'
          : 'text-status-danger'}"
      >
        {attemptedUncertain ? "исход неизвестен" : "отклонено"}
      </span>
    {/if}
  </button>
{/snippet}

{#if activeCapability || harness || capabilitiesList.length > 0}
  <Tooltip
    text={activeModelProvider && !errorSummary && !notice && !hasConflict && !effectiveDisabledReason
      ? (activeModelFullId ?? modelLabel)
      : "Среда, модель и рассуждение"}
    detail={errorSummary ?? notice ??
      (disabled && effectiveDisabledReason
        ? effectiveDisabledReason
        : hasConflict
          ? "Выбранная модель или глубина больше недоступны на этой машине"
          : effectiveDisabledReason)}
    disabled={open || (!effectiveDisabledReason && !errorSummary && !hasConflict && !activeModelProvider)}
    placement="top"
  >
    <Popover.Root bind:open>
      <Popover.Trigger disabled={isDisabled}>
        {#snippet child({ props })}
          <button
            {...props}
            bind:this={triggerEl}
            type="button"
            disabled={isDisabled}
            data-testid={triggerTestId}
            aria-label={triggerAriaLabel}
            class="inline-flex min-w-0 max-w-full items-center gap-[0.4375rem] rounded-[0.4375rem] text-[0.875rem] leading-[1.125rem] font-medium text-[#d2d2d2] transition-colors hover:bg-[#202020] hover:text-white data-[state=open]:bg-[#202020] data-[state=open]:text-white disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px] min-w-[44px] shrink justify-end px-2 py-1'
              : activeModelProvider
                ? 'min-h-[2rem] px-2 py-[0.1875rem]'
                : 'min-h-[1.75rem] px-2 py-[0.3125rem]'} {hasConflict ? 'ring-1 ring-[#efb17e]/60' : ''}"
          >
            {#if notice}
              <span class="text-[#efb17e]" role="img" aria-label={notice}>!</span>
            {/if}
            {#if harness}
              <ExecutorIcon
                {harness}
                size={16}
                class="shrink-0 {isPhone ? 'hidden min-[430px]:inline-block' : ''}"
              />
            {/if}

            {#if isPhone}
              <span class="flex min-w-0 flex-col items-start leading-tight">
                <span class="max-w-full truncate text-[0.8125rem] font-medium {modelUnavailable || harnessUnavailable ? 'text-[#efb17e]' : 'text-inherit'}">
                  {modelLabel}
                </span>
                {#if activeModelProvider || thinkingLevel || activeSpeedBadge}
                  <span class="flex max-w-full items-center gap-1 truncate text-[0.6875rem] font-normal">
                    {#if activeModelProvider}
                      <span
                        data-testid="composer-model-provider"
                        class="truncate text-[#8e8e88]"
                      >
                        {activeModelProvider}
                      </span>
                      {#if thinkingLevel}
                        <span aria-hidden="true" class="shrink-0 text-[#666660]">·</span>
                      {/if}
                    {/if}
                    {#if thinkingLevel}
                      <span class="truncate {thinkingUnavailable ? 'text-[#efb17e]' : 'text-[#aaaaaa]'}">
                        {thinkingLevel}
                      </span>
                    {/if}
                    {#if activeSpeedBadge}
                      <span
                        data-testid="composer-speed-badge"
                        class="shrink-0 rounded px-1 py-px text-[0.625rem] leading-tight font-medium {serviceTierUnavailable
                          ? 'bg-[#efb17e]/15 text-[#efb17e]'
                          : 'bg-[#2a2a2a] text-[#e0e0e0]'}"
                      >
                        {activeSpeedBadge}
                      </span>
                    {/if}
                  </span>
                {/if}
              </span>
            {:else if activeModelProvider}
              <span class="flex min-w-0 flex-col items-start text-left">
                <span class="flex min-w-0 max-w-full items-baseline gap-1.5 leading-[1.1]">
                  <span class="max-w-[11.25rem] truncate text-[0.8125rem] font-medium {modelUnavailable || harnessUnavailable ? 'text-[#efb17e]' : 'text-inherit'}">
                    {modelLabel}
                  </span>
                  {#if thinkingLevel}
                    <span class="shrink-0 text-[0.75rem] font-normal {thinkingUnavailable ? 'text-[#efb17e]' : 'text-[#aaaaaa]'}">
                      {thinkingLevel}
                    </span>
                  {/if}
                  {#if activeSpeedBadge}
                    <span
                      data-testid="composer-speed-badge"
                      class="shrink-0 rounded px-1 py-px text-[0.625rem] leading-none font-medium {serviceTierUnavailable
                        ? 'bg-[#efb17e]/15 text-[#efb17e]'
                        : 'bg-[#2a2a2a] text-[#e0e0e0]'}"
                    >
                      {activeSpeedBadge}
                    </span>
                  {/if}
                </span>
                <span
                  data-testid="composer-model-provider"
                  class="max-w-[11.25rem] truncate text-[0.6875rem] leading-[1.15] font-normal text-[#8e8e88]"
                >
                  {activeModelProvider}
                </span>
              </span>
            {:else}
              <span class="max-w-[11.25rem] truncate font-medium {modelUnavailable || harnessUnavailable ? 'text-[#efb17e]' : 'text-inherit'}">
                {modelLabel}
              </span>
              {#if thinkingLevel}
                <span class="shrink-0 text-[0.8125rem] font-normal {thinkingUnavailable ? 'text-[#efb17e]' : 'text-[#aaaaaa]'}">
                  {thinkingLevel}
                </span>
              {/if}
              {#if activeSpeedBadge}
                <span
                  data-testid="composer-speed-badge"
                  class="shrink-0 rounded px-1.5 py-0.5 text-[0.6875rem] leading-none font-medium {serviceTierUnavailable
                    ? 'bg-[#efb17e]/15 text-[#efb17e]'
                    : 'bg-[#2a2a2a] text-[#e0e0e0]'}"
                >
                  {activeSpeedBadge}
                </span>
              {/if}
            {/if}

            {#if anySaving}
              <Icon name="loader-circle" size={12} class="shrink-0 animate-spin text-text-muted" />
            {/if}
          </button>
        {/snippet}
      </Popover.Trigger>

      <Popover.Portal>
        <Popover.Content
          side={popoverSide}
          align="end"
          alignOffset={-4}
          sideOffset={8}
          collisionPadding={8}
          avoidCollisions={true}
          sticky="always"
          updatePositionStrategy="always"
          onOpenAutoFocus={(e) => {
            e.preventDefault();
            if (modelSearchEl) {
              modelSearchEl.focus();
            } else {
              menuContentEl?.focus();
            }
          }}
          onCloseAutoFocus={(e) => {
            e.preventDefault();
            if (skipCloseFocusRestore) {
              skipCloseFocusRestore = false;
              return;
            }
            restoreFocusWithoutTooltip(triggerEl);
          }}
          style="z-index: var({popoverZIndexVar});"
        >
          {#snippet child({ wrapperProps, props })}
            <div
              {...wrapperProps}
              style={mergeFloatingStyle(
                wrapperProps.style,
                `var(${popoverZIndexVar})`,
              )}
            >
              <div
                {...props}
                bind:this={menuContentEl}
                data-testid={menuTestId}
                style={mergeFloatingStyle(
                  props.style,
                  `var(${popoverZIndexVar})`,
                )}
                class="flex {popoverWidthClass} max-h-[min(26.25rem,var(--bits-popover-content-available-height,calc(100dvh-24px)),70vh)] flex-col overflow-hidden rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-0 text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
              >
          {#if hasConflict}
            <div class="shrink-0 border-b border-[#303030] p-[0.4375rem]">
              <div
                role="alert"
                class="space-y-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2.5 py-1.5 text-[0.6875rem] leading-snug text-status-warning"
              >
                <div>
                  {#if harnessUnavailable}
                    {#if capabilitiesList.length === 0}
                      Среда «{harness}» недоступна: на этой машине нет доступных сред.
                    {:else}
                      Среда «{harness}» больше недоступна. Выберите доступную ниже.
                    {/if}
                  {:else if modelUnavailable}
                    Модель «{modelId}» больше не предлагается узлом. Выберите доступную ниже.
                  {:else if thinkingUnavailable}
                    {#if thinkingLevels.length === 0}
                      Глубина «{thinkingLevel}» не поддерживается выбранной моделью.
                    {:else}
                      Глубина «{thinkingLevel}» не поддерживается выбранной моделью. Выберите доступную ниже.
                    {/if}
                  {:else if serviceTierUnavailable}
                    {@const unavailableTierLabel = formatServiceTierLabel(
                      serviceTier!,
                      selectedModel ?? fallbackModel,
                      activeCapability,
                    )}
                    {#if serviceTierOptions.length === 0}
                      Скорость «{unavailableTierLabel}» не поддерживается выбранной моделью.
                    {:else}
                      Скорость «{unavailableTierLabel}» не поддерживается выбранной моделью. Выберите доступную ниже.
                    {/if}
                  {/if}
                </div>
                {#if canClearThinking}
                  <button
                    type="button"
                    data-testid="composer-thinking-clear"
                    disabled={disabled || thinkingSaving}
                    onclick={() => handleClear("thinkingLevel")}
                    class="inline-flex items-center rounded-md border border-status-warning/45 bg-bg-elevated px-2 py-1 text-[0.6875rem] font-medium text-status-warning transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
                      ? 'min-h-[44px] px-3 text-xs'
                      : ''}"
                  >
                    Сбросить глубину рассуждения
                  </button>
                {/if}
                {#if canClearServiceTier}
                  <button
                    type="button"
                    data-testid="composer-speed-clear"
                    disabled={disabled || serviceTierSaving}
                    onclick={() => handleClear("serviceTier")}
                    class="inline-flex items-center rounded-md border border-status-warning/45 bg-bg-elevated px-2 py-1 text-[0.6875rem] font-medium text-status-warning transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
                      ? 'min-h-[44px] px-3 text-xs'
                      : ''}"
                  >
                    Сбросить скорость
                  </button>
                {/if}
              </div>
            </div>
          {/if}

          <div
            class="model-picker-grid grid min-h-0 flex-1"
            data-has-rail={showExecutorRail ? "true" : "false"}
            data-has-providers={showProviderColumn ? "true" : "false"}
            data-has-depth={showRightColumn ? "true" : "false"}
            data-phone={isPhone ? "true" : "false"}
          >
            {#if showExecutorRail}
              <aside
                aria-label="Среда"
                class="model-picker-rail flex flex-col gap-1 border-r border-[#303030] p-[0.4375rem]"
              >
                {#each capabilitiesList as cap (cap.harness)}
                  {@const active = cap.harness === harness}
                  {@const warning = harnessNotice(cap)}
                  <Tooltip text={cap.harness} detail={warning} placement={isPhone ? "top" : "left"}>
                    <button
                      type="button"
                      aria-label={warning ? cap.harness + " — " + warning : cap.harness}
                      aria-pressed={active}
                      disabled={disabled || (capabilitiesList.length <= 1 && active)}
                      onclick={() => onSelectHarness?.(cap.harness)}
                      class="relative inline-flex items-center justify-center rounded-[0.4375rem] transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] disabled:cursor-default {isPhone
                        ? 'min-h-[44px] min-w-[44px]'
                        : 'h-[2.375rem] w-[2.3125rem]'} {active
                        ? 'bg-[#252525] shadow-[inset_0_0_0_1px_#414141]'
                        : 'bg-transparent hover:bg-[#303030]'}"
                    >
                      <ExecutorIcon harness={cap.harness} size={20} />
                      {#if warning}
                        <span aria-hidden="true" class="absolute right-0.5 top-0 text-xs font-bold text-[#efb17e]">!</span>
                      {/if}
                      <span class="sr-only">{cap.harness}</span>
                    </button>
                  </Tooltip>
                {/each}
              </aside>
            {/if}

            {#if showProviderColumn}
              <aside
                aria-label="Провайдер"
                data-testid="composer-provider-column"
                class="model-picker-providers flex min-h-0 flex-col border-r border-[#303030] p-[0.4375rem]"
              >
                <div class="mb-1 h-[1.9375rem] shrink-0 px-2 py-[0.375rem] text-[0.8125rem] font-normal tracking-[0.52px] text-[#b7b7b7]">
                  Провайдер
                </div>
                <div
                  bind:this={providerListEl}
                  class="flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto overscroll-contain"
                >
                  <button
                    type="button"
                    data-testid="composer-provider-option"
                    data-provider="all"
                    aria-pressed={effectiveSelectedProvider === null}
                    onclick={() => selectProvider(null)}
                    onkeydown={handleProviderKeydown}
                    class="flex min-h-[2rem] w-full items-center justify-between gap-2 rounded-[0.4375rem] px-2 py-[0.3125rem] text-left text-[0.8125rem] leading-tight transition-colors hover:bg-[#303030] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] cursor-pointer {effectiveSelectedProvider === null
                      ? 'bg-[#252525] font-medium text-white'
                      : 'bg-transparent font-normal text-[#d8d8d4]'}"
                  >
                    <span class="min-w-0 truncate">Все</span>
                    <span class="shrink-0 tabular-nums text-[0.71875rem] text-[#8e8e88]">
                      {searchMatchedModels.length}
                    </span>
                  </button>
                  {#each providers as provider (provider)}
                    {@const active = effectiveSelectedProvider === provider}
                    {@const hasActiveModel = activeModelProvider === provider}
                    {@const count = providerMatchCounts[provider] ?? 0}
                    {@const dimmed = modelSearch.trim().length > 0 && count === 0 && !active}
                    <button
                      type="button"
                      data-testid="composer-provider-option"
                      data-provider={provider}
                      aria-pressed={active}
                      onclick={() => selectProvider(provider)}
                      onkeydown={handleProviderKeydown}
                      class="flex min-h-[2rem] w-full items-center justify-between gap-2 rounded-[0.4375rem] px-2 py-[0.3125rem] text-left text-[0.8125rem] leading-tight transition-colors hover:bg-[#303030] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] cursor-pointer {active
                        ? 'bg-[#252525] font-medium text-white'
                        : 'bg-transparent font-normal text-[#d8d8d4]'} {dimmed ? 'opacity-45' : ''}"
                    >
                      <span class="flex min-w-0 items-center gap-1.5">
                        {#if hasActiveModel}
                          <span
                            aria-hidden="true"
                            data-active-provider-dot="true"
                            class="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--lamp-run)]"
                          ></span>
                        {/if}
                        <span class="min-w-0 truncate">{provider}</span>
                      </span>
                      <span class="shrink-0 tabular-nums text-[0.71875rem] text-[#8e8e88]">
                        {count}
                      </span>
                    </button>
                  {/each}
                </div>
              </aside>
            {/if}

            <section
              aria-label="Модель"
              class="flex min-h-0 flex-col overflow-hidden p-[0.4375rem]"
            >
              {#if notice}
                <div role="status" class="shrink-0 px-2.5 py-2 text-xs leading-snug text-[#efb17e]">{notice}</div>
              {/if}
              {#if activeCapability && (models.length > 0 || !modelUnavailable)}
                {#if models.length === 0}
                  <div
                    data-testid="composer-model-catalog-empty"
                    class="flex flex-col gap-2 rounded-[0.4375rem] bg-[#1d1d1d] px-2.5 py-2 text-[0.78125rem] leading-snug text-[#aaaaaa]"
                  >
                    <div class="flex items-center gap-[0.4375rem]">
                      {#if !showExecutorRail && harness}
                        <Tooltip
                          text={harness}
                          detail="Среда закреплена за сессией"
                          placement="top"
                        >
                          <span
                            role="img"
                            data-testid="composer-model-locked-executor"
                            aria-label="{harness}: Среда закреплена за сессией"
                            class="inline-flex shrink-0 items-center justify-center"
                          >
                            <ExecutorIcon {harness} size={18} variant="color" />
                          </span>
                        </Tooltip>
                      {/if}
                      <span>Список моделей временно не загружен</span>
                    </div>
                    {#if onRefreshCapabilities || canClearModel}
                      <div class="flex flex-wrap items-center gap-1.5">
                        {#if onRefreshCapabilities}
                          <button
                            type="button"
                            data-testid="composer-model-refresh"
                            disabled={refreshingCapabilities}
                            onclick={() => {
                              lastAutoRefreshMs = Date.now();
                              void onRefreshCapabilities({ refresh: true });
                            }}
                            class="inline-flex items-center gap-1.5 rounded-[0.4375rem] border border-[#3a3b36] bg-[#252622] px-2.5 py-1 text-[0.71875rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#30312d] disabled:opacity-45 cursor-pointer {isPhone
                              ? 'min-h-[44px] px-3 text-xs'
                              : ''}"
                          >
                            <Icon
                              name="refresh-cw"
                              size={12}
                              class={refreshingCapabilities ? "animate-spin" : ""}
                            />
                            <span>{refreshingCapabilities ? "Обновление…" : "Обновить список"}</span>
                          </button>
                        {/if}
                        {#if canClearModel}
                          <button
                            type="button"
                            data-testid="composer-model-clear"
                            disabled={disabled || modelSaving}
                            onclick={() => handleClear("modelId")}
                            class="inline-flex items-center rounded-[0.4375rem] border border-[#3a3b36] bg-[#252622] px-2.5 py-1 text-[0.71875rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#30312d] disabled:opacity-45 cursor-pointer {isPhone
                              ? 'min-h-[44px] px-3 text-xs'
                              : ''}"
                          >
                            Использовать модель среды по умолчанию
                          </button>
                        {/if}
                      </div>
                    {/if}
                  </div>
                {:else}
                  <div
                    data-testid="composer-model-search-row"
                    class="mb-1 flex shrink-0 items-center gap-[0.4375rem]"
                  >
                    {#if !showExecutorRail && harness}
                      <Tooltip
                        text={harness}
                        detail="Среда закреплена за сессией"
                        placement="top"
                      >
                        <span
                          role="img"
                          data-testid="composer-model-locked-executor"
                          aria-label="{harness}: Среда закреплена за сессией"
                          class="inline-flex h-[1.9375rem] w-[1.9375rem] shrink-0 items-center justify-center rounded-[0.4375rem] bg-[#1d1d1d]"
                        >
                          <ExecutorIcon {harness} size={18} variant="color" />
                        </span>
                      </Tooltip>
                    {/if}
                    <input
                      bind:this={modelSearchEl}
                      type="search"
                      data-testid="composer-model-search"
                      placeholder={hasMultiProviders ? "Поиск модели или провайдера" : "Поиск моделей"}
                      aria-label={hasMultiProviders ? "Поиск модели или провайдера" : "Поиск моделей"}
                      bind:value={modelSearch}
                      class="h-[1.9375rem] min-w-0 flex-1 rounded-[0.4375rem] border-0 bg-[#1d1d1d] px-2 text-[0.8125rem] text-[#eeeeee] placeholder:text-[#aaaaaa] focus:outline-none"
                    />
                    {#if onRefreshCapabilities}
                      <Tooltip
                        text={refreshingCapabilities ? "Обновление…" : "Обновить модели и режимы"}
                        placement="top"
                      >
                        <button
                          type="button"
                          data-testid="composer-model-refresh"
                          disabled={refreshingCapabilities}
                          aria-label={refreshingCapabilities ? "Обновление списка моделей…" : "Обновить список моделей"}
                          onclick={() => {
                            lastAutoRefreshMs = Date.now();
                            void onRefreshCapabilities({ refresh: true });
                          }}
                          class="inline-flex shrink-0 items-center justify-center rounded-[0.4375rem] bg-[#1d1d1d] text-[#aaaaaa] transition-colors hover:bg-[#2a2a2a] hover:text-white disabled:opacity-45 cursor-pointer {isPhone
                            ? 'h-[44px] w-[44px]'
                            : 'h-[1.9375rem] w-[1.9375rem]'}"
                        >
                          <Icon
                            name="refresh-cw"
                            size={13}
                            class={refreshingCapabilities ? "animate-spin" : ""}
                          />
                        </button>
                      </Tooltip>
                    {/if}
                  </div>
                  {#if isPhone && hasMultiProviders}
                    <div class="mb-1 shrink-0">
                      <button
                        type="button"
                        data-testid="composer-provider-toggle"
                        aria-expanded={phoneProviderExpanded}
                        onclick={() => (phoneProviderExpanded = !phoneProviderExpanded)}
                        class="flex w-full items-center justify-between gap-2 rounded-[0.4375rem] border border-[#2d2d2d] bg-[#1b1b1b] px-2.5 py-1.5 text-left text-[0.8125rem] text-[#e5e5e5] transition-colors hover:bg-[#242424] cursor-pointer {isPhone
                          ? 'min-h-[44px]'
                          : 'min-h-[2rem]'}"
                      >
                        <span class="flex min-w-0 items-center gap-1.5">
                          <span class="shrink-0 text-[#999992]">Провайдер:</span>
                          {#if effectiveSelectedProvider && activeModelProvider === effectiveSelectedProvider}
                            <span
                              aria-hidden="true"
                              data-active-provider-dot="true"
                              class="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--lamp-run)]"
                            ></span>
                          {/if}
                          <span class="min-w-0 truncate font-medium text-white">
                            {effectiveSelectedProvider ?? "Все"}
                          </span>
                          <span class="shrink-0 tabular-nums text-[0.75rem] text-[#8e8e88]">
                            ({currentProviderMatchCount})
                          </span>
                        </span>
                        <Icon
                          name="chevron-down"
                          size={14}
                          class="shrink-0 text-[#999992] transition-transform duration-150 {phoneProviderExpanded ? 'rotate-180' : ''}"
                        />
                      </button>
                      {#if phoneProviderExpanded}
                        <div
                          data-testid="composer-provider-inline-list"
                          class="mt-1 flex max-h-[12rem] flex-col gap-0.5 overflow-y-auto overscroll-contain rounded-[0.4375rem] border border-[#2d2d2d] bg-[#181818] p-1"
                        >
                          <button
                            type="button"
                            data-testid="composer-provider-option"
                            data-provider="all"
                            aria-pressed={effectiveSelectedProvider === null}
                            onclick={() => selectProvider(null)}
                            class="flex w-full items-center justify-between gap-2 rounded-[0.375rem] px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors hover:bg-[#2a2a2a] cursor-pointer {isPhone
                              ? 'min-h-[44px]'
                              : 'min-h-[2rem]'} {effectiveSelectedProvider === null
                              ? 'bg-[#252525] font-medium text-white'
                              : 'text-[#d8d8d4]'}"
                          >
                            <span class="truncate">Все</span>
                            <span class="shrink-0 tabular-nums text-[0.75rem] text-[#8e8e88]">
                              {searchMatchedModels.length}
                            </span>
                          </button>
                          {#each providers as provider (provider)}
                            {@const active = effectiveSelectedProvider === provider}
                            {@const hasActiveModel = activeModelProvider === provider}
                            {@const count = providerMatchCounts[provider] ?? 0}
                            {@const dimmed = modelSearch.trim().length > 0 && count === 0 && !active}
                            <button
                              type="button"
                              data-testid="composer-provider-option"
                              data-provider={provider}
                              aria-pressed={active}
                              onclick={() => selectProvider(provider)}
                              class="flex w-full items-center justify-between gap-2 rounded-[0.375rem] px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors hover:bg-[#2a2a2a] cursor-pointer {isPhone
                                ? 'min-h-[44px]'
                                : 'min-h-[2rem]'} {active
                                ? 'bg-[#252525] font-medium text-white'
                                : 'text-[#d8d8d4]'} {dimmed ? 'opacity-45' : ''}"
                            >
                              <span class="flex min-w-0 items-center gap-1.5">
                                {#if hasActiveModel}
                                  <span
                                    aria-hidden="true"
                                    data-active-provider-dot="true"
                                    class="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--lamp-run)]"
                                  ></span>
                                {/if}
                                <span class="min-w-0 truncate">{provider}</span>
                              </span>
                              <span class="shrink-0 tabular-nums text-[0.75rem] text-[#8e8e88]">
                                {count}
                              </span>
                            </button>
                          {/each}
                        </div>
                      {/if}
                    </div>
                  {/if}
                  <div
                    bind:this={modelListEl}
                    class="min-h-0 flex-1 overflow-y-auto overscroll-contain"
                  >
                    {#if filteredModels.length === 0}
                      {#if effectiveSelectedProvider && searchMatchedModels.length > 0}
                        <div
                          data-testid="composer-model-empty"
                          class="flex flex-col items-start gap-2 px-2 py-2.5 text-[0.78125rem] text-[#999999]"
                        >
                          <span>В «{effectiveSelectedProvider}» ничего не найдено</span>
                          <button
                            type="button"
                            data-testid="composer-provider-show-all"
                            onclick={() => selectProvider(null)}
                            class="inline-flex items-center rounded-[0.4375rem] border border-[#3a3b36] bg-[#252622] px-2.5 py-1 text-[0.75rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#30312d] cursor-pointer {isPhone
                              ? 'min-h-[44px] px-3'
                              : ''}"
                          >
                            Показать во всех ({searchMatchedModels.length})
                          </button>
                        </div>
                      {:else}
                        <div class="flex flex-col items-start gap-2 px-2 py-2 text-[0.78125rem] text-[#999999]">
                          <span data-testid="composer-model-empty">Модель не найдена</span>
                          {#if modelSearch.trim().length > 0}
                            <button
                              type="button"
                              data-testid="composer-model-search-reset"
                              onclick={() => {
                                modelSearch = "";
                                modelSearchEl?.focus();
                              }}
                              class="inline-flex items-center rounded-[0.4375rem] border border-[#3a3b36] bg-[#252622] px-2.5 py-1 text-[0.75rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#30312d] cursor-pointer {isPhone
                                ? 'min-h-[44px] px-3'
                                : ''}"
                            >
                              Сбросить поиск
                            </button>
                          {/if}
                        </div>
                      {/if}
                    {:else if groupedModels}
                      <div class="flex flex-col gap-1.5">
                        {#each groupedModels as group (group.provider ?? "__ungrouped__")}
                          <div class="flex flex-col gap-0.5">
                            {#if group.provider}
                              <div
                                data-testid="composer-provider-group-header"
                                data-provider={group.provider}
                                class="sticky top-0 z-[1] flex items-center justify-between gap-2 border-b border-[#252525] bg-[#151515]/95 px-2 py-1 text-[0.71875rem] font-medium tracking-[0.02em] text-[#999992] backdrop-blur-xs"
                              >
                                <span class="flex min-w-0 items-center gap-1.5">
                                  {#if activeModelProvider === group.provider}
                                    <span
                                      aria-hidden="true"
                                      class="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--lamp-run)]"
                                    ></span>
                                  {/if}
                                  <span class="min-w-0 truncate">{group.provider}</span>
                                </span>
                                <span class="shrink-0 tabular-nums text-[#787872]">
                                  {group.models.length}
                                </span>
                              </div>
                            {/if}
                            {#each group.models as model (model.id)}
                              {@render modelRow(model)}
                            {/each}
                          </div>
                        {/each}
                      </div>
                    {:else}
                      <div class="flex flex-col gap-0.5">
                        {#each filteredModels as model (model.id)}
                          {@render modelRow(model)}
                        {/each}
                      </div>
                    {/if}
                  </div>
                {/if}
              {:else if mode === "session" && !activeCapability}
                <div class="flex flex-col gap-2 rounded-[0.4375rem] bg-[#1d1d1d] px-2.5 py-2 text-[0.75rem] leading-snug text-[#cccccc] break-words [overflow-wrap:anywhere]">
                  <div>Каталог моделей недоступен на этом узле.</div>
                  {#if modelId}
                    <div class="text-[#eeeeee]">
                      Сохранено: {modelId}{thinkingLevel ? ` · ${thinkingLevel}` : ""}{serviceTier ? ` · ${formatServiceTierLabel(serviceTier)}` : ""}
                    </div>
                  {/if}
                  {#if onRefreshCapabilities}
                    <div>
                      <button
                        type="button"
                        data-testid="composer-model-refresh"
                        disabled={refreshingCapabilities}
                        onclick={() => {
                          lastAutoRefreshMs = Date.now();
                          void onRefreshCapabilities({ refresh: true });
                        }}
                        class="inline-flex items-center gap-1.5 rounded-[0.4375rem] border border-[#3a3b36] bg-[#252622] px-2.5 py-1 text-[0.71875rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#30312d] disabled:opacity-45 cursor-pointer {isPhone
                          ? 'min-h-[44px] px-3 text-xs'
                          : ''}"
                      >
                        <Icon
                          name="refresh-cw"
                          size={12}
                          class={refreshingCapabilities ? "animate-spin" : ""}
                        />
                        <span>{refreshingCapabilities ? "Обновление…" : "Обновить список"}</span>
                      </button>
                    </div>
                  {/if}
                </div>
              {/if}
            </section>

            {#if showRightColumn}
              <div class="flex min-h-0 flex-col border-l border-[#303030]">
                {#if showDepthColumn}
                  <section
                    aria-label="Глубина"
                    class="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain p-[0.4375rem]"
                  >
                    <div class="mb-1 h-[1.9375rem] shrink-0 px-2 py-[0.375rem] text-[0.8125rem] font-normal tracking-[0.52px] text-[#b7b7b7]">
                      Глубина
                    </div>
                    <div class="flex flex-col gap-0.5">
                      {#each thinkingLevels as level (level)}
                        {@const active = level === thinkingLevel}
                        {@const attempted =
                          thinkingIssue?.attemptedValue === level && !active}
                        {@const attemptedUncertain = thinkingIssue?.uncertain ?? false}
                        <button
                          type="button"
                          aria-pressed={active}
                          disabled={disabled || thinkingSaving}
                          onclick={() => void handleThinkingClick(level)}
                          class="flex w-full items-center justify-between gap-[0.3125rem] rounded-[0.4375rem] border-0 px-[0.5625rem] py-[0.375rem] text-left text-[0.84375rem] leading-[1.1875rem] font-normal transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] disabled:opacity-45 {isPhone
                            ? 'min-h-[44px]'
                            : 'min-h-[2.0625rem]'} {active
                            ? 'bg-[#252525] text-white'
                            : attempted
                              ? attemptedUncertain
                                ? 'border border-status-uncertain/45 bg-status-uncertain-soft/35 text-[#e5e5e5]'
                                : 'border border-status-danger/45 bg-status-danger-soft/40 text-[#e5e5e5]'
                              : 'bg-transparent text-[#e5e5e5] hover:bg-[#303030]'}"
                        >
                          <span>{level}</span>
                          {#if active}
                            <Icon name="check" size={15} class="shrink-0 text-[#eaeaea]" />
                          {/if}
                        </button>
                      {/each}
                    </div>
                  </section>
                {/if}

                {#if showSpeedSection}
                  <section
                    aria-label="Скорость"
                    data-testid="composer-speed-section"
                    class="mt-auto shrink-0 {showDepthColumn ? 'border-t border-[#303030]' : ''} p-[0.4375rem]"
                  >
                    <div class="mb-1.5 flex items-baseline justify-between gap-1.5 px-1">
                      <span class="text-[0.75rem] font-normal tracking-[0.52px] text-[#b7b7b7]">
                        Скорость
                      </span>
                      {#if activeServiceTierName}
                        <span
                          data-testid="composer-speed-active-label"
                          class="truncate text-[0.75rem] font-medium {isActiveSpeedElevated
                            ? 'text-[#e3a33b]'
                            : 'text-[#ecebe6]'}"
                        >
                          {activeServiceTierName}
                        </span>
                      {/if}
                    </div>
                    <SegmentedControl
                      options={serviceTierSegmentedOptions}
                      value={serviceTier}
                      ariaLabel="Скорость"
                      layout="equal"
                      maxColumns={3}
                      disabled={disabled || serviceTierSaving}
                      {isPhone}
                      attemptedValue={serviceTierIssue?.attemptedValue ?? null}
                      attemptedUncertain={serviceTierIssue?.uncertain ?? false}
                      onChange={(tierId) => void handleServiceTierClick(tierId)}
                    >
                      {#snippet optionContent(opt, idx)}
                        {@const iconKind = speedIconKind(opt.value, idx)}
                        {#if iconKind === "standard"}
                          <Icon name="gauge" size={14} />
                        {:else if iconKind === "fast"}
                          <Icon name="zap" size={14} />
                        {:else}
                          <svg
                            aria-hidden="true"
                            focusable="false"
                            width="15"
                            height="15"
                            viewBox="0 0 24 24"
                            fill="none"
                            stroke="currentColor"
                            stroke-width="1.8"
                            stroke-linecap="round"
                            stroke-linejoin="round"
                            class="shrink-0"
                          >
                            <path d="M9.5 3 2.5 13h6l-.8 8 7-10h-6l.8-8z" />
                            <path d="M17.5 3 12 11h4.5l-.6 6 5.6-8H17l.5-6z" />
                          </svg>
                        {/if}
                      {/snippet}
                    </SegmentedControl>
                  </section>
                {/if}
              </div>
            {/if}
          </div>

          {#if hasRuntimeSection && runtimeComparison && restartAvailability && onRequestApplyRestart}
            <div class="shrink-0 border-t border-[#303030] bg-[#151515] p-[0.4375rem] [&>[data-testid=session-runtime-settings-section]]:mt-0 [&>[data-testid=session-runtime-settings-section]]:border-t-0 [&>[data-testid=session-runtime-settings-section]]:pt-0">
              <SessionRuntimeSettingsSection
                comparison={runtimeComparison}
                {restartAvailability}
                {isPhone}
                onRequestApplyRestart={() => {
                  skipCloseFocusRestore = true;
                  open = false;
                  onRequestApplyRestart(triggerEl);
                }}
              />
            </div>
          {/if}
              </div>
            </div>
          {/snippet}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  </Tooltip>
{/if}

<style>
  .model-picker-grid[data-phone="false"][data-has-rail="true"][data-has-providers="false"][data-has-depth="true"] {
    grid-template-columns: 3.25rem minmax(0, 1.55fr) minmax(7rem, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="true"][data-has-providers="false"][data-has-depth="false"] {
    grid-template-columns: 3.25rem minmax(0, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="false"][data-has-providers="false"][data-has-depth="true"] {
    grid-template-columns: minmax(0, 1.55fr) minmax(7rem, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="false"][data-has-providers="false"][data-has-depth="false"] {
    grid-template-columns: minmax(0, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="true"][data-has-providers="true"][data-has-depth="true"] {
    grid-template-columns: 3.25rem 10.5rem minmax(0, 1.55fr) minmax(7rem, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="true"][data-has-providers="true"][data-has-depth="false"] {
    grid-template-columns: 3.25rem 10.5rem minmax(0, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="false"][data-has-providers="true"][data-has-depth="true"] {
    grid-template-columns: 10.5rem minmax(0, 1.55fr) minmax(7rem, 1fr);
  }

  .model-picker-grid[data-phone="false"][data-has-rail="false"][data-has-providers="true"][data-has-depth="false"] {
    grid-template-columns: 10.5rem minmax(0, 1fr);
  }

  .model-picker-grid[data-phone="true"][data-has-depth="true"] {
    grid-template-columns: minmax(0, 1.25fr) minmax(6.25rem, 1fr);
  }

  .model-picker-grid[data-phone="true"][data-has-depth="false"] {
    grid-template-columns: minmax(0, 1fr);
  }

  .model-picker-grid[data-phone="true"] > .model-picker-rail {
    grid-column: 1 / -1;
    flex-direction: row;
    flex-wrap: wrap;
    border-right: 0;
    border-bottom: 1px solid #303030;
  }

  @media (max-width: 620px) {
    .model-picker-grid[data-phone][data-has-rail][data-has-providers][data-has-depth="true"] {
      grid-template-columns: minmax(0, 1.25fr) minmax(6.25rem, 1fr);
    }

    .model-picker-grid[data-phone][data-has-rail][data-has-providers][data-has-depth="false"] {
      grid-template-columns: minmax(0, 1fr);
    }

    .model-picker-grid > .model-picker-rail {
      grid-column: 1 / -1;
      flex-direction: row;
      flex-wrap: wrap;
      border-right: 0;
      border-bottom: 1px solid #303030;
    }

    .model-picker-grid > .model-picker-providers {
      grid-column: 1 / -1;
      max-height: 8.5rem;
      border-right: 0;
      border-bottom: 1px solid #303030;
    }
  }
</style>
