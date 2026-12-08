<script lang="ts">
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
    isPhone = false,
    onChange,
  }: Props = $props();

  let triggerEl = $state<HTMLButtonElement | null>(null);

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
            class="inline-flex items-center justify-center rounded-lg text-[14px] leading-[20.3px] transition-colors hover:bg-bg-hover data-[state=open]:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'h-11 w-11 shrink-0 p-0'
              : 'h-8 min-w-0 max-w-[200px] gap-1.5 px-2'} {isElevated || metadataChanged || needsExplicitChoice || (canClear && valueUnavailable)
              ? 'text-status-warning hover:text-status-warning'
              : 'text-text-secondary hover:text-text-primary'}"
          >
            <Icon name={iconName} size={isPhone ? 16 : 14} class="shrink-0" />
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
          class="z-[var(--zavod-z-menu)] flex w-[min(296px,calc(100vw-16px))] max-h-[min(320px,var(--bits-popover-content-available-height,calc(100dvh-24px)))] flex-col overflow-hidden rounded-xl border border-white/10 bg-[#141413] shadow-2xl focus:outline-none"
        >
          <div class="shrink-0 px-3 pt-2 pb-1 text-[11px] font-medium text-text-muted">
            Режим доступа
          </div>

          <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-1.5 pb-1.5">
            {#if savedText}
              <div
                data-testid="composer-access-saved-note"
                class="mx-1 mb-1.5 rounded-md border border-border-subtle bg-bg-surface px-2 py-1.5 text-[11px] leading-snug text-text-secondary whitespace-pre-wrap [overflow-wrap:anywhere]"
              >{savedText}</div>
            {/if}

            {#if valueUnavailable && value}
              <div
                role="alert"
                class="mx-1 mb-1.5 space-y-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[11px] leading-snug text-status-warning [overflow-wrap:anywhere]"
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
                    class="inline-flex max-w-full items-center rounded-md border border-status-warning/45 bg-bg-elevated px-2 py-1 text-left text-[11px] font-medium text-status-warning transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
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
                class="mx-1 mb-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[11px] leading-snug text-status-warning whitespace-pre-wrap [overflow-wrap:anywhere]"
              >{`Сведения о режиме «${value}» изменились. Выберите режим ниже, чтобы подтвердить выбор.`}</div>
            {:else if needsExplicitChoice}
              <div
                data-testid="composer-access-required-note"
                class="mx-1 mb-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[11px] leading-snug text-status-warning [overflow-wrap:anywhere]"
              >
                Выберите режим доступа перед отправкой.
              </div>
            {/if}

            <div class="space-y-0.5">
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
                  class="flex w-full min-w-0 items-start gap-2 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
                    ? 'min-h-[44px] py-2'
                    : ''} {active
                    ? 'bg-bg-active'
                    : attempted
                      ? failedAttemptUncertain
                        ? 'border border-status-uncertain/40 bg-status-uncertain-soft/35'
                        : 'border border-status-danger/35 bg-status-danger-soft/40'
                      : ''}"
                >
                  <Icon
                    name={meta.icon}
                    size={14}
                    class="mt-0.5 shrink-0 {meta.elevated
                      ? 'text-status-warning'
                      : 'text-text-secondary'}"
                  />
                  <span class="min-w-0 flex-1">
                    <span class="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
                      <span
                        class="min-w-0 max-w-full whitespace-pre-wrap [overflow-wrap:anywhere] text-[13px] leading-[18px] font-medium {meta.elevated
                          ? 'text-status-warning'
                          : 'text-text-primary'}"
                      >{modeDisplayLabel}</span>
                      {#if attempted}
                        <span
                          class="shrink-0 text-[10px] leading-[14px] {failedAttemptUncertain
                            ? 'text-status-uncertain'
                            : 'text-status-danger'}"
                        >{failedAttemptUncertain ? "исход неизвестен" : "отклонено"}</span>
                      {/if}
                    </span>
                    <span class="block min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere] text-[11px] leading-[15px] text-text-secondary">{meta.description}</span>
                  </span>
                  {#if active}
                    <Icon name="check" size={14} class="mt-0.5 shrink-0 text-accent" />
                  {/if}
                </button>
              {/each}
            </div>
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  </Tooltip>
{/if}
