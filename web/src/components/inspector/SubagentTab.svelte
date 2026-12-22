<script lang="ts">
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import ArrowLeft from "lucide-svelte/icons/arrow-left";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronUp from "lucide-svelte/icons/chevron-up";
  import Search from "lucide-svelte/icons/search";
  import X from "lucide-svelte/icons/x";
  import { onDestroy, tick, untrack } from "svelte";
  import {
    SubagentSeriesThrottleMap,
    extractLatestRunningToolRef,
  } from "../../lib/activeToolSeries.js";
  import {
    collectChildOutcomes,
    resolveChildRunSummary,
    resolveUnavailableChildSummary,
    type ChildOutcomeState,
    type ChildRunSummary,
    type ChildVerdict,
  } from "../../lib/childVerdict.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import { computeConfirmedElapsedMs } from "../../lib/serverClock.js";
  import {
    reconcileActiveSearchMatch,
    searchSessionTurns,
  } from "../../lib/sessionSearch.js";
  import type { NodeInfo } from "../../gen/client.js";
  import type { ZavodApi } from "../../lib/api.js";
  import { isAddressedQuestionDialog } from "../../lib/dialogAnswers.js";
  import {
    hasVisibleDialogSurface,
    isDialogReadyForDecision,
  } from "../../lib/dialogReconciliation.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import { resolveClarificationTarget } from "../../lib/steerTarget.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import type { ReadingStateStore } from "../../stores/readingState.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import DialogsPanel from "../feed/DialogsPanel.svelte";
  import StreamFeed from "../feed/StreamFeed.svelte";
  import CrossfadeCaption from "../ui/CrossfadeCaption.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    session: SessionStore;
    subagentSession?: SessionStore;
    dialogStore?: DialogStore;
    composer?: ComposerStore;
    api?: ZavodApi;
    getNode?: (nodeId: string) => NodeInfo | undefined;
    isPhone?: boolean;
    readingState?: ReadingStateStore;
    active?: boolean;
    listOnly?: boolean;
    onSelectRun?: (streamId: string) => void;
  }

  let {
    session,
    subagentSession,
    dialogStore,
    composer,
    api,
    getNode,
    isPhone = false,
    readingState,
    active = true,
    listOnly = false,
    onSelectRun,
  }: Props = $props();

  let listScrollEl = $state<HTMLDivElement | null>(null);
  let savedListScrollTop = 0;
  let lastFocusedStreamId: string | null = null;

  const isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const childOutcomesMap = $derived(
    !active
      ? new Map()
      : session.childOutcomesMap ??
          collectChildOutcomes(
            session.childOutcomeEvents ?? session.events,
            session.activeSessionId ?? undefined,
          ),
  );

  const allRunSummaries = $derived.by<ChildRunSummary[]>(() => {
    if (!active) return [];
    const useCached = typeof session.resolveChildSummary === "function";
    return session.subagentStreams.map((stream) =>
      useCached
        ? session.resolveChildSummary(stream, isStale)
        : resolveChildRunSummary(stream, session.events, session.streams, {
            ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
            isStale,
            childOutcomes: childOutcomesMap,
          }),
    );
  });

  const activeRuns = $derived(
    allRunSummaries.filter((run) => run.isConfirmedActive),
  );

  const finishedRuns = $derived.by(() => {
    const list = allRunSummaries.filter((run) => !run.isConfirmedActive);
    return [...list].sort((a, b) => {
      const timeA = Date.parse(a.stream.finishedAt ?? a.stream.startedAt) || 0;
      const timeB = Date.parse(b.stream.finishedAt ?? b.stream.startedAt) || 0;
      return timeB - timeA;
    });
  });

  function countDuplicateLabels(runs: readonly ChildRunSummary[]): Record<string, number> {
    const counts: Record<string, number> = Object.create(null);
    for (const run of runs) {
      const label = run.stream.title?.trim();
      if (label) counts[label] = (counts[label] ?? 0) + 1;
    }
    return counts;
  }

  const activeLabelCounts = $derived(countDuplicateLabels(activeRuns));
  const finishedLabelCounts = $derived(countDuplicateLabels(finishedRuns));

  const requestedId = $derived(listOnly ? null : session.selectedSubagentStreamId);

  let nowMs = $state(Date.now());
  let displayedAgentActionLabels = $state<Record<string, string>>({});
  const agentActionThrottle = new SubagentSeriesThrottleMap({
    onChange: (labels) => {
      displayedAgentActionLabels = labels;
    },
  });

  onDestroy(() => {
    agentActionThrottle.destroy();
    if (subagentSession?.activeSessionId) {
      subagentSession.close();
    }
  });

  // Throttle running subagent active action captions to swap at most once every 5s,
  // pausing timers whenever detail or unavailable view hides the list.
  $effect(() => {
    const enabled = active && !isStale && !requestedId;
    const items = enabled
      ? activeRuns.map((run) => ({
          id: run.stream.id,
          tool: extractLatestRunningToolRef(run),
        }))
      : [];
    untrack(() => {
      agentActionThrottle.sync(items, enabled);
    });
  });

  $effect(() => {
    if (!active || isStale || Boolean(requestedId) || activeRuns.length === 0) return;
    nowMs = Date.now();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(timer);
  });

  function formatDurationMs(elapsedMs: number | null): string | null {
    if (elapsedMs === null || elapsedMs < 1000) return null;
    const totalSeconds = Math.floor(elapsedMs / 1000);
    const hours = Math.floor(totalSeconds / 3600);
    const minutes = Math.floor((totalSeconds % 3600) / 60);
    const seconds = totalSeconds % 60;
    if (hours > 0) return `${hours}h ${minutes}m`;
    if (minutes > 0) return `${minutes}m ${String(seconds).padStart(2, "0")}s`;
    return `${seconds}s`;
  }

  function formatRunningDuration(startedAt?: string): string | null {
    const elapsedMs = computeConfirmedElapsedMs(
      startedAt,
      nowMs,
      session.serverTimeOffsetMs,
    );
    return formatDurationMs(elapsedMs);
  }

  function formatFinishedDuration(startedAt?: string, finishedAt?: string): string | null {
    if (!startedAt || !finishedAt) return null;
    const startMs = Date.parse(startedAt);
    const endMs = Date.parse(finishedAt);
    if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) {
      return null;
    }
    return formatDurationMs(endMs - startMs);
  }

  // Never fall back to the first subagent when an explicit target is missing.
  const selectedRun = $derived<ChildRunSummary | null>(
    requestedId
      ? (allRunSummaries.find((r) => r.stream.id === requestedId) ?? null)
      : null,
  );

  const externalTarget = $derived.by<{ nodeId: string; sessionId: string } | null>(() => {
    if (!active || !selectedRun?.stream.targetSessionId) return null;
    const targetNodeId = selectedRun.stream.targetNodeId || session.activeNodeId || "";
    if (!targetNodeId) return null;
    return {
      nodeId: targetNodeId,
      sessionId: selectedRun.stream.targetSessionId,
    };
  });

  const isExternalLive = $derived(Boolean(externalTarget && subagentSession));

  // Subscribe/unsubscribe the dedicated external subagent SessionStore on demand.
  $effect(() => {
    const store = subagentSession;
    const target = externalTarget;
    if (!store) return;
    if (!target) {
      untrack(() => {
        if (store.activeSessionId) {
          store.close();
        }
      });
      return;
    }
    untrack(() => {
      if (
        store.activeNodeId !== target.nodeId ||
        store.activeSessionId !== target.sessionId
      ) {
        store.open(target.nodeId, target.sessionId);
      }
    });
  });

  const externalTargetNode = $derived(
    externalTarget && getNode ? getNode(externalTarget.nodeId) : undefined,
  );

  const externalSubagentCapabilities = $derived.by(() => {
    const harness = subagentSession?.session?.harness;
    if (!harness || !externalTargetNode) return undefined;
    return externalTargetNode.capabilities.find((c) => c.harness === harness);
  });

  let lastReconciledSubagentDialogSnapshot = { key: "", rev: -1 };
  $effect.pre(() => {
    const store = subagentSession;
    const dlgs = dialogStore;
    if (!store || !dlgs || !externalTarget) return;
    const nodeId = store.activeNodeId;
    const sessionId = store.activeSessionId;
    const subSess = store.session;
    if (!nodeId || !sessionId || !subSess || subSess.id !== sessionId) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const dialogs = store.dialogs;
    const dialogEvents = store.dialogEvents;
    const snapRev = store.snapshotRevision;
    const hasSnapshot = store.snapshotAddressKey === key && snapRev > 0;
    const isFreshSnapshot =
      hasSnapshot &&
      (lastReconciledSubagentDialogSnapshot.key !== key ||
        lastReconciledSubagentDialogSnapshot.rev !== snapRev);
    if (isFreshSnapshot) {
      lastReconciledSubagentDialogSnapshot = { key, rev: snapRev };
    }
    const snapshotReady = hasSnapshot && !store.resyncing;
    const dialogAnswerMode = externalSubagentCapabilities?.dialogAnswerMode;
    untrack(() => {
      dlgs.reconcileWithSession(
        nodeId,
        sessionId,
        dialogs,
        dialogEvents,
        isFreshSnapshot,
        snapshotReady,
        dialogAnswerMode,
      );
    });
  });

  const externalNodeOnline = $derived(
    externalTargetNode
      ? externalTargetNode.state === "online"
      : !(subagentSession?.isOfflineSnapshot ?? false),
  );

  const externalWriteDisabledReason = $derived(
    externalNodeOnline ? null : "Узел субагента сейчас не в сети",
  );

  const externalHasDialogSurface = $derived.by(() => {
    const store = subagentSession;
    const dlgs = dialogStore;
    if (!isExternalLive || !store || !dlgs) return false;
    const nodeId = store.activeNodeId;
    const sessionId = store.session?.id;
    if (!nodeId || !sessionId) return false;
    return hasVisibleDialogSurface({
      dialogs: store.dialogs,
      openDialogs: store.openDialogs,
      hasVisibleOperations: dlgs.hasVisibleOperations(nodeId, sessionId),
      getOperation: (requestId) => dlgs.getOperation(nodeId, sessionId, requestId),
      isNoticeDismissed: (requestId) =>
        dlgs.isNoticeDismissed(nodeId, sessionId, requestId),
    });
  });

  const externalReadyQuestions = $derived.by(() => {
    const store = subagentSession;
    const dlgs = dialogStore;
    if (!externalHasDialogSurface || !store || !dlgs) return [];
    const nodeId = store.activeNodeId;
    const sessionId = store.session?.id;
    if (!nodeId || !sessionId) return [];
    return store.dialogs.filter(
      (d) =>
        isAddressedQuestionDialog(d) &&
        isDialogReadyForDecision(d, dlgs.getOperation(nodeId, sessionId, d.requestId)),
    );
  });

  const externalDeferredWithQuestions = $derived.by(() => {
    const store = subagentSession;
    const dlgs = dialogStore;
    if (!store || !dlgs || externalReadyQuestions.length === 0) return false;
    const nodeId = store.activeNodeId;
    const sessionId = store.session?.id;
    if (!nodeId || !sessionId) return false;
    return dlgs.isDeferred(nodeId, sessionId);
  });

  const externalClarificationTarget = $derived(
    resolveClarificationTarget({
      session: subagentSession?.session ?? null,
      capabilities: externalSubagentCapabilities,
      restarting: subagentSession?.restarting ?? false,
      activeRootTurnId: subagentSession?.activeRootTurnId ?? null,
    }),
  );

  const externalAgySharedApi = $derived(
    api &&
      subagentSession?.session?.harness === "agy" &&
      externalTargetNode?.supportsAgySharedPermissions
      ? api
      : undefined,
  );

  const externalTurns = $derived(
    isExternalLive &&
      subagentSession &&
      externalTarget &&
      subagentSession.activeSessionId === externalTarget.sessionId
      ? subagentSession.rootTurns
      : [],
  );

  const unavailableSummary = $derived(
    active && requestedId && !selectedRun
      ? resolveUnavailableChildSummary(
          requestedId,
          session.childOutcomeEvents ?? session.events,
          session.activeSessionId ?? undefined,
          childOutcomesMap,
        )
      : null,
  );

  // Scoped search strictly within the selected subagent stream.
  let searchOpen = $state(false);
  let searchQuery = $state("");
  let searchActiveMatchKey = $state<string | null>(null);
  let searchActiveMatchIndex = $state(0);
  let searchJumpSeq = $state(0);
  let searchToggleBtnEl = $state<HTMLButtonElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);

  const selectedStreamId = $derived(
    active
      ? (selectedRun?.stream.id ?? null)
      : requestedId && session.subagentStreams.some((s) => s.id === requestedId)
        ? requestedId
        : null,
  );

  $effect(() => {
    void selectedStreamId;
    searchOpen = false;
    searchQuery = "";
    searchActiveMatchKey = null;
    searchActiveMatchIndex = 0;
  });

  const searchMatches = $derived(
    searchOpen && selectedRun && searchQuery
      ? searchSessionTurns(
          isExternalLive ? externalTurns : selectedRun.turns,
          searchQuery,
          { includeTools: true },
        )
      : [],
  );

  const reconciledSearchMatch = $derived(
    reconcileActiveSearchMatch(
      searchMatches,
      searchActiveMatchKey,
      searchActiveMatchIndex,
    ),
  );

  const searchCounterLabel = $derived(
    searchMatches.length > 0
      ? `${reconciledSearchMatch.index + 1} / ${searchMatches.length}`
      : "0 / 0",
  );

  let preSearchFocusEl: HTMLElement | null = null;

  export function openSearch(): boolean {
    if (!selectedRun) return false;
    if (!searchOpen && typeof document !== "undefined") {
      const active = document.activeElement;
      preSearchFocusEl = active instanceof HTMLElement ? active : null;
    }
    searchOpen = true;
    void tick().then(() => {
      if (searchInputEl?.isConnected) {
        restoreFocusWithoutTooltip(searchInputEl);
        searchInputEl.select();
      }
    });
    return true;
  }

  export function isSearchOpen(): boolean {
    return searchOpen;
  }

  export function closeSearch(restoreFocus = true): void {
    const target = preSearchFocusEl;
    preSearchFocusEl = null;
    searchOpen = false;
    searchQuery = "";
    searchActiveMatchKey = null;
    searchActiveMatchIndex = 0;
    if (restoreFocus) {
      void tick().then(() => {
        if (target && target.isConnected && target !== document.body) {
          restoreFocusWithoutTooltip(target);
        } else {
          restoreFocusWithoutTooltip(searchToggleBtnEl);
        }
      });
    }
  }

  function toggleSearch(): void {
    if (searchOpen) {
      closeSearch(true);
    } else {
      void openSearch();
    }
  }

  function stepSearchMatch(delta: number): void {
    if (searchMatches.length === 0) return;
    const base = reconciledSearchMatch.index >= 0 ? reconciledSearchMatch.index : 0;
    const nextIdx = (base + delta + searchMatches.length) % searchMatches.length;
    searchActiveMatchIndex = nextIdx;
    searchActiveMatchKey = searchMatches[nextIdx]?.key ?? null;
    searchJumpSeq += 1;
  }

  function handleSearchKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      closeSearch(true);
      return;
    }
    if (event.key === "Enter") {
      event.preventDefault();
      if (searchMatches.length > 0) {
        stepSearchMatch(event.shiftKey ? -1 : 1);
      }
    }
  }

  function openRun(streamId: string): void {
    if (listScrollEl) {
      savedListScrollTop = listScrollEl.scrollTop;
    }
    lastFocusedStreamId = streamId;
    if (onSelectRun) {
      onSelectRun(streamId);
      return;
    }
    session.selectSubagent(streamId);
  }

  async function returnToList(): Promise<void> {
    const focusId = session.selectedSubagentStreamId ?? lastFocusedStreamId;
    session.selectSubagent(null);
    await tick();
    if (listScrollEl) {
      listScrollEl.scrollTop = savedListScrollTop;
    }
    if (focusId && listScrollEl) {
      const btn = listScrollEl.querySelector<HTMLButtonElement>(
        `[data-agent-row-id="${CSS.escape(focusId)}"]`,
      );
      btn?.focus();
    }
  }

  function outcomeTone(
    state: ChildOutcomeState,
    verdict: ChildVerdict | null,
  ): "running" | "online" | "warning" | "danger" | "uncertain" | "neutral" {
    if (verdict === "PASS") return "online";
    if (verdict === "FAIL") return "danger";
    switch (state) {
      case "running":
        return "running";
      case "completed":
        return "neutral";
      case "failed":
        return "danger";
      case "interrupted":
      case "partial":
      case "unavailable":
        return "warning";
      case "uncertain":
      case "observed":
        return "uncertain";
    }
  }

  function outcomeBadgeText(
    label: string,
    verdict: ChildVerdict | null,
  ): string {
    if (verdict) return verdict;
    return label;
  }

  function compactTurnOutcomeLabel(
    state: ChildOutcomeState,
    label: string,
    verdict: ChildVerdict | null,
  ): string {
    if (verdict) return verdict;
    switch (state) {
      case "running":
        return "в работе";
      case "completed":
        return "готов";
      case "observed":
        return "итог";
      case "failed":
        return "ошибка";
      case "interrupted":
        return "прерван";
      case "partial":
        return "частично";
      case "uncertain":
        return "неясно";
      case "unavailable":
        return "недоступен";
      default:
        return label;
    }
  }
