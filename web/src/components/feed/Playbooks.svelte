<script lang="ts">
  import { formatTime, pendingExecution, reasons } from "../../lib/schedulePresentation.js";
  import type { Schemas } from "../../gen/client.js";

  type View = Schemas["SessionSchedules"];
  type Rule = View["rules"][number];
  type Book = Schemas["Playbook"];
  type Change = Schemas["ScheduleChange"];
  let {
    view,
    owner,
    workingProfile,
    busy,
    insert,
    send,
    draft = $bindable<Book | undefined>(),
    schedule = $bindable<{ spec: Schemas["ScheduleSpec"]; base?: Rule } | undefined>(),
  }: {
    view: View;
    owner: string;
    workingProfile: string;
    busy: boolean;
    insert?: (text: string) => Promise<void>;
    send: (body: Change) => Promise<boolean>;
    draft?: Book;
    schedule?: { spec: Schemas["ScheduleSpec"]; base?: Rule };
  } = $props();

  let limits = $state<Record<string, number>>({});
  const enabled = $derived(view.enabled && !view.archived);
  const editing = $derived(!!draft || !!schedule);
  const rules = $derived(view.rules.filter(r => r.instruction && !r.continuation && (r.state !== "cancelled" || r.alert)));
  const project = (id?: string) => view.inboxTargets?.find(p => p.bindingId === id)?.name;
  const current = (id?: string) => view.playbooks.find(b => b.id === id);

  function edit(book?: Book) {
    draft = book ? {id: book.id, version: book.version, name: book.name, text: book.text} : {name:"", text:""};
  }

  function prepare(book: Book, rule?: Rule) {
    draft = undefined;
    schedule = {
      base: rule,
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
      else if (command.action === "create" || command.action === "edit") schedule = undefined;
    }
  }
</script>

