<script module lang="ts">
  import type { Schemas } from "../../gen/client.js";

  type View = Schemas["SessionSchedules"];
  type Rule = View["rules"][number];
  export type ScheduleDraft = { watch: boolean; base?: Rule; spec: Schemas["ScheduleSpec"] };

  export function scheduleDraft(rule?: Rule, newWatch?: View): ScheduleDraft {
    const now = new Date();
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
    return {
      base: rule, watch: !!(rule?.watch || newWatch),
      spec: rule ? {
        ...rule.spec,
        at: rule.watch && !rule.nextAt ? "" : rule.spec.at,
        zone: rule.spec.zone || zone,
      } : {
        zone,
        // Older owners require a local deadline for every watch.
        at: newWatch && !newWatch.supportsContinuation
          ? new Date(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate() + 1, 9)).toISOString().slice(0, 16)
          : "",
        daily: false, reason: "",
      },
    };
  }
</script>

<script lang="ts">
  import { isOpenSchedule, scheduleStates } from "../../lib/schedulePresentation.js";

  let { view, draft = $bindable(), busy, insert, replace, send }: {
    view: View;
    draft: ScheduleDraft;
    busy: boolean;
    insert?: (text: string) => Promise<void>;
    replace: (next?: ScheduleDraft) => void;
    send: (body: Schemas["ScheduleChange"]) => Promise<boolean>;
  } = $props();

  const current = $derived(view.rules.find(rule => rule.id === draft.base?.id));
  const optionalDeadline = $derived(draft.watch && view.supportsContinuation);
  const conflict = $derived(!busy && draft.base && draft.base.revision !== current?.revision);
  const target = $derived(draft.spec.bindingId || draft.spec.reviewUrl);
  const unlinked = $derived(draft.spec.reviewUrl && !view.reviewTargets.includes(draft.spec.reviewUrl));
  const noProject = $derived(draft.spec.bindingId && !view.gitTargets?.some(p => p.bindingId === draft.spec.bindingId));
  const tooLong = $derived([...draft.spec.reason].length > 4000);
  const disabled = $derived(busy || !!conflict || !!unlinked || !!noProject || (draft.watch && !target) || tooLong || !draft.spec.reason.trim());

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

