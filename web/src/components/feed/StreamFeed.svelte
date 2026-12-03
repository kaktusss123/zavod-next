<script lang="ts">
  import type { Session, Stream, StreamEvent } from "../../gen/client.js";
  import { projectStreamTurns, type XRayTurn } from "../../lib/xray.js";
  import VirtualList from "../ui/VirtualList.svelte";
  import TurnCard from "./TurnCard.svelte";

  interface Props {
    streamId: string;
    events: readonly StreamEvent[];
    streams: readonly Stream[];
    sessionStatus?: Session["status"];
    nested?: boolean;
    onInspectSubagent?: (streamId: string) => void;
  }

  let {
    streamId,
    events,
    streams,
    sessionStatus,
    nested = false,
    onInspectSubagent,
  }: Props = $props();

  let turns = $derived<XRayTurn[]>(projectStreamTurns(events, streamId));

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
</script>

{#if turns.length === 0}
  <div class="px-4 py-8 text-center text-xs text-text-muted">
    No events in this stream yet.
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
  <VirtualList
    items={turns}
    estimateSize={() => 140}
    getItemKey={(item) => item.id}
    overscan={5}
    followBottom={true}
    class="h-full px-5"
    contentClass="mx-auto max-w-4xl"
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
{/if}