{#snippet terms(book: Book, rule: Rule)}
  {@const binding = rule.spec.bindingId}
  <strong>{book.name} · v{book.version}</strong>
  <div class="whitespace-pre-wrap rounded-md bg-white/5 p-2">{book.text}</div>
  <p>{owner} · {workingProfile}</p>
  <p>{project(binding)} / zavod-inbox.json · все новые заявки в пределах лимита, включая уже имеющиеся. Одновременно разбираются до двух заявок этого правила. Для каждой создадим рабочий разговор с инструментами и правами этого исполнителя. История и проекты отсюда не переносятся.</p>
  <p>Агент получит инструкцию и запись целиком. Используйте доверенный источник. Ходы могут быть платными.</p>
{/snippet}

<section class="space-y-2 border-t border-border-subtle pt-3" aria-label="Инструкции">
  <div class="flex items-center justify-between gap-2">
    <h3 class="font-medium">Инструкции · {view.playbooks.length}</h3>
    {#if !view.archived}
      <button disabled={busy || editing} onclick={() => edit()}>Новая инструкция</button>
    {/if}
  </div>
  {#if draft}
    {@const latest = current(draft.id)}
    {@const conflict = !busy && draft.id && latest?.version !== draft.version}
    <form onsubmit={e => { e.preventDefault(); if (!conflict) void submit({action:"save_playbook",playbook:draft}); }}>
      <fieldset disabled={busy} class="m-0 min-w-0 space-y-2 border-0 p-0">
        <label>Название<input required maxlength="100" bind:value={draft.name} /></label>
        <label>Текст инструкции<textarea required rows="4" maxlength="4000" bind:value={draft.text}></textarea></label>
        <p>Сохранение не запускает агента. В действующих правилах останется прежняя редакция. Пока форма открыта, переходы к другим инструкциям, правилам, ходам и вставка в черновик отключены — сохраните или закройте форму, чтобы вернуть их.</p>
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
  {:else if schedule}
    {@const spec = schedule.spec}
    {@const inChat = !spec.bindingId}
    {@const detached = !!spec.bindingId && !project(spec.bindingId)}
    {@const stale = !busy && (current(spec.playbookId)?.version !== spec.playbookVersion || (schedule.base && view.rules.find(r=>r.id===schedule?.base?.id)?.revision !== schedule.base.revision))}
    {@const disabled = busy || !enabled || detached || !!stale || !spec.reason.trim() || !spec.zone.trim() || (inChat && !insert)}
    <form onsubmit={e => {
      e.preventDefault();
      if (disabled) return;
      if (inChat) {
        const book = current(spec.playbookId);
        if (book) void insert?.(`Поставь поручение в этом разговоре. Ежедневно в ${spec.at} (${spec.zone.trim()}) выполняй сохранённую инструкцию «${book.name}» v${book.version} (ID ${book.id}).\nНазвание поручения — ${spec.reason.trim()}\n\n`);
        return;
      }
      void submit({ action: schedule?.base ? "edit" : "create", ruleId: schedule?.base?.id, spec });
    }}>
      <fieldset disabled={busy} class="m-0 min-w-0 space-y-2 border-0 p-0">
        <strong>{current(spec.playbookId)?.name} · v{spec.playbookVersion}</strong>
        <label>Название правила<input required maxlength="300" bind:value={spec.reason} /></label>
        <label>Источник
          {#key detached}
          <select disabled={!!schedule.base} value={spec.bindingId ?? ""} onchange={e => {
            spec.bindingId = e.currentTarget.value || undefined;
          }}>
            {#if detached}<option disabled selected value={spec.bindingId}>Проект отсоединён</option>{/if}
            <option value="">Только инструкция, без файла</option>
            {#each view.inboxTargets ?? [] as p (p.bindingId)}
              <option value={p.bindingId}>Новые задачи · {p.name} / zavod-inbox.json</option>
            {/each}
          </select>
          {/key}
        </label>
        {#if spec.bindingId}
          <p>Каждой новой заявке — отдельный рабочий разговор. {workingProfile}.</p>
        {/if}
        <div class="grid grid-cols-2 gap-2">
          <label>Ежедневно в<input type="time" step="1" required bind:value={spec.at} /></label>
          <label>Часовой пояс<input required bind:value={spec.zone} /></label>
        </div>
        {#if inChat}
          <p>Добавим поручение в черновик этого разговора. Проверьте и отправьте его в чат. Агент будет выполнять выбранную версию инструкции.</p>
        {:else}
          <p>Сохраним на паузе. Для запуска потребуется отдельное разрешение. После перерыва проверим один раз. Пока форма открыта, переходы к другим инструкциям, правилам, ходам и вставка в черновик отключены — сохраните правило или нажмите «Назад», чтобы вернуть их.</p>
        {/if}
        {#if detached}<p role="alert">Проект отсоединён. {schedule.base ? "Создайте новое правило для другого объекта." : "Выберите место запуска заново."}</p>{/if}
        {#if stale}<p role="alert">Условия изменились, откройте правило заново.</p>{/if}
        <button class="primary" {disabled}>{inChat ? "Подготовить в чате" : "Сохранить на паузе"}</button>
        <button type="button" onclick={() => schedule = undefined}>Назад</button>
      </fieldset>
    </form>
  {:else}
    {#each view.playbooks as book (book.id)}
      <div class="space-y-1.5">
        <details>
          <summary class="cursor-pointer">{book.name} · v{book.version}</summary>
          <div class="whitespace-pre-wrap py-1">{book.text}</div>
        </details>
        {#if !view.archived}
          <div class="flex flex-wrap gap-1">
            <button disabled={!insert || !book.text} onclick={() => insert?.(`Выполни инструкцию «${book.name}» · v${book.version}\n${book.text}\n\n`)}>Вставить в чат</button>
            {#if !view.background}
              {#if enabled}<button disabled={busy} onclick={() => prepare(book)}>Ежедневно</button>{/if}
            {/if}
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
    {@const grant = rule.grant}
    {@const check = rule.lastCheck}
    {@const plan = rule.approvalPlan}
    {@const used = grant ? grant.limit - grant.remaining : 0}
    {@const reserved = grant?.reserved ?? 0}
    {@const created = grant?.created ?? 0}
    {@const available = grant && !grant.revoked ? Math.max(0, grant.remaining - reserved) : 0}
    {@const exhausted = !!grant && !grant.revoked && grant.remaining <= 0 && reserved === 0}
    {@const maximum = used + 10}
    {@const running = view.results.some(r => r.ruleId === rule.id && pendingExecution(r))}
    <section id={"schedule-rule-"+rule.id} class="space-y-1.5 rounded-lg border border-border-default p-3">
      <h4 class="font-medium">{rule.spec.reason} · {active ? "Включено" : rule.state === "paused" ? (exhausted ? "На паузе · лимит исчерпан" : "На паузе") : "Отменено"}</h4>
      <p>Ежедневно · {rule.spec.at} · {rule.spec.zone} · {project(file) ?? "Проект отсоединён"} / zavod-inbox.json</p>
      <p>Рабочие разговоры с инструментами</p>
      {#if active && check?.unprocessed && !check.reason && grant && available > 0 && created < grant.limit}
        <p class="text-accent">Продолжим по мере освобождения исполнителей.</p>
      {:else if active && check?.status === "unavailable" && rule.nextAt && Date.parse(rule.nextAt) <= Date.parse(check.checkedAt)}
        <p>Повторим чтение файла через несколько секунд.</p>
      {:else if rule.nextAt}
        <p>Далее · {formatTime(rule.nextAt,rule.spec.zone)} · {rule.spec.zone}</p>
      {/if}
      <details><summary class="cursor-pointer">{book.name} · v{book.version}</summary><div class="whitespace-pre-wrap">{book.text}</div></details>
      {#if latest && book.version !== latest.version}<p>В правиле v{book.version}. Редакция v{latest.version} не применена.</p>{/if}
      {#if grant}
        <div>{grant.revoked ? "Разрешение отозвано · " : ""}Передано {used} из {grant.limit} · резерв {reserved} · доступно {available}</div>
        <div>Создано разговоров {created} из {grant.limit}{created >= grant.limit ? " · лимит разговоров достигнут" : ""}</div>
      {/if}
      {#if check}
        <p>Сверка · {formatTime(check.checkedAt,rule.spec.zone)} · {rule.spec.zone}</p>
        {#if check.status === "unavailable"}
          <div class="text-status-danger">Файл недоступен или повреждён. Проверьте права и формат.</div>
        {:else}
          {#if !check.newCount && !check.updated && !check.unprocessed && !check.duplicates}<div>Входящих нет</div>{/if}
          <div>Новых {check.newCount} · повторов {check.duplicates} · обновлений {check.updated} · не обработано {check.unprocessed}</div>
          {#if rule.alert === "changed" && !check.updated}<p class="text-accent">В истории есть обновления заявок.</p>{/if}
          {#if check.reason}<div class="text-status-danger">Пропуск · {reasons[check.reason] ?? check.reason}</div>{/if}
        {/if}
      {/if}
      {#if rule.grantChanged}<p class="text-status-danger">Изменились условия запуска. Поставьте правило на паузу и подтвердите условия заново.</p>{/if}
      {#if enabled && rule.state === "paused" && plan}
        {#key plan}
          {@const minimum = Math.max(used + 1, created)}
          {@const limit = limits[plan] ?? Math.min(maximum, Math.max(minimum, created + 1))}
          <details class="space-y-2">
            <summary class="cursor-pointer py-1 text-accent">Условия и разрешение</summary>
            {@render terms(book,rule)}
            <p>Лимит за всё время, включая {used} уже переданных. Неопределённая доставка тоже расходует ход. Пауза и правка отзывают согласие.</p>
            {#if reserved > 0}
              <p>Ожидаем завершения текущей передачи (резерв {reserved}). Новое разрешение доступно после её завершения.</p>
            {:else if running}
              <p role="status">Ждём итог текущего разбора. Затем можно подтвердить новый лимит.</p>
            {/if}
            {#if used > 0}
              <p>Обработанные заявки сохранятся. Можно разрешить ещё до 10 ходов.</p>
            {/if}
            {#if created > used + 1}<p>Новый лимит учитывает все созданные разговоры, включая непереданные разборы.</p>{/if}
            <label>Общий лимит ходов ({minimum}–{maximum})
              <input type="number" min={minimum} max={maximum} value={Number.isFinite(limit) ? limit : ""} oninput={e=>limits[plan]=e.currentTarget.valueAsNumber} />
            </label>
            <button class="primary" disabled={busy || !Number.isInteger(limit) || limit < minimum || limit > maximum || reserved > 0 || running}
              onclick={() => submit({action:"approve_inbox",ruleId:rule.id,plan,limit})}>Разрешить рабочие ходы · лимит {Number.isFinite(limit) ? limit : "—"}</button>
          </details>
        {/key}
      {/if}
      <div class="flex flex-wrap gap-1">
        {#if enabled && active}
          <button disabled={busy} onclick={() => submit({action:"check",ruleId:rule.id})}>Проверить сейчас</button>
          <button disabled={busy} onclick={() => submit({action:"pause",ruleId:rule.id})}>Пауза</button>
        {/if}
        {#if enabled && latest && rule.state !== "cancelled"}
          <button disabled={busy || editing} onclick={() => prepare(latest,rule)}>Изменить правило · v{latest.version}</button>
        {/if}
        {#if rule.state !== "cancelled"}<button disabled={busy} onclick={() => submit({action:"cancel",ruleId:rule.id})}>Отменить</button>{/if}
        {#if rule.alert}
          <button disabled={busy} onclick={() => submit({action:"dismiss",ruleId:rule.id})}>
            {rule.alert === "changed" ? "Скрыть сигнал об обновлениях" : "Скрыть сигнал"}
          </button>
        {/if}
      </div>
    </section>
  {/each}
</section>