<form onsubmit={save}>
  <fieldset disabled={busy} class="m-0 min-w-0 space-y-3 border-0 p-0">
    {#if draft.watch}
      <label>Объект наблюдения
        <select required disabled={!!draft.base} value={target ?? ""} onchange={(event) => {
          const value = event.currentTarget.value;
          draft.spec.reviewUrl = view.reviewTargets.includes(value) ? value : undefined;
          draft.spec.bindingId = draft.spec.reviewUrl ? undefined : value;
        }}>
          <option disabled value="">Выберите проект или PR</option>
          {#if noProject}
            <option disabled selected value={draft.spec.bindingId}>Отсоединён · {draft.base?.watch?.projectName ?? "Проект Git"}</option>
          {:else if unlinked}
            <option disabled selected value={draft.spec.reviewUrl}>Отвязан · {draft.spec.reviewUrl?.slice(19)}</option>
          {/if}
          {#each view.gitTargets ?? [] as project (project.bindingId)}
            <option value={project.bindingId}>Git HEAD · {project.name}</option>
          {/each}
          {#each view.reviewTargets as url (url)}
            <option value={url}>Новое ревью · {url.slice(19)}</option>
          {/each}
        </select>
      </label>
      {#if draft.base && (noProject || unlinked)}
        <p>Объект сохранённого наблюдения нельзя заменить.</p>
      {:else if !view.gitTargets?.length && !view.reviewTargets.length}
        <p>Присоедините проект Git или вручную привяжите GitHub PR к этому разговору.</p>
      {:else}
        <p>Следим до отмены. Если указать срок и к нему ничего не изменится, напомним об этом один раз.</p>
        {#if !draft.base && !view.analysisOnly && view.supportsPlaybooks}
          <p>Сейчас сохраним только наблюдение. Авторазбор можно разрешить отдельно в карточке наблюдения.</p>
        {/if}
        {#if draft.spec.reviewUrl}
        <p>Проверяем GitHub раз в минуту. Учитываем новые опубликованные ревью другого автора на текущем коммите, до 100 ревью в PR. Комментарии в общей ленте не считаются ревью.</p>
        {:else if draft.spec.bindingId}
          <p>Сверяем текущий HEAD раз в 10 секунд. Промежуточные изменения могут пройти между проверками.</p>
          {#if insert && !view.analysisOnly && !draft.base?.continuation}
            <p>Для проверки кода оставьте сигнал без авторазбора. В истории нажмите «Добавить версию в черновик» и попросите рабочего агента проверить коммит.</p>
          {/if}
        {/if}
      {/if}
      {#if !draft.base && (view.inboxTargets?.length ?? 0) > (view.gitTargets?.length ?? 0)}
        <p>Если Git появился в папке позже, отсоедините проект и присоедините его снова.</p>
      {/if}
    {:else if !draft.base?.continuation}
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
    {/if}
    <label>{draft.base?.continuation ? "Поручение агенту в этом разговоре" : "Причина"}
      <textarea required rows={draft.base?.continuation ? 5 : 2} readonly={!!draft.base?.watch && !draft.base.continuation}
        placeholder="Например, проверить ответ команды" bind:value={draft.spec.reason}></textarea>
      {#if tooLong}<span role="alert" class="text-status-danger">Поручение не сохранено. Сократите текст до 4000 символов.</span>{/if}
    </label>
    <div class="flex flex-wrap gap-2">
      {#if !draft.watch}
        <label class="min-w-0 flex-auto">Повтор
          <select value={draft.spec.daily ? "daily" : "once"} onchange={(event) => {
            draft.spec.daily = event.currentTarget.value === "daily";
            draft.spec.at = "";
          }}>
            <option value="once">Один раз</option>
            <option value="daily">Каждый день</option>
          </select>
        </label>
      {/if}
      <label class="min-w-0 flex-auto">{optionalDeadline ? "Контрольный срок (необязательно)" : draft.watch ? "Контрольный срок" : draft.spec.daily ? "Время" : "Дата и время"}
        {#if draft.spec.daily}
          <input required type="time" step="1" bind:value={draft.spec.at} />
        {:else}
          <input required={!optionalDeadline} type="datetime-local" step="1" bind:value={draft.spec.at} />
        {/if}
      </label>
    </div>
    {#if !optionalDeadline || draft.spec.at}
      <label>Часовой пояс
        <input required list="schedule-timezones" placeholder="Europe/Moscow" bind:value={draft.spec.zone} />
      </label>
      <datalist id="schedule-timezones">
        {#each ["UTC", "Europe/Moscow", "Europe/Berlin", "Asia/Almaty"] as zone (zone)}
          <option value={zone}></option>
        {/each}
      </datalist>
    {/if}
    {#if draft.spec.daily}<p>После перерыва машина проверит один раз. При переводе часов пропустит отсутствующее время и возьмёт первое из двух совпадений.</p>{/if}
    {#if noProject || unlinked}
      <div role="alert" class="text-status-danger">
        {noProject ? "Проект отсоединён." : "Связь с PR удалена."}
        {draft.watch && draft.base ? "Для другого объекта создайте новое наблюдение." : "Выберите другое условие."}
      </div>
    {/if}
    {#if conflict}
      <div role="alert" class="space-y-2 rounded-lg border border-status-danger/50 p-3">
        <div class="text-status-danger">Поручение изменилось. Ваши правки сохранены в форме.</div>
        {#if current && isOpenSchedule(current)}
          {@const spent = current.watch && draft.base?.nextAt && !current.nextAt}
          {@const dropOldDeadline = spent && draft.spec.at === draft.base?.spec.at && draft.spec.zone === draft.base?.spec.zone}
          {#if spent}<div>Контрольный срок уже снят. Наблюдение продолжается.</div>{/if}
          <div>Теперь на машине · {current.spec.reason} · {scheduleStates[current.state]} · {current.nextAt ? current.spec.at + " " + current.spec.zone + " · " : ""}{current.spec.reviewUrl || current.watch?.projectName || "Напоминание"}</div>
          {#if current.continuation === "waiting"}
            <div>Дождитесь запуска поручения, чтобы продолжить правку.</div>
          {:else if !current.watch || current.nextAt || current.continuation}
            <button type="button" onclick={() => replace({
              ...draft, base: current, spec: dropOldDeadline ? { ...draft.spec, at: "" } : draft.spec,
            })}>Оставить мои правки</button>
            <button type="button" onclick={() => replace(scheduleDraft(current))}>Загрузить с машины</button>
          {/if}
        {:else}
          <div>Это поручение больше не действует.</div>
          {#if draft.base?.continuation}
            <button type="button" disabled={!insert || !draft.spec.reason.trim()} onclick={() => insert?.(draft.spec.reason + "\n\n")}>Вернуть текст в чат</button>
          {:else}
            <button type="button" onclick={() => replace({ ...draft, base: undefined })}>Создать как новое</button>
          {/if}
        {/if}
      </div>
    {/if}
    {#if current?.analysis && !current.analysis.revoked && current.analysis.remaining}
      <div class="text-status-warning">Сохранение отключит авторазбор, даже если изменился только срок. Чтобы возобновить разборы, дайте разрешение заново.</div>
    {/if}
    <div class="flex flex-wrap gap-2">
      <button type="submit" class="primary" {disabled}>Сохранить</button>
      <button type="button" disabled={busy} onclick={() => replace()}>К списку</button>
    </div>
  </fieldset>
</form>
