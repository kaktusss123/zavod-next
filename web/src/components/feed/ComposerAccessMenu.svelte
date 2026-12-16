<script lang="ts">
  import { untrack } from "svelte";
  import { Popover } from "bits-ui";
  import {
    EMPTY_PARAM_FIELD_STATE,
    type ParamFieldState,
  } from "../../lib/composerSessionParams.svelte.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    getPermissionModeMeta,
    type PermissionModeKindsMap,
  } from "../../lib/permissionModes.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    open?: boolean;
    modes: readonly string[];
    permissionModeKinds?: PermissionModeKindsMap;
    value: string | null;
    hasCapability?: boolean;
    metadataChanged?: boolean;
    requireSelection?: boolean;
    disabled?: boolean;
    disabledReason?: string;
    fieldState?: ParamFieldState;
    canClear?: boolean;
    refreshingCapabilities?: boolean;
    onRefreshCapabilities?: (options?: { readonly refresh?: boolean }) => void | Promise<void>;
    isPhone?: boolean;
    onChange: (mode: string | null) => void | Promise<boolean>;
  }

  let {
    open = $bindable(false),
    modes,
    permissionModeKinds,
    value,
    hasCapability = true,
    metadataChanged = false,
    requireSelection = false,
    disabled = false,
    disabledReason,
    fieldState = EMPTY_PARAM_FIELD_STATE,
    canClear = false,
    refreshingCapabilities = false,
    onRefreshCapabilities,
    isPhone = false,
    onChange,
  }: Props = $props();

  let triggerEl = $state<HTMLButtonElement | null>(null);
  const AUTO_REFRESH_COOLDOWN_MS = 20_000;
  let lastAutoRefreshMs = 0;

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

  const saving = $derived(fieldState.pending !== null);
  const issue = $derived(fieldState.issue);
  const savedText = $derived(
    fieldState.saved && fieldState.saved.value === value
      ? `Режим доступа «${getPermissionModeMeta(fieldState.saved.value, permissionModeKinds).label}» сохранён в настройках сессии.`
      : null,
  );
  const errorSummary = $derived(issue?.message ?? null);
  const failedAttemptValue = $derived(issue?.attemptedValue ?? null);
  const failedAttemptUncertain = $derived(issue?.uncertain ?? false);
  const activeMeta = $derived(
    value ? getPermissionModeMeta(value, permissionModeKinds) : null,
  );
  const isElevated = $derived(Boolean(activeMeta?.elevated));
  const isWarmAccent = $derived(Boolean(activeMeta?.warmAccent));
  const valueUnavailable = $derived(
    hasCapability && value !== null && !modes.includes(value),
  );
  const needsExplicitChoice = $derived(
    requireSelection && hasCapability && modes.length > 0 && value === null,
  );
  const canClearUnavailable = $derived(
    valueUnavailable && modes.length === 0 && canClear,
  );
  function formatFallbackPermissionLabel(
    rawMode: string,
    metaLabel: string,
  ): string {
    if (metaLabel !== rawMode) return metaLabel;
    const normalized = rawMode.trim().toLowerCase();
    if (
      normalized === "workspace" ||
      normalized === "workspace-write" ||
      normalized === "workspace_write"
    ) {
      return "Workspace Write";
    }
    if (normalized === "default") {
      return "По умолчанию";
    }
    return metaLabel;
  }

  const label = $derived(
    activeMeta && value
      ? formatFallbackPermissionLabel(value, activeMeta.label)
      : needsExplicitChoice
        ? "Выбрать доступ"
        : "Доступ",
  );
  const isDisabled = $derived(
    disabled || saving || (modes.length === 0 && !canClearUnavailable),
  );
  const effectiveDisabledReason = $derived(
    disabledReason ??
      (saving
        ? "Сохранение режима доступа…"
        : modes.length === 0 && !canClearUnavailable
          ? "Режимы доступа недоступны"
          : undefined),
  );
  const iconName = $derived(activeMeta ? activeMeta.icon : "shield");

  async function handleSelect(mode: string): Promise<void> {
    if (mode === value && !metadataChanged) {
      open = false;
      return;
    }
    const res = await onChange(mode);
    if (res !== false) {
      open = false;
    }
  }

  function handleClear(): void {
    if (!canClear || disabled || saving) return;
    void onChange(null);
    open = false;
  }
</script>

