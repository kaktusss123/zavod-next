<script lang="ts">
  import { Dialog } from "bits-ui";
  import type { Capabilities } from "../../gen/client.js";
  import type { ProcessRestartAvailability } from "../../lib/queuePresentation.js";
  import {
    formatSavedSettingsRows,
    type SavedSessionSettingsSnapshot,
  } from "../../lib/sessionRuntimeSettings.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    snapshot: SavedSessionSettingsSnapshot | null;
    capabilities?: Capabilities;
    openDialogsCount: number;
    queueCount: number;
    queuePaused: boolean;
    restartAvailability: ProcessRestartAvailability;
    restarting: boolean;
    isPhone?: boolean;
    onConfirm: () => void;
    onCancel: () => void;
    onAfterClose?: () => void;
  }

  let {
    snapshot,
    capabilities,
    openDialogsCount,
    queueCount,
    queuePaused,
    restartAvailability,
    restarting,
    isPhone = false,
    onConfirm,
    onCancel,
    onAfterClose,
  }: Props = $props();

  const open = $derived(snapshot !== null);
  const savedRows = $derived(
    snapshot ? formatSavedSettingsRows(snapshot, capabilities) : [],
  );
  const canSubmit = $derived(
    snapshot !== null && restartAvailability.allowed && !restarting,
  );

  function handleConfirmClick(): void {
    if (!canSubmit) return;
    onConfirm();
  }
</script>

<Dialog.Root
  {open}
  onOpenChange={(next) => {
    if (!next) onCancel();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: var(--zavod-z-modal);"
      class="fixed inset-0 bg-bg-scrim backdrop-blur-[1px]"
    />
    <Dialog.Content
      data-testid="apply-restart-modal"
      style="z-index: var(--zavod-z-modal);"
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      class="zavod-apply-restart-modal fixed top-1/2 left-1/2 flex max-h-[calc(100dvh-16px)] w-[min(440px,calc(100vw-16px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-surface text-text-primary shadow-modal"
    >
      {#if snapshot}
        <div
          class="zavod-apply-restart-header flex shrink-0 items-start justify-between gap-2 border-b border-border-subtle px-4 pt-3 pb-2.5"
        >
          <div class="flex min-w-0 items-start gap-2 pt-0.5">
            <Icon
              name="refresh-cw"
              size={16}
              class="mt-0.5 shrink-0 text-status-warning"
            />
            <Dialog.Title
              class="min-w-0 text-sm font-medium leading-snug text-text-primary break-words [overflow-wrap:anywhere]"
            >
              Применить настройки перезапуском процесса?
            </Dialog.Title>
          </div>
          <button
            type="button"
            aria-label="Закрыть"
            onclick={onCancel}
            class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon name="x" size={14} />
          </button>
        </div>

        <div
          class="zavod-apply-restart-body min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 py-3 space-y-3"
        >
          {#if !restartAvailability.allowed && restartAvailability.reason}
            <div
              role="alert"
              class="rounded-md border border-status-danger-border bg-status-danger-soft px-2.5 py-2 text-xs leading-snug text-status-danger-text break-words [overflow-wrap:anywhere]"
            >
              {restartAvailability.reason}
            </div>
          {/if}

          <div class="space-y-1.5">
            <div class="text-xs font-medium text-text-secondary">
              Сохранённые настройки для нового процесса
            </div>
            <dl
              class="space-y-1 rounded-lg border border-border-subtle bg-bg-surface px-3 py-2 text-xs"
            >
              {#each savedRows as row (row.field)}
                <div class="flex flex-wrap items-baseline justify-between gap-x-2">
                  <dt class="shrink-0 text-text-secondary">{row.label}</dt>
                  <dd class="min-w-0 break-words [overflow-wrap:anywhere] font-medium text-text-primary">
                    {row.value}
                  </dd>
                </div>
              {/each}
            </dl>
          </div>

          <Dialog.Description class="text-xs leading-relaxed text-text-secondary">
            <ul class="list-disc space-y-1 pl-4 break-words [overflow-wrap:anywhere]">
              <li>
                Текущий процесс исполнителя будет заменён новым. Узел применит настройки сессии, сохранённые на момент обработки запроса.
              </li>
              <li>
                {#if openDialogsCount > 0}
                  Открытые вопросы или запросы ({openDialogsCount}) могут быть прерваны при замене процесса.
                {:else}
                  Незавершённые вопросы процесса могут быть прерваны. Новый ход автоматически не запускается.
                {/if}
              </li>
              <li>
                {#if queuePaused}
                  Пауза очереди сохранится — очередь не возобновится автоматически.
                {:else if queueCount > 0}
                  Пауза очереди не включена — после успешного перезапуска узел проверит отправку ожидающих сообщений в очереди ({queueCount}).
                {:else}
                  Пауза очереди сохранится. Повторная отправка настроек или ввода не выполняется.
                {/if}
              </li>
              <li>
                Если запрос перезапуска задержится, на момент получения он может прервать активный ход или затронуть уже следующую работу этой задачи.
              </li>
            </ul>
          </Dialog.Description>
        </div>

        <div
          class="zavod-apply-restart-footer flex shrink-0 flex-wrap items-center justify-end gap-2 border-t border-border-subtle px-4 py-3"
        >
          <Button
            variant="ghost"
            size="sm"
            class={isPhone ? "min-h-[44px] min-w-[44px] px-3.5" : ""}
            onclick={onCancel}
          >
            Отмена
          </Button>
          <Button
            variant="warning"
            size="sm"
            data-testid="apply-restart-confirm-btn"
            class={isPhone ? "min-h-[44px] min-w-[44px] px-3.5" : ""}
            disabled={!canSubmit}
            onclick={handleConfirmClick}
          >
            Перезапустить процесс
          </Button>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  @media (max-height: 400px) {
    :global(.zavod-apply-restart-modal) {
      overflow-y: auto;
      overscroll-behavior: contain;
    }
    :global(.zavod-apply-restart-header) {
      padding: 0.5rem 0.75rem;
    }
    :global(.zavod-apply-restart-body) {
      flex: none;
      overflow: visible;
      padding: 0.5rem 0.75rem;
    }
    :global(.zavod-apply-restart-footer) {
      padding: 0.5rem 0.75rem;
    }
  }
</style>
