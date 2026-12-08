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

<div
  data-testid="session-runtime-settings-section"
  class="mt-1.5 border-t border-border-subtle pt-2 space-y-1.5"
>
  <div class="rounded-lg border border-border-subtle bg-bg-surface px-2.5 py-2 space-y-1 text-[11px] leading-snug">
    <div class="font-medium text-text-secondary break-words [overflow-wrap:anywhere]">
      Последний ход со сведениями о запуске
    </div>

    {#if !comparison.hasLaunch}
      <p class="text-text-secondary break-words [overflow-wrap:anywhere]">
        В истории нет сведений о параметрах запуска последнего хода.
      </p>
    {:else if comparison.differences.length > 0}
      <div class="space-y-1">
        <div class="font-medium text-text-primary">
          Отличие сохранённых настроек от запуска
        </div>
        <ul class="space-y-0.5 text-text-secondary">
          {#each comparison.differences as diff (diff.field)}
            <li class="break-words [overflow-wrap:anywhere]">
              <span class="font-medium text-text-primary">{diff.label}</span>
              <span class="block">
                Сохранено {diff.savedValue} · При запуске {diff.launchValue}
              </span>
            </li>
          {/each}
        </ul>
      </div>
      <p class="text-text-secondary break-words [overflow-wrap:anywhere]">
        Это снимок из истории. Текущее состояние процесса неизвестно.
      </p>
    {:else if comparison.comparedCount === 0}
      <p class="text-text-secondary break-words [overflow-wrap:anywhere]">
        В последнем запуске нет сопоставимых параметров. Это снимок из истории. Текущее состояние процесса неизвестно.
      </p>
    {:else}
      <p class="text-text-secondary break-words [overflow-wrap:anywhere]">
        Известные сопоставимые параметры совпадают с последним запуском. Это снимок из истории. Текущее состояние процесса неизвестно.
      </p>
    {/if}
  </div>

  <p class="px-1 text-[11px] leading-snug text-text-secondary break-words [overflow-wrap:anywhere]">
    Изменения сохраняются в настройках сессии и не меняют уже запущенный процесс автоматически.
  </p>

  <button
    type="button"
    data-testid="composer-apply-restart-btn"
    disabled={!restartAvailability.allowed}
    onclick={onRequestApplyRestart}
    class="flex w-full items-center justify-center gap-1.5 rounded-lg border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs font-medium text-text-primary transition-colors hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
      ? 'min-h-[44px] py-2'
      : ''}"
  >
    <Icon name="refresh-cw" size={12} class="shrink-0" />
    <span class="min-w-0 break-words [overflow-wrap:anywhere]">
      Применить перезапуском процесса…
    </span>
  </button>

  {#if !restartAvailability.allowed && restartAvailability.reason}
    <p class="px-1 text-[11px] leading-snug text-text-secondary break-words [overflow-wrap:anywhere]">
      {restartAvailability.reason}
    </p>
  {/if}
</div>
