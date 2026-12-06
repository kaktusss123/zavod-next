<script lang="ts">
  import { AlertCircle, X } from "lucide-svelte";
  import { untrack } from "svelte";
  import type { Session, Stream, StreamEvent } from "../../gen/client.js";
  import {
    FeedReadingController,
    type VirtualListHandle,
  } from "../../lib/feedReadingController.js";
  import { projectStreamTurns, type XRayTurn } from "../../lib/xray.js";
  import {
    makeReadingStreamKey,
    type ReadingStateStore,
    type ReadingStreamAddress,
  } from "../../stores/readingState.svelte.js";
  import VirtualList from "../ui/VirtualList.svelte";
  import TurnCard from "./TurnCard.svelte";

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
    nested?: boolean;
    reserveScrollbarGutter?: boolean;
    onInspectSubagent?: (streamId: string) => void;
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
    nested = false,
    reserveScrollbarGutter = false,
    onInspectSubagent,
    onScrollbarWidthChange,
  }: Props = $props();

  let wrapperEl = $state<HTMLDivElement | null>(null);
  let scrollEl = $state<HTMLDivElement | null>(null);
  let virtualList = $state<VirtualListHandle | null>(null);
  let restoreNotice = $state<string | null>(null);

  const controller = new FeedReadingController((notice) => {
    restoreNotice = notice;
  });

  let turns = $derived<XRayTurn[]>(
    projectedTurns ?? projectStreamTurns(events, streamId),
  );
  let streamKey = $derived<string | null>(
    nodeId && sessionId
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

  function isTurnActive(turn: XRayTurn, index: number): boolean {
    if (index !== turns.length - 1) return false;
    if (turn.status === "started") return true;
    return (
      sessionStatus === "running" &&
      turn.status !== "completed" &&
      turn.status !== "failed" &&
      turn.status !== "interrupted"
    );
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
</script>

{#if turns.length === 0}
  <div class="zavod-column-track py-8">
    <div class="zavod-column-shell text-center text-xs text-text-muted">
      No events in this stream yet.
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
        {readingState}
        {streamAddress}
        {onInspectSubagent}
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
        items={turns}
        estimateSize={() => 140}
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
        {#snippet row(turn, index)}
          <div class="border-b border-border-subtle/60">
            <TurnCard
              {turn}
              {streams}
              allEvents={events}
              isActiveTurn={isTurnActive(turn, index)}
              {readingState}
              {streamAddress}
              {onInspectSubagent}
            />
          </div>
        {/snippet}
      </VirtualList>
    </div>
  </div>
{/if}
