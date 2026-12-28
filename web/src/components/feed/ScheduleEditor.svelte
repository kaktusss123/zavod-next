<script module lang="ts">
  import type { Schemas } from "../../gen/client.js";

  type View = Schemas["SessionSchedules"];
  type Rule = View["rules"][number];
  export type ScheduleDraft = { watch: boolean; base?: Rule; spec: Schemas["ScheduleSpec"] };

  export function scheduleDraft(rule?: Rule, newWatch = false): ScheduleDraft {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
    return {
      base: rule, watch: !!(rule?.watch || newWatch),
      spec: rule ? {
        ...rule.spec,
        at: rule.watch && !rule.nextAt ? "" : rule.spec.at,
        zone: rule.spec.zone || zone,
      } : {
        zone,
        at: "",
        daily: false, reason: "",
      },
    };
  }
</script>

<script lang="ts">
  import { isOpenSchedule, scheduleStates } from "../../lib/schedulePresentation.js";
  import Button from "../ui/Button.svelte";

  let { view, draft = $bindable(), busy, insert, replace, send }: {
    view: View;
    draft: ScheduleDraft;
    busy: boolean;
    insert?: (text: string) => Promise<void>;
    replace: (next?: ScheduleDraft) => void;
    send: (body: Schemas["ScheduleChange"]) => Promise<boolean>;
  } = $props();

  const current = $derived(view.rules.find(rule => rule.id === draft.base?.id));
  const conflict = $derived(!busy && draft.base && draft.base.revision !== current?.revision);
  const target = $derived(draft.spec.reviewUrl);
  const unlinked = $derived(draft.spec.reviewUrl && !view.reviewTargets.includes(draft.spec.reviewUrl));
  const tooLong = $derived([...draft.spec.reason].length > 4000);
  const disabled = $derived(busy || !!conflict || !!unlinked || (draft.watch && !target) || tooLong || !draft.spec.reason.trim());

  const fieldClass =
    "min-h-[34px] w-full min-w-0 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 text-xs text-text-primary transition-colors focus-visible:border-accent focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-focus-ring disabled:opacity-45";

  function save(event: SubmitEvent) {
    event.preventDefault();
    if (disabled || !view.enabled || view.archived) return;
    const { base, watch, spec } = draft;
    void send({
      action: base ? "edit" : watch ? "watch" : "create",
      ruleId: base?.id,
      expectedSeq: view.seq,
      spec: { ...spec, zone: spec.at ? spec.zone.trim() : "" },
    });
  }
</script>

