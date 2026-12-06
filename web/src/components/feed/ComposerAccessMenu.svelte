<script lang="ts">
  import { Popover } from "bits-ui";
  import { isElevatedPermissionMode } from "../../lib/firstSendState.js";
  import {
    describePermissionMode,
    formatPermissionModeLabel,
  } from "../../lib/firstSendTarget.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    modes: readonly string[];
    value: string | null;
    disabled?: boolean;
    disabledReason?: string;
    saving?: boolean;
    error?: string | null;
    isPhone?: boolean;
    closeKey?: string;
    onSelect: (mode: string) => void;
  }

  let {
    modes,
    value,
    disabled = false,
    disabledReason,
    saving = false,
    error = null,
    isPhone = false,
    closeKey = "",
    onSelect,
  }: Props = $props();

  let open = $state(false);
  let lastCloseKey = $state("");

  $effect(() => {
    if (closeKey !== lastCloseKey) {
      lastCloseKey = closeKey;
      open = false;
    }
  });

  const isElevated = $derived(value !== null && isElevatedPermissionMode(value));
  const label = $derived(value ? formatPermissionModeLabel(value) : "Доступ");
  const isDisabled = $derived(disabled || saving || modes.length === 0);
  const effectiveDisabledReason = $derived(
    disabledReason ??
      (saving
        ? "Сохранение режима доступа..."
        : modes.length === 0
          ? "Режимы доступа недоступны"
          : undefined),
  );
  const iconName = $derived<"shield-off" | "shield-check" | "pencil-line">(
    isElevated
      ? "shield-off"
      : value && /read[-_]?only|plan|ask|inspect/i.test(value)
        ? "shield-check"
        : "pencil-line",
  );

  function handleSelect(mode: string): void {
    open = false;
    if (mode !== value) {
      onSelect(mode);
    }
  }
</script>

{#if modes.length > 0 || value}
  <Tooltip
    text="Режим доступа"
    detail={error ?? effectiveDisabledReason}
    disabled={open || (!effectiveDisabledReason && !error)}
    placement="top"
  >
    <Popover.Root bind:open>
      <Popover.Trigger disabled={isDisabled}>
        {#snippet child({ props })}
          <button
            {...props}
            type="button"
            disabled={isDisabled}
            data-testid="composer-access"
            aria-label="Режим доступа: {label}"
            class="inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-lg px-2 text-[14px] leading-[20.3px] transition-colors hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px] py-2'
              : 'h-8'} {isElevated
              ? 'text-status-warning hover:text-status-warning'
              : 'text-text-secondary hover:text-text-primary'}"
          >
            <Icon name={iconName} size={14} class="shrink-0" />
            <span class="truncate">{label}</span>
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
          data-testid="composer-access-menu"
          style="z-index: var(--zavod-z-menu);"
          class="z-[var(--zavod-z-menu)] w-[min(280px,calc(100vw-24px))] max-h-[min(320px,60dvh)] overflow-y-auto rounded-xl border border-border-default bg-bg-elevated p-1.5 shadow-xl focus:outline-none"
        >
          <div class="px-2 py-1 text-[11px] font-medium text-text-muted">
            Режим доступа
          </div>
          {#if error}
            <div
              role="alert"
              class="mx-1.5 mb-1.5 rounded-md border border-status-danger/35 bg-status-danger-soft px-2 py-1 text-[11px] leading-snug text-status-danger"
            >
              {error}
            </div>
          {/if}
          <div class="space-y-0.5">
            {#each modes as mode (mode)}
              {@const elevated = isElevatedPermissionMode(mode)}
              {@const active = mode === value}
              <button
                type="button"
                onclick={() => handleSelect(mode)}
                class="flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-bg-hover cursor-pointer {active
                  ? 'bg-bg-active'
                  : ''}"
              >
                <Icon
                  name={elevated ? "shield-off" : "shield-check"}
                  size={14}
                  class="mt-0.5 shrink-0 {elevated ? 'text-status-warning' : 'text-text-secondary'}"
                />
                <span class="min-w-0 flex-1">
                  <span
                    class="block text-[13px] leading-[18px] font-medium {elevated
                      ? 'text-status-warning'
                      : 'text-text-primary'}"
                  >
                    {formatPermissionModeLabel(mode)}
                  </span>
                  <span class="block text-[11px] leading-[15px] text-text-muted">
                    {describePermissionMode(mode)}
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
