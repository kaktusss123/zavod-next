<script lang="ts">
  import { Dialog } from "bits-ui";
  import { untrack } from "svelte";
  import type { Schemas, SessionSummary } from "../../gen/client.js";
  import { ApiError, type ZavodApi } from "../../lib/api.js";
  import Icon from "../ui/Icon.svelte";

  type ScheduleView = Schemas["SessionSchedules"];
  type Rule = ScheduleView["rules"][number];
  type Change = Schemas["ScheduleChange"];
  let { api, summary, epoch, owner, online, compact }: {
    api: Pick<ZavodApi, "getSessionSchedules" | "changeSchedule">;
    summary: SessionSummary;
    epoch?: string;
    owner: string;
    online: boolean;
    compact: boolean;
  } = $props();

  const states = { active: "Включено", paused: "На паузе", completed: "Завершено", cancelled: "Отменено" };
  const outcomes: Record<string, string> = {
    reviewed: "Ревью получено",
    missing: "Нет ревью текущей версии",
    reminder: "Напоминание",
    unavailable: "Не удалось проверить ревью",
  };
  let open = $state(false);
  let view = $state<ScheduleView>();
  let busy = $state(false);
  let error = $state("");
  let draft = $state<{ base?: Rule; spec: Schemas["ScheduleSpec"] }>();
  let readVersion = 0;
  let historyTitle = $state<HTMLHeadingElement>();
  const supported = $derived(summary.scheduleSeq !== undefined && !!epoch);
  const alert = $derived(online ? summary.scheduleAlert : undefined);
  const canSchedule = $derived(view?.enabled && !view.archived);

  const current = $derived(view?.rules.find((rule) => rule.id === draft?.base?.id));
  const conflict = $derived(draft?.base && draft.base.revision !== current?.revision);
  const unlinked = $derived(draft?.spec.reviewUrl && !view?.reviewTargets.includes(draft.spec.reviewUrl));
  const live = (rule: Rule) => rule.state === "active" || rule.state === "paused";
  const openRules = $derived(view?.rules.filter(live) ?? []);
  const alerts = $derived(view?.rules.filter((rule) => !live(rule) && rule.alert) ?? []);
  const cancelled = $derived(view?.rules.filter((rule) => rule.state === "cancelled" && !rule.alert) ?? []);

  function formatTime(iso: string, timeZone?: string) {
    try {
      return new Date(iso).toLocaleString("ru-RU", {
        timeZone, dateStyle: "medium", timeStyle: "medium",
      });
    } catch {
      // The node may have newer time zone data than the browser.
      return iso;
    }
  }

  async function load() {
    if (!api.getSessionSchedules || !open || !online || !supported) return;
    const token = ++readVersion;
    const { nodeId, id } = summary;
    try {
      const data = await api.getSessionSchedules(nodeId, id);
      if (token !== readVersion) return;
      if (data.nodeId !== nodeId || data.nodeEpoch !== epoch || data.sessionId !== id || data.seq < (summary.scheduleSeq ?? 0)) {
        throw new Error("stale owner");
      }
      view = data;
    } catch {
      if (token === readVersion) {
        view = undefined;
        error = "Не удалось получить состояние с машины. Повторите сверку.";
      }
    }
  }

  const readKey = $derived(open && online && supported && JSON.stringify([
    summary.scheduleSeq, summary.archivedAt, summary.changeRequests?.map((link) => [link.source, link.url]),
  ]));
  $effect(() => {
    if (readKey) {
      untrack(() => { void load(); });
    } else {
      readVersion++;
      view = undefined;
      error = "";
      if (!open) draft = undefined;
    }
  });

  function startEdit(rule?: Rule) {
    if (!view) return;
    error = "";
    draft = {
      base: rule,
      spec: rule ? { ...rule.spec } : {
        zone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC",
        at: "", daily: false, reason: "",
      },
    };
  }

  async function change(action: Change["action"], rule?: Rule) {
    if (!api.changeSchedule || !view || busy || !online || !supported) return;
    if ((action === "create" || action === "edit") && (!draft || conflict || unlinked || !canSchedule)) return;
    busy = true;
    error = "";
    const body: Change = { action, expectedSeq: view.seq, ruleId: rule?.id };
    if ((action === "create" || action === "edit") && draft) {
      body.spec = { ...draft.spec, reason: draft.spec.reason.trim(), zone: draft.spec.zone.trim() };
      body.ruleId = draft.base?.id;
    }
    try {
      await api.changeSchedule(summary.nodeId, summary.id, body);
      draft = undefined;
    } catch (err) {
      if (err instanceof ApiError && err.status === 400) {
        if (err.message.includes("time zone")) error = "Неизвестный часовой пояс. Укажите, например, Europe/Moscow.";
        else if (err.message.includes("ambiguous")) error = "Это время повторяется при переводе часов. Выберите другое время.";
        else error = "Проверьте дату и время. Разовый срок должен быть в будущем и существовать в выбранном часовом поясе.";
      } else if (err instanceof ApiError && err.isForbidden) {
        error = "Нет разрешения. Проверьте настройки и связь с запросом на ревью.";
      } else if (err instanceof ApiError && err.isConflict) {
        error = "Данные изменились или достигнут предел в 32 поручения и сигнала. Сверьте список.";
      } else {
        error = "Исход команды неизвестен. Проверьте состояние перед повтором.";
      }
    } finally {
      await load();
      busy = false;
    }
  }
