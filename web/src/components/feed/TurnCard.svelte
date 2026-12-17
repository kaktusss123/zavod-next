<script lang="ts">
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import Sparkles from "lucide-svelte/icons/sparkles";
  import { onDestroy, untrack } from "svelte";
  import type { AttachmentRef, Stream, StreamEvent } from "../../gen/client.js";
  import {
    ActiveSeriesLabelTracker,
    toolBarHeightPx,
    type ActiveSeriesToolRef,
  } from "../../lib/activeToolSeries.js";
  import { withAncestorStreamId } from "../../lib/childVerdict.js";
  import { ClipboardCopyController } from "../../lib/clipboardCopy.svelte.js";
  import { formatMessageTime } from "../../lib/deliveryPresentation.js";
  import { answerBlocks } from "../../lib/markdown.js";
  import {
    computeConfirmedElapsedMs,
    formatElapsedClock,
  } from "../../lib/serverClock.js";
  import {
    extractSubagentDescriptor,
    extractToolDisplayPath,
    formatRussianFileCount,
    groupExpandedActions,
    isSubagentLaunchTool,
    resolveToolDisplayCategory,
    selectActiveSeriesEntry,
    type ActiveSeriesSelection,
  } from "../../lib/toolPresentation.js";
  import { syncWaveAnimation } from "../../lib/waveSync.js";
  import {
    formatRussianStepCount,
    type XRayActionGroup,
    type XRayToolCall,
    type XRayTurn,
    type XRayTurnSegment,
  } from "../../lib/xray.js";
  import type {
    ReadingStateStore,
    ReadingStreamAddress,
  } from "../../stores/readingState.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import CrossfadeCaption from "../ui/CrossfadeCaption.svelte";
  import Icon from "../ui/Icon.svelte";
  import MarkdownBody from "../ui/MarkdownBody.svelte";
  import CompactionDivider from "./CompactionDivider.svelte";
  import DialogHistoryCard from "./DialogHistoryCard.svelte";
  import StreamFeed from "./StreamFeed.svelte";
  import SubagentWakeDivider from "./SubagentWakeDivider.svelte";
  import ToolCallRow from "./ToolCallRow.svelte";
  import TurnSettingsPanel from "./TurnSettingsPanel.svelte";
  import UpdateResumeDivider from "./UpdateResumeDivider.svelte";
  import UserMessageBubble from "./UserMessageBubble.svelte";
  import VisualizationFrame from "./VisualizationFrame.svelte";

  const OPEN_DIALOG_STATES = new Set(["pending", "answering", "uncertain"]);

  interface FoldPartition {
    readonly segments: readonly XRayTurnSegment[];
    readonly workStartIndex: number;
    readonly finalAssistantIndex: number;
    readonly priorWorkSegments: readonly XRayTurnSegment[];
  }

  function parseTimestampMs(ts?: string): number | null {
    if (!ts) return null;
    const ms = Date.parse(ts);
    return Number.isFinite(ms) ? ms : null;
  }

  function hasOpenDialogInTurn(
    turn: XRayTurn,
    allEvents?: readonly StreamEvent[],
    streamId?: string,
  ): boolean {
    for (const seg of turn.segments) {
      if (seg.kind === "dialog_series") {
        if (seg.entries.some((entry) => OPEN_DIALOG_STATES.has(entry.state))) {
          return true;
        }
      }
    }

    if (turn.eventMeta !== undefined) {
      return turn.eventMeta.hasOpenDialog;
    }

    if (turn.turnId && allEvents && allEvents.length > 0) {
      const latestStateByRequest = Object.create(null) as Record<string, string>;
      for (const ev of allEvents) {
        if (ev.payload.kind !== "dialog") continue;
        if (ev.turnId !== turn.turnId) continue;
        if (streamId && ev.streamId !== streamId) continue;
        latestStateByRequest[ev.payload.dialog.requestId] = ev.payload.dialog.state;
      }
      for (const state of Object.values(latestStateByRequest)) {
        if (OPEN_DIALOG_STATES.has(state)) return true;
      }
    }

    return false;
  }

  function computeTurnDurationSeconds(
    turn: XRayTurn,
    allEvents: readonly StreamEvent[] | undefined,
    workStartIndex: number,
    streamId?: string,
  ): number | null {
    let startMs = parseTimestampMs(turn.startedAt);
    let endMs: number | null = null;

    const recordStartMs = (ms: number | null) => {
      if (ms !== null && (startMs === null || ms < startMs)) {
        startMs = ms;
      }
    };
    const recordEndMs = (ms: number | null) => {
      if (ms !== null && (endMs === null || ms > endMs)) {
        endMs = ms;
      }
    };
    const recordStart = (ts?: string) => recordStartMs(parseTimestampMs(ts));
    const recordEnd = (ts?: string) => recordEndMs(parseTimestampMs(ts));

    if (turn.eventMeta !== undefined) {
      recordStartMs(turn.eventMeta.earliestEventAtMs);
      recordEndMs(turn.eventMeta.completedEventAtMs);
    } else if (turn.turnId && allEvents && allEvents.length > 0) {
      for (const ev of allEvents) {
        if (ev.turnId !== turn.turnId) continue;
        if (streamId && ev.streamId !== streamId) continue;
        recordStart(ev.createdAt);
        if (
          ev.payload.kind === "turn" &&
          ev.payload.status === "completed" &&
          !ev.payload.deliveryAttemptId
        ) {
          recordEnd(ev.createdAt);
        }
      }
    }

    for (let i = 0; i < turn.segments.length; i += 1) {
      const seg = turn.segments[i];
      const isWorkOrAfter = i >= workStartIndex;
      if (seg.kind === "user_message" || seg.kind === "assistant_message") {
        recordStart(seg.message.createdAt);
        if (isWorkOrAfter) recordEnd(seg.message.createdAt);
      } else if (seg.kind === "action_group") {
        for (const act of seg.actions) {
          recordStart(act.createdAt);
          if (act.kind === "tool_call") {
            recordStart(act.startedAt);
            if (isWorkOrAfter) recordEnd(act.startedAt);
          }
          if (isWorkOrAfter) recordEnd(act.createdAt);
        }
      } else if (seg.kind === "dialog_series") {
        for (const entry of seg.entries) {
          recordStart(entry.createdAt);
          if (isWorkOrAfter) {
            recordEnd(entry.createdAt);
            recordEnd(entry.resolvedAt);
          }
        }
      } else if (seg.kind === "compaction") {
        recordStart(seg.createdAt);
        if (isWorkOrAfter) {
          recordEnd(seg.createdAt);
        }
      }
    }

    if (startMs === null || endMs === null || endMs < startMs) return null;
    return (endMs - startMs) / 1000;
  }

  function formatWorkDurationLabel(durationSec: number | null): string {
    if (durationSec === null || !Number.isFinite(durationSec) || durationSec < 0) {
      return "Подробности работы";
    }
    const totalSec = Math.floor(durationSec);
    if (totalSec === 0) {
      return "Работа заняла меньше секунды";
    }
    const h = Math.floor(totalSec / 3600);
    const m = Math.floor((totalSec % 3600) / 60);
    const s = totalSec % 60;
    const parts = [
      h ? `${h} ч` : "",
      m ? `${m} мин` : "",
      s ? `${s} с` : "",
    ].filter(Boolean);
    return `Работа заняла ${parts.join(" ")}`;
  }

  function selectionIntersectsElement(sel: Selection, el: HTMLElement): boolean {
    if (sel.anchorNode && el.contains(sel.anchorNode)) return true;
    if (sel.focusNode && el.contains(sel.focusNode)) return true;
    if (sel.rangeCount > 0) {
      const range = sel.getRangeAt(0);
      if (el.contains(range.startContainer) || el.contains(range.endContainer)) {
        return true;
      }
      if (typeof range.intersectsNode === "function") {
        try {
          if (range.intersectsNode(el)) return true;
        } catch {
          // Ignore detached or cross-document ranges.
        }
      }
    }
    return false;
  }

  function hasFocusOrSelectionInSegments(
    root: HTMLElement,
    segmentIds: ReadonlySet<string>,
  ): boolean {
    if (segmentIds.size === 0 || typeof document === "undefined") return false;

    const active = document.activeElement;
    if (active instanceof HTMLElement && root.contains(active)) {
      const segEl = active.closest<HTMLElement>("[data-segment-id]");
      if (segEl && segEl.dataset.segmentId && segmentIds.has(segEl.dataset.segmentId)) {
        return true;
      }
    }

    const sel = typeof window !== "undefined" ? window.getSelection() : null;
    if (sel && !sel.isCollapsed) {
      for (const segEl of root.querySelectorAll<HTMLElement>("[data-segment-id]")) {
        const segId = segEl.dataset.segmentId;
        if (segId && segmentIds.has(segId) && selectionIntersectsElement(sel, segEl)) {
          return true;
        }
      }
    }

    return false;
  }

  interface Props {
    turn: XRayTurn;
    streams: readonly Stream[];
    allEvents: readonly StreamEvent[];
    getStreamEvents?: (streamId: string) => readonly StreamEvent[];
    isFirstTurn?: boolean;
    isActiveTurn?: boolean;
    hideWaitingPlaceholder?: boolean;
    isOffline?: boolean;
    serverTimeOffsetMs?: number;
    ancestorStreamIds?: ReadonlySet<string>;
    readingState?: ReadingStateStore;
    streamAddress?: ReadingStreamAddress | null;
    defaultActionGroupExpanded?: boolean;
    compact?: boolean;
    forceUnfold?: boolean;
    onFoldToggle?: (expanded: boolean) => void;
    onInspectSubagent?: (streamId: string) => void;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
    resolveAttachmentUrl?: (att: AttachmentRef) => string | null;
    onPreviewAttachment?: (att: AttachmentRef, triggerEl: HTMLElement | null) => void;
  }

  let {
    turn,
    streams,
    allEvents,
    getStreamEvents,
    isFirstTurn = true,
    isActiveTurn = false,
    hideWaitingPlaceholder = false,
    isOffline = false,
    serverTimeOffsetMs = 0,
    ancestorStreamIds,
    readingState,
    streamAddress = null,
    defaultActionGroupExpanded = false,
    compact = false,
    forceUnfold = false,
    onFoldToggle,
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
  const clipboard = new ClipboardCopyController();
  let displayedSeriesTool = $state<ActiveSeriesToolRef | null>(null);

  let articleEl = $state<HTMLElement | null>(null);
  let foldUserOverride = $state<boolean | null>(null);
  let autoCollapseBlocked = $state(false);
  let lastFoldTurnId: string | null = null;
  let prevCanFoldWork = false;
  let prevHasExplicitlyExpandedPriorGroup = false;

  onDestroy(() => {
    clipboard.destroy();
  });

  function toggleReadBatch(batchId: string): void {
    expandedReadBatches = {
      ...expandedReadBatches,
      [batchId]: !expandedReadBatches[batchId],
    };
  }

  const primaryUserMessageId = $derived(
    turn.userMessages.find((msg) => msg.inputMode !== "steer")?.id ?? null,
  );
  const standaloneSettings = $derived(primaryUserMessageId === null && turn.runtimeSettings);

  const hasSinglePrimaryUserMessage = $derived(
    turn.turnId !== undefined &&
      turn.userMessages.filter((msg) => msg.inputMode !== "steer").length === 1,
  );

  let hasAgentActivity = $derived(
    turn.segments.some(
      (seg) => seg.kind === "action_group" || seg.kind === "assistant_message",
    ),
  );

  const turnHasObservedExecution = $derived(
    hasAgentActivity ||
      turn.segments.some((seg) => seg.kind === "dialog_series"),
  );

  const foldPartition = $derived.by<FoldPartition | null>(() => {
    if (turn.status !== "completed" || isActiveTurn) return null;
    if (
      hasOpenDialogInTurn(
        turn,
        turn.eventMeta !== undefined ? undefined : allEvents,
        streamAddress?.streamId,
      )
    ) {
      return null;
    }

    let finalAssistantIndex = -1;
    for (let i = turn.segments.length - 1; i >= 0; i -= 1) {
      if (turn.segments[i].kind === "assistant_message") {
        finalAssistantIndex = i;
        break;
      }
    }
    if (finalAssistantIndex < 0) return null;

    // A turn whose last assistant message is followed by another action group
    // has no final summary answer to anchor the fold.
    let segments = turn.segments;
    const tail = segments.slice(finalAssistantIndex + 1);
    if (tail.some((s) => s.kind === "action_group")) return null;

    // A late compaction report belongs with the work, even when it follows
    // the answer. Keep the original event order in the underlying turn.
    const isCompletedCompaction = (s: XRayTurnSegment) => s.kind === "compaction" && !s.running;
    const completed = tail.filter(isCompletedCompaction);
    if (completed.length > 0) {
      segments = [
        ...segments.slice(0, finalAssistantIndex),
        ...completed,
        segments[finalAssistantIndex],
        ...tail.filter((s) => !isCompletedCompaction(s)),
      ];
      finalAssistantIndex += completed.length;
    }
    const workStartIndex = segments.findIndex((s) => s.kind !== "user_message");
    if (workStartIndex < 0 || workStartIndex >= finalAssistantIndex) return null;

    const priorWorkSegments = segments.slice(workStartIndex, finalAssistantIndex);
    const hasPriorWork = priorWorkSegments.some(
      (seg) => seg.kind === "action_group" || seg.kind === "assistant_message" || seg.kind === "compaction",
    );
    if (!hasPriorWork) return null;

    return {
      segments,
      workStartIndex,
      finalAssistantIndex,
      priorWorkSegments,
    };
  });

  const hasExplicitlyExpandedPriorGroup = $derived.by(() => {
    if (!foldPartition) return false;
    for (const seg of foldPartition.priorWorkSegments) {
      if (seg.kind !== "action_group") continue;
      const override =
        readingState && streamAddress
          ? readingState.getGroupOverride(streamAddress, seg.id)
          : localGroupOverrides[seg.id];
      if (override === true) return true;
    }
    return false;
  });

  // Preserve active focus/selection inside prior work segments when a live turn
  // transitions to completed, avoiding disruptive auto-collapse mid-reading.
  $effect.pre(() => {
    const currentTurnId = turn.id;
    const partition = foldPartition;
    const canFold = partition !== null;
    const expandedPrior = hasExplicitlyExpandedPriorGroup;

    if (lastFoldTurnId !== currentTurnId) {
      lastFoldTurnId = currentTurnId;
      foldUserOverride = null;
      autoCollapseBlocked = false;
      prevCanFoldWork = canFold;
      prevHasExplicitlyExpandedPriorGroup = expandedPrior;
      return;
    }

    if (
      expandedPrior &&
      !prevHasExplicitlyExpandedPriorGroup &&
      foldUserOverride === false
    ) {
      foldUserOverride = null;
    }

    if (canFold && !prevCanFoldWork) {
      const blocked = untrack(() => {
        if (expandedPrior) return true;
        if (!articleEl) return false;
        const priorIds = new Set(partition.priorWorkSegments.map((s) => s.id));
        return hasFocusOrSelectionInSegments(articleEl, priorIds);
      });
      if (blocked) {
        autoCollapseBlocked = true;
      }
    } else if (!canFold) {
      autoCollapseBlocked = false;
    }

    prevCanFoldWork = canFold;
    prevHasExplicitlyExpandedPriorGroup = expandedPrior;
  });

  const isFoldExpanded = $derived.by(() => {
    if (!foldPartition) return true;
    if (forceUnfold) return true;
    if (foldUserOverride !== null) return foldUserOverride;
    if (defaultActionGroupExpanded) return true;
    if (hasExplicitlyExpandedPriorGroup) return true;
    if (autoCollapseBlocked) return true;
    return false;
  });

  // Avoid stacking two separators when the last visible work item is a compaction.
  const showFoldDivider = $derived(
    !isFoldExpanded || foldPartition?.priorWorkSegments.at(-1)?.kind !== "compaction",
  );

  const workDurationLabel = $derived.by(() => {
    if (!foldPartition) return "";
    const durationSec = computeTurnDurationSeconds(
      turn,
      turn.eventMeta !== undefined ? undefined : allEvents,
      foldPartition.workStartIndex,
      streamAddress?.streamId,
    );
    return formatWorkDurationLabel(durationSec);
  });

  // Both sticky buttons sit at the top of their own container in normal flow.
  // Restore that position before removing content, including any header above it.
  function anchorBeforeCollapse(button: HTMLElement): void {
    const scroll = button.closest<HTMLElement>(".virtual-scroll-region");
    if (!scroll || !button.parentElement) return;
    // A group at its bottom edge may already be sliding behind the work header.
    const inset = Number.parseFloat(getComputedStyle(button).top) || 0;
    const top = Math.max(button.getBoundingClientRect().top, scroll.getBoundingClientRect().top + inset);
    const delta = button.parentElement.getBoundingClientRect().top - top;
    if (delta < 0) scroll.scrollTop = Math.max(0, scroll.scrollTop + delta);
  }

  function toggleWorkFold(button: HTMLElement): void {
    const next = !isFoldExpanded;
    foldUserOverride = next;
    onFoldToggle?.(next);
    // A plan jump releases the fold on click, but an active search still keeps it open.
    if (!isFoldExpanded) anchorBeforeCollapse(button);
  }

  // Group labels can wrap. Tool jumps and inline streams share the space below the header.
  function trackGroupHeader(content: HTMLElement) {
    const header = content.parentElement?.querySelector<HTMLElement>(":scope > [data-action-group-toggle]");
    if (!header) return;
    const measure = () => {
      content.style.setProperty("--strip-height", `${header.getBoundingClientRect().height}px`);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(header);
    return { destroy: () => observer.disconnect() };
  }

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

  const activeSeriesSelection = $derived.by<ActiveSeriesSelection | null>(() => {
    if (!isActiveTurn || !activeSeriesSegmentId) return null;
    const seg = turn.segments.find(
      (s): s is XRayActionGroup =>
        s.kind === "action_group" && s.id === activeSeriesSegmentId,
    );
    if (!seg || seg.actions.length === 0) return null;
    return selectActiveSeriesEntry(seg.actions);
  });

  const latestActiveSeriesTool = $derived.by<ActiveSeriesToolRef | null>(() => {
    if (!activeSeriesSelection) return null;
    return {
      id: activeSeriesSelection.id,
      label: activeSeriesSelection.label,
      startedAt: activeSeriesSelection.startedAt,
    };
  });

  const activeExtraRunningCount = $derived(
    activeSeriesSelection?.extraRunningCount ?? 0,
  );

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
    const maxTicks = compact ? 10 : MAX_STRIP_TICKS;
    const all: StripTick[] = [];
    for (const act of seg.actions) {
      if (all.length === maxTicks) break;
      if (act.kind === "thinking") {
        all.push({
          id: act.id,
          kind: "think",
          heightPx: 8,
          status: act.finished ? "completed" : "running",
        });
      } else {
        const isFailed = act.status === "failed";
        const isAgent = !isFailed && isSubagentLaunchTool(act);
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
      ticks: all,
      moreCount: Math.max(0, seg.actions.length - all.length),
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
    return `${formatRussianStepCount(seg.actions.length)} · ${categories.join(", ")}`;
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

  function toggleGroup(groupId: string, triggerEl?: HTMLElement | null): void {
    const next = !isGroupExpanded(groupId);
    if (!next && triggerEl) anchorBeforeCollapse(triggerEl);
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
  bind:this={articleEl}
  class:expanded-work={foldPartition !== null && isFoldExpanded}
  class="{compact
    ? 'zavod-turn-compact space-y-2 ' + (isFirstTurn ? 'pb-2' : 'pt-3 pb-2')
    : 'space-y-[0.75rem] ' + (isFirstTurn ? 'pb-[0.75rem]' : 'pt-[1.375rem] pb-[0.75rem]')}"
  data-turn-id={turn.id}
>
  {#if standaloneSettings}
    <div class="flex w-full flex-wrap items-center justify-end gap-y-1">
      <TurnSettingsPanel
        runtimeSettings={standaloneSettings}
        showLabel={true}
      />
    </div>
  {/if}

  <!-- Recreate compaction rows on folding so keyed reordering never detaches an answer iframe. -->
  {#each foldPartition?.segments ?? turn.segments as segment, segIndex (segment.kind === "compaction" && foldPartition ? `work-${segment.id}` : segment.id)}
    {#if foldPartition && segIndex === foldPartition.workStartIndex}
      <!-- Span only the work rows without reparenting focused controls or answer frames. -->
      <div
        class="fold-track"
        style:grid-row={`${segIndex + (standaloneSettings ? 2 : 1)} / span ${foldPartition.priorWorkSegments.length}`}
      >
        <button
          type="button"
          data-testid="turn-summary-fold"
          aria-expanded={isFoldExpanded}
          onclick={(e) => toggleWorkFold(e.currentTarget)}
          class="fold-btn"
        >
          {workDurationLabel}
        </button>
      </div>
    {/if}
    {#if showFoldDivider && foldPartition && segIndex === foldPartition.finalAssistantIndex}
      <div
        aria-hidden="true"
        data-testid="turn-fold-divider"
        class="fold-divider"
      ></div>
    {/if}
    {@const isPriorWorkSegment =
      foldPartition !== null &&
      segment.kind !== "user_message" &&
      segIndex >= foldPartition.workStartIndex &&
      segIndex < foldPartition.finalAssistantIndex}
    {#if !isPriorWorkSegment || isFoldExpanded}
    <div
      class="min-w-0 {isPriorWorkSegment ? 'fold-work-seg' : ''}"
      data-fold-work-segment={isPriorWorkSegment ? "true" : undefined}
    >
    {#if segment.kind === "user_message"}
      {@const isPrimary = segment.message.id === primaryUserMessageId}
      {@const primaryExecutionObserved =
        isPrimary && hasSinglePrimaryUserMessage && turnHasObservedExecution}
      {#if segment.message.origin === "update_resume"}
        <UpdateResumeDivider
          segmentId={segment.id}
          message={segment.message}
          turnStatus={turn.status}
          turnHasAgentActivity={primaryExecutionObserved}
        />
      {:else if segment.message.origin === "subagent_wake"}
        <SubagentWakeDivider
          segmentId={segment.id}
          message={segment.message}
          turnStatus={turn.status}
          turnHasAgentActivity={primaryExecutionObserved}
        />
      {:else}
        <UserMessageBubble
          segmentId={segment.id}
          message={segment.message}
          turnStatus={turn.status}
          turnRuntimeSettings={turn.runtimeSettings}
          isPrimaryTurnMessage={isPrimary}
          turnHasAgentActivity={primaryExecutionObserved}
          {resolveAttachmentUrl}
          {onPreviewAttachment}
        />
      {/if}
    {:else if segment.kind === "action_group"}
      {@const expanded = isGroupExpanded(segment.id)}
      {@const isSeriesActive = activeSeriesSegmentId === segment.id}
      {@const stripTickData = buildStripTicks(segment)}
      {@const stripTicks = stripTickData.ticks}
      {@const isGroupRunningOnline = (segment.hasRunningAction || isSeriesActive) && isActiveTurn && !isOffline}
      {@const firstFailedTickId = stripTicks.find((t) => t.kind === "fault")?.id ?? null}
      {@const expandedEntries = expanded ? groupExpandedActions(segment.actions) : []}
      {@const collapsedSubagents = !expanded
        ? segment.actions.filter(
            (a): a is XRayToolCall =>
              a.kind === "tool_call" && isSubagentLaunchTool(a),
          )
        : []}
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
          data-sticky-spoiler={expanded ? "true" : undefined}
          data-focus-id="group:{segment.id}"
          aria-expanded={expanded}
          onclick={(e) => toggleGroup(segment.id, e.currentTarget)}
          class="zavod-strip-head max-w-full items-center gap-2 border-0 text-left cursor-pointer {expanded
            ? 'sticky z-10 flex w-full py-1.5'
            : 'inline-flex bg-transparent px-0 py-0.5'}"
        >
          <span
            use:syncWaveAnimation={{
              active: isGroupRunningOnline,
              animationName: "zavod-tick-wave",
              count: stripTicks.length,
            }}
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
                        : ''} {isGroupRunningOnline
                    ? 'zavod-tick-active'
                    : ''}"
                ></span>
              {/each}
            {:else}
              <span
                style="height: 8px; --tick-index: 0;"
                class="zavod-tick is-think {segment.hasFailedAction
                  ? 'is-failed'
                  : ''} {isGroupRunningOnline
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

          <span class="zavod-strip-label min-w-0 {compact ? 'truncate' : ''}">{formatGroupActionSummary(segment)}</span>
          <span class="zavod-strip-chevron" aria-hidden="true"></span>
        </button>

        {#if isSeriesActive && segment.actions.length > 0 && displayedSeriesTool}
          <div
            data-testid="active-tool-series"
            data-stale={isOffline ? "true" : "false"}
            class="zavod-active-series"
          >
            <CrossfadeCaption
              text={displayedSeriesTool.label}
              inline={true}
              testId="active-series-label"
              dataToolId={displayedSeriesTool.id}
            >
              {#snippet renderText(encoded)}
                {@const caption = splitActiveSeriesCaption(encoded)}
                <span class="font-normal text-[#bdbeb8]">{caption.verb}</span>
                {#if caption.detail}
                  <span class="ml-1 font-medium text-[#deded8]">{caption.detail}</span>
                {/if}
              {/snippet}
            </CrossfadeCaption>
            {#if activeExtraRunningCount > 0}
              <span
                data-testid="active-series-more"
                class="zavod-active-series-more"
              >
                ещё {activeExtraRunningCount}
              </span>
            {/if}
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
                class="shrink-0 text-[0.75rem] text-status-warning"
              >
                (последнее известное)
              </span>
            {/if}
          </div>
        {/if}

        {#if !expanded && collapsedSubagents.length > 0}
          <div class="mt-2 space-y-1.5" data-testid="collapsed-subagent-cards">
            {#each collapsedSubagents as subTool (subTool.id)}
              {@const child = findStream(subTool.childStreamId)}
              {@const desc = extractSubagentDescriptor(subTool, child?.title)}
              {@const childRunning = child?.status === "running"}
              {@const rawRunning = subTool.status === "running" || childRunning}
              {@const subRunning =
                !isOffline &&
                (childRunning || (subTool.status === "running" && isActiveTurn))}
              {@const subPendingDialog = Boolean(child?.hasPendingDialog && subRunning)}
              {@const subFailed =
                subTool.status === "failed" || child?.status === "failed"}
              {@const subInterrupted = child?.status === "interrupted"}
              {@const subUnfinished = rawRunning && !subRunning}
              {@const shortId = subTool.childStreamId
                ? subTool.childStreamId.slice(-8)
                : null}
              <button
                type="button"
                data-testid="feed-subagent-card"
                data-tool-call-id={subTool.id}
                data-pending-dialog={subPendingDialog ? "true" : undefined}
                onclick={() => {
                  if (subTool.childStreamId && onInspectSubagent) {
                    onInspectSubagent(subTool.childStreamId);
                  } else {
                    toggleGroup(segment.id);
                  }
                }}
                class="flex w-full items-start gap-2.5 rounded-[0.5rem] border border-[rgba(240,236,224,0.1)] bg-[#141413] px-3 py-2 text-left transition-colors hover:border-[rgba(240,236,224,0.2)] hover:bg-[#191917] cursor-pointer"
              >
                <span class="mt-[0.3125rem] flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
                  {#if subPendingDialog}
                    <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#ffc658] animate-pulse"></span>
                  {:else if subRunning}
                    <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#4fd69c] animate-pulse"></span>
                  {:else if subFailed}
                    <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#ef6b60]"></span>
                  {:else if subInterrupted}
                    <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#e6b36b]"></span>
                  {:else if subUnfinished}
                    <span class="h-[0.4375rem] w-[0.4375rem] rounded-full border border-[#e6b36b] bg-transparent"></span>
                  {:else}
                    <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#73726c]"></span>
                  {/if}
                </span>
                <span class="min-w-0 flex-1">
                  <span class="flex items-center gap-2">
                    <span class="truncate text-[0.8125rem] font-medium text-[#ecebe6]">
                      {desc.role}
                    </span>
                    {#if shortId}
                      <span class="shrink-0 rounded-[0.25rem] bg-[rgba(240,236,224,0.06)] px-1.5 py-0.5 font-mono text-[0.65625rem] text-[#9a9992]">
                        {shortId}
                      </span>
                    {/if}
                    <span class="ml-auto shrink-0 font-mono text-[0.6875rem] {subPendingDialog
                      ? 'text-[#ffc658]'
                      : subRunning
                        ? 'text-[#4fd69c]'
                        : subFailed
                          ? 'text-[#ef6b60]'
                          : subInterrupted || subUnfinished
                            ? 'text-[#e6b36b]'
                            : 'text-[#8e8e88]'}">
                      {subPendingDialog
                        ? "ждёт подтверждения"
                        : subRunning
                          ? "в работе"
                          : subFailed
                            ? "ошибка"
                            : subInterrupted
                              ? "прервано"
                              : subUnfinished
                                ? "не завершено"
                                : "готово"}
                    </span>
                  </span>
                  {#if desc.task}
                    <span class="mt-0.5 block truncate text-[0.75rem] text-[#9a9992]">
                      {desc.task}
                    </span>
                  {/if}
                </span>
              </button>
            {/each}
          </div>
        {/if}

        {#if expanded}
          <div use:trackGroupHeader class="group-actions mt-2 ml-2 space-y-0.5 border-l border-[#ffffff14] pl-3">
            {#each expandedEntries as entry (entry.kind === "read_batch" ? entry.id : entry.action.id)}
              {#if entry.kind === "read_batch"}
                {@const batchOpen = Boolean(expandedReadBatches[entry.id])}
                {@const previewNames = entry.tools
                  .slice(0, 3)
                  .map((t) => extractToolDisplayPath(t))}
                {@const extraCount = entry.tools.length - previewNames.length}
                <div class="min-w-0" data-testid="read-batch-row">
                  <div class="flex min-w-0 items-center gap-2 rounded-[0.375rem] px-1.5 py-1 text-[0.78125rem] hover:bg-[#f0ece009]">
                    <span class="flex w-3 shrink-0 items-center justify-center" aria-hidden="true">
                      <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#5a5a55]"></span>
                    </span>
                    <span class="w-[3.125rem] shrink-0 font-mono text-[0.6875rem] tracking-[0.06em] uppercase text-[#8b8b85]">
                      READ
                    </span>
                    <span class="min-w-0 flex-1 truncate font-mono text-[0.75rem] leading-[1.45]">
                      <span class="text-[#e5e4de]">{formatRussianFileCount(entry.tools.length)}</span>
                      <span class="ml-1 text-[#8b8b85]">
                        · {previewNames.join(", ")}{extraCount > 0 ? ` +${extraCount}` : ""}
                      </span>
                    </span>
                    <button
                      type="button"
                      aria-expanded={batchOpen}
                      onclick={() => toggleReadBatch(entry.id)}
                      class="shrink-0 font-mono text-[0.6875rem] text-[#8e8e88] underline decoration-[#484842] underline-offset-[3px] transition-colors hover:text-[#ecebe6] hover:decoration-[#8e8e88] cursor-pointer"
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
                    {@const extChild = findStream(childId)}
                    {#if extChild?.targetSessionId}
                      <div
                        data-testid="external-subagent-link-card"
                        data-stream-id={childId}
                        class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-[rgba(240,236,224,0.1)] bg-[#141413] px-3 py-2 text-xs text-[#ecebe6]"
                      >
                        <div class="min-w-0 space-y-0.5">
                          <div class="flex flex-wrap items-center gap-1.5">
                            <span class="truncate font-medium">
                              {extChild.title || extChild.targetSessionId}
                            </span>
                            {#if extChild.harness}
                              <span class="rounded bg-[rgba(240,236,224,0.06)] px-1.5 py-0.5 font-mono text-[0.65625rem] text-[#9a9992]">
                                {extChild.harness}
                              </span>
                            {/if}
                            {#if extChild.targetNodeId}
                              <span class="font-mono text-[0.65625rem] text-[#8e8e88]">
                                {extChild.targetNodeId}
                              </span>
                            {/if}
                          </div>
                          <div class="flex items-center gap-1.5 text-[0.6875rem]">
                            {#if extChild.hasPendingDialog && extChild.status === "running"}
                              <span class="font-medium text-[#ffc658]">ждёт подтверждения</span>
                            {:else}
                              <span class="text-[#8e8e88]">{extChild.status}</span>
                            {/if}
                          </div>
                        </div>
                        {#if onInspectSubagent}
                          <button
                            type="button"
                            data-testid="external-subagent-open-btn"
                            onclick={() => onInspectSubagent(childId)}
                            class="shrink-0 cursor-pointer rounded-md border border-[rgba(240,236,224,0.14)] bg-[#1c1c1a] px-2.5 py-1 text-[0.75rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#252522]"
                          >
                            Открыть в инспекторе →
                          </button>
                        {/if}
                      </div>
                    {:else}
                      <StreamFeed
                        nodeId={streamAddress?.nodeId}
                        sessionId={streamAddress?.sessionId}
                        streamId={childId}
                        {serverTimeOffsetMs}
                        {isOffline}
                        ancestorStreamIds={nextAncestorStreamIds}
                        {readingState}
                        events={getStreamEvents ? getStreamEvents(childId) : allEvents}
                        {getStreamEvents}
                        {streams}
                        nested={true}
                        {onInspectSubagent}
                        {onPreviewAttachment}
                      />
                    {/if}
                  {/snippet}
                </ToolCallRow>
              {/if}
            {/each}
          </div>
        {/if}
      </div>
    {:else if segment.kind === "dialog_series"}
      <DialogHistoryCard series={segment} />
    {:else if segment.kind === "compaction"}
      <CompactionDivider compaction={segment} />
    {:else}
      {@const msg = segment.message}
      {@const formattedTime = formatMessageTime(msg.createdAt)}
      {@const copyState = clipboard.getStatus(msg.id)}
      <div
        data-segment-id={segment.id}
        data-segment-kind="assistant_message"
        data-message-id={msg.id}
        class="zavod-assistant-msg min-w-0"
      >
        {#if msg.text}
          {#each answerBlocks(msg.text) as block, index (index)}
            {#if block.kind === "markdown"}
              <MarkdownBody content={block.content} class="text-[#ecebe6]" {onOpenFileLink} />
            {:else if msg.streaming && !block.closed}
              <div class="py-3 text-xs text-text-muted">Подготовка визуализации…</div>
            {:else if isOffline || !streamAddress}
              <div class="py-3 text-xs text-text-muted">Для просмотра требуется подключение к машине</div>
            {:else}
              {#key JSON.stringify([streamAddress.nodeId, streamAddress.sessionId, block.path])}
                <VisualizationFrame
                  nodeId={streamAddress.nodeId}
                  sessionId={streamAddress.sessionId}
                  page={block}
                />
              {/key}
            {/if}
          {/each}
        {/if}
        {#if msg.streaming}
          <span
            aria-label="Ответ поступает"
            class="{msg.text ? 'mt-1' : ''} inline-block h-3 w-1.5 animate-pulse bg-accent align-middle"
          ></span>
        {:else if msg.text}
          <div class="msg-tools" data-copy-state={copyState}>
            <button
              type="button"
              data-testid="assistant-copy-btn"
              data-copy-assistant="true"
              aria-label="Копировать ответ"
              onclick={() => void clipboard.copy(msg.text, msg.id)}
              class="msg-copy-btn"
            >
              {#if copyState === "copied"}
                <Icon name="check" size={12} class="shrink-0 text-status-online" />
                <span class="text-status-online" role="status">Скопировано</span>
              {:else if copyState === "error"}
                <Icon name="circle-alert" size={12} class="shrink-0 text-status-danger" />
                <span class="text-status-danger" role="alert">Не удалось скопировать</span>
              {:else}
                <Icon name="copy" size={12} class="shrink-0" />
              {/if}
            </button>
            {#if formattedTime}
              <time
                class="stampR"
                datetime={formattedTime}
                aria-label="Время сообщения {formattedTime}"
              >
                {formattedTime}
              </time>
            {/if}
          </div>
        {/if}
      </div>
    {/if}
    </div>
    {/if}
  {/each}

  {#if isActiveTurn && !hasAgentActivity && !isOffline && !hideWaitingPlaceholder}
    {@const waitingDelivery = turn.deliveryState ?? turn.userMessages[0]?.deliveryState ?? null}
    <div class="zavod-active-series" data-testid="turn-waiting-status" role="status">
      <span class="h-[0.4375rem] w-[0.4375rem] shrink-0 rounded-full bg-[#4fd69c] animate-pulse" aria-hidden="true"></span>
      <span class="font-normal text-[#bdbeb8]">
        {waitingDelivery === "dispatching" ? "Передача сообщения…" : "Ожидание ответа…"}
      </span>
    </div>
  {/if}

  <!-- Turn footer (errors / interrupted / uncertain only; usage lives in Usage tab & Work footer) -->
  {#if turn.status === "failed" || turn.status === "interrupted" || turn.status === "uncertain"}
    <div class="flex flex-wrap items-center gap-2 text-[0.6875rem] text-text-muted">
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
    font: 400 0.8125rem/1.25rem var(--font-sans);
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
    height: 1.125rem;
    /* Reserve label space in narrow inline streams before clipping the tick strip. */
    max-width: clamp(1.5rem, 100% - 10rem, 55%);
    overflow: hidden;
    flex-shrink: 0;
  }

  .zavod-tick {
    width: 3px;
    border-radius: 1px;
    flex-shrink: 0;
    /* Encode per-kind base alpha into background-color so the running wave
       animates compositor-only `opacity` without main-thread style recalc. */
    background-color: #5a5852;
  }

  .zavod-tick.is-think {
    background-color: rgb(133 131 123 / 0.5);
  }

  .zavod-tick.is-agent {
    background-color: color-mix(in srgb, var(--lamp-run, #4fd69c) 60%, transparent);
  }

  .zavod-tick.is-failed {
    background-color: rgb(166 84 77 / 0.92);
  }

  .zavod-strip-ticks.is-offline .zavod-tick {
    animation: none;
    background-color: #5a5852;
    opacity: 0.48;
  }

  .zavod-strip-ticks.is-offline .zavod-tick.is-think {
    background-color: #85837b;
  }

  .zavod-strip-ticks.is-offline .zavod-tick.is-agent {
    background-color: var(--lamp-run, #4fd69c);
  }

  .zavod-strip-ticks.is-offline .zavod-tick.is-failed {
    background-color: #a6544d;
    opacity: 0.72;
  }

  .zavod-ticks-more {
    font-family: var(--font-mono);
    color: #85837b;
    font-size: 0.65625rem;
    line-height: 1;
    flex-shrink: 0;
  }

  .zavod-ticks-more.is-failed {
    color: #b5635c;
  }

  .zavod-strip-label {
    flex: 0 1 auto;
    min-width: 0;
    color: #bdbeb8;
    transition: color 120ms ease;
  }

  .zavod-strip-chevron {
    display: inline-block;
    box-sizing: border-box;
    width: 0.4375rem;
    height: 0.4375rem;
    border: solid #aaa9a2;
    border-width: 1px 1px 0 0;
    transform: rotate(45deg);
    opacity: 0.85;
    flex: none;
    margin-left: 0.125rem;
    margin-right: 0.25rem;
    transition: transform 140ms ease;
  }

  .zavod-strip-head[aria-expanded="true"] .zavod-strip-chevron {
    transform: rotate(135deg) translate(-1px, 1px);
  }

  .zavod-turn-compact :global(.zavod-md) {
    font-size: 0.8125rem;
    line-height: 1.48;
  }

  .zavod-turn-compact .zavod-strip-head {
    font-size: 0.78125rem;
    line-height: 1.125rem;
    gap: 0.375rem;
    width: 100%;
    display: flex;
  }

  .zavod-turn-compact .zavod-active-series {
    font-size: 0.78125rem;
    line-height: 1.125rem;
    height: 1.25rem;
    gap: 0.375rem;
  }

  article {
    --group-top: var(--feed-inset, 0px);
    --fold-height: 2.125rem;
    --fold-gap: 0.5rem;
  }

  .zavod-turn-compact {
    --fold-height: 1.625rem;
    --fold-gap: 0.375rem;
  }

  .zavod-turn-compact .fold-btn {
    font-size: 0.78125rem;
    line-height: 1.125rem;
  }

  .zavod-turn-compact .fold-work-seg + .fold-work-seg {
    padding-top: 0.5rem;
  }

  .zavod-turn-compact .fold-work-seg + .fold-divider {
    margin-top: 0.5rem;
  }

  .zavod-active-series {
    display: flex;
    align-items: baseline;
    gap: 0.625rem;
    height: 1.5rem;
    min-width: 0;
    margin-top: 2px;
    font: 400 0.875rem/1.3125rem var(--font-sans);
    color: #bdbeb8;
    white-space: nowrap;
  }

  .zavod-active-series-more {
    flex: none;
    font: 400 0.8125rem/1.3125rem var(--font-sans, system-ui);
    color: #aaa9a2;
    font-variant-numeric: tabular-nums;
  }

  .zavod-active-series-clock {
    flex: none;
    border-left: 1px solid #484842;
    padding-left: 0.625rem;
    font: 400 0.8125rem/1.3125rem var(--font-sans);
    font-variant-numeric: tabular-nums;
    color: #aaa9a2;
  }

  .fold-btn {
    display: flex;
    align-items: center;
    gap: 0.5625rem;
    width: 100%;
    height: var(--fold-height);
    padding: 0;
    border: 0;
    border-radius: 0.4375rem;
    background: transparent;
    color: #a7a8a3;
    font: 0.875rem/1.375rem var(--font-sans, system-ui);
    text-align: left;
    cursor: pointer;
    transition: color 120ms ease;
  }

  .fold-btn::after {
    content: "";
    display: inline-block;
    box-sizing: border-box;
    width: 0.4375rem;
    height: 0.4375rem;
    border: solid currentColor;
    border-width: 1px 1px 0 0;
    transform: rotate(45deg);
    opacity: 0.85;
    flex: none;
    margin-right: 0.25rem;
    color: #aaa9a2;
    transition: transform 140ms ease;
  }

  .fold-btn[aria-expanded="true"]::after {
    transform: rotate(135deg) translate(-1px, 1px);
  }

  .fold-btn:hover {
    color: #f2f1ec;
    background: transparent;
    border-color: transparent;
    box-shadow: none;
  }

  .fold-btn:is(:active, :focus) {
    background: transparent;
    border-color: transparent;
    box-shadow: none;
  }

  .fold-track {
    margin-block-end: 0.25rem;
  }

  .expanded-work {
    position: relative;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
  }

  .expanded-work > .fold-track {
    position: absolute;
    inset: 0;
    margin: 0;
    pointer-events: none;
  }

  .expanded-work > .fold-track + .fold-work-seg {
    margin-block-start: calc(var(--fold-height) + var(--fold-gap));
  }

  .fold-btn[aria-expanded="true"] {
    position: sticky;
    top: var(--feed-inset, 0px);
    z-index: 20;
    pointer-events: auto;
  }

  .zavod-strip-head[aria-expanded="true"] {
    top: var(--group-top);
  }

  .group-actions {
    --feed-inset: calc(var(--group-top) + var(--strip-height, 0px));
  }

  .fold-btn[aria-expanded="true"],
  .zavod-strip-head[aria-expanded="true"] {
    background: var(--zavod-bg-canvas);
    border-radius: 0;
  }

  .fold-btn:focus-visible {
    outline: 2px solid #efbd69;
    outline-offset: 2px;
  }

  .fold-work-seg {
    --group-top: calc(var(--feed-inset, 0px) + var(--fold-height));
    margin-left: 0.25rem;
    padding-left: 0.875rem;
    border-left: 1px solid rgba(240, 236, 224, 0.12);
    margin-block-end: 0;
  }

  .fold-work-seg + .fold-work-seg {
    padding-top: 0.75rem;
  }

  .fold-divider {
    height: 1px;
    width: 100%;
    background-color: rgba(240, 236, 224, 0.09);
  }

  .fold-work-seg + .fold-divider {
    margin-top: 0.75rem;
  }

  .msg-tools {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    margin-top: 0.25rem;
    opacity: 0;
    transition: opacity 120ms ease;
  }

  .zavod-assistant-msg:hover .msg-tools,
  .zavod-assistant-msg:focus-within .msg-tools,
  .msg-tools[data-copy-state="copied"],
  .msg-tools[data-copy-state="error"] {
    opacity: 1;
  }

  .msg-copy-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.25rem;
    border: 0;
    border-radius: 0.375rem;
    padding: 3px 0.375rem;
    background: transparent;
    color: #999a95;
    font: 400 0.75rem/1.125rem var(--font-sans, system-ui);
    cursor: pointer;
    transition: color 120ms ease, background-color 120ms ease;
  }

  .msg-copy-btn:hover {
    color: #ecebe6;
    background: rgba(240, 236, 224, 0.08);
  }

  .msg-copy-btn:focus-visible {
    outline: 2px solid #efbd69;
    outline-offset: 2px;
  }

  .stampR {
    align-self: center;
    flex: none;
    font: 400 0.8125rem/1.25rem system-ui, -apple-system, sans-serif;
    font-variant-numeric: tabular-nums;
    color: #999a95;
    white-space: nowrap;
    margin-inline: 4px;
  }

  @media (hover: none), (pointer: coarse) {
    .msg-tools {
      opacity: 1;
    }

    .msg-copy-btn {
      min-width: 44px;
      min-height: 44px;
    }
  }

  @media (max-width: 650px) {
    article.zavod-turn-compact,
    article {
      --fold-height: 44px;
    }

    .fold-btn {
      line-height: 1.25rem;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-strip-label,
    .zavod-strip-label::after,
    .fold-btn,
    .fold-btn::after,
    .msg-tools,
    .msg-copy-btn {
      transition: none;
    }
    .zavod-tick:global(.zavod-tick-active):not(.is-failed) {
      animation: none;
      opacity: 1;
      background-color: var(--lamp-run, #4fd69c);
    }
    .zavod-tick.is-failed {
      animation: none;
      opacity: 1;
    }
  }
</style>