</script>

<div
  class="zavod-agents-root flex h-full flex-col overflow-hidden {listOnly ? 'is-list-only' : ''}"
  data-testid="agents-tab"
>
  {#if unavailableSummary}
    {@const unavailTone = outcomeTone(unavailableSummary.state, unavailableSummary.verdict)}
    <!-- Explicit requested target is missing/unavailable: show known outcome + explanation, never auto-fallback -->
    <div
      data-testid="subagent-unavailable"
      data-requested-stream-id={unavailableSummary.requestedStreamId}
      class="zavod-rl-upper flex flex-1 flex-col overflow-y-auto text-xs"
    >
      <div class="zavod-rl-sec space-y-2.5">
        <div class="flex items-center justify-between gap-2">
          <button
            type="button"
            data-testid="subagent-back-btn"
            onclick={() => void returnToList()}
            class="zavod-plain-k inline-flex items-center gap-1 rounded-sm px-1.5 py-1 text-xs text-text-secondary"
          >
            <ArrowLeft class="h-3.5 w-3.5" />
            Все запуски
          </button>
          <span
            data-testid="subagent-unavailable-badge"
            class="zavod-outcome-k"
            data-tone={unavailTone}
          >
            {outcomeBadgeText(unavailableSummary.label, unavailableSummary.verdict)}
          </span>
        </div>

        <div class="rounded-lg border border-status-warning/35 bg-status-warning-soft p-2.5 space-y-1.5">
          <div class="flex items-start gap-2 text-status-warning">
            <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <div class="min-w-0 space-y-1">
              <p class="font-medium">
                Запуск <code class="font-mono">{unavailableSummary.requestedStreamId}</code> недоступен
              </p>
              <p class="text-[0.6875rem] opacity-90">{unavailableSummary.reason}</p>
            </div>
          </div>
        </div>

        {#if unavailableSummary.verdictDetail}
          <div class="text-xs leading-[1.125rem] font-[550] text-text-primary">
            {unavailableSummary.verdictDetail}
          </div>
        {/if}
      </div>

      {#if unavailableSummary.fullReport}
        <div class="zavod-rl-sec space-y-1.5">
          <div class="zavod-rl-sec-title">Известный итог</div>
          <pre
            data-testid="subagent-unavailable-report"
            class="whitespace-pre-wrap break-words font-sans text-xs leading-[1.125rem] text-text-primary"
          >{unavailableSummary.fullReport}</pre>
        </div>
      {/if}
    </div>
  {:else if selectedRun}
    {@const latest = selectedRun.latestOutcome}
    {@const latestTone = outcomeTone(latest.state, latest.verdict)}
    <div class="flex shrink-0 flex-col gap-1.5 border-b border-border-subtle bg-bg-panel px-[0.9375rem] pb-2.5 pt-1 text-xs">
      <div class="flex items-center justify-between gap-2">
        <button
          type="button"
          data-testid="subagent-back-btn"
          onclick={() => void returnToList()}
          class="zavod-plain-k -ml-1.5 inline-flex shrink-0 items-center gap-1 rounded-sm px-1.5 py-0.5 text-xs text-text-secondary"
        >
          <ArrowLeft class="h-3 w-3" />
          Все запуски
        </button>

        <div class="flex items-center gap-1.5">
          {#if selectedRun.stream.status === "running" && selectedRun.stream.hasPendingDialog}
            <span
              data-testid="subagent-selected-pending-dialog"
              class="zavod-outcome-k"
              data-tone="warning"
            >
              ждёт подтверждения
            </span>
          {:else}
            <span
              data-testid="subagent-selected-verdict"
              class="zavod-outcome-k"
              data-tone={latestTone}
            >
              {outcomeBadgeText(latest.label, latest.verdict)}
            </span>
          {/if}

          <button
            bind:this={searchToggleBtnEl}
            type="button"
            data-testid="subagent-search-toggle"
            aria-label="Найти у исполнителя"
            aria-expanded={searchOpen}
            aria-pressed={searchOpen}
            onclick={toggleSearch}
            class="find-open inline-flex shrink-0 items-center justify-center rounded-md border-0 bg-transparent text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {searchOpen
              ? 'bg-status-running-soft text-status-running-text'
              : ''}"
          >
            <Search class="h-4 w-4" />
          </button>
        </div>
      </div>

      <div class="min-w-0 space-y-1">
        <Tooltip text={selectedRun.stream.title || selectedRun.shortId} placement="bottom" class="block min-w-0">
          <div class="truncate text-sm leading-[1.25rem] font-medium text-text-primary">
            {selectedRun.stream.title || selectedRun.shortId}
          </div>
        </Tooltip>
        <div class="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[0.6875rem] leading-[1rem] text-text-muted">
          <Tooltip text={selectedRun.stream.harness} placement="bottom">
            <span
              aria-label={selectedRun.stream.harness}
              class="inline-flex items-center text-text-secondary"
            >
              <ExecutorIcon harness={selectedRun.stream.harness} size={13} />
            </span>
          </Tooltip>
          <Tooltip text={selectedRun.stream.id} placement="bottom">
            <span class="font-mono text-text-muted">{selectedRun.shortId}</span>
          </Tooltip>
          {#if selectedRun.stream.modelId}
            <span aria-hidden="true" class="text-text-faint">·</span>
            <span class="truncate font-mono text-text-muted">{selectedRun.stream.modelId}</span>
          {/if}
          {#if selectedRun.parentLabel && selectedRun.parentLabel !== "основной поток"}
            <span aria-hidden="true" class="text-text-faint">·</span>
            <span class="truncate">от {selectedRun.parentLabel}</span>
          {/if}
        </div>
      </div>

      {#if latest.verdictDetail || latest.reason}
        <div class="text-xs leading-[1.125rem] text-text-secondary break-words">
          {latest.verdictDetail ?? latest.reason}
        </div>
      {/if}

      {#if selectedRun.turnOutcomes.length > 1}
        <div
          data-testid="subagent-multiturn-outcomes"
          class="flex flex-wrap items-center gap-x-2 gap-y-1 pt-0.5 text-[0.6875rem] leading-[1rem] text-text-muted"
        >
          {#each selectedRun.turnOutcomes as turnOut (turnOut.turnId)}
            <Tooltip
              text={`Ход ${turnOut.turnIndex + 1}: ${outcomeBadgeText(turnOut.label, turnOut.verdict)}`}
              placement="top"
            >
              <span
                data-testid="subagent-turn-outcome-{turnOut.turnIndex}"
                class="zavod-turn-pill"
                data-tone={outcomeTone(turnOut.state, turnOut.verdict)}
              >
                <span class="zavod-turn-dot" aria-hidden="true"></span>
                <span>Ход {turnOut.turnIndex + 1}: {compactTurnOutcomeLabel(
                  turnOut.state,
                  turnOut.label,
                  turnOut.verdict,
                )}</span>
              </span>
            </Tooltip>
          {/each}
        </div>
      {/if}
    </div>

    {#if searchOpen}
      <div
        data-testid="subagent-search-bar"
        role="search"
        aria-label="Поиск у исполнителя"
        class="zavod-subagent-find shrink-0"
      >
        <Search class="h-3.5 w-3.5 shrink-0 text-text-muted" />
        <input
          bind:this={searchInputEl}
          type="search"
          data-testid="subagent-search-input"
          placeholder="У исполнителя"
          aria-label="У исполнителя"
          value={searchQuery}
          oninput={(event) => {
            searchQuery = event.currentTarget.value;
            searchActiveMatchIndex = 0;
            searchActiveMatchKey = null;
            searchJumpSeq += 1;
          }}
          onkeydown={handleSearchKeydown}
          class="zavod-subagent-find-input min-w-0 flex-1 border-0 bg-transparent px-1 py-1 text-[0.8125rem] leading-[1.125rem] text-text-primary caret-status-running placeholder:text-text-muted focus:outline-none"
        />
        <span
          data-testid="subagent-search-counter"
          aria-live="polite"
          class="shrink-0 whitespace-nowrap px-1 text-xs text-text-secondary tabular-nums"
        >
          {searchCounterLabel}
        </span>
        <button
          type="button"
          data-testid="subagent-search-prev-btn"
          aria-label="Предыдущее совпадение"
          disabled={searchMatches.length === 0}
          onclick={() => stepSearchMatch(-1)}
          class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border-0 bg-transparent text-text-secondary transition-colors hover:bg-bg-hover disabled:cursor-default disabled:opacity-[0.34] cursor-pointer"
        >
          <ChevronUp class="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          data-testid="subagent-search-next-btn"
          aria-label="Следующее совпадение"
          disabled={searchMatches.length === 0}
          onclick={() => stepSearchMatch(1)}
          class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border-0 bg-transparent text-text-secondary transition-colors hover:bg-bg-hover disabled:cursor-default disabled:opacity-[0.34] cursor-pointer"
        >
          <ChevronDown class="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          data-testid="subagent-search-close-btn"
          aria-label="Закрыть поиск у исполнителя"
          onclick={() => closeSearch(true)}
          class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border-0 bg-transparent text-text-secondary transition-colors hover:bg-bg-hover cursor-pointer"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    {/if}

    {#if !isExternalLive && selectedRun.turns.length === 0 && latest.fullReport}
      <div class="border-b border-border-subtle bg-bg-panel px-[0.9375rem] py-2.5 text-xs">
        <div class="zavod-rl-sec mb-0 space-y-1.5">
          <div class="zavod-rl-sec-title">Отчёт запуска</div>
          <pre
            data-testid="subagent-owner-report"
            class="whitespace-pre-wrap break-words font-sans text-xs leading-[1.125rem] text-text-primary"
          >{latest.fullReport}</pre>
        </div>
      </div>
    {/if}

    {#if isExternalLive && subagentSession && externalTarget}
      <div class="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div class="min-h-0 flex-1 overflow-hidden" style="--zavod-float-shift: 0px;">
          <StreamFeed
            nodeId={subagentSession.activeNodeId}
            sessionId={subagentSession.activeSessionId}
            nodeEpoch={subagentSession.activeNodeId && subagentSession.activeSessionId
              ? subagentSession.getCursor(
                  subagentSession.activeNodeId,
                  subagentSession.activeSessionId,
                )?.nodeEpoch ?? null
              : null}
            loading={subagentSession.loading}
            resyncing={subagentSession.resyncing}
            isOffline={!externalNodeOnline}
            serverTimeOffsetMs={subagentSession.serverTimeOffsetMs}
            {readingState}
            streamId={subagentSession.rootStream?.id ?? ""}
            projectedTurns={externalTurns}
            events={subagentSession.rootRelevantEvents}
            handoffEvents={subagentSession.handoffEvents}
            getStreamEvents={(id) => subagentSession.getStreamRelevantEvents(id)}
            streams={subagentSession.streams}
            sessionStatus={subagentSession.session?.status}
            searchQuery={searchOpen ? searchQuery : ""}
            activeSearchMatch={searchOpen ? reconciledSearchMatch.match : null}
            {searchJumpSeq}
            compact={true}
            toolDetailsLoader={subagentSession.toolDetailsLoader}
          />
        </div>

        {#if externalDeferredWithQuestions && dialogStore && subagentSession.activeNodeId && subagentSession.session}
          <div class="shrink-0 border-t border-border-subtle bg-bg-panel px-3 py-2">
            <button
              type="button"
              data-testid="subagent-restore-deferred-question"
              onclick={() => {
                if (subagentSession.activeNodeId && subagentSession.session) {
                  dialogStore.setDeferred(
                    subagentSession.activeNodeId,
                    subagentSession.session.id,
                    false,
                  );
                }
              }}
              class="w-full cursor-pointer rounded-md border border-status-warning-border bg-status-warning-soft px-2.5 py-1.5 text-center text-xs font-medium text-status-warning-text transition-colors hover:bg-status-warning/22"
            >
              Показать отложенный вопрос
            </button>
          </div>
        {/if}

        {#if externalHasDialogSurface && dialogStore && composer && subagentSession.activeNodeId && subagentSession.session}
          <div
            data-testid="subagent-dialogs-region"
            class="shrink-0 max-h-[55%] overflow-y-auto overscroll-contain border-t border-border-subtle bg-bg-panel py-2"
            style="--zavod-col-gutter: 12px; --zavod-scrollbar-reserve: 0px; --zavod-float-right-extra: 0px;"
          >
            <DialogsPanel
              nodeId={subagentSession.activeNodeId}
              sessionId={subagentSession.session.id}
              agySharedApi={externalAgySharedApi}
              dialogs={subagentSession.openDialogs}
              allDialogs={subagentSession.dialogs}
              readyQuestions={externalReadyQuestions}
              messageInput={null}
              {composer}
              {dialogStore}
              nodeOnline={externalNodeOnline}
              writeDisabledReason={externalWriteDisabledReason}
              clarificationTarget={externalClarificationTarget}
              {isPhone}
              focusGeneration={subagentSession.openGeneration}
            />
          </div>
        {/if}
      </div>
    {:else}
      <div class="min-h-0 flex-1 overflow-hidden" style="--zavod-float-shift: 0px;">
        <StreamFeed
          nodeId={session.activeNodeId}
          sessionId={session.activeSessionId}
          nodeEpoch={session.activeNodeId && session.activeSessionId
            ? session.getCursor(session.activeNodeId, session.activeSessionId)?.nodeEpoch ?? null
            : null}
          loading={session.loading}
          resyncing={session.resyncing}
          isOffline={isStale}
          serverTimeOffsetMs={session.serverTimeOffsetMs}
          ancestorStreamIds={new Set([selectedRun.stream.id])}
          {readingState}
          streamId={selectedRun.stream.id}
          projectedTurns={selectedRun.turns}
          toolDetailsLoader={session.toolDetailsLoader}
          events={typeof session.getStreamRelevantEvents === "function"
            ? session.getStreamRelevantEvents(selectedRun.stream.id)
            : session.events}
          getStreamEvents={typeof session.getStreamRelevantEvents === "function"
            ? (id) => session.getStreamRelevantEvents(id)
            : undefined}
          streams={session.streams}
          searchQuery={searchOpen ? searchQuery : ""}
          activeSearchMatch={searchOpen ? reconciledSearchMatch.match : null}
          {searchJumpSeq}
          compact={true}
          onInspectSubagent={(id) => openRun(id)}
        />
      </div>
    {/if}
  {:else if allRunSummaries.length === 0}
    <div class="zavod-rl-upper pt-1">
      <p class="text-xs leading-[1.125rem] text-text-secondary">Нет запусков</p>
    </div>
  {:else}
    <div
      bind:this={listScrollEl}
      data-testid="agents-list"
      class="zavod-rl-upper flex-1 overflow-y-auto overflow-x-hidden"
    >
      {#if activeRuns.length > 0}
        <section data-testid="agents-active-group" class="zavod-rl-sec">
          <div class="zavod-rl-sec-head">
            <div class="flex items-center gap-2">
              <span class="zavod-rl-sec-title">Активные агенты</span>
              <span class="text-xs tabular-nums text-text-secondary">{activeRuns.length}</span>
            </div>
          </div>
          <div>
            {#each activeRuns as run (run.stream.id)}
              {@const taskSnippet = run.turns[0]?.userMessages[0]?.text?.trim()}
              {@const duration = formatRunningDuration(run.stream.startedAt)}
              {@const isDup = Boolean(run.stream.title?.trim() && (activeLabelCounts[run.stream.title.trim()] ?? 0) > 1)}
              <button
                type="button"
                data-testid="agent-row"
                data-agent-row-id={run.stream.id}
                data-stream-id={run.stream.id}
                onclick={() => openRun(run.stream.id)}
                class="zavod-who-k zavod-plain-k"
              >
                <div class="flex items-baseline justify-between gap-2">
                  <Tooltip text={run.stream.id} placement="top" class="min-w-0 flex-1">
                    <span class="flex min-w-0 items-baseline gap-1.5">
                      <strong class="truncate font-semibold text-text-primary">
                        {run.stream.title || run.shortId}
                      </strong>
                      <code class={isDup ? "zavod-id-dup" : "zavod-id-code"}>
                        {run.shortId}
                      </code>
                    </span>
                  </Tooltip>
                  {#if run.stream.hasPendingDialog}
                    <span
                      data-testid="agent-row-pending-dialog"
                      class="zavod-outcome-k shrink-0"
                      data-tone="warning"
                    >
                      ждёт подтверждения
                    </span>
                  {:else if duration}
                    <span class="shrink-0 text-xs tabular-nums text-text-secondary">
                      {duration}
                    </span>
                  {/if}
                </div>
                {#if run.parentLabel && run.parentLabel !== "основной поток"}
                  <div class="zavod-sub-k truncate">
                    родитель: {run.parentLabel}
                  </div>
                {/if}
                {#if taskSnippet}
                  <p class="mt-0.5 line-clamp-2 text-xs leading-[1.0625rem] text-text-secondary">
                    {taskSnippet}
                  </p>
                {/if}
                {#if displayedAgentActionLabels[run.stream.id]}
                  <CrossfadeCaption
                    text={displayedAgentActionLabels[run.stream.id]}
                    testId="subagent-running-action"
                    class="mt-0.5 font-mono text-xs leading-[1.125rem] text-status-running-text"
                  />
                {/if}
              </button>
            {/each}
          </div>
        </section>
      {/if}

      {#if finishedRuns.length > 0}
        <section data-testid="agents-finished-group" class="zavod-rl-sec">
          <div class="zavod-rl-sec-head">
            <div class="flex items-center gap-2">
              <span class="zavod-rl-sec-title">Завершённые агенты</span>
              <span class="text-xs tabular-nums text-text-secondary">{finishedRuns.length}</span>
            </div>
          </div>
          <div>
            {#each finishedRuns as run (run.stream.id)}
              {@const outcome = run.latestOutcome}
              {@const tone = outcomeTone(outcome.state, outcome.verdict)}
              {@const duration = formatFinishedDuration(run.stream.startedAt, run.stream.finishedAt)}
              {@const isDup = Boolean(run.stream.title?.trim() && (finishedLabelCounts[run.stream.title.trim()] ?? 0) > 1)}
              <button
                type="button"
                data-testid="agent-row"
                data-agent-row-id={run.stream.id}
                data-stream-id={run.stream.id}
                onclick={() => openRun(run.stream.id)}
                class="zavod-who-k zavod-plain-k"
              >
                <div class="flex items-center justify-between gap-2">
                  <strong class="min-w-0 flex-1 truncate font-semibold text-text-primary">
                    {run.stream.title || run.shortId}
                  </strong>
                  {#if outcome.state !== "observed" || outcome.verdict !== null}
                    <Tooltip text={outcome.label} placement="left">
                      <span
                        data-testid="agent-row-outcome"
                        data-outcome-label={outcome.label}
                        class="zavod-outcome-k shrink-0"
                        data-tone={tone}
                      >
                        {outcomeBadgeText(outcome.shortLabel, outcome.verdict)}
                      </span>
                    </Tooltip>
                  {/if}
                </div>
                <div class="mt-0.5 flex min-w-0 items-center gap-1.5 text-[0.6875rem] leading-[1rem] text-text-muted">
                  <Tooltip text={run.stream.id} placement="top">
                    <code class={isDup ? "zavod-id-dup" : "zavod-id-code"}>
                      {run.shortId}
                    </code>
                  </Tooltip>
                  {#if duration}
                    <span aria-hidden="true" class="text-text-faint">·</span>
                    <span class="shrink-0 tabular-nums text-text-muted">
                      {duration}
                    </span>
                  {/if}
                  {#if run.parentLabel && run.parentLabel !== "основной поток"}
                    <span aria-hidden="true" class="text-text-faint">·</span>
                    <span class="min-w-0 truncate">
                      родитель: {run.parentLabel}
                    </span>
                  {/if}
                </div>
                {#if outcome.snippet || outcome.reason}
                  <p class="zavod-sub-k mt-1 line-clamp-2">
                    {outcome.verdictDetail ?? outcome.snippet ?? outcome.reason}
                  </p>
                {/if}
              </button>
            {/each}
          </div>
        </section>
      {/if}
    </div>
  {/if}
</div>

<style>
  .zavod-rl-upper {
    padding: 0 0.9375rem 1.25rem;
    overflow-anchor: none;
  }

  .zavod-agents-root.is-list-only .zavod-rl-upper {
    padding: 0.5rem 0.625rem 0.625rem;
  }

  .zavod-agents-root.is-list-only .zavod-rl-sec {
    background: rgba(240, 236, 224, 0.03);
    border: 1px solid rgba(240, 236, 224, 0.06);
  }

  .zavod-rl-sec {
    background: var(--zavod-bg-surface);
    border: 0;
    border-radius: var(--zavod-radius-lg);
    padding: 0.75rem 0.5625rem;
    margin: 0 0 0.625rem;
  }

  .zavod-rl-sec:last-child {
    margin-bottom: 0;
  }

  .zavod-rl-sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    min-height: 1.5rem;
    margin: 0 0 0.5625rem;
  }

  .zavod-rl-sec-title {
    font-family: var(--font-sans);
    font-size: 0.8125rem;
    line-height: 1.21875rem;
    font-weight: 600;
    color: var(--zavod-text-primary);
  }

  .zavod-plain-k {
    border: 0;
    background: transparent;
    cursor: pointer;
    text-align: left;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-plain-k:hover {
    color: var(--zavod-text-primary);
    background: var(--zavod-bg-hover);
  }

  .zavod-agents-root button:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .zavod-who-k {
    display: block;
    width: 100%;
    padding: 0.375rem 0;
    font-size: 0.8125rem;
    border-radius: 0.25rem;
  }

  .zavod-who-k + .zavod-who-k {
    border-top: 1px solid var(--zavod-border-subtle);
    border-top-left-radius: 0;
    border-top-right-radius: 0;
  }

  .zavod-sub-k {
    display: block;
    margin: 2px 0 0;
    font-size: 0.75rem;
    line-height: 1.0625rem;
    color: var(--zavod-text-secondary);
    overflow-wrap: anywhere;
  }

  .zavod-id-code {
    flex: none;
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    line-height: 1rem;
    color: var(--zavod-text-muted);
  }

  .zavod-id-dup {
    flex: none;
    border-radius: 3px;
    background: var(--zavod-border-default);
    padding: 0 0.3125rem;
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    line-height: 1rem;
    color: var(--zavod-text-primary);
  }

  .zavod-outcome-k {
    display: inline-flex;
    align-items: center;
    border-radius: 0.25rem;
    padding: 1px 0.375rem;
    font-size: 0.6875rem;
    line-height: 1rem;
    font-weight: 600;
    white-space: nowrap;
  }

  .zavod-outcome-k[data-tone="running"] {
    background: var(--zavod-status-running-soft);
    color: var(--zavod-status-running-text);
  }

  .zavod-outcome-k[data-tone="online"] {
    background: var(--zavod-status-running-soft);
    color: var(--zavod-status-running-text);
  }

  .zavod-outcome-k[data-tone="danger"] {
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger-text);
  }

  .zavod-outcome-k[data-tone="warning"] {
    background: var(--zavod-status-warning-soft);
    color: var(--zavod-status-warning-text);
  }

  .zavod-outcome-k[data-tone="uncertain"] {
    background: var(--zavod-status-uncertain-soft);
    color: var(--zavod-status-uncertain-text);
  }

  .zavod-outcome-k[data-tone="neutral"] {
    background: var(--zavod-border-subtle);
    color: var(--zavod-text-secondary);
  }

  .zavod-turn-pill {
    display: inline-flex;
    align-items: center;
    gap: 0.3125rem;
    color: var(--zavod-text-muted);
    white-space: nowrap;
  }

  .zavod-turn-dot {
    width: 0.375rem;
    height: 0.375rem;
    border-radius: 9999px;
    background: var(--zavod-text-faint);
    flex: none;
  }

  .zavod-turn-pill[data-tone="running"] .zavod-turn-dot,
  .zavod-turn-pill[data-tone="online"] .zavod-turn-dot {
    background: var(--zavod-status-running);
  }

  .zavod-turn-pill[data-tone="danger"] .zavod-turn-dot {
    background: var(--zavod-status-danger);
  }

  .zavod-turn-pill[data-tone="warning"] .zavod-turn-dot {
    background: var(--zavod-status-warning);
  }

  .zavod-turn-pill[data-tone="uncertain"] .zavod-turn-dot {
    background: var(--zavod-status-uncertain);
  }

  .find-open {
    width: 2rem;
    height: 2rem;
  }

  .zavod-subagent-find {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    background: var(--zavod-bg-panel);
    border-bottom: 1px solid var(--zavod-border-subtle);
    padding: 0.25rem 0.9375rem;
    transition: border-color 120ms ease;
  }

  .zavod-subagent-find:focus-within {
    border-bottom-color: color-mix(in srgb, var(--zavod-focus-ring) 55%, transparent);
  }

  .zavod-subagent-find-input::-webkit-search-cancel-button {
    -webkit-appearance: none;
  }

  @media (pointer: coarse) {
    .zavod-agents-root button {
      min-height: 44px;
    }
  }
</style>
