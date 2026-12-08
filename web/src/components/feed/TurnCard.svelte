<script lang="ts">
  import {
    AlertTriangle,
    ChevronDown,
    ChevronRight,
    Loader2,
    Sparkles,
  } from "lucide-svelte";
  import type { Stream, StreamEvent } from "../../gen/client.js";
  import type { DialogAckMode } from "../../lib/dialogAnswers.js";
  import type { XRayTurn } from "../../lib/xray.js";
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
    isActiveTurn?: boolean;
    dialogAnswerMode?: DialogAckMode;
    readingState?: ReadingStateStore;
    streamAddress?: ReadingStreamAddress | null;
    defaultActionGroupExpanded?: boolean;
    onInspectSubagent?: (streamId: string) => void;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
  }

  let {
    turn,
    streams,
    allEvents,
    isActiveTurn = false,
    dialogAnswerMode,
    readingState,
    streamAddress = null,
    defaultActionGroupExpanded = false,
    onInspectSubagent,
    onOpenFileLink,
  }: Props = $props();

  // Collapsed by default unless browser preference overrides it.
  let localExpandedGroups = $state<Record<string, boolean>>({});

  const primaryUserMessageId = $derived(
    turn.userMessages.find((msg) => msg.inputMode !== "steer")?.id ?? null,
  );

  let hasAgentActivity = $derived(
    turn.segments.some(
      (seg) => seg.kind === "action_group" || seg.kind === "assistant_message",
    ),
  );

  function isGroupExpanded(groupId: string): boolean {
    const toggled =
      readingState && streamAddress
        ? readingState.isGroupExpanded(streamAddress, groupId)
        : Boolean(localExpandedGroups[groupId]);
    return defaultActionGroupExpanded ? !toggled : toggled;
  }

  function toggleGroup(groupId: string): void {
    if (readingState && streamAddress) {
      readingState.toggleGroup(streamAddress, groupId);
      return;
    }
    localExpandedGroups = {
      ...localExpandedGroups,
      [groupId]: !localExpandedGroups[groupId],
    };
  }

  function findStream(streamId?: string): Stream | undefined {
    if (!streamId) return undefined;
    return streams.find((s) => s.id === streamId);
  }
</script>

<article class="space-y-3 py-3" data-turn-id={turn.id}>
  {#if primaryUserMessageId === null && turn.runtimeSettings}
    <div class="flex w-full flex-wrap items-center justify-end gap-y-1">
      <TurnSettingsPanel
        runtimeSettings={turn.runtimeSettings}
        showLabel={true}
      />
    </div>
  {/if}

  {#each turn.segments as segment (segment.id)}
    {#if segment.kind === "user_message"}
      <UserMessageBubble
        segmentId={segment.id}
        message={segment.message}
        turnStatus={turn.status}
        turnRuntimeSettings={turn.runtimeSettings}
        isPrimaryTurnMessage={segment.message.id === primaryUserMessageId}
      />
    {:else if segment.kind === "action_group"}
      {@const expanded = isGroupExpanded(segment.id)}
      <!-- Inline X-Ray Action Strip (collapsed by default) -->
      <div
        data-segment-id={segment.id}
        data-segment-kind="action_group"
        data-action-group-id={segment.id}
      >
        <button
          type="button"
          data-action-group-toggle="true"
          data-focus-id="group:{segment.id}"
          aria-expanded={expanded}
          onclick={() => toggleGroup(segment.id)}
          class="inline-flex items-center gap-2 rounded-md border border-border-subtle bg-bg-panel px-2.5 py-1 text-xs text-text-secondary transition-colors hover:border-border-default hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          {#if expanded}
            <ChevronDown class="h-3.5 w-3.5 text-text-muted" />
          {:else}
            <ChevronRight class="h-3.5 w-3.5 text-text-muted" />
          {/if}

          {#if segment.hasRunningAction}
            <Loader2 class="h-3 w-3 animate-spin text-status-running" />
          {:else if segment.hasFailedAction}
            <AlertTriangle class="h-3 w-3 text-status-danger" />
          {/if}

          <span class="font-mono text-[11px]">{segment.actionSummary}</span>
        </button>

        {#if expanded}
          <div class="mt-2 ml-2.5 space-y-1.5 border-l border-border-default pl-3.5">
            {#each segment.actions as action (action.id)}
              {#if action.kind === "thinking"}
                <div class="py-1" data-action-id={action.id}>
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
                  {readingState}
                  {streamAddress}
                  {onInspectSubagent}
                >
                  {#snippet renderSubagent(childId)}
                    <StreamFeed
                      nodeId={streamAddress?.nodeId}
                      sessionId={streamAddress?.sessionId}
                      streamId={childId}
                      {dialogAnswerMode}
                      {readingState}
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
    {:else if segment.kind === "dialog_series"}
      <DialogHistoryCard series={segment} {dialogAnswerMode} />
    {:else if segment.kind === "permission_history"}
      <PermissionHistoryCard {segment} />
    {:else}
      {@const msg = segment.message}
      <div
        data-segment-id={segment.id}
        data-segment-kind="assistant_message"
        data-message-id={msg.id}
      >
        {#if msg.text}
          <MarkdownBody content={msg.text} {onOpenFileLink} />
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

  {#if isActiveTurn && !hasAgentActivity}
    <div class="flex items-center gap-2 text-xs text-text-muted" role="status">
      <Loader2 class="h-3.5 w-3.5 animate-spin text-status-running" />
      <span>Выполняется...</span>
    </div>
  {/if}

  <!-- Turn footer (errors / interrupted / uncertain / token usage) -->
  {#if turn.status === "failed" || turn.status === "interrupted" || turn.status === "uncertain" || turn.usage}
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
