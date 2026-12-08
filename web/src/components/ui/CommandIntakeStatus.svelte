<script lang="ts">
  import type { CommandIntake, IntakeNotice } from "../../lib/commandIntake.svelte.js";
  import Button from "./Button.svelte";

  let { intake, onOpenSession, revokeInvite }: {
    intake: CommandIntake;
    onOpenSession: (nodeId: string, sessionId: string) => void;
    revokeInvite?: (inviteId: string) => Promise<void>;
  } = $props();

  let revokeError = $state<string | null>(null);

  async function revokeRecoveredInvite(notice: IntakeNotice): Promise<void> {
    if (!notice.lostInviteId || !revokeInvite) return;
    revokeError = null;
    try {
      await revokeInvite(notice.lostInviteId);
      intake.dismiss(notice.address);
    } catch {
      revokeError = "Не удалось отозвать приглашение. Проверьте соединение и повторите.";
    }
  }

  const messages: Record<Exclude<IntakeNotice["status"], "sending">, string> = {
    accepted: "Владелец принял команду. Ждём результат.",
    missing: "Квитанции пока нет. Исходный запрос ещё может дойти.",
    unavailable: "Владелец пока недоступен для сверки.",
    uncertain: "Владелец принял команду. Исполнение могло начаться.",
    failed: "Владелец завершил команду без подтверждённого выполнения.",
    applied: "Сверка подтвердила выполнение команды.",
  };
</script>

{#if intake.storageWarning || intake.legacyWarning || intake.notices.length > 0}
  <details class="intake-status" data-testid="command-intake-status">
    <summary>
      {intake.storageWarning ? "Восстановление доступно только в этой вкладке" : "Сверка команд"}
      {#if intake.notices.length > 1}<span> · {intake.notices.length}</span>{/if}
    </summary>
    {#if intake.legacyWarning}
      <div class="entry">
        <span>Для старого маршрута сверка после закрытия вкладки недоступна.</span>
        <Button size="sm" variant="secondary" onclick={() => { intake.legacyWarning = false; }}>Закрыть</Button>
      </div>
    {/if}
    {#if revokeError}<div role="alert">{revokeError}</div>{/if}
    {#each intake.notices as notice (JSON.stringify(notice.address))}
      {#if notice.status !== "sending"}
        <div class="entry" aria-live="polite">
          <span>{messages[notice.status]}</span>
          {#if notice.status === "missing" && !notice.canRepeat}
            <span>После закрытия вкладки исходное содержимое восстановить нельзя.</span>
          {/if}
          <div class="actions">
            {#if notice.canRepeat}
              <Button size="sm" variant="secondary" onclick={() => void intake.repeat(notice.address)}>
                Повторить исходную команду
              </Button>
            {/if}
            {#if notice.status !== "applied" && notice.status !== "failed"}
              <Button size="sm" variant="secondary" onclick={() => void intake.reconcile(notice.address)}>
                Проверить
              </Button>
            {/if}
            {#if notice.sessionId}
              {@const target = notice.sessionId}
              <Button size="sm" variant="secondary" onclick={() => onOpenSession(notice.address.nodeId, target)}>
                Открыть задачу
              </Button>
            {/if}
            {#if notice.lostInviteId && revokeInvite}
              <Button size="sm" variant="secondary" onclick={() => void revokeRecoveredInvite(notice)}>
                Отозвать недоставленное приглашение
              </Button>
            {/if}
            <Button size="sm" variant="secondary" onclick={() => intake.dismiss(notice.address)}>
              {notice.status === "applied" || notice.status === "failed" ? "Закрыть" : "Скрыть в этой вкладке"}
            </Button>
          </div>
        </div>
      {/if}
    {/each}
  </details>
{/if}

<style>
  .intake-status {
    flex-shrink: 0;
    max-height: 35vh;
    overflow: auto;
    padding: 0.375rem 0.75rem;
    border-bottom: 1px solid var(--color-border-subtle);
    color: var(--color-text-secondary);
    font-size: 0.75rem;
  }
  summary { cursor: pointer; }
  .entry { display: grid; gap: 0.375rem; padding-block: 0.5rem; }
  .actions { display: flex; flex-wrap: wrap; gap: 0.375rem; }
</style>