</script>

<Dialog.Root bind:open>
  <Dialog.Trigger
    aria-label={alert ? `Поручения. ${outcomes[alert]}` : "Поручения"}
    data-testid="session-schedules"
    class="relative inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md text-xs hover:bg-white/5 {compact ? 'h-11 w-11' : 'h-7 px-2'} {alert === 'unavailable' ? 'text-status-danger' : alert ? 'text-accent' : 'text-text-secondary'}"
  >
    <Icon name="bell" size={16} />
    {#if !compact}Поручения{/if}
    {#if alert}<span class="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-current"></span>{/if}
  </Dialog.Trigger>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 bg-black/60 backdrop-blur-[1px]" style="z-index: var(--zavod-z-modal)" />
    <Dialog.Content
      data-testid="schedule-dialog"
      class="fixed top-1/2 left-1/2 flex max-h-[calc(100dvh-24px)] w-[min(520px,calc(100vw-24px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-panel text-[13px] text-text-primary shadow-2xl"
      style="z-index: var(--zavod-z-modal)"
    >
      <div class="flex shrink-0 items-center justify-between gap-3 border-b border-border-subtle px-4 py-3">
        <div class="min-w-0">
          <Dialog.Title class="text-base font-semibold">Поручения</Dialog.Title>
          <Dialog.Description class="truncate text-xs text-text-secondary">{owner} · {summary.title || summary.id}</Dialog.Description>
        </div>
        <Dialog.Close class="grid h-9 w-9 shrink-0 cursor-pointer place-items-center rounded-md hover:bg-white/5" aria-label="Закрыть"><Icon name="x" size={16} /></Dialog.Close>
      </div>
      <div class="schedule-body min-h-0 space-y-4 overflow-y-auto p-4 [overflow-wrap:anywhere]">
        {#if !online}
          <p role="status">Нет связи с машиной. Состояние поручений неизвестно.</p>
        {:else if !supported}
          <p>На этой машине поручения недоступны. Обновите Завод.</p>
        {:else}
          {#if error}
            <div role="alert" class="text-status-danger">{error}</div>
            {#if !view}<button onclick={() => { error = ""; void load(); }}>Обновить список</button>{/if}
          {/if}
          {#if view}
            {#if view.archived}<p>Сессия в архиве. Проверки приостановлены.</p>{/if}
            {#if draft && canSchedule}
              <form class="space-y-3" onsubmit={(event) => { event.preventDefault(); void change(draft?.base ? "edit" : "create"); }}>
                <label>Что проверить
                  <select bind:value={draft.spec.reviewUrl}>
                    <option value={undefined}>Просто напомнить</option>
                    {#if unlinked}<option disabled value={draft.spec.reviewUrl}>Связь с PR удалена</option>{/if}
                    {#each view.reviewTargets as url (url)}
                      <option value={url}>Ревью · {url.slice(19)}</option>
                    {/each}
                  </select>
                </label>
                {#if draft.spec.reviewUrl}
                  <p>Сигнал, если у текущей версии нет опубликованного ревью другого автора. Ошибки показываем отдельно.</p>
                {:else if !view.reviewTargets.length}
                  <p>Для проверки ревью вручную привяжите GitHub PR к сессии.</p>
                {/if}
                <label>Причина
                  <input required maxlength="300" placeholder="Например, проверить ответ команды" bind:value={draft.spec.reason} />
                </label>
                <div class="flex flex-wrap gap-2">
                  <label class="min-w-0 flex-auto">Повтор
                    <select value={draft.spec.daily ? "daily" : "once"} onchange={(event) => {
                      if (!draft) return;
                      draft.spec.daily = event.currentTarget.value === "daily";
                      draft.spec.at = "";
                    }}>
                      <option value="once">Один раз</option>
                      <option value="daily">Каждый день</option>
                    </select>
                  </label>
                  <label class="min-w-0 flex-auto">{draft.spec.daily ? "Время" : "Дата и время"}
                    {#if draft.spec.daily}
                      <input required type="time" step="1" bind:value={draft.spec.at} />
                    {:else}
                      <input required type="datetime-local" step="1" bind:value={draft.spec.at} />
                    {/if}
                  </label>
                </div>
                <label>Часовой пояс
                  <input required list="schedule-timezones" placeholder="Europe/Moscow" bind:value={draft.spec.zone} />
                </label>
                <datalist id="schedule-timezones">
                  {#each ["UTC", "Europe/Moscow", "Europe/Berlin", "Asia/Almaty"] as zone (zone)}
                    <option value={zone}></option>
                  {/each}
                </datalist>
                {#if draft.spec.daily}<p>После перерыва машина проверит один раз. При переводе часов пропустит отсутствующее время и возьмёт первое из двух совпадений.</p>{/if}
                {#if unlinked}<div role="alert" class="text-status-danger">Связь с PR удалена. Выберите другое условие.</div>{/if}
                {#if conflict}
                  <div role="alert" class="space-y-2 rounded-lg border border-status-danger/50 p-3">
                    <div class="text-status-danger">Поручение изменилось. Ваши правки сохранены в форме.</div>
                    {#if current && live(current)}
                      <div>Теперь на машине · {current.spec.reason} · {states[current.state]} · {current.spec.at} · {current.spec.zone} · {current.spec.reviewUrl || "Напоминание"}</div>
                      <button type="button" onclick={() => { if (draft) draft.base = current; error = ""; }}>Оставить мои правки</button>
                      <button type="button" onclick={() => startEdit(current)}>Загрузить с машины</button>
                    {:else}
                      <div>Это поручение больше не действует.</div>
                      <button type="button" onclick={() => { if (draft) draft.base = undefined; error = ""; }}>Создать как новое</button>
                    {/if}
                  </div>
                {/if}
                <div class="flex flex-wrap gap-2">
                  <button type="submit" class="primary" disabled={busy || !draft.spec.reason.trim() || !!conflict || !!unlinked}>Сохранить</button>
                  <button type="button" disabled={busy} onclick={() => { draft = undefined; error = ""; }}>К списку</button>
                </div>
              </form>
            {:else}
              <p>Только уведомления в этой сессии. Без вызовов модели.</p>
              {#if !view.enabled}
                <p>При включении агент через MCP сможет управлять напоминаниями и проверками ревью для вручную привязанных GitHub PR.</p>
              {/if}
              <div class="flex flex-wrap gap-2">
                {#if canSchedule}<button class="primary" disabled={busy} onclick={() => startEdit()}>Новое поручение</button>{/if}
                <button disabled={busy || (!view.enabled && view.archived)} onclick={() => change(view?.enabled ? "disable" : "enable")}>
                  {view.enabled ? "Выключить поручения" : "Включить поручения"}
                </button>
                {#if view.results.length || cancelled.length}
                  <button onclick={() => historyTitle?.focus()}>К истории</button>
                {/if}
              </div>
              {#if !view.enabled && openRules.length}<p>Проверки выключены. При включении просроченные поручения сработают по одному разу.</p>{/if}
              {#each [...openRules, ...alerts] as rule (rule.id)}
                <section class="space-y-1.5 rounded-lg border border-border-default p-3">
                  <div class="flex items-start justify-between gap-2">
                    <h3 class="font-medium">{rule.spec.reason}</h3>
                    {#if rule.state !== "completed"}
                      <span class="shrink-0 text-xs text-text-secondary">{rule.state === "active" && !canSchedule ? "Приостановлено" : states[rule.state]}</span>
                    {/if}
                  </div>
                  {#if rule.spec.reviewUrl}<p>{rule.spec.reviewUrl}</p>{/if}
                  <p>{rule.spec.daily ? "Ежедневно" : "Разово"} · {rule.spec.at.replace("T", " ")} · {rule.spec.zone}</p>
                  {#if rule.nextAt && rule.state === "active" && canSchedule}
                    <p>Следующая проверка · {formatTime(rule.nextAt, rule.spec.zone)}</p>
                  {/if}
                  {#if rule.alert}
                    <div class={rule.alert === "unavailable" ? "text-status-danger" : "text-accent"}>{outcomes[rule.alert]}</div>
                  {/if}
                  <div class="flex flex-wrap gap-1.5 pt-1">
                    {#if rule.alert}<button disabled={busy} onclick={() => change("dismiss", rule)}>Скрыть сигнал</button>{/if}
                    {#if live(rule)}
                      {#if canSchedule}
                        <button disabled={busy} onclick={() => startEdit(rule)}>Изменить</button>
                        <button disabled={busy} onclick={() => change(rule.state === "active" ? "pause" : "resume", rule)}>{rule.state === "active" ? "Пауза" : "Возобновить"}</button>
                      {/if}
                      <button disabled={busy} onclick={() => change("cancel", rule)}>Отменить</button>
                    {/if}
                  </div>
                </section>
              {/each}
              {#if view.results.length || cancelled.length}
                <h3 class="font-medium" bind:this={historyTitle} tabindex="-1">История · время на этом устройстве</h3>
                {#each view.results as result (`${result.ruleId}:${result.checkedAt}`)}
                  <section class="space-y-1 border-t border-border-subtle pt-2">
                    <h4 class={result.outcome === "unavailable" ? "text-status-danger" : "font-medium"}>{result.reason} · {outcomes[result.outcome]}</h4>
                    <p>{formatTime(result.checkedAt)} · срок {formatTime(result.dueAt)}</p>
                    {#if result.reviewUrl}<p>{result.reviewUrl} {result.head?.slice(0, 8) ?? ""}</p>{/if}
                  </section>
                {/each}
                {#if cancelled.length}
                  <details>
                    <summary class="cursor-pointer">Отменены · {cancelled.length}</summary>
                    {#each cancelled as rule (rule.id)}
                      <p>{rule.spec.reason} · {rule.spec.at} · {rule.spec.zone}</p>
                    {/each}
                  </details>
                {/if}
              {/if}
            {/if}
          {:else if !error}
            <p role="status">Сверяем поручения…</p>
          {/if}
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  .schedule-body p { color: var(--color-text-secondary); font-size: 0.8rem; line-height: 1.45; }
  .schedule-body label { display: grid; gap: 5px; }
  .schedule-body button, .schedule-body input, .schedule-body select {
    min-height: 34px;
    border: 1px solid var(--color-border-default);
    border-radius: 7px;
    background-color: var(--color-bg-panel);
    padding: 6px 10px;
    font-size: 0.8125rem;
  }
  .schedule-body input, .schedule-body select { min-width: 0; width: 100%; color-scheme: dark; }
  .schedule-body button { cursor: pointer; }
  .schedule-body button:disabled { cursor: default; opacity: .5; }
  .schedule-body button:hover:not(:disabled) { background-color: var(--color-bg-hover); }
  .schedule-body .primary { color: var(--color-accent); border-color: currentColor; }
  @media (pointer: coarse) {
    .schedule-body button, .schedule-body input, .schedule-body select { min-height: 44px; }
  }
</style>
