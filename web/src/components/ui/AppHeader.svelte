<script lang="ts">
  import { tick } from "svelte";
  import type {
    NodeInfo,
    Schemas,
    Session,
    SessionSummary,
  } from "../../gen/client.js";
  import {
    discussionTarget,
    isDefaultDiscussionCondition,
    type DiscussionFilterModel,
  } from "../../lib/schedulePresentation.js";
  import SessionSchedules from "../feed/SessionSchedules.svelte";
  import type { AtlassianApi, ZavodApi } from "../../lib/api.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { SidebarSignalSummary } from "../../lib/sessionList.js";
  import { resolvePrimaryTaskRef } from "../../lib/taskBadge.js";
  import { syncWaveAnimation } from "../../lib/waveSync.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import type { LayoutStore } from "../../stores/layout.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import type { SnoozeStore } from "../../stores/snooze.svelte.js";
  import SessionHeader from "../feed/SessionHeader.svelte";
  import SessionTaskPopover from "../feed/SessionTaskPopover.svelte";
  import AtlassianMark from "./AtlassianMark.svelte";
  import Button from "./Button.svelte";
  import HeaderTaskChip from "./HeaderTaskChip.svelte";
  import Icon from "./Icon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    layout: LayoutStore;
    session: Session | null;
    sessionStore: SessionStore;
    archive: ArchiveStore;
    snooze?: SnoozeStore;
    firstSend?: FirstSendStore;
    summary?: SessionSummary;
    onOpenTurn?: (turnId: string) => boolean;
    scheduleApi?: Pick<ZavodApi, "getSessionSchedules" | "changeSchedule" | "setSessionChangeRequestLink">;
    discussionFilterModel?: DiscussionFilterModel;
    chatModelLabel?: string;
    onEnsureTriggerSettings?: () => void;
    onOpenTriggerModelSettings?: (triggerEl?: HTMLElement | null) => void;
    onQuote?: (node: string, session: string, text: string) => boolean;
    signals: SidebarSignalSummary;
    wsConnected: boolean;
    summarySynced: boolean;
    openGeneration: number;
    node?: NodeInfo;
    nodeDisplayName?: string | null;
    fallbackTaskRef?: string | null;
    writeEnabled: boolean;
    hasActiveSession: boolean;
    isSessionRoute?: boolean;
    atlassian?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    onToggleLeft: () => void;
    onToggleRight: () => void;
    onOpenLocalSearch?: () => void;
    onRestartProcess?: () => void;
    restartingProcess?: boolean;
    restartDisabledReason?: string | null;
    onOpenJiraSettings?: (nodeId: string, triggerEl: HTMLElement | null) => void;
    onArchiveSession?: (item: SessionSummary) => void;
    onSnoozed?: (nodeId: string, sessionId: string) => void;
    onRestoreSession?: (item: SessionSummary) => void;
    snoozeMorningHour?: number;
    snoozeEveningHour?: number;
    leftToggleEl?: HTMLButtonElement | null;
    rightToggleEl?: HTMLButtonElement | null;
  }

  let {
    layout,
    session,
    sessionStore,
    archive,
    snooze,
    firstSend,
    summary,
    scheduleApi,
    discussionFilterModel,
    chatModelLabel,
    onEnsureTriggerSettings,
    onOpenTriggerModelSettings,
    onQuote,
    onOpenTurn,
    signals,
    wsConnected,
    summarySynced,
    openGeneration,
    node,
    nodeDisplayName = null,
    fallbackTaskRef = null,
    writeEnabled,
    hasActiveSession,
    isSessionRoute = false,
    atlassian,
    onToggleLeft,
    onToggleRight,
    onOpenLocalSearch,
    onRestartProcess,
    restartingProcess = false,
    restartDisabledReason = null,
    onOpenJiraSettings,
    onArchiveSession,
    onSnoozed,
    onRestoreSession,
    snoozeMorningHour,
    snoozeEveningHour,
    leftToggleEl = $bindable(null),
    rightToggleEl = $bindable(null),
  }: Props = $props();

  let taskControlWidth = $state(0);
  let schedules = $state<ReturnType<typeof SessionSchedules>>();
  const wait = $derived(schedules?.savedWait());
  export function discussionOffer() {
    return schedules?.discussionOffer();
  }

  function measureTaskControl(element: HTMLElement) {
    const measure = () => {
      taskControlWidth = element.offsetWidth;
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return { destroy: () => observer.disconnect() };
  }

  const pendingTitleGenerating = $derived(
    wsConnected &&
      (node ? node.state === "online" : true) &&
      sessionStore.isTitleGenerating(
        sessionStore.activeNodeId ?? summary?.nodeId,
        sessionStore.activeSessionId ?? summary?.id,
      ),
  );

  function attachTriggerRef(
    nodeEl: HTMLButtonElement,
    bind: (el: HTMLButtonElement | null) => void,
  ) {
    bind(nodeEl);
    return {
      update(next: (el: HTMLButtonElement | null) => void) {
        bind = next;
        bind(nodeEl);
      },
      destroy() {
        bind(null);
      },
    };
  }

  let editingDraftTitle = $state(false);
  let draftTitleInput = $state("");
  let draftTitleInputEl = $state<HTMLInputElement | null>(null);
  let draftTitleTriggerEl = $state<HTMLButtonElement | null>(null);
  let leftToggleKeyboardFocus = $state(false);
  let rightToggleKeyboardFocus = $state(false);
  let lastInputWasTab = false;

  $effect(() => {
    if (typeof window === "undefined") return;
    const onKeydown = (e: KeyboardEvent) => {
      if (e.key === "Tab") {
        lastInputWasTab = true;
      }
    };
    const clearTabMode = () => {
      lastInputWasTab = false;
    };
    window.addEventListener("keydown", onKeydown, true);
    window.addEventListener("pointerdown", clearTabMode, true);
    window.addEventListener("mousedown", clearTabMode, true);
    window.addEventListener("resize", clearTabMode, true);
    return () => {
      window.removeEventListener("keydown", onKeydown, true);
      window.removeEventListener("pointerdown", clearTabMode, true);
      window.removeEventListener("mousedown", clearTabMode, true);
      window.removeEventListener("resize", clearTabMode, true);
    };
  });

  // Never leave a focus ring on header toggles across viewport/layout transitions.
  $effect(() => {
    void layout.isPhone;
    void layout.isOverlay;
    void layout.canFloatDetails;
    leftToggleKeyboardFocus = false;
    rightToggleKeyboardFocus = false;
  });

  $effect(() => {
    if (isSessionRoute || hasActiveSession || firstSend?.isLaunchLocked) {
      editingDraftTitle = false;
    }
  });

  async function startDraftTitleEdit(): Promise<void> {
    if (isSessionRoute || !firstSend || firstSend.isLaunchLocked) return;
    draftTitleInput = firstSend.draft.title;
    editingDraftTitle = true;
    await tick();
    draftTitleInputEl?.focus();
    draftTitleInputEl?.select();
  }

  function saveDraftTitle(): void {
    if (firstSend && !firstSend.isLaunchLocked) {
      firstSend.setTitle(draftTitleInput.trim());
    }
    editingDraftTitle = false;
    void tick().then(() => restoreFocusWithoutTooltip(draftTitleTriggerEl));
  }

  function cancelDraftTitleEdit(): void {
    editingDraftTitle = false;
    void tick().then(() => restoreFocusWithoutTooltip(draftTitleTriggerEl));
  }

  const hasOfflineSignal = $derived(
    signals.wsDisconnected || signals.offlineNodeCount > 0,
  );

  const leftToggleDetail = $derived.by(() => {
    const parts: string[] = [];
    if (signals.schedules) parts.push(`Автоматизации · ${signals.schedules.length}`);
    if (signals.scheduleIssue) parts.push(signals.scheduleIssue);
    if (signals.waiting > 0) parts.push(`Ждут ответа: ${signals.waiting}`);
    if (signals.error > 0) parts.push(`Ошибки: ${signals.error}`);
    if (signals.result > 0) parts.push(`Есть результат: ${signals.result}`);
    if (signals.running > 0) parts.push(`В работе: ${signals.running}`);
    if (signals.wsDisconnected) {
      parts.push("Нет связи с сервером");
    } else if (signals.offlineNodeCount > 0) {
      parts.push(`Узлов без связи: ${signals.offlineNodeCount}`);
    }
    if (!signals.wsDisconnected && signals.awaitingSyncNodeCount > 0) {
      parts.push(`Ожидают сверки: ${signals.awaitingSyncNodeCount}`);
    }
    return parts.length > 0 ? parts.join(" · ") : undefined;
  });

  let showLeftToggle = $derived(!layout.leftOpen || layout.isOverlay);
  let showRightToggle = $derived(
    layout.canFloatDetails
      ? hasActiveSession
      : !isSessionRoute || hasActiveSession,
  );
  let showDesktopHeaderTask = $derived(
    hasActiveSession && Boolean(session) && !layout.isPhone,
  );
  const rightToggleLabel = $derived(
    layout.rightOpen
      ? "Скрыть детали сессии"
      : layout.canFloatDetails
        ? "Показать детали сессии"
        : "Открыть детали сессии",
  );
  const headerNodeBadgeLabel = $derived(
    hasActiveSession && !layout.leftOpen
      ? (nodeDisplayName?.trim() || node?.name || sessionStore.activeNodeId || null)
      : null,
  );
  const branchTaskRef = $derived(
    hasActiveSession && !session?.task
      ? resolvePrimaryTaskRef(null, sessionStore.projects, fallbackTaskRef)
      : null,
  );

  async function saveHeaderSessionTask(next: Schemas["SessionTask"] | null): Promise<void> {
    const reqGen = sessionStore.openGeneration;
    const res = await sessionStore.patchSession({
      taskPatch: next ? { task: next } : {},
    });
    if (sessionStore.openGeneration !== reqGen) return;
    if (!res) {
      throw new Error("Не удалось обновить задачу сессии.");
    }
  }

  // Align the header column with the feed and composer track. Only add edge
  // clearance when the positioned column would actually overlap a visible edge control.
  let autoMargin = $derived(
    Math.max(
      0,
      (layout.centerWidth -
        layout.gutter * 2 -
        layout.scrollbarWidth -
        layout.columnWidth) /
        2,
    ),
  );
  let effectiveLeftEdge = $derived(
    layout.gutter + Math.max(0, autoMargin - layout.floatingShiftPx),
  );
  let effectiveRightEdge = $derived(
    layout.gutter + layout.scrollbarWidth + autoMargin + layout.floatingShiftPx,
  );
  const largeLeftToggle = $derived(
    layout.isPhone || hasOfflineSignal || !!signals.schedules,
  );
  let minLeftClearance = $derived(
    showLeftToggle ? (largeLeftToggle ? 50 : 46) : 0,
  );
  let minRightClearance = $derived(
    (showRightToggle ? (layout.isPhone ? 50 : 42) : 0) +
      (hasActiveSession && taskControlWidth ? taskControlWidth + 8 : 0),
  );
  let headerPadLeft = $derived(
    minLeftClearance > 0 && effectiveLeftEdge < minLeftClearance
      ? `${minLeftClearance}px`
      : undefined,
  );
  let headerPadRight = $derived(
    minRightClearance > 0 && effectiveRightEdge < minRightClearance
      ? `${minRightClearance}px`
      : undefined,
  );
</script>

<!-- Unified 50px header for both existing and new conversations -->
<header
  data-testid="center-header"
  class="zavod-center-header relative flex shrink-0 items-center"
>
  {#if showLeftToggle}
    <div class="absolute top-1/2 z-[var(--zavod-z-sticky)] -translate-y-1/2 {layout.isPhone ? 'left-1' : 'left-[0.625rem]'}">
      <Tooltip
        text="Открыть список сессий"
        detail={leftToggleDetail}
        placement="bottom"
      >
        <button
          bind:this={leftToggleEl}
          type="button"
          onclick={onToggleLeft}
          aria-label={"Открыть список сессий"
            + (signals.schedules ? `, сессий с сигналами — ${signals.schedules.length}` : "")
            + (signals.scheduleIssue ? ". " + signals.scheduleIssue : "")
            + (hasOfflineSignal ? ", нет связи" : "")}
          aria-expanded={layout.leftOpen}
          aria-controls="zavod-sidebar"
          data-testid="sidebar-open-btn"
          data-keyboard-focus={leftToggleKeyboardFocus ? "true" : "false"}
          onfocus={(e) => {
            leftToggleKeyboardFocus =
              lastInputWasTab &&
              !e.currentTarget.hasAttribute("data-suppress-tooltip-focus");
          }}
          onblur={() => {
            leftToggleKeyboardFocus = false;
          }}
          class:is-phone={layout.isPhone}
          class="zavod-header-menu-btn zavod-header-icon-btn relative inline-flex flex-col items-center justify-center gap-1 rounded-md cursor-pointer {largeLeftToggle ? 'h-11 w-11' : 'h-7 w-7'}"
        >
          <span class="relative inline-flex h-4 w-4 items-center justify-center">
            <Icon name={layout.isPhone ? "menu" : "panel-left-open"} size={layout.isPhone ? 22 : 16} />

            {#if signals.waiting > 0}
              <span
                data-testid="sidebar-signal-waiting"
                class="pointer-events-none absolute {layout.isPhone ? '-top-3.5' : '-top-1'} -right-3.5 inline-flex min-w-[1rem] items-center justify-center rounded-full bg-status-waiting px-1 text-[0.625rem] font-semibold leading-[1rem] text-primary-fg tabular-nums"
              >
                {signals.waiting > 99 ? "99+" : signals.waiting}
              </span>
            {:else if signals.error > 0}
              <span
                data-testid="sidebar-signal-error"
                class="pointer-events-none absolute {layout.isPhone ? '-top-3.5' : '-top-1'} -right-3.5 inline-flex min-w-[1rem] items-center justify-center rounded-full bg-status-danger px-1 text-[0.625rem] font-semibold leading-[1rem] text-primary-fg tabular-nums"
              >
                {signals.error > 99 ? "99+" : signals.error}
              </span>
            {:else if signals.result > 0}
              <span
                data-testid="sidebar-signal-result"
                class="pointer-events-none absolute -top-0.5 -right-2 h-2 w-2 rounded-full bg-accent"
              ></span>
            {/if}

          </span>
          {#if hasOfflineSignal}
            <span data-testid="sidebar-signal-offline" class="zavod-header-offline-badge pointer-events-none absolute left-0 top-1 inline-flex h-3.5 w-3.5 items-center justify-center rounded-full">
              <Icon name="wifi-off" size={10} />
            </span>
          {/if}
          {#if layout.isPhone && signals.scheduleIssue}
            <span
              data-testid="sidebar-signal-schedules"
              class="pointer-events-none absolute right-0 rounded-sm bg-bg-panel {signals.scheduleFailure ? 'text-status-danger' : 'text-status-warning'} {signals.waiting || signals.error || signals.result ? 'bottom-0' : 'top-0'}"
            >
              <Icon name="triangle-alert" size={16} />
            </span>
          {:else if !layout.isPhone && signals.schedules}
            <span class="pointer-events-none inline-flex items-center gap-1 text-[11px] leading-3 font-semibold tabular-nums">
              <span data-testid="sidebar-signal-schedules" class="inline-flex items-center justify-center rounded-full {signals.scheduleFailure ? 'bg-status-danger text-bg-panel' : signals.scheduleIssue ? 'text-status-warning' : 'text-accent'}">
                <Icon name={signals.scheduleIssue ? "triangle-alert" : "bell"} size={13} />
              </span>
            </span>
          {/if}
        </button>
      </Tooltip>
    </div>
  {/if}

  <div
    class="zavod-column-track flex min-w-0 flex-1 items-center"
    style:padding-left={headerPadLeft}
    style:padding-right={headerPadRight}
  >
    <div
      data-testid="header-column"
      class="zavod-column-shell flex min-w-0 items-center"
    >
      {#if hasActiveSession && session}
        {#key openGeneration}
          <SessionHeader
            {session}
            {sessionStore}
            {archive}
            {snooze}
            {summary}
            {wsConnected}
            {summarySynced}
            {node}
            {writeEnabled}
            isPhone={layout.isPhone}
            nodeBadgeLabel={headerNodeBadgeLabel}
            {branchTaskRef}
            {atlassian}
            onSaveTask={saveHeaderSessionTask}
            onOpenJiraSettings={onOpenJiraSettings}
            {onOpenLocalSearch}
            {onRestartProcess}
            {restartingProcess}
            {restartDisabledReason}
            {onArchiveSession}
            {onSnoozed}
            {onRestoreSession}
            {snoozeMorningHour}
            {snoozeEveningHour}
          />
        {/key}
      {:else if isSessionRoute}
        <div class="inline-flex min-w-0 max-w-full items-center px-[0.5625rem] py-[0.4375rem]">
          <h1
            data-testid="pending-session-title"
            data-title-generating={pendingTitleGenerating ? "true" : "false"}
            use:syncWaveAnimation={{
              active: pendingTitleGenerating,
              animationName: "zavod-title-sweep",
              count: 1,
            }}
            class="zavod-conv-title font-semibold truncate {pendingTitleGenerating ? 'zavod-title-generating' : ''}"
          >
            {summary?.title?.trim() || "Сессия"}
          </h1>
        </div>
      {:else if editingDraftTitle && firstSend}
        <form
          autocomplete="off"
          onsubmit={(e) => {
            e.preventDefault();
            saveDraftTitle();
          }}
          class="flex min-w-0 flex-1 items-center gap-1"
        >
          <input
            autocomplete="off"
            bind:this={draftTitleInputEl}
            type="text"
            bind:value={draftTitleInput}
            placeholder="Новая сессия"
            aria-label="Название новой сессии"
            onkeydown={(e) => {
              if (e.key === "Escape") {
                e.preventDefault();
                cancelDraftTitleEdit();
              }
            }}
            class="zavod-conv-title-input min-w-0 flex-1 rounded-md border border-accent bg-bg-field px-2 py-1 placeholder:text-text-muted focus:outline-none"
          />
          <Button
            type="submit"
            variant="primary"
            size="xs"
            class="h-7 w-7 shrink-0 px-0!"
            aria-label="Сохранить название"
          >
            <Icon name="check" size={14} />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="xs"
            class="h-7 w-7 shrink-0 px-0!"
            aria-label="Отменить редактирование названия"
            onclick={cancelDraftTitleEdit}
          >
            <Icon name="x" size={14} />
          </Button>
        </form>
      {:else}
        <Tooltip
          text="Задать название новой сессии"
          detail={firstSend?.isLaunchLocked
            ? "Название зафиксировано для текущей попытки"
            : "Необязательно — можно оставить пустым"}
          disabled={!firstSend}
          placement="bottom"
          class="min-w-0 max-w-full"
        >
          <button
            bind:this={draftTitleTriggerEl}
            type="button"
            data-testid="draft-title"
            disabled={!firstSend || firstSend.isLaunchLocked}
            onclick={() => void startDraftTitleEdit()}
            class="zavod-draft-title-btn inline-flex min-w-0 max-w-full items-center rounded-md px-[0.5625rem] py-[0.4375rem] text-left disabled:cursor-default cursor-pointer"
          >
            <h1
              data-testid="new-session-title"
              class="zavod-conv-title font-semibold truncate"
            >
              {firstSend?.draft.title.trim() || "Новая сессия"}
            </h1>
          </button>
        </Tooltip>
      {/if}
    </div>
  </div>

  {#if showRightToggle || hasActiveSession}
    <div class="absolute top-1/2 z-[var(--zavod-z-sticky)] flex -translate-y-1/2 items-center gap-1.5 {layout.isPhone ? 'right-1' : 'right-[0.375rem]'}">
      {#if hasActiveSession && session}
        <div class="inline-flex items-center gap-1" use:measureTaskControl>
          {#if scheduleApi && node && summary && summary.id === session.id && summary.nodeId === node.nodeId && session.kind !== "subagent"}
            {#key JSON.stringify([node.nodeId, node.nodeEpoch, session.id])}
              <SessionSchedules
                bind:this={schedules}
                api={scheduleApi}
                {onQuote}
                {onOpenTurn}
                {summary}
                {node}
                profile={session}
                permissionModeKinds={node.capabilities?.find(c => c.harness === summary.harness)?.permissionModeKinds}
                filterModel={discussionFilterModel}
                {chatModelLabel}
                {onEnsureTriggerSettings}
                {onOpenTriggerModelSettings}
                owner={nodeDisplayName ?? node.name}
                epoch={node.nodeEpoch}
                online={node.state === "online" && wsConnected && summarySynced}
                compact={layout.isPhone || layout.centerWidth < 760}
              />
            {/key}
          {/if}
          {#if showDesktopHeaderTask}
            {#key `${openGeneration}:${session.id}:${session.task?.key ?? ""}`}
              {#if session.task}
                <HeaderTaskChip
                  task={session.task}
                  disabled={!writeEnabled}
                  onDetach={() => saveHeaderSessionTask(null)}
                />
              {:else}
                <SessionTaskPopover
                  task={null}
                  fallbackTaskRef={branchTaskRef}
                  nodeId={sessionStore.activeNodeId}
                  {atlassian}
                  disabled={!writeEnabled}
                  disabledReason={!writeEnabled ? "Сессия сейчас недоступна для изменения" : undefined}
                  align="end"
                  isPhone={false}
                  onSaveTask={saveHeaderSessionTask}
                  {onOpenJiraSettings}
                >
                  {#snippet triggerSnippet(triggerProps, setRef)}
                    <button
                      {...triggerProps}
                      use:attachTriggerRef={setRef}
                      type="button"
                      disabled={!writeEnabled}
                      data-testid="header-task-attach"
                      aria-label="Прикрепить задачу из Jira"
                      class="inline-flex max-w-[10rem] min-h-7 shrink-0 cursor-pointer items-center gap-1.5 rounded-md border border-border-default px-2 text-xs text-text-secondary hover:bg-bg-hover hover:text-text-primary disabled:cursor-default disabled:opacity-45"
                    >
                      {#if branchTaskRef && !layout.rightOpen}
                        <span data-testid="header-task-badge" class="truncate">{branchTaskRef}</span>
                      {:else}
                        <AtlassianMark product="jira" size={14} class="text-accent" />
                        <span>Задача</span>
                      {/if}
                      <Icon name="plus" size={14} class="shrink-0" />
                    </button>
                  {/snippet}
                </SessionTaskPopover>
              {/if}
            {/key}
          {/if}
        </div>
      {/if}
      {#if showRightToggle}
        <Tooltip
          text={rightToggleLabel}
          placement="left"
        >
          <button
            bind:this={rightToggleEl}
            type="button"
            onclick={onToggleRight}
            aria-label={rightToggleLabel}
            aria-expanded={layout.rightOpen}
            aria-controls="zavod-details"
            data-testid="details-toggle-btn"
            data-keyboard-focus={rightToggleKeyboardFocus ? "true" : "false"}
            onfocus={(e) => {
              rightToggleKeyboardFocus =
                lastInputWasTab &&
                !e.currentTarget.hasAttribute("data-suppress-tooltip-focus");
            }}
            onblur={() => {
              rightToggleKeyboardFocus = false;
            }}
            class="zavod-header-menu-btn zavod-header-icon-btn inline-flex items-center justify-center rounded-md cursor-pointer {layout.isPhone
              ? 'is-phone h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon
              name={layout.rightOpen ? "panel-right-close" : "panel-right-open"}
              size={16}
              rotate={layout.detailsAsSheet ? 90 : 0}
            />
          </button>
        </Tooltip>
      {/if}
    </div>
  {/if}
</header>

{#if wait}
  {@const rule = wait.rule}
  {@const spec = rule.spec}
  <div class="zavod-column-track shrink-0 border-b border-border-subtle bg-bg-panel py-1.5" data-testid="schedule-receipt">
    <div class="zavod-column-shell flex items-start gap-2 text-xs">
      <div role="status" class="min-w-0 flex-1">
        {#if wait.total > 1}<p>Активных автоматизаций — {wait.total} · с запуском в чате — {wait.here}</p>{/if}
        <p class="text-text-secondary [overflow-wrap:anywhere]">
          {rule.continuation ? "Запуск в этом чате" : "Только уведомление"} ·
          {#if spec.discussion && spec.reviewUrl}
            {@const target = discussionTarget(spec.reviewUrl)}
            {target.label} · {target.project}
          {:else if spec.reviewUrl}
            {rule.watch ? "Новое ревью" : "Проверка ревью"} · {spec.reviewUrl.slice(19).replace("/pull/", "#")}
          {:else}
            {spec.daily ? "Ежедневно" : "По времени"}
          {/if}
          {rule.nextAt ? " · " + spec.at + " " + spec.zone : ""}
        </p>
        <p class="mt-0.5 truncate">{spec.condition && !isDefaultDiscussionCondition(spec.condition) ? spec.condition : spec.reason}</p>
      </div>
      <button type="button" class="min-h-11 shrink-0 cursor-pointer rounded-sm px-1.5 text-accent-text transition-colors hover:bg-bg-hover" onclick={() => schedules?.showWait(rule.id)}>Подробнее</button>
    </div>
  </div>
{/if}

<style>
  .zavod-center-header {
    /* Task errors extend below the header and must stay above floating details. */
    z-index: calc(var(--zavod-z-pinned) + 1);
    height: var(--zavod-header-height, 50px);
    min-height: 3.125rem;
    background: var(--zavod-bg-panel);
    color: var(--zavod-text-primary);
    border-bottom: 1px solid var(--zavod-border-subtle);
    font-family: var(--font-sans);
  }

  .zavod-conv-title,
  .zavod-conv-title-input {
    font-family: var(--font-sans);
    font-size: 0.9375rem;
    font-weight: 600;
    line-height: 1.40625rem;
    color: var(--zavod-text-primary);
  }

  .zavod-draft-title-btn {
    transition: background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-draft-title-btn:hover:not(:disabled) {
    background: var(--zavod-bg-hover);
  }

  .zavod-header-icon-btn {
    color: var(--zavod-text-secondary);
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-header-icon-btn:hover {
    background: var(--zavod-bg-hover);
    color: var(--zavod-text-primary);
  }

  .zavod-header-offline-badge {
    border: 1px solid var(--zavod-bg-panel);
    background: var(--zavod-status-warning);
    color: var(--zavod-primary-fg);
  }

  button.zavod-header-menu-btn:focus,
  button.zavod-header-menu-btn:focus-visible {
    outline: none;
  }

  button.zavod-header-menu-btn[data-keyboard-focus="true"]:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 2px;
  }

  button.zavod-header-menu-btn.is-phone[data-keyboard-focus="true"]:focus-visible {
    outline-offset: -2px;
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-draft-title-btn,
    .zavod-header-icon-btn {
      transition: none;
    }
  }
</style>
