<script lang="ts">
  import {
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    Clock,
    Code2,
    Loader2,
    LockKeyhole,
    Network,
    PanelRightOpen,
    XCircle,
  } from "lucide-svelte";
  import type { Snippet } from "svelte";
  import type { Stream } from "../../gen/client.js";
  import { hasAncestorCycle } from "../../lib/childVerdict.js";
  import {
    computeConfirmedElapsedMs,
    formatElapsedClock,
  } from "../../lib/serverClock.js";
  import {
    formatJsonSafe,
    formatRawArguments,
    formatToolSummary,
    type ToolCallCategory,
    type XRayToolCall,
  } from "../../lib/xray.js";
  import type {
    ReadingStateStore,
    ReadingStreamAddress,
    ToolDisclosureSection,
  } from "../../stores/readingState.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    tool: XRayToolCall;
    childStream?: Stream;
    isTurnActive?: boolean;
    isOffline?: boolean;
    serverTimeOffsetMs?: number;
    nowMs?: number;
    ancestorStreamIds?: ReadonlySet<string>;
    readingState?: ReadingStateStore;
    streamAddress?: ReadingStreamAddress | null;
    onInspectSubagent?: (streamId: string) => void;
    renderSubagent?: Snippet<[string]>;
  }

  let {
    tool,
    childStream,
    isTurnActive = true,
    isOffline = false,
    serverTimeOffsetMs = 0,
    nowMs = Date.now(),
    ancestorStreamIds,
    readingState,
    streamAddress = null,
    onInspectSubagent,
    renderSubagent,
  }: Props = $props();

  let localShowMore = $state(false);
  let localShowTechnical = $state(false);
  let localShowInlineSubagent = $state(false);

  const showMore = $derived(
    readingState && streamAddress
      ? readingState.isToolExpanded(streamAddress, tool.id, "more")
      : localShowMore,
  );
  const showTechnical = $derived(
    readingState && streamAddress
      ? readingState.isToolExpanded(streamAddress, tool.id, "technical")
      : localShowTechnical,
  );
  const showInlineSubagent = $derived(
    readingState && streamAddress
      ? readingState.isToolExpanded(streamAddress, tool.id, "subagent")
      : localShowInlineSubagent,
  );

  function toggleSection(section: ToolDisclosureSection): void {
    if (readingState && streamAddress) {
      readingState.toggleTool(streamAddress, tool.id, section);
      return;
    }
    if (section === "more") localShowMore = !localShowMore;
    else if (section === "technical") localShowTechnical = !localShowTechnical;
    else localShowInlineSubagent = !localShowInlineSubagent;
  }

  const categoryLabels: Record<ToolCallCategory, string> = {
    read: "READ",
    write: "WRITE",
    edit: "EDIT",
    bash: "BASH",
    web: "WEB",
    search: "SEARCH",
    subagent: "SUBAGENT",
    other: "TOOL",
  };

  const categoryTones: Record<
    ToolCallCategory,
    "neutral" | "accent" | "online" | "running" | "waiting" | "warning"
  > = {
    read: "neutral",
    write: "accent",
    edit: "warning",
    bash: "running",
    web: "accent",
    search: "neutral",
    subagent: "waiting",
    other: "neutral",
  };

  let safeSummary = $derived(formatToolSummary(tool));
  let isLiveRunning = $derived(tool.status === "running" && isTurnActive && !isOffline);
  let elapsedLabel = $derived(
    isLiveRunning && tool.startedAt
      ? formatElapsedClock(
          computeConfirmedElapsedMs(tool.startedAt, nowMs, serverTimeOffsetMs),
        )
      : null,
  );
  let isChildCycle = $derived(
    Boolean(
      tool.childStreamId &&
        ancestorStreamIds &&
        hasAncestorCycle(ancestorStreamIds, tool.childStreamId),
    ),
  );
  let hasDetails = $derived(
    Boolean(
      tool.output ||
        tool.error ||
        tool.rawArguments ||
        (tool.childOutcomes && tool.childOutcomes.length > 0),
    ),
  );
