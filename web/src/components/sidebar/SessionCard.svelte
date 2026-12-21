<script lang="ts">
  import { Popover, Tooltip as BitsTooltip } from "bits-ui";
  import { tick, untrack } from "svelte";
  import { openSessionSchedules } from "../feed/SessionSchedules.svelte";
  import { backgroundLabel, isScheduleFailure, scheduleLabel, scheduleWaitText, scheduleCardText } from "../../lib/schedulePresentation.js";
  import { piFailureLabel } from "../../lib/deliveryPresentation.js";
  import type {
    NodeInfo,
    ProjectRef,
    Schemas,
    SessionSummary,
    Stream,
  } from "../../gen/client.js";
  import {
    getArchiveBlockReason,
    isLegacyNodeSession,
    isLegacyPinnedInMain,
  } from "../../lib/archivePolicy.js";
  import {
    orderChangeRequestsForSummary,
    safeExternalHttpUrl,
    summarizeChangeRequests,
    type ChangeRequest,
  } from "../../lib/crq.js";
  import { mergeFloatingStyle } from "../../lib/floating.js";
  import { isTooltipFocusSuppressed } from "../../lib/focus.js";
  import {
    classifySessionTone,
    computeActivityBars,
    describeSessionState,
    formatCompactAge,
    formatCompletedAgeLabel,
    formatProjectSummary,
    formatRunningAgeLabel,
    formatSyncAge,
    formatTooltipProjects,
    formatWaitingAgeLabel,
    getNodeSummaryFreshness,
    getSessionStatusChangedAt,
    sanitizeSessionPreview,
    sessionAddressKey,
  } from "../../lib/sessionList.js";
  import { syncWaveAnimation } from "../../lib/waveSync.js";
  import type { ScopedArchiveError } from "../../stores/archive.svelte.js";
  import {
    buildSnoozePresets,
    formatSnoozeUntil,
    formatSnoozeWoken,
    parseCustomSnoozeDuration,
    type SnoozeStore,
  } from "../../stores/snooze.svelte.js";
  import {
    createCanvasTextMeasurer,
    readElementFont,
    splitPreviewLines,
    type PreviewLineSplit,
  } from "../../lib/previewLineSplit.js";
  import { normalizeNodeColorId, resolveNodeIconWithLocality } from "../../lib/nodeIcons.js";
  import AnimatedSessionTitle from "../ui/AnimatedSessionTitle.svelte";
  import ChangeRequestBadgeRow from "../ui/ChangeRequestBadgeRow.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import SessionTaskMark from "../ui/SessionTaskMark.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ArchiveErrorAlert from "./ArchiveErrorAlert.svelte";

  interface Props {
    item: SessionSummary;
    node?: NodeInfo;
    isLocalNode: boolean;
    active: boolean;
    wsConnected: boolean;
    summarySynced: boolean;
    isPhone: boolean;
    openSessionStreams: readonly Stream[] | null;
    openSessionProjects: readonly ProjectRef[] | null;
    lastSyncedAt?: number;
    nowMs: number;
    inFlight: boolean;
    reconciling: boolean;
    titleGenerating?: boolean;
    error?: ScopedArchiveError;
    snooze?: SnoozeStore;
    statusGroupGap?: boolean;
    onSelect: (nodeId: string, sessionId: string) => void;
    onArchive: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onRestore: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onDismissError: (nodeId: string, sessionId: string) => void;
  }

  let {
    item,
    node,
    isLocalNode,
    active,
    wsConnected,
    summarySynced,
    isPhone,
    openSessionStreams,
    openSessionProjects,
    lastSyncedAt,
    nowMs,
    inFlight,
    reconciling,
    titleGenerating,
    error,
    snooze,
    statusGroupGap = false,
    onSelect,
    onArchive,
    onRestore,
    onDismissError,
  }: Props = $props();

  const nodeIconId = $derived(resolveNodeIconWithLocality(node, isLocalNode));
  const nodeColor = $derived(normalizeNodeColorId(node?.color));

  let snoozeMenuOpen = $state(false);
  let crqPopoverOpen = $state(false);
  let cardTooltipOpen = $state(false);
  let snoozeMenuNowMs = $state(Date.now());

  $effect(() => {
    if (isPhone || crqPopoverOpen || snoozeMenuOpen) {
      cardTooltipOpen = false;
    }
  });
  let customSnoozeOpen = $state(false);
  let customSnoozeDraft = $state("");
  let snoozeMenuEl = $state<HTMLDivElement | null>(null);
  let customSnoozeInputEl = $state<HTMLInputElement | null>(null);
  let titleRowEl = $state<HTMLDivElement | null>(null);
  let previewEl = $state<HTMLParagraphElement | null>(null);
  let linksEl = $state<HTMLDivElement | null>(null);
  let previewSplit = $state<PreviewLineSplit | null>(null);
  const tone = $derived(classifySessionTone(item));
  const isRunningTone = $derived(tone === "running");
  const snoozeEntry = $derived(
    snooze ? snooze.get(item.nodeId, item.id) : null,
  );
  const snoozeWokenLabel = $derived.by(() => {
    if (
      Boolean(item.archivedAt) ||
      isRunningTone ||
      snoozeEntry !== null ||
      !snooze ||
      typeof snooze.getWokenAt !== "function"
    ) {
      return null;
    }
    const wokenAt = snooze.getWokenAt(item.nodeId, item.id);
    return wokenAt !== null ? formatSnoozeWoken(wokenAt) : null;
  });
  const isSnoozeWoken = $derived(snoozeWokenLabel !== null);

  $effect(() => {
    if (isRunningTone && snoozeMenuOpen) {
      snoozeMenuOpen = false;
      customSnoozeOpen = false;
    }
  });
  const snoozePresets = $derived(
    buildSnoozePresets(snoozeMenuOpen ? snoozeMenuNowMs : nowMs),
  );
  const parsedCustomSnooze = $derived(
    parseCustomSnoozeDuration(customSnoozeDraft, snoozeMenuNowMs),
  );
  const customSnoozePreview = $derived(
    parsedCustomSnooze !== null
      ? formatSnoozeUntil(parsedCustomSnooze, snoozeMenuNowMs)
      : null,
  );

  function isEditableTarget(target: EventTarget | null): boolean {
    if (!(target instanceof HTMLElement)) return false;
    return (
      target instanceof HTMLInputElement ||
      target instanceof HTMLTextAreaElement ||
      target.isContentEditable
    );
  }

  function focusSnoozeMenuButton(index: number): void {
    if (!snoozeMenuEl) return;
    const buttons = Array.from(
      snoozeMenuEl.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
    );
    if (buttons.length === 0) return;
    const clamped = ((index % buttons.length) + buttons.length) % buttons.length;
    buttons[clamped]?.focus();
  }

  function handleSnoozeMenuKeydown(event: KeyboardEvent): void {
    if (!snoozeMenuOpen || customSnoozeOpen || !snoozeMenuEl) return;
    if (isEditableTarget(event.target)) return;
    const buttons = Array.from(
      snoozeMenuEl.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
    );
    if (buttons.length === 0) return;
    const currentIdx = buttons.findIndex(
      (btn) => btn === document.activeElement || btn === event.target,
    );
    switch (event.key) {
      case "ArrowDown":
        event.preventDefault();
        focusSnoozeMenuButton(currentIdx < 0 ? 0 : currentIdx + 1);
        break;
      case "ArrowUp":
        event.preventDefault();
        focusSnoozeMenuButton(currentIdx < 0 ? buttons.length - 1 : currentIdx - 1);
        break;
      case "Home":
        event.preventDefault();
        focusSnoozeMenuButton(0);
        break;
      case "End":
        event.preventDefault();
        focusSnoozeMenuButton(buttons.length - 1);
        break;
    }
  }

  $effect(() => {
    if (!snoozeMenuOpen || customSnoozeOpen || !snooze) return;
    const handleDigitShortcut = (event: KeyboardEvent) => {
      if (
        event.defaultPrevented ||
        event.metaKey ||
        event.ctrlKey ||
        event.altKey ||
        isEditableTarget(event.target)
      ) {
        return;
      }
      if (event.key >= "1" && event.key <= "9") {
        const idx = Number.parseInt(event.key, 10) - 1;
        const preset = snoozePresets[idx];
        if (!preset) return;
        event.preventDefault();
        event.stopPropagation();
        snooze.snoozeTimed(item.nodeId, item.id, preset.resolveUntilMs(Date.now()));
        snoozeMenuOpen = false;
      }
    };
    window.addEventListener("keydown", handleDigitShortcut);
    return () => window.removeEventListener("keydown", handleDigitShortcut);
  });

  async function openCustomSnooze(): Promise<void> {
    snoozeMenuNowMs = Date.now();
    customSnoozeOpen = true;
    await tick();
    if (customSnoozeOpen) {
      customSnoozeInputEl?.focus();
      customSnoozeInputEl?.select();
    }
  }

  const nodeOnline = $derived(node?.state === "online");
  const freshness = $derived(
    getNodeSummaryFreshness({ wsConnected, nodeOnline, summarySynced }),
  );
  const stale = $derived(freshness !== "fresh");
  const scheduleSignal = $derived(freshness === "fresh" ? item.scheduleAlert : undefined);
  const waitText = $derived(item.schedule ? scheduleWaitText(item.schedule, nowMs) : "");
  const scheduleText = $derived(item.schedule ? scheduleCardText(item.schedule, waitText) : "");
  const scheduleHint = $derived([scheduleSignal && scheduleLabel(scheduleSignal), scheduleText].filter(Boolean).join(" · "));
  const snoozeUntilLabel = $derived(
    snoozeEntry?.kind === "timed"
      ? formatSnoozeUntil(snoozeEntry.untilMs, nowMs)
      : snoozeEntry && item.schedule?.waiting ? waitText : null,
  );
  const stateLabel = $derived(describeSessionState(item, freshness));
  const project = $derived(formatProjectSummary(item));
  const tooltipProjects = $derived(
    formatTooltipProjects(item, openSessionProjects),
  );
  const lastSyncAge = $derived(
    stale ? formatSyncAge(lastSyncedAt, nowMs) : null,
  );
  const legacyNode = $derived(isLegacyNodeSession(item));
  const legacyPinned = $derived(isLegacyPinnedInMain(item));
  const legacyPinnedByQueue = $derived(
    legacyPinned && !item.queuePaused && item.queuedCount > 0,
  );
  const isArchived = $derived(Boolean(item.archivedAt));
  const addressKey = $derived(sessionAddressKey(item.nodeId, item.id));
  const showTitleGenerating = $derived(
    (titleGenerating ?? Boolean(item.titleGenerating)) && !stale,
  );

  const activityBars = $derived(
    computeActivityBars(item, openSessionStreams, stale || snoozeEntry !== null),
  );
  type StatusAgeKind = "completed" | "running" | "waiting";
  const statusAgeKind = $derived.by<StatusAgeKind | null>(() => {
    if (isArchived || snoozeEntry !== null || stale) {
      return null;
    }
    if (tone === "result" && activityBars.kind === "none") {
      return "completed";
    }
    if (
      tone === "running" &&
      item.status === "running" &&
      activityBars.kind !== "error"
    ) {
      return "running";
    }
    if (
      tone === "attention" &&
      item.status === "waiting_input" &&
      activityBars.kind !== "error"
    ) {
      return "waiting";
    }
    return null;
  });
  // Active running/waiting sessions never fall back to updatedAt because
  // metadata/queue/project touches mutate updatedAt independently of status.
  const statusAgeTimestamp = $derived(
    statusAgeKind === "completed"
      ? getSessionStatusChangedAt(item)
      : statusAgeKind !== null
        ? item.statusChangedAt
        : undefined,
  );
  const statusAge = $derived(
    statusAgeKind !== null
      ? formatCompactAge(statusAgeTimestamp, nowMs)
      : null,
  );
  const statusAgeLabel = $derived.by(() => {
    if (statusAgeKind === "completed") {
      return formatCompletedAgeLabel(statusAgeTimestamp, nowMs);
    }
    if (statusAgeKind === "running") {
      return formatRunningAgeLabel(statusAgeTimestamp, nowMs);
    }
    if (statusAgeKind === "waiting") {
      return formatWaitingAgeLabel(statusAgeTimestamp, nowMs);
    }
    return null;
  });
  const changeRequests = $derived<readonly ChangeRequest[]>(
    item.changeRequests ?? [],
  );
  const crqSummary = $derived(summarizeChangeRequests(changeRequests, stale));
  const orderedSummaryCRQs = $derived(
    orderChangeRequestsForSummary(changeRequests),
  );
  const linkedSummaryCRQs = $derived(
    orderedSummaryCRQs.filter((c) => Boolean(c.projectName?.trim())),
  );
  const unlinkedSummaryCRQs = $derived(
    orderedSummaryCRQs.filter((c) => !c.projectName?.trim()),
  );
  const extraProjectsWithoutCRQ = $derived.by(() => {
    if (linkedSummaryCRQs.length === 0) return [];
    const linkedNames: Record<string, true> = Object.create(null);
    for (const c of linkedSummaryCRQs) {
      if (c.projectName) linkedNames[c.projectName] = true;
    }
    const rawNames =
      openSessionProjects && openSessionProjects.length > 0
        ? openSessionProjects.map((p) => p.name)
        : item.firstProjectName
          ? [item.firstProjectName]
          : [];
    return rawNames.filter((name) => name && !linkedNames[name]);
  });
  const taskHref = $derived(safeExternalHttpUrl(item.task?.url));

  const previewText = $derived(item.result?.status === "failed"
    ? piFailureLabel(item.result.text) ?? item.result.text
    : item.result?.text ?? "");
  const sanitizedPreview = $derived(sanitizeSessionPreview(previewText));
  const sanitizedTooltipPreview = $derived(sanitizeSessionPreview(previewText, { preserveNewlines: true }));

  const showPreview = $derived(
    (tone === "result" || tone === "error" || isArchived) && sanitizedPreview.length > 0,
  );
  const previewVisible = $derived(showPreview && !snoozeEntry);
  const hasLinks = $derived(Boolean(item.task || crqSummary));
  // Cards without a preview or snooze line keep a single full-width title and
  // place the linked task key + CRQ badge in a compact bottom row so badges
  // never narrow both lines of a multiline title or grow card height.
  const useFooterLinksRow = $derived(
    !previewVisible && !snoozeUntilLabel && hasLinks,
  );
  // Desktop preview cards split line 1 across the full card width while line 2
  // yields to the bottom-right badges; phone keeps subgrid for 44px hit targets.
  const useSplitPreview = $derived(
    previewVisible && hasLinks && !isPhone && !snoozeUntilLabel,
  );
  const linksLayout = $derived<"footer" | "corner" | undefined>(
    useFooterLinksRow ? "footer" : hasLinks ? "corner" : undefined,
  );

  $effect(() => {
    const text = sanitizedPreview;
    if (!useSplitPreview || !text || !titleRowEl || !previewEl || !linksEl) {
      previewSplit = null;
      return;
    }
    const widthSource = titleRowEl;
    const textEl = previewEl;
    const badgesEl = linksEl;

    const recompute = () => {
      const fullWidth = widthSource.clientWidth;
      if (fullWidth <= 0) {
        previewSplit = null;
        return;
      }
      const measurer = createCanvasTextMeasurer(readElementFont(textEl));
      if (!measurer) {
        previewSplit = null;
        return;
      }
      const linksWidth = badgesEl.offsetWidth;
      const tailWidth = Math.max(0, fullWidth - linksWidth - 8);
      const next = splitPreviewLines(text, fullWidth, tailWidth, measurer);
      const prev = untrack(() => previewSplit);
      if (
        !prev ||
        prev.line1 !== next.line1 ||
        prev.line2 !== next.line2 ||
        prev.separator !== next.separator
      ) {
        previewSplit = next;
      }
    };

    recompute();
    if (typeof ResizeObserver === "undefined") {
      return;
    }
    const observer = new ResizeObserver(recompute);
    observer.observe(widthSource);
    observer.observe(badgesEl);
    return () => observer.disconnect();
  });
  const showSnoozeAction = $derived(
    !isArchived && Boolean(snooze) && (snoozeEntry !== null || !isRunningTone),
  );
  const showArchiveAction = $derived(
    !snoozeEntry && (isArchived || !isRunningTone),
  );
  const actionCount = $derived(
    (showSnoozeAction ? 1 : 0) + (showArchiveAction ? 1 : 0),
  );

  // Three touch targets leave too little room for the project beside a completion time.
  const showAge = $derived(statusAge && !(isPhone && scheduleHint && actionCount === 2 && statusAgeKind === "completed"));

  const archiveBlock = $derived(
    getArchiveBlockReason(item, { nodeOnline, wsConnected, summarySynced }),
  );

  const actionDisabled = $derived(
    inFlight || reconciling || archiveBlock !== null,
  );

  const actionLabel = $derived(
    isArchived ? "Восстановить из архива" : "Скрыть в архив",
  );

  const actionTooltipText = $derived.by(() => {
    if (reconciling) return "Ожидается сверка состояния с узлом";
    if (inFlight) return isArchived ? "Восстановление..." : "Архивирование...";
    if (archiveBlock) return archiveBlock.message;
    if (isArchived && legacyNode) {
      return "Восстановить со старого узла (без проверки версии)";
    }
    if (!isArchived && item.archive?.requiresConfirmation) {
      return "Скрыть в архив (потребуется подтверждение)";
    }
    return actionLabel;
  });

  const barIndices = $derived(
    activityBars.kind === "active"
      ? Array.from({ length: activityBars.count }, (_, idx) => idx)
      : [],
  );

