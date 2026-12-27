<script lang="ts">
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import Sparkles from "lucide-svelte/icons/sparkles";
  import { getContext, onDestroy, untrack } from "svelte";
  import type {
    AttachmentRef,
    Capabilities,
    NodeInfo,
    Stream,
    StreamEvent,
  } from "../../gen/client.js";
  import {
    ActiveSeriesLabelTracker,
    SubagentSeriesThrottleMap,
    extractLatestRunningToolRef,
    toolBarHeightPx,
    type ActiveSeriesToolRef,
  } from "../../lib/activeToolSeries.js";
  import {
    formatShortStreamId,
    formatStreamActiveActivity,
    resolveChildRunSummary,
    withAncestorStreamId,
  } from "../../lib/childVerdict.js";
  import { resolveSubagentMeta } from "../../lib/subagentMeta.js";
  import { ClipboardCopyController } from "../../lib/clipboardCopy.svelte.js";
  import {
    formatMessageTime,
    piFailureLabel,
    hasDeliveryIssueNotice,
    resolveUserMessageDeliveryView,
  } from "../../lib/deliveryPresentation.js";
  import { getLocalDayStartMs } from "../../lib/localDay.svelte.js";
  import { answerBlocks } from "../../lib/markdown.js";
  import {
    feedDisplayPrefsContext,
    type FeedDisplayPrefsReader,
  } from "../../lib/visualization.js";
  import {
    computeConfirmedElapsedMs,
    formatElapsedClock,
  } from "../../lib/serverClock.js";
  import {
    extractSubagentDescriptor,
    extractToolDisplayPath,
    extractUniqueSkillNames,
    formatActionGroupSummary,
    formatRussianFileCount,
    formatRussianSkillCount,
    groupExpandedActions,
    isSubagentLaunchTool,
    selectActiveSeriesEntry,
    type ActiveSeriesSelection,
  } from "../../lib/toolPresentation.js";
  import { syncWaveAnimation } from "../../lib/waveSync.js";
  import {
    type XRayActionGroup,
    type XRayMessage,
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
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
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

  interface FoldSpan {
    readonly id: string;
    readonly startIndex: number;
    readonly endIndex: number;
    readonly segments: readonly XRayTurnSegment[];
    readonly isFirstInTurn: boolean;
    readonly touchesFinalAnswer: boolean;
    readonly precedingUser: XRayMessage | null;
    readonly followingUser: XRayMessage | null;
  }

  interface FoldPartition {
    readonly segments: readonly XRayTurnSegment[];
    readonly finalAssistantIndex: number;
    readonly spans: readonly FoldSpan[];
    readonly spanByStartIndex: Readonly<Record<number, FoldSpan>>;
    readonly spanBySegmentIndex: Readonly<Record<number, FoldSpan>>;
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

  function recordSegmentTimestamps(
    seg: XRayTurnSegment,
    recordStart: (ts?: string) => void,
    recordEnd: (ts?: string) => void,
    includeEnd: boolean,
  ): void {
    if (seg.kind === "user_message" || seg.kind === "assistant_message") {
      recordStart(seg.message.createdAt);
      if (includeEnd) recordEnd(seg.message.createdAt);
    } else if (seg.kind === "action_group") {
      for (const act of seg.actions) {
        recordStart(act.createdAt);
        if (act.kind === "tool_call") {
          recordStart(act.startedAt);
          if (includeEnd) recordEnd(act.startedAt);
        }
        if (includeEnd) recordEnd(act.createdAt);
      }
    } else if (seg.kind === "dialog_series") {
      for (const entry of seg.entries) {
        recordStart(entry.createdAt);
        if (includeEnd) {
          recordEnd(entry.createdAt);
          recordEnd(entry.resolvedAt);
        }
      }
    } else if (seg.kind === "compaction") {
      recordStart(seg.createdAt);
      if (includeEnd) {
        recordEnd(seg.createdAt);
      }
    }
  }

  function resolveTurnEventBounds(
    turn: XRayTurn,
    allEvents: readonly StreamEvent[] | undefined,
    streamId?: string,
  ): { earliestMs: number | null; completedMs: number | null } {
    if (turn.eventMeta !== undefined) {
      return {
        earliestMs: turn.eventMeta.earliestEventAtMs,
        completedMs: turn.eventMeta.completedEventAtMs,
      };
    }
    let earliestMs: number | null = null;
    let completedMs: number | null = null;
    if (turn.turnId && allEvents && allEvents.length > 0) {
      for (const ev of allEvents) {
        if (ev.turnId !== turn.turnId) continue;
        if (streamId && ev.streamId !== streamId) continue;
        const ms = parseTimestampMs(ev.createdAt);
        if (ms !== null) {
          if (earliestMs === null || ms < earliestMs) earliestMs = ms;
          if (
            ev.payload.kind === "turn" &&
            ev.payload.status === "completed" &&
            !ev.payload.deliveryAttemptId &&
            (completedMs === null || ms > completedMs)
          ) {
            completedMs = ms;
          }
        }
      }
    }
    return { earliestMs, completedMs };
  }

  function computeFoldSpanDurationSeconds(
    turn: XRayTurn,
    partition: FoldPartition,
    span: FoldSpan,
    eventBounds: { readonly earliestMs: number | null; readonly completedMs: number | null },
  ): number | null {
    const { earliestMs, completedMs } = eventBounds;
    let startMs: number | null = null;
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

    if (span.isFirstInTurn) {
      recordStart(turn.startedAt);
      recordStartMs(earliestMs);
      for (let i = 0; i < span.startIndex; i += 1) {
        recordSegmentTimestamps(partition.segments[i], recordStart, recordEnd, false);
      }
      for (const seg of span.segments) {
        recordSegmentTimestamps(seg, recordStart, recordEnd, false);
      }
    } else {
      startMs = parseTimestampMs(span.precedingUser?.delivery?.firstRegisteredAt);
      if (startMs === null) return null;
    }

    if (span.touchesFinalAnswer) {
      recordEndMs(completedMs);
      for (let i = span.startIndex; i <= partition.finalAssistantIndex; i += 1) {
        recordSegmentTimestamps(partition.segments[i], () => {}, recordEnd, true);
      }
      if (span.isFirstInTurn) {
        for (let i = partition.finalAssistantIndex; i < partition.segments.length; i += 1) {
          recordSegmentTimestamps(partition.segments[i], recordStart, recordEnd, true);
        }
      }
    } else {
      endMs = parseTimestampMs(span.followingUser?.delivery?.firstRegisteredAt);
      if (endMs === null) return null;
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
    capabilities?: readonly Capabilities[];
    getNode?: (nodeId: string) => NodeInfo | undefined;
    getNodeDisplayName?: (node: NodeInfo) => string;
    hideLiveSubagentAction?: boolean;
    onFoldToggle?: (expanded: boolean) => void;
    onInspectSubagent?: (streamId: string) => void;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
    resolveAttachmentUrl?: (att: AttachmentRef) => string | null;
    onPreviewAttachment?: (att: AttachmentRef, triggerEl: HTMLElement | null) => void;
    onForkMessage?: (message: XRayMessage, triggerEl: HTMLElement | null) => void;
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
    capabilities,
    getNode,
    getNodeDisplayName,
    hideLiveSubagentAction = false,
    onFoldToggle,
    onInspectSubagent,
    onOpenFileLink,
    resolveAttachmentUrl,
    onPreviewAttachment,
    onForkMessage,
  }: Props = $props();

  // Explicit per-group overrides (true = expanded, false = collapsed) so
  // changing defaultActionGroupExpanded preserves explicit user choices.
  let localGroupOverrides = $state<Record<string, boolean>>({});
  let expandedReadBatches = $state<Record<string, boolean>>({});
  let nowMs = $state(Date.now());
  const seriesTracker = new ActiveSeriesLabelTracker();
  const feedDisplayPrefs = getContext<FeedDisplayPrefsReader | undefined>(
    feedDisplayPrefsContext,
  );
  const messageTimeFormat = $derived(
    feedDisplayPrefs?.getMessageTimeFormat() ?? "relative",
  );

  const clipboard = new ClipboardCopyController();
  let displayedSeriesTool = $state<ActiveSeriesToolRef | null>(null);

  let articleEl = $state<HTMLElement | null>(null);
  let foldUserOverrides = $state<Record<string, boolean>>({});
  let autoCollapseBlockedSpans = $state<Record<string, boolean>>({});
  let lastFoldTurnId: string | null = null;
  let prevCanFoldWork = false;
  let prevExpandedPriorBySpan: Record<string, boolean> = {};
  let displayedFeedSubagentActions = $state<Record<string, string>>({});
  const feedSubagentThrottle = new SubagentSeriesThrottleMap({
    onChange: (labels) => {
      displayedFeedSubagentActions = labels;
    },
  });

  onDestroy(() => {
    clipboard.destroy();
    feedSubagentThrottle.destroy();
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
    const spans: FoldSpan[] = [];
    const spanByStartIndex = Object.create(null) as Record<number, FoldSpan>;
    const spanBySegmentIndex = Object.create(null) as Record<number, FoldSpan>;

    const isFoldableMidTurnSubagentWake = (seg: XRayTurnSegment): boolean => {
      if (seg.kind !== "user_message") return false;
      if (seg.message.origin !== "subagent_wake") return false;
      if (
        seg.message.inputMode !== "steer" &&
        seg.message.id === primaryUserMessageId
      ) {
        return false;
      }
      const view = resolveUserMessageDeliveryView(seg.message, turn.status, {
        turnHasAgentActivity: false,
      });
      return !hasDeliveryIssueNotice(view);
    };
    const isFoldBoundary = (seg: XRayTurnSegment): boolean =>
      seg.kind === "user_message" && !isFoldableMidTurnSubagentWake(seg);

    let i = 0;
    let sawSteerBefore = false;
    while (i < finalAssistantIndex) {
      const seg = segments[i];
      if (isFoldBoundary(seg)) {
        if (seg.kind === "user_message" && seg.message.inputMode === "steer") {
          sawSteerBefore = true;
        }
        i += 1;
        continue;
      }
      const runStart = i;
      while (i < finalAssistantIndex && !isFoldBoundary(segments[i])) {
        i += 1;
      }
      const runEnd = i;
      const runSegments = segments.slice(runStart, runEnd);
      const hasWork = runSegments.some(
        (s) => s.kind === "action_group" || s.kind === "assistant_message" || s.kind === "compaction",
      );
      if (!hasWork) continue;

      const prevSeg = runStart > 0 ? segments[runStart - 1] : null;
      const nextSeg = runEnd < finalAssistantIndex ? segments[runEnd] : null;
      const span: FoldSpan = {
        id: runSegments[0].id,
        startIndex: runStart,
        endIndex: runEnd,
        segments: runSegments,
        isFirstInTurn: spans.length === 0 && !sawSteerBefore,
        touchesFinalAnswer: runEnd === finalAssistantIndex,
        precedingUser: prevSeg?.kind === "user_message" ? prevSeg.message : null,
        followingUser: nextSeg?.kind === "user_message" ? nextSeg.message : null,
      };
      spans.push(span);
      spanByStartIndex[runStart] = span;
      for (let idx = runStart; idx < runEnd; idx += 1) {
        spanBySegmentIndex[idx] = span;
      }
    }

    if (spans.length === 0) return null;

    return {
      segments,
      finalAssistantIndex,
      spans,
      spanByStartIndex,
      spanBySegmentIndex,
    };
  });

  const expandedPriorBySpan = $derived.by<Record<string, boolean>>(() => {
    const out: Record<string, boolean> = {};
    if (!foldPartition) return out;
    for (const span of foldPartition.spans) {
      let hasExpanded = false;
      for (const seg of span.segments) {
        if (seg.kind !== "action_group") continue;
        const override =
          readingState && streamAddress
            ? readingState.getGroupOverride(streamAddress, seg.id)
            : localGroupOverrides[seg.id];
        if (override === true) {
          hasExpanded = true;
          break;
        }
      }
      out[span.id] = hasExpanded;
    }
    return out;
  });

  // Preserve active focus/selection inside prior work segments when a live turn
  // transitions to completed, avoiding disruptive auto-collapse mid-reading.
  $effect.pre(() => {
    const currentTurnId = turn.id;
    const partition = foldPartition;
    const canFold = partition !== null;
    const expandedBySpan = expandedPriorBySpan;

    if (lastFoldTurnId !== currentTurnId) {
      lastFoldTurnId = currentTurnId;
      foldUserOverrides = {};
      autoCollapseBlockedSpans = {};
      prevCanFoldWork = canFold;
      prevExpandedPriorBySpan = { ...expandedBySpan };
      return;
    }

    if (partition) {
      let nextOverrides: Record<string, boolean> | null = null;
      for (const span of partition.spans) {
        if (
          expandedBySpan[span.id] &&
          !prevExpandedPriorBySpan[span.id] &&
          foldUserOverrides[span.id] === false
        ) {
          nextOverrides ??= { ...foldUserOverrides };
          delete nextOverrides[span.id];
        }
      }
      if (nextOverrides) {
        foldUserOverrides = nextOverrides;
      }
    }

    if (canFold && !prevCanFoldWork) {
      const blockedSpans = untrack(() => {
        const next: Record<string, boolean> = {};
        for (const span of partition.spans) {
          if (expandedBySpan[span.id]) {
            next[span.id] = true;
            continue;
          }
          if (!articleEl) continue;
          const priorIds = new Set(span.segments.map((s) => s.id));
          if (hasFocusOrSelectionInSegments(articleEl, priorIds)) {
            next[span.id] = true;
          }
        }
        return next;
      });
      if (Object.keys(blockedSpans).length > 0) {
        autoCollapseBlockedSpans = blockedSpans;
      }
    } else if (!canFold) {
      autoCollapseBlockedSpans = {};
    }

    prevCanFoldWork = canFold;
    prevExpandedPriorBySpan = { ...expandedBySpan };
  });

  function isSpanExpanded(span: FoldSpan): boolean {
    if (forceUnfold) return true;
    const override = foldUserOverrides[span.id];
    if (override !== undefined) return override;
    if (defaultActionGroupExpanded) return true;
    if (expandedPriorBySpan[span.id]) return true;
    if (autoCollapseBlockedSpans[span.id]) return true;
    return false;
  }

  const hasAnyExpandedFoldSpan = $derived(
    foldPartition !== null && foldPartition.spans.some((span) => isSpanExpanded(span)),
  );

  // Avoid stacking two separators when the last visible work item already renders
  // a horizontal divider (compaction or folded subagent wake), and omit the
  // divider when a steer sits directly before the final answer.
  const lastFoldSpan = $derived(foldPartition?.spans.at(-1) ?? null);
  const lastFoldSegment = $derived(lastFoldSpan?.segments.at(-1) ?? null);
  const lastFoldSegmentIsDivider = $derived(
    lastFoldSegment?.kind === "compaction" ||
      (lastFoldSegment?.kind === "user_message" &&
        lastFoldSegment.message.origin === "subagent_wake"),
  );
  const showFoldDivider = $derived(
    lastFoldSpan !== null &&
      lastFoldSpan.touchesFinalAnswer &&
      (!isSpanExpanded(lastFoldSpan) || !lastFoldSegmentIsDivider),
  );

  const foldSpanLabels = $derived.by<Record<string, string>>(() => {
    const out: Record<string, string> = {};
    if (!foldPartition) return out;
    const eventBounds = resolveTurnEventBounds(
      turn,
      turn.eventMeta !== undefined ? undefined : allEvents,
      streamAddress?.streamId,
    );
    for (const span of foldPartition.spans) {
      const durationSec = computeFoldSpanDurationSeconds(
        turn,
        foldPartition,
        span,
        eventBounds,
      );
      out[span.id] = formatWorkDurationLabel(durationSec);
    }
    return out;
  });

  const expandedSpanGridRows = $derived.by<Record<string, string>>(() => {
    const out: Record<string, string> = {};
    if (!foldPartition || !hasAnyExpandedFoldSpan) return out;
    let row = standaloneSettings ? 2 : 1;
    for (let segIndex = 0; segIndex < foldPartition.segments.length; segIndex += 1) {
      const startingSpan = foldPartition.spanByStartIndex[segIndex];
      if (startingSpan) {
        if (isSpanExpanded(startingSpan)) {
          out[startingSpan.id] = `${row} / span ${startingSpan.segments.length}`;
        } else {
          row += 1;
        }
      }
      if (showFoldDivider && segIndex === foldPartition.finalAssistantIndex) {
        row += 1;
      }
      const containingSpan = foldPartition.spanBySegmentIndex[segIndex];
      if (!containingSpan || isSpanExpanded(containingSpan)) {
        row += 1;
      }
    }
    return out;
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

  function toggleWorkFold(span: FoldSpan, button: HTMLElement): void {
    const next = !isSpanExpanded(span);
    foldUserOverrides = {
      ...foldUserOverrides,
      [span.id]: next,
    };
    onFoldToggle?.(next);
    // A plan jump releases the fold on click, but an active search still keeps it open.
    if (!isSpanExpanded(span)) anchorBeforeCollapse(button);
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
      if (
        seg.kind === "user_message" &&
        seg.message.inputMode === "steer" &&
        seg.message.delivery?.firstRegisteredSeq !== undefined
      ) {
        // A registered steer opens a new response phase; completed work above
        // it should not stay highlighted as the active series.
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

  // Streaming updates replace the turn but must not restart the one-second interval.
  const clockRunning = $derived(isActiveTurn && !isOffline && turn.hasRunningAction);
  $effect(() => {
    if (!clockRunning) return;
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
    return formatActionGroupSummary(seg.actions, seg.actionSummary);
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

  function collectSpanSubagents(
    span: FoldSpan,
  ): Array<{ readonly tool: XRayToolCall; readonly groupId: string }> {
    const out: Array<{ readonly tool: XRayToolCall; readonly groupId: string }> = [];
    for (const seg of span.segments) {
      if (seg.kind !== "action_group") continue;
      for (const act of seg.actions) {
        if (act.kind === "tool_call" && isSubagentLaunchTool(act)) {
          out.push({ tool: act, groupId: seg.id });
        }
      }
    }
    return out;
  }

  const visibleRunningFeedSubagentIds = $derived.by<string[]>(() => {
    if (hideLiveSubagentAction || isOffline) return [];
    const ids: string[] = [];
    const seen: Record<string, true> = Object.create(null);
    const addTool = (tool: XRayToolCall) => {
      const id = tool.childStreamId;
      if (!id || seen[id]) return;
      const child = findStream(id);
      if (child?.status !== "running") return;
      seen[id] = true;
      ids.push(id);
    };
    if (foldPartition) {
      for (const span of foldPartition.spans) {
        if (!isSpanExpanded(span)) {
          for (const item of collectSpanSubagents(span)) {
            addTool(item.tool);
          }
          continue;
        }
        for (const seg of span.segments) {
          if (seg.kind !== "action_group" || isGroupExpanded(seg.id)) continue;
          for (const act of seg.actions) {
            if (act.kind === "tool_call" && isSubagentLaunchTool(act)) addTool(act);
          }
        }
      }
    } else {
      for (const seg of turn.segments) {
        if (seg.kind !== "action_group" || isGroupExpanded(seg.id)) continue;
        for (const act of seg.actions) {
          if (act.kind === "tool_call" && isSubagentLaunchTool(act)) addTool(act);
        }
      }
    }
    return ids;
  });

  $effect(() => {
    const enabled = !hideLiveSubagentAction && !isOffline && visibleRunningFeedSubagentIds.length > 0;
    const items = enabled
      ? visibleRunningFeedSubagentIds.map((streamId) => {
          const child = findStream(streamId);
          if (!child || child.status !== "running") {
            return { id: streamId, tool: null };
          }
          if (child.activeActivity) {
            const mirrored = formatStreamActiveActivity(child);
            return {
              id: streamId,
              tool: mirrored
                ? {
                    id: mirrored.id,
                    label: mirrored.label,
                    ...(child.activeActivity.startedAt
                      ? { startedAt: child.activeActivity.startedAt }
                      : {}),
                  }
                : null,
            };
          }
          const evs = getStreamEvents ? getStreamEvents(streamId) : allEvents;
          const summary = resolveChildRunSummary(child, evs, streams, {
            ...(streamAddress?.sessionId ? { sessionId: streamAddress.sessionId } : {}),
            isStale: isOffline,
          });
          return {
            id: streamId,
            tool: extractLatestRunningToolRef(summary),
          };
        })
      : [];
    untrack(() => {
      feedSubagentThrottle.sync(items, enabled);
    });
  });
</script>

{#snippet subagentFeedCard(subTool: XRayToolCall, groupId: string)}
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
  {@const meta = child
    ? resolveSubagentMeta(child, {
        activeNodeId: streamAddress?.nodeId,
        capabilities,
        getNode,
        getNodeDisplayName,
      })
    : null}
  {@const shortId =
    meta?.shortId ??
    (subTool.childStreamId ? formatShortStreamId(subTool.childStreamId) : null)}
  {@const liveAction =
    !hideLiveSubagentAction && subRunning && subTool.childStreamId
      ? (displayedFeedSubagentActions[subTool.childStreamId] ?? null)
      : null}
  <button
    type="button"
    data-testid="feed-subagent-card"
    data-tool-call-id={subTool.id}
    data-stream-id={subTool.childStreamId}
    data-pending-dialog={subPendingDialog ? "true" : undefined}
    onclick={() => {
      if (subTool.childStreamId && onInspectSubagent) {
        onInspectSubagent(subTool.childStreamId);
      } else {
        toggleGroup(groupId);
      }
    }}
    class="flex w-full items-start gap-2.5 rounded-lg border border-border-default bg-bg-panel px-3 py-2 text-left transition-colors hover:border-border-strong hover:bg-bg-surface cursor-pointer"
  >
    <span class="mt-[0.3125rem] flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
      {#if subPendingDialog}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-status-warning animate-pulse"></span>
      {:else if subRunning}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-status-running animate-pulse"></span>
      {:else if subFailed}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-status-danger"></span>
      {:else if subInterrupted}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-status-warning"></span>
      {:else if subUnfinished}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full border border-status-warning-border bg-transparent"></span>
      {:else}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-text-muted"></span>
      {/if}
    </span>
    <span class="min-w-0 flex-1">
      <span class="flex items-center gap-2">
        <span class="truncate text-[0.8125rem] font-medium text-text-primary">
          {desc.role}
        </span>
        <span class="ml-auto shrink-0 font-mono text-[0.6875rem] {subPendingDialog
          ? 'text-status-warning-text'
          : subRunning
            ? 'text-status-running-text'
            : subFailed
              ? 'text-status-danger-text'
              : subInterrupted || subUnfinished
                ? 'text-status-warning-text'
                : 'text-text-muted'}">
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
      {#if meta?.isExternal || meta?.modelLabel || meta?.thinkingLevel || meta?.remoteNodeLabel || shortId}
        <span
          data-testid="feed-subagent-meta"
          class="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[0.71875rem] leading-[1.0625rem] text-text-muted"
        >
          {#if meta?.isExternal}
            <span class="inline-flex shrink-0 items-center" aria-label={meta.harness}>
              <ExecutorIcon harness={meta.harness} size={12} />
            </span>
          {/if}
          {#if meta?.modelLabel}
            <span class="truncate text-text-secondary">{meta.modelLabel}</span>
          {/if}
          {#if meta?.thinkingLevel}
            {#if meta.modelLabel}
              <span aria-hidden="true" class="text-text-faint">·</span>
            {/if}
            <span class="shrink-0 text-text-muted">{meta.thinkingLevel}</span>
          {/if}
          {#if meta?.remoteNodeLabel}
            {#if meta.modelLabel || meta.thinkingLevel}
              <span aria-hidden="true" class="text-text-faint">·</span>
            {/if}
            <span class="truncate text-text-muted">{meta.remoteNodeLabel}</span>
          {/if}
          {#if shortId}
            {#if meta?.modelLabel || meta?.thinkingLevel || meta?.remoteNodeLabel}
              <span aria-hidden="true" class="text-text-faint">·</span>
            {/if}
            <span class="shrink-0 rounded-sm bg-bg-active px-1.5 py-[1px] font-mono text-[0.6875rem] text-text-muted">
              {shortId}
            </span>
          {/if}
        </span>
      {/if}
      {#if liveAction}
        <CrossfadeCaption
          text={liveAction}
          testId="feed-subagent-action"
          class="mt-0.5 block font-mono text-[0.71875rem] leading-[1.0625rem] text-status-running-text"
        />
      {:else if desc.task}
        <span class="mt-0.5 block truncate text-xs text-text-muted">
          {desc.task}
        </span>
      {/if}
    </span>
  </button>
{/snippet}

<article
  bind:this={articleEl}
  class:expanded-work={hasAnyExpandedFoldSpan}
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
    {@const startingFoldSpan = foldPartition?.spanByStartIndex[segIndex] ?? null}
    {#if startingFoldSpan}
      {@const spanExpanded = isSpanExpanded(startingFoldSpan)}
      {@const foldedSubagents = !spanExpanded ? collectSpanSubagents(startingFoldSpan) : []}
      <!-- Span only this work phase's rows without reparenting focused controls or answer frames. -->
      <div
        class="fold-track"
        class:is-expanded={spanExpanded}
        style:grid-row={spanExpanded ? expandedSpanGridRows[startingFoldSpan.id] : undefined}
      >
        <button
          type="button"
          data-testid="turn-summary-fold"
          data-fold-span-id={startingFoldSpan.id}
          aria-expanded={spanExpanded}
          onclick={(e) => toggleWorkFold(startingFoldSpan, e.currentTarget)}
          class="fold-btn"
        >
          {foldSpanLabels[startingFoldSpan.id]}
        </button>
        {#if !spanExpanded && foldedSubagents.length > 0}
          <div class="mt-2 space-y-1.5" data-testid="folded-subagent-cards">
            {#each foldedSubagents as sub (sub.tool.id)}
              {@render subagentFeedCard(sub.tool, sub.groupId)}
            {/each}
          </div>
        {/if}
      </div>
    {/if}
    {#if showFoldDivider && foldPartition && segIndex === foldPartition.finalAssistantIndex}
      <div
        aria-hidden="true"
        data-testid="turn-fold-divider"
        class="fold-divider"
      ></div>
    {/if}
    {@const containingFoldSpan = foldPartition?.spanBySegmentIndex[segIndex] ?? null}
    {@const isPriorWorkSegment = containingFoldSpan !== null}
    {#if !containingFoldSpan || isSpanExpanded(containingFoldSpan)}
    <div
      class="min-w-0 {isPriorWorkSegment ? 'fold-work-seg' : ''}"
      data-fold-work-segment={isPriorWorkSegment ? "true" : undefined}
      data-fold-work-span={containingFoldSpan?.id}
    >
    {#if segment.kind === "user_message"}
      {@const isPrimary = segment.message.id === primaryUserMessageId}
      {@const primaryExecutionObserved =
        isPrimary && hasSinglePrimaryUserMessage && turnHasObservedExecution}
      {#if segment.message.origin === "update_resume" || segment.message.origin === "schedule"}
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
          {onForkMessage}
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
            ? 'sticky z-[var(--zavod-z-pinned)] flex w-full py-1.5'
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
                <span class="font-normal text-text-secondary">{caption.verb}</span>
                {#if caption.detail}
                  <span class="ml-1 font-medium text-text-primary">{caption.detail}</span>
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
                class="shrink-0 text-xs text-status-warning"
              >
                (последнее известное)
              </span>
            {/if}
          </div>
        {/if}

        {#if !expanded && collapsedSubagents.length > 0}
          <div class="mt-2 space-y-1.5" data-testid="collapsed-subagent-cards">
            {#each collapsedSubagents as subTool (subTool.id)}
              {@render subagentFeedCard(subTool, segment.id)}
            {/each}
          </div>
        {/if}

        {#if expanded}
          <div use:trackGroupHeader class="group-actions mt-2 ml-2 space-y-0.5 border-l border-border-default pl-3">
            {#each expandedEntries as entry (entry.kind === "action" ? entry.action.id : entry.id)}
              {#if entry.kind === "read_batch" || entry.kind === "skill_batch"}
                {@const isSkillBatch = entry.kind === "skill_batch"}
                {@const batchOpen = Boolean(expandedReadBatches[entry.id])}
                {@const skillNames = isSkillBatch ? extractUniqueSkillNames(entry.tools) : []}
                {@const previewNames = isSkillBatch
                  ? skillNames.slice(0, 3)
                  : entry.tools.slice(0, 3).map((t) => extractToolDisplayPath(t))}
                {@const extraCount = isSkillBatch
                  ? skillNames.length - previewNames.length
                  : entry.tools.length - previewNames.length}
                <div class="min-w-0" data-testid={isSkillBatch ? "skill-batch-row" : "read-batch-row"}>
                  <div class="flex min-w-0 items-center gap-2 rounded-md px-1.5 py-1 text-[0.8125rem] hover:bg-bg-hover">
                    <span class="flex w-3 shrink-0 items-center justify-center" aria-hidden="true">
                      <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-text-faint"></span>
                    </span>
                    <span class="w-[3.125rem] shrink-0 font-mono text-[0.6875rem] tracking-[0.06em] uppercase text-text-muted">
                      {isSkillBatch ? "SKILL" : "READ"}
                    </span>
                    <span class="min-w-0 flex-1 truncate font-mono text-xs leading-[1.45]">
                      <span class="text-text-primary">
                        {isSkillBatch
                          ? formatRussianSkillCount(skillNames.length)
                          : formatRussianFileCount(entry.tools.length)}
                      </span>
                      <span class="ml-1 text-text-muted">
                        · {previewNames.join(", ")}{extraCount > 0 ? ` +${extraCount}` : ""}
                      </span>
                    </span>
                    <button
                      type="button"
                      aria-expanded={batchOpen}
                      onclick={() => toggleReadBatch(entry.id)}
                      class="shrink-0 font-mono text-[0.6875rem] text-text-muted underline decoration-text-faint underline-offset-[3px] transition-colors hover:text-text-primary hover:decoration-text-muted cursor-pointer"
                    >
                      {batchOpen ? "less" : "more"}
                    </button>
                  </div>
                  {#if batchOpen}
                    <div class="mt-0.5 ml-4 space-y-0.5 border-l border-border-subtle pl-2.5">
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
                        class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border-default bg-bg-panel px-3 py-2 text-xs text-text-primary"
                      >
                        <div class="min-w-0 space-y-0.5">
                          <div class="flex flex-wrap items-center gap-1.5">
                            <span class="truncate font-medium">
                              {extChild.title || extChild.targetSessionId}
                            </span>
                            {#if extChild.harness}
                              <span class="rounded bg-bg-active px-1.5 py-0.5 font-mono text-[0.6875rem] text-text-muted">
                                {extChild.harness}
                              </span>
                            {/if}
                            {#if extChild.targetNodeId}
                              <span class="font-mono text-[0.6875rem] text-text-muted">
                                {extChild.targetNodeId}
                              </span>
                            {/if}
                          </div>
                          <div class="flex items-center gap-1.5 text-[0.6875rem]">
                            {#if extChild.hasPendingDialog && extChild.status === "running"}
                              <span class="font-medium text-status-warning-text">ждёт подтверждения</span>
                            {:else}
                              <span class="text-text-muted">{extChild.status}</span>
                            {/if}
                          </div>
                        </div>
                        {#if onInspectSubagent}
                          <button
                            type="button"
                            data-testid="external-subagent-open-btn"
                            onclick={() => onInspectSubagent(childId)}
                            class="shrink-0 cursor-pointer rounded-md border border-border-default bg-bg-elevated px-2.5 py-1 text-xs font-medium text-text-primary transition-colors hover:bg-bg-elevated-hover"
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
      {@const formattedTime = formatMessageTime(msg.createdAt, getLocalDayStartMs(), messageTimeFormat)}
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
              <MarkdownBody content={block.content} streaming={msg.streaming} class="text-text-primary" {onOpenFileLink} />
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
            {#if onForkMessage && msg.seq > 0}
              <button
                type="button"
                data-testid="assistant-fork-btn"
                data-fork-assistant="true"
                aria-label="Создать ответвление от ответа"
                onclick={(e) => onForkMessage(msg, e.currentTarget)}
                class="msg-copy-btn"
              >
                <Icon name="git-branch" size={12} class="shrink-0" />
              </button>
            {/if}
            {#if formattedTime}
              <time
                class="stampR"
                datetime={msg.createdAt}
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
      <span class="h-[0.4375rem] w-[0.4375rem] shrink-0 rounded-full bg-status-running animate-pulse" aria-hidden="true"></span>
      <span class="font-normal text-text-secondary">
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
          Ошибка{turn.errorCode && !piFailureLabel(turn.errorMessage) ? `: ${turn.errorCode}` : ""}
        </Badge>
      {/if}

      {#if turn.errorMessage}
        <span class="text-status-danger">{piFailureLabel(turn.errorMessage) ?? turn.errorMessage}</span>
      {/if}
    </div>
  {/if}
</article>

<style>
  .zavod-strip-head {
    background: transparent;
    border: 0;
    box-shadow: none;
    color: var(--zavod-text-secondary);
    font: 400 0.8125rem/1.25rem var(--font-sans);
  }

  .zavod-strip-head:is(:hover, :active, :focus) {
    background: transparent;
    border-color: transparent;
    box-shadow: none;
  }

  .zavod-strip-head:hover .zavod-strip-label {
    color: var(--zavod-text-primary);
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
    background-color: var(--zavod-text-faint);
  }

  .zavod-tick.is-think {
    background-color: rgb(133 131 123 / 0.5);
  }

  .zavod-tick.is-agent {
    background-color: color-mix(in srgb, var(--zavod-status-running) 60%, transparent);
  }

  .zavod-tick.is-failed {
    background-color: rgb(166 84 77 / 0.92);
  }

  .zavod-strip-ticks.is-offline .zavod-tick {
    animation: none;
    background-color: var(--zavod-text-faint);
    opacity: 0.48;
  }

  .zavod-strip-ticks.is-offline .zavod-tick.is-think {
    background-color: var(--zavod-text-muted);
  }

  .zavod-strip-ticks.is-offline .zavod-tick.is-agent {
    background-color: var(--zavod-status-running);
  }

  .zavod-strip-ticks.is-offline .zavod-tick.is-failed {
    background-color: var(--zavod-status-danger);
    opacity: 0.72;
  }

  .zavod-ticks-more {
    font-family: var(--font-mono);
    color: var(--zavod-text-muted);
    font-size: 0.6875rem;
    line-height: 1;
    flex-shrink: 0;
  }

  .zavod-ticks-more.is-failed {
    color: var(--zavod-status-danger-text);
  }

  .zavod-strip-label {
    flex: 0 1 auto;
    min-width: 0;
    color: var(--zavod-text-secondary);
    transition: color 120ms ease;
  }

  .zavod-strip-chevron {
    display: inline-block;
    box-sizing: border-box;
    width: 0.4375rem;
    height: 0.4375rem;
    border: solid var(--zavod-text-secondary);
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

  .zavod-turn-compact .fold-work-seg + :not(.fold-work-seg) {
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
    color: var(--zavod-text-secondary);
    white-space: nowrap;
  }

  .zavod-active-series-more {
    flex: none;
    font: 400 0.8125rem/1.3125rem var(--font-sans, system-ui);
    color: var(--zavod-text-secondary);
    font-variant-numeric: tabular-nums;
  }

  .zavod-active-series-clock {
    flex: none;
    border-left: 1px solid var(--zavod-border-strong);
    padding-left: 0.625rem;
    font: 400 0.8125rem/1.3125rem var(--font-sans);
    font-variant-numeric: tabular-nums;
    color: var(--zavod-text-secondary);
  }

  .fold-btn {
    display: flex;
    align-items: center;
    gap: 0.5625rem;
    width: 100%;
    height: var(--fold-height);
    padding: 0;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    color: var(--zavod-text-secondary);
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
    color: var(--zavod-text-secondary);
    transition: transform 140ms ease;
  }

  .fold-btn[aria-expanded="true"]::after {
    transform: rotate(135deg) translate(-1px, 1px);
  }

  .fold-btn:hover {
    color: var(--zavod-text-primary);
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

  .expanded-work > .fold-track.is-expanded {
    position: absolute;
    inset: 0;
    margin: 0;
    pointer-events: none;
  }

  .expanded-work > .fold-track.is-expanded + .fold-work-seg {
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
    outline: 2px solid var(--zavod-focus-ring);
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

  .fold-work-seg + :not(.fold-work-seg) {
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
    border-radius: var(--zavod-radius-sm);
    padding: 3px 0.375rem;
    background: transparent;
    color: var(--zavod-text-muted);
    font: 400 0.75rem/1.125rem var(--font-sans, system-ui);
    cursor: pointer;
    transition: color 120ms ease, background-color 120ms ease;
  }

  .msg-copy-btn:hover {
    color: var(--zavod-text-primary);
    background: var(--zavod-border-subtle);
  }

  .msg-copy-btn:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 2px;
  }

  .stampR {
    align-self: center;
    flex: none;
    font-family: var(--font-sans); font-size: 0.8125rem; line-height: 1.25rem; font-weight: 400;
    font-variant-numeric: tabular-nums;
    color: var(--zavod-text-muted);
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
      background-color: var(--zavod-status-running);
    }
    .zavod-tick.is-failed {
      animation: none;
      opacity: 1;
    }
  }
</style>
