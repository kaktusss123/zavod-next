<script lang="ts">
  import type { Snippet } from "svelte";
  import type { Capabilities } from "../../gen/client.js";
  import { harnessNotice } from "../../lib/harnessAvailability.js";
  import { getPermissionModeMeta } from "../../lib/permissionModes.js";
  import ComposerAccessMenu from "../feed/ComposerAccessMenu.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    harness: string;
    capability: Capabilities | null;
    isPhone?: boolean;
    expanded: boolean;
    availableModeIds: readonly string[];
    savedMode: string;
    defaultMode: string | null;
    displayedMode: string;
    accessReadOnly: boolean;
    localReady: boolean;
    pendingElevatedMode: string | null;
    customLaunchHint?: string | null;
    onToggle: () => void;
    onModeSelect: (nextMode: string | null) => void;
    onConfirmElevated: () => void;
    onCancelElevated: () => void;
    onResetMode: () => void;
    children: Snippet;
  }

  let {
    harness,
    capability,
    isPhone = false,
    expanded,
    availableModeIds,
    savedMode,
    defaultMode,
    displayedMode,
    accessReadOnly,
    localReady,
    pendingElevatedMode,
    customLaunchHint = null,
    onToggle,
    onModeSelect,
    onConfirmElevated,
    onCancelElevated,
    onResetMode,
    children,
  }: Props = $props();

  const isPi = $derived(harness === "pi");
  const isMissing = $derived(!capability || capability.availability === "missing");
  const notice = $derived(harnessNotice(capability ?? undefined));
  const statusLabel = $derived.by(() => {
    if (!capability || capability.availability === "missing") return "не найдена";
    if (capability.availability === "auth_required") return "нужен вход";
    if (capability.availability === "unavailable") return "недоступна";
    if (capability.availability === "unverified") return "не проверена";
    return "готов";
  });
  const hasIssue = $derived(Boolean(capability && capability.availability && capability.availability !== "ready"));
  const showResetMode = $derived(
    !isPi &&
      !isMissing &&
      Boolean(defaultMode) &&
      savedMode !== defaultMode &&
      !accessReadOnly &&
      availableModeIds.length > 0,
  );
</script>

<div data-testid="settings-harness-row-{harness}">
  <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
    <button
      type="button"
      data-testid="settings-harness-toggle-{harness}"
      aria-expanded={expanded}
      aria-label="{harness}: правила и окружение"
      onclick={onToggle}
      class="flex min-w-[9rem] flex-1 items-center gap-2.5 text-left transition-colors hover:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
        ? 'min-h-[44px]'
        : ''}"
    >
      <Icon
        name="chevron-right"
        size={14}
        class="shrink-0 text-text-muted transition-transform duration-150 {expanded
          ? 'rotate-90 text-text-primary'
          : ''}"
      />
      <ExecutorIcon {harness} size={20} class="shrink-0" />
      <span class="min-w-0 flex-1">
        <span class="block truncate text-[0.8125rem] font-medium text-text-primary">
          {harness}
        </span>
        <span class="flex flex-wrap items-center gap-1.5 text-xs text-text-muted">
          <span class={hasIssue ? "text-status-warning" : ""}>{statusLabel}</span>
          {#if customLaunchHint}
            <span aria-hidden="true" class="text-text-faint">·</span>
            <span class="truncate font-mono text-[0.6875rem]">{customLaunchHint}</span>
          {/if}
        </span>
      </span>
    </button>

    <div class="flex shrink-0 items-center gap-1.5">
      {#if isPi}
        <span
          data-testid="pref-access-mode-pi-unrestricted"
          class="text-xs text-text-muted"
        >
          Без ограничений
        </span>
      {:else if isMissing}
        <Badge tone="neutral">Не установлена</Badge>
      {:else if availableModeIds.length > 0}
        {#if showResetMode}
          <Tooltip text="Сбросить режим по умолчанию" placement="top">
            <button
              type="button"
              data-testid="pref-access-mode-reset-{harness}"
              aria-label="Сбросить режим {harness} по умолчанию"
              onclick={onResetMode}
              class="inline-flex items-center justify-center rounded-sm text-accent-text transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'min-h-[44px] min-w-[44px]'
                : 'h-7 w-7'}"
            >
              <Icon name="rotate-ccw" size={13} />
            </button>
          </Tooltip>
        {/if}
        <ComposerAccessMenu
          modes={availableModeIds}
          permissionModeKinds={capability?.permissionModeKinds}
          value={displayedMode || null}
          disabled={accessReadOnly || !localReady}
          popoverSide="bottom"
          popoverZIndexVar="--zavod-z-popover-top"
          triggerVariant="field"
          triggerTestId="pref-access-mode-{harness}"
          menuTestId="pref-access-mode-{harness}-menu"
          triggerClass="min-w-[10.5rem]"
          {isPhone}
          onChange={onModeSelect}
        />
      {:else}
        <span class="text-xs text-text-muted">Задаётся средой</span>
      {/if}
    </div>
  </div>

  {#if pendingElevatedMode}
    {@const targetMeta = getPermissionModeMeta(
      pendingElevatedMode,
      capability?.permissionModeKinds,
    )}
    <div
      data-testid="settings-elevated-mode-confirm"
      class="mx-4 mb-3 rounded-md border border-status-warning/40 bg-status-warning-soft/45 p-3 text-xs"
    >
      <div class="font-medium text-text-primary">
        Включить «{targetMeta.label}» по умолчанию для новых сессий {harness}?
      </div>
      <p class="mt-1 text-text-secondary">
        {targetMeta.description}. Открытые сессии не изменятся.
      </p>
      <div class="mt-2.5 flex flex-wrap gap-2">
        <Button
          variant="warning"
          size="sm"
          disabled={accessReadOnly}
          data-testid="settings-elevated-mode-confirm-btn"
          onclick={onConfirmElevated}
        >
          Применить для новых сессий
        </Button>
        <Button variant="secondary" size="sm" onclick={onCancelElevated}>
          Отмена
        </Button>
      </div>
    </div>
  {/if}

  {#if expanded}
    <div class="space-y-5 border-t border-border-subtle bg-bg-panel/45 px-4 py-4 sm:pl-12">
      {#if notice}
        <div
          role="status"
          class="rounded-md border border-status-warning/35 bg-status-warning-soft/40 px-3 py-2 text-xs text-text-primary"
        >
          {notice}
        </div>
      {/if}
      {@render children()}
    </div>
  {/if}
</div>
