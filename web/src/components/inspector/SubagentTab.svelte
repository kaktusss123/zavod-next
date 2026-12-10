<script lang="ts">
  import {
    AlertTriangle,
    ArrowLeft,
    ChevronDown,
    ChevronUp,
    Search,
    X,
  } from "lucide-svelte";
  import { onDestroy, tick, untrack } from "svelte";
  import {
    ACTIVE_SERIES_HOLD_MS,
    ActiveSeriesLabelTracker,
    type ActiveSeriesToolRef,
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
  import type { ReadingStateStore } from "../../stores/readingState.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import StreamFeed from "../feed/StreamFeed.svelte";
  import Badge from "../ui/Badge.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    session: SessionStore;
    readingState?: ReadingStateStore;
  }

  let { session, readingState }: Props = $props();

  let listScrollEl = $state<HTMLDivElement | null>(null);
  let savedListScrollTop = 0;
  let lastFocusedStreamId: string | null = null;

  const isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const childOutcomesMap = $derived(
    collectChildOutcomes(session.events, session.activeSessionId ?? undefined),
  );

  const allRunSummaries = $derived.by<ChildRunSummary[]>(() => {
    return session.subagentStreams.map((stream) =>
      resolveChildRunSummary(stream, session.events, session.streams, {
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

  let nowMs = $state(Date.now());
  const agentActionTrackers: Record<string, ActiveSeriesLabelTracker> =
    Object.create(null);
  const agentActionTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  let displayedAgentActionLabels = $state<Record<string, string>>({});

  function extractLatestRunningToolRef(
    run: ChildRunSummary,
  ): ActiveSeriesToolRef | null {
    if (!run.isConfirmedActive || !run.activeActionLabel) return null;
    const lastTurn = run.turns[run.turns.length - 1];
    if (lastTurn) {
      for (let i = lastTurn.actions.length - 1; i >= 0; i -= 1) {
        const act = lastTurn.actions[i]!;
        if (act.kind === "tool_call" && act.status === "running") {
          return {
            id: act.id,
            label: run.activeActionLabel,
            ...(act.startedAt ? { startedAt: act.startedAt } : {}),
          };
        }
      }
    }
    return { id: run.activeActionLabel, label: run.activeActionLabel };
  }

  function clearAgentActionTimer(streamId: string): void {
    const existing = agentActionTimers[streamId];
    if (existing !== undefined) {
      clearTimeout(existing);
      delete agentActionTimers[streamId];
    }
  }

  function clearAllAgentActionTrackers(): void {
    for (const id of Object.keys(agentActionTimers)) {
      clearTimeout(agentActionTimers[id]);
      delete agentActionTimers[id];
    }
    for (const id of Object.keys(agentActionTrackers)) {
      agentActionTrackers[id]?.reset();
      delete agentActionTrackers[id];
    }
  }

  onDestroy(() => {
    clearAllAgentActionTrackers();
  });

  // Throttle running subagent active action captions to swap at most once every 5s.
  $effect(() => {
    const runs = activeRuns;
    const stale = isStale;
    if (stale || runs.length === 0) {
      untrack(() => {
        clearAllAgentActionTrackers();
        displayedAgentActionLabels = {};
      });
      return;
    }

    untrack(() => {
      const now = Date.now();
      const activeIds: Record<string, true> = Object.create(null);
      const nextLabels: Record<string, string> = {};

      for (const run of runs) {
        const id = run.stream.id;
        activeIds[id] = true;
        const latest = extractLatestRunningToolRef(run);
        if (!latest) {
          clearAgentActionTimer(id);
          agentActionTrackers[id]?.reset();
          delete agentActionTrackers[id];
          continue;
        }
        let tracker = agentActionTrackers[id];
        if (!tracker) {
          tracker = new ActiveSeriesLabelTracker(ACTIVE_SERIES_HOLD_MS);
          agentActionTrackers[id] = tracker;
        }
        const res = tracker.sync(latest, now);
        if (res.tool) {
          nextLabels[id] = res.tool.label;
        }
        clearAgentActionTimer(id);
        if (res.pendingNext && res.nextSwitchAtMs !== null) {
          const delay = Math.max(0, res.nextSwitchAtMs - now);
          agentActionTimers[id] = setTimeout(() => {
            delete agentActionTimers[id];
            if (isStale) return;
            const currentRun = activeRuns.find((r) => r.stream.id === id);
            const currentTracker = agentActionTrackers[id];
            if (!currentRun || !currentTracker) return;
            const currentRef = extractLatestRunningToolRef(currentRun);
            const switched = currentTracker.sync(currentRef, Date.now());
            const updated = { ...displayedAgentActionLabels };
            if (switched.tool) {
              updated[id] = switched.tool.label;
            } else {
              delete updated[id];
            }
            displayedAgentActionLabels = updated;
          }, delay);
        }
      }

      for (const existingId of Object.keys(agentActionTrackers)) {
        if (!activeIds[existingId]) {
          clearAgentActionTimer(existingId);
          agentActionTrackers[existingId]?.reset();
          delete agentActionTrackers[existingId];
        }
      }

      displayedAgentActionLabels = nextLabels;
    });
  });

  $effect(() => {
    if (isStale || activeRuns.length === 0) return;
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

  const requestedId = $derived(session.selectedSubagentStreamId);

  // Never fall back to the first subagent when an explicit target is missing.
  const selectedRun = $derived<ChildRunSummary | null>(
    requestedId
      ? (allRunSummaries.find((r) => r.stream.id === requestedId) ?? null)
      : null,
  );

  const unavailableSummary = $derived(
    requestedId && !selectedRun
      ? resolveUnavailableChildSummary(
          requestedId,
          session.events,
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

  const selectedStreamId = $derived(selectedRun?.stream.id ?? null);

  $effect(() => {
    void selectedStreamId;
    searchOpen = false;
    searchQuery = "";
    searchActiveMatchKey = null;
    searchActiveMatchIndex = 0;
  });

  const searchMatches = $derived(
    searchOpen && selectedRun && searchQuery
      ? searchSessionTurns(selectedRun.turns, searchQuery, { includeTools: true })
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

  async function openSearch(): Promise<void> {
    searchOpen = true;
    await tick();
    if (searchInputEl?.isConnected) {
      restoreFocusWithoutTooltip(searchInputEl);
      searchInputEl.select();
    }
  }

  function closeSearch(restoreFocus = true): void {
    searchOpen = false;
    searchQuery = "";
    searchActiveMatchKey = null;
    searchActiveMatchIndex = 0;
    if (restoreFocus) {
      void tick().then(() => {
        restoreFocusWithoutTooltip(searchToggleBtnEl);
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
</script>

<div class="zavod-agents-root flex h-full flex-col overflow-hidden" data-testid="agents-tab">
  {#if unavailableSummary}
    {@const unavailTone = outcomeTone(unavailableSummary.state, unavailableSummary.verdict)}
    <!-- Explicit requested target is missing/unavailable: show known outcome + explanation, never auto-fallback -->
    <div
      data-testid="subagent-unavailable"
      data-requested-stream-id={unavailableSummary.requestedStreamId}
      class="zavod-rl-upper flex flex-1 flex-col overflow-y-auto text-[12px]"
    >
      <div class="zavod-rl-sec space-y-2.5">
        <div class="flex items-center justify-between gap-2">
          <button
            type="button"
            data-testid="subagent-back-btn"
            onclick={() => void returnToList()}
            class="zavod-plain-k inline-flex items-center gap-1 rounded-[4px] px-1.5 py-1 text-[12px] text-[#aaa9a2]"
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

        <div class="rounded-[8px] border border-status-warning/35 bg-status-warning-soft p-2.5 space-y-1.5">
          <div class="flex items-start gap-2 text-status-warning">
            <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <div class="min-w-0 space-y-1">
              <p class="font-medium">
                Запуск <code class="font-mono">{unavailableSummary.requestedStreamId}</code> недоступен
              </p>
              <p class="text-[11px] opacity-90">{unavailableSummary.reason}</p>
            </div>
          </div>
        </div>

        {#if unavailableSummary.verdictDetail}
          <div class="text-[12px] leading-[18px] font-[550] text-[#ecebe6]">
            {unavailableSummary.verdictDetail}
          </div>
        {/if}
      </div>

      {#if unavailableSummary.fullReport}
        <div class="zavod-rl-sec space-y-1.5">
          <div class="zavod-rl-sec-title">Известный итог</div>
          <pre
            data-testid="subagent-unavailable-report"
            class="whitespace-pre-wrap break-words font-sans text-[12px] leading-[18px] text-[#ecebe6]"
          >{unavailableSummary.fullReport}</pre>
        </div>
      {/if}
    </div>
  {:else if selectedRun}
    {@const latest = selectedRun.latestOutcome}
    {@const latestTone = outcomeTone(latest.state, latest.verdict)}
    <div class="flex shrink-0 flex-col gap-1.5 border-b border-[rgba(240,236,224,0.07)] bg-[#111110] px-[14px] pb-2.5 pt-1 text-[12px]">
      <div class="flex items-center justify-between gap-2">
        <button
          type="button"
          data-testid="subagent-back-btn"
          onclick={() => void returnToList()}
          class="zavod-plain-k inline-flex shrink-0 items-center gap-1 rounded-[4px] px-1.5 py-0.5 text-[12px] text-[#aaa9a2]"
        >
          <ArrowLeft class="h-3 w-3" />
          Все запуски
        </button>

        <div class="flex items-center gap-1.5">
          <span
            data-testid="subagent-selected-verdict"
            class="zavod-outcome-k"
            data-tone={latestTone}
          >
            {outcomeBadgeText(latest.label, latest.verdict)}
          </span>

          <button
            bind:this={searchToggleBtnEl}
            type="button"
            data-testid="subagent-search-toggle"
            aria-label="Найти у исполнителя"
            aria-expanded={searchOpen}
            aria-pressed={searchOpen}
            onclick={toggleSearch}
            class="find-open inline-flex shrink-0 items-center justify-center rounded-[6px] border-0 bg-transparent text-[#aaa9a2] transition-colors hover:bg-[#ffffff09] hover:text-[#ecebe6] cursor-pointer {searchOpen
              ? 'bg-[#21392e] text-[#80deb2]'
              : ''}"
          >
            <Search class="h-4 w-4" />
          </button>
        </div>
      </div>

      <div class="flex items-center justify-between gap-2">
        <div class="min-w-0">
          <Tooltip text={selectedRun.stream.id} placement="bottom">
            <span class="flex min-w-0 items-center gap-1.5 text-[13px] font-medium text-[#ecebe6]">
              <span class="truncate">{selectedRun.stream.title || selectedRun.shortId}</span>
              <span class="shrink-0 rounded-[4px] bg-[#222320] px-1.5 py-[1px] font-mono text-[11px] font-normal text-[#b4b2aa]">
                {selectedRun.shortId}
              </span>
            </span>
          </Tooltip>
          {#if selectedRun.parentLabel && selectedRun.parentLabel !== "основной поток"}
            <div class="mt-0.5 truncate text-[11px] text-[#8e8e88]">
              родитель: {selectedRun.parentLabel}
            </div>
          {/if}
        </div>
        <div class="flex shrink-0 items-center gap-1">
          <Badge tone="neutral" mono>{selectedRun.stream.harness}</Badge>
          {#if selectedRun.stream.modelId}
            <Badge tone="neutral" mono>{selectedRun.stream.modelId}</Badge>
          {/if}
        </div>
      </div>

      {#if latest.verdictDetail || latest.reason}
        <div class="text-[12px] leading-[18px] text-[#aaa9a2] break-words">
          {latest.verdictDetail ?? latest.reason}
        </div>
      {/if}

      {#if selectedRun.turnOutcomes.length > 1}
        <div
          data-testid="subagent-multiturn-outcomes"
          class="flex flex-wrap items-center gap-1 pt-0.5"
        >
          {#each selectedRun.turnOutcomes as turnOut (turnOut.turnId)}
            <span
              data-testid="subagent-turn-outcome-{turnOut.turnIndex}"
              class="zavod-outcome-k"
              data-tone={outcomeTone(turnOut.state, turnOut.verdict)}
            >
              Ход {turnOut.turnIndex + 1}: {outcomeBadgeText(
                turnOut.label,
                turnOut.verdict,
              )}
            </span>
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
        <Search class="h-3.5 w-3.5 shrink-0 text-[#858b84]" />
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
          class="zavod-subagent-find-input min-w-0 flex-1 border-0 bg-transparent px-1 py-1 text-[13px] leading-[18px] text-[#eeeeee] caret-[#4fd69c] placeholder:text-[#858b84] focus:outline-none"
        />
        <span
          data-testid="subagent-search-counter"
          aria-live="polite"
          class="shrink-0 whitespace-nowrap px-1 text-[12px] text-[#afb5ae] tabular-nums"
        >
          {searchCounterLabel}
        </span>
        <button
          type="button"
          data-testid="subagent-search-prev-btn"
          aria-label="Предыдущее совпадение"
          disabled={searchMatches.length === 0}
          onclick={() => stepSearchMatch(-1)}
          class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[5px] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] disabled:cursor-default disabled:opacity-[0.34] cursor-pointer"
        >
          <ChevronUp class="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          data-testid="subagent-search-next-btn"
          aria-label="Следующее совпадение"
          disabled={searchMatches.length === 0}
          onclick={() => stepSearchMatch(1)}
          class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[5px] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] disabled:cursor-default disabled:opacity-[0.34] cursor-pointer"
        >
          <ChevronDown class="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          data-testid="subagent-search-close-btn"
          aria-label="Закрыть поиск у исполнителя"
          onclick={() => closeSearch(true)}
          class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[5px] border-0 bg-transparent text-[#c5cac5] transition-colors hover:bg-white/[0.07] cursor-pointer"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    {/if}

    {#if selectedRun.turns.length === 0 && latest.fullReport}
      <div class="border-b border-[rgba(240,236,224,0.07)] bg-[#111110] px-[14px] py-2.5 text-[12px]">
        <div class="zavod-rl-sec mb-0 space-y-1.5">
          <div class="zavod-rl-sec-title">Отчёт запуска</div>
          <pre
            data-testid="subagent-owner-report"
            class="whitespace-pre-wrap break-words font-sans text-[12px] leading-[18px] text-[#ecebe6]"
          >{latest.fullReport}</pre>
        </div>
      </div>
    {/if}

    <div class="min-h-0 flex-1 overflow-hidden">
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
        events={session.events}
        streams={session.streams}
        searchQuery={searchOpen ? searchQuery : ""}
        activeSearchMatch={searchOpen ? reconciledSearchMatch.match : null}
        {searchJumpSeq}
        onInspectSubagent={(id) => openRun(id)}
      />
    </div>
  {:else if allRunSummaries.length === 0}
    <div class="zavod-rl-upper pt-1">
      <p class="text-[12px] leading-[18px] text-[#aaa9a2]">Нет запусков</p>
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
              <span class="zavod-rl-sec-title">Running agents</span>
              <span class="text-[12px] tabular-nums text-[#aaa9a2]">{activeRuns.length}</span>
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
                      <strong class="truncate font-semibold text-[#ecece7]">
                        {run.stream.title || run.shortId}
                      </strong>
                      <code class={isDup ? "zavod-id-dup" : "zavod-id-code"}>
                        {run.shortId}
                      </code>
                    </span>
                  </Tooltip>
                  {#if duration}
                    <span class="shrink-0 text-[12px] tabular-nums text-[#aaa9a2]">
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
                  <p class="mt-0.5 line-clamp-2 text-[12px] leading-[17px] text-[#aaa9a2]">
                    {taskSnippet}
                  </p>
                {/if}
                {#if displayedAgentActionLabels[run.stream.id]}
                  <div
                    data-testid="subagent-running-action"
                    class="mt-0.5 truncate font-mono text-[12px] leading-[18px] text-[#4fd69c]"
                  >
                    {displayedAgentActionLabels[run.stream.id]}
                  </div>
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
              <span class="zavod-rl-sec-title">Finished agents</span>
              <span class="text-[12px] tabular-nums text-[#aaa9a2]">{finishedRuns.length}</span>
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
                <div class="flex items-baseline justify-between gap-2">
                  <Tooltip text={run.stream.id} placement="top" class="min-w-0 flex-1">
                    <span class="flex min-w-0 items-baseline gap-1.5">
                      <strong class="truncate font-semibold text-[#ecece7]">
                        {run.stream.title || run.shortId}
                      </strong>
                      <code class={isDup ? "zavod-id-dup" : "zavod-id-code"}>
                        {run.shortId}
                      </code>
                      {#if duration}
                        <span class="shrink-0 text-[12px] tabular-nums text-[#aaa9a2]">
                          {duration}
                        </span>
                      {/if}
                    </span>
                  </Tooltip>
                  <span
                    data-testid="agent-row-outcome"
                    class="zavod-outcome-k shrink-0"
                    data-tone={tone}
                  >
                    {outcomeBadgeText(outcome.label, outcome.verdict)}
                  </span>
                </div>
                {#if run.parentLabel && run.parentLabel !== "основной поток"}
                  <div class="zavod-sub-k truncate">
                    родитель: {run.parentLabel}
                  </div>
                {/if}
                {#if outcome.snippet || outcome.reason}
                  <p class="zavod-sub-k line-clamp-2">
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
    padding: 0 14px 20px;
    overflow-anchor: none;
  }

  .zavod-rl-sec {
    background: #171716;
    border: 0;
    border-radius: 10px;
    padding: 12px 11px;
    margin: 0 0 10px;
  }

  .zavod-rl-sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-height: 24px;
    margin: 0 0 9px;
  }

  .zavod-rl-sec-title {
    font-family: var(--font-sans);
    font-size: 13px;
    line-height: 19.5px;
    font-weight: 600;
    color: #d8d7d1;
  }

  .zavod-plain-k {
    border: 0;
    background: transparent;
    cursor: pointer;
    text-align: left;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-plain-k:hover {
    color: #ffffff;
    background: #ffffff09;
  }

  .zavod-agents-root button:focus-visible {
    outline: 2px solid #4fd69c;
    outline-offset: -2px;
  }

  .zavod-who-k {
    display: block;
    width: 100%;
    padding: 6px 4px;
    font-size: 13px;
    border-radius: 4px;
  }

  .zavod-who-k + .zavod-who-k {
    border-top: 1px solid rgba(240, 236, 224, 0.08);
    border-top-left-radius: 0;
    border-top-right-radius: 0;
  }

  .zavod-sub-k {
    display: block;
    margin: 2px 0 0;
    font-size: 12px;
    line-height: 17px;
    color: #aaa9a2;
    overflow-wrap: anywhere;
  }

  .zavod-id-code {
    flex: none;
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
  }

  .zavod-id-dup {
    flex: none;
    border-radius: 3px;
    background: #aaa9a2;
    padding: 0 4px;
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 18px;
    color: #10100f;
  }

  .zavod-outcome-k {
    display: inline-flex;
    align-items: center;
    border-radius: 4px;
    padding: 1px 6px;
    font-size: 11px;
    line-height: 16px;
    font-weight: 600;
    white-space: nowrap;
  }

  .zavod-outcome-k[data-tone="running"] {
    background: rgba(79, 214, 156, 0.14);
    color: #4fd69c;
  }

  .zavod-outcome-k[data-tone="online"] {
    background: rgba(79, 214, 156, 0.14);
    color: #4fd69c;
  }

  .zavod-outcome-k[data-tone="danger"] {
    background: rgba(255, 118, 110, 0.16);
    color: #ff766e;
  }

  .zavod-outcome-k[data-tone="warning"] {
    background: rgba(255, 198, 88, 0.16);
    color: #ffc658;
  }

  .zavod-outcome-k[data-tone="uncertain"] {
    background: rgba(214, 185, 150, 0.16);
    color: #d6b996;
  }

  .zavod-outcome-k[data-tone="neutral"] {
    background: rgba(240, 236, 224, 0.08);
    color: #bdbeb8;
  }

  .find-open {
    width: 32px;
    height: 32px;
  }

  .zavod-subagent-find {
    display: flex;
    align-items: center;
    gap: 4px;
    background: #131513;
    border-bottom: 1px solid #30322f;
    padding: 4px 9px 4px 15px;
    transition: border-color 120ms ease;
  }

  .zavod-subagent-find:focus-within {
    border-bottom-color: color-mix(in srgb, #4fd69c 42%, transparent);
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