</script>

<div class="group py-1" data-tool-call-id={tool.id}>
  <div class="flex items-center gap-2 text-xs">
    <!-- Status icon -->
    <span class="flex w-4 shrink-0 items-center justify-center">
      {#if isLiveRunning}
        <Loader2 class="h-3.5 w-3.5 animate-spin text-status-running" />
      {:else if tool.status === "running"}
        <Clock class="h-3.5 w-3.5 text-text-muted" aria-label="Не завершено" />
      {:else if tool.status === "failed"}
        <XCircle class="h-3.5 w-3.5 text-status-danger" />
      {:else}
        <CheckCircle2 class="h-3.5 w-3.5 text-status-online/80" />
      {/if}
    </span>

    <!-- Category pill -->
    <Badge
      tone={categoryTones[tool.category]}
      mono
      class="w-[68px] shrink-0 justify-center text-[10px] tracking-wide"
    >
      {categoryLabels[tool.category]}
    </Badge>

    <!-- Primary label (redacted safe summary in both text and tooltip) -->
    <Tooltip text={safeSummary} placement="top" class="min-w-0 flex-1">
      <span class="min-w-0 flex-1 truncate font-mono text-[11px] text-text-primary">
        {safeSummary}
      </span>
    </Tooltip>

    <!-- Metadata badges -->
    <div class="flex shrink-0 items-center gap-1">
      {#if elapsedLabel}
        <span data-testid="tool-elapsed-clock">
          <Badge tone="running" mono>
            {elapsedLabel}
          </Badge>
        </span>
      {/if}

      {#if tool.statusReason}
        <Badge tone={tool.status === "failed" ? "danger" : "warning"} mono>
          {tool.statusReason}
        </Badge>
      {/if}
      {#if tool.cwd}
        <Tooltip text="cwd: {tool.cwd}" placement="top">
          <Badge tone="neutral" mono>
            {tool.cwd.split("/").filter(Boolean).slice(-2).join("/") || tool.cwd}
          </Badge>
        </Tooltip>
      {/if}

      {#if tool.exitCode !== undefined}
        <Badge tone={tool.exitCode === 0 ? "online" : "danger"} mono>
          exit {tool.exitCode}
        </Badge>
      {/if}

      {#if tool.lineCount !== undefined}
        <Badge tone="neutral" mono>
          {tool.lineCount} {tool.lineCount === 1 ? "line" : "lines"}
        </Badge>
      {/if}

      {#if tool.secretFile}
        <Tooltip text="Закрытый файл задачи: {tool.secretFile.name}" placement="top">
          <span data-testid="tool-secret-file-chip" data-secret-id={tool.secretFile.id}>
            <Badge tone="neutral" mono>
              <LockKeyhole class="h-2.5 w-2.5 shrink-0" />
              <span class="max-w-[160px] truncate">{tool.secretFile.name}</span>
            </Badge>
          </span>
        </Tooltip>
      {/if}

      {#if tool.childStreamId}
        <button
          type="button"
          data-focus-id="tool-subagent:{tool.id}"
          aria-expanded={showInlineSubagent}
          onclick={() => toggleSection("subagent")}
          class="inline-flex items-center gap-1 rounded border border-status-waiting/30 bg-status-waiting-soft px-1.5 py-0.5 text-[10px] font-medium text-status-waiting hover:bg-status-waiting/20 cursor-pointer"
        >
          <Network class="h-2.5 w-2.5" />
          {showInlineSubagent ? "hide subagent" : childStream?.title || "subagent"}
        </button>

        {#if onInspectSubagent}
          <Tooltip text="Inspect subagent in right panel" placement="top">
            <button
              type="button"
              data-focus-id="tool-inspect:{tool.id}"
              onclick={() => onInspectSubagent(tool.childStreamId!)}
              aria-label="Inspect subagent in right panel"
              class="rounded p-0.5 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
            >
              <PanelRightOpen class="h-3.5 w-3.5" />
            </button>
          </Tooltip>
        {/if}
      {/if}

      {#if hasDetails}
        <button
          type="button"
          data-focus-id="tool-more:{tool.id}"
          aria-expanded={showMore}
          onclick={() => toggleSection("more")}
          class="rounded border border-border-subtle bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-text-muted hover:border-border-default hover:text-text-primary cursor-pointer"
        >
          {showMore ? "less" : "more"}
        </button>
      {/if}
    </div>
  </div>

  {#if showMore}
    <div class="mt-1.5 ml-6 space-y-2 rounded-md border border-border-subtle bg-bg-code p-2.5">
      {#if tool.error}
        <div class="rounded border border-status-danger/30 bg-status-danger-soft px-2 py-1.5 font-mono text-[11px] text-status-danger">
          {tool.error}
        </div>
      {/if}

      {#if tool.output}
        <div>
          <div class="mb-1 flex items-center justify-between text-[10px] text-text-muted">
            <span class="uppercase tracking-wider">Output</span>
            {#if tool.outputTruncated}
              <Badge tone="warning">truncated</Badge>
            {/if}
          </div>
          <pre class="max-h-72 overflow-auto whitespace-pre-wrap break-words font-mono text-[11px] leading-4.5 text-text-secondary">{tool.output}</pre>
        </div>
      {/if}

      <!-- Technical details nested disclosure -->
      <div class="border-t border-border-subtle pt-1.5">
        <button
          type="button"
          data-focus-id="tool-tech:{tool.id}"
          aria-expanded={showTechnical}
          onclick={() => toggleSection("technical")}
          class="inline-flex items-center gap-1 text-[11px] text-text-muted hover:text-text-primary cursor-pointer"
        >
          {#if showTechnical}
            <ChevronDown class="h-3 w-3" />
          {:else}
            <ChevronRight class="h-3 w-3" />
          {/if}
          <Code2 class="h-3 w-3" />
          <span>Technical details</span>
        </button>

        {#if showTechnical}
          <div class="mt-2 space-y-2">
            {#if tool.rawArguments}
              <div>
                <div class="mb-1 text-[10px] uppercase tracking-wider text-text-faint">
                  rawArguments
                </div>
                <pre class="max-h-56 overflow-auto rounded border border-border-subtle bg-bg-panel p-2 font-mono text-[10px] leading-4 text-text-secondary">{formatRawArguments(tool.rawArguments)}</pre>
              </div>
            {/if}

            <div>
              <div class="mb-1 text-[10px] uppercase tracking-wider text-text-faint">
                Canonical ToolCallEventPayload
              </div>
              <pre class="max-h-56 overflow-auto rounded border border-border-subtle bg-bg-panel p-2 font-mono text-[10px] leading-4 text-text-secondary">{formatJsonSafe(tool.canonical)}</pre>
            </div>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  {#if showInlineSubagent && tool.childStreamId && renderSubagent}
    <div class="mt-2 ml-6 rounded-md border border-status-waiting/25 bg-bg-panel/80 p-2.5">
      <div class="mb-2 flex items-center justify-between border-b border-border-subtle pb-1.5 text-[11px]">
        <div class="flex items-center gap-1.5 text-status-waiting">
          <Network class="h-3 w-3" />
          <span class="font-medium">{childStream?.title || tool.childStreamId}</span>
        </div>
        {#if childStream}
          <Badge tone="neutral" mono>{childStream.status}</Badge>
        {/if}
      </div>
      {#if isChildCycle}
        <p data-testid="subagent-cycle-guard" class="text-[11px] text-status-warning">
          Ссылка ведёт на родительский поток ({tool.childStreamId}); рекурсивный показ остановлен.
        </p>
      {:else}
        {@render renderSubagent(tool.childStreamId)}
      {/if}
    </div>
  {/if}
</div>
