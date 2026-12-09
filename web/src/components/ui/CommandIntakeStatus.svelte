<script lang="ts">
  import { tick } from "svelte";
  import { ApiError } from "../../lib/api.js";
  import type { CommandIntake, IntakeAddress, IntakeNotice } from "../../lib/commandIntake.svelte.js";
  import {
    isDisabledControl,
    isFocusableElement,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import Button from "./Button.svelte";

  let {
    intake,
    onOpenSession,
    revokeInvite,
    onFocusFallback,
    isPhone = false,
  }: {
    intake: CommandIntake;
    onOpenSession: (nodeId: string, sessionId: string) => void;
    revokeInvite?: (
      inviteId: string,
      owner?: IntakeAddress,
    ) => Promise<void>;
    onFocusFallback?: () => HTMLElement | null;
    isPhone?: boolean;
  } = $props();

  let expanded = $state(false);
  let revokeError = $state<string | null>(null);
  let sectionEl = $state<HTMLElement | null>(null);
  let toggleButtonEl = $state<HTMLButtonElement | null>(null);
  const panelId = "command-intake-panel";

  const actionButtonClass = $derived(
    isPhone
      ? "min-h-[44px] min-w-[44px] px-3"
      : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px] [@media(pointer:coarse)]:px-3",
  );

  const toggleButtonClass = $derived(
    isPhone ? "intake-toggle intake-toggle-phone" : "intake-toggle",
  );

  const operationLabels: Record<string, string> = {
    create_session: "Создание задачи",
    patch_session: "Изменение задачи",
    delete_session: "Удаление задачи",
    submit_input: "Отправка ввода",
    steer_session: "Уточнение хода",
    edit_queued_message: "Правка очереди",
    delete_queued_message: "Удаление из очереди",
    resume_queue: "Возобновление очереди",
    stop_session: "Остановка задачи",
    restart_session: "Перезапуск задачи",
    respond_dialog: "Ответ на запрос",
    attach_project: "Подключение проекта",
    detach_project: "Снятие проекта",
    upload_attachment: "Загрузка файла",
    create_peer_invite: "Создание приглашения",
    revoke_peer_invite: "Отзыв приглашения",
    connect_peer: "Подключение узла",
    disconnect_peer: "Отключение узла",
  };

  function operationLabel(notice: IntakeNotice): string {
    return (notice.operation && operationLabels[notice.operation]) || "Команда";
  }

  function statusMessage(notice: IntakeNotice): string {
    if (notice.status === "applied" && notice.isDirectInput) {
      return "Владелец подтвердил запись ввода в CLI; фактическое исполнение зависит от агента.";
    }
    switch (notice.status) {
      case "accepted":
        return "Владелец принял команду. Ждём результат.";
      case "missing":
        return "Квитанции пока нет. Исходный запрос ещё может дойти.";
      case "unavailable":
        return "Владелец пока недоступен для сверки.";
      case "uncertain":
        return "Владелец принял команду. Исполнение могло начаться.";
      case "stale_epoch":
        return notice.hadPriorReceipt
          ? "Поколение владельца изменилось, и в текущей копии квитанции нет. Ранее полученный факт приёма и отсутствие записи в восстановленной копии могут сосуществовать; повтор невозможен."
          : "Поколение владельца изменилось, квитанции по старому адресу нет. Повтор невозможен; отсутствие записи не доказывает, что действие не выполнилось.";
      case "failed":
        return "Владелец завершил команду без подтверждённого выполнения.";
      case "applied":
        return "Сверка подтвердила выполнение команды.";
    }
  }

  function findLogicalFallback(originContainer: HTMLElement | null): HTMLElement | null {
    const provided = onFocusFallback?.() ?? null;
    if (isFocusableElement(provided)) return provided;
    const scope = originContainer?.closest("main") ?? document.querySelector("main") ?? document.body;
    if (!scope) return null;
    const candidates = scope.querySelectorAll<HTMLElement>(
      'textarea:not([disabled]), button:not([disabled]), a[href], input:not([disabled]), [tabindex]:not([tabindex="-1"])',
    );
    for (const candidate of candidates) {
      if (originContainer?.contains(candidate)) continue;
      if (isFocusableElement(candidate) && !isDisabledControl(candidate)) {
        return candidate;
      }
    }
    return null;
  }

  async function dismissNoticeWithFocusRecovery(
    address: IntakeAddress,
    dismissedIndex: number,
  ): Promise<void> {
    const container = sectionEl;
    const active = document.activeElement;
    const hadFocusInside = Boolean(
      container && active && (active === container || container.contains(active)),
    );
    intake.dismiss(address);
    if (!hadFocusInside) return;
    await tick();
    if (isUsableFocusTarget(document.activeElement)) return;
    if (sectionEl?.isConnected) {
      const remainingEntries = sectionEl.querySelectorAll<HTMLLIElement>("li.entry");
      if (remainingEntries.length > 0) {
        const nextIdx = Math.min(dismissedIndex, remainingEntries.length - 1);
        const nextBtn = remainingEntries[nextIdx]?.querySelector<HTMLElement>("button:not([disabled])");
        if (isFocusableElement(nextBtn)) {
          restoreFocusWithoutTooltip(nextBtn);
          return;
        }
      }
      if (isFocusableElement(toggleButtonEl)) {
        restoreFocusWithoutTooltip(toggleButtonEl);
        return;
      }
    }
    restoreFocusWithoutTooltip(findLogicalFallback(container));
  }

  async function revokeRecoveredInvite(
    notice: IntakeNotice,
    noticeIndex: number,
  ): Promise<void> {
    if (!notice.lostInviteId || !revokeInvite) return;
    revokeError = null;
    try {
      await revokeInvite(notice.lostInviteId, notice.address);
      await dismissNoticeWithFocusRecovery(notice.address, noticeIndex);
    } catch (err) {
      revokeError =
        err instanceof ApiError && err.isConflict && notice.staleEpoch
          ? "Поколение владельца изменилось. Дождитесь обновления списка машин и повторите отзыв."
          : "Не удалось отозвать приглашение. Проверьте соединение и повторите.";
    }
  }

  const visibleNotices = $derived(
    intake.notices.filter(
      (n) =>
        n.status !== "accepted" &&
        (n.status !== "applied" || Boolean(n.lostInviteId) || n.isDirectInput),
    ),
  );

  const hasContent = $derived(
    intake.storageWarning || visibleNotices.length > 0,
  );

  $effect(() => {
    if (!hasContent && expanded) {
      expanded = false;
    }
  });
