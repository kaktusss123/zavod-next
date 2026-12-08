<script lang="ts">
  import { AlertCircle, X } from "lucide-svelte";
  import { tick, untrack } from "svelte";
  import type { Session, Stream, StreamEvent } from "../../gen/client.js";
  import type { DialogAckMode } from "../../lib/dialogAnswers.js";
  import {
    computeTurnSettingsTransition,
    type TurnSettingsTransition,
  } from "../../lib/executionSettings.js";
  import {
    FeedReadingController,
    type VirtualListHandle,
  } from "../../lib/feedReadingController.js";
  import {
    clearSearchHighlights,
    highlightLiteralMatchesInElement,
    type SessionSearchMatch,
  } from "../../lib/sessionSearch.js";
  import {
    isTurnActiveInFeed,
    projectStreamTurns,
    type XRayTurn,
  } from "../../lib/xray.js";
  import {
    makeReadingStreamKey,
    type ReadingStateStore,
    type ReadingStreamAddress,
  } from "../../stores/readingState.svelte.js";
  import VirtualList from "../ui/VirtualList.svelte";
  import FeedQueueSection, {
    type FeedQueueRowEntry,
    type FeedQueueView,
  } from "./FeedQueueSection.svelte";
  import TurnCard from "./TurnCard.svelte";
  import TurnSettingsDivider from "./TurnSettingsDivider.svelte";

  type FeedRow =
    | {
        readonly kind: "turn";
        readonly id: string;
        readonly turn: XRayTurn;
        readonly turnIndex: number;
        readonly settingsTransition?: TurnSettingsTransition;
        readonly hasNextDivider: boolean;
      }
    | FeedQueueRowEntry;

  interface Props {
    nodeId?: string | null;
    sessionId?: string | null;
    nodeEpoch?: string | null;
    loading?: boolean;
    resyncing?: boolean;
    readingState?: ReadingStateStore;
    projectedTurns?: XRayTurn[];
    streamId: string;
    events: readonly StreamEvent[];
    streams: readonly Stream[];
    sessionStatus?: Session["status"];
    dialogAnswerMode?: DialogAckMode;
    queueFeed?: FeedQueueView | null;
    nested?: boolean;
    reserveScrollbarGutter?: boolean;
    defaultActionGroupExpanded?: boolean;
    searchQuery?: string;
    activeSearchMatch?: SessionSearchMatch | null;
    searchJumpSeq?: number;
    onInspectSubagent?: (streamId: string) => void;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
    onScrollbarWidthChange?: (width: number) => void;
  }

  let {
    nodeId = null,
    sessionId = null,
    nodeEpoch = null,
    loading = false,
    resyncing = false,
    readingState,
    projectedTurns,
    streamId,
    events,
    streams,
    sessionStatus,
    dialogAnswerMode,
    queueFeed = null,
    nested = false,
    reserveScrollbarGutter = false,
    defaultActionGroupExpanded = false,
    searchQuery = "",
    activeSearchMatch = null,
    searchJumpSeq = 0,
    onInspectSubagent,
    onOpenFileLink,
    onScrollbarWidthChange,
  }: Props = $props();

  let wrapperEl = $state<HTMLDivElement | null>(null);
  let scrollEl = $state<HTMLDivElement | null>(null);
  let virtualList = $state<VirtualListHandle | null>(null);
  let restoreNotice = $state<string | null>(null);

  const controller = new FeedReadingController((notice) => {
    restoreNotice = notice;
  });

  const isRootStream = $derived.by(() => {
    if (nested || !streamId) return false;
    return streams.find((s) => s.id === streamId)?.role === "root";
  });

  let turns = $derived<XRayTurn[]>(
    projectedTurns ??
      (streamId
        ? projectStreamTurns(events, streamId, {
            ...(sessionId ? { sessionId } : {}),
          })
        : []),
  );
  let streamKey = $derived<string | null>(
    nodeId && sessionId && streamId
      ? makeReadingStreamKey({ nodeId, sessionId, streamId })
      : null,
  );
  // Derive address object only from the primitive streamKey so metadata, status,
  // or archive updates for the same stream keep object identity stable.
  let streamAddress = $derived<ReadingStreamAddress | null>(
    streamKey
      ? untrack(() =>
          nodeId && sessionId ? { nodeId, sessionId, streamId } : null,
        )
      : null,
  );

  const initialPinnedToBottom = untrack(() => {
    if (nested || !readingState || !streamAddress) return true;
    const saved = readingState.getSnapshot(streamAddress);
    return saved ? saved.followBottom : true;
  });

  const feedRows = $derived.by<FeedRow[]>(() => {
    const transitions: Array<TurnSettingsTransition | undefined> = isRootStream
      ? turns.map((turn, index) =>
          index > 0
            ? computeTurnSettingsTransition(
                turns[index - 1].runtimeSettings,
                turn.runtimeSettings,
              )
            : undefined,
        )
      : [];
    const rows: FeedRow[] = turns.map((turn, turnIndex) => ({
      kind: "turn",
      id: turn.id,
      turn,
      turnIndex,
      settingsTransition: transitions[turnIndex],
      hasNextDivider: Boolean(transitions[turnIndex + 1]),
    }));
    if (!nested && queueFeed) {
      rows.push(...queueFeed.rows);
    }
    return rows;
  });

  function isTurnActive(turn: XRayTurn, index: number): boolean {
    return isTurnActiveInFeed(turn, index === turns.length - 1, sessionStatus);
  }

  function estimateRowSize(index: number): number {
    const row = feedRows[index];
    if (!row || row.kind === "turn") return 140;
    if (row.kind === "queue_header") return 34;
    if (row.kind === "queue_resume") return 56;
    if (row.kind === "queue_notices") return 120;
    return 60;
  }

  // Keep restoration controller in sync with feed data, loading state, and DOM handles.
  $effect(() => {
    if (nested) return;
    const nextContext = {
      turns,
      loading,
      resyncing,
      nodeEpoch,
      scrollEl,
      virtualList,
    };
    untrack(() => {
      controller.updateContext(nextContext);
    });
  });

  // Register pre-navigation capture and start restoration only when the primitive
  // streamKey changes, never on same-address metadata/status/archive updates.
  $effect(() => {
    if (nested || !readingState || !streamKey) return;
    const store = readingState;
    const addr = untrack(() => streamAddress);
    if (!addr) return;

    const saved = untrack(() => store.getSnapshot(addr));
    untrack(() => {
      controller.startForStream(saved);
    });

    const unregister = untrack(() =>
      store.registerCapture(() => {
        controller.captureSnapshot(store, addr);
      }, addr),
    );

    return () => {
      unregister();
      controller.teardownStream();
    };
  });

  // Track live selection, focus, user scroll cancellation, and viewport resizes.
  $effect(() => {
    const container = scrollEl;
    if (nested || !container) return;
    const detachTracker = controller.tracker.attach(container, {
      isRestoring: () => controller.isRestoring(),
      onUserScrollIntent: () => controller.cancel(),
    });
    const handleWindowResize = (): void => {
      controller.onLayoutChange();
    };
    window.addEventListener("resize", handleWindowResize);
    return () => {
      detachTracker();
      window.removeEventListener("resize", handleWindowResize);
    };
  });

  // Measure classic scrollbar width for the center column alignment.
  $effect(() => {
    if (nested || !wrapperEl || !onScrollbarWidthChange) return;
    const el = scrollEl ?? wrapperEl.querySelector<HTMLElement>(".overflow-y-auto");
    if (!el) {
      onScrollbarWidthChange(0);
      return;
    }

    const report = () => {
      if (el.offsetWidth <= 0) return;
      const sb = Math.max(0, Math.round(el.offsetWidth - el.clientWidth));
      onScrollbarWidthChange(sb);
    };
    report();

    if (typeof ResizeObserver === "undefined") {
      return;
    }

    const ro = new ResizeObserver(report);
    ro.observe(el);
    return () => {
      ro.disconnect();
    };
  });

  // Jump to active local search match (expanding hidden groups) and apply safe text-node highlights.
  $effect(() => {
    const query = searchQuery;
    const activeMatch = activeSearchMatch;
    const seq = searchJumpSeq;
    const container = scrollEl;
    const list = virtualList;
    const addr = streamAddress;
    void seq;
    void turns;
    if (nested || !container) return;

    if (!query) {
      clearSearchHighlights(container);
      return;
    }

    if (activeMatch) {
      untrack(() => {
        // Expand collapsed action group or tool output when jumping to a hidden match.
        if (readingState && addr) {
          if (activeMatch.groupId) {
            const currentlyExpanded = defaultActionGroupExpanded
              ? !readingState.isGroupExpanded(addr, activeMatch.groupId)
              : readingState.isGroupExpanded(addr, activeMatch.groupId);
            if (!currentlyExpanded) {
              readingState.toggleGroup(addr, activeMatch.groupId);
            }
          }
          if (
            activeMatch.toolId &&
            activeMatch.area === "tool_output" &&
            !readingState.isToolExpanded(addr, activeMatch.toolId, "more")
          ) {
            readingState.toggleTool(addr, activeMatch.toolId, "more");
          }
        }
        controller.cancel();
        list?.setPinnedToBottom(false);
        list?.scrollToIndex(activeMatch.turnIndex, { align: "center" });
      });
    }

    let cancelled = false;
    void tick().then(() => {
      if (cancelled || !container.isConnected) return;
      clearSearchHighlights(container);
      let activeMark: HTMLElement | null = null;
      const segments = container.querySelectorAll<HTMLElement>("[data-segment-id]");
      for (const segEl of segments) {
        const segId = segEl.dataset.segmentId ?? "";
        const turnEl = segEl.closest<HTMLElement>("[data-turn-id]");
        const turnId = turnEl?.dataset.turnId ?? "";
        const isActiveSeg = Boolean(
          activeMatch &&
            activeMatch.turnId === turnId &&
            activeMatch.segmentId === segId,
        );
        const found = highlightLiteralMatchesInElement(
          segEl,
          query,
          isActiveSeg ? activeMatch!.occurrenceInSegment : null,
        );
        if (found) activeMark = found;
      }
      activeMark?.scrollIntoView?.({ block: "center" });
    });

    return () => {
      cancelled = true;
      clearSearchHighlights(container);
    };
  });
