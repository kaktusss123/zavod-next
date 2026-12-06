<script lang="ts">
  import { Popover } from "bits-ui";
  import type { Capabilities } from "../../gen/client.js";
  import { getExecutorAccentClass } from "../../lib/firstSendTarget.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    mode: "draft" | "session";
    capabilitiesList: readonly Capabilities[];
    activeCapability?: Capabilities;
    harness: string | null;
    modelId: string | null;
    thinkingLevel: string | null;
    disabled?: boolean;
    disabledReason?: string;
    saving?: boolean;
    savedNote?: string | null;
    error?: string | null;
    isPhone?: boolean;
    closeKey?: string;
    onSelectHarness?: (harness: string) => void;
    onSelectModel: (modelId: string) => void;
    onSelectThinking: (level: string) => void;
  }

  let {
    mode,
    capabilitiesList,
    activeCapability,
    harness,
    modelId,
    thinkingLevel,
    disabled = false,
    disabledReason,
    saving = false,
    savedNote = null,
    error = null,
    isPhone = false,
    closeKey = "",
    onSelectHarness,
    onSelectModel,
    onSelectThinking,
  }: Props = $props();

  let open = $state(false);
  let lastCloseKey = $state("");

  $effect(() => {
    if (closeKey !== lastCloseKey) {
      lastCloseKey = closeKey;
      open = false;
    }
  });

  const models = $derived(activeCapability?.models ?? []);
  const selectedModel = $derived(
    models.find((m) => m.id === modelId) ?? null,
  );
  const thinkingLevels = $derived<readonly string[]>(
    activeCapability?.supportsThinking && selectedModel?.thinkingLevels
      ? selectedModel.thinkingLevels
      : [],
  );
  const canSwitchHarness = $derived(
    mode === "draft" && capabilitiesList.length > 1 && Boolean(onSelectHarness),
  );
  const hasAnyOptions = $derived(
    canSwitchHarness || models.length > 0 || thinkingLevels.length > 0,
  );
  const isDisabled = $derived(
    disabled || saving || (!hasAnyOptions && !activeCapability),
  );
  const effectiveDisabledReason = $derived(
    disabledReason ??
      (saving
        ? "Сохранение параметров модели..."
        : !activeCapability
          ? "Нет доступных возможностей на выбранной машине"
          : undefined),
  );

  const modelLabel = $derived.by(() => {
    if (selectedModel) return selectedModel.displayName;
    if (modelId) return modelId;
    if (activeCapability && models.length === 0) return "По умолчанию";
    if (harness) return harness;
    return "Модель";
  });

  const executorTint = $derived(getExecutorAccentClass(harness));
  const triggerAriaLabel = $derived(
    [
      "Модель и рассуждение",
      harness ?? "",
      modelLabel,
      thinkingLevel ?? "",
    ]
      .filter(Boolean)
      .join(": "),
  );
</script>

