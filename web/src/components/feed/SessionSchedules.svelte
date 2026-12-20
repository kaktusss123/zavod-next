<script module lang="ts">
  // Consumed once by the destination header on the same node.
  let destination: {node: string; session: string; turn?: string; result?: number} | undefined;
</script>

<script lang="ts">
  import { Dialog } from "bits-ui";
  import Playbooks from "./Playbooks.svelte";
  import ScheduleEditor, { scheduleDraft, type ScheduleDraft } from "./ScheduleEditor.svelte";
  import ScheduleAnswer from "./ScheduleAnswer.svelte";
  import { onMount, tick, untrack } from "svelte";
  import type { Schemas, Session, SessionSummary } from "../../gen/client.js";
  import { ApiError, type ZavodApi } from "../../lib/api.js";
  import {
    analysisText,
    backgroundLabel,
    formatTime,
    gitObservation,
    isManualProblem,
    isOpenSchedule,
    scheduleStates,
    isScheduleFailure,
    pendingAnalysis,
    reasons,
    scheduleLabel,
    scheduleTriggers,
  } from "../../lib/schedulePresentation.js";
  import { formatSafeDeliveryReason } from "../../lib/deliveryPresentation.js";
  import { getPermissionModeMeta, type PermissionModeKindsMap } from "../../lib/permissionModes.js";
  import AnalysisSetup from "../ui/AnalysisSetup.svelte";
  import Icon from "../ui/Icon.svelte";

  type ScheduleView = Schemas["SessionSchedules"];
  type Rule = ScheduleView["rules"][number];
  type Result = ScheduleView["results"][number];
  type Change = Schemas["ScheduleChange"];
  let { api, summary, profile, permissionModeKinds, epoch, owner, online, compact, hasScheduleSession, onScheduleLink, onOpenTurn, onQuote }: {
    api: Pick<ZavodApi, "getSessionSchedules" | "getScheduleMessages" | "changeSchedule" | "setSessionChangeRequestLink">;
    summary: SessionSummary;
    permissionModeKinds?: PermissionModeKindsMap;
    profile?: Pick<Session, "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode" | "nativeSessionId">;
    epoch?: string;
    owner: string;
    online: boolean;
    compact: boolean;
    hasScheduleSession?: (node: string, session: string) => boolean;
    onScheduleLink?: (node: string, session: string) => void;
    onOpenTurn?: (turnId: string) => boolean;
    onQuote?: (node: string, session: string, text: string) => boolean;
  } = $props();

  function missing(session?: string) {
    return !!session && session !== summary.id && hasScheduleSession?.(summary.nodeId, session) === false;
  }
  function openTurn(id?: string) {
    if (editingPlaybook) return;
    if (id && onOpenTurn?.(id)) open = false;
    else error = "Ход пока не загружен. Сверьте историю сессии.";
  }
  function follow(session: string, turn?: string, result?: number) {
    if (editingPlaybook) return;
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
  let draft = $state<ScheduleDraft>();
  let playbookDraft = $state<Schemas["Playbook"]>();
  let playbookSchedule = $state<{ spec: Schemas["ScheduleSpec"]; base?: Rule }>();
  let followUp = $state<{ seq: number; mode: "retry" | "update"; plan: string; version: string }>();
  let readVersion = 0;
  let historyTitle = $state<HTMLHeadingElement>();
  let errorNotice = $state<HTMLDivElement>();
  const editingPlaybook = $derived(!!playbookDraft || !!playbookSchedule);
  const supported = $derived(summary.scheduleSeq !== undefined && !!epoch);
  const appendDraft = $derived(onQuote && !view?.archived && !busy ? insertQuote : undefined);
  const insert = $derived(editingPlaybook ? undefined : appendDraft);
  const alert = $derived(online ? summary.scheduleAlert : undefined);
  const canSchedule = $derived(view?.enabled && !view.archived);
  const showAnalysisSetup = $derived(view?.analysisReason
    ? view.analysisReason.startsWith("pi_") || view.analysisReason === "configuration"
    : canSchedule && view?.supportsPlaybooks && !view.background && !view.analysisOnly && !view.analysisTarget && !view.rules.some((r) => r.continuation));
  const optionalPiSetup = $derived(view?.supportsContinuation && showAnalysisSetup && !view.analysisOnly &&
    !view.rules.some(r => r.analysis && !r.analysis.revoked && !r.spec.workingInbox));

  const sessionRules = $derived(view?.rules.filter(r => !r.instruction || r.continuation) ?? []);
  const openRules = $derived(sessionRules.filter(isOpenSchedule));
  const alerts = $derived(sessionRules.filter(rule => !isOpenSchedule(rule) && rule.alert));
  const cancelled = $derived(view?.rules.filter((rule) => rule.state === "cancelled" && !rule.alert) ?? []);
  const workingProfile = $derived([summary.harness, profile?.modelId, profile?.thinkingLevel, profile?.serviceTier,
    "права · " + (profile?.permissionMode ? getPermissionModeMeta(profile.permissionMode, permissionModeKinds).label : "по умолчанию")].filter(Boolean).join(" · "));

  function workingItem(result: Result) {
    return result.object && view?.rules.find(r => r.id === result.ruleId)?.spec.workingInbox;
  }

  async function insertQuote(text: string) {
    if (onQuote?.(summary.nodeId, summary.id, text)) {
      quoted = true;
      open = false;
      return;
    }
    error = "Не удалось добавить текст в черновик. Проверьте состояние отправки и повторите попытку.";
    await tick();
    errorNotice?.scrollIntoView?.({ block: "nearest" });
  }

  // Show the saved rule from the owner, never a model's promise or a tool argument.
  const waitingSeq = $derived(online && supported && summary.snoozeIndefinite && summary.scheduleSeq);
  export function savedWait() {
    if (!waitingSeq || view?.seq !== waitingSeq || view.archived || !view.enabled) return;
    const active = sessionRules.filter(r => r.state === "active");
    const rule = active.find(r => r.revision === waitingSeq && !r.analysis);
    if (rule) return { rule, total: active.length, here: active.filter(r => r.continuation).length };
  }
  let focusWait = "";
  export function showWait(id: string) {
    focusWait = id;
    open = true;
  }

  async function load() {
    if (!api.getSessionSchedules || (!open && !waitingSeq) || !online || !supported) return;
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

  const ownerBusy = $derived(
    summary.status === "running" ||
    summary.status === "stopping" ||
    summary.status === "waiting_input",
  );
  const readKey = $derived(!open ? waitingSeq : online && supported && JSON.stringify([
    summary.scheduleSeq,
    summary.scheduleAlert,
    summary.archivedAt,
    summary.changeRequests?.map((link) => [link.source, link.url, link.state]),
    ownerBusy,
    summary.queuedCount > 0,
    summary.pendingDialogsCount > 0,
    (summary.runningSubagentCount ?? 0) > 0,
    summary.queuePaused,
    summary.hasUncertain,
    profile?.modelId,
    profile?.thinkingLevel,
    profile?.serviceTier,
    profile?.permissionMode,
    profile?.nativeSessionId,
  ]));
  $effect(() => {
    if (!readKey || !open) {
      readVersion++;
      if (!readKey) view = undefined;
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
    if (readKey) untrack(() => { void load(); });
  });

  async function historyPage(cursor?: number) {
    before = cursor;
    await load();
    historyTitle?.focus();
  }

  function replaceDraft(value?: ScheduleDraft) {
    error = "";
    draft = value;
  }

  async function change(action: Change["action"], rule?: Rule, result?: Result, versionId?: string) {
    if (!api.changeSchedule || !view || busy || !online || !supported) return;
    const body: Change = { action, expectedSeq: view.seq, ruleId: rule?.id };
    if (action === "confirm_analysis_target") body.plan = view.replacementPlan;
    if (action === "approve_analysis" && rule?.analysisPlan) {
      body.plan = rule.analysisPlan;
      body.limit = limits[rule.analysisPlan] ?? 1;
    }
    if (result) {
      body.ruleId = result.ruleId || undefined;
      body.resultSeq = result.seq;
      if (versionId) body.versionId = versionId;
    }
    await submit(body);
  }

  async function confirmReview(url: string) {
    if (!api.setSessionChangeRequestLink || !view?.reviewCandidates?.includes(url) || busy || !online) return;
    busy = true;
    error = "";
    try {
      await api.setSessionChangeRequestLink(summary.nodeId, summary.id, { url, linked: true });
    } catch {
      error = "Не удалось подтвердить PR. Проверьте связь в проекте.";
    } finally {
      await load();
      busy = false;
    }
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
        else if (err.message.includes("expected a reason of 1 to 300")) error = "Текст не сохранён. На этой машине действует ограничение в 300 символов. Полный текст оставлен в форме.";
        else if (err.message.includes("full instruction")) error = "Текст не сохранён. Укажите от 1 до 4000 символов без нулевого байта.";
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
          <button disabled={busy || editingPlaybook} onclick={() => follow(target)}>{profileChanged ? "Параметры разбора" : "Проверить установку Pi"}</button>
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

{#snippet analysisActions(result: Result)}
  {@const target = result.targetSessionId ?? summary.id}
  {@const turn = result.analysis?.turnId}
  {#if turn && !missing(target)}
    {#if !workingItem(result) && api.getScheduleMessages && epoch && result.seq && target !== summary.id && result.analysis?.status === "completed"}
      {#key result.seq}
        <ScheduleAnswer read={api.getScheduleMessages} node={summary.nodeId} {epoch}
          {target} seq={result.seq} {turn} git={gitObservation(result)} item={result.object} {insert} />
      {/key}
    {/if}
    {#if onOpenTurn}
      <button disabled={editingPlaybook} onclick={() => follow(target, turn)}>
        {target === summary.id ? "Открыть ход" : workingItem(result) ? "Открыть разговор заявки" : "Открыть ход в фоне (без инструментов)"}
      </button>
    {/if}
  {/if}
{/snippet}

<Dialog.Root bind:open>
  <Dialog.Trigger
    aria-label={alert ? `Поручения. ${scheduleLabel(alert)}` : "Поручения"}
    data-testid="session-schedules"
    class="relative inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md text-xs hover:bg-white/5 {compact ? 'h-11 w-11' : 'h-7 px-2'} {isScheduleFailure(alert) ? 'text-status-danger' : alert ? 'text-accent' : 'text-text-secondary'}"
  >
    <Icon name="bell" size={16} />
    {#if summary.background}Фон{:else if !compact}{summary.analysisOnly ? "Только анализ" : "Поручения"}{/if}
    {#if alert}<span class="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-current"></span>{/if}
  </Dialog.Trigger>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 bg-black/60 backdrop-blur-[1px]" style="z-index: var(--zavod-z-modal)" />
    <Dialog.Content
      data-testid="schedule-dialog"
      onOpenAutoFocus={(event) => {
        if (!focusWait) return;
        const el = document.getElementById("schedule-rule-" + focusWait);
        focusWait = "";
        if (el) {
          event.preventDefault();
          el.focus();
        }
      }}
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
              <ScheduleEditor {view} bind:draft {busy} {insert} replace={replaceDraft} send={submit} />
            {:else}
              {#if view.problem}
                {@const problem = view.problem}
                <section class="space-y-2 rounded-lg border border-status-danger/60 p-3">
                  <h3 class="font-medium text-status-danger">Требует внимания · {problem.reason}</h3>
                  {#if problem.object}<p>Заявка {problem.object.id} · версия {problem.object.version}</p>{/if}
                  {#if problem.analysis}{analysisText(problem.analysis, problem.trigger)} · {formatTime(problem.checkedAt)}{/if}
                  <div class="flex flex-wrap gap-1">
                    {#if problem.analysis?.turnId && !missing(problem.targetSessionId)}<button disabled={editingPlaybook} onclick={() => follow(problem.targetSessionId ?? summary.id,problem.analysis?.turnId)}>К проблемному ходу</button>{/if}
                    <button disabled={busy} onclick={() => change("dismiss",undefined,problem)}>Скрыть этот сигнал</button>
                  </div>
                </section>
              {/if}
              {#if view.background}
                {@const bg = view.background}
                <div class="space-y-2">
                  <strong>{backgroundLabel(bg)}</strong>
                  {#if view.analysisOnly}
                    <p>Напоминания действуют только в этом разговоре. Запустить из него ещё один разбор нельзя.</p>
                  {:else}
                    <p>Здесь можно продолжить работу с инструментами. Обновления этой заявки поступают в этот же разговор после подтверждения.</p>
                  {/if}
                  <div class="flex flex-wrap gap-1">
                    <button disabled={editingPlaybook} onclick={() => openTurn(bg.turnId)}>Исходный ход</button>
                    {#if missing(bg.ownerSessionId)}
                      <span>Разговор с правилом недоступен</span>
                    {:else}
                      <button class="primary" disabled={editingPlaybook} onclick={() => follow(bg.ownerSessionId,undefined,bg.resultSeq)}>{bg.ruleId ? "К правилу и результату" : "К результату запуска"}</button>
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
                      <p>Отзовём разрешения для прежней установки. Разрешение правила для текущей установки Pi сохранится. Подтверждение не запускает модель.</p>
                      <button class="primary" disabled={busy} onclick={() => change("confirm_analysis_target")}>Подтвердить новую установку Pi</button>
                    {/key}
                  {:else if view.analysisReason}
                    <p role="alert">{formatSafeDeliveryReason(view.analysisReason) || reasons[view.analysisReason]}</p>
                  {:else}
                    <p>Можно продолжать вручную без инструментов и MCP. Отзыв отключает будущие разборы. Текущий ход можно остановить в чате.</p>
                  {/if}
                </div>
              {:else if view.supportsContinuation}
                <p>Попросите агента в чате продолжить работу по событию или в нужное время. Он вернётся в этот разговор с прежними инструментами и правами.</p>
                <p>«Просто напомни» вернёт разговор в список без вызова модели.</p>
                {#if !view.archived && view.reviewCandidates?.length && api.setSessionChangeRequestLink}
                  <div class="space-y-1">
                    <p>Завод нашёл PR по ветке. Подтвердите нужный для этого разговора, затем попросите агента следить за ревью.</p>
                    {#each view.reviewCandidates as url (url)}
                      <button disabled={busy} onclick={() => confirmReview(url)}>Подтвердить {url.slice(19)}</button>
                    {/each}
                  </div>
                {/if}
                {#if view.reviewTargets.length || view.reviewCandidates?.length}
                  <p>Следим за опубликованными ревью другого автора на текущем коммите GitHub PR. В PR должно быть не больше 100 ревью. Комментарии в общей ленте и обсуждения GitLab не учитываются.</p>
                {/if}
              {:else}
                <p>Уведомления не вызывают модель. Разборы требуют отдельного разрешения.</p>
              {/if}
              {@const setupProblem = view.analysisReason && (reasons[view.analysisReason] ?? view.analysisReason)}
              {#if !view.analysisOnly && setupProblem && !optionalPiSetup}
                <p>{view.supportsContinuation ? "Отдельный разбор в Pi недоступен" : "Разбор недоступен"} · {setupProblem}.</p>
              {/if}
              {#if showAnalysisSetup}
                <AnalysisSetup {owner} harness={summary.harness} problem={optionalPiSetup ? setupProblem : undefined} />
              {/if}
              {#if !view.enabled && !view.analysisOnly && !(view.supportsContinuation && view.seq === 0)}
                <p>При включении агент через MCP сможет управлять напоминаниями и проверками ревью вручную привязанных GitHub PR.</p>
                {#if view.supportsWatch}
                  <p>Также сможет следить за новыми ревью и за HEAD присоединённых проектов Git.</p>
                {/if}
                {#if view.supportsPlaybooks}
                  <p>{view.supportsContinuation ? "Агент сможет сохранять инструкции и назначать их на время или событие." : "Сможет подготовить правило для инструкции на паузе."}</p>
                {/if}
              {/if}
              {#if !view.supportsWatch}<p>Для наблюдения за изменениями обновите Завод на этой машине.</p>{/if}
              <div class="flex flex-wrap gap-2">
                {#if view.supportsContinuation && view.seq === 0 && !view.archived}
                  <button disabled={busy} onclick={() => change("disable")}>Запретить поручения в чате</button>
                {/if}
                {#if canSchedule}<button class="primary" disabled={busy} onclick={() => replaceDraft(scheduleDraft())}>Новое поручение</button>{/if}
                {#if canSchedule && view.supportsWatch}<button disabled={busy} onclick={() => replaceDraft(scheduleDraft(undefined, view))}>Следить за изменениями</button>{/if}
                <button disabled={busy || (!view.enabled && view.archived)} onclick={() => change(view?.enabled ? "disable" : "enable")}>
                  {view.enabled ? "Выключить поручения" : view.supportsContinuation && view.seq === 0 ? "Настроить вручную" : "Включить поручения"}
                </button>
                {#if view.results.length || cancelled.length || before}
                  <button onclick={() => before ? historyPage() : historyTitle?.focus()}>К истории</button>
                {/if}
              </div>
              {#if view.supportsPlaybooks}
                <Playbooks
                  {view}
                  {owner}
                  {workingProfile}
                  insert={appendDraft}
                  title={summary.title || summary.id}
                  {busy}
                  {analysisIssue}
                  send={submit}
                  bind:draft={playbookDraft}
                  bind:schedule={playbookSchedule}
                />
              {/if}
              {#if !view.enabled && openRules.length}<p>Проверки выключены. Поручения с запуском агента останутся на паузе и после включения.</p>{/if}
              {#each [...openRules, ...alerts] as rule (rule.id)}
                {@const last = (rule.watch || rule.continuation) && !before ? view.results.find((item) => item.ruleId === rule.id && !item.hidden) : undefined}
                <section id={"schedule-rule-"+rule.id} tabindex="-1" class="space-y-1.5 rounded-lg border border-border-default p-3">
                  <div class="flex items-start justify-between gap-2">
                    <h3 class="font-medium whitespace-pre-wrap">{rule.spec.reason}</h3>
                    {#if rule.state !== "completed"}
                      <span class="shrink-0 text-xs text-text-secondary">{rule.state === "active" && !canSchedule ? "Приостановлено" : scheduleStates[rule.state]}</span>
                    {/if}
                  </div>
                  {#if rule.spec.reviewUrl}<p>{rule.spec.reviewUrl}</p>{/if}
                  {#if rule.continuation}
                    <p>Исполнитель · {summary.harness} · в этом разговоре с его обычными правами</p>
                    {#if rule.instruction}
                      <details><summary class="cursor-pointer">{rule.instruction.name} · v{rule.instruction.version}</summary><div class="whitespace-pre-wrap">{rule.instruction.text}</div></details>
                    {/if}
                    {#if isOpenSchedule(rule) && (summary.status === "interrupted" || summary.status === "error")}
                      <p role="status">Чтобы продолжить после остановки или ошибки, завершите ручной ход в этом разговоре.</p>
                    {:else if isOpenSchedule(rule) && summary.queuePaused}
                      <p role="status">Очередь на паузе. Поручение дождётся её возобновления.</p>
                    {:else if rule.continuation === "waiting" && rule.state === "active"}
                      <p role="status">Событие получено. Ждём завершения текущей работы и очереди.</p>
                    {/if}
                  {:else if isOpenSchedule(rule) && !rule.analysis}
                    <p>Только уведомление · агент не запустится</p>
                  {/if}
                  {#if last?.analysis}
                    <div role="status" class={["failed","uncertain","interrupted","blocked"].includes(last.analysis.status) ? "text-status-danger" : "text-accent"}>
                      {analysisText(last.analysis, last.trigger)}{last.head ? " · " + last.head.slice(0, 8) : ""}
                    </div>
                    {@render analysisActions(last)}
                  {/if}
                  {#if rule.watch}
                    <p>{rule.watch.projectName ? "Git HEAD · " + rule.watch.projectName : "Новые ревью"} · от {rule.watch.initialHead.slice(0, 10)} · последняя вершина {rule.watch.head.slice(0, 10)}</p>
                    {@const grant = rule.analysis}
                    {#if grant}
                      <div>Авторазбор · {grant.revoked ? "отключён" : grant.remaining ? `осталось ${grant.remaining} из ${grant.limit}` : "лимит исчерпан"}</div>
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
                          <p>Разбор проходит без файлов и истории рабочего разговора. Передадим причину наблюдения и {rule.spec.reviewUrl ? "ссылку на PR, SHA, статус, время и ID ревью любого другого автора без текста замечаний" : "название проекта и SHA без текста коммита"}.</p>
                          {#if !rule.spec.reviewUrl}
                            <p>Pi может сверить версию с вашей целью. Для проверки кода достаточно уведомления без авторазбора. В истории выберите «Добавить версию в черновик» и попросите рабочего агента проверить коммит.</p>
                          {/if}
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
                    {#if isOpenSchedule(rule)}
                      <p>{rule.nextAt ? "Контрольный срок · " + formatTime(rule.nextAt, rule.spec.zone) + " · " + rule.spec.zone : rule.spec.at ? "Контрольный срок снят. Наблюдение до отмены." : "Без срока · до отмены"}</p>
                      {#if checked === rule.id && !rule.watch.unavailable}<p role="status">Сверка завершена</p>{/if}
                    {/if}
                  {:else}
                    <p>{rule.spec.daily ? "Ежедневно" : "Разово"} · {rule.spec.at.replace("T", " ")} · {rule.spec.zone}</p>
                    {#if rule.nextAt}<p>Следующая проверка · {formatTime(rule.nextAt, rule.spec.zone)}</p>{/if}
                  {/if}
                  {#if rule.state === "paused"}
                    <p>При возобновлении {rule.watch ? "сразу сверим текущую версию" : "пропущенный срок проверим сразу, один раз"}.{rule.watch && rule.nextAt ? " Если срок прошёл, учтём его один раз." : ""}</p>
                  {/if}
                  {#if rule.alert && !(rule.watch && rule.alert === "unavailable") && !((rule.continuation || last?.analysis) && rule.alert === "changed")}
                    <div class={isScheduleFailure(rule.alert) ? "text-status-danger" : "text-accent"}>{rule.alert === "unavailable" && !rule.watch ? "Не удалось проверить ревью" : scheduleLabel(rule.alert)}</div>
                  {/if}
                  <div class="flex flex-wrap gap-1.5 pt-1">
                    {#if rule.alert && !rule.watch && !rule.continuation}<button disabled={busy} onclick={() => change("dismiss", rule)}>Скрыть сигнал</button>{/if}
                    {#if isOpenSchedule(rule)}
                      {#if canSchedule}
                        {#if rule.watch && rule.state === "active"}<button disabled={busy} onclick={() => change("check", rule)}>Проверить сейчас</button>{/if}
                        {#if !rule.watch || rule.nextAt || rule.continuation === "here"}<button disabled={busy} onclick={() => replaceDraft(scheduleDraft(rule))}>Изменить</button>{/if}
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
                  {@const git = gitObservation(result)}
                  <section id={"schedule-result-"+result.seq} tabindex="-1" class="space-y-1 border-t border-border-subtle pt-2 focus:outline-accent">
                    {#if result.playbook && result.trigger !== "continuation"}
                      <h4 class="font-medium">{result.object?.id ?? result.reason} · {scheduleTriggers[result.trigger ?? ""] ?? "Новые задачи"} · v{result.playbook.version}</h4>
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
                      {:else}{scheduleLabel(result.outcome)}{/if}
                    </h4>
                    <p>{formatTime(result.checkedAt)}{#if !result.startedAt || result.outcome === "unchanged"} · срок {formatTime(result.dueAt)}{/if}</p>
                    {#if result.playbook}
                      <details><summary class="cursor-pointer">{result.playbook.name} · v{result.playbook.version}</summary><div class="whitespace-pre-wrap">{result.playbook.text}</div></details>
                    {/if}
                    {#if result.reviewUrl}<p>{result.reviewUrl} {result.head?.slice(0, 8) ?? ""}</p>{/if}
                    {#if result.projectName}<p>Git HEAD · {result.projectName}</p>{/if}
                    {/if}
                    {#if result.analysis?.status === "deleted"}
                      <p class:text-status-danger={result.analysis.reason === "uncertain"}>{analysisText(result.analysis)}</p>
                    {:else if missing(result.targetSessionId)}
                      <p>Фоновый разговор недоступен</p>
                    {:else if result.analysis}
                      <div class={["failed","uncertain","interrupted","blocked"].includes(result.analysis.status) ? "text-status-danger" : "text-accent"}>
                        {analysisText(result.analysis, result.trigger)}
                      </div>
                      {@render analysisActions(result)}
                      {#if !result.analysis.turnId || !onOpenTurn}
                        <button disabled={editingPlaybook} onclick={() => { if (!editingPlaybook) open = false; }}>Продолжить вручную</button>
                      {/if}
                      {#if result.followUp && result.seq}
                        {@const fu = result.followUp}
                        {#if followUp && followUp.seq === result.seq}
                          {@const stale = !fu.plan || fu.plan !== followUp.plan || fu.version !== followUp.version || fu.mode !== followUp.mode}
                          <div class="space-y-1.5 rounded-md border border-border-default p-2">
                            <strong>{fu.mode === "retry" ? "Повторить разбор в прежнем разговоре" : "Разобрать обновление в прежнем разговоре"}</strong>
                            <p>{result.object?.id} · версия {fu.version ?? followUp.version} (после #{result.seq}) · инструкция v{fu.playbookVersion ?? result.playbook?.version}</p>
                            {#if workingItem(result)}
                              <p>{owner} · {workingProfile}</p>
                              <p>Один ход из лимита в прежнем разговоре заявки с его инструментами и проектами. Ход может быть платным.</p>
                            {:else}
                              {#if view.analysisTarget}<p>{owner} · Pi · {view.analysisTarget.modelId} · {view.analysisTarget.thinkingLevel} · {view.analysisTarget.endpoint}</p>{/if}
                              <p>Один ход из лимита правила в прежнем фоновом разговоре без создания нового. Без инструментов и MCP. Переданный ход может быть платным.</p>
                            {/if}
                            {#if stale}
                              <p role="alert">Условия или снимок изменились. Откройте действие заново.</p>
                            {:else}
                              <button class="primary" disabled={busy} onclick={() => submit({ action: "rerun_playbook", workingInbox: workingItem(result), expectedSeq: view!.seq, ruleId: result.ruleId, resultSeq: result.seq, versionId: fu.version, plan: fu.plan })}>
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
                          {#if fu.reason === "analysis_target_changed" && result.targetSessionId && result.targetSessionId !== summary.id && onScheduleLink && !missing(result.targetSessionId)}
                            <button disabled={busy || editingPlaybook} onclick={() => follow(result.targetSessionId!)}>Проверить установку Pi</button>
                          {/if}
                        {/if}
                      {/if}
                    {/if}
                    {#if git && result.outcome === "changed" && insert && !view.analysisOnly}
                      <button onclick={() => insert?.("Версия из наблюдения\n" + git.header + "\n")}>Добавить версию в черновик</button>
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
                    {#if !result.hidden && !pendingAnalysis(result) && (result.startedAt || result.trigger === "continuation" || (result.playbook && (result.ruleId || isManualProblem(result.analysis))))}
                      <button disabled={busy} onclick={() => change("dismiss", undefined, result)}>
                        {result.object ? "Скрыть сигнал разбора" : "Скрыть сигнал"}
                      </button>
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
