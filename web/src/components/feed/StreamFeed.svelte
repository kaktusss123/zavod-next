<script lang="ts">
  import type { Session, Stream, StreamEvent } from "../../gen/client.js";
  import { projectStreamTurns, type XRayTurn } from "../../lib/xray.js";
  import VirtualList from "../ui/VirtualList.svelte";
  import TurnCard from "./TurnCard.svelte";

  interface Props {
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
  let turns = $derived<XRayTurn[]>(projectedTurns ?? projectStreamTurns(events, streamId));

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

  $effect(() => {
    if (nested || !wrapperEl || !onScrollbarWidthChange) return;
    const scrollEl = wrapperEl.querySelector<HTMLElement>(".overflow-y-auto");
    if (!scrollEl) {
      onScrollbarWidthChange(0);
      return;
    }

    const report = () => {
      if (scrollEl.offsetWidth <= 0) return;
      const sb = Math.max(0, Math.round(scrollEl.offsetWidth - scrollEl.clientWidth));
      onScrollbarWidthChange(sb);
    };
    report();

    if (typeof ResizeObserver === "undefined") {
      return;
    }

    const ro = new ResizeObserver(report);
    ro.observe(scrollEl);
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
        {onInspectSubagent}
      />
    {/each}
  </div>
{:else}
  <div bind:this={wrapperEl} class="h-full" data-testid="stream-feed">
    <VirtualList
      items={turns}
      estimateSize={() => 140}
      getItemKey={(item) => item.id}
      overscan={5}
      followBottom={true}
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
            {onInspectSubagent}
          />
        </div>
      {/snippet}
    </VirtualList>
  </div>
{/if}
