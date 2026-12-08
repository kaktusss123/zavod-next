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

  function lampColor(
    state: ChildOutcomeState,
    verdict: ChildVerdict | null,
  ): string {
    const tone = outcomeTone(state, verdict);
    switch (tone) {
      case "running":
        return "#4fd69c";
      case "online":
        return verdict === "PASS" ? "#4fd69c" : "#94c7f2";
      case "danger":
        return "#e69a90";
      case "warning":
        return "#e3a33b";
      case "uncertain":
        return "#d6b996";
      case "neutral":
        return "#6f6d66";
    }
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

        <span
          data-testid="subagent-selected-verdict"
          class="zavod-outcome-k"
          data-tone={latestTone}
        >
          {outcomeBadgeText(latest.label, latest.verdict)}
        </span>
      </div>

      <div class="flex items-center justify-between gap-2">
        <div class="min-w-0">
          <Tooltip text={selectedRun.stream.id} placement="bottom">
            <span class="block truncate text-[13px] font-[550] text-[#ecebe6]">
              {selectedRun.stream.title || selectedRun.shortId}
              <span class="ml-1 font-mono text-[11px] font-normal text-[#aaa9a2]">
                #{selectedRun.shortId}
              </span>
            </span>
          </Tooltip>
          {#if selectedRun.parentLabel}
            <div class="truncate text-[11px] text-[#aaa9a2]">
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
        onInspectSubagent={(id) => openRun(id)}
      />
    </div>
  {:else if allRunSummaries.length === 0}
    <div class="flex flex-1 flex-col items-center justify-center gap-2 px-4 text-center text-[13px] text-[#aaa9a2]">
      <Network class="h-5 w-5 text-[#5a5852]" />
      <p>В этой сессии пока нет дочерних запусков.</p>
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
            <span class="zavod-rl-sec-title">
              Активные ({activeRuns.length})
            </span>
          </div>
          <div>
            {#each activeRuns as run (run.stream.id)}
              {@const outcome = run.latestOutcome}
              {@const tone = outcomeTone(outcome.state, outcome.verdict)}
              <button
                type="button"
                data-testid="agent-row"
                data-agent-row-id={run.stream.id}
                data-stream-id={run.stream.id}
                onclick={() => openRun(run.stream.id)}
                class="zavod-who-k zavod-plain-k"
              >
                <div class="flex items-center justify-between gap-2">
                  <Tooltip text={run.stream.id} placement="top" class="min-w-0 flex-1">
                    <span class="flex min-w-0 items-center">
                      <span
                        class="zavod-rl-lamp"
                        style="background: {lampColor(outcome.state, outcome.verdict)};"
                      ></span>
                      <strong class="truncate font-[550] text-[#ecebe6]">
                        {run.stream.title || run.shortId}
                      </strong>
                      <span class="zavod-clock-k ml-1.5 shrink-0 font-mono">
                        #{run.shortId}
                      </span>
                    </span>
                  </Tooltip>
                  <span class="zavod-outcome-k shrink-0" data-tone={tone}>
                    {outcomeBadgeText(outcome.label, outcome.verdict)}
                  </span>
                </div>
                {#if run.parentLabel}
                  <div class="zavod-sub-k truncate">
                    родитель: {run.parentLabel}
                  </div>
                {/if}
                {#if run.activeActionLabel}
                  <div class="mt-0.5 ml-[15px] truncate font-mono text-[12px] leading-[18px] text-[#4fd69c]">
                    {run.activeActionLabel}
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
            <span class="zavod-rl-sec-title">
              Завершённые ({finishedRuns.length})
            </span>
          </div>
          <div>
            {#each finishedRuns as run (run.stream.id)}
              {@const outcome = run.latestOutcome}
              {@const tone = outcomeTone(outcome.state, outcome.verdict)}
              <button
                type="button"
                data-testid="agent-row"
                data-agent-row-id={run.stream.id}
                data-stream-id={run.stream.id}
                onclick={() => openRun(run.stream.id)}
                class="zavod-who-k zavod-plain-k"
              >
                <div class="flex items-center justify-between gap-2">
                  <Tooltip text={run.stream.id} placement="top" class="min-w-0 flex-1">
                    <span class="flex min-w-0 items-center">
                      <span
                        class="zavod-rl-lamp"
                        style="background: {lampColor(outcome.state, outcome.verdict)};"
                      ></span>
                      <strong class="truncate font-[550] text-[#ecebe6]">
                        {run.stream.title || run.shortId}
                      </strong>
                      <span class="zavod-clock-k ml-1.5 shrink-0 font-mono">
                        #{run.shortId}
                      </span>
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
                {#if run.parentLabel}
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
    background: #1c1c1a;
    border: 0;
    border-radius: 11px;
    padding: 12px 9px;
    margin: 0 0 12px;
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
    border-top: 1px solid rgba(240, 236, 224, 0.13);
    border-top-left-radius: 0;
    border-top-right-radius: 0;
  }

  .zavod-rl-lamp {
    display: inline-block;
    width: 7px;
    height: 7px;
    flex: none;
    border-radius: 999px;
    margin-right: 8px;
  }

  .zavod-clock-k {
    color: #aaa9a2;
    font-size: 11px;
    line-height: 16px;
    font-variant-numeric: tabular-nums;
  }

  .zavod-sub-k {
    display: block;
    margin: 2px 0 0 15px;
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
    overflow-wrap: anywhere;
  }

  .zavod-outcome-k {
    display: inline-flex;
    align-items: center;
    border-radius: 4px;
    padding: 0 5px;
    font-size: 11px;
    line-height: 17px;
    font-weight: 600;
    white-space: nowrap;
  }

  .zavod-outcome-k[data-tone="running"] {
    background: rgba(79, 214, 156, 0.16);
    color: #4fd69c;
  }

  .zavod-outcome-k[data-tone="online"] {
    background: rgba(148, 199, 242, 0.14);
    color: #94c7f2;
  }

  .zavod-outcome-k[data-tone="danger"] {
    background: rgba(230, 154, 144, 0.16);
    color: #e69a90;
  }

  .zavod-outcome-k[data-tone="warning"] {
    background: rgba(227, 163, 59, 0.16);
    color: #e3a33b;
  }

  .zavod-outcome-k[data-tone="uncertain"] {
    background: rgba(214, 185, 150, 0.16);
    color: #d6b996;
  }

  .zavod-outcome-k[data-tone="neutral"] {
    background: rgba(240, 236, 224, 0.08);
    color: #bdbeb8;
  }

  @media (pointer: coarse) {
    .zavod-agents-root button {
      min-height: 44px;
    }
  }
</style>
