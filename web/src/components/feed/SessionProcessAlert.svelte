<script lang="ts">
  import type {
    RestartPhase,
    StopPhase,
  } from "../../stores/session.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  type Props = (
    | {
        kind: "stop";
        phase: StopPhase;
      }
    | {
        kind: "restart";
        phase: RestartPhase;
      }
  ) & {
    error?: string | null;
    resyncing?: boolean;
    isPhone?: boolean;
    onReconcile?: () => void;
    onDismiss?: () => void;
  };

  let {
    kind,
    phase,
    error = null,
    resyncing = false,
    isPhone = false,
    onReconcile,
    onDismiss,
  }: Props = $props();

  const stopPhaseAttr = $derived(kind === "stop" ? phase : undefined);
  const restartPhaseAttr = $derived(kind === "restart" ? phase : undefined);
  const touchActionClass = $derived(
    isPhone ? "min-h-[44px] min-w-[44px] px-3" : "",
  );
  const alertLayoutClass = $derived(
    isPhone
      ? "flex flex-col items-stretch gap-2"
      : "flex flex-wrap items-start justify-between gap-2",
  );
  const alertBodyClass = $derived(
    isPhone ? "min-w-0 w-full" : "min-w-0 flex-1 basis-52",
  );
  const actionsRowClass = $derived(
    isPhone
      ? "flex w-full flex-wrap items-center gap-1.5"
      : "flex shrink-0 flex-wrap items-center gap-1.5",
  );
</script>

<!--
  Invariant: render no wrapper element when idle/completed so the parent scroll
  container's `:not(:has(> *))` empty check and direct-child `space-y-2` remain
  exact. Completed Stop is rendered outside the scroll area by the parent.
-->
{#if phase === "requesting" || phase === "requested"}
  <div
    role="status"
    data-testid="session-{kind}-status"
    data-stop-phase={stopPhaseAttr}
    data-restart-phase={restartPhaseAttr}
    class="flex items-center gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
  >
    <Icon name="loader-circle" size={14} class="shrink-0 motion-safe:animate-spin" />
    <span class="min-w-0 break-words [overflow-wrap:anywhere]">
      {#if kind === "restart"}
        Перезапускаем процесс сессии. Пауза очереди и текущий черновик сохранятся.
      {:else if phase === "requested"}
        Остановка процесса сессии получена. Ждём завершения работы, очередь на паузе, открытые запросы могут отмениться.
      {:else}
        Отправляем остановку процесса сессии. Остановится работа на момент получения команды, даже если начнётся следующий ход, очередь встанет на паузу, открытые запросы могут отмениться.
      {/if}
    </span>
  </div>
{:else if phase === "uncertain"}
  <div
    role="alert"
    data-testid="session-{kind}-error"
    data-stop-phase={stopPhaseAttr}
    data-restart-phase={restartPhaseAttr}
    class="{alertLayoutClass} rounded-xl border border-status-uncertain/40 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
  >
    <div class="{alertBodyClass} space-y-1">
      <div class="flex items-start gap-2">
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">
          {#if resyncing}
            Сверяем состояние сессии…
          {:else if error}
            {error}
          {:else if kind === "stop"}
            Нет подтверждения остановки — задержавшаяся команда всё ещё может остановить работу сессии.
          {:else}
            Связь оборвалась до подтверждения перезапуска процесса сессии. Команда могла задержаться и всё ещё способна перезапустить текущий процесс.
          {/if}
        </span>
      </div>
      <p class="pl-5 text-[0.6875rem] opacity-90">
        {kind === "stop"
          ? "Отказ от проверки не отменяет команду."
          : "Автоматический повтор не выполняется. Отказ от проверки не отменяет ранее отправленный перезапуск."}
      </p>
    </div>
    <div class={actionsRowClass}>
      {#if onReconcile}
        <Button
          variant="warning"
          size="xs"
          data-testid="{kind}-reconcile-btn"
          class={touchActionClass}
          disabled={resyncing}
          onclick={onReconcile}
        >
          <Icon name="refresh-cw" size={12} class={resyncing ? "motion-safe:animate-spin" : ""} />
          Сверить
        </Button>
      {/if}
      {#if onDismiss}
        <Button
          variant="ghost"
          size="xs"
          data-testid="{kind}-dismiss-btn"
          class={touchActionClass}
          onclick={onDismiss}
        >
          Отказаться от проверки
        </Button>
      {/if}
    </div>
  </div>
{:else if phase === "failed" && error}
  <div
    role="alert"
    data-testid="session-{kind}-error"
    data-stop-phase={stopPhaseAttr}
    data-restart-phase={restartPhaseAttr}
    class="{kind === 'stop'
      ? 'flex items-start justify-between gap-2'
      : alertLayoutClass} rounded-xl border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
  >
    <div
      class="flex {kind === 'stop'
        ? 'min-w-0 flex-1'
        : alertBodyClass} items-start gap-2"
    >
      <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">{error}</span>
    </div>
    {#if onDismiss}
      {#if kind === "stop"}
        <button
          type="button"
          aria-label="Скрыть ошибку остановки"
          onclick={onDismiss}
          class="inline-flex shrink-0 items-center justify-center rounded p-1 hover:bg-bg-hover cursor-pointer {isPhone
            ? 'h-11 w-11'
            : ''}"
        >
          <Icon name="x" size={12} />
        </button>
      {:else}
        <div class={actionsRowClass}>
          <Button
            variant="ghost"
            size="xs"
            data-testid="restart-dismiss-btn"
            class={touchActionClass}
            onclick={onDismiss}
          >
            Скрыть
          </Button>
        </div>
      {/if}
    {/if}
  </div>
{/if}
