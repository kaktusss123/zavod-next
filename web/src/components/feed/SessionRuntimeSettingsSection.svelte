<script lang="ts">
  import type { ProcessRestartAvailability } from "../../lib/queuePresentation.js";
  import type { SessionLaunchComparison } from "../../lib/sessionRuntimeSettings.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    comparison: SessionLaunchComparison;
    restartAvailability: ProcessRestartAvailability;
    isPhone?: boolean;
    onRequestApplyRestart: () => void;
  }

  let {
    comparison,
    restartAvailability,
    isPhone = false,
    onRequestApplyRestart,
  }: Props = $props();
</script>

{#if comparison.hasLaunch && comparison.differences.length > 0}
  <div
    data-testid="session-runtime-settings-section"
    class="flex flex-wrap items-center justify-between gap-2 px-1 py-0.5 text-xs leading-snug text-text-secondary"
  >
    <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
      {comparison.differences
        .map((diff) => `${diff.label}: ${diff.launchValue} → ${diff.savedValue}`)
        .join(" · ")}
    </span>
    {#if restartAvailability.allowed}
      <button
        type="button"
        data-testid="composer-apply-restart-btn"
        onclick={onRequestApplyRestart}
        class="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-border-default bg-bg-elevated px-2.5 py-1 text-xs font-medium text-text-primary transition-colors hover:bg-bg-elevated-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'min-h-[44px] px-3'
          : ''}"
      >
        <Icon name="refresh-cw" size={12} class="shrink-0" />
        <span>Перезапустить процесс</span>
      </button>
    {:else}
      <span
        data-testid="composer-apply-restart-pending"
        class="shrink-0 text-xs text-text-muted"
      >
        Применится после перезапуска
      </span>
    {/if}
  </div>
{/if}