</script>

{#if feedRows.length === 0}
  <div class="zavod-column-track py-8">
    <div class="zavod-column-shell text-center text-xs text-text-muted">
      В этом потоке пока нет событий.
    </div>
  </div>
{:else if nested}
  <div class="divide-y divide-border-subtle/60">
    {#each turns as turn, index (turn.id)}
      <TurnCard
        {turn}
        {streams}
        allEvents={events}
        isActiveTurn={isTurnActive(turn, index)}
        {dialogAnswerMode}
        {readingState}
        {streamAddress}
        {defaultActionGroupExpanded}
        {onInspectSubagent}
        {onOpenFileLink}
      />
    {/each}
  </div>
{:else}
  <div bind:this={wrapperEl} class="relative flex h-full flex-col" data-testid="stream-feed">
    {#if restoreNotice}
      <div class="zavod-column-track shrink-0 pt-2">
        <div
          role="status"
          data-testid="reading-restore-notice"
          class="zavod-column-shell flex items-center justify-between gap-2 rounded-md border border-status-warning/30 bg-status-warning-soft px-3 py-1.5 text-xs text-status-warning"
        >
          <span class="inline-flex items-center gap-1.5">
            <AlertCircle class="h-3.5 w-3.5 shrink-0" />
            <span>{restoreNotice}</span>
          </span>
          <button
            type="button"
            aria-label="Скрыть уведомление"
            onclick={() => (restoreNotice = null)}
            class="rounded p-0.5 text-status-warning/80 hover:bg-status-warning/15 hover:text-status-warning cursor-pointer"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>
      </div>
    {/if}

    <div class="min-h-0 flex-1">
      <VirtualList
        bind:this={virtualList}
        items={feedRows}
        estimateSize={estimateRowSize}
        getItemKey={(item) => item.id}
        overscan={5}
        followBottom={true}
        {initialPinnedToBottom}
        onPinnedChange={(pinned) => controller.onPinnedChange(pinned)}
        onScrollElementChange={(el) => (scrollEl = el)}
        onLayoutChange={() => controller.onLayoutChange()}
        onUserScroll={() => controller.onUserScroll()}
        class="h-full px-[var(--zavod-col-gutter,24px)] {reserveScrollbarGutter
          ? '[scrollbar-gutter:stable]'
          : ''}"
        contentClass="zavod-column-shell"
      >
        {#snippet row(entry)}
          {#if entry.kind === "turn"}
            <div class={entry.hasNextDivider ? "" : "border-b border-border-subtle/60"}>
              {#if entry.settingsTransition}
                <TurnSettingsDivider transition={entry.settingsTransition} />
              {/if}
              <TurnCard
                turn={entry.turn}
                {streams}
                allEvents={events}
                isActiveTurn={isTurnActive(entry.turn, entry.turnIndex)}
                {dialogAnswerMode}
                {readingState}
                {streamAddress}
                {defaultActionGroupExpanded}
                {onInspectSubagent}
                {onOpenFileLink}
              />
            </div>
          {:else if queueFeed}
            <FeedQueueSection row={entry} feed={queueFeed} />
          {/if}
        {/snippet}
      </VirtualList>
    </div>
  </div>
{/if}
