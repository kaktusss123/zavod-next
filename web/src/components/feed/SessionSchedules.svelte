<script module lang="ts">
  // Consumed once by the destination header on the same node.
  let destination: {node: string; session: string; turn?: string; result?: number} | undefined;
</script>

<script lang="ts">
  import { Dialog } from "bits-ui";
  import Playbooks from "./Playbooks.svelte";
  import ScheduleAnswer from "./ScheduleAnswer.svelte";
  import { onMount, tick, untrack } from "svelte";
  import type { Schemas, SessionSummary } from "../../gen/client.js";
  import { ApiError, type ZavodApi } from "../../lib/api.js";
  import { backgroundLabel, pendingAnalysis } from "../../lib/schedulePresentation.js";
  import { formatSafeDeliveryReason } from "../../lib/deliveryPresentation.js";
  import Icon from "../ui/Icon.svelte";

  type ScheduleView = Schemas["SessionSchedules"];
  type Rule = ScheduleView["rules"][number];
  type Result = ScheduleView["results"][number];
  type Change = Schemas["ScheduleChange"];
  let { api, summary, epoch, owner, online, compact, hasScheduleSession, onScheduleLink, onOpenTurn, onQuote }: {
    api: Pick<ZavodApi, "getSessionSchedules" | "getScheduleMessages" | "changeSchedule">;
    summary: SessionSummary;
    epoch?: string;
    owner: string;
    online: boolean;
    compact: boolean;
    hasScheduleSession?: (node: string, session: string) => boolean;
    onScheduleLink?: (node: string, session: string) => void;
    onOpenTurn?: (turnId: string) => boolean;
    onQuote?: (node: string, session: string, text: string) => boolean;
  } = $props();

  const states = { active: "Включено", paused: "На паузе", completed: "Завершено", cancelled: "Отменено" };
  const outcomes: Record<string, string> = {
    analysis_failed: "Ошибка разбора",
    analysis_blocked: "Разбор не запущен",
    analysis_running: "Разбор начат",
    analysis_completed: "Разбор завершён",
    analysis_uncertain: "Проверьте исход разбора",
    analysis_limit: "Лимит исчерпан",
    reviewed: "Ревью получено",
    missing: "Нет ревью текущей версии",
    reminder: "Напоминание",
    unavailable: "Сбой проверки",
    changed: "Новая версия",
    unchanged: "К сроку изменений нет",
  };
  const triggers: Record<string, string> = {
    manual: "Вручную",
    timer: "По расписанию",
    inbox: "Новые задачи",
    inbox_retry: "Повтор разбора",
    inbox_update: "Разбор обновления",
  };
  const phases: Record<string, string> = {
    preparing: "Подготовка разбора",
    dispatching: "Передаём команду Pi",
    delivered: "Pi принял команду · ждём итог",
    uncertain: "Исход неизвестен · проверьте историю",
    blocked: "Разбор не запущен",
    completed: "Разбор завершён",
    failed: "Ошибка разбора",
    interrupted: "Разбор прерван",
  };
  const reasons: Record<string, string> = {
    limit: "лимит исчерпан", reserved: "лимит временно зарезервирован",
    session_limit: "достигнут лимит фоновых разговоров для правила",
    rule_paused: "правило на паузе", project_detached: "проект отсоединён",
    target_deleted: "фоновый разговор удалён", target_archived: "фоновый разговор в архиве",
    revoked: "разрешение отозвано", busy: "сессия занята",
    dialog: "ожидается ответ", queue: "есть очередь", paused: "сессия остановлена",
    uncertain: "нужно сверить доставку", configuration: "проверьте модель, уровень рассуждений и адрес сервиса Pi",
    pi_installation: "на машине владельца не настроен запуск Pi",
    plan_changed: "условия изменились", session_changed: "сессия изменилась",
    analysis_target_changed: "условия запуска Pi изменились",
    analysis_profile_changed: "для этого разбора верните прежние модель, уровень и адрес сервиса Pi",
    before_intake: "команда не принята", tools_rejected: "Pi запросил запрещённый инструмент",
    unsupported: "на этой машине нет исполнителя Pi", history_required: "сначала отправьте сообщение в рабочем разговоре",
    pi_turn_failed: "сбой ответа модели", pi_turn_stopped: "достигнут предел ответа",
    pi_command_rejected: "Pi отклонил команду",
    source_unavailable: "файл недоступен",
    source_changed: "версия изменилась или источник недоступен",
    process_restarted: "процесс перезапущен", launch_unavailable: "Pi не готов к безопасному запуску",
    launch_superseded: "запуск остановлен", queue_paused: "очередь на паузе",
    analysis_interrupted: "сбой до передачи команды", write_not_authorized: "передача отменена",
    forbidden: "проверьте разрешение, готовность Pi и настройки модели",
  };
  function analysisText(run: NonNullable<Result["analysis"]>) {
    if (run.status === "deleted") {
      if (run.reason === "not_sent") return "Разговор удалён до передачи · ход не списан";
      if (run.reason === "delivered") return "Разговор удалён · команда передана · учтён 1 ход";
      return "Разговор удалён · передача не подтверждена · учтён 1 ход без повтора";
    }
    if (run.status === "blocked" && run.deliveryState === "not_sent") {
      return "Передача не состоялась · ход не списан" + (run.reason ? " · " + (reasons[run.reason] ?? run.reason) : "");
    }
    return (phases[run.status] ?? run.status) + (run.reason ? " · " + (reasons[run.reason] ?? run.reason) : "");
  }
  function missing(session?: string) {
    return !!session && session !== summary.id && hasScheduleSession?.(summary.nodeId, session) === false;
  }
  function openTurn(id?: string) {
    if (id && onOpenTurn?.(id)) open = false;
    else error = "Ход пока не загружен. Сверьте историю сессии.";
  }
  function follow(session: string, turn?: string, result?: number) {
    if (session === summary.id) return openTurn(turn);
    if (!onScheduleLink || !online || missing(session)) return;
    open = false;
    destination = {node:summary.nodeId,session,turn,result};
    onScheduleLink(summary.nodeId,session);
  }

  let jump = $state<string>();
  let focusResult = $state<number>();
  onMount(() => {
    const link = destination;
    destination = undefined;
    if (link?.node !== summary.nodeId || link.session !== summary.id) return;
    if (link.result) {
      focusResult = link.result;
      before = link.result + 1;
      open = true;
    } else if (link.turn) jump = link.turn;
    else open = true;
  });
  $effect(() => {
    if (jump && onOpenTurn?.(jump)) jump = undefined;
  });
  $effect(() => {
    if (open && view && focusResult) {
      const seq = focusResult;
      focusResult = undefined;
      void tick().then(() => {
        const el = document.getElementById("schedule-result-"+seq);
        if (el) el.focus();
        else error = "Исходный результат недоступен.";
      });
    }
  });

  let limits = $state<Record<string, number>>({});
  let open = $state(false);
  let quoted = false;
  let view = $state<ScheduleView>();
  let busy = $state(false);
  let error = $state("");
  let before = $state<number>();
  let checked = $state("");
  let draft = $state<{ watch: boolean; base?: Rule; spec: Schemas["ScheduleSpec"] }>();
  let playbookDraft = $state<Schemas["Playbook"]>();
  let playbookSchedule = $state<{ spec: Schemas["ScheduleSpec"]; base?: Rule }>();
  let followUp = $state<{ seq: number; mode: "retry" | "update"; plan: string; version: string }>();
  let readVersion = 0;
  let historyTitle = $state<HTMLHeadingElement>();
  let errorNotice = $state<HTMLDivElement>();
  const supported = $derived(summary.scheduleSeq !== undefined && !!epoch);
  const alert = $derived(online ? summary.scheduleAlert : undefined);
  const canSchedule = $derived(view?.enabled && !view.archived);

  const current = $derived(view?.rules.find((rule) => rule.id === draft?.base?.id));
  const conflict = $derived(draft?.base && draft.base.revision !== current?.revision);
  const unlinked = $derived(draft?.spec.reviewUrl && !view?.reviewTargets.includes(draft.spec.reviewUrl));
  const target = $derived(draft?.spec.bindingId || draft?.spec.reviewUrl);
  const noProject = $derived(draft?.spec.bindingId && !view?.gitTargets?.some((p) => p.bindingId === draft?.spec.bindingId));
  const live = (rule: Rule) => rule.state === "active" || rule.state === "paused";
  const openRules = $derived(view?.rules.filter(r => !r.instruction && live(r)) ?? []);
  const alerts = $derived(view?.rules.filter((rule) => !rule.instruction && !live(rule) && rule.alert) ?? []);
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
      const data = before ? await api.getSessionSchedules(nodeId, id, before) : await api.getSessionSchedules(nodeId, id);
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

  $effect(() => {
    // A background turn publishes its own shell update, not the owner's.
    if (!open || !online || busy || !view?.results.some(r => r.targetSessionId && r.targetSessionId !== summary.id && pendingAnalysis(r))) return;
    const timer = setTimeout(() => void load(), 1500);
    return () => clearTimeout(timer);
  });

  const readKey = $derived(open && online && supported && JSON.stringify([
    summary.scheduleSeq, summary.archivedAt, summary.changeRequests?.map((link) => [link.source, link.url]),
    // A removal updates the shell even when the owner did not publish a turn.
    view?.results.filter(r => missing(r.targetSessionId)).map(r => r.seq) ?? [],
  ]));
  $effect(() => {
    if (readKey) {
      untrack(() => { void load(); });
    } else {
      readVersion++;
      view = undefined;
      limits = {};
      followUp = undefined;
      error = "";
      if (!open) {
        draft = undefined;
        playbookDraft = undefined;
        playbookSchedule = undefined;
        before = undefined;
        checked = "";
      }
    }
  });

  async function historyPage(cursor?: number) {
    before = cursor;
    await load();
    historyTitle?.focus();
  }

  function startEdit(rule?: Rule, watch = !!rule?.watch) {
    if (!view) return;
    error = "";
    draft = {
      base: rule, watch,
      spec: rule ? { ...rule.spec } : {
        zone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC",
        at: "", daily: false, reason: "",
      },
    };
  }

  async function change(action: Change["action"], rule?: Rule, result?: Result, versionId?: string) {
    if (!api.changeSchedule || !view || busy || !online || !supported) return;
    const writing = action === "create" || action === "edit" || action === "watch";
    if (writing && (!draft || conflict || unlinked || noProject || !canSchedule || (draft.watch && !target))) return;
    const body: Change = { action, expectedSeq: view.seq, ruleId: rule?.id };
    if (action === "confirm_analysis_target") body.plan = view.replacementPlan;
    if (action === "approve_analysis" && rule?.analysisPlan) {
      body.plan = rule.analysisPlan;
      body.limit = limits[rule.analysisPlan] ?? 1;
    }
    if (result) {
      body.ruleId = result.ruleId;
      body.resultSeq = result.seq;
      if (versionId) body.versionId = versionId;
    }
    if (writing && draft) {
      body.spec = { ...draft.spec, reason: draft.spec.reason.trim(), zone: draft.spec.zone.trim() };
      body.ruleId = draft.base?.id;
    }
    await submit(body);
  }

  async function submit(body: Change) {
    if (!api.changeSchedule || !view || busy || !online || !supported) return false;
    checked = "";
    busy = true;
    error = "";
    const action = body.action;
    try {
      await api.changeSchedule(summary.nodeId, summary.id, body);
      if (body.plan) delete limits[body.plan];
      if (!body.resultSeq || action === "rerun_playbook") before = undefined;
      if (action === "rerun_playbook") followUp = undefined;
      if (action === "check" && body.ruleId) checked = body.ruleId;
      if (action === "create" || action === "edit" || action === "watch") draft = undefined;
      return true;
    } catch (err) {
      if (err instanceof ApiError && err.isUncertain) {
        error = "Исход команды неизвестен. Проверьте состояние перед повтором.";
      } else if (action === "rerun_playbook" && err instanceof ApiError && [400, 403, 404, 409, 422].includes(err.status)) {
        if (err.message.includes("inbox snapshot changed")) error = "Содержимое файла изменилось — нажмите «Проверить сейчас», чтобы обновить снимок перед запуском.";
        else if (err.message.includes("inbox source unavailable")) error = "Файл входящих недоступен или повреждён. Проверьте права и формат.";
        else error = "Разбор не запущен. Содержимое, правило или фоновый разговор изменились — сверьте состояние.";
      } else if (action === "run_playbook" && err instanceof ApiError && [400, 403, 409, 422].includes(err.status)) {
        error = "Ход не запущен. Проверьте занятость, очередь, настройки Pi и редакцию.";
      } else if (action === "confirm_analysis_target" && err instanceof ApiError && [400, 403, 409, 422].includes(err.status)) {
        error = "Установка не подтверждена. Дождитесь завершения хода и сверьте настройки Pi.";
      } else if (action === "approve_analysis" && err instanceof ApiError && [400, 403, 409, 422].includes(err.status)) {
        error = "Разрешение не выдано. Дождитесь завершения работы, проверьте настройки Pi и сверьте условия.";
      } else if (err instanceof ApiError && err.status === 400) {
        if (err.message.includes("watch source")) error = "Наблюдение не создано. Не удалось прочитать источник целиком. Проверьте доступ и повторите.";
        else if (err.message.includes("time zone")) error = "Неизвестный часовой пояс. Укажите, например, Europe/Moscow.";
        else if (err.message.includes("ambiguous")) error = "Это время повторяется при переводе часов. Выберите другое время.";
        else error = "Проверьте дату и время. Разовый срок должен быть в будущем и существовать в выбранном часовом поясе.";
      } else if (err instanceof ApiError && err.isForbidden) {
        error = "Нет разрешения. Проверьте настройки и привязку объекта.";
      } else if (err instanceof ApiError && err.isConflict) {
        if (err.details?.reason === "schedule_limit") error = "В списке уже 32 поручения. Отмените ненужное или скройте сигнал у завершённого поручения.";
        else if (err.details?.reason === "playbook_limit") error = "В этом разговоре уже 32 инструкции. Измените существующую или создайте инструкцию в другом разговоре.";
        else error = "Данные изменились. Сверьте список и повторите действие.";
      } else {
        error = "Исход команды неизвестен. Проверьте состояние перед повтором.";
      }
      return false;
    } finally {
      await load();
      busy = false;
      if (error) {
        await tick();
        errorNotice?.scrollIntoView?.({ block: "nearest" });
      }
    }
  }
