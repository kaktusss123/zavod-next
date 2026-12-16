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
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { ProcessRestartAvailability } from "../../lib/queuePresentation.js";
  import type { SessionLaunchComparison } from "../../lib/sessionRuntimeSettings.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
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
  let skipCloseFocusRestore = false;
  let modelSearch = $state("");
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
  const modelSavedText = $derived.by(() => {
    const saved = modelState.saved;
    if (!saved || saved.value !== modelId) return null;
    const name = models.find((m) => m.id === saved.value)?.displayName ?? saved.value;
    return `Модель «${name}» сохранена в настройках сессии.`;
  });
  const thinkingSavedText = $derived(
    thinkingState.saved && thinkingState.saved.value === thinkingLevel
      ? `Глубина «${thinkingState.saved.value}» сохранена в настройках сессии.`
      : null,
  );
  const serviceTierSavedText = $derived.by(() => {
    const saved = serviceTierState.saved;
    if (!saved || saved.value !== serviceTier) return null;
    const label = formatServiceTierLabel(
      saved.value,
      selectedModel ?? fallbackModel,
      activeCapability,
    );
    return `Скорость «${label}» сохранена в настройках сессии.`;
  });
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
    mode === "draft" &&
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
    mode === "draft" && capabilitiesList.length > 0,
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
  const filteredModels = $derived.by(() => {
    const needle = modelSearch.trim().toLowerCase();
    if (!needle) return models;
    return models.filter(
      (m) =>
        m.displayName.toLowerCase().includes(needle) ||
        m.id.toLowerCase().includes(needle),
    );
  });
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
    }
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
      modelLabel,
      thinkingLevel ?? "",
      activeSpeedBadge ?? "",
      hasConflict ? "требуется выбор доступного варианта" : "",
    ]
      .filter(Boolean)
      .join(": "),
  );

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

  function handleSpeedKeydown(event: KeyboardEvent, currentIdx: number): void {
    const count = serviceTierOptions.length;
    if (count === 0) return;
    let nextIdx: number | null = null;
    if (event.key === "ArrowRight" || event.key === "ArrowDown") {
      nextIdx = (currentIdx + 1) % count;
    } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
      nextIdx = (currentIdx - 1 + count) % count;
    } else if (event.key === "Home") {
      nextIdx = 0;
    } else if (event.key === "End") {
      nextIdx = count - 1;
    }
    if (nextIdx === null) return;
    event.preventDefault();
    const target = serviceTierOptions[nextIdx];
    if (!target) return;
    void handleServiceTierClick(target.id);
    const group = (event.currentTarget as HTMLElement | null)?.closest('[role="radiogroup"]');
    const radios = group?.querySelectorAll<HTMLButtonElement>('[role="radio"]');
    radios?.[nextIdx]?.focus();
  }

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

  function mergeFloatingStyle(style: unknown, zIndex: string): string {
    const base = typeof style === "string" ? style.trim() : "";
    if (!base) return `z-index: ${zIndex};`;
    return base.endsWith(";")
      ? `${base} z-index: ${zIndex};`
      : `${base}; z-index: ${zIndex};`;
  }
</script>

