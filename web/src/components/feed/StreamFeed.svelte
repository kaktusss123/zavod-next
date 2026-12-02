<script lang="ts">
  import type { Stream, StreamEvent } from "../../gen/client.js";
  import { projectStreamTurns, type XRayTurn } from "../../lib/xray.js";
  import VirtualList from "../ui/VirtualList.svelte";
  import TurnCard from "./TurnCard.svelte";

  interface Props {
    streamId: string;
    events: readonly StreamEvent[];
    streams: readonly Stream[];
    nested?: boolean;
    onInspectSubagent?: (streamId: string) => void;
  }

  let {
    streamId,
    events,
    streams,
    nested = false,
    onInspectSubagent,
  }: Props = $props();

  let turns = $derived<XRayTurn[]>(projectStreamTurns(events, streamId));
</script>

{#if turns.length === 0}
  <div class="px-4 py-8 text-center text-xs text-text-muted">
    No events in this stream yet.
  </div>
{:else if nested}
  <div class="divide-y divide-border-subtle/60">
    {#each turns as turn (turn.id)}
      <TurnCard {turn} {streams} allEvents={events} {onInspectSubagent} />
    {/each}
  </div>
{:else}
  <VirtualList
    items={turns}
    estimateSize={() => 140}
    getItemKey={(item) => item.id}
    overscan={5}
    class="h-full px-5"
    contentClass="mx-auto max-w-4xl"
  >
    {#snippet row(turn)}
      <div class="border-b border-border-subtle/60">
        <TurnCard {turn} {streams} allEvents={events} {onInspectSubagent} />
      </div>
    {/snippet}
  </VirtualList>
{/if}
