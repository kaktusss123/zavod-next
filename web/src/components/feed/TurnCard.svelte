<script lang="ts">
  import {
    AlertTriangle,
    ChevronDown,
    ChevronRight,
    Loader2,
    Sparkles,
  } from "lucide-svelte";
  import { untrack } from "svelte";
  import type { Stream, StreamEvent } from "../../gen/client.js";
  import {
    ActiveSeriesLabelTracker,
    toolBarHeightPx,
    type ActiveSeriesToolRef,
  } from "../../lib/activeToolSeries.js";
  import { withAncestorStreamId } from "../../lib/childVerdict.js";
  import type { DialogAckMode } from "../../lib/dialogAnswers.js";
  import {
    computeConfirmedElapsedMs,
    formatElapsedClock,
  } from "../../lib/serverClock.js";
  import { formatCostUsd } from "../../lib/usageMetrics.js";
  import {
    formatToolSummary,
    type XRayActionGroup,
    type XRayToolCall,
    type XRayTurn,
  } from "../../lib/xray.js";
  import type {
    ReadingStateStore,
    ReadingStreamAddress,
  } from "../../stores/readingState.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import MarkdownBody from "../ui/MarkdownBody.svelte";
  import DialogHistoryCard from "./DialogHistoryCard.svelte";
  import PermissionHistoryCard from "./PermissionHistoryCard.svelte";
  import StreamFeed from "./StreamFeed.svelte";
  import ToolCallRow from "./ToolCallRow.svelte";
  import TurnSettingsPanel from "./TurnSettingsPanel.svelte";
  import UserMessageBubble from "./UserMessageBubble.svelte";

  interface Props {
    turn: XRayTurn;
    streams: readonly Stream[];
    allEvents: readonly StreamEvent[];
    isActiveTurn?: boolean;
    isOffline?: boolean;
    serverTimeOffsetMs?: number;
    ancestorStreamIds?: ReadonlySet<string>;
    dialogAnswerMode?: DialogAckMode;
    readingState?: ReadingStateStore;
    streamAddress?: ReadingStreamAddress | null;
    defaultActionGroupExpanded?: boolean;
    onInspectSubagent?: (streamId: string) => void;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
  }

  let {
    turn,
    streams,
    allEvents,
    isActiveTurn = false,
    isOffline = false,
    serverTimeOffsetMs = 0,
    ancestorStreamIds,
    dialogAnswerMode,
    readingState,
    streamAddress = null,
    defaultActionGroupExpanded = false,
    onInspectSubagent,
    onOpenFileLink,
  }: Props = $props();

  // Explicit per-group overrides (true = expanded, false = collapsed) so
  // changing defaultActionGroupExpanded preserves explicit user choices.
  let localGroupOverrides = $state<Record<string, boolean>>({});
  let nowMs = $state(Date.now());
  const seriesTracker = new ActiveSeriesLabelTracker();
  let displayedSeriesTool = $state<ActiveSeriesToolRef | null>(null);

  const primaryUserMessageId = $derived(
    turn.userMessages.find((msg) => msg.inputMode !== "steer")?.id ?? null,
  );

  let hasAgentActivity = $derived(
    turn.segments.some(
      (seg) => seg.kind === "action_group" || seg.kind === "assistant_message",
    ),
  );

  const activeSeriesSegmentId = $derived.by<string | null>(() => {
    if (!isActiveTurn) return null;
    for (let i = turn.segments.length - 1; i >= 0; i -= 1) {
      const seg = turn.segments[i];
      if (seg.kind === "action_group" && seg.hasRunningAction) {
        return seg.id;
      }
    }
    return null;
  });

  const latestRunningTool = $derived.by<ActiveSeriesToolRef | null>(() => {
    if (!isActiveTurn || !activeSeriesSegmentId) return null;
    const seg = turn.segments.find(
      (s): s is XRayActionGroup =>
        s.kind === "action_group" && s.id === activeSeriesSegmentId,
    );
    if (!seg) return null;
    for (let i = seg.actions.length - 1; i >= 0; i -= 1) {
      const act = seg.actions[i];
      if (act.kind === "tool_call" && act.status === "running") {
        return {
          id: act.id,
          label: formatToolSummary(act),
          startedAt: act.startedAt,
        };
      }
    }
    return null;
  });

  // Track 5s hold window for active series label without shifting on each delta,
  // and clear immediately on completion or offline/stale disconnect.
  $effect(() => {
    const latest = latestRunningTool;
    const offline = isOffline;
    if (!latest) {
      untrack(() => {
        seriesTracker.reset();
        displayedSeriesTool = null;
      });
      return;
    }
    if (offline) {
      untrack(() => {
        displayedSeriesTool = displayedSeriesTool ?? latest;
      });
      return;
    }

    const res = untrack(() => seriesTracker.sync(latest, Date.now()));
    displayedSeriesTool = res.tool;

    if (res.pendingNext && res.nextSwitchAtMs !== null) {
      const delay = Math.max(0, res.nextSwitchAtMs - Date.now());
      const timer = setTimeout(() => {
        const current = latestRunningTool;
        if (!current || isOffline) return;
        const switched = seriesTracker.sync(current, Date.now());
        displayedSeriesTool = switched.tool;
      }, delay);
      return () => clearTimeout(timer);
    }
  });

  // Lightweight 1s ticker ONLY while a confirmed running tool is active online.
  $effect(() => {
    if (!isActiveTurn || isOffline || !turn.hasRunningAction) return;
    nowMs = Date.now();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(timer);
  });

  const displayedSeriesClock = $derived.by<string | null>(() => {
    if (!isActiveTurn || isOffline || !displayedSeriesTool?.startedAt) {
      return null;
    }
    // Verify the displayed tool ID is still running; clear immediately if it
    // finished or switched IDs (even if another tool has the same summary text).
    const liveMatch = turn.actions.find(
      (a): a is XRayToolCall =>
        a.kind === "tool_call" &&
        a.id === displayedSeriesTool?.id &&
        a.status === "running",
    );
    if (!liveMatch?.startedAt) return null;
    return formatElapsedClock(
      computeConfirmedElapsedMs(liveMatch.startedAt, nowMs, serverTimeOffsetMs),
    );
  });

  const nextAncestorStreamIds = $derived(
    withAncestorStreamId(ancestorStreamIds, streamAddress?.streamId),
  );

  function segmentTools(seg: XRayActionGroup): readonly XRayToolCall[] {
    return seg.actions.filter((a): a is XRayToolCall => a.kind === "tool_call");
  }

  function isGroupExpanded(groupId: string): boolean {
    if (readingState && streamAddress) {
      return readingState.isGroupExpanded(
        streamAddress,
        groupId,
        defaultActionGroupExpanded,
      );
    }
    const override = localGroupOverrides[groupId];
    return override !== undefined ? override : defaultActionGroupExpanded;
  }

  function toggleGroup(groupId: string): void {
    const next = !isGroupExpanded(groupId);
    if (readingState && streamAddress) {
      readingState.setGroupExpanded(streamAddress, groupId, next);
      return;
    }
    localGroupOverrides = {
      ...localGroupOverrides,
      [groupId]: next,
    };
  }

  function findStream(streamId?: string): Stream | undefined {
    if (!streamId) return undefined;
    return streams.find((s) => s.id === streamId);
  }
