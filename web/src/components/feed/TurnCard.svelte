<script lang="ts">
  import {
    AlertTriangle,
    Sparkles,
  } from "lucide-svelte";
  import { untrack } from "svelte";
  import type { AttachmentRef, Stream, StreamEvent } from "../../gen/client.js";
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
  import {
    extractToolDisplayPath,
    formatActiveActionCaption,
    formatActiveThinkingCaption,
    formatRussianFileCount,
    groupExpandedActions,
    resolveToolDisplayCategory,
  } from "../../lib/toolPresentation.js";
  import {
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
    isFirstTurn?: boolean;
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
    resolveAttachmentUrl?: (att: AttachmentRef) => string | null;
    onPreviewAttachment?: (att: AttachmentRef, triggerEl: HTMLElement | null) => void;
  }

  let {
    turn,
    streams,
    allEvents,
    isFirstTurn = true,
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
    resolveAttachmentUrl,
    onPreviewAttachment,
  }: Props = $props();

  // Explicit per-group overrides (true = expanded, false = collapsed) so
  // changing defaultActionGroupExpanded preserves explicit user choices.
  let localGroupOverrides = $state<Record<string, boolean>>({});
  let expandedReadBatches = $state<Record<string, boolean>>({});
  let nowMs = $state(Date.now());
  const seriesTracker = new ActiveSeriesLabelTracker();
  let displayedSeriesTool = $state<ActiveSeriesToolRef | null>(null);

  function toggleReadBatch(batchId: string): void {
    expandedReadBatches = {
      ...expandedReadBatches,
      [batchId]: !expandedReadBatches[batchId],
    };
  }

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
      if (seg.kind === "assistant_message") {
        // An assistant message already follows earlier action groups; only a later
        // action group can be the current live series.
        return null;
      }
      if (seg.kind === "action_group") {
        return seg.id;
      }
    }
    return null;
  });

  const latestActiveSeriesTool = $derived.by<ActiveSeriesToolRef | null>(() => {
    if (!isActiveTurn || !activeSeriesSegmentId) return null;
    const seg = turn.segments.find(
      (s): s is XRayActionGroup =>
        s.kind === "action_group" && s.id === activeSeriesSegmentId,
    );
    if (!seg || seg.actions.length === 0) return null;
    // Prefer a currently running tool (shows confirmed elapsed clock); otherwise
    // show active/latest thinking or retain the latest tool so the caption stays
    // aligned with current work instead of flickering blank or sticking on a completed bash call.
    for (let i = seg.actions.length - 1; i >= 0; i -= 1) {
      const act = seg.actions[i];
      if (act.kind === "tool_call" && act.status === "running") {
        const cap = formatActiveActionCaption(act);
        return {
          id: act.id,
          label: `${cap.verb}|${cap.detail}`,
          startedAt: act.startedAt,
        };
      }
    }
    const lastAct = seg.actions[seg.actions.length - 1];
    if (lastAct.kind === "thinking") {
      const cap = formatActiveThinkingCaption(lastAct);
      return {
        id: lastAct.id,
        label: `${cap.verb}|${cap.detail}`,
        startedAt: undefined,
      };
    }
    for (let i = seg.actions.length - 1; i >= 0; i -= 1) {
      const act = seg.actions[i];
      if (act.kind === "tool_call") {
        const cap = formatActiveActionCaption(act);
        return {
          id: act.id,
          label: `${cap.verb}|${cap.detail}`,
          startedAt: undefined,
        };
      }
    }
    return null;
  });

  // Track 5s hold window for active series label without clearing between fast calls,
  // and clear immediately when the series or turn finishes.
  $effect(() => {
    const latest = latestActiveSeriesTool;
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
        const current = latestActiveSeriesTool;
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

  function splitActiveSeriesCaption(encoded: string): { verb: string; detail: string } {
    const pipe = encoded.indexOf("|");
    if (pipe < 0) return { verb: "Выполняю", detail: encoded };
    return {
      verb: encoded.slice(0, pipe),
      detail: encoded.slice(pipe + 1),
    };
  }

  const MAX_STRIP_TICKS = 60;

  interface StripTick {
    readonly id: string;
    readonly kind: "think" | "act" | "agent" | "fault";
    readonly heightPx: number;
    readonly status: string;
  }

  function segmentTools(seg: XRayActionGroup): readonly XRayToolCall[] {
    return seg.actions.filter((a): a is XRayToolCall => a.kind === "tool_call");
  }

  function buildStripTicks(seg: XRayActionGroup): {
    readonly ticks: readonly StripTick[];
    readonly moreCount: number;
  } {
    const all: StripTick[] = [];
    for (const act of seg.actions) {
      if (act.kind === "thinking") {
        all.push({
          id: act.id,
          kind: "think",
          heightPx: 8,
          status: act.finished ? "completed" : "running",
        });
      } else {
        const isFailed = act.status === "failed";
        const isAgent =
          !isFailed && (act.category === "subagent" || Boolean(act.childStreamId));
        all.push({
          id: act.id,
          kind: isFailed ? "fault" : isAgent ? "agent" : "act",
          heightPx:
            seg.actions.length === 1
              ? 12
              : Math.min(16, toolBarHeightPx(act.id) + 1),
          status: act.status,
        });
      }
    }
    return {
      ticks: all.slice(0, MAX_STRIP_TICKS),
      moreCount: Math.max(0, all.length - MAX_STRIP_TICKS),
    };
  }

  function formatGroupActionSummary(seg: XRayActionGroup): string {
    const tools = segmentTools(seg);
    if (tools.length === 0) return seg.actionSummary;
    const categories: string[] = [];
    for (const t of tools) {
      const cat = resolveToolDisplayCategory(t);
      if (!categories.includes(cat)) categories.push(cat);
    }
    const noun = tools.length === 1 ? "action" : "actions";
    return `${tools.length} ${noun} · ${categories.join(", ")}`;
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

<article
  class="space-y-[12px] {isFirstTurn ? 'pb-[12px]' : 'pt-[22px] pb-[12px]'}"
  data-turn-id={turn.id}
>
  {#if primaryUserMessageId === null && turn.runtimeSettings}
    <div class="flex w-full flex-wrap items-center justify-end gap-y-1">
      <TurnSettingsPanel
        runtimeSettings={turn.runtimeSettings}
        showLabel={true}
      />
    </div>
  {/if}

  {#each turn.segments as segment, segIndex (segment.id)}
    {#if segment.kind === "user_message"}
      <UserMessageBubble
        segmentId={segment.id}
        message={segment.message}
        turnStatus={turn.status}
        turnRuntimeSettings={turn.runtimeSettings}
        isPrimaryTurnMessage={segment.message.id === primaryUserMessageId}
        {resolveAttachmentUrl}
        {onPreviewAttachment}
      />
    {:else if segment.kind === "action_group"}
      {@const expanded = isGroupExpanded(segment.id)}
      {@const isSeriesActive = activeSeriesSegmentId === segment.id}
      {@const stripTickData = buildStripTicks(segment)}
      {@const stripTicks = stripTickData.ticks}
      {@const isGroupRunningOnline = (segment.hasRunningAction || isSeriesActive) && isActiveTurn && !isOffline}
      {@const firstFailedTickId = stripTicks.find((t) => t.kind === "fault")?.id ?? null}
      {@const expandedEntries = expanded ? groupExpandedActions(segment.actions) : []}
      <!-- Inline X-Ray Action Strip (borderless ticks + summary directly on canvas) -->
      <div
        data-segment-id={segment.id}
        data-segment-kind="action_group"
        data-action-group-id={segment.id}
        class="min-w-0"
      >
        <button
          type="button"
          data-action-group-toggle="true"
          data-focus-id="group:{segment.id}"
          aria-expanded={expanded}
          onclick={() => toggleGroup(segment.id)}
          class="zavod-strip-head inline-flex max-w-full items-center gap-2 border-0 bg-transparent px-0 py-0.5 text-left cursor-pointer"
        >
          <span
            data-testid={isGroupRunningOnline ? "action-group-running-indicator" : undefined}
            data-active-wave={isGroupRunningOnline ? "true" : "false"}
            class="zavod-strip-ticks {isOffline ? 'is-offline' : ''}"
            aria-hidden="true"
          >
            {#if stripTicks.length > 0}
              {#each stripTicks as tick, tickIndex (tick.id)}
                {@const isFailedTick = tick.kind === "fault"}
                <span
                  data-series-bar-id={tick.id}
                  data-series-bar-status={tick.status}
                  data-tick-kind={tick.kind}
                  data-testid={isFailedTick && tick.id === firstFailedTickId
                    ? "action-group-error-indicator"
                    : undefined}
                  aria-label={isFailedTick && tick.id === firstFailedTickId
                    ? "Ошибка в действии"
                    : undefined}
                  style="height: {tick.heightPx}px; --tick-index: {tickIndex};"
                  class="zavod-tick {tick.kind === 'fault'
                    ? 'is-failed'
                    : tick.kind === 'think'
                      ? 'is-think'
                      : tick.kind === 'agent'
                        ? 'is-agent'
                        : ''} {!isFailedTick && isGroupRunningOnline
                    ? 'zavod-tick-active'
                    : ''}"
                ></span>
              {/each}
            {:else}
              <span
                style="height: 8px; --tick-index: 0;"
                class="zavod-tick is-think {segment.hasFailedAction
                  ? 'is-failed'
                  : isGroupRunningOnline
                    ? 'zavod-tick-active'
                    : ''}"
                data-testid={segment.hasFailedAction ? "action-group-error-indicator" : undefined}
              ></span>
            {/if}
          </span>
          {#if stripTickData.moreCount > 0}
            <span
              class="zavod-ticks-more {segment.hasFailedAction && firstFailedTickId === null
                ? 'is-failed'
                : ''}"
              data-testid={segment.hasFailedAction && firstFailedTickId === null
                ? "action-group-error-indicator"
                : undefined}
              aria-hidden="true"
            >+{stripTickData.moreCount}</span>
          {/if}

          <span class="zavod-strip-label min-w-0">{formatGroupActionSummary(segment)}</span>
        </button>

        {#if isSeriesActive && segment.actions.length > 0 && displayedSeriesTool}
          {@const caption = splitActiveSeriesCaption(displayedSeriesTool.label)}
          <div
            data-testid="active-tool-series"
            data-stale={isOffline ? "true" : "false"}
            class="zavod-active-series"
          >
            <span
              data-testid="active-series-label"
              data-tool-id={displayedSeriesTool.id}
              class="min-w-0 truncate"
            >
              <span class="font-normal text-[#bdbeb8]">{caption.verb}</span>
              {#if caption.detail}
                <span class="ml-1 font-medium text-[#deded8]">{caption.detail}</span>
              {/if}
            </span>
            {#if displayedSeriesClock}
              <span
                data-testid="active-series-clock"
                class="zavod-active-series-clock"
              >
                {displayedSeriesClock}
              </span>
            {/if}
            {#if isOffline}
              <span
                data-testid="active-series-stale"
                class="shrink-0 text-[12px] text-status-warning"
              >
                (последнее известное)
              </span>
            {/if}
          </div>
        {/if}

        {#if expanded}
          <div class="mt-2 ml-2 space-y-0.5 border-l border-[#ffffff14] pl-3">
            {#each expandedEntries as entry (entry.kind === "read_batch" ? entry.id : entry.action.id)}
              {#if entry.kind === "read_batch"}
                {@const batchOpen = Boolean(expandedReadBatches[entry.id])}
                {@const previewNames = entry.tools
                  .slice(0, 3)
                  .map((t) => extractToolDisplayPath(t))}
                {@const extraCount = entry.tools.length - previewNames.length}
                <div class="min-w-0" data-testid="read-batch-row">
                  <div class="flex min-w-0 items-center gap-2 rounded-[6px] px-1.5 py-1 text-[12.5px] hover:bg-[#f0ece009]">
                    <span class="flex w-3 shrink-0 items-center justify-center" aria-hidden="true">
                      <span class="h-[7px] w-[7px] rounded-full bg-[#5a5a55]"></span>
                    </span>
                    <span class="w-[50px] shrink-0 font-mono text-[11px] tracking-[0.06em] uppercase text-[#8b8b85]">
                      READ
                    </span>
                    <span class="min-w-0 flex-1 truncate font-mono text-[12px] leading-[1.45]">
                      <span class="text-[#e5e4de]">{formatRussianFileCount(entry.tools.length)}</span>
                      <span class="ml-1 text-[#8b8b85]">
                        · {previewNames.join(", ")}{extraCount > 0 ? ` +${extraCount}` : ""}
                      </span>
                    </span>
                    <button
                      type="button"
                      aria-expanded={batchOpen}
                      onclick={() => toggleReadBatch(entry.id)}
                      class="shrink-0 font-mono text-[11px] text-[#8e8e88] underline decoration-[#484842] underline-offset-[3px] transition-colors hover:text-[#ecebe6] hover:decoration-[#8e8e88] cursor-pointer"
                    >
                      {batchOpen ? "less" : "more"}
                    </button>
                  </div>
                  {#if batchOpen}
                    <div class="mt-0.5 ml-4 space-y-0.5 border-l border-[#ffffff10] pl-2.5">
                      {#each entry.tools as readTool (readTool.id)}
                        <ToolCallRow
                          tool={readTool}
                          childStream={findStream(readTool.childStreamId)}
                          isTurnActive={isActiveTurn}
                          {isOffline}
                          {serverTimeOffsetMs}
                          {nowMs}
                          ancestorStreamIds={nextAncestorStreamIds}
                          {readingState}
                          {streamAddress}
                          {onInspectSubagent}
                        />
                      {/each}
                    </div>
                  {/if}
                </div>
              {:else if entry.action.kind === "thinking"}
                <div class="py-1" data-action-id={entry.action.id}>
                  <div class="flex items-start gap-2">
                    <Sparkles class="mt-0.5 h-3 w-3 shrink-0 text-text-faint" />
                    <p class="whitespace-pre-wrap break-words text-xs italic leading-relaxed text-text-muted">
                      {entry.action.text}
                      {#if !entry.action.finished && isActiveTurn && !isOffline}
                        <span class="ml-1 inline-block h-2.5 w-1 animate-pulse bg-text-muted align-middle"></span>
                      {/if}
                    </p>
                  </div>
                </div>
              {:else}
                <ToolCallRow
                  tool={entry.action}
                  childStream={findStream(entry.action.childStreamId)}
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
                      {onPreviewAttachment}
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
      {@const isEarlierAssistant = turn.segments
        .slice(segIndex + 1)
        .some((s) => s.kind === "action_group")}
      <div
        data-segment-id={segment.id}
        data-segment-kind="assistant_message"
        data-message-id={msg.id}
        class="min-w-0"
      >
        {#if msg.text}
          <MarkdownBody
            content={msg.text}
            class={isEarlierAssistant ? "text-[#b9bab4]" : "text-[#ecebe6]"}
            {onOpenFileLink}
          />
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
    <div class="zavod-active-series" role="status">
      <span class="h-[7px] w-[7px] shrink-0 rounded-full bg-[#4fd69c] animate-pulse" aria-hidden="true"></span>
      <span class="font-normal text-[#bdbeb8]">Думаю</span>
    </div>
  {/if}

  <!-- Turn footer (errors / interrupted / uncertain only; usage lives in Usage tab & Work footer) -->
  {#if turn.status === "failed" || turn.status === "interrupted" || turn.status === "uncertain"}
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
    </div>
  {/if}
</article>

<style>
  .zavod-strip-head {
    background: transparent;
    border: 0;
    box-shadow: none;
    color: #b4b2aa;
    font: 400 13px/20px var(--font-sans);
  }

  .zavod-strip-head:is(:hover, :active, :focus) {
    background: transparent;
    border-color: transparent;
    box-shadow: none;
  }

  .zavod-strip-head:hover .zavod-strip-label {
    color: #f2f1ec;
  }

  .zavod-strip-ticks {
    display: inline-flex;
    align-items: center;
    gap: 2px;
    height: 18px;
    max-width: 55%;
    overflow: hidden;
    flex-shrink: 0;
  }

  .zavod-tick {
    width: 3px;
    border-radius: 1px;
    flex-shrink: 0;
    --tick-base: 1;
    background-color: #5a5852;
    opacity: calc(var(--tick-base) * var(--wave, 1));
  }

  .zavod-tick.is-think {
    --tick-base: 0.5;
    background-color: #85837b;
  }

  .zavod-tick.is-agent {
    --tick-base: 0.6;
    background-color: var(--lamp-run, #4fd69c);
  }

  .zavod-tick.is-failed {
    --tick-base: 1;
    background-color: var(--lamp-fault, #ef6b60);
    opacity: 1;
    animation: none;
  }

  .zavod-strip-ticks.is-offline .zavod-tick:not(.is-failed) {
    animation: none;
    opacity: 0.48;
  }

  .zavod-ticks-more {
    font-family: var(--font-mono);
    color: #85837b;
    font-size: 10.5px;
    line-height: 1;
    flex-shrink: 0;
  }

  .zavod-ticks-more.is-failed {
    color: var(--lamp-fault, #ef6b60);
  }

  .zavod-strip-label {
    flex: 0 1 auto;
    overflow-wrap: anywhere;
    color: #bdbeb8;
    transition: color 120ms ease;
  }

  .zavod-strip-label::after {
    content: "";
    display: inline-block;
    box-sizing: border-box;
    width: 7px;
    height: 7px;
    border: solid #aaa9a2;
    border-width: 1px 1px 0 0;
    transform: rotate(45deg);
    opacity: 0.85;
    flex: none;
    margin-left: 9px;
    margin-right: 4px;
    vertical-align: 2px;
    transition: transform 140ms ease;
  }

  .zavod-strip-head[aria-expanded="true"] .zavod-strip-label::after {
    transform: rotate(135deg) translate(-1px, 1px);
  }

  .zavod-active-series {
    display: flex;
    align-items: baseline;
    gap: 10px;
    height: 24px;
    min-width: 0;
    margin-top: 2px;
    font: 400 14px/21px var(--font-sans);
    color: #bdbeb8;
    white-space: nowrap;
  }

  .zavod-active-series-clock {
    flex: none;
    border-left: 1px solid #484842;
    padding-left: 10px;
    font: 400 13px/21px var(--font-sans);
    font-variant-numeric: tabular-nums;
    color: #aaa9a2;
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-strip-label,
    .zavod-strip-label::after {
      transition: none;
    }
    .zavod-tick:global(.zavod-tick-active):not(.is-failed) {
      animation: none;
      opacity: 1;
      background-color: var(--lamp-run, #4fd69c);
    }
  }
</style>