{#if activeCapability || harness || capabilitiesList.length > 0}
  <Tooltip
    text="Среда, модель и рассуждение"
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
            data-testid="composer-model"
            aria-label={triggerAriaLabel}
            class="inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-lg px-2 text-[14px] leading-[20.3px] text-text-primary transition-colors hover:bg-bg-hover data-[state=open]:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px] py-1'
              : 'h-8'}"
          >
            {#if harness}
              <ExecutorIcon
                {harness}
                size={15}
                class="{executorTint} {isPhone ? 'hidden min-[360px]:inline-block' : ''}"
              />
            {/if}

            {#if isPhone}
              <span class="flex min-w-0 flex-col items-end leading-tight">
                <span class="max-w-[128px] truncate text-[13px] font-medium text-text-primary">
                  {modelLabel}
                </span>
                {#if thinkingLevel}
                  <span class="max-w-[128px] truncate text-[11px] text-text-muted">
                    {thinkingLevel}
                  </span>
                {/if}
              </span>
            {:else}
              <span class="max-w-[180px] truncate font-medium text-text-primary">
                {modelLabel}
              </span>
              {#if thinkingLevel}
                <span class="shrink-0 text-[13px] text-text-muted">
                  {thinkingLevel}
                </span>
              {/if}
            {/if}

            {#if saving}
              <Icon name="loader-circle" size={12} class="shrink-0 animate-spin text-text-muted" />
            {/if}
          </button>
        {/snippet}
      </Popover.Trigger>

      <Popover.Portal>
        <Popover.Content
          side="top"
          align="end"
          sideOffset={8}
          collisionPadding={8}
          data-testid="composer-model-menu"
          style="z-index: var(--zavod-z-menu);"
          class="z-[var(--zavod-z-menu)] w-[min(300px,calc(100vw-24px))] max-h-[min(380px,65dvh)] overflow-y-auto rounded-xl border border-border-default bg-bg-elevated p-2 shadow-xl focus:outline-none space-y-2.5"
        >
        {#if error}
          <div
            role="alert"
            class="rounded-md border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-[11px] leading-snug text-status-danger"
          >
            {error}
          </div>
        {/if}

        {#if savedNote}
          <div class="rounded-md border border-border-subtle bg-bg-surface px-2.5 py-1.5 text-[11px] leading-snug text-text-secondary">
            {savedNote}
          </div>
        {/if}

        {#if mode === "draft" && capabilitiesList.length > 0}
          <div>
            <div class="px-1.5 pb-1 text-[11px] font-medium text-text-muted">
              Среда запуска
            </div>
            <div class="flex flex-wrap gap-1">
              {#each capabilitiesList as cap (cap.harness)}
                {@const active = cap.harness === harness}
                <button
                  type="button"
                  disabled={disabled || capabilitiesList.length <= 1}
                  onclick={() => onSelectHarness?.(cap.harness)}
                  class="inline-flex items-center gap-1.5 rounded-lg border px-2 py-1 text-xs transition-colors cursor-pointer disabled:cursor-default {active
                    ? 'border-border-strong bg-bg-active text-text-primary font-medium'
                    : 'border-border-subtle bg-bg-surface text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
                >
                  <ExecutorIcon
                    harness={cap.harness}
                    size={13}
                    class={getExecutorAccentClass(cap.harness)}
                  />
                  <span>{cap.harness}</span>
                </button>
              {/each}
            </div>
          </div>
        {:else if mode === "session" && harness}
          <div class="flex items-center justify-between px-1.5 text-[11px] text-text-muted">
            <span>Среда закреплена</span>
            <span class="inline-flex items-center gap-1 font-medium text-text-secondary">
              <ExecutorIcon
                {harness}
                size={12}
                class={getExecutorAccentClass(harness)}
              />
              {harness}
            </span>
          </div>
        {/if}

        <div>
          <div class="px-1.5 pb-1 text-[11px] font-medium text-text-muted">
            Модель
          </div>
          {#if models.length === 0}
            <div class="rounded-lg bg-bg-surface px-2.5 py-2 text-xs text-text-secondary">
              Каталог моделей пуст — используется модель среды по умолчанию.
            </div>
          {:else}
            <div class="space-y-0.5">
              {#each models as model (model.id)}
                {@const active = model.id === modelId}
                <button
                  type="button"
                  disabled={disabled || saving}
                  onclick={() => {
                    onSelectModel(model.id);
                    if (
                      !activeCapability?.supportsThinking ||
                      !model.thinkingLevels ||
                      model.thinkingLevels.length === 0
                    ) {
                      open = false;
                    }
                  }}
                  class="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-[13px] transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {active
                    ? 'bg-bg-active text-text-primary font-medium'
                    : 'text-text-secondary hover:text-text-primary'}"
                >
                  <span class="truncate">{model.displayName}</span>
                  {#if active}
                    <Icon name="check" size={14} class="shrink-0 text-accent" />
                  {/if}
                </button>
              {/each}
            </div>
          {/if}
        </div>

        {#if thinkingLevels.length > 0}
          <div>
            <div class="px-1.5 pb-1 text-[11px] font-medium text-text-muted">
              Глубина рассуждения
            </div>
            <div class="flex flex-wrap gap-1">
              {#each thinkingLevels as level (level)}
                {@const active = level === thinkingLevel}
                <button
                  type="button"
                  disabled={disabled || saving}
                  onclick={() => {
                    onSelectThinking(level);
                    open = false;
                  }}
                  class="rounded-lg border px-2.5 py-1 text-xs transition-colors cursor-pointer disabled:opacity-45 {active
                    ? 'border-border-strong bg-bg-active text-text-primary font-medium'
                    : 'border-border-subtle bg-bg-surface text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
                >
                  {level}
                </button>
              {/each}
            </div>
          </div>
        {/if}
      </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  </Tooltip>
{/if}
