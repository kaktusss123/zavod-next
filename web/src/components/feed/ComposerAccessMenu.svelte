<script lang="ts">
  import { Popover } from "bits-ui";
  import { getPermissionModeMeta } from "../../lib/firstSendTarget.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    open?: boolean;
    modes: readonly string[];
    value: string | null;
    disabled?: boolean;
    disabledReason?: string;
    saving?: boolean;
    errorSummary?: string | null;
    failedAttemptValue?: string | null;
    failedAttemptUncertain?: boolean;
    isPhone?: boolean;
    closeKey?: string;
    onSelect: (mode: string) => void | Promise<boolean>;
  }

  let {
    open = $bindable(false),
    modes,
    value,
    disabled = false,
    disabledReason,
    saving = false,
    errorSummary = null,
    failedAttemptValue = null,
    failedAttemptUncertain = false,
    isPhone = false,
    closeKey = "",
    onSelect,
  }: Props = $props();

  let triggerEl = $state<HTMLButtonElement | null>(null);
  let lastCloseKey = $state("");

  $effect(() => {
    if (closeKey !== lastCloseKey) {
      lastCloseKey = closeKey;
      open = false;
    }
  });

  const activeMeta = $derived(value ? getPermissionModeMeta(value) : null);
  const isElevated = $derived(Boolean(activeMeta?.elevated));
  const valueUnavailable = $derived(
    value !== null && modes.length > 0 && !modes.includes(value),
  );
  const label = $derived(activeMeta ? activeMeta.label : "Доступ");
  const isDisabled = $derived(disabled || saving || modes.length === 0);
  const effectiveDisabledReason = $derived(
    disabledReason ??
      (saving
        ? "Сохранение режима доступа…"
        : modes.length === 0
          ? "Режимы доступа недоступны"
          : undefined),
  );
  const iconName = $derived(activeMeta ? activeMeta.icon : "shield");

  async function handleSelect(mode: string): Promise<void> {
    if (mode === value) {
      open = false;
      return;
    }
    const res = await onSelect(mode);
    if (res !== false) {
      open = false;
    }
  }
</script>

{#if modes.length > 0 || value}
  <Tooltip
    text="Режим доступа"
    detail={errorSummary ??
      (valueUnavailable
        ? `Выбранный режим «${value}» больше недоступен на этой машине`
        : effectiveDisabledReason)}
    disabled={open || (!effectiveDisabledReason && !errorSummary && !valueUnavailable)}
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
            data-testid="composer-access"
            data-elevated={isElevated ? "true" : "false"}
            aria-label="Режим доступа: {label}{valueUnavailable ? ' (недоступен)' : ''}"
            class="inline-flex shrink-0 items-center justify-center rounded-lg text-[14px] leading-[20.3px] transition-colors hover:bg-bg-hover data-[state=open]:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'h-11 w-11 p-0'
              : 'h-8 min-w-0 max-w-full gap-1.5 px-2'} {valueUnavailable
              ? 'text-status-danger hover:text-status-danger'
              : isElevated
                ? 'text-status-warning hover:text-status-warning'
                : 'text-text-secondary hover:text-text-primary'}"
          >
            <Icon name={iconName} size={isPhone ? 16 : 14} class="shrink-0" />
            {#if !isPhone}
              <span class="truncate">{label}</span>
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
          class="z-[var(--zavod-z-menu)] w-[min(296px,calc(100vw-16px))] max-h-[min(320px,calc(100dvh-24px))] overflow-y-auto overscroll-contain rounded-xl border border-border-default bg-bg-elevated p-1.5 shadow-xl focus:outline-none"
        >
          <div class="px-2 py-1 text-[11px] font-medium text-text-muted">
            Режим доступа
          </div>

          {#if valueUnavailable && value}
            <div
              role="alert"
              class="mx-1.5 mb-1.5 rounded-md border border-status-warning/35 bg-status-warning-soft px-2 py-1.5 text-[11px] leading-snug text-status-warning"
            >
              Выбранный режим «{value}» больше не предлагается узлом. Выберите доступный вариант ниже.
            </div>
          {/if}

          <div class="space-y-0.5">
            {#each modes as mode (mode)}
              {@const meta = getPermissionModeMeta(mode)}
              {@const active = mode === value}
              {@const attempted = mode === failedAttemptValue && mode !== value}
              <button
                type="button"
                disabled={disabled || saving}
                data-permission-mode={mode}
                data-elevated={meta.elevated ? "true" : "false"}
                onclick={() => void handleSelect(mode)}
                class="flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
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
                  <span class="flex items-center gap-1.5">
                    <span
                      class="block text-[13px] leading-[18px] font-medium {meta.elevated
                        ? 'text-status-warning'
                        : 'text-text-primary'}"
                    >
                      {meta.label}
                    </span>
                    {#if attempted}
                      <span
                        class="shrink-0 text-[10px] {failedAttemptUncertain
                          ? 'text-status-uncertain'
                          : 'text-status-danger'}"
                      >
                        {failedAttemptUncertain ? "исход неизвестен" : "отклонено"}
                      </span>
                    {/if}
                  </span>
                  <span class="block text-[11px] leading-[15px] text-text-muted">
                    {meta.description}
                  </span>
                </span>
                {#if active}
                  <Icon name="check" size={14} class="mt-0.5 shrink-0 text-accent" />
                {/if}
              </button>
            {/each}
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  </Tooltip>
{/if}
