<script module lang="ts">
  // Consumed once by the destination header on the same node.
  let destination = $state<{node: string; session: string}>();
  export function openSessionSchedules(node: string, session: string) {
    destination = {node, session};
  }
</script>

<script lang="ts">
  import { Dialog } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { NodeInfo, Schemas, Session, SessionSummary } from "../../gen/client.js";
  import { ApiError, type ZavodApi } from "../../lib/api.js";
  import { safeExternalHttpUrl } from "../../lib/crq.js";
  import { formatExecutorLabel } from "../../lib/executionSettings.js";
  import { getPermissionModeMeta, type PermissionModeKindsMap } from "../../lib/permissionModes.js";
  import {
    discussionTarget,
    executionText,
    formatTime,
    isDefaultDiscussionCondition,
    isOpenSchedule,
    isScheduleFailure,
    pendingExecution,
    resolveDiscussionFilterModel,
    resolveSessionModelLabel,
    scheduleLabel,
    scheduleStates,
    type DiscussionFilterModel,
  } from "../../lib/schedulePresentation.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";
  import ScheduleEditor, { scheduleDraft, type ScheduleDraft } from "./ScheduleEditor.svelte";

  type ScheduleView = Schemas["SessionSchedules"];
  type Rule = ScheduleView["rules"][number];
  type Result = ScheduleView["results"][number];
  type Change = Schemas["ScheduleChange"];

  let {
    api,
    summary,
    profile,
    node,
    permissionModeKinds,
    filterModel,
    chatModelLabel,
    epoch,
    owner,
    online,
    compact,
    onOpenTurn,
    onQuote,
    onEnsureTriggerSettings,
    onOpenTriggerModelSettings,
  }: {
    api: Pick<ZavodApi, "getSessionSchedules" | "changeSchedule" | "setSessionChangeRequestLink">;
    summary: SessionSummary;
    node?: NodeInfo;
    permissionModeKinds?: PermissionModeKindsMap;
    profile?: Pick<Session, "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode" | "nativeSessionId">;
    filterModel?: DiscussionFilterModel;
    chatModelLabel?: string;
    epoch?: string;
    owner: string;
    online: boolean;
    compact: boolean;
    onOpenTurn?: (turnId: string) => boolean;
    onQuote?: (node: string, session: string, text: string) => boolean;
    onEnsureTriggerSettings?: () => void;
    onOpenTriggerModelSettings?: (triggerEl?: HTMLElement | null) => void;
  } = $props();

  function openTurn(id?: string) {
    if (id && onOpenTurn?.(id)) open = false;
    else error = "Ход пока не загружен. Сверьте историю сессии.";
  }

  $effect(() => {
    const link = destination;
    if (link?.node !== summary.nodeId || link.session !== summary.id) return;
    destination = undefined;
    open = true;
  });

  let open = $state(false);
  let quoted = false;
  let openingSettings = false;
  let view = $state<ScheduleView>();
  let busy = $state(false);
  let error = $state("");
  let before = $state<number>();
  let checked = $state("");
  let draft = $state<ScheduleDraft>();
  let historyOpen = $state(false);
  let focusResult = $state<number>();
  let readVersion = 0;
  let triggerBtnEl = $state<HTMLButtonElement | null>(null);
  let historyTitle = $state<HTMLHeadingElement>();
  let errorNotice = $state<HTMLDivElement>();

  const supported = $derived(summary.scheduleSeq !== undefined && !!epoch);
  const insert = $derived(onQuote && !view?.archived && !busy ? insertQuote : undefined);
  const alert = $derived(online ? summary.scheduleAlert : undefined);
  const canSchedule = $derived(view?.enabled && !view.archived);
  const sessionRules = $derived(view?.rules.filter(r => r.spec.discussion !== "offer") ?? []);
  const openRules = $derived(sessionRules.filter(isOpenSchedule));
  const alerts = $derived(sessionRules.filter(rule => !isOpenSchedule(rule) && rule.alert));
  const cancelled = $derived(
    view?.rules.filter((rule) => rule.state === "cancelled" && !rule.alert && rule.spec.discussion !== "offer") ?? [],
  );
  const historyCount = $derived((view?.results.length ?? 0) + cancelled.length);
  const hasHistory = $derived(historyCount > 0 || before !== undefined);
  const showHistory = $derived(historyOpen || before !== undefined || focusResult !== undefined);

  const effectivePermissionKinds = $derived(
    permissionModeKinds ??
      node?.capabilities?.find((cap) => cap.harness === summary.harness)?.permissionModeKinds,
  );
  const elevatedPermission = $derived.by(() => {
    if (!profile?.permissionMode) return undefined;
    const meta = getPermissionModeMeta(profile.permissionMode, effectivePermissionKinds);
    return meta.elevated ? meta.label : undefined;
  });
  const resolvedChatModel = $derived(
    chatModelLabel?.trim() ||
      resolveSessionModelLabel(node?.capabilities, summary.harness, profile?.modelId) ||
      formatExecutorLabel(summary.harness),
  );
  const effectiveFilterModel = $derived<DiscussionFilterModel>(
    filterModel ??
      resolveDiscussionFilterModel({
        node,
        triggerModel: undefined,
        settingsLoaded: false,
        sessionHarness: summary.harness,
        sessionModelId: profile?.modelId,
      }),
  );

  function handleOpenTriggerSettings(): void {
    openingSettings = true;
    open = false;
    onOpenTriggerModelSettings?.(triggerBtnEl ?? null);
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
  const waitingSeq = $derived(online && supported && summary.snoozeIndefinite && summary.schedule?.waiting !== false && summary.scheduleSeq);
  // The header and composer share the owner snapshot for the open chat.
  const offerSeq = $derived(online && supported && !summary.archivedAt && summary.scheduleSeq);
  export function discussionOffer() {
    if (!offerSeq || !view || view.archived || !api.changeSchedule) return;
    const rule = view.rules.find(r => r.state === "paused" && r.spec.discussion === "offer");
    if (!rule?.spec.reviewUrl) return;
    return {
      nodeId: view.nodeId, sessionId: view.sessionId, epoch, rule, seq: view.seq,
      busy: busy || view.seq < offerSeq,
      available: view.enabled && !!view.discussionTargets?.includes(rule.spec.reviewUrl),
      elevatedPermission,
      send: async (body: Change) => await submit(body) ? "" : error || "Сверьте состояние поручений.",
    };
  }

  export function savedWait() {
    if (!waitingSeq || view?.seq !== waitingSeq || view.archived || !view.enabled) return;
    const active = sessionRules.filter(r => r.state === "active");
    if (active.length === 0) return;
    const preferredId = summary.schedule?.ruleId;
    const rule = (preferredId ? active.find(r => r.id === preferredId) : undefined)
      ?? [...active].sort((a, b) => {
        const aw = Boolean(a.watch);
        const bw = Boolean(b.watch);
        if (aw !== bw) return aw ? -1 : 1;
        const at = a.nextAt ? Date.parse(a.nextAt) : Number.POSITIVE_INFINITY;
        const bt = b.nextAt ? Date.parse(b.nextAt) : Number.POSITIVE_INFINITY;
        if (at !== bt) return at - bt;
        return a.id.localeCompare(b.id);
      })[0];
    if (rule) return { rule, total: active.length, here: active.filter(r => r.continuation).length };
  }

  let focusWait = "";
  export function showWait(id: string) {
    focusWait = id;
    open = true;
  }

  export function showResult(seq: number) {
    focusResult = seq;
    historyOpen = true;
    open = true;
  }

  async function load() {
    if (!api.getSessionSchedules || (!open && !waitingSeq && !offerSeq) || !online || !supported) return;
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
  const readKey = $derived(!open
    ? (offerSeq || waitingSeq) && JSON.stringify([offerSeq, waitingSeq, summary.changeRequests?.map(link => [link.source, link.url])])
    : online && supported && JSON.stringify([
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
      error = "";
      if (!open) {
        draft = undefined;
        before = undefined;
        checked = "";
        historyOpen = false;
        focusResult = undefined;
      }
    }
    if (readKey) untrack(() => { void load(); });
  });

  $effect(() => {
    void epoch;
    if (open && online) {
      untrack(() => { onEnsureTriggerSettings?.(); });
    }
  });

  function toggleHistory() {
    if (showHistory) {
      const wasPaged = before !== undefined;
      historyOpen = false;
      focusResult = undefined;
      before = undefined;
      if (wasPaged) void load();
      return;
    }
    historyOpen = true;
  }

  function historyResultBadge(
    result: Result,
    isDiscussion: boolean,
  ): { label: string; tone: "danger" | "warning" | "neutral" } {
    if (result.outcome === "changed") {
      if (isDiscussion) {
        const versions = result.versions ?? [];
        const hasCI = versions.some((v) => v.state === "CI_FAILED");
        const hasComments = versions.some((v) => v.state !== "CI_FAILED");
        if (hasCI && !hasComments) return { label: "Сбой CI", tone: "danger" };
        if (hasCI && hasComments) return { label: "Обсуждение и CI", tone: "warning" };
        return { label: "Обсуждение", tone: "neutral" };
      }
      return { label: "Новое ревью", tone: "neutral" };
    }
    if (result.outcome === "unavailable" && !result.startedAt) {
      return { label: "Не удалось проверить ревью", tone: "danger" };
    }
    return {
      label: scheduleLabel(result.outcome),
      tone: isScheduleFailure(result.outcome) ? "danger" : "neutral",
    };
  }

  async function historyPage(cursor?: number) {
    before = cursor;
    historyOpen = true;
    await load();
    await tick();
    historyTitle?.focus();
  }

  function replaceDraft(value?: ScheduleDraft) {
    error = "";
    draft = value;
  }

  async function change(action: Change["action"], rule?: Rule, result?: Result, versionId?: string) {
    if (!api.changeSchedule || !view || busy || !online || !supported) return;
    const body: Change = { action, expectedSeq: view.seq, ruleId: rule?.id };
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
      if (!body.resultSeq) before = undefined;
      if (action === "check" && body.ruleId) checked = body.ruleId;
      if (action === "create" || action === "edit" || action === "watch") draft = undefined;
      return true;
    } catch (err) {
      if (err instanceof ApiError && err.isUncertain) {
        error = "Исход команды неизвестен. Проверьте состояние перед повтором.";
      } else if (err instanceof ApiError && err.status === 400) {
        if (action === "accept_discussion" && err.message.includes("discussion unavailable")) error = "Обсуждение закрыто или недоступно. Проверьте доступ.";
        else if (action === "accept_discussion") error = "Не удалось включить отбор. Проверьте модель триггеров или чата и доступ к обсуждению.";
        else if (err.message.includes("watch source")) error = "Наблюдение не создано. Не удалось прочитать источник целиком. Проверьте доступ и повторите.";
        else if (err.message.includes("expected a reason of 1 to 300")) error = "Текст не сохранён. На этой машине действует ограничение в 300 символов. Полный текст оставлен в форме.";
        else if (err.message.includes("full instruction")) error = "Текст не сохранён. Укажите от 1 до 4000 символов без нулевого байта.";
        else if (err.message.includes("time zone")) error = "Неизвестный часовой пояс. Укажите, например, Europe/Moscow.";
        else if (err.message.includes("ambiguous")) error = "Это время повторяется при переводе часов. Выберите другое время.";
        else error = "Проверьте дату и время. Разовый срок должен быть в будущем и существовать в выбранном часовом поясе.";
      } else if (err instanceof ApiError && err.isForbidden) {
        error = "Нет разрешения. Проверьте настройки и привязку объекта.";
      } else if (err instanceof ApiError && err.isConflict) {
        if (err.details?.reason === "schedule_limit") error = "В списке уже 32 поручения. Отмените ненужное или скройте сигнал у завершённого поручения.";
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

{#snippet executionActions(result: Result)}
  {@const turn = result.execution?.turnId}
  {#if turn && onOpenTurn}
    <Button variant="secondary" size="xs" onclick={() => openTurn(turn)}>Открыть ход</Button>
  {/if}
{/snippet}

<Dialog.Root bind:open>
  <Dialog.Trigger>
    {#snippet child({ props })}
      <button
        {...props}
        bind:this={triggerBtnEl}
        type="button"
        aria-label={alert ? `Поручения. ${scheduleLabel(alert)}` : "Поручения"}
        data-testid="session-schedules"
        class="relative inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md text-xs transition-colors hover:bg-bg-hover hover:text-text-primary {compact ? 'h-11 w-11' : 'h-7 px-2'} {isScheduleFailure(alert) ? 'text-status-danger' : alert ? 'text-accent' : 'text-text-secondary'}"
      >
        <Icon name="bell" size={16} />
        {#if !compact}Поручения{/if}
        {#if alert}<span class="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-current"></span>{/if}
      </button>
    {/snippet}
  </Dialog.Trigger>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 bg-bg-scrim backdrop-blur-[1px]" style="z-index: var(--zavod-z-modal)" />
    <Dialog.Content
      data-testid="schedule-dialog"
      onOpenAutoFocus={(event) => {
        if (focusWait) {
          const el = document.getElementById("schedule-rule-" + focusWait);
          focusWait = "";
          if (el) {
            event.preventDefault();
            el.focus();
          }
          return;
        }
        if (focusResult !== undefined) {
          const el = document.getElementById("schedule-result-" + focusResult);
          focusResult = undefined;
          if (el) {
            event.preventDefault();
            el.focus();
          }
        }
      }}
      onCloseAutoFocus={(event) => {
        if (quoted || openingSettings) event.preventDefault();
        quoted = false;
        openingSettings = false;
      }}
      class="fixed top-1/2 left-1/2 flex max-h-[calc(100dvh-24px)] w-[min(540px,calc(100vw-24px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-panel text-[13px] text-text-primary shadow-modal"
      style="z-index: var(--zavod-z-modal)"
    >
      <div class="flex shrink-0 items-center justify-between gap-2 border-b border-border-subtle px-4 py-3">
        <div class="min-w-0 flex-1">
          <Dialog.Title class="text-base font-semibold leading-tight text-text-primary">Поручения</Dialog.Title>
          <Dialog.Description class="mt-0.5 truncate text-xs text-text-muted">{owner} · {summary.title || summary.id}</Dialog.Description>
        </div>
        <div class="flex shrink-0 items-center gap-1.5">
          {#if online && supported && canSchedule && !draft}
            <Button
              variant="primary"
              size="sm"
              data-testid="schedule-new-btn"
              disabled={busy}
              onclick={() => replaceDraft(scheduleDraft())}
            >
              <Icon name="plus" size={14} />
              <span>Новое</span>
            </Button>
          {/if}
          <Dialog.Close class="grid h-8 w-8 shrink-0 cursor-pointer place-items-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary" aria-label="Закрыть">
            <Icon name="x" size={16} />
          </Dialog.Close>
        </div>
      </div>

      <div class="min-h-0 flex-1 space-y-3 overflow-y-auto p-4 [overflow-wrap:anywhere]">
        {#if !online}
          <p role="status" class="text-xs leading-relaxed text-text-secondary">Нет связи с машиной. Состояние поручений неизвестно.</p>
        {:else if !supported}
          <p class="text-xs leading-relaxed text-text-secondary">На этой машине поручения недоступны. Обновите Завод.</p>
        {:else}
          {#if error}
            <div bind:this={errorNotice} role="alert" class="flex items-start gap-2 rounded-lg border border-status-danger-border bg-status-danger-soft px-3 py-2 text-xs text-status-danger-text">
              <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
              <span>{error}</span>
            </div>
            {#if !view}
              <Button variant="secondary" size="sm" onclick={() => { error = ""; void load(); }}>Обновить список</Button>
            {/if}
          {/if}

          {#if view}
            {#if view.archived}
              <div class="rounded-lg border border-border-subtle bg-bg-surface px-3 py-2 text-xs text-text-secondary">
                Сессия в архиве. Проверки приостановлены.
              </div>
            {/if}

            {#if draft && canSchedule}
              <ScheduleEditor {view} bind:draft {busy} {insert} replace={replaceDraft} send={submit} />
            {:else}
              {#if view.problem}
                {@const problem = view.problem}
                <section class="space-y-2 rounded-lg border border-status-danger-border bg-status-danger-soft p-3 text-xs">
                  <div class="flex items-start gap-2">
                    <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0 text-status-danger-text" />
                    <div class="min-w-0 flex-1 space-y-1">
                      <h3 class="font-medium text-status-danger-text">Требует внимания · {problem.reason}</h3>
                      {#if problem.execution}
                        <p class="text-text-secondary">{executionText(problem.execution)} · {formatTime(problem.checkedAt)}</p>
                      {/if}
                    </div>
                  </div>
                  <div class="flex flex-wrap gap-1.5">
                    {#if problem.execution?.turnId}
                      <Button variant="secondary" size="xs" onclick={() => openTurn(problem.execution?.turnId)}>К проблемному ходу</Button>
                    {/if}
                    <Button variant="ghost" size="xs" disabled={busy} onclick={() => change("dismiss", undefined, problem)}>Скрыть этот сигнал</Button>
                  </div>
                </section>
              {/if}

              {#if !view.archived && view.reviewCandidates?.length && api.setSessionChangeRequestLink}
                <section class="space-y-2 rounded-lg border border-border-default bg-bg-surface p-3 text-xs">
                  <p class="text-text-secondary">Завод нашёл PR по ветке. Подтвердите нужный для этого разговора:</p>
                  <div class="flex flex-wrap gap-1.5">
                    {#each view.reviewCandidates as url (url)}
                      <Button variant="secondary" size="sm" disabled={busy} onclick={() => confirmReview(url)}>
                        Подтвердить {url.slice(19)}
                      </Button>
                    {/each}
                  </div>
                </section>
              {/if}

              {#if !view.enabled && openRules.length}
                <div class="rounded-lg border border-status-warning-border bg-status-warning-soft px-3 py-2 text-xs text-status-warning-text">
                  Проверки выключены. Поручения с запуском агента останутся на паузе и после включения.
                </div>
              {:else if !view.enabled && view.seq > 0 && !openRules.length && !alerts.length}
                <div class="rounded-lg border border-border-subtle bg-bg-surface px-3 py-2.5 text-xs text-text-muted">
                  Поручения выключены для этого разговора. Включите их внизу, чтобы создавать напоминания и наблюдения.
                </div>
              {:else if openRules.length === 0 && alerts.length === 0 && !view.problem && !view.reviewCandidates?.length}
                <div class="rounded-lg border border-border-subtle bg-bg-surface px-3 py-4 text-center text-xs text-text-muted">
                  Нет активных поручений.
                </div>
              {/if}

              {#each [...openRules, ...alerts] as rule (rule.id)}
                {@const last = (rule.watch || rule.continuation) && !before ? view.results.find((item) => item.ruleId === rule.id && !item.hidden) : undefined}
                {@const target = rule.spec.reviewUrl ? discussionTarget(rule.spec.reviewUrl) : null}
                {@const targetHref = rule.spec.reviewUrl ? safeExternalHttpUrl(rule.spec.reviewUrl) : null}
                {@const customCondition = rule.spec.condition && !isDefaultDiscussionCondition(rule.spec.condition) ? rule.spec.condition.trim() : ""}
                {@const hasFooterActions = Boolean((rule.alert && !rule.watch && !rule.continuation) || isOpenSchedule(rule))}
                <section
                  id={"schedule-rule-" + rule.id}
                  tabindex="-1"
                  class="space-y-2.5 rounded-lg border border-border-default bg-bg-surface p-3 focus-visible:outline-2 focus-visible:outline-focus-ring"
                >
                  <div class="flex items-start justify-between gap-2">
                    <div class="min-w-0 flex-1">
                      {#if target}
                        {#if targetHref}
                          <a
                            href={targetHref}
                            target="_blank"
                            rel="noopener noreferrer"
                            data-testid="schedule-rule-target-link"
                            class="group inline-flex max-w-full min-w-0 items-center gap-1.5 text-xs leading-snug text-text-primary transition-colors hover:text-accent-text"
                          >
                            <ForgeMark providers={target.provider ? [target.provider] : []} state="open" size={13} />
                            <span class="shrink-0 font-semibold group-hover:underline">{target.label}</span>
                            {#if target.project}
                              <span class="min-w-0 truncate text-text-muted">{target.project}</span>
                            {/if}
                            <Icon name="external-link" size={11} class="shrink-0 text-text-faint group-hover:text-accent-text" />
                          </a>
                        {:else}
                          <div class="inline-flex max-w-full min-w-0 items-center gap-1.5 text-xs leading-snug text-text-primary">
                            <ForgeMark providers={target.provider ? [target.provider] : []} state="open" size={13} />
                            <span class="shrink-0 font-semibold">{target.label}</span>
                            {#if target.project}
                              <span class="min-w-0 truncate text-text-muted">{target.project}</span>
                            {/if}
                          </div>
                        {/if}
                      {:else}
                        <div class="inline-flex items-center gap-1.5 text-xs text-text-muted">
                          <Icon name={rule.spec.daily ? "bell" : "alarm-clock"} size={13} />
                          <span>{rule.spec.daily ? "Ежедневное поручение" : "По времени"}</span>
                        </div>
                      {/if}
                    </div>
                    <div class="shrink-0">
                      {#if rule.state !== "completed"}
                        {#if rule.state === "active" && !canSchedule}
                          <Badge tone="neutral">Приостановлено</Badge>
                        {:else if rule.state === "active"}
                          <Badge tone="online">{scheduleStates.active}</Badge>
                        {:else if rule.state === "paused"}
                          <Badge tone="warning">{scheduleStates.paused}</Badge>
                        {:else}
                          <Badge tone="neutral">{scheduleStates[rule.state]}</Badge>
                        {/if}
                      {:else if rule.alert}
                        <Badge tone={isScheduleFailure(rule.alert) ? "danger" : "accent"}>
                          {rule.alert === "unavailable" && !rule.watch ? "Не удалось проверить ревью" : scheduleLabel(rule.alert)}
                        </Badge>
                      {/if}
                    </div>
                  </div>

                  <h3 class="text-[0.8125rem] font-medium leading-snug text-text-primary whitespace-pre-wrap">{rule.spec.reason}</h3>

                  <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5 text-xs leading-relaxed">
                    <dt class="text-text-faint">Событие</dt>
                    <dd class="min-w-0 text-text-secondary">
                      {#if rule.watch}
                        {#if rule.spec.discussion}
                          <div>Комментарии, ревью и падения CI · до слияния или закрытия</div>
                        {:else}
                          <div>Новые ревью · от {rule.watch.initialHead.slice(0, 10)} · последняя вершина {rule.watch.head.slice(0, 10)}</div>
                          {#if isOpenSchedule(rule)}
                            <div class="text-text-muted">
                              {rule.nextAt ? "Контрольный срок · " + formatTime(rule.nextAt, rule.spec.zone) + " · " + rule.spec.zone : rule.spec.at ? "Контрольный срок снят. Наблюдение до отмены." : "Без срока · до отмены"}
                            </div>
                          {/if}
                        {/if}
                      {:else}
                        <div>{rule.spec.daily ? "Ежедневно" : "Разово"} · {rule.spec.at.replace("T", " ")} · {rule.spec.zone}</div>
                        {#if rule.nextAt}
                          <div class="text-text-muted">Следующая проверка · {formatTime(rule.nextAt, rule.spec.zone)}</div>
                        {/if}
                      {/if}
                    </dd>

                    {#if rule.spec.discussion}
                      <dt class="text-text-faint">Отбор</dt>
                      <dd class="min-w-0">
                        {#if effectiveFilterModel.kind === "custom"}
                          <span data-testid="schedule-filter-model" class="font-medium text-text-primary">{effectiveFilterModel.label}</span>
                          {#if onOpenTriggerModelSettings}
                            <button
                              type="button"
                              data-testid="schedule-trigger-settings-btn"
                              class="ml-1.5 cursor-pointer text-accent-text hover:underline"
                              onclick={handleOpenTriggerSettings}
                            >
                              Изменить →
                            </button>
                          {/if}
                        {:else if effectiveFilterModel.kind === "chat"}
                          <span data-testid="schedule-filter-model" class="text-text-primary">
                            <span class="font-medium">{effectiveFilterModel.label}</span>
                            <span class="text-text-muted"> (модель чата)</span>
                          </span>
                          {#if onOpenTriggerModelSettings}
                            <button
                              type="button"
                              data-testid="schedule-trigger-settings-btn"
                              class="ml-1.5 cursor-pointer text-accent-text hover:underline"
                              onclick={handleOpenTriggerSettings}
                            >
                              Задать отдельную →
                            </button>
                          {/if}
                        {:else if effectiveFilterModel.kind === "custom_unavailable"}
                          <span data-testid="schedule-filter-model" class="font-medium text-status-warning-text">{effectiveFilterModel.label} · недоступна</span>
                          {#if onOpenTriggerModelSettings}
                            <button
                              type="button"
                              data-testid="schedule-trigger-settings-btn"
                              class="ml-1.5 cursor-pointer text-status-warning-text underline underline-offset-2 hover:opacity-80"
                              onclick={handleOpenTriggerSettings}
                            >
                              Исправить →
                            </button>
                          {/if}
                        {:else}
                          <span data-testid="schedule-filter-model" class="text-text-muted">Модель триггеров узла</span>
                        {/if}
                      </dd>
                    {/if}

                    {#if customCondition}
                      <dt class="text-text-faint">Условие</dt>
                      <dd data-testid="schedule-custom-condition" class="min-w-0 text-text-secondary whitespace-pre-wrap">{customCondition}</dd>
                    {/if}

                    {#if rule.continuation}
                      <dt class="text-text-faint">Запуск</dt>
                      <dd class="min-w-0">
                        <div class="flex flex-wrap items-center gap-1.5">
                          <span data-testid="schedule-run-model" class="text-text-primary">
                            <span class="font-medium">{resolvedChatModel}</span> · в этом чате
                          </span>
                          {#if elevatedPermission}
                            <Badge tone="warning">
                              <Icon name="shield" size={10} />
                              <span>{elevatedPermission}</span>
                            </Badge>
                          {/if}
                        </div>
                      </dd>
                    {:else if isOpenSchedule(rule)}
                      <dt class="text-text-faint">Режим</dt>
                      <dd class="min-w-0 text-text-muted">Только уведомление · агент не запустится</dd>
                    {/if}
                  </dl>

                  {#if rule.continuation && isOpenSchedule(rule)}
                    {#if summary.status === "interrupted" || summary.status === "error"}
                      <p role="status" class="rounded-md border border-status-warning-border bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning-text">
                        Чтобы продолжить после остановки или ошибки, завершите ручной ход в этом разговоре.
                      </p>
                    {:else if summary.queuePaused}
                      <p role="status" class="rounded-md border border-status-warning-border bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning-text">
                        Очередь на паузе. Поручение дождётся её возобновления.
                      </p>
                    {:else if rule.continuation === "waiting" && rule.state === "active"}
                      <p role="status" class="rounded-md border border-accent-border bg-accent-soft px-2.5 py-1.5 text-xs text-accent-text">
                        Событие получено. Ждём завершения текущей работы и очереди.
                      </p>
                    {/if}
                  {/if}

                  {#if last?.execution}
                    <div class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border-subtle bg-bg-panel px-2.5 py-1.5 text-xs">
                      <div role="status" class={["failed", "uncertain", "interrupted", "blocked"].includes(last.execution.status) ? "text-status-danger-text" : "text-accent-text"}>
                        {executionText(last.execution)}{last.head ? " · " + last.head.slice(0, 8) : ""}
                      </div>
                      {@render executionActions(last)}
                    </div>
                  {/if}

                  {#if rule.watch?.unavailable}
                    <div class="rounded-md border border-status-danger-border bg-status-danger-soft px-2.5 py-1.5 text-xs text-status-danger-text">
                      Источник недоступен или данные неполны. Проверьте доступ и привязку.
                    </div>
                  {/if}

                  {#if isOpenSchedule(rule) && checked === rule.id && !rule.watch?.unavailable}
                    <p role="status" class="text-xs text-status-online-text">Сверка завершена</p>
                  {/if}

                  {#if rule.state === "paused"}
                    <p class="text-xs text-text-muted">
                      При возобновлении {rule.watch ? "сразу сверим текущую версию" : "пропущенный срок проверим сразу, один раз"}.{rule.watch && rule.nextAt ? " Если срок прошёл, учтём его один раз." : ""}
                    </p>
                  {/if}

                  {#if rule.alert && rule.state !== "completed" && !(rule.watch && rule.alert === "unavailable") && !((rule.continuation || last?.execution) && rule.alert === "changed")}
                    <div class="text-xs {isScheduleFailure(rule.alert) ? 'text-status-danger-text' : 'text-accent-text'}">
                      {rule.alert === "unavailable" && !rule.watch ? "Не удалось проверить ревью" : scheduleLabel(rule.alert)}
                    </div>
                  {/if}

                  {#if hasFooterActions}
                    <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle pt-2">
                      <div class="flex flex-wrap items-center gap-1.5">
                        {#if rule.alert && !rule.watch && !rule.continuation}
                          <Button variant="ghost" size="xs" disabled={busy} onclick={() => change("dismiss", rule)}>Скрыть сигнал</Button>
                        {/if}
                        {#if isOpenSchedule(rule) && canSchedule}
                          {#if rule.watch && rule.state === "active"}
                            <Button variant="secondary" size="xs" disabled={busy} onclick={() => change("check", rule)}>Проверить сейчас</Button>
                          {/if}
                          {#if !rule.spec.discussion && (!rule.watch || rule.nextAt || rule.continuation === "here")}
                            <Button variant="ghost" size="xs" disabled={busy} onclick={() => replaceDraft(scheduleDraft(rule))}>Изменить</Button>
                          {/if}
                          <Button variant="ghost" size="xs" disabled={busy} onclick={() => change(rule.state === "active" ? "pause" : "resume", rule)}>
                            {rule.state === "active" ? "Пауза" : "Возобновить"}
                          </Button>
                        {/if}
                      </div>
                      {#if isOpenSchedule(rule)}
                        <Button
                          variant="ghost"
                          size="xs"
                          class="text-text-muted hover:bg-status-danger-soft hover:text-status-danger-text"
                          disabled={busy}
                          onclick={() => change("cancel", rule)}
                        >
                          Отменить
                        </Button>
                      {/if}
                    </div>
                  {/if}
                </section>
              {/each}

              {#if hasHistory && showHistory}
                <div data-testid="schedule-history-section" class="space-y-2.5 border-t border-border-subtle pt-3">
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <h3 class="text-xs font-semibold text-text-secondary focus-visible:outline-2 focus-visible:outline-focus-ring" bind:this={historyTitle} tabindex="-1">
                      История · время на этом устройстве
                    </h3>
                    {#if before}
                      <Button variant="secondary" size="xs" onclick={() => historyPage()}>К последним</Button>
                    {/if}
                  </div>
                  {#each view.results as result (result.seq ?? `${result.ruleId}:${result.checkedAt}`)}
                    {@const resTarget = result.reviewUrl ? discussionTarget(result.reviewUrl) : null}
                    {@const resHref = result.reviewUrl ? safeExternalHttpUrl(result.reviewUrl) : null}
                    {@const badge = historyResultBadge(result, view.rules.some((r) => r.id === result.ruleId && Boolean(r.spec.discussion)))}
                    <section
                      id={"schedule-result-" + result.seq}
                      tabindex="-1"
                      class="space-y-1.5 rounded-lg border border-border-subtle bg-bg-surface/60 p-2.5 text-xs focus-visible:outline-2 focus-visible:outline-focus-ring"
                    >
                      <div class="flex items-start justify-between gap-2">
                        <h4 class="min-w-0 font-medium {result.outcome === 'unavailable' ? 'text-status-danger-text' : 'text-text-primary'}">
                          {result.reason}
                        </h4>
                        <Badge tone={badge.tone}>{badge.label}</Badge>
                      </div>
                      <p class="text-text-muted">
                        {formatTime(result.checkedAt)}{#if !result.startedAt || result.outcome === "unchanged"} · срок {formatTime(result.dueAt)}{/if}
                      </p>
                      {#if resTarget}
                        <div class="flex flex-wrap items-center gap-1.5 text-text-secondary">
                          {#if resHref}
                            <a href={resHref} target="_blank" rel="noopener noreferrer" class="inline-flex items-center gap-1 hover:text-accent-text hover:underline">
                              <ForgeMark providers={resTarget.provider ? [resTarget.provider] : []} state="open" size={12} />
                              <span>{resTarget.label}</span>
                            </a>
                          {:else}
                            <span>{resTarget.label}</span>
                          {/if}
                          {#if result.head}
                            <code class="font-mono text-[0.6875rem] text-text-muted">{result.head.slice(0, 8)}</code>
                          {/if}
                        </div>
                      {/if}
                      {#if result.execution}
                        <div class="flex flex-wrap items-center gap-2">
                          <div class={["failed", "uncertain", "interrupted", "blocked"].includes(result.execution.status) ? "text-status-danger-text" : "text-accent-text"}>
                            {executionText(result.execution)}
                          </div>
                          {@render executionActions(result)}
                          {#if !result.execution.turnId || !onOpenTurn}
                            <Button variant="ghost" size="xs" onclick={() => { open = false; }}>Продолжить вручную</Button>
                          {/if}
                        </div>
                      {/if}
                      {#each result.versions ?? [] as version (version.id)}
                        <div class="flex flex-wrap items-center gap-1.5">
                          <code class="rounded bg-bg-panel px-1.5 py-0.5 font-mono text-[0.6875rem] text-text-secondary select-all">{version.id}</code>
                          {#if version.state === "CI_FAILED"}
                            <Badge tone="danger">CI</Badge>
                            <span class="text-text-muted">
                              Сбой CI{#if version.submittedAt} · {formatTime(version.submittedAt)}{/if}
                            </span>
                          {:else if version.submittedAt}
                            <span class="text-text-muted">{version.state} · {formatTime(version.submittedAt)}</span>
                          {/if}
                          {#if version.acknowledged}
                            <Badge tone="online">Проверено</Badge>
                          {:else}
                            <Button variant="ghost" size="xs" disabled={busy} onclick={() => change("ack", undefined, result, version.id)}>Отметить проверенной</Button>
                          {/if}
                        </div>
                      {/each}
                      {#if !result.hidden && !pendingExecution(result) && (result.startedAt || result.execution)}
                        <div class="pt-0.5">
                          <Button variant="ghost" size="xs" disabled={busy} onclick={() => change("dismiss", undefined, result)}>Скрыть сигнал</Button>
                        </div>
                      {/if}
                    </section>
                  {/each}
                  {#if view.results.length === 100}
                    <Button variant="secondary" size="xs" onclick={() => historyPage(view?.results.at(-1)?.seq)}>Ещё</Button>
                  {/if}
                  {#if cancelled.length}
                    <details class="rounded-lg border border-border-subtle bg-bg-surface/40 px-2.5 py-2 text-xs text-text-secondary">
                      <summary class="cursor-pointer font-medium text-text-muted">Отменены · {cancelled.length}</summary>
                      <div class="mt-1.5 space-y-1">
                        {#each cancelled as rule (rule.id)}
                          <p class="text-text-muted">{rule.spec.reason}{#if rule.spec.at} · {rule.spec.at} · {rule.spec.zone}{/if}</p>
                        {/each}
                      </div>
                    </details>
                  {/if}
                </div>
              {/if}
            {/if}
          {:else if !error}
            <p role="status" class="text-xs text-text-muted">Сверяем поручения…</p>
          {/if}
        {/if}
      </div>

      {#if online && supported && view && !draft}
        <div class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-border-subtle bg-bg-panel px-4 py-2.5">
          <div class="flex flex-wrap items-center gap-1.5">
            {#if hasHistory}
              <Button
                variant="ghost"
                size="xs"
                data-testid="schedule-history-toggle"
                aria-expanded={showHistory}
                onclick={toggleHistory}
              >
                <Icon name={showHistory ? "chevron-up" : "chevron-down"} size={13} />
                <span>История ({historyCount})</span>
              </Button>
            {/if}
            {#if canSchedule}
              <Button variant="ghost" size="xs" disabled={busy} onclick={() => replaceDraft(scheduleDraft(undefined, true))}>
                Следить за изменениями
              </Button>
            {/if}
          </div>
          <div class="flex flex-wrap items-center gap-1.5">
            {#if view.seq === 0 && !view.archived}
              <Button variant="ghost" size="xs" disabled={busy} onclick={() => change("disable")}>
                Запретить поручения в чате
              </Button>
            {/if}
            <Button
              variant={view.enabled ? "ghost" : "secondary"}
              size="xs"
              disabled={busy || (!view.enabled && view.archived)}
              onclick={() => change(view?.enabled ? "disable" : "enable")}
            >
              {view.enabled ? "Выключить поручения" : view.seq === 0 ? "Настроить вручную" : "Включить поручения"}
            </Button>
          </div>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
