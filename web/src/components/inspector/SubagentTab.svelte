<script lang="ts">
  import { AlertTriangle, ArrowLeft, Network } from "lucide-svelte";
  import { tick } from "svelte";
  import {
    collectChildOutcomes,
    resolveChildRunSummary,
    resolveUnavailableChildSummary,
    type ChildOutcomeState,
    type ChildRunSummary,
    type ChildVerdict,
  } from "../../lib/childVerdict.js";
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
        return "online";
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

<div class="flex h-full flex-col overflow-hidden" data-testid="agents-tab">
  {#if unavailableSummary}
    <!-- Explicit requested target is missing/unavailable: show known outcome + explanation, never auto-fallback -->
    <div
      data-testid="subagent-unavailable"
      data-requested-stream-id={unavailableSummary.requestedStreamId}
      class="flex flex-1 flex-col overflow-y-auto p-3 space-y-3 text-xs"
    >
      <div class="flex items-center justify-between gap-2">
        <button
          type="button"
          data-testid="subagent-back-btn"
          onclick={() => void returnToList()}
          class="inline-flex items-center gap-1 rounded px-1.5 py-1 text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          <ArrowLeft class="h-3.5 w-3.5" />
          Все запуски
        </button>
        <span data-testid="subagent-unavailable-badge">
          <Badge tone={outcomeTone(unavailableSummary.state, unavailableSummary.verdict)}>
            {outcomeBadgeText(unavailableSummary.label, unavailableSummary.verdict)}
          </Badge>
        </span>
      </div>

      <div class="rounded-md border border-status-warning/35 bg-status-warning-soft p-2.5 space-y-1.5">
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
        <div class="text-[11px] font-medium text-text-primary">
          {unavailableSummary.verdictDetail}
        </div>
      {/if}

      {#if unavailableSummary.fullReport}
        <div class="rounded-md border border-border-subtle bg-bg-surface p-2.5 space-y-1">
          <div class="text-[10px] uppercase tracking-wider text-text-muted">
            Известный итог
          </div>
          <pre
            data-testid="subagent-unavailable-report"
            class="whitespace-pre-wrap break-words font-sans text-xs leading-relaxed text-text-primary"
          >{unavailableSummary.fullReport}</pre>
        </div>
      {/if}
    </div>
  {:else if selectedRun}
    {@const latest = selectedRun.latestOutcome}
    <div class="flex shrink-0 flex-col gap-1.5 border-b border-border-subtle bg-bg-surface/60 px-3 py-2 text-[11px]">
      <div class="flex items-center justify-between gap-2">
        <button
          type="button"
          data-testid="subagent-back-btn"
          onclick={() => void returnToList()}
          class="inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          <ArrowLeft class="h-3 w-3" />
          Все запуски
        </button>

        <span data-testid="subagent-selected-verdict">
          <Badge tone={outcomeTone(latest.state, latest.verdict)}>
            {outcomeBadgeText(latest.label, latest.verdict)}
          </Badge>
        </span>
      </div>

      <div class="flex items-center justify-between gap-2">
        <div class="min-w-0">
          <Tooltip text={selectedRun.stream.id} placement="bottom">
            <span class="block truncate font-medium text-text-primary">
              {selectedRun.stream.title || selectedRun.shortId}
              <span class="ml-1 font-mono text-[10px] font-normal text-text-muted">
                #{selectedRun.shortId}
              </span>
            </span>
          </Tooltip>
          {#if selectedRun.parentLabel}
            <div class="truncate text-[10px] text-text-muted">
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
        <div class="text-[11px] text-text-secondary break-words">
          {latest.verdictDetail ?? latest.reason}
        </div>
      {/if}

      {#if selectedRun.turnOutcomes.length > 1}
        <div
          data-testid="subagent-multiturn-outcomes"
          class="flex flex-wrap items-center gap-1 pt-0.5"
        >
          {#each selectedRun.turnOutcomes as turnOut (turnOut.turnId)}
            <span data-testid="subagent-turn-outcome-{turnOut.turnIndex}">
              <Badge tone={outcomeTone(turnOut.state, turnOut.verdict)}>
                Ход {turnOut.turnIndex + 1}: {outcomeBadgeText(
                  turnOut.label,
                  turnOut.verdict,
                )}
              </Badge>
            </span>
          {/each}
        </div>
      {/if}
    </div>

    {#if selectedRun.turns.length === 0 && latest.fullReport}
      <div class="border-b border-border-subtle bg-bg-surface/40 p-3 text-xs">
        <div class="mb-1 text-[10px] uppercase tracking-wider text-text-muted">
          Отчёт запуска
        </div>
        <pre
          data-testid="subagent-owner-report"
          class="whitespace-pre-wrap break-words font-sans text-xs leading-relaxed text-text-primary"
        >{latest.fullReport}</pre>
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
        onInspectSubagent={(id) => openRun(id)}
      />
    </div>
  {:else if allRunSummaries.length === 0}
    <div class="flex flex-1 flex-col items-center justify-center gap-2 px-4 text-center text-xs text-text-muted">
      <Network class="h-5 w-5 text-text-faint" />
      <p>В этой сессии пока нет дочерних запусков.</p>
    </div>
  {:else}
    <div
      bind:this={listScrollEl}
      data-testid="agents-list"
      class="flex-1 overflow-y-auto overflow-x-hidden p-3 space-y-3"
    >
      {#if activeRuns.length > 0}
        <section data-testid="agents-active-group" class="space-y-1.5">
          <div class="text-[11px] font-medium uppercase tracking-wider text-text-muted">
            Активные ({activeRuns.length})
          </div>
          {#each activeRuns as run (run.stream.id)}
            {@const outcome = run.latestOutcome}
            <button
              type="button"
              data-testid="agent-row"
              data-agent-row-id={run.stream.id}
              data-stream-id={run.stream.id}
              onclick={() => openRun(run.stream.id)}
              class="w-full rounded-md border border-border-subtle bg-bg-surface p-2.5 text-left transition-colors hover:border-border-default hover:bg-bg-hover cursor-pointer space-y-1"
            >
              <div class="flex items-center justify-between gap-2">
                <Tooltip text={run.stream.id} placement="top" class="min-w-0 flex-1">
                  <span class="block truncate text-xs font-medium text-text-primary">
                    {run.stream.title || run.shortId}
                    <span class="ml-1 font-mono text-[10px] font-normal text-text-muted">
                      #{run.shortId}
                    </span>
                  </span>
                </Tooltip>
                <Badge tone={outcomeTone(outcome.state, outcome.verdict)}>
                  {outcomeBadgeText(outcome.label, outcome.verdict)}
                </Badge>
              </div>
              {#if run.parentLabel}
                <div class="truncate text-[10px] text-text-muted">
                  родитель: {run.parentLabel}
                </div>
              {/if}
              {#if run.activeActionLabel}
                <div class="truncate font-mono text-[11px] text-status-running">
                  {run.activeActionLabel}
                </div>
              {/if}
            </button>
          {/each}
        </section>
      {/if}

      {#if finishedRuns.length > 0}
        <section data-testid="agents-finished-group" class="space-y-1.5">
          <div class="text-[11px] font-medium uppercase tracking-wider text-text-muted">
            Завершённые ({finishedRuns.length})
          </div>
          {#each finishedRuns as run (run.stream.id)}
            {@const outcome = run.latestOutcome}
            <button
              type="button"
              data-testid="agent-row"
              data-agent-row-id={run.stream.id}
              data-stream-id={run.stream.id}
              onclick={() => openRun(run.stream.id)}
              class="w-full rounded-md border border-border-subtle bg-bg-surface p-2.5 text-left transition-colors hover:border-border-default hover:bg-bg-hover cursor-pointer space-y-1"
            >
              <div class="flex items-center justify-between gap-2">
                <Tooltip text={run.stream.id} placement="top" class="min-w-0 flex-1">
                  <span class="block truncate text-xs font-medium text-text-primary">
                    {run.stream.title || run.shortId}
                    <span class="ml-1 font-mono text-[10px] font-normal text-text-muted">
                      #{run.shortId}
                    </span>
                  </span>
                </Tooltip>
                <span data-testid="agent-row-outcome">
                  <Badge tone={outcomeTone(outcome.state, outcome.verdict)}>
                    {outcomeBadgeText(outcome.label, outcome.verdict)}
                  </Badge>
                </span>
              </div>
              {#if run.parentLabel}
                <div class="truncate text-[10px] text-text-muted">
                  родитель: {run.parentLabel}
                </div>
              {/if}
              {#if outcome.snippet || outcome.reason}
                <p class="line-clamp-2 text-[11px] text-text-secondary">
                  {outcome.verdictDetail ?? outcome.snippet ?? outcome.reason}
                </p>
              {/if}
            </button>
          {/each}
        </section>
      {/if}
    </div>
  {/if}
</div>