</script>

<article class="space-y-3 py-3" data-turn-id={turn.id}>
  {#if primaryUserMessageId === null && turn.runtimeSettings}
    <div class="flex w-full flex-wrap items-center justify-end gap-y-1">
      <TurnSettingsPanel
        runtimeSettings={turn.runtimeSettings}
        showLabel={true}
      />
    </div>
  {/if}

  {#each turn.segments as segment (segment.id)}
    {#if segment.kind === "user_message"}
      <UserMessageBubble
        segmentId={segment.id}
        message={segment.message}
        turnStatus={turn.status}
        turnRuntimeSettings={turn.runtimeSettings}
        isPrimaryTurnMessage={segment.message.id === primaryUserMessageId}
      />
    {:else if segment.kind === "action_group"}
      {@const expanded = isGroupExpanded(segment.id)}
      {@const isSeriesActive = activeSeriesSegmentId === segment.id}
      {@const toolsInGroup = segmentTools(segment)}
      <!-- Inline X-Ray Action Strip (collapsed by default) -->
      <div
        data-segment-id={segment.id}
        data-segment-kind="action_group"
        data-action-group-id={segment.id}
      >
        <button
          type="button"
          data-action-group-toggle="true"
          data-focus-id="group:{segment.id}"
          aria-expanded={expanded}
          onclick={() => toggleGroup(segment.id)}
          class="inline-flex items-center gap-2 rounded-md border border-border-subtle bg-bg-panel px-2.5 py-1 text-xs text-text-secondary transition-colors hover:border-border-default hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          {#if expanded}
            <ChevronDown class="h-3.5 w-3.5 text-text-muted" />
          {:else}
            <ChevronRight class="h-3.5 w-3.5 text-text-muted" />
          {/if}

          {#if segment.hasRunningAction && isActiveTurn && !isOffline}
            <Loader2
              data-testid="action-group-running-indicator"
              class="h-3 w-3 animate-spin text-status-running"
            />
          {/if}
          {#if segment.hasFailedAction}
            <AlertTriangle
              data-testid="action-group-error-indicator"
              aria-label="Ошибка в действии"
              class="h-3 w-3 text-status-danger"
            />
          {/if}

          <span class="font-mono text-[11px]">{segment.actionSummary}</span>
        </button>

        {#if isSeriesActive && toolsInGroup.length > 0 && displayedSeriesTool}
          <div
            data-testid="active-tool-series"
            data-stale={isOffline ? "true" : "false"}
            class="mt-1.5 flex flex-col gap-1 pl-1"
          >
            <div class="flex h-4 items-end gap-[3px]" aria-hidden="true">
              {#each toolsInGroup as tool (tool.id)}
                <span
                  data-series-bar-id={tool.id}
                  data-series-bar-status={tool.status}
                  style="height: {toolBarHeightPx(tool.id)}px;"
                  class="w-[3px] rounded-full transition-colors {tool.status === 'failed'
                    ? 'bg-status-danger'
                    : tool.status === 'running'
                      ? isOffline
                        ? 'bg-text-muted'
                        : 'bg-status-running animate-pulse'
                      : 'bg-text-muted/60'}"
                ></span>
              {/each}
            </div>
            <div class="flex items-center gap-2 text-[11px] text-text-secondary">
              <span
                data-testid="active-series-label"
                data-tool-id={displayedSeriesTool.id}
                class="min-w-0 truncate font-mono"
              >
                {displayedSeriesTool.label}
              </span>
              {#if displayedSeriesClock}
                <span
                  data-testid="active-series-clock"
                  class="shrink-0 font-mono text-[10px] tabular-nums text-status-running"
                >
                  {displayedSeriesClock}
                </span>
              {/if}
              {#if isOffline}
                <span
                  data-testid="active-series-stale"
                  class="shrink-0 text-[10px] text-status-warning"
                >
                  (последнее известное)
                </span>
              {/if}
            </div>
          </div>
        {/if}

        {#if expanded}
          <div class="mt-2 ml-2.5 space-y-1.5 border-l border-border-default pl-3.5">
            {#each segment.actions as action (action.id)}
              {#if action.kind === "thinking"}
                <div class="py-1" data-action-id={action.id}>
                  <div class="flex items-start gap-2">
                    <Sparkles class="mt-0.5 h-3 w-3 shrink-0 text-text-faint" />
                    <p class="whitespace-pre-wrap break-words text-xs italic leading-relaxed text-text-muted">
                      {action.text}
                      {#if !action.finished && isActiveTurn && !isOffline}
                        <span class="ml-1 inline-block h-2.5 w-1 animate-pulse bg-text-muted align-middle"></span>
                      {/if}
                    </p>
                  </div>
                </div>
              {:else}
                <ToolCallRow
                  tool={action}
                  childStream={findStream(action.childStreamId)}
                  isTurnActive={isActiveTurn}
                  {isOffline}
                  {serverTimeOffsetMs}
                  {nowMs}
                  ancestorStreamIds={nextAncestorStreamIds}
                  {readingState}
                  {streamAddress}
                  {onInspectSubagent}
                >
                  {#snippet renderSubagent(childId)}
                    <StreamFeed
                      nodeId={streamAddress?.nodeId}
                      sessionId={streamAddress?.sessionId}
                      streamId={childId}
                      {serverTimeOffsetMs}
                      {isOffline}
                      ancestorStreamIds={nextAncestorStreamIds}
                      {dialogAnswerMode}
                      {readingState}
                      events={allEvents}
                      {streams}
                      nested={true}
                      {onInspectSubagent}
                    />
                  {/snippet}
                </ToolCallRow>
              {/if}
            {/each}
          </div>
        {/if}
      </div>
    {:else if segment.kind === "dialog_series"}
      <DialogHistoryCard series={segment} {dialogAnswerMode} />
    {:else if segment.kind === "permission_history"}
      <PermissionHistoryCard {segment} />
    {:else}
      {@const msg = segment.message}
      <div
        data-segment-id={segment.id}
        data-segment-kind="assistant_message"
        data-message-id={msg.id}
      >
        {#if msg.text}
          <MarkdownBody content={msg.text} {onOpenFileLink} />
        {/if}
        {#if msg.streaming}
          <span
            aria-label="Ответ поступает"
            class="{msg.text ? 'mt-1' : ''} inline-block h-3 w-1.5 animate-pulse bg-accent align-middle"
          ></span>
        {/if}
      </div>
    {/if}
  {/each}

  {#if isActiveTurn && !hasAgentActivity && !isOffline}
    <div class="flex items-center gap-2 text-xs text-text-muted" role="status">
      <Loader2 class="h-3.5 w-3.5 animate-spin text-status-running" />
      <span>Выполняется...</span>
    </div>
  {/if}

  <!-- Turn footer (errors / interrupted / uncertain / token usage) -->
  {#if turn.status === "failed" || turn.status === "interrupted" || turn.status === "uncertain" || turn.usage}
    {@const formattedCost = turn.usage
      ? formatCostUsd(turn.usage.costUsd, { estimated: turn.usage.costEstimated })
      : null}
    <div class="flex flex-wrap items-center gap-2 text-[11px] text-text-muted">
      {#if turn.status === "uncertain"}
        <Badge tone="uncertain">
          <AlertTriangle class="h-2.5 w-2.5" />
          Исход хода не подтверждён
        </Badge>
      {:else if turn.status === "interrupted"}
        <Badge tone="warning">Прервано</Badge>
      {:else if turn.status === "failed"}
        <Badge tone="danger">
          Ошибка{turn.errorCode ? `: ${turn.errorCode}` : ""}
        </Badge>
      {/if}

      {#if turn.errorMessage}
        <span class="text-status-danger">{turn.errorMessage}</span>
      {/if}

      {#if turn.usage}
        <span class="ml-auto font-mono text-[10px] text-text-faint">
          in {turn.usage.inputTokens.toLocaleString()} · out {turn.usage.outputTokens.toLocaleString()}
          {#if turn.usage.cacheReadTokens !== undefined}
            · cache {turn.usage.cacheReadTokens.toLocaleString()}
          {/if}
          {#if formattedCost}
            · {formattedCost}
          {/if}
          {#if turn.usage.usageScope === "request"}
            · запрос
          {/if}
        </span>
      {/if}
    </div>
  {/if}
</article>