{#if activeCapability || harness || capabilitiesList.length > 0}
  <Tooltip
    text="Среда, модель и рассуждение"
    detail={errorSummary ?? notice ??
      (disabled && effectiveDisabledReason
        ? effectiveDisabledReason
        : hasConflict
          ? "Выбранная модель или глубина больше недоступны на этой машине"
          : effectiveDisabledReason)}
    disabled={open || (!effectiveDisabledReason && !errorSummary && !hasConflict)}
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
                {#if thinkingLevel || activeSpeedBadge}
                  <span class="flex max-w-full items-center gap-1 truncate text-[0.6875rem] font-normal">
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
                class="flex {showExecutorRail
                  ? 'w-[min(27.625rem,calc(100vw-16px))]'
                  : 'w-[min(23.25rem,calc(100vw-16px))]'} max-h-[min(26.25rem,var(--bits-popover-content-available-height,calc(100dvh-24px)),70vh)] flex-col overflow-hidden rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-0 text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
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

            <section
              aria-label="Модель"
              class="flex min-h-0 flex-col overflow-y-auto overscroll-contain p-[0.4375rem]"
            >
              {#if notice}
                <div role="status" class="px-2.5 py-2 text-xs leading-snug text-[#efb17e]">{notice}</div>
              {/if}
              {#if activeCapability && (models.length > 0 || !modelUnavailable)}
                {#if modelSavedText}
                  <div
                    data-testid="composer-model-saved-note"
                    class="mb-1.5 rounded-[0.4375rem] border border-[#303030] bg-[#1d1d1d] px-2.5 py-1.5 text-[0.75rem] leading-snug text-[#cccccc]"
                  >
                    {modelSavedText}
                  </div>
                {/if}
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
                      placeholder="Поиск моделей"
                      aria-label="Поиск моделей"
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
                  {#if filteredModels.length === 0}
                    <div
                      data-testid="composer-model-empty"
                      class="px-2 py-2 text-[0.78125rem] text-[#999999]"
                    >
                      Модель не найдена
                    </div>
                  {:else}
                    <div class="flex flex-col gap-0.5">
                      {#each filteredModels as model (model.id)}
                        {@const active = model.id === modelId}
                        {@const attempted =
                          modelIssue?.attemptedValue === model.id && !active}
                        {@const attemptedUncertain = modelIssue?.uncertain ?? false}
                        <button
                          type="button"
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
                      {/each}
                    </div>
                  {/if}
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
                    {#if thinkingSavedText}
                      <div
                        data-testid="composer-thinking-saved-note"
                        class="mb-1.5 rounded-[0.4375rem] border border-[#303030] bg-[#1d1d1d] px-2.5 py-1.5 text-[0.75rem] leading-snug text-[#cccccc]"
                      >
                        {thinkingSavedText}
                      </div>
                    {/if}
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
                    {#if serviceTierSavedText}
                      <div
                        data-testid="composer-speed-saved-note"
                        class="mb-1.5 rounded-[0.4375rem] border border-[#303030] bg-[#1d1d1d] px-2 py-1 text-[0.71875rem] leading-snug text-[#cccccc]"
                      >
                        {serviceTierSavedText}
                      </div>
                    {/if}
                    <div
                      role="radiogroup"
                      aria-label="Скорость"
                      class="grid gap-[2px] rounded-[0.5rem] border border-[rgba(240,236,224,0.13)] bg-[#101010] p-[2px]"
                      style:grid-template-columns={`repeat(${Math.min(serviceTierOptions.length, 3)}, minmax(0, 1fr))`}
                    >
                      {#each serviceTierOptions as tier, idx (tier.id)}
                        {@const active = tier.id === serviceTier}
                        {@const elevated = tier.id !== STANDARD_SERVICE_TIER_ID}
                        {@const iconKind = speedIconKind(tier.id, idx)}
                        {@const attempted =
                          serviceTierIssue?.attemptedValue === tier.id && !active}
                        {@const attemptedUncertain = serviceTierIssue?.uncertain ?? false}
                        {@const focusable =
                          active || (!activeServiceTierOption && idx === 0)}
                        <Tooltip
                          text={tier.name}
                          detail={tier.description}
                          placement="top"
                          class="block min-w-0"
                        >
                          <button
                            type="button"
                            role="radio"
                            aria-checked={active}
                            tabindex={focusable ? 0 : -1}
                            data-testid="composer-speed-option"
                            data-service-tier={tier.id}
                            aria-label={tier.description
                              ? `${tier.name} — ${tier.description}`
                              : tier.name}
                            disabled={disabled || serviceTierSaving}
                            onclick={() => void handleServiceTierClick(tier.id)}
                            onkeydown={(e) => handleSpeedKeydown(e, idx)}
                            class="inline-flex w-full items-center justify-center rounded-[0.375rem] border transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 {isPhone
                              ? 'min-h-[40px]'
                              : 'h-[1.875rem]'} {active
                              ? elevated
                                ? 'border-[rgba(227,163,59,0.42)] bg-[rgba(227,163,59,0.14)] text-[#f3c169]'
                                : 'border-[rgba(240,236,224,0.18)] bg-[#22221f] text-white'
                              : attempted
                                ? attemptedUncertain
                                  ? 'border-status-uncertain/45 bg-status-uncertain-soft/35 text-[#e5e5e5]'
                                  : 'border-status-danger/45 bg-status-danger-soft/40 text-[#e5e5e5]'
                                : 'border-transparent bg-transparent text-[#999992] hover:bg-[rgba(240,236,224,0.05)] hover:text-[#ecebe6]'}"
                          >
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
                          </button>
                        </Tooltip>
                      {/each}
                    </div>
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
  .model-picker-grid[data-has-rail="true"][data-has-depth="true"] {
    grid-template-columns: 3.25rem minmax(0, 1.55fr) minmax(7rem, 1fr);
  }

  .model-picker-grid[data-has-rail="true"][data-has-depth="false"] {
    grid-template-columns: 3.25rem minmax(0, 1fr);
  }

  .model-picker-grid[data-has-rail="false"][data-has-depth="true"] {
    grid-template-columns: minmax(0, 1.55fr) minmax(7rem, 1fr);
  }

  .model-picker-grid[data-has-rail="false"][data-has-depth="false"] {
    grid-template-columns: minmax(0, 1fr);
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
    .model-picker-grid[data-has-rail="true"][data-has-depth="true"],
    .model-picker-grid[data-has-rail="false"][data-has-depth="true"] {
      grid-template-columns: minmax(0, 1.25fr) minmax(6.25rem, 1fr);
    }

    .model-picker-grid[data-has-rail="true"][data-has-depth="false"],
    .model-picker-grid[data-has-rail="false"][data-has-depth="false"] {
      grid-template-columns: minmax(0, 1fr);
    }

    .model-picker-grid > .model-picker-rail {
      grid-column: 1 / -1;
      flex-direction: row;
      flex-wrap: wrap;
      border-right: 0;
      border-bottom: 1px solid #303030;
    }
  }
</style>
