<script lang="ts">
  import {
    AlertTriangle,
    ChevronDown,
    ChevronRight,
    Loader2,
    Paperclip,
    Sparkles,
    User,
  } from "lucide-svelte";
  import type { Stream, StreamEvent } from "../../gen/client.js";
  import type { XRayTurn } from "../../lib/xray.js";
  import Badge from "../ui/Badge.svelte";
  import MarkdownBody from "../ui/MarkdownBody.svelte";
  import StreamFeed from "./StreamFeed.svelte";
  import ToolCallRow from "./ToolCallRow.svelte";

  interface Props {
    turn: XRayTurn;
    streams: readonly Stream[];
    allEvents: readonly StreamEvent[];
    onInspectSubagent?: (streamId: string) => void;
  }

  let { turn, streams, allEvents, onInspectSubagent }: Props = $props();

  // Collapsed by default per Inline X-Ray specification.
  let actionsExpanded = $state(false);

  function findStream(streamId?: string): Stream | undefined {
    if (!streamId) return undefined;
    return streams.find((s) => s.id === streamId);
  }
</script>

<article class="space-y-3 py-3">
  <!-- User message(s) -->
  {#each turn.userMessages as msg (msg.id)}
    <div class="rounded-lg border border-border-subtle bg-bg-surface px-3.5 py-2.5">
      <div class="mb-1 flex items-center justify-between gap-2 text-[11px] text-text-muted">
        <span class="inline-flex items-center gap-1.5 font-medium text-text-secondary">
          <User class="h-3 w-3" />
          Operator
        </span>
        <div class="flex items-center gap-1.5">
          {#if msg.deliveryState && msg.deliveryState !== "delivered"}
            <Badge
              tone={msg.deliveryState === "uncertain"
                ? "uncertain"
                : msg.deliveryState === "not_sent"
                  ? "danger"
                  : "running"}
            >
              {msg.deliveryState}
            </Badge>
          {/if}
          <span class="font-mono text-[10px] text-text-faint">#{msg.seq}</span>
        </div>
      </div>

      <div class="whitespace-pre-wrap break-words text-[13px] leading-relaxed text-text-primary">
        {msg.text}
      </div>

      {#if msg.attachments.length > 0}
        <div class="mt-2 flex flex-wrap gap-1.5">
          {#each msg.attachments as att (att.id)}
            <Badge tone="neutral" mono>
              <Paperclip class="h-2.5 w-2.5" />
              {att.name}
            </Badge>
          {/each}
        </div>
      {/if}
    </div>
  {/each}

  <!-- Inline X-Ray Action Strip (collapsed by default) -->
  {#if turn.actions.length > 0}
    <div class="pl-1">
      <button
        type="button"
        onclick={() => (actionsExpanded = !actionsExpanded)}
        class="inline-flex items-center gap-2 rounded-md border border-border-subtle bg-bg-panel px-2.5 py-1 text-xs text-text-secondary transition-colors hover:border-border-default hover:bg-bg-hover hover:text-text-primary cursor-pointer"
      >
        {#if actionsExpanded}
          <ChevronDown class="h-3.5 w-3.5 text-text-muted" />
        {:else}
          <ChevronRight class="h-3.5 w-3.5 text-text-muted" />
        {/if}

        {#if turn.hasRunningAction}
          <Loader2 class="h-3 w-3 animate-spin text-status-running" />
        {:else if turn.hasFailedAction}
          <AlertTriangle class="h-3 w-3 text-status-danger" />
        {/if}

        <span class="font-mono text-[11px]">{turn.actionSummary}</span>
      </button>

      {#if actionsExpanded}
        <div class="mt-2 ml-2.5 space-y-1.5 border-l border-border-default pl-3.5">
          {#each turn.actions as action (action.id)}
            {#if action.kind === "thinking"}
              <div class="py-1">
                <div class="flex items-start gap-2">
                  <Sparkles class="mt-0.5 h-3 w-3 shrink-0 text-text-faint" />
                  <p class="whitespace-pre-wrap break-words text-xs italic leading-relaxed text-text-muted">
                    {action.text}
                    {#if !action.finished}
                      <span class="ml-1 inline-block h-2.5 w-1 animate-pulse bg-text-muted align-middle"></span>
                    {/if}
                  </p>
                </div>
              </div>
            {:else}
              <ToolCallRow
                tool={action}
                childStream={findStream(action.childStreamId)}
                {onInspectSubagent}
              >
                {#snippet renderSubagent(childId)}
                  <StreamFeed
                    streamId={childId}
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
  {/if}

  <!-- Assistant message(s) -->
  {#each turn.assistantMessages as msg (msg.id)}
    <div class="px-1">
      {#if msg.text}
        <MarkdownBody content={msg.text} />
      {/if}
      {#if msg.streaming}
        <span
          aria-label="Streaming response"
          class="{msg.text ? 'mt-1' : ''} inline-block h-3 w-1.5 animate-pulse bg-accent align-middle"
        ></span>
      {/if}
    </div>
  {/each}

  <!-- Turn footer (errors / interrupted / uncertain / token usage) -->
  {#if turn.status === "failed" || turn.status === "interrupted" || turn.status === "uncertain" || turn.usage}
    <div class="flex flex-wrap items-center gap-2 px-1 text-[11px] text-text-muted">
      {#if turn.status === "uncertain"}
        <Badge tone="uncertain">
          <AlertTriangle class="h-2.5 w-2.5" />
          turn outcome uncertain
        </Badge>
      {:else if turn.status === "interrupted"}
        <Badge tone="warning">interrupted</Badge>
      {:else if turn.status === "failed"}
        <Badge tone="danger">
          failed{turn.errorCode ? `: ${turn.errorCode}` : ""}
        </Badge>
      {/if}

      {#if turn.errorMessage}
        <span class="text-status-danger">{turn.errorMessage}</span>
      {/if}

      {#if turn.usage}
        <span class="ml-auto font-mono text-[10px] text-text-faint">
          in {turn.usage.inputTokens.toLocaleString()} · out {turn.usage.outputTokens.toLocaleString()}
          {#if turn.usage.cacheReadTokens}
            · cache {turn.usage.cacheReadTokens.toLocaleString()}
          {/if}
        </span>
      {/if}
    </div>
  {/if}
</article>