</script>

{#snippet analysisIssue(rule: Rule)}
  {#if rule.analysisIssue}
    {@const issue = rule.analysisIssue}
    {@const target = issue.targetSessionId}
    <div class="space-y-1 text-status-danger" role="status">
      {#if issue.reason === "analysis_target_changed" || issue.reason === "analysis_profile_changed"}
        {@const profileChanged = issue.reason === "analysis_profile_changed"}
        {#if profileChanged}
          <p>Модель, уровень или адрес сервиса Pi отличаются от параметров разбора. Верните прежние настройки или создайте {rule.watch ? "новое наблюдение" : "новое правило"}.</p>
        {:else}
          <p>Изменились условия запуска Pi. Проверьте их в разговоре разбора, затем заново разрешите авторазбор.</p>
        {/if}
        {#if target && onScheduleLink && !missing(target)}
          <button disabled={busy} onclick={() => follow(target)}>{profileChanged ? "Параметры разбора" : "Проверить установку Pi"}</button>
        {/if}
      {:else if issue.reason === "plan_changed"}
        <p>Условия изменились. {rule.watch ? "Отключите разборы" : "Поставьте правило на паузу"} и подтвердите их заново.</p>
      {:else if issue.reason === "target_archived"}
        <p>Верните разговор разбора из архива, чтобы продолжить.</p>
      {:else}
        <p>Разговор разбора недоступен. Проверьте историю и обновите список.</p>
      {/if}
    </div>
  {/if}
{/snippet}

{#snippet answer(result: Result)}
  {#if api.getScheduleMessages && epoch && result.seq && result.targetSessionId && result.targetSessionId !== summary.id &&
    !missing(result.targetSessionId) && result.analysis?.status === "completed" && result.analysis.turnId}
    {#key result.seq}
      <ScheduleAnswer read={api.getScheduleMessages} node={summary.nodeId} {epoch}
        target={result.targetSessionId} seq={result.seq} turn={result.analysis.turnId}
        insert={onQuote && !view?.archived && !busy ? (text) => {
          if (!onQuote?.(summary.nodeId, summary.id, text)) return false;
          quoted = true;
          open = false;
          return true;
        } : undefined} />
    {/key}
  {/if}
{/snippet}

<Dialog.Root bind:open>
  <Dialog.Trigger
    aria-label={alert ? `Поручения. ${outcomes[alert]}` : "Поручения"}
    data-testid="session-schedules"
    class="relative inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md text-xs hover:bg-white/5 {compact ? 'h-11 w-11' : 'h-7 px-2'} {alert && ['unavailable','analysis_failed','analysis_uncertain'].includes(alert) ? 'text-status-danger' : alert ? 'text-accent' : 'text-text-secondary'}"
  >
    <Icon name="bell" size={16} />
    {#if summary.background}Фон{:else if !compact}{summary.analysisOnly ? "Только анализ" : "Поручения"}{/if}
    {#if alert}<span class="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-current"></span>{/if}
  </Dialog.Trigger>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 bg-black/60 backdrop-blur-[1px]" style="z-index: var(--zavod-z-modal)" />
    <Dialog.Content
      data-testid="schedule-dialog"
      onCloseAutoFocus={(event) => {
        if (quoted) event.preventDefault();
        quoted = false;
      }}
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
            <div bind:this={errorNotice} role="alert" class="text-status-danger">{error}</div>
            {#if !view}<button onclick={() => { error = ""; void load(); }}>Обновить список</button>{/if}
          {/if}
          {#if view}
            {#if view.archived}<p>Сессия в архиве. Проверки приостановлены.</p>{/if}
            {#if draft && canSchedule}
              <form onsubmit={(event) => { event.preventDefault(); void change(draft?.base ? "edit" : draft?.watch ? "watch" : "create"); }}>
                <fieldset disabled={busy} class="m-0 min-w-0 space-y-3 border-0 p-0">
                  {#if draft.watch}
                  <label>Объект наблюдения
                    <select required disabled={!!draft.base} value={target ?? ""} onchange={(event) => {
                      if (!draft || !view) return;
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
                    <p>Если к сроку изменений нет, сообщим об этом один раз. После срока или первого изменения наблюдаем дальше до отмены.</p>
                    {#if !draft.base && !view.analysisOnly && view.supportsPlaybooks}
                      <p>Сейчас сохраним только наблюдение. Авторазбор можно разрешить отдельно в карточке наблюдения.</p>
                    {/if}
                    {#if draft.spec.reviewUrl}
                      <p>Учитываем новые опубликованные ревью любого другого автора по текущей версии PR, без текста замечаний. Сверяем раз в минуту, до 100 ревью.</p>
                    {:else if draft.spec.bindingId}
                      <p>Сверяем текущий HEAD раз в 10 секунд. Промежуточные изменения могут пройти между проверками.</p>
                    {/if}
                  {/if}
                {:else}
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
                <label>Причина
                  <input required readonly={!!draft.base?.watch} maxlength="300" placeholder="Например, проверить ответ команды" bind:value={draft.spec.reason} />
                </label>
                <div class="flex flex-wrap gap-2">
                  {#if !draft.watch}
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
                  {/if}
                  <label class="min-w-0 flex-auto">{draft.watch ? "Контрольный срок" : draft.spec.daily ? "Время" : "Дата и время"}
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
                {#if noProject || unlinked}
                  <div role="alert" class="text-status-danger">
                    {noProject ? "Проект отсоединён." : "Связь с PR удалена."}
                    {draft.watch && draft.base ? "Для другого объекта создайте новое наблюдение." : "Выберите другое условие."}
                  </div>
                {/if}
                {#if conflict}
                  <div role="alert" class="space-y-2 rounded-lg border border-status-danger/50 p-3">
                    <div class="text-status-danger">Поручение изменилось. Ваши правки сохранены в форме.</div>
                    {#if current?.watch && live(current) && !current.nextAt}
                      <div>Контрольный срок уже снят. Наблюдение продолжается.</div>
                    {:else if current && live(current)}
                      <div>Теперь на машине · {current.spec.reason} · {states[current.state]} · {current.spec.at} · {current.spec.zone} · {current.spec.reviewUrl || current.watch?.projectName || "Напоминание"}</div>
                      <button type="button" onclick={() => { if (draft) draft.base = current; error = ""; }}>Оставить мои правки</button>
                      <button type="button" onclick={() => startEdit(current)}>Загрузить с машины</button>
                    {:else}
                      <div>Это поручение больше не действует.</div>
                      <button type="button" onclick={() => { if (draft) draft.base = undefined; error = ""; }}>Создать как новое</button>
                    {/if}
                  </div>
                {/if}
                <div class="flex flex-wrap gap-2">
                  <button type="submit" class="primary" disabled={busy || !draft.spec.reason.trim() || !!conflict || !!unlinked || !!noProject || (draft.watch && !target)}>Сохранить</button>
                  <button type="button" disabled={busy} onclick={() => { draft = undefined; error = ""; }}>К списку</button>
                </div>
                </fieldset>
              </form>
            {:else}
              {#if view.problem}
                {@const problem = view.problem}
                <section class="space-y-2 rounded-lg border border-status-danger/60 p-3">
                  <h3 class="font-medium text-status-danger">Требует внимания · {problem.reason}</h3>
                  {#if problem.analysis}{analysisText(problem.analysis)} · {formatTime(problem.checkedAt)}{/if}
                  <div class="flex flex-wrap gap-1">
                    {#if problem.analysis?.turnId && !missing(problem.targetSessionId)}<button onclick={() => follow(problem.targetSessionId ?? summary.id,problem.analysis?.turnId)}>К проблемному ходу</button>{/if}
                    <button disabled={busy} onclick={() => change("dismiss",undefined,problem)}>Скрыть этот сигнал</button>
                  </div>
                </section>
              {/if}
              {#if view.background}
                {@const bg = view.background}
                <div class="space-y-2">
                  <strong>{backgroundLabel(bg)}</strong>
                  <div class="flex flex-wrap gap-1">
                    <button onclick={() => openTurn(bg.turnId)}>Исходный ход</button>
                    {#if missing(bg.ownerSessionId)}
                      <span>Разговор с правилом недоступен</span>
                    {:else}
                      <button class="primary" onclick={() => follow(bg.ownerSessionId,undefined,bg.resultSeq)}>{bg.ruleId ? "К правилу и результату" : "К результату запуска"}</button>
                    {/if}
                  </div>
                </div>
              {/if}
              {#if view.analysisOnly}
                <div class="space-y-1">
                  <strong>Только анализ</strong>
                  {#if view.analysisTarget}
                    <p>{view.analysisTarget.modelId} · {view.analysisTarget.thinkingLevel} · {view.analysisTarget.endpoint}</p>
                  {/if}
                  {#if view.replacementPlan && view.analysisTarget}
                    {#key view.replacementPlan}
                      <p>Установка Pi изменилась на машине «{owner}». Подтвердите её, чтобы продолжить с прежней историей без инструментов.</p>
                      <p>Отзовём прежнее разрешение на авторазбор. Подтверждение не запускает модель.</p>
                      <button class="primary" disabled={busy} onclick={() => change("confirm_analysis_target")}>Подтвердить новую установку Pi</button>
                    {/key}
                  {:else if view.analysisReason}
                    <p role="alert">{formatSafeDeliveryReason(view.analysisReason) || reasons[view.analysisReason]}</p>
                  {:else}
                    <p>Можно продолжать вручную без инструментов и MCP. Отзыв отключает будущие разборы. Текущий ход можно остановить в чате.</p>
                  {/if}
                </div>
              {:else}
                <p>Уведомления не вызывают модель. Разборы требуют отдельного разрешения.</p>
              {/if}
              {#if !view.analysisOnly && view.analysisReason}
                <p>Разбор недоступен · {reasons[view.analysisReason] ?? view.analysisReason}.</p>
              {/if}
              {#if view.analysisReason === "pi_installation" || view.analysisReason === "configuration"}
                <details class="space-y-2">
                  <summary class="cursor-pointer py-2 text-accent">Как настроить разборы</summary>
                  <p>На машине «{owner}» укажите один абсолютный путь к проверенному Pi в <code>ZAVOD_ANALYSIS_PI</code> и <code class="whitespace-nowrap">--pi-bin</code>. В настройках Pi оставьте команду и окружение по умолчанию.</p>
                  {#if summary.harness === "pi"}
                    <p>Pi использует модель и уровень этого разговора.</p>
                  {:else}
                    <p>Для разбора выберите один из двух вариантов Pi. Модель рабочего разговора сохранится.</p>
                  {/if}
                  <p><code>opencode-go/deepseek-v4.1-flash</code> с уровнем <code>high</code> — единственная поддерживаемая внешняя модель. Нужен <code>OPENCODE_API_KEY</code> в окружении сервера.</p>
                  <p><strong>Локальная модель</strong> требует сервера <code>openai-completions</code> без проверки ключа. Задайте <code>ZAVOD_ANALYSIS_URL</code> по полю <code>baseUrl</code> из <code>models.json</code> Pi, например <code>http://127.0.0.1:8080/v1</code>.</p>
                  {#if summary.harness !== "pi"}
                    <p>Для локальной модели добавьте <code>ZAVOD_ANALYSIS_MODEL=provider/model</code>. Для внешней оставьте обе локальные переменные незаданными.</p>
                  {/if}
                  <p>Перезапустите сервер и вернитесь в «Поручения». Справка — <code class="whitespace-nowrap">zavod serve --help</code>.</p>
                </details>
              {/if}
              {#if !view.enabled && !view.analysisOnly}
                <p>При включении агент через MCP сможет управлять напоминаниями и проверками ревью вручную привязанных GitHub PR.</p>
                {#if view.supportsWatch}
                  <p>Также сможет следить за новыми ревью и за HEAD присоединённых проектов Git.</p>
                {/if}
                {#if view.supportsPlaybooks}
                  <p>Сможет подготовить правило для инструкции на паузе.</p>
                {/if}
              {/if}
              {#if !view.supportsWatch}<p>Для наблюдения за изменениями обновите Завод на этой машине.</p>{/if}
              <div class="flex flex-wrap gap-2">
                {#if canSchedule}<button class="primary" disabled={busy} onclick={() => startEdit()}>Новое поручение</button>{/if}
                {#if canSchedule && view.supportsWatch}<button disabled={busy} onclick={() => startEdit(undefined, true)}>Следить за изменениями</button>{/if}
                <button disabled={busy || (!view.enabled && view.archived)} onclick={() => change(view?.enabled ? "disable" : "enable")}>
                  {view.enabled ? "Выключить поручения" : "Включить поручения"}
                </button>
                {#if view.results.length || cancelled.length || before}
                  <button onclick={() => before ? historyPage() : historyTitle?.focus()}>К истории</button>
                {/if}
              </div>
              {#if view.supportsPlaybooks}
                <Playbooks
                  {view}
                  {owner}
                  title={summary.title || summary.id}
                  {busy}
                  {reasons}
                  {formatTime}
                  {analysisIssue}
                  send={submit}
                  bind:draft={playbookDraft}
                  bind:schedule={playbookSchedule}
                />
              {/if}
              {#if !view.enabled && openRules.length}<p>Проверки выключены. При включении просроченные поручения сработают по одному разу.</p>{/if}
              {#each [...openRules, ...alerts] as rule (rule.id)}
                {@const last = rule.watch && !before ? view.results.find((item) => item.ruleId === rule.id && !item.hidden) : undefined}
                <section class="space-y-1.5 rounded-lg border border-border-default p-3">
                  <div class="flex items-start justify-between gap-2">
                    <h3 class="font-medium">{rule.spec.reason}</h3>
                    {#if rule.state !== "completed"}
                      <span class="shrink-0 text-xs text-text-secondary">{rule.state === "active" && !canSchedule ? "Приостановлено" : states[rule.state]}</span>
                    {/if}
                  </div>
                  {#if rule.spec.reviewUrl}<p>{rule.spec.reviewUrl}</p>{/if}
                  {#if rule.watch}
                    <p>{rule.watch.projectName ? "Git HEAD · " + rule.watch.projectName : "Новые ревью"} · от {rule.watch.initialHead.slice(0, 10)} · последняя вершина {rule.watch.head.slice(0, 10)}</p>
                    {@const grant = rule.analysis}
                    {#if grant}
                      <div>Авторазбор · {grant.revoked ? "отключён" : grant.remaining ? `осталось ${grant.remaining} из ${grant.limit}` : "лимит исчерпан"}</div>
                    {/if}
                    {#if last?.analysis}
                      <div role="status" class={["failed","uncertain","interrupted","blocked"].includes(last.analysis.status) ? "text-status-danger" : "text-accent"}>
                        {analysisText(last.analysis)} · {last.head?.slice(0, 8)}
                      </div>
                      {#if last.analysis.turnId && onOpenTurn && !missing(last.targetSessionId)}
                        <button onclick={() => follow(last.targetSessionId ?? summary.id, last.analysis?.turnId)}>К ходу</button>
                      {/if}
                      {@render answer(last)}
                    {/if}
                    {@render analysisIssue(rule)}
                    {#if grant && !grant.revoked && grant.remaining}
                      <button disabled={busy} onclick={() => change("revoke_analysis", rule)}>Отключить разборы</button>
                    {:else if rule.analysisPlan && view.analysisTarget}
                      {#key rule.analysisPlan}
                        {@const plan = rule.analysisPlan}
                        {@const limit = limits[plan] ?? 1}
                        {@const model = view.analysisTarget}
                        {@const running = view.results.some(r => r.ruleId === rule.id && pendingAnalysis(r))}
                        <details class="space-y-2">
                          <summary class="cursor-pointer py-2 text-accent">Настроить авторазбор</summary>
                          <p>Только будущие изменения. На каждое до одного хода Pi в отдельном разговоре без инструментов и MCP. Последующие разборы этого правила сохранят свою историю.</p>
                          <p>{owner} · Pi · {model.modelId} · {model.thinkingLevel} · {model.endpoint}</p>
                          <p>Передадим причину наблюдения и {rule.spec.reviewUrl ? "ссылку на PR, SHA, статус, время и ID ревью любого другого автора без текста замечаний" : "название проекта и SHA"}, без файлов и истории рабочего разговора.</p>
                          {#if !view.analysisOnly}<strong>Рабочий разговор сохранит инструменты и доступ к проектам.</strong>{/if}
                          <p>Ход может быть платным. При передаче или неизвестном исходе спишем один ход. Автоматического повтора нет.</p>
                          <details>
                            <summary class="cursor-pointer py-2">Инструкция и версия плана</summary>
                            <p>{model.instruction}</p>
                            <p>План {rule.analysisPlan} · правило {rule.id} · объект {rule.spec.bindingId ?? rule.spec.reviewUrl} · машина {view.nodeId} · сессия {view.sessionId}</p>
                          </details>
                          <label>Лимит ходов (1–10)
                            <input type="number" min="1" max="10" value={Number.isFinite(limit) ? limit : ""}
                              oninput={(event) => limits[plan] = event.currentTarget.valueAsNumber} />
                          </label>
                          {#if running}<p role="status">Ждём итог текущего разбора.</p>{/if}
                          <button class="primary" disabled={busy || running || !Number.isInteger(limit) || limit < 1 || limit > 10} onclick={() => change("approve_analysis", rule)}>Разрешить авторазбор · лимит {Number.isFinite(limit) ? limit : "—"}</button>
                        </details>
                      {/key}
                    {/if}
                    {#if rule.watch.unavailable}
                      <div class="text-status-danger">Источник недоступен или данные неполны. Проверьте доступ и привязку.</div>
                    {/if}
                    {#if live(rule)}
                      <p>{rule.nextAt ? "Контрольный срок · " + formatTime(rule.nextAt, rule.spec.zone) + " · " + rule.spec.zone : "Контрольный срок снят. Наблюдение до отмены."}</p>
                      {#if checked === rule.id && !rule.watch.unavailable}<p role="status">Сверка завершена</p>{/if}
                    {/if}
                  {:else}
                    <p>{rule.spec.daily ? "Ежедневно" : "Разово"} · {rule.spec.at.replace("T", " ")} · {rule.spec.zone}</p>
                    {#if rule.nextAt}<p>Следующая проверка · {formatTime(rule.nextAt, rule.spec.zone)}</p>{/if}
                  {/if}
                  {#if rule.state === "paused"}
                    <p>При возобновлении {rule.watch ? "сразу сверим текущую версию" : "пропущенный срок проверим сразу, один раз"}.{rule.watch && rule.nextAt ? " Если срок прошёл, учтём его один раз." : ""}</p>
                  {/if}
                  {#if rule.alert && !(rule.watch && rule.alert === "unavailable") && !(last?.analysis && rule.alert === "changed")}
                    <div class={rule.alert === "unavailable" ? "text-status-danger" : "text-accent"}>{rule.alert === "unavailable" && !rule.watch ? "Не удалось проверить ревью" : outcomes[rule.alert]}</div>
                  {/if}
                  <div class="flex flex-wrap gap-1.5 pt-1">
                    {#if rule.alert && !rule.watch}<button disabled={busy} onclick={() => change("dismiss", rule)}>Скрыть сигнал</button>{/if}
                    {#if live(rule)}
                      {#if canSchedule}
                        {#if rule.watch && rule.state === "active"}<button disabled={busy} onclick={() => change("check", rule)}>Проверить сейчас</button>{/if}
                        {#if !rule.watch || rule.nextAt}<button disabled={busy} onclick={() => startEdit(rule)}>Изменить</button>{/if}
                        <button disabled={busy} onclick={() => change(rule.state === "active" ? "pause" : "resume", rule)}>{rule.state === "active" ? "Пауза" : "Возобновить"}</button>
                      {/if}
                      <button disabled={busy} onclick={() => change("cancel", rule)}>Отменить</button>
                    {/if}
                  </div>
                </section>
              {/each}
              {#if view.results.length || cancelled.length || before}
                <h3 class="font-medium" bind:this={historyTitle} tabindex="-1">История · время на этом устройстве</h3>
                {#if before}<button onclick={() => historyPage()}>К последним</button>{/if}
                {#each view.results as result (result.seq ?? `${result.ruleId}:${result.checkedAt}` )}
                  <section id={"schedule-result-"+result.seq} tabindex="-1" class="space-y-1 border-t border-border-subtle pt-2 focus:outline-accent">
                    {#if result.playbook}
                      <h4 class="font-medium">{result.object?.id ?? result.reason} · {triggers[result.trigger ?? ""] ?? "Новые задачи"} · v{result.playbook.version}</h4>
                      <details><summary class="cursor-pointer">{result.playbook.name} · текст v{result.playbook.version}</summary><div class="whitespace-pre-wrap">{result.playbook.text}</div></details>
                      {#if result.object}<p>{result.projectName} / zavod-inbox.json · версия {result.object.version}{#if result.previousResultSeq} · после #{result.previousResultSeq}{/if}</p>{/if}
                      {#if result.updatedVersion}<div class="text-accent">Обнаружена новая версия · {result.updatedVersion}. Автоматического перезапуска нет.</div>{/if}
                      <p>{formatTime(result.checkedAt)} · {result.reason}</p>
                      {#if result.ruleId && view.rules.some(r=>r.id===result.ruleId && (r.state!=="cancelled" || r.alert))}
                        <button onclick={() => document.getElementById("schedule-rule-"+result.ruleId)?.scrollIntoView()}>К правилу</button>
                      {/if}
                    {:else}
                    <h4 class={result.outcome === "unavailable" ? "text-status-danger" : "font-medium"}>
                      {result.reason} ·
                      {#if result.outcome === "changed"}{result.reviewUrl ? "Новое ревью" : "Изменился HEAD"}
                      {:else if result.outcome === "unavailable" && !result.startedAt}Не удалось проверить ревью
                      {:else}{outcomes[result.outcome]}{/if}
                    </h4>
                    <p>{formatTime(result.checkedAt)}{#if !result.startedAt || result.outcome === "unchanged"} · срок {formatTime(result.dueAt)}{/if}</p>
                    {#if result.reviewUrl}<p>{result.reviewUrl} {result.head?.slice(0, 8) ?? ""}</p>{/if}
                    {#if result.projectName}<p>Git HEAD · {result.projectName}</p>{/if}
                    {/if}
                    {#if result.analysis?.status === "deleted"}
                      <p class:text-status-danger={result.analysis.reason === "uncertain"}>{analysisText(result.analysis)}</p>
                    {:else if missing(result.targetSessionId)}
                      <p>Фоновый разговор недоступен</p>
                    {:else if result.analysis}
                      <div class={["failed","uncertain","interrupted","blocked"].includes(result.analysis.status) ? "text-status-danger" : "text-accent"}>
                        {analysisText(result.analysis)}
                      </div>
                      {#if result.analysis.turnId && onOpenTurn}
                        <button onclick={() => follow(result.targetSessionId ?? summary.id,result.analysis?.turnId)}>Открыть ход</button>
                      {:else}
                        <button onclick={() => open = false}>Продолжить вручную</button>
                      {/if}
                      {@render answer(result)}
                      {#if result.followUp && result.seq}
                        {@const fu = result.followUp}
                        {#if followUp && followUp.seq === result.seq}
                          {@const stale = !fu.plan || fu.plan !== followUp.plan || fu.version !== followUp.version || fu.mode !== followUp.mode}
                          <div class="space-y-1.5 rounded-md border border-border-default p-2">
                            <strong>{fu.mode === "retry" ? "Повторить разбор в прежнем разговоре" : "Разобрать обновление в прежнем разговоре"}</strong>
                            <p>{result.object?.id} · версия {fu.version ?? followUp.version} (после #{result.seq}) · инструкция v{fu.playbookVersion ?? result.playbook?.version}</p>
                            {#if view.analysisTarget}<p>{owner} · Pi · {view.analysisTarget.modelId} · {view.analysisTarget.thinkingLevel} · {view.analysisTarget.endpoint}</p>{/if}
                            <p>Один ход из лимита правила в прежнем фоновом разговоре без создания нового. Без инструментов и MCP. Переданный ход может быть платным.</p>
                            {#if stale}
                              <p role="alert">Условия или снимок изменились. Откройте действие заново.</p>
                            {:else}
                              <button class="primary" disabled={busy} onclick={() => submit({ action: "rerun_playbook", expectedSeq: view!.seq, ruleId: result.ruleId, resultSeq: result.seq, versionId: fu.version, plan: fu.plan })}>
                                {fu.mode === "retry" ? "Подтвердить повтор" : "Подтвердить разбор обновления"} · v{fu.version}
                              </button>
                            {/if}
                            <button disabled={busy} onclick={() => followUp = undefined}>Отмена</button>
                          </div>
                        {:else if fu.plan && fu.version}
                          <button class="primary" disabled={busy} onclick={() => { error = ""; followUp = { seq: result.seq!, mode: fu.mode, plan: fu.plan!, version: fu.version! }; }}>
                            {fu.mode === "retry" ? "Повторить разбор" : "Разобрать обновление"}
                          </button>
                        {:else if fu.reason}
                          <p>{fu.mode === "retry" ? "Повтор недоступен" : "Разбор обновления недоступен"} · {reasons[fu.reason] ?? fu.reason}</p>
                        {/if}
                      {/if}
                    {/if}
                    {#each result.versions ?? [] as version (version.id)}
                      <div class="flex flex-wrap items-center gap-1">
                        <code class="select-all">{version.id}</code>
                        {#if version.submittedAt}<p>{version.state} · {formatTime(version.submittedAt)}</p>{/if}
                        {#if version.acknowledged}
                          <span>Проверено</span>
                        {:else}
                          <button disabled={busy} onclick={() => change("ack", undefined, result, version.id)}>Отметить проверенной</button>
                        {/if}
                      </div>
                    {/each}
                    {#if (result.startedAt || (result.playbook && result.ruleId)) && !result.hidden}
                      <button disabled={busy} onclick={() => change("dismiss", undefined, result)}>Скрыть сигнал</button>
                    {/if}
                  </section>
                {/each}
                {#if view.results.length === 100 && view.supportsWatch}
                  <button onclick={() => historyPage(view?.results.at(-1)?.seq)}>Ещё</button>
                {/if}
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
  .schedule-body :global(textarea) { min-width: 0; width: 100%; border: 1px solid var(--color-border-default); border-radius: 7px; padding: 8px; }
  .schedule-body :global(p) { color: var(--color-text-secondary); font-size: 0.8rem; line-height: 1.45; }
  .schedule-body :global(label) { display: grid; gap: 5px; }
  .schedule-body :global(button), .schedule-body :global(input), .schedule-body :global(select) {
    min-height: 34px;
    border: 1px solid var(--color-border-default);
    border-radius: 7px;
    background-color: var(--color-bg-panel);
    padding: 6px 10px;
    font-size: 0.8125rem;
  }
  .schedule-body :global(input), .schedule-body :global(select) { min-width: 0; width: 100%; color-scheme: dark; }
  .schedule-body :global(button) { cursor: pointer; }
  .schedule-body :global(button):disabled { cursor: default; opacity: .5; }
  .schedule-body :global(button):hover:not(:disabled) { background-color: var(--color-bg-hover); }
  .schedule-body :global(.primary) { color: var(--color-accent); border-color: currentColor; }
  @media (pointer: coarse) {
    .schedule-body :global(button), .schedule-body :global(input), .schedule-body :global(select) { min-height: 44px; }
  }
</style>
