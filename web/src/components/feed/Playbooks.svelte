<script lang="ts">
  import type { Schemas } from "../../gen/client.js";

  type View = Schemas["SessionSchedules"];
  type Rule = View["rules"][number];
  type Book = Schemas["Playbook"];
  type Change = Schemas["ScheduleChange"];
  let {
    view,
    owner,
    title,
    busy,
    reasons,
    send,
    formatTime,
    draft = $bindable<Book | undefined>(),
    schedule = $bindable<{ spec: Schemas["ScheduleSpec"]; base?: Rule } | undefined>(),
  }: {
    view: View;
    owner: string;
    formatTime: (iso: string, timeZone?: string) => string;
    title: string;
    busy: boolean;
    reasons: Record<string, string>;
    send: (body: Change) => Promise<boolean>;
    draft?: Book;
    schedule?: { spec: Schemas["ScheduleSpec"]; base?: Rule };
  } = $props();

  let once = $state<Book>();
  let limits = $state<Record<string, number>>({});
  const enabled = $derived(view.enabled && !view.archived);
  const rules = $derived(view.rules.filter(r => r.instruction && (r.state !== "cancelled" || r.alert)));
  const project = (id?: string) => view.inboxTargets?.find(p => p.bindingId === id)?.name;
  const current = (id?: string) => view.playbooks.find(b => b.id === id);

  function edit(book?: Book) {
    once = undefined;
    schedule = undefined;
    draft = book ? {id: book.id, version: book.version, name: book.name, text: book.text} : {name:"", text:""};
  }

  function prepare(book: Book, rule?: Rule, asNew = false) {
    draft = once = undefined;
    schedule = {
      base: asNew ? undefined : rule,
      spec: {
        reason: rule?.spec.reason ?? book.name,
        at: rule?.spec.at ?? "09:00",
        daily: true,
        zone: rule?.spec.zone ?? (Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"),
        bindingId: rule?.spec.bindingId,
        playbookId: book.id, playbookVersion: book.version,
      },
    };
  }

  async function submit(command: Omit<Change, "expectedSeq">) {
    if (await send({ ...command, expectedSeq: view.seq })) {
      if (command.action === "save_playbook") draft = undefined;
      else if (command.action === "run_playbook") once = undefined;
      else if (command.action === "create" || command.action === "edit") schedule = undefined;
    }
  }
</script>

{#snippet terms(book: Book, binding?: string)}
  <strong>{book.name} · v{book.version}</strong>
  <div class="whitespace-pre-wrap rounded-md bg-white/5 p-2">{book.text}</div>
  <p>{owner} · {title} · Pi · {view.analysisTarget?.modelId} · {view.analysisTarget?.thinkingLevel} · {view.analysisTarget?.endpoint}</p>
  {#if binding}
    <p>{project(binding) ?? "Проект отсоединён"} / zavod-inbox.json · уже имеющиеся и будущие новые ID. До двух за проверку. Для каждого отдельный разговор на этой машине. Лимит правила ограничивает и переданные ходы, и число созданных фоновых разговоров (до 10). Модели передаются инструкция и одна запись целиком, без истории владельца и подключения проекта.</p>
  {:else}
    <p>Передадим инструкцию вместе с историей этого разговора. Он останется в режиме «Только анализ» и для ручного ввода, даже после отзыва.</p>
  {/if}
  <p>Без инструментов, команд и MCP. Переданный ход может быть платным, остановка не возвращает расход.</p>
{/snippet}

<section class="space-y-2 border-t border-border-subtle pt-3" aria-label="Инструкции">
  <div class="flex items-center justify-between gap-2">
    <h3 class="font-medium">Инструкции · {view.playbooks.length}</h3>
    {#if !view.archived}
      <button disabled={busy} onclick={() => edit()}>Новая инструкция</button>
    {/if}
  </div>
  {#if draft}
    {@const latest = current(draft.id)}
    {@const conflict = draft.id && latest?.version !== draft.version}
    <form onsubmit={e => { e.preventDefault(); if (!conflict) void submit({action:"save_playbook",playbook:draft}); }}>
      <fieldset disabled={busy} class="m-0 min-w-0 space-y-2 border-0 p-0">
        <label>Название<input required maxlength="100" bind:value={draft.name} /></label>
        <label>Текст инструкции<textarea required rows="4" maxlength="4000" bind:value={draft.text}></textarea></label>
        <p>Сохранение не запускает Pi. В действующих правилах останется прежняя редакция.</p>
        {#if conflict}
          <p role="alert">Редакция изменилась. Ваш черновик остался в форме.</p>
          {#if latest}
            {#key latest.version}
              <details class="space-y-2">
                <summary class="cursor-pointer py-1 text-accent">Сравнить с v{latest.version} · {latest.name}</summary>
                <div class="max-h-40 overflow-auto whitespace-pre-wrap rounded-md bg-white/5 p-2">{latest.text}</div>
                <p>В следующую редакцию войдут название и текст из формы. Перенесите нужные изменения вручную.</p>
                <button type="button" onclick={() => { if (draft) draft.version = latest.version; }}>Править поверх v{latest.version}</button>
              </details>
            {/key}
          {/if}
          <button type="button" onclick={() => { if (draft) draft = {name:draft.name, text:draft.text}; }}>Как новую</button>
        {:else}
          <button class="primary" disabled={busy || !draft.text.trim() || !draft.name.trim()}>Сохранить инструкцию</button>
        {/if}
        <button type="button" onclick={() => draft = undefined}>Закрыть форму</button>
      </fieldset>
    </form>
  {:else if once}
    <div class="space-y-2">
      {@render terms(once)}
      <p>Ровно один ход сейчас, без очереди. Поручения и лимиты расписаний не изменятся.</p>
      {#if !once.runPlan || once.runPlan !== current(once.id)?.runPlan}
        <p role="alert">Условия изменились. Выберите инструкцию заново.</p>
      {:else}
        <button class="primary" disabled={busy} onclick={() => submit({action:"run_playbook",playbookId:once?.id,playbookVersion:once?.version,plan:once?.runPlan})}>Подтвердить один ход</button>
      {/if}
      <button onclick={() => once = undefined}>Назад</button>
    </div>
  {:else if schedule}
    {@const spec = schedule.spec}
    {@const detached = !!spec.bindingId && !project(spec.bindingId)}
    {@const stale = current(spec.playbookId)?.version !== spec.playbookVersion || (schedule.base && view.rules.find(r=>r.id===schedule?.base?.id)?.revision !== schedule.base.revision)}
    <form onsubmit={e => { e.preventDefault(); if (detached || stale) return; void submit({action:schedule?.base ? "edit" : "create",ruleId:schedule?.base?.id,spec}); }}>
      <fieldset disabled={busy} class="m-0 min-w-0 space-y-2 border-0 p-0">
        <strong>{current(spec.playbookId)?.name} · v{spec.playbookVersion}</strong>
        <label>Название правила<input required maxlength="300" bind:value={spec.reason} /></label>
        <label>Где выполнять
          {#key detached}
          <select disabled={!!schedule.base} value={spec.bindingId ?? ""} onchange={e => spec.bindingId = e.currentTarget.value || undefined}>
            {#if detached}<option disabled selected value={spec.bindingId}>Проект отсоединён</option>{/if}
            <option value="">В этом разговоре, без файла</option>
            {#each view.inboxTargets ?? [] as p (p.bindingId)}
              <option value={p.bindingId}>Новые задачи · {p.name} / zavod-inbox.json</option>
            {/each}
          </select>
          {/key}
        </label>
        <div class="grid grid-cols-2 gap-2">
          <label>Ежедневно в<input type="time" step="1" required bind:value={spec.at} /></label>
          <label>Часовой пояс<input required bind:value={spec.zone} /></label>
        </div>
        <p>Сохраним на паузе. Для запуска потребуется отдельное разрешение. После перерыва проверим один раз.</p>
        {#if detached}<p role="alert">Проект отсоединён. {schedule.base ? "Создайте новое правило для другого объекта." : "Выберите место запуска заново."}</p>{/if}
        {#if stale}<p role="alert">Условия изменились, откройте правило заново.</p>{/if}
        <button class="primary" disabled={busy || !enabled || detached || !!stale || !spec.reason.trim()}>Сохранить на паузе</button>
        <button type="button" onclick={() => schedule = undefined}>Назад</button>
      </fieldset>
    </form>
  {:else}
    {#if view.analysisReason && view.playbooks.length}<p>Запуск недоступен · {reasons[view.analysisReason] ?? view.analysisReason}</p>{/if}
    {#each view.playbooks as book (book.id)}
      <div class="space-y-1.5">
        <details>
          <summary class="cursor-pointer">{book.name} · v{book.version}</summary>
          <div class="whitespace-pre-wrap py-1">{book.text}</div>
        </details>
        {#if !view.archived}
          <div class="flex flex-wrap gap-1">
            <button disabled={busy || !book.runPlan} onclick={() => once = book}>Выполнить один раз</button>
            {#if enabled}<button disabled={busy} onclick={() => prepare(book)}>Ежедневно</button>{/if}
            <button disabled={busy} onclick={() => edit(book)}>Изменить текст</button>
          </div>
        {/if}
      </div>
    {/each}
  {/if}

  {#each rules as rule (rule.id)}
    {@const book = rule.instruction!}
    {@const latest = current(book.id)}
    {@const file = rule.spec.bindingId}
    {@const active = rule.state === "active"}
    {@const grant = rule.analysis}
    {@const check = rule.lastCheck}
    {@const plan = rule.analysisPlan}
    {@const used = grant ? grant.limit - grant.remaining : 0}
    {@const reserved = grant?.reserved ?? 0}
    {@const created = grant?.created ?? 0}
    {@const available = grant && !grant.revoked ? Math.max(0, grant.remaining - reserved) : 0}
    {@const exhausted = !!grant && !grant.revoked && grant.remaining <= 0 && reserved === 0}
    {@const maxReached = used >= 10}
    <section id={"schedule-rule-"+rule.id} class="space-y-1.5 rounded-lg border border-border-default p-3">
      <h4 class="font-medium">{rule.spec.reason} · {active ? "Включено" : rule.state === "paused" ? (exhausted ? "На паузе · лимит исчерпан" : "На паузе") : "Отменено"}</h4>
      <p>Ежедневно · {rule.spec.at} · {rule.spec.zone} · {file ? (project(file) ?? "Проект отсоединён") + " / zavod-inbox.json" : "Этот разговор"}</p>
      {#if rule.nextAt}<p>Далее · {formatTime(rule.nextAt,rule.spec.zone)} · {rule.spec.zone}</p>{/if}
      <details><summary class="cursor-pointer">{book.name} · v{book.version}</summary><div class="whitespace-pre-wrap">{book.text}</div></details>
      {#if latest && book.version !== latest.version}<p>В правиле v{book.version}. Редакция v{latest.version} не применена.</p>{/if}
      {#if grant}
        <div>{grant.revoked ? "Разрешение отозвано · " : exhausted ? "Лимит исчерпан · " : ""}Передано {used} из {grant.limit} · резерв {reserved} · доступно {available}</div>
        {#if file}
          <div>Создано разговоров {created} из {grant.limit}{#if created >= grant.limit} · {created >= 10 ? "предел правила" : "лимит разговоров достигнут"}{/if}</div>
        {/if}
      {/if}
      {#if rule.alert === "analysis_limit"}
        <div class="text-accent">Лимит ходов исчерпан · правило поставлено на паузу</div>
      {/if}
      {#if check}
        <p>Сверка · {formatTime(check.checkedAt,rule.spec.zone)} · {rule.spec.zone}</p>
        {#if check.status === "unavailable"}
          <div class="text-status-danger">Файл недоступен или повреждён. Проверьте права и формат.</div>
        {:else}
          {#if !check.newCount && !check.updated && !check.unprocessed && !check.duplicates}<div>Входящих нет</div>{/if}
          <div>Новых {check.newCount} · повторов {check.duplicates} · обновлений {check.updated} · не обработано {check.unprocessed}</div>
          {#if check.reason}<div class="text-status-danger">Пропуск · {reasons[check.reason] ?? check.reason}</div>{/if}
        {/if}
      {/if}
      {#if enabled && rule.state === "paused"}
        {#if maxReached}
          <div class="space-y-1.5">
            <p>Достигнут предельный лимит правила (10 из 10). Для продолжения создайте новое правило.</p>
            {#if latest}
              <button class="primary" disabled={busy} onclick={() => prepare(latest, rule, true)}>Создать новое правило · v{latest.version}</button>
            {/if}
          </div>
        {:else if plan}
          {#key plan}
            {@const limit = limits[plan] ?? Math.min(10, Math.max(used + 1, file ? created + 1 : used + 1))}
            <details class="space-y-2">
              <summary class="cursor-pointer py-1 text-accent">Условия и разрешение</summary>
              {@render terms(book,file)}
              <p>Лимит за всё время, включая {used} уже переданных. Неопределённая доставка тоже расходует ход. Пауза и правка отзывают согласие.</p>
              {#if reserved > 0}
                <p>Ожидаем завершения текущей передачи (резерв {reserved}). Новое разрешение доступно после её завершения.</p>
              {/if}
              {#if file && created >= 10}
                <p>Создано 10 из 10 разговоров — новые задачи это правило не откроет, но можно повторить непереданные разборы в прежних разговорах или создать новое правило.</p>
                {#if latest}
                  <button type="button" disabled={busy} onclick={() => prepare(latest, rule, true)}>Создать новое правило · v{latest.version}</button>
                {/if}
              {/if}
              <label>Общий лимит ходов ({used + 1}–10)
                <input type="number" min={used+1} max="10" value={Number.isFinite(limit) ? limit : ""} oninput={e=>limits[plan]=e.currentTarget.valueAsNumber} />
              </label>
              <button class="primary" disabled={busy || !Number.isInteger(limit) || limit <= used || limit > 10 || reserved > 0}
                onclick={() => submit({action:"approve_analysis",ruleId:rule.id,plan,limit})}>Разрешить авторазбор · лимит {Number.isFinite(limit) ? limit : "—"}</button>
            </details>
          {/key}
        {/if}
      {/if}
      <div class="flex flex-wrap gap-1">
        {#if enabled && active}
          {#if file}<button disabled={busy} onclick={() => submit({action:"check",ruleId:rule.id})}>Проверить сейчас</button>{/if}
          <button disabled={busy} onclick={() => submit({action:"pause",ruleId:rule.id})}>Пауза</button>
        {/if}
        {#if enabled && latest && rule.state !== "cancelled"}
          <button disabled={busy} onclick={() => prepare(latest,rule)}>Изменить правило · v{latest.version}</button>
        {/if}
        {#if rule.state !== "cancelled"}<button disabled={busy} onclick={() => submit({action:"cancel",ruleId:rule.id})}>Отменить</button>{/if}
        {#if (file && rule.alert) || rule.alert === "analysis_limit"}<button disabled={busy} onclick={() => submit({action:"dismiss",ruleId:rule.id})}>Скрыть сигнал</button>{/if}
      </div>
    </section>
  {/each}
</section>
