<script lang="ts">
  import { tick, untrack } from "svelte";
  import { ApiError } from "../../lib/api.js";
  import type { CommandIntake, IntakeAddress, IntakeNotice } from "../../lib/commandIntake.svelte.js";
  import {
    isDisabledControl,
    isFocusableElement,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import Button from "./Button.svelte";
  import Icon from "./Icon.svelte";

  let {
    intake,
    activeNodeId = null,
    activeSessionId = null,
    activeSessionOnline = false,
    onOpenSession,
    revokeInvite,
    onFocusFallback,
    isPhone = false,
  }: {
    intake: CommandIntake;
    activeNodeId?: string | null;
    activeSessionId?: string | null;
    activeSessionOnline?: boolean;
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
    change_schedule: "Изменение автоматизаций",
    patch_session: "Изменение задачи",
    delete_session: "Удаление задачи",
    submit_input: "Отправка сообщения",
    steer_session: "Дополнение к сообщению",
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
    connect_peer: "Подключение машины",
    disconnect_peer: "Отключение машины",
  };

  function operationLabel(notice: IntakeNotice): string {
    return (notice.operation && operationLabels[notice.operation]) || "Действие";
  }

  function isViewingNoticeSession(notice: IntakeNotice): boolean {
    return Boolean(
      activeNodeId &&
        activeSessionId &&
        notice.sessionId === activeSessionId &&
        notice.address.nodeId === activeNodeId,
    );
  }

  function isDeliveredInActiveSession(notice: IntakeNotice): boolean {
    return (
      activeSessionOnline &&
      notice.status === "applied" &&
      notice.isDirectInput &&
      !notice.lostInviteId &&
      notice.deliveryState === "delivered" &&
      isViewingNoticeSession(notice)
    );
  }

  // Strip the trailing random command ID suffix when no sibling notice collides on the same target.
  function baseTargetLabel(label: string): string {
    return label.replace(/\s·\s#[0-9a-zA-Z_-]+$/, "");
  }

  function statusMessage(notice: IntakeNotice): string {
    if (notice.status === "applied" && notice.lostInviteId) {
      return "Приглашение создалось на машине, но одноразовый токен не дошёл до браузера. Отзовите его и создайте новое.";
    }
    if (notice.status === "applied" && notice.isDirectInput) {
      if (notice.deliveryState === "delivered") {
        return "Сообщение передано агенту, но фактическое исполнение зависит от него — проверьте ответ в сессии.";
      }
      if (notice.deliveryState === "dispatching") {
        return "Машина приняла сообщение и передаёт его агенту. Проверьте ответ в сессии.";
      }
      if (notice.deliveryState === "not_sent") {
        return "Машина приняла команду, но сообщение не было отправлено агенту. Проверьте сессию.";
      }
      if (notice.deliveryState === "uncertain") {
        return "Машина приняла команду, но доставка агенту не подтверждена. Проверьте сессию перед повтором.";
      }
      return "Машина обработала команду, но подтверждение доставки отсутствует — проверьте сессию.";
    }
    switch (notice.status) {
      case "accepted":
        return "Машина приняла действие. Ждём подтверждения.";
      case "missing":
        return "Машина пока не подтвердила действие. Запрос ещё может дойти, или его можно повторить.";
      case "unavailable":
        return "Нет связи с машиной — проверяем, дошло ли действие.";
      case "uncertain":
        return "Машина приняла действие, но итог не подтверждён. Проверьте сессию перед повтором.";
      case "stale_epoch":
        return notice.hadPriorReceipt
          ? "Машина перезапустилась во время отправки — проверить статус по прошлому запросу нельзя, хотя ранее он был принят. Повтор недоступен; проверьте результат в сессии."
          : "Машина перезапустилась во время отправки — проверить статус нельзя. Отсутствие записи не означает, что действие не выполнилось; проверьте сессию.";
      case "failed":
        return "Не удалось выполнить действие на машине.";
      case "applied":
        return "Действие подтверждено машиной.";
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
          ? "Машина перезапустилась. Дождитесь обновления списка машин и повторите отзыв."
          : "Не удалось отозвать приглашение. Проверьте соединение и повторите.";
    }
  }

  const autoDismissTargets = $derived(
    intake.notices.filter((n) => isDeliveredInActiveSession(n)),
  );

  // If a delayed direct input settles as delivered while the user is already viewing
  // that live session, clear the banner automatically instead of leaving a sticky alert.
  // Run in $effect.pre so we inspect activeElement before Svelte unmounts the section.
  $effect.pre(() => {
    if (autoDismissTargets.length === 0) return;
    const toClear = autoDismissTargets.map((n) => n.address);
    untrack(() => {
      const container = sectionEl;
      const active = document.activeElement;
      const hadFocusInside = Boolean(
        container && active && (active === container || container.contains(active)),
      );
      for (const address of toClear) {
        intake.dismiss(address);
      }
      if (!hadFocusInside) return;
      void tick().then(() => {
        if (isUsableFocusTarget(document.activeElement)) return;
        if (sectionEl?.isConnected && isFocusableElement(toggleButtonEl)) {
          restoreFocusWithoutTooltip(toggleButtonEl);
          return;
        }
        restoreFocusWithoutTooltip(findLogicalFallback(container));
      });
    });
  });

  const visibleNotices = $derived(
    intake.notices.filter(
      (n) =>
        n.status !== "accepted" &&
        !isDeliveredInActiveSession(n) &&
        (n.status !== "applied" || Boolean(n.lostInviteId) || n.isDirectInput),
    ),
  );

  const duplicateTitleKeys = $derived.by(() => {
    const counts: Record<string, number> = Object.create(null);
    for (const notice of visibleNotices) {
      const key = `${notice.operation ?? ""}::${baseTargetLabel(notice.targetLabel)}`;
      counts[key] = (counts[key] ?? 0) + 1;
    }
    return counts;
  });

  function formatDisplayTarget(notice: IntakeNotice): string {
    const base = baseTargetLabel(notice.targetLabel);
    const key = `${notice.operation ?? ""}::${base}`;
    return (duplicateTitleKeys[key] ?? 0) > 1 ? notice.targetLabel : base;
  }

  const hasSevereNotice = $derived(
    Boolean(revokeError) || visibleNotices.some((n) => n.status === "failed"),
  );

  const summaryHeading = $derived.by(() => {
    if (intake.storageWarning) {
      return "Восстановление действий доступно только в этой вкладке";
    }
    if (visibleNotices.length === 1) {
      return `Требует проверки: ${operationLabel(visibleNotices[0])}`;
    }
    return "Неподтверждённые действия";
  });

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
    class="intake-status zavod-column-track"
    data-testid="command-intake-status"
    aria-label="Неподтверждённые действия"
  >
    <div class="zavod-column-shell">
      <button
        bind:this={toggleButtonEl}
        type="button"
        class={toggleButtonClass}
        aria-expanded={expanded}
        aria-controls={panelId}
        onclick={() => { expanded = !expanded; }}
      >
        <span class="intake-summary" aria-live="polite" aria-atomic="true">
          <span
            aria-hidden="true"
            class="intake-lamp {hasSevereNotice ? 'intake-lamp-danger' : 'intake-lamp-warn'}"
          ></span>
          <span class="intake-heading">{summaryHeading}</span>
          {#if visibleNotices.length > 0}
            <span class="intake-count">· {visibleNotices.length}</span>
          {/if}
        </span>
        <Icon
          name={expanded ? "chevron-up" : "chevron-down"}
          size={13}
          class="intake-chevron"
        />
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
                {@const target = formatDisplayTarget(notice)}
                {@const viewingCurrent = isViewingNoticeSession(notice)}
                <li class="entry">
                  <div class="entry-title">
                    {viewingCurrent && target === baseTargetLabel(notice.targetLabel)
                      ? kind
                      : `${kind} · ${target}`}
                  </div>
                  <div class="entry-message">{statusMessage(notice)}</div>
                  {#if notice.status === "missing" && !notice.canRepeat}
                    <div class="entry-note">После закрытия вкладки исходное содержимое запроса восстановить нельзя.</div>
                  {/if}
                  {#if notice.status === "uncertain" || notice.status === "stale_epoch"}
                    <div class="entry-note">Закрытие убирает уведомление в браузере и не отменяет работу на машине.</div>
                  {/if}
                  <div class="actions">
                    {#if notice.canRepeat}
                      <Button
                        size="sm"
                        variant="primary"
                        class={actionButtonClass}
                        onclick={() => void intake.repeat(notice.address)}
                      >
                        Повторить: {kind} ({target})
                      </Button>
                    {/if}
                    {#if notice.lostInviteId && revokeInvite}
                      <Button
                        size="sm"
                        variant="primary"
                        class={actionButtonClass}
                        onclick={() => void revokeRecoveredInvite(notice, noticeIndex)}
                      >
                        Отозвать недоставленное приглашение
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
                    {#if notice.sessionId && !viewingCurrent}
                      {@const sessionTarget = notice.sessionId}
                      <Button
                        size="sm"
                        variant="secondary"
                        class={actionButtonClass}
                        onclick={() => onOpenSession(notice.address.nodeId, sessionTarget)}
                      >
                        Открыть задачу
                      </Button>
                    {/if}
                    <Button
                      size="sm"
                      variant="ghost"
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
    </div>
  </section>
{/if}

<style>
  .intake-status {
    flex-shrink: 0;
    max-height: 35vh;
    overflow: auto;
    border-bottom: 1px solid var(--color-border-subtle);
    background: var(--zavod-bg-panel);
    color: var(--color-text-secondary);
    font-size: 0.75rem;
  }
  .intake-toggle {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    width: 100%;
    min-height: 2.125rem;
    padding: 0.375rem 0;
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
    padding: 0.625rem 0;
  }
  .intake-summary {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
    font-weight: 500;
    color: var(--color-text-primary);
  }
  .intake-heading {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .intake-lamp {
    width: 0.375rem;
    height: 0.375rem;
    border-radius: 9999px;
    flex-shrink: 0;
  }
  .intake-lamp-warn {
    background: var(--color-status-warning);
  }
  .intake-lamp-danger {
    background: var(--color-status-danger);
  }
  .intake-count {
    flex-shrink: 0;
    color: var(--color-text-muted);
    font-weight: 400;
    font-variant-numeric: tabular-nums;
  }
  .intake-chevron {
    flex-shrink: 0;
    color: var(--color-text-muted);
  }
  .intake-alert {
    padding: 0.25rem 0 0.5rem;
    color: var(--color-status-danger);
  }
  .intake-panel {
    padding: 0 0 0.5rem;
  }
  .entry-list {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .entry {
    display: grid;
    gap: 0.375rem;
    padding-block: 0.625rem;
    border-top: 1px solid var(--color-border-subtle);
  }
  .entry-title {
    font-weight: 500;
    color: var(--color-text-primary);
  }
  .entry-message {
    line-height: 1.45;
  }
  .entry-note {
    color: var(--color-text-muted);
    line-height: 1.4;
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
    padding-top: 0.125rem;
  }
  @media (pointer: coarse), (max-width: 639px) {
    .intake-toggle {
      min-height: 44px;
      min-width: 44px;
      padding: 0.625rem 0;
    }
  }
</style>