</script>

{#snippet taskReference(task: Schemas["SessionTask"])}
  {#snippet key()}
    <SessionTaskMark {task} />
    <span>{task.key}</span>
  {/snippet}
  {#if taskHref}
    <a
      href={taskHref}
      target="_blank"
      rel="noopener noreferrer"
      class="inline-flex max-w-full items-center gap-1.5 rounded text-accent no-underline hover:bg-[#ffffff0d] hover:underline hover:underline-offset-[3px] focus-visible:outline-2 focus-visible:outline-accent {isPhone ? 'min-h-[44px]' : ''}"
    >
      {@render key()}
    </a>
  {:else}
    <span class="inline-flex max-w-full items-center gap-1.5">{@render key()}</span>
  {/if}
{/snippet}

{#snippet taskBadge(task: Schemas["SessionTask"], showKey: boolean)}
  {@const label = `${task.source === "jira" ? "Jira" : "Задача"} ${task.key}`}
  <Tooltip
    text={label}
    detail={task.title}
    placement={showKey ? "top" : "right"}
    disabled={isPhone}
    class={showKey ? "min-w-0 max-w-full" : ""}
  >
    {#if taskHref && !isPhone}
      <a
        data-testid="session-task-badge"
        data-task-badge-mode={showKey ? "chip" : "icon"}
        href={taskHref}
        target="_blank"
        rel="noopener noreferrer"
        aria-label={`${label} · новая вкладка`}
        class="zavod-card-link-btn {showKey ? 'zavod-card-task-chip' : ''}"
      >
        <SessionTaskMark {task} size={13} />
        {#if showKey}
          <span class="zavod-card-task-key">{task.key}</span>
        {/if}
      </a>
    {:else}
      <Popover.Root>
        <Popover.Trigger>
          {#snippet child({ props })}
            <button
              {...props}
              type="button"
              data-testid="session-task-badge"
              data-task-badge-mode={showKey ? "chip" : "icon"}
              aria-label={label}
              class="zavod-card-link-btn {showKey ? 'zavod-card-task-chip' : ''}"
            >
              <SessionTaskMark {task} size={13} />
              {#if showKey}
                <span class="zavod-card-task-key">{task.key}</span>
              {/if}
            </button>
          {/snippet}
        </Popover.Trigger>
        <Popover.Portal>
          <Popover.Content
            side={isPhone ? "bottom" : "right"}
            sideOffset={6}
            collisionPadding={10}
            role="dialog"
            aria-label={label}
            class="z-[var(--zavod-z-tooltip)] w-[min(18rem,calc(100vw-24px))] max-h-[calc(100dvh-24px)] overflow-y-auto rounded-lg border border-border-default bg-bg-elevated px-3 py-2 text-sm text-text-primary shadow-lg [overflow-wrap:anywhere]"
          >
            {@render taskReference(task)}
            {#if task.title}
              <p class="mt-1 text-xs text-text-secondary">{task.title}</p>
            {/if}
          </Popover.Content>
        </Popover.Portal>
      </Popover.Root>
    {/if}
  </Tooltip>
{/snippet}

{#snippet summaryCardBody(pinned: boolean)}
  <div class="flex items-start justify-between gap-2">
    <div class="zavod-card-tooltip-title">
      {item.title || item.id}
    </div>
    {#if pinned}
      <button
        type="button"
        aria-label="Закрыть сводку запросов"
        onclick={(e) => {
          e.stopPropagation();
          crqPopoverOpen = false;
        }}
        class="inline-flex h-7 w-7 shrink-0 -mr-1.5 -mt-1 items-center justify-center rounded-[0.375rem] text-[#ccc] hover:bg-[#ffffff0d] hover:text-white cursor-pointer"
      >
        <Icon name="x" size={15} />
      </button>
    {/if}
  </div>
  <div class="zavod-card-tooltip-node">
    <span class="inline-flex min-w-0 items-center gap-1.5">
      <NodeIcon
        icon={nodeIconId}
        color={nodeColor}
        size={14}
        class="shrink-0 text-[#a1a69f]"
      />
      <span class="truncate">{node?.name ?? item.nodeId}</span>
    </span>
    {#if lastSyncAge}
      <span
        data-testid={pinned ? undefined : "session-card-sync-age"}
        class="zavod-card-tooltip-sync {freshness === 'offline' ? 'zavod-card-offline' : ''}"
      >
        {freshness === "offline"
          ? `Нет связи · ${lastSyncAge}`
          : `Ожидание сверки · ${lastSyncAge}`}
      </span>
    {:else if pinned && stale}
      <span class="zavod-card-tooltip-sync zavod-card-offline">Данные устарели</span>
    {/if}
    {#if activityBars.kind === "error"}
      <span class="zavod-card-tooltip-status">
        <span class="zavod-card-tooltip-agents zavod-card-offline">
          {activityBars.label}
        </span>
      </span>
    {:else if activityBars.kind === "active" || statusAgeLabel}
      <span class="zavod-card-tooltip-status">
        {#if activityBars.kind === "active"}
          <span class="zavod-card-tooltip-agents">
            <span class="zavod-card-tooltip-bars" aria-hidden="true">
              {#each barIndices as barIndex (barIndex)}
                <span></span>
              {/each}
            </span>
            <span>{activityBars.label}</span>
          </span>
        {/if}
        {#if statusAgeLabel}
          <time
            datetime={statusAgeTimestamp}
            data-testid={pinned ? undefined : "session-card-tooltip-status-age"}
            class="zavod-card-tooltip-age"
          >
            {statusAgeLabel}
          </time>
        {/if}
      </span>
    {/if}
  </div>
  {#if item.task}
    <div class="mt-2 flex">
      {@render taskReference(item.task)}
    </div>
  {/if}
  {#if snoozeWokenLabel}
    <div
      data-testid={pinned ? undefined : "session-card-tooltip-woken"}
      class="zavod-card-tooltip-woken"
    >
      <Icon name="alarm-clock" size={13} class="shrink-0" />
      <span>{snoozeWokenLabel}</span>
    </div>
  {/if}
  {#if tooltipProjects.text && linkedSummaryCRQs.length === 0}
    <div
      data-testid={pinned ? undefined : "session-card-tooltip-projects"}
      class="zavod-card-tooltip-projects"
    >
      <Icon name="folder" size={14} class="mt-0.5 shrink-0 text-[#a1a69f]" />
      <span class="min-w-0 break-words">{tooltipProjects.text}</span>
    </div>
  {/if}
  {#if linkedSummaryCRQs.length > 0 || extraProjectsWithoutCRQ.length > 0}
    <div
      data-testid={pinned ? undefined : "session-card-tooltip-crqs"}
      class="zavod-card-tooltip-crq-list"
    >
      {#each linkedSummaryCRQs as crq (`${crq.provider}:${crq.host}:${crq.repoPath}:${crq.number}`)}
        <div class="zavod-card-tooltip-crq-row">
          <span class="inline-flex min-w-0 flex-1 items-center gap-1.5">
            <Icon name="folder" size={14} class="shrink-0 text-[#a1a69f]" />
            <span class="truncate text-[#e4e6e2]">{crq.projectName}</span>
          </span>
          <ChangeRequestBadgeRow {crq} />
        </div>
      {/each}
      {#each extraProjectsWithoutCRQ as projectName (projectName)}
        <div class="zavod-card-tooltip-crq-row">
          <span class="inline-flex min-w-0 flex-1 items-center gap-1.5">
            <Icon name="folder" size={14} class="shrink-0 text-[#a1a69f]" />
            <span class="truncate text-[#e4e6e2]">{projectName}</span>
          </span>
        </div>
      {/each}
    </div>
  {/if}
  {#if unlinkedSummaryCRQs.length > 0}
    <div
      data-testid={pinned ? undefined : "session-card-tooltip-unlinked-crqs"}
      class="zavod-card-tooltip-crq-unknown"
    >
      {#each unlinkedSummaryCRQs as crq (`${crq.provider}:${crq.host}:${crq.repoPath}:${crq.number}`)}
        <div class="zavod-card-tooltip-crq-row">
          <span class="min-w-0 flex-1 truncate text-[#b7bab5]">
            {crq.repoPath}
          </span>
          <ChangeRequestBadgeRow {crq} />
        </div>
      {/each}
    </div>
  {/if}
  {#if sanitizedTooltipPreview}
    <p class="zavod-card-tooltip-answer">
      {sanitizedTooltipPreview}
    </p>
  {/if}
  {#if !pinned}
    {#if legacyPinnedByQueue}
      <div class="zavod-card-tooltip-legacy">
        Задача в архиве на узле старой версии. В очереди есть сообщения. Неизвестно, готовы ли они к отправке.
      </div>
    {:else if legacyPinned}
      <div class="zavod-card-tooltip-legacy">
        Задача в архиве на узле старой версии и остаётся в списке, пока требуется внимание.
      </div>
    {:else if legacyNode}
      <div class="zavod-card-tooltip-legacy">
        Узел старой версии без проверки политики архива.
      </div>
    {/if}
  {/if}
{/snippet}

<div
  data-testid="session-card-{item.nodeId}-{item.id}"
  data-session-card-key={addressKey}
  data-tone={tone}
  data-stale={stale ? "true" : "false"}
  data-freshness={freshness}
  data-archived={isArchived ? "true" : "false"}
  data-snoozed={snoozeEntry ? "true" : "false"}
  data-snooze-woken={isSnoozeWoken ? "true" : undefined}
  data-active={active ? "true" : "false"}
  data-phone={isPhone ? "true" : undefined}
  data-links-layout={linksLayout}
  data-snooze-menu-open={snoozeMenuOpen ? "true" : undefined}
  data-status-group-gap={statusGroupGap ? "true" : undefined}
  class="zavod-session-card {statusGroupGap ? 'mt-2' : ''}"
>
  <BitsTooltip.Provider delayDuration={450} disableHoverableContent={false}>
    <BitsTooltip.Root
      bind:open={cardTooltipOpen}
      disabled={isPhone || crqPopoverOpen || snoozeMenuOpen}
      ignoreNonKeyboardFocus
    >
      <BitsTooltip.Trigger>
        {#snippet child({ props })}
          <button
            {...props}
            type="button"
            data-session-select-btn="true"
            aria-current={active ? "true" : undefined}
            onfocus={(event) => {
              if (!isTooltipFocusSuppressed(event.currentTarget) && typeof props.onfocus === "function") {
                props.onfocus(event);
              }
            }}
            onclick={(event) => {
              if (typeof props.onclick === "function") props.onclick(event);
              if (isSnoozeWoken && snooze && typeof snooze.clearWoken === "function") {
                snooze.clearWoken(item.nodeId, item.id);
              }
              onSelect(item.nodeId, item.id);
            }}
            class="zavod-session-select-btn"
          >
            <!-- Line 1: eyebrow meta (status-colored executor mark, node, project, indicators, activity bars) -->
            <div
              class="zavod-card-meta-row {scheduleHint && !isArchived ? (isPhone ? 'mr-11' : 'mr-6') : ''}"
              data-action-count={actionCount}
            >
              <div
                class="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden"
              >
                <span class="zavod-card-icon-wrap">
                  <ExecutorIcon harness={item.harness} size={14} variant="status" />
                </span>
                <span
                  class="inline-flex shrink-0 {freshness === 'offline'
                    ? 'zavod-card-offline'
                    : 'zavod-card-node-icon'}"
                >
                  <NodeIcon
                    icon={nodeIconId}
                    color={freshness === "offline" ? "" : nodeColor}
                    size={12}
                  />
                </span>

                {#if freshness === "offline"}
                  <span class="zavod-card-offline shrink-0">Нет связи</span>
                {:else if freshness === "awaiting_sync"}
                  <span
                    data-testid="card-awaiting-sync"
                    class="shrink-0 text-text-muted"
                  >
                    Сверка...
                  </span>
                {/if}

                {#if project.text}
                  <span class="zavod-card-project">
                    {project.text}
                  </span>
                {/if}

                {#if legacyPinned}
                  <span
                    data-testid="legacy-archived-pinned-badge"
                    class="zavod-card-legacy-badge shrink-0"
                  >
                    архив
                  </span>
                {/if}

                {#if item.hasUncertain}
                  <span
                    data-testid="card-uncertain-indicator"
                    class="inline-flex shrink-0 items-center gap-0.5 {stale || isArchived || snoozeEntry !== null
                      ? 'text-text-muted'
                      : 'text-status-uncertain'}"
                  >
                    <Icon name="triangle-alert" size={11} />
                    <span class="sr-only">Неопределённая доставка</span>
                  </span>
                {/if}

                {#if item.queuedCount > 0}
                  <span
                    data-testid="card-queue-indicator"
                    class="inline-flex shrink-0 items-center gap-0.5 tabular-nums {stale || isArchived || snoozeEntry !== null
                      ? 'text-text-muted'
                      : item.queuePaused
                        ? 'text-status-warning'
                        : 'text-text-muted'}"
                  >
                    <Icon name={item.queuePaused ? "pause" : "list"} size={11} />
                    <span>{item.queuedCount}</span>
                  </span>
                {/if}
              </div>

              {#if activityBars.kind === "error"}
                <span
                  data-testid="card-activity-bars"
                  data-activity-error="true"
                  aria-label={activityBars.label}
                  class="zavod-card-pips"
                >
                  <span class="zavod-card-pip zavod-card-pip-error"></span>
                </span>
              {:else if activityBars.kind === "active" || showAge}
                <span class="zavod-card-meta-right">
                  {#if activityBars.kind === "active"}
                    <span
                      use:syncWaveAnimation={{
                        active: activityBars.animated,
                        animationName: "zavod-activity-wave",
                        count: barIndices.length,
                      }}
                      data-testid="card-activity-bars"
                      data-activity-known-total={activityBars.knownTotal ? "true" : "false"}
                      data-activity-total={activityBars.total}
                      data-activity-subagents={activityBars.runningSubagents !== null
                        ? String(activityBars.runningSubagents)
                        : "unknown"}
                      data-activity-animated={activityBars.animated ? "true" : "false"}
                      aria-label={activityBars.label}
                      class="zavod-card-pips"
                    >
                      {#each barIndices as barIndex (barIndex)}
                        <span
                          style="--bar-index: {barIndex};"
                          class="zavod-card-pip {activityBars.animated
                            ? 'zavod-activity-bar-animated'
                            : ''}"
                        ></span>
                      {/each}
                    </span>
                  {/if}
                  {#if showAge}
                    <time
                      datetime={statusAgeTimestamp}
                      data-testid="card-status-age"
                      data-status-age-kind={statusAgeKind}
                      aria-hidden="true"
                      class="zavod-card-status-age"
                    >
                      {statusAge}
                    </time>
                  {/if}
                </span>
              {/if}
            </div>

            <!-- Line 2: full-width title (1 line with preview or footer links row, up to 2 lines otherwise) -->
            <div bind:this={titleRowEl} class="zavod-card-title-row">
              <AnimatedSessionTitle
                text={item.title || item.id}
                sessionKey={addressKey}
                generating={showTitleGenerating}
                multiline={!previewVisible && !useFooterLinksRow}
                class="zavod-card-title"
              />
              <span class="sr-only">
                {[
                  stateLabel,
                  showTitleGenerating ? "Генерируется название" : null,
                  statusAgeLabel,
                  snoozeWokenLabel,
                ]
                  .filter(Boolean)
                  .join(". ")}
              </span>
            </div>

            {#if item.background}
              <div class="mt-1 truncate text-xs text-text-secondary">{backgroundLabel(item.background)}</div>
            {/if}

            <!-- Line 3: up to 2 lines of confirmed result or error (never reserved while running or snoozed) -->
            {#if previewVisible}
              <p
                bind:this={previewEl}
                data-preview-split={previewSplit ? "true" : undefined}
                class="zavod-card-preview {previewSplit ? 'is-split' : ''}"
              >
                {#if previewSplit}
                  {#if previewSplit.line1 !== null}
                    <span class="zavod-card-preview-l1">{previewSplit.line1}</span>{previewSplit.separator}
                  {/if}
                  <span class="zavod-card-preview-l2">{previewSplit.line2}</span>
                {:else}
                  {sanitizedPreview}
                {/if}
              </p>
            {/if}

            <!-- Optional bottom row: snooze schedule (external task/CRQ links also render below preview when present) -->
            {#if snoozeUntilLabel}
              <div
                data-testid="card-snooze-until"
                class="mt-1.5 text-[0.75rem] leading-[1rem] text-[#b5b8b5]"
              >
                {snoozeUntilLabel}
              </div>
            {/if}
          </button>
        {/snippet}
      </BitsTooltip.Trigger>

      <BitsTooltip.Portal>
        <BitsTooltip.Content
          side="right"
          align="start"
          sideOffset={6}
          collisionPadding={10}
          avoidCollisions={true}
          role={taskHref || changeRequests.length > 0 ? "group" : "tooltip"}
          style="z-index: var(--zavod-z-tooltip);"
        >
          {#snippet child({ wrapperProps, props })}
            <div {...wrapperProps} style={mergeFloatingStyle(wrapperProps.style, "var(--zavod-z-tooltip)")}>
              <div
                {...props}
                data-testid="session-card-summary-tooltip"
                class="zavod-card-tooltip"
              >
                {@render summaryCardBody(false)}
              </div>
            </div>
          {/snippet}
        </BitsTooltip.Content>
      </BitsTooltip.Portal>
    </BitsTooltip.Root>
  </BitsTooltip.Provider>

  {#if scheduleHint && !isArchived}
    <div
      class="zavod-card-schedule absolute right-[0.375rem] top-[0.3125rem] z-10"
      style:right={isPhone ? `calc(0.125rem + ${actionCount} * (2.75rem + 2px))` : undefined}
      style:top={isPhone ? "0.125rem" : undefined}
    >
      <Tooltip text={scheduleHint} placement="top" disabled={isPhone}>
        <button
          type="button"
          data-testid="card-schedule"
          aria-label={"Поручения · " + item.title + ". " + scheduleHint}
          disabled={stale}
          onclick={() => {
            openSessionSchedules(item.nodeId, item.id);
            onSelect(item.nodeId, item.id);
          }}
          class="flex items-center justify-center rounded-[0.375rem] transition-colors hover:bg-white/[0.12] hover:text-white enabled:cursor-pointer disabled:opacity-60 {isPhone ? 'size-11' : 'h-[1.625rem] w-[1.6875rem]'} {isScheduleFailure(scheduleSignal) ? 'text-status-danger' : scheduleSignal ? 'text-accent' : 'text-text-secondary'}"
        >
          {#if item.schedule?.dailyAt}
            <svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
              <path d="M15.4 9.2V8.2a5 5 0 0 0-10 0c0 4.5-1.8 6-2.4 6.8h8" />
              <path d="M8.6 18.2a2 2 0 0 0 2.9.5" />
              <path d="M14.4 15.6a3.9 3.9 0 0 1 6.5.5" />
              <path d="M21.2 13.7v2.6h-2.6" />
              <path d="M20.6 19.4a3.9 3.9 0 0 1-6.5-.5" />
              <path d="M13.8 21.3v-2.6h2.6" />
            </svg>
          {:else}
            <Icon name={item.schedule?.kind === "timer" ? "alarm-clock" : "bell"} size={13} />
          {/if}
          <span class="sr-only" data-testid={scheduleSignal ? "card-schedule-alert" : undefined}>{scheduleHint}</span>
        </button>
      </Tooltip>
    </div>
  {/if}

  {#if hasLinks}
    <div bind:this={linksEl} class="zavod-card-links">
      {#if item.task}
        {@render taskBadge(item.task, useFooterLinksRow)}
      {/if}
      {#if crqSummary}
        <Popover.Root bind:open={crqPopoverOpen}>
          <Popover.Trigger>
            {#snippet child({ props })}
              <button
                {...props}
                type="button"
                data-testid="session-crq-btn-{item.nodeId}-{item.id}"
                data-crq-state={crqSummary.state}
                data-crq-ci={crqSummary.ciState ?? "none"}
                aria-label={crqSummary.ariaLabel}
                onclick={(e) => {
                  e.stopPropagation();
                  crqPopoverOpen = !crqPopoverOpen;
                }}
                class="zavod-card-link-btn zavod-card-crq-btn {stale ? 'is-stale' : ''}"
              >
                <ForgeMark
                  providers={crqSummary.providers}
                  state={crqSummary.state}
                  ciState={crqSummary.ciState}
                  size={15}
                  showCIBadge={true}
                />
                {#if crqSummary.count > 1}
                  <span class="tabular-nums text-[0.75rem] leading-none text-[#c0c4c7]">
                    {crqSummary.count}
                  </span>
                {/if}
              </button>
            {/snippet}
          </Popover.Trigger>
          <Popover.Portal>
            <Popover.Content
              side={isPhone ? "bottom" : "right"}
              align="start"
              sideOffset={6}
              collisionPadding={10}
              avoidCollisions={true}
              style="z-index: var(--zavod-z-tooltip);"
            >
              {#snippet child({ wrapperProps, props })}
                <div {...wrapperProps} style={mergeFloatingStyle(wrapperProps.style, "var(--zavod-z-tooltip)")}>
                  <div
                    {...props}
                    data-testid="session-crq-popover-{item.nodeId}-{item.id}"
                    class="zavod-card-tooltip focus:outline-none"
                  >
                    {@render summaryCardBody(true)}
                  </div>
                </div>
              {/snippet}
            </Popover.Content>
          </Popover.Portal>
        </Popover.Root>
      {/if}
    </div>
  {/if}

  <!-- Hover/focus/touch Snooze + Archive/Restore actions -->
  {#if actionCount > 0}
    <div
      class="zavod-card-action {isPhone
        ? 'zavod-card-action-phone'
        : 'zavod-card-action-desktop'} {snoozeMenuOpen || isSnoozeWoken
        ? 'opacity-100! pointer-events-auto!'
        : ''}"
    >
      {#if showSnoozeAction && snooze}
        {#if snoozeEntry}
          <Tooltip text="Вернуть в список" placement="top">
            <button
              type="button"
              data-testid="session-unsnooze-btn-{item.nodeId}-{item.id}"
              aria-label="Вернуть в список: {item.title || item.id}"
              onclick={(e) => {
                e.stopPropagation();
                snooze.unsnooze(item.nodeId, item.id, { silent: item.schedule?.waiting });
              }}
              class="zavod-card-action-btn {isPhone ? 'h-11 w-11' : 'h-[1.625rem] w-[1.6875rem]'}"
            >
              <Icon name="undo-2" size={14} />
            </button>
          </Tooltip>
        {:else}
          <Popover.Root
            bind:open={snoozeMenuOpen}
            onOpenChange={(next) => {
              if (next) {
                cardTooltipOpen = false;
                snoozeMenuNowMs = Date.now();
                customSnoozeOpen = false;
                customSnoozeDraft = "";
              } else {
                customSnoozeOpen = false;
                customSnoozeDraft = "";
              }
            }}
          >
            <Popover.Trigger>
              {#snippet child({ props })}
                <Tooltip
                  text={snoozeWokenLabel ?? ""}
                  placement="top"
                  tone="amber"
                  disabled={snoozeMenuOpen || cardTooltipOpen || !snoozeWokenLabel}
                >
                <button
                  {...props}
                  type="button"
                  data-testid="session-snooze-btn-{item.nodeId}-{item.id}"
                  data-snooze-woken={isSnoozeWoken ? "true" : undefined}
                  aria-label="Отложить: {item.title || item.id}"
                  onclick={(e) => {
                    e.stopPropagation();
                    cardTooltipOpen = false;
                    const nextOpen = !snoozeMenuOpen;
                    if (nextOpen) {
                      snoozeMenuNowMs = Date.now();
                      customSnoozeOpen = false;
                      customSnoozeDraft = "";
                    } else {
                      customSnoozeOpen = false;
                      customSnoozeDraft = "";
                    }
                    snoozeMenuOpen = nextOpen;
                  }}
                  class="zavod-card-action-btn {isSnoozeWoken
                    ? 'zavod-card-action-btn-woken'
                    : ''} {isPhone ? 'h-11 w-11' : 'h-[1.625rem] w-[1.6875rem]'}"
                >
                  <Icon name="alarm-clock" size={14} />
                </button>
              </Tooltip>
            {/snippet}
          </Popover.Trigger>
          <Popover.Portal>
            <Popover.Content
              side={isPhone ? "bottom" : "right"}
              align={isPhone ? "end" : "start"}
              sideOffset={6}
              avoidCollisions={true}
              collisionPadding={12}
              style="z-index: var(--zavod-z-popover-top);"
            >
              {#snippet child({ wrapperProps, props })}
                <div
                  {...wrapperProps}
                  style={mergeFloatingStyle(
                    wrapperProps.style,
                    "var(--zavod-z-popover-top)",
                  )}
                >
                  <div
                    {...props}
                    data-testid="session-snooze-menu"
                    class="z-[var(--zavod-z-popover-top)] w-[min(15.75rem,calc(100vw-16px))] max-h-[var(--bits-popover-content-available-height,calc(100dvh-16px))] overflow-y-auto overscroll-contain rounded-[0.625rem] border border-[#42433f] bg-[#171817] p-[0.3125rem] text-[0.875rem] text-[#eeeeee] shadow-[0_10px_30px_rgba(0,0,0,0.42)] focus:outline-none"
                  >
                    {#if customSnoozeOpen}
                <form
                  data-testid="session-card-snooze-custom-form"
                  class="flex flex-col gap-2 p-1.5"
                  onsubmit={(e) => {
                    e.preventDefault();
                    e.stopPropagation();
                    const until = parseCustomSnoozeDuration(customSnoozeDraft, Date.now());
                    if (until !== null) {
                      snooze.snoozeTimed(item.nodeId, item.id, until);
                      customSnoozeOpen = false;
                      customSnoozeDraft = "";
                      snoozeMenuOpen = false;
                    }
                  }}
                >
                  <label class="text-[0.75rem] text-[#aaa9a2]">
                    Когда вернуть
                    <input
                      bind:this={customSnoozeInputEl}
                      type="text"
                      data-testid="session-card-snooze-custom-input"
                      bind:value={customSnoozeDraft}
                      placeholder="45м, 2ч, 18:00, завтра, пн 10:00, 15.05"
                      aria-invalid={customSnoozeDraft.trim().length > 0 && parsedCustomSnooze === null
                        ? "true"
                        : undefined}
                      oninput={() => {
                        snoozeMenuNowMs = Date.now();
                      }}
                      onkeydown={(e) => {
                        if (e.key === "Escape") {
                          e.preventDefault();
                          e.stopPropagation();
                          customSnoozeOpen = false;
                          customSnoozeDraft = "";
                          void tick().then(() => focusSnoozeMenuButton(0));
                        }
                      }}
                      class="mt-1 w-full rounded-[0.375rem] border {customSnoozeDraft.trim().length > 0 && parsedCustomSnooze === null
                        ? 'border-status-danger'
                        : 'border-[#4a4b47]'} bg-[#171816] px-2 {isPhone ? 'min-h-[44px] py-2' : 'py-1'} text-[0.8125rem] text-[#eeeeee] focus:border-[#6e6d68] focus:outline-none"
                    />
                  </label>
                  {#if customSnoozePreview}
                    <div
                      data-testid="session-card-snooze-custom-preview"
                      class="text-[0.75rem] text-[#9bc6b2]"
                    >
                      {customSnoozePreview}
                    </div>
                  {:else if customSnoozeDraft.trim().length > 0}
                    <div
                      data-testid="session-card-snooze-custom-error"
                      class="text-[0.75rem] text-[#aaa9a2]"
                    >
                      Например: 45м, 2ч, 18:00, завтра, пн 10:00, 15.05
                    </div>
                  {/if}
                  <div class="flex items-center justify-end gap-1.5">
                    <button
                      type="button"
                      onclick={(e) => {
                        e.stopPropagation();
                        customSnoozeOpen = false;
                        customSnoozeDraft = "";
                        void tick().then(() => focusSnoozeMenuButton(0));
                      }}
                      class="rounded-[0.375rem] px-2.5 {isPhone ? 'min-h-[44px]' : 'py-1'} text-[0.75rem] text-[#aaa9a2] hover:bg-[#383936] hover:text-white cursor-pointer"
                    >
                      Назад
                    </button>
                    <button
                      type="submit"
                      data-testid="session-card-snooze-custom-submit"
                      disabled={parsedCustomSnooze === null}
                      class="rounded-[0.375rem] bg-[#e6e5da] px-3 {isPhone ? 'min-h-[44px]' : 'py-1'} text-[0.75rem] font-medium text-[#171715] hover:bg-white disabled:opacity-45 disabled:cursor-default cursor-pointer"
                    >
                      Отложить
                    </button>
                  </div>
                </form>
              {:else}
                <!-- svelte-ignore a11y_no_static_element_interactions -->
                <div
                  bind:this={snoozeMenuEl}
                  onkeydown={handleSnoozeMenuKeydown}
                >
                  {#each snoozePresets as preset, idx (preset.id)}
                    <button
                      type="button"
                      data-snooze-preset={preset.id}
                      aria-keyshortcuts={String(idx + 1)}
                      onclick={(e) => {
                        e.stopPropagation();
                        snooze.snoozeTimed(item.nodeId, item.id, preset.resolveUntilMs(Date.now()));
                        snoozeMenuOpen = false;
                      }}
                      class="flex w-full items-center justify-between gap-2 rounded-[0.375rem] px-2.5 {isPhone ? 'min-h-[44px] py-2' : 'py-1.5'} text-left text-[0.875rem] text-[#eeeeee] hover:bg-[#383936] cursor-pointer"
                    >
                      <span>{preset.label}</span>
                      <span class="text-[0.8125rem] tabular-nums text-[#a2a5a1]">{preset.hint}</span>
                    </button>
                  {/each}
                  <div class="my-1 border-t border-[#3b3c39]"></div>
                  <button
                    type="button"
                    data-testid="session-card-snooze-forever-btn"
                    onclick={(e) => {
                      e.stopPropagation();
                      snooze.snoozeForever(item.nodeId, item.id);
                      snoozeMenuOpen = false;
                    }}
                    class="flex w-full items-center justify-between gap-2 rounded-[0.375rem] px-2.5 {isPhone ? 'min-h-[44px] py-2' : 'py-1.5'} text-left text-[0.875rem] text-[#eeeeee] hover:bg-[#383936] cursor-pointer"
                  >
                    <span>Без срока</span>
                  </button>
                  <button
                    type="button"
                    data-testid="session-card-snooze-custom-btn"
                    onclick={(e) => {
                      e.stopPropagation();
                      void openCustomSnooze();
                    }}
                    class="flex w-full items-center justify-between gap-2 rounded-[0.375rem] px-2.5 {isPhone ? 'min-h-[44px] py-2' : 'py-1.5'} text-left text-[0.875rem] text-[#eeeeee] hover:bg-[#383936] cursor-pointer"
                  >
                    <span>Другой срок…</span>
                  </button>
                </div>
              {/if}
                  </div>
                </div>
              {/snippet}
            </Popover.Content>
          </Popover.Portal>
        </Popover.Root>
      {/if}
    {/if}

    {#if showArchiveAction}
      <Tooltip text={actionTooltipText} placement="top">
        <button
          type="button"
          data-testid={isArchived
            ? `session-restore-btn-${item.nodeId}-${item.id}`
            : `session-archive-btn-${item.nodeId}-${item.id}`}
          aria-label="{actionLabel}: {item.title || item.id}"
          disabled={actionDisabled}
          onclick={(e) => {
            e.stopPropagation();
            if (isArchived) {
              onRestore(item, e.currentTarget);
            } else {
              onArchive(item, e.currentTarget);
            }
          }}
          class="zavod-card-action-btn {isPhone ? 'h-11 w-11' : 'h-[1.625rem] w-[1.6875rem]'}"
        >
          <Icon name={isArchived ? "archive-restore" : "archive"} size={14} />
        </button>
      </Tooltip>
    {/if}
    </div>
  {/if}

  {#if error}
    <ArchiveErrorAlert
      {error}
      {reconciling}
      {isPhone}
      testId="session-archive-error-{item.nodeId}-{item.id}"
      class="col-span-full mx-2 mb-2"
      onDismiss={() => onDismissError(item.nodeId, item.id)}
    />
  {/if}
</div>

<style>
  .zavod-session-card {
    --sig: #999992;
    --sub: #8c8b85;
    position: relative;
    border: 0;
    border-radius: 0.5rem;
    background: transparent;
    box-shadow: none;
    color: var(--chalk, #ecebe6);
    transition:
      filter 150ms cubic-bezier(0.23, 1, 0.32, 1),
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-session-card[data-tone="running"] {
    --sig: #4fd69c;
  }

  .zavod-session-card[data-tone="attention"] {
    --sig: #ffc658;
  }

  .zavod-session-card[data-tone="error"] {
    --sig: #ff766e;
  }

  .zavod-session-card[data-tone="result"] {
    --sig: #73b7ff;
  }

  .zavod-session-card[data-tone="calm"] {
    --sig: #999992;
  }

  /* Soft status-tinted fills for non-idle live cards */
  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="false"][data-tone="running"] {
    background: rgba(79, 214, 156, 0.08);
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="false"][data-tone="result"] {
    background: rgba(115, 183, 255, 0.09);
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="false"][data-tone="attention"] {
    background: rgba(255, 198, 88, 0.1);
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="false"][data-tone="error"] {
    background: rgba(255, 118, 110, 0.1);
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="true"] {
    --sig: #999992;
    background: transparent;
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-tone="calm"]:hover,
  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="true"]:hover {
    background: rgba(240, 236, 224, 0.04);
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-active="true"][data-tone="calm"],
  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-active="true"][data-stale="true"] {
    background: rgba(240, 236, 224, 0.05);
  }

  /* Archived and snoozed cards stay calm neutral gray; returning restores the underlying tone */
  .zavod-session-card[data-archived="true"],
  .zavod-session-card[data-snoozed="true"] {
    --sig: #999992;
    background: #171817;
    color: #e5e6e3;
  }

  .zavod-session-card[data-archived="true"]:hover,
  .zavod-session-card[data-snoozed="true"]:hover {
    background: rgba(240, 236, 224, 0.045);
  }

  .zavod-session-card[data-archived="false"][data-snoozed="false"][data-stale="false"]:not([data-tone="calm"]):hover {
    filter: brightness(1.12);
  }

  .zavod-session-card[data-active="true"],
  .zavod-session-card:has([data-session-select-btn="true"][aria-current="true"]) {
    box-shadow: inset 0 0 0 1px rgba(240, 236, 224, 0.36);
  }

  .zavod-session-select-btn {
    display: block;
    width: 100%;
    border: 0;
    border-radius: 0.5rem;
    padding: 0.5rem 0.625rem 0.5625rem;
    background: transparent;
    color: inherit;
    font-family: var(--sans, system-ui, sans-serif);
    text-align: left;
    cursor: pointer;
  }

  .zavod-session-card[data-phone="true"]:has(.zavod-card-meta-row:not([data-action-count="0"])) .zavod-session-select-btn {
    padding-top: 0.25rem;
  }

  .zavod-session-card[data-phone="true"] .zavod-card-meta-row:not([data-action-count="0"]) {
    min-height: 2.5rem;
  }

  .zavod-session-card[data-phone="true"] .zavod-card-meta-row[data-action-count="2"] {
    padding-right: 5.875rem;
  }

  .zavod-session-card[data-phone="true"] .zavod-card-meta-row[data-action-count="1"] {
    padding-right: 3.125rem;
  }

  .zavod-session-card[data-phone="true"] .zavod-card-meta-row[data-action-count="0"] {
    padding-right: 0;
  }

  .zavod-session-select-btn:focus {
    outline: none;
  }

  .zavod-session-select-btn:focus-visible {
    outline: 2px solid #f2c785;
    outline-offset: -2px;
  }

  .zavod-card-meta-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem;
    min-height: 1.25rem;
    min-width: 0;
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1rem;
    color: #aaaeaa;
  }

  .zavod-session-card[data-archived="true"] .zavod-card-meta-row {
    color: #abaead;
  }

  .zavod-card-icon-wrap {
    display: inline-flex;
    flex: none;
    height: 1rem;
    align-items: center;
    justify-content: center;
    color: var(--sig);
  }

  .zavod-card-title-row {
    display: flex;
    align-items: flex-start;
    margin-top: 0.25rem;
    min-width: 0;
  }

  .zavod-card-title-row :global(.zavod-card-title) {
    flex: 1;
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 0.875rem;
    font-weight: 460;
    line-height: 1.25rem;
    color: var(--chalk, #ecebe6);
  }

  .zavod-session-card[data-archived="true"] .zavod-card-title-row :global(.zavod-card-title) {
    color: #abaead;
  }

  .zavod-card-preview {
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    margin: 0.25rem 0 0;
    font-size: 0.8125rem;
    font-weight: 400;
    line-height: 1.1875rem;
    color: #c2c5c1;
    overflow-wrap: anywhere;
  }

  .zavod-session-card[data-archived="true"] .zavod-card-preview {
    color: #abaead;
  }

  .zavod-card-node-icon {
    color: #aaaeaa;
  }

  .zavod-card-offline {
    color: #e2b376;
  }

  .zavod-card-project {
    min-width: 0;
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
    color: #aaaeaa;
  }

  .zavod-session-card[data-archived="true"] .zavod-card-project {
    color: #abaead;
  }

  .zavod-card-legacy-badge {
    border-radius: 0.25rem;
    background: rgba(226, 179, 118, 0.16);
    padding: 2px 0.25rem;
    font-size: 0.625rem;
    line-height: 1;
    color: #e2b376;
  }

  .zavod-card-meta-right {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 0.4375rem;
    transition: opacity 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-pips {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 2.5px;
    transition: opacity 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-pip {
    display: block;
    width: 3px;
    height: 0.6875rem;
    border-radius: 1.5px;
    background: #4fd69c;
  }

  .zavod-card-pip-error {
    background: #ff766e;
  }

  .zavod-card-status-age {
    flex: none;
    font-size: 0.6875rem;
    font-weight: 400;
    line-height: 1rem;
    letter-spacing: 0.01em;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    color: color-mix(in srgb, var(--zavod-text-muted) 86%, transparent);
    transition: opacity 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  /* Corner layout (preview or snooze): bottom-right links share column 2 with the last block or split line 2. */
  .zavod-session-card[data-links-layout="corner"] {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
  }

  .zavod-session-card[data-links-layout="corner"] .zavod-session-select-btn {
    display: grid;
    grid-area: 1 / 1 / 2 / -1;
    grid-template-columns: subgrid;
  }

  .zavod-session-card[data-links-layout="corner"] .zavod-session-select-btn > :not(:last-child) {
    grid-column: 1 / -1;
  }

  .zavod-session-card[data-links-layout="corner"] .zavod-card-preview.is-split {
    grid-column: 1 / -1;
    display: grid;
    grid-template-columns: subgrid;
    min-width: 0;
    -webkit-line-clamp: unset;
    line-clamp: unset;
    overflow: hidden;
  }

  .zavod-card-preview-l1 {
    grid-column: 1 / -1;
    display: block;
    min-width: 0;
    white-space: nowrap;
    overflow: hidden;
  }

  .zavod-card-preview-l2 {
    grid-column: 1 / 2;
    display: block;
    min-width: 0;
    min-height: 1.1875rem;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .zavod-session-card[data-links-layout="corner"] .zavod-card-links {
    grid-area: 1 / 2;
    place-self: end;
    margin: 0 0.5625rem 0.375rem 0.375rem;
    z-index: 2;
    display: inline-flex;
    align-items: center;
  }

  /* Footer layout (no preview, no snooze): full-width 1-line title + compact bottom links row. */
  .zavod-session-card[data-links-layout="footer"] {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
  }

  .zavod-session-card[data-links-layout="footer"] .zavod-session-select-btn {
    grid-area: 1 / 1;
    padding-bottom: 1.8125rem;
  }

  .zavod-session-card[data-links-layout="footer"][data-phone="true"] .zavod-session-select-btn {
    padding-bottom: 3rem;
  }

  .zavod-session-card[data-links-layout="footer"] .zavod-card-links {
    grid-area: 1 / 1;
    align-self: end;
    justify-self: stretch;
    display: flex;
    align-items: center;
    gap: 0.375rem;
    min-width: 0;
    margin: 0 0.375rem 0.25rem;
    z-index: 2;
    pointer-events: none;
  }

  .zavod-session-card[data-links-layout="footer"] .zavod-card-links > :global(*) {
    pointer-events: auto;
  }

  .zavod-session-card[data-links-layout="footer"] .zavod-card-link-btn {
    min-height: 1.375rem;
  }

  .zavod-session-card[data-links-layout="footer"] .zavod-card-crq-btn {
    margin-left: auto;
    flex: none;
  }

  .zavod-card-link-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.25rem;
    min-width: 1.625rem;
    min-height: 1.5625rem;
    padding: 0 0.25rem;
    border: 0;
    border-radius: 0.3125rem;
    background: transparent;
    color: #c0c4c7;
    text-decoration: none;
    cursor: pointer;
    --zavod-forge-badge-ring: #171817;
  }

  .zavod-card-task-chip {
    min-width: 0;
    max-width: 100%;
    justify-content: flex-start;
    gap: 0.3125rem;
    padding: 0 0.25rem;
    color: #b8bcb8;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-task-chip:hover {
    color: var(--chalk, #ecebe6);
  }

  .zavod-card-task-key {
    min-width: 0;
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
    font-size: 0.75rem;
    font-weight: 450;
    line-height: 1rem;
  }

  .zavod-card-link-btn:hover {
    background: rgba(255, 255, 255, 0.08);
  }

  .zavod-session-card[data-phone="true"] .zavod-card-link-btn {
    min-width: 44px;
    min-height: 44px;
  }

  .zavod-session-card[data-links-layout="footer"][data-phone="true"] .zavod-card-link-btn {
    min-height: 44px;
  }

  .zavod-session-card[data-phone="true"][data-links-layout="corner"] .zavod-session-select-btn > :last-child {
    min-height: 40px;
  }

  .zavod-card-link-btn.is-stale {
    filter: grayscale(1);
    opacity: 0.72;
  }

  .zavod-card-tooltip-crq-list {
    border-top: 1px solid #383a37;
    margin-top: 0.6875rem;
    padding-top: 0.375rem;
  }

  .zavod-card-tooltip-crq-unknown {
    border-top: 1px solid #383a37;
    margin-top: 0.375rem;
    padding-top: 0.4375rem;
    font-size: 0.75rem;
  }

  .zavod-card-tooltip-crq-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    min-height: 1.6875rem;
  }

  .zavod-card-action {
    position: absolute;
    display: flex;
    align-items: center;
    gap: 2px;
    transition: opacity 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-action-phone {
    top: 0.125rem;
    right: 0.125rem;
    opacity: 1;
    pointer-events: auto;
  }

  .zavod-card-action-desktop {
    top: 0.3125rem;
    right: 0.375rem;
    opacity: 0;
    pointer-events: none;
  }

  .zavod-card-schedule ~ .zavod-card-action-desktop {
    right: 2.1875rem;
  }

  .zavod-card-action-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border: 0;
    border-radius: 0.375rem;
    background: transparent;
    color: #c2c5c1;
    cursor: pointer;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-action-btn:hover:not(:disabled) {
    background: rgba(255, 255, 255, 0.12);
    color: #ffffff;
  }

  .zavod-card-action-btn-woken {
    color: #ffc658;
  }

  .zavod-card-action-btn-woken:hover:not(:disabled) {
    background: rgba(255, 198, 88, 0.14);
    color: #ffd57e;
  }

  .zavod-card-action-btn:disabled {
    opacity: 0.4;
    cursor: default;
  }

  /* Summary hover tooltip popover */
  .zavod-card-tooltip {
    pointer-events: auto;
    position: relative;
    z-index: var(--zavod-z-tooltip);
    width: 22.125rem;
    max-width: calc(100vw - 16px);
    max-height: min(22rem, calc(100dvh - 16px));
    overflow-y: auto;
    overscroll-behavior: contain;
    border: 1px solid #414340;
    border-radius: 0.6875rem;
    background: #202120;
    padding: 0.875rem 1rem;
    color: #e4e6e2;
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 0.8125rem;
    line-height: 1.45;
    box-shadow: 0 8px 26px rgba(0, 0, 0, 0.4);
    overflow-wrap: anywhere;
  }

  .zavod-card-tooltip-title {
    display: block;
    font-size: 0.9375rem;
    font-weight: 500;
    line-height: 1.36;
    color: #f3f4ef;
  }

  .zavod-card-tooltip-node {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem 0.5rem;
    margin-top: 0.5625rem;
    font-size: 0.8125rem;
    color: #c2c5c0;
  }

  .zavod-card-tooltip-sync {
    font-size: 0.75rem;
    color: #b0b4ae;
  }

  .zavod-card-tooltip-woken {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    margin-top: 0.5rem;
    font-size: 0.75rem;
    line-height: 1.35;
    color: #ffc658;
  }

  .zavod-card-tooltip-status {
    margin-left: auto;
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 0.375rem 0.5rem;
  }

  .zavod-card-tooltip-agents {
    display: inline-flex;
    align-items: center;
    gap: 0.4375rem;
    font-size: 0.75rem;
    white-space: nowrap;
    color: #a9dcb9;
  }

  .zavod-card-tooltip-age {
    font-size: 0.75rem;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    color: var(--zavod-text-muted);
  }

  .zavod-card-tooltip-bars {
    display: inline-flex;
    align-items: center;
    gap: 2px;
  }

  .zavod-card-tooltip-bars > span {
    width: 3px;
    height: 11px;
    border-radius: 1px;
    background: #63d798;
  }

  .zavod-card-tooltip-projects {
    display: flex;
    align-items: flex-start;
    gap: 0.4375rem;
    border-top: 1px solid #383a37;
    margin-top: 0.6875rem;
    padding-top: 0.5rem;
    max-height: 6em;
    overflow: auto;
    font-size: 0.8125rem;
    color: #e4e6e2;
  }

  .zavod-card-tooltip-answer {
    display: -webkit-box;
    -webkit-box-orient: vertical;
    -webkit-line-clamp: 6;
    line-clamp: 6;
    overflow: hidden;
    margin: 0.625rem 0 0;
    border-top: 1px solid #40423f;
    padding-top: 0.5625rem;
    white-space: pre-line;
    font-size: 0.75rem;
    line-height: 1.45;
    color: #e1e3de;
  }

  .zavod-card-tooltip-legacy {
    margin-top: 0.5rem;
    border-top: 1px solid #40423f;
    padding-top: 0.375rem;
    font-size: 0.75rem;
    color: #e2b376;
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-session-card,
    .zavod-card-meta-right,
    .zavod-card-pips,
    .zavod-card-status-age,
    .zavod-card-task-chip,
    .zavod-card-action,
    .zavod-card-action-btn {
      transition: none;
    }
  }

  .zavod-session-card:hover .zavod-card-action,
  .zavod-session-card:global(:has(:focus-visible)) .zavod-card-action,
  .zavod-card-action:focus-within {
    opacity: 1;
    pointer-events: auto;
  }

  .zavod-session-card:not([data-phone="true"]):hover .zavod-card-meta-row[data-action-count="2"],
  .zavod-session-card:not([data-phone="true"]):global(:has(:focus-visible)) .zavod-card-meta-row[data-action-count="2"],
  .zavod-session-card:not([data-phone="true"]):global(:has(.zavod-card-action:focus-within)) .zavod-card-meta-row[data-action-count="2"],
  .zavod-session-card:not([data-phone="true"])[data-snooze-menu-open="true"] .zavod-card-meta-row[data-action-count="2"],
  .zavod-session-card:not([data-phone="true"])[data-snooze-woken="true"] .zavod-card-meta-row[data-action-count="2"] {
    padding-right: 3.5rem;
  }

  .zavod-session-card:not([data-phone="true"]):hover .zavod-card-meta-row[data-action-count="1"],
  .zavod-session-card:not([data-phone="true"]):global(:has(:focus-visible)) .zavod-card-meta-row[data-action-count="1"],
  .zavod-session-card:not([data-phone="true"]):global(:has(.zavod-card-action:focus-within)) .zavod-card-meta-row[data-action-count="1"],
  .zavod-session-card:not([data-phone="true"])[data-snooze-menu-open="true"] .zavod-card-meta-row[data-action-count="1"],
  .zavod-session-card:not([data-phone="true"])[data-snooze-woken="true"] .zavod-card-meta-row[data-action-count="1"] {
    padding-right: 1.75rem;
  }

  .zavod-session-card:not([data-phone="true"]):hover .zavod-card-meta-row[data-action-count="0"],
  .zavod-session-card:not([data-phone="true"]):global(:has(:focus-visible)) .zavod-card-meta-row[data-action-count="0"],
  .zavod-session-card:not([data-phone="true"]):global(:has(.zavod-card-action:focus-within)) .zavod-card-meta-row[data-action-count="0"],
  .zavod-session-card:not([data-phone="true"])[data-snooze-menu-open="true"] .zavod-card-meta-row[data-action-count="0"],
  .zavod-session-card:not([data-phone="true"])[data-snooze-woken="true"] .zavod-card-meta-row[data-action-count="0"] {
    padding-right: 0;
  }

  /* Swap desktop activity pips and status age cleanly for transient top-right quick actions */
  @media (hover: hover) {
    .zavod-session-card:not([data-phone="true"]):hover .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-meta-right,
    .zavod-session-card:not([data-phone="true"]):global(:has(:focus-visible)) .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-meta-right,
    .zavod-session-card:not([data-phone="true"]):global(:has(.zavod-card-action:focus-within)) .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-meta-right,
    .zavod-session-card:not([data-phone="true"])[data-snooze-menu-open="true"] .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-meta-right,
    .zavod-session-card:not([data-phone="true"])[data-snooze-woken="true"] .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-meta-right,
    .zavod-session-card:not([data-phone="true"]):hover .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-pips,
    .zavod-session-card:not([data-phone="true"]):global(:has(:focus-visible)) .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-pips,
    .zavod-session-card:not([data-phone="true"]):global(:has(.zavod-card-action:focus-within)) .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-pips,
    .zavod-session-card:not([data-phone="true"])[data-snooze-menu-open="true"] .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-pips,
    .zavod-session-card:not([data-phone="true"])[data-snooze-woken="true"] .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-pips,
    .zavod-session-card:not([data-phone="true"]):hover .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-status-age,
    .zavod-session-card:not([data-phone="true"]):global(:has(:focus-visible)) .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-status-age,
    .zavod-session-card:not([data-phone="true"]):global(:has(.zavod-card-action:focus-within)) .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-status-age,
    .zavod-session-card:not([data-phone="true"])[data-snooze-menu-open="true"] .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-status-age,
    .zavod-session-card:not([data-phone="true"])[data-snooze-woken="true"] .zavod-card-meta-row:not([data-action-count="0"]) .zavod-card-status-age {
      max-width: 0;
      opacity: 0;
      overflow: hidden;
    }
  }

  @media (hover: none) {
    .zavod-card-action {
      opacity: 1;
      pointer-events: auto;
    }
    .zavod-session-card:not([data-phone="true"]) .zavod-card-meta-row[data-action-count="2"] {
      padding-right: 3.5rem;
    }
    .zavod-session-card:not([data-phone="true"]) .zavod-card-meta-row[data-action-count="1"] {
      padding-right: 1.75rem;
    }
    .zavod-session-card:not([data-phone="true"]) .zavod-card-meta-row[data-action-count="0"] {
      padding-right: 0;
    }
  }
</style>