<form onsubmit={save} class="schedule-editor">
  <fieldset disabled={busy} class="m-0 min-w-0 space-y-3 border-0 p-0">
    {#if draft.watch}
      <label class="grid gap-1.5 text-xs font-medium text-text-secondary">
        <span>Объект наблюдения</span>
        <select
          required
          disabled={!!draft.base}
          value={target ?? ""}
          class={fieldClass}
          onchange={(event) => {
            const value = event.currentTarget.value;
            draft.spec.reviewUrl = view.reviewTargets.includes(value) ? value : undefined;
          }}
        >
          <option disabled value="">Выберите PR</option>
          {#if unlinked}
            <option disabled selected value={draft.spec.reviewUrl}>Отвязан · {draft.spec.reviewUrl?.slice(19)}</option>
          {/if}
          {#each view.reviewTargets as url (url)}
            <option value={url}>Новое ревью · {url.slice(19)}</option>
          {/each}
        </select>
      </label>
      {#if draft.base && unlinked}
        <p class="text-xs leading-relaxed text-text-muted">Объект сохранённого наблюдения нельзя заменить.</p>
      {:else if !view.reviewTargets.length}
        <p class="text-xs leading-relaxed text-text-muted">Вручную привяжите GitHub PR к этому разговору.</p>
      {:else}
        <p class="text-xs leading-relaxed text-text-muted">Следим до отмены. Если указать срок и к нему ничего не изменится, напомним об этом один раз.</p>
        {#if draft.spec.reviewUrl}
          <p class="text-xs leading-relaxed text-text-muted">Проверяем GitHub раз в минуту. Учитываем новые опубликованные ревью другого автора на текущем коммите, до 100 ревью в PR. Комментарии в общей ленте не считаются ревью.</p>
        {/if}
      {/if}
    {:else if !draft.base?.continuation}
      <label class="grid gap-1.5 text-xs font-medium text-text-secondary">
        <span>Что проверить</span>
        <select bind:value={draft.spec.reviewUrl} class={fieldClass}>
          <option value={undefined}>Просто напомнить</option>
          {#if unlinked}<option disabled value={draft.spec.reviewUrl}>Связь с PR удалена</option>{/if}
          {#each view.reviewTargets as url (url)}
            <option value={url}>Ревью · {url.slice(19)}</option>
          {/each}
        </select>
      </label>
      {#if draft.spec.reviewUrl}
        <p class="text-xs leading-relaxed text-text-muted">Сигнал, если у текущей версии нет опубликованного ревью другого автора. Ошибки показываем отдельно.</p>
      {:else if !view.reviewTargets.length}
        <p class="text-xs leading-relaxed text-text-muted">Для проверки ревью вручную привяжите GitHub PR к сессии.</p>
      {/if}
    {/if}
    <label class="grid gap-1.5 text-xs font-medium text-text-secondary">
      <span>{draft.base?.continuation ? "Инструкция агенту" : "Текст уведомления"}</span>
      <textarea
        required
        rows={draft.base?.continuation ? 5 : 2}
        readonly={!!draft.base?.watch && !draft.base.continuation}
        placeholder="Например, проверить ответ команды"
        class="w-full min-w-0 rounded-md border border-border-default bg-bg-field p-2 text-xs text-text-primary transition-colors placeholder:text-text-faint focus-visible:border-accent focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-focus-ring disabled:opacity-45"
        bind:value={draft.spec.reason}
      ></textarea>
      {#if tooLong}<span role="alert" class="text-xs font-normal text-status-danger-text">Автоматизация не сохранена. Сократите текст до 4000 символов.</span>{/if}
    </label>
    <div class="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
      {#if !draft.watch}
        <label class="grid min-w-0 gap-1.5 text-xs font-medium text-text-secondary">
          <span>Повтор</span>
          <select
            value={draft.spec.daily ? "daily" : "once"}
            class={fieldClass}
            onchange={(event) => {
              draft.spec.daily = event.currentTarget.value === "daily";
              draft.spec.at = "";
            }}
          >
            <option value="once">Один раз</option>
            <option value="daily">Каждый день</option>
          </select>
        </label>
      {/if}
      <label class="grid min-w-0 gap-1.5 text-xs font-medium text-text-secondary {draft.watch ? 'sm:col-span-2' : ''}">
        <span>{draft.watch ? "Контрольный срок (необязательно)" : draft.spec.daily ? "Время" : "Дата и время"}</span>
        {#if draft.spec.daily}
          <input required type="time" step="1" class={fieldClass} bind:value={draft.spec.at} />
        {:else}
          <input required={!draft.watch} type="datetime-local" step="1" class={fieldClass} bind:value={draft.spec.at} />
        {/if}
      </label>
    </div>
    {#if !draft.watch || draft.spec.at}
      <label class="grid gap-1.5 text-xs font-medium text-text-secondary">
        <span>Часовой пояс</span>
        <input
          required
          list="schedule-timezones"
          placeholder="Europe/Moscow"
          class={fieldClass}
          bind:value={draft.spec.zone}
        />
      </label>
      <datalist id="schedule-timezones">
        {#each ["UTC", "Europe/Moscow", "Europe/Berlin", "Asia/Almaty"] as zone (zone)}
          <option value={zone}></option>
        {/each}
      </datalist>
    {/if}
    {#if draft.spec.daily}
      <p class="text-xs leading-relaxed text-text-muted">После перерыва машина проверит один раз. При переводе часов пропустит отсутствующее время и возьмёт первое из двух совпадений.</p>
    {/if}
    {#if unlinked}
      <div role="alert" class="rounded-md border border-status-danger-border bg-status-danger-soft px-3 py-2 text-xs text-status-danger-text">
        Связь с PR удалена.
        {draft.watch && draft.base ? "Для другого объекта создайте новое наблюдение." : "Выберите другое условие."}
      </div>
    {/if}
    {#if conflict}
      <div role="alert" class="space-y-2 rounded-lg border border-status-danger-border bg-status-danger-soft p-3 text-xs">
        <div class="font-medium text-status-danger-text">Автоматизация изменилась. Ваши правки сохранены в форме.</div>
        {#if current && isOpenSchedule(current)}
          {@const spent = current.watch && draft.base?.nextAt && !current.nextAt}
          {@const dropOldDeadline = spent && draft.spec.at === draft.base?.spec.at && draft.spec.zone === draft.base?.spec.zone}
          {#if spent}<div class="text-text-secondary">Контрольный срок уже снят. Наблюдение продолжается.</div>{/if}
          <details class="text-text-secondary">
            <summary class="cursor-pointer">На машине · {scheduleStates[current.state]}{current.nextAt ? " · " + current.spec.at + " " + current.spec.zone : ""}</summary>
            <p class="max-h-40 overflow-auto whitespace-pre-wrap">{current.spec.reason}</p>
            {#if current.spec.reviewUrl}<p>{current.spec.reviewUrl}</p>{/if}
          </details>
          {#if current.continuation === "waiting"}
            <div class="text-text-secondary">Дождитесь запуска агента, чтобы продолжить правку.</div>
          {:else if !current.watch || current.nextAt || current.continuation}
            <div class="flex flex-wrap gap-1.5 pt-1">
              <Button variant="secondary" size="xs" onclick={() => replace({
                ...draft, base: current, spec: dropOldDeadline ? { ...draft.spec, at: "" } : draft.spec,
              })}>Оставить мои правки</Button>
              <Button variant="ghost" size="xs" onclick={() => replace(scheduleDraft(current))}>Загрузить с машины</Button>
            </div>
          {/if}
        {:else}
          <div class="text-text-secondary">Эта автоматизация больше не действует.</div>
          <div class="flex flex-wrap gap-1.5 pt-1">
            {#if draft.base?.continuation}
              <Button variant="secondary" size="xs" disabled={!insert || !draft.spec.reason.trim()} onclick={() => insert?.(draft.spec.reason + "\n\n")}>Вернуть текст в чат</Button>
            {:else}
              <Button variant="secondary" size="xs" onclick={() => replace({ ...draft, base: undefined })}>Создать как новую</Button>
            {/if}
          </div>
        {/if}
      </div>
    {/if}
    <div class="flex flex-wrap items-center gap-2 border-t border-border-subtle pt-3">
      <Button type="submit" variant="primary" size="md" {disabled}>Сохранить</Button>
      <Button type="button" variant="ghost" size="md" disabled={busy} onclick={() => replace()}>К списку</Button>
    </div>
  </fieldset>
</form>

<style>
  .schedule-editor input,
  .schedule-editor select {
    color-scheme: dark;
  }

  @media (pointer: coarse) {
    .schedule-editor input,
    .schedule-editor select {
      min-height: 44px;
    }
  }
</style>
