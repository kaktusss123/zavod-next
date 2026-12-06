<script lang="ts">
  import { Network } from "lucide-svelte";
  import type { Stream } from "../../gen/client.js";
  import type { ReadingStateStore } from "../../stores/readingState.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import StreamFeed from "../feed/StreamFeed.svelte";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    session: SessionStore;
    readingState?: ReadingStateStore;
  }

  let { session, readingState }: Props = $props();

  let activeSubagent = $derived<Stream | null>(
    session.subagentStreams.find((s) => s.id === session.selectedSubagentStreamId) ??
      session.subagentStreams[0] ??
      null,
  );

  function streamTone(status: Stream["status"]): "running" | "online" | "warning" | "danger" {
    switch (status) {
      case "running":
        return "running";
      case "completed":
        return "online";
      case "interrupted":
        return "warning";
      case "failed":
        return "danger";
    }
  }
</script>

<div class="flex h-full flex-col">
  {#if session.subagentStreams.length === 0}
    <div class="flex flex-1 flex-col items-center justify-center gap-2 px-4 text-center text-xs text-text-muted">
      <Network class="h-5 w-5 text-text-faint" />
      <p>No subagent streams recorded in this session yet.</p>
    </div>
  {:else}
    <div class="flex flex-wrap gap-1.5 border-b border-border-subtle px-3 py-2">
      {#each session.subagentStreams as stream (stream.id)}
        {@const selected = activeSubagent?.id === stream.id}
        <button
          type="button"
          onclick={() => session.selectSubagent(stream.id)}
          class="inline-flex items-center gap-1.5 rounded-md border px-2 py-1 text-[11px] transition-colors cursor-pointer {selected
            ? 'border-accent/40 bg-accent-soft text-text-primary font-medium'
            : 'border-border-subtle bg-bg-surface text-text-secondary hover:bg-bg-hover'}"
        >
          <span class="max-w-36 truncate">{stream.title || stream.id}</span>
          <Badge tone={streamTone(stream.status)}>{stream.status}</Badge>
        </button>
      {/each}
    </div>

    {#if activeSubagent}
      <div class="flex items-center justify-between border-b border-border-subtle bg-bg-surface/60 px-3 py-1.5 text-[11px] text-text-muted">
        <span class="truncate font-medium text-text-secondary">
          {activeSubagent.title || activeSubagent.id}
        </span>
        <div class="flex items-center gap-1.5">
          <Badge tone="neutral" mono>{activeSubagent.harness}</Badge>
          {#if activeSubagent.modelId}
            <Badge tone="neutral" mono>{activeSubagent.modelId}</Badge>
          {/if}
        </div>
      </div>

      <div class="min-h-0 flex-1 overflow-hidden">
        <StreamFeed
          nodeId={session.activeNodeId}
          sessionId={session.activeSessionId}
          nodeEpoch={session.activeNodeId && session.activeSessionId
            ? session.getCursor(session.activeNodeId, session.activeSessionId)?.nodeEpoch ?? null
            : null}
          loading={session.loading}
          resyncing={session.resyncing}
          {readingState}
          streamId={activeSubagent.id}
          events={session.events}
          streams={session.streams}
          onInspectSubagent={(id) => session.selectSubagent(id)}
        />
      </div>
    {/if}
  {/if}
</div>