{#if modes.length > 0 || value}
  <Tooltip
    text="Режим доступа"
    detail={errorSummary ??
      (disabled && effectiveDisabledReason
        ? effectiveDisabledReason
        : valueUnavailable
          ? `Выбранный режим «${value}» больше недоступен на этой машине`
          : metadataChanged && value
            ? `Сведения о режиме «${value}» изменились. Подтвердите выбор.`
            : needsExplicitChoice
              ? "Выберите режим доступа перед отправкой."
              : effectiveDisabledReason)}
    disabled={open ||
      (!effectiveDisabledReason &&
        !errorSummary &&
        !valueUnavailable &&
        !metadataChanged &&
        !needsExplicitChoice)}
    placement="top"
    class={isPhone ? undefined : "min-w-0 max-w-full"}
  >
    <Popover.Root bind:open>
      <Popover.Trigger disabled={isDisabled}>
        {#snippet child({ props })}
          <button
            {...props}
            bind:this={triggerEl}
            type="button"
            disabled={isDisabled}
            data-testid="composer-access"
            data-elevated={isElevated ? "true" : "false"}
            aria-label="Режим доступа: {needsExplicitChoice
              ? 'не выбран'
              : label}{valueUnavailable
              ? ' (недоступен)'
              : metadataChanged
                ? ' (требуется подтверждение)'
                : ''}"
            class="inline-flex items-center justify-center rounded-[0.4375rem] text-[0.8125rem] leading-[1.125rem] font-normal transition-colors hover:bg-[#202020] data-[state=open]:bg-[#202020] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'h-11 w-11 shrink-0 p-0'
              : 'min-h-[2rem] min-w-0 max-w-[12.5rem] gap-[0.3125rem] px-[0.375rem] py-[0.3125rem]'} {isWarmAccent
              ? 'text-[#f3ae75] hover:text-[#f8c498]'
              : metadataChanged || needsExplicitChoice || (canClear && valueUnavailable)
                ? 'text-[#efb17e] hover:text-[#f5c49b]'
                : 'text-[#aaaaaa] hover:text-[#e0e0dc]'}"
          >
            <Icon name={iconName} size={isPhone ? 16 : 15} class="shrink-0" />
            {#if !isPhone}
              <span class="min-w-0 truncate">{label}</span>
            {/if}
            {#if saving}
              <Icon name="loader-circle" size={12} class="shrink-0 animate-spin" />
            {/if}
          </button>
        {/snippet}
      </Popover.Trigger>

      <Popover.Portal>
        <Popover.Content
          side="top"
          align="start"
          sideOffset={8}
          collisionPadding={8}
          avoidCollisions={true}
          sticky="always"
          onCloseAutoFocus={(e) => {
            e.preventDefault();
            restoreFocusWithoutTooltip(triggerEl);
          }}
          data-testid="composer-access-menu"
          style="z-index: var(--zavod-z-menu);"
          class="z-[var(--zavod-z-menu)] flex w-[min(362px,calc(100vw-16px))] max-h-[min(464px,var(--bits-popover-content-available-height,calc(100dvh-24px)))] flex-col overflow-hidden rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-[0.3125rem] text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
        >
          <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain">
            {#if savedText}
              <div
                data-testid="composer-access-saved-note"
                class="mx-1 mb-1.5 rounded-md border border-border-subtle bg-bg-surface px-2 py-1.5 text-[0.6875rem] leading-snug text-text-secondary whitespace-pre-wrap [overflow-wrap:anywhere]"
              >{savedText}</div>
            {/if}

            {#if valueUnavailable && value}
              <div
                role="alert"
                class="mx-1 mb-1.5 space-y-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[0.6875rem] leading-snug text-status-warning [overflow-wrap:anywhere]"
              >
                <div class="whitespace-pre-wrap">{modes.length === 0
                  ? canClearUnavailable
                    ? `Режим «${value}» больше не предлагается узлом. Снимите выбор, чтобы использовать политику среды.`
                    : `Режим «${value}» больше не предлагается узлом.`
                  : `Режим «${value}» больше недоступен. Выберите вариант ниже.`}</div>
                {#if canClearUnavailable}
                  <button
                    type="button"
                    data-testid="composer-access-clear"
                    disabled={disabled || saving}
                    onclick={handleClear}
                    class="inline-flex max-w-full items-center rounded-md border border-status-warning/45 bg-bg-elevated px-2 py-1 text-left text-[0.6875rem] font-medium text-status-warning transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
                      ? 'min-h-[44px] px-3 text-xs'
                      : ''}"
                  >
                    Снять выбор (политика среды)
                  </button>
                {/if}
              </div>
            {:else if metadataChanged && value}
              <div
                role="alert"
                data-testid="composer-access-metadata-changed"
                class="mx-1 mb-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[0.6875rem] leading-snug text-status-warning whitespace-pre-wrap [overflow-wrap:anywhere]"
              >{`Сведения о режиме «${value}» изменились. Выберите режим ниже, чтобы подтвердить выбор.`}</div>
            {:else if needsExplicitChoice}
              <div
                data-testid="composer-access-required-note"
                class="mx-1 mb-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[0.6875rem] leading-snug text-status-warning [overflow-wrap:anywhere]"
              >
                Выберите режим доступа перед отправкой.
              </div>
            {/if}

            <div role="group" aria-label="Режим доступа" class="grid gap-[2px]">
              {#each modes as mode (mode)}
                {@const meta = getPermissionModeMeta(mode, permissionModeKinds)}
                {@const modeDisplayLabel = formatFallbackPermissionLabel(mode, meta.label)}
                {@const active = mode === value && !metadataChanged}
                {@const attempted = mode === failedAttemptValue && mode !== value}
                <button
                  type="button"
                  aria-pressed={active}
                  disabled={disabled || saving}
                  data-permission-mode={mode}
                  data-elevated={meta.elevated ? "true" : "false"}
                  onclick={() => void handleSelect(mode)}
                  class="flex w-full min-w-0 items-start gap-[0.625rem] rounded-[0.5rem] px-[0.6875rem] py-[0.5625rem] text-left transition-colors hover:bg-[#303030] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] disabled:opacity-45 cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : ''} {active
                    ? 'bg-[#252525]'
                    : attempted
                      ? failedAttemptUncertain
                        ? 'border border-status-uncertain/40 bg-status-uncertain-soft/35'
                        : 'border border-status-danger/35 bg-status-danger-soft/40'
                      : 'bg-transparent'}"
                >
                  <Icon
                    name={meta.icon}
                    size={15}
                    class="mt-[2px] shrink-0 {meta.warmAccent
                      ? 'text-[#efb17e]'
                      : 'text-[#d8d8d8]'}"
                  />
                  <span class="min-w-0 flex-1">
                    <span class="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
                      <span
                        class="min-w-0 max-w-full whitespace-pre-wrap [overflow-wrap:anywhere] text-[0.875rem] leading-[1.1875rem] font-medium {meta.warmAccent
                          ? 'text-[#efb17e]'
                          : 'text-[#f0f0f0]'}"
                      >{modeDisplayLabel}</span>
                      {#if attempted}
                        <span
                          class="shrink-0 text-[0.625rem] leading-[0.875rem] {failedAttemptUncertain
                            ? 'text-status-uncertain'
                            : 'text-status-danger'}"
                        >{failedAttemptUncertain ? "исход неизвестен" : "отклонено"}</span>
                      {/if}
                    </span>
                    <span class="mt-[3px] block min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere] text-[0.78125rem] leading-[1.4] font-normal text-[#adadad]">{meta.description}</span>
                  </span>
                  {#if active}
                    <Icon name="check" size={15} class="mt-[2px] shrink-0 text-[#eaeaea]" />
                  {/if}
                </button>
              {/each}
            </div>
          </div>
          {#if onRefreshCapabilities}
            <div class="mt-1 flex shrink-0 items-center justify-between gap-2 border-t border-[#2a2a2a] px-1 pt-1">
              <span class="text-[0.6875rem] text-[#8e8e88]">Режимы доступа узла</span>
              <button
                type="button"
                data-testid="composer-access-refresh"
                disabled={refreshingCapabilities}
                aria-label={refreshingCapabilities ? "Обновление режимов доступа…" : "Обновить режимы доступа"}
                onclick={() => {
                  lastAutoRefreshMs = Date.now();
                  void onRefreshCapabilities({ refresh: true });
                }}
                class="inline-flex items-center gap-1 rounded-[0.4375rem] px-2 py-1 text-[0.71875rem] font-medium text-[#cccccc] transition-colors hover:bg-[#2a2a2a] hover:text-white disabled:opacity-45 cursor-pointer {isPhone
                  ? 'min-h-[44px] px-3 text-xs'
                  : ''}"
              >
                <Icon
                  name="refresh-cw"
                  size={12}
                  class={refreshingCapabilities ? "animate-spin" : ""}
                />
                <span>{refreshingCapabilities ? "Обновление…" : "Обновить"}</span>
              </button>
            </div>
          {/if}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  </Tooltip>
{/if}