</script>

{#if hasContent}
  <section
    bind:this={sectionEl}
    class="intake-status"
    data-testid="command-intake-status"
    aria-label="Сверка команд"
  >
    <button
      bind:this={toggleButtonEl}
      type="button"
      class={toggleButtonClass}
      aria-expanded={expanded}
      aria-controls={panelId}
      onclick={() => { expanded = !expanded; }}
    >
      <span class="intake-summary" aria-live="polite" aria-atomic="true">
        {intake.storageWarning ? "Восстановление доступно только в этой вкладке" : "Сверка команд"}
        {#if visibleNotices.length > 0}
          <span class="intake-count"> · {visibleNotices.length}</span>
        {/if}
      </span>
      <span class="intake-chevron" aria-hidden="true">{expanded ? "▴" : "▾"}</span>
    </button>

    {#if revokeError}
      <div class="intake-alert" role="alert">{revokeError}</div>
    {/if}

    {#if expanded}
      <div id={panelId} class="intake-panel">
        {#if visibleNotices.length > 0}
          <ul class="entry-list">
            {#each visibleNotices as notice, noticeIndex (JSON.stringify(notice.address))}
              {@const kind = operationLabel(notice)}
              <li class="entry">
                <div class="entry-title">{kind} · {notice.targetLabel}</div>
                <div class="entry-message">{statusMessage(notice)}</div>
                {#if notice.status === "missing" && !notice.canRepeat}
                  <div class="entry-note">После закрытия вкладки исходное содержимое восстановить нельзя.</div>
                {/if}
                {#if notice.status === "uncertain" || notice.status === "stale_epoch"}
                  <div class="entry-note">Закрытие убирает предупреждение в браузере и не отменяет работу у владельца.</div>
                {/if}
                <div class="actions">
                  {#if notice.canRepeat}
                    <Button
                      size="sm"
                      variant="secondary"
                      class={actionButtonClass}
                      onclick={() => void intake.repeat(notice.address)}
                    >
                      Повторить: {kind} ({notice.targetLabel})
                    </Button>
                  {/if}
                  {#if notice.canCheck}
                    <Button
                      size="sm"
                      variant="secondary"
                      class={actionButtonClass}
                      onclick={() => void intake.reconcile(notice.address)}
                    >
                      Проверить
                    </Button>
                  {/if}
                  {#if notice.sessionId}
                    {@const target = notice.sessionId}
                    <Button
                      size="sm"
                      variant="secondary"
                      class={actionButtonClass}
                      onclick={() => onOpenSession(notice.address.nodeId, target)}
                    >
                      Открыть задачу
                    </Button>
                  {/if}
                  {#if notice.lostInviteId && revokeInvite}
                    <Button
                      size="sm"
                      variant="secondary"
                      class={actionButtonClass}
                      onclick={() => void revokeRecoveredInvite(notice, noticeIndex)}
                    >
                      Отозвать недоставленное приглашение
                    </Button>
                  {/if}
                  <Button
                    size="sm"
                    variant="secondary"
                    class={actionButtonClass}
                    onclick={() => void dismissNoticeWithFocusRecovery(notice.address, noticeIndex)}
                  >
                    {notice.isFinalClose ? "Закрыть" : "Скрыть в этой вкладке"}
                  </Button>
                </div>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {/if}
  </section>
{/if}

<style>
  .intake-status {
    flex-shrink: 0;
    max-height: 35vh;
    overflow: auto;
    border-bottom: 1px solid var(--color-border-subtle);
    color: var(--color-text-secondary);
    font-size: 0.75rem;
  }
  .intake-toggle {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    width: 100%;
    min-height: 2rem;
    padding: 0.375rem 0.75rem;
    background: transparent;
    border: 0;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .intake-toggle-phone {
    min-height: 44px;
    min-width: 44px;
    padding: 0.625rem 0.75rem;
  }
  .intake-summary {
    font-weight: 500;
  }
  .intake-count {
    font-variant-numeric: tabular-nums;
  }
  .intake-chevron {
    flex-shrink: 0;
  }
  .intake-alert {
    padding: 0.25rem 0.75rem 0.5rem;
    color: var(--color-status-danger);
  }
  .intake-panel {
    padding: 0 0.75rem 0.5rem;
  }
  .entry-list {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .entry {
    display: grid;
    gap: 0.375rem;
    padding-block: 0.5rem;
    border-top: 1px solid var(--color-border-subtle);
  }
  .entry-title {
    font-weight: 500;
    color: var(--color-text-primary);
  }
  .entry-note {
    color: var(--color-text-muted);
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }
  @media (pointer: coarse), (max-width: 639px) {
    .intake-toggle {
      min-height: 44px;
      min-width: 44px;
      padding: 0.625rem 0.75rem;
    }
  }
</style>
