<script lang="ts">
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import Check from "lucide-svelte/icons/check";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import Circle from "lucide-svelte/icons/circle";
  import Code2 from "lucide-svelte/icons/code-xml";
  import LockKeyhole from "lucide-svelte/icons/lock-keyhole";
  import Minus from "lucide-svelte/icons/minus";
  import Network from "lucide-svelte/icons/network";
  import PanelRightOpen from "lucide-svelte/icons/panel-right-open";
  import { untrack, type Snippet } from "svelte";
  import type { Stream, ToolCallDetails } from "../../gen/client.js";
  import { hasAncestorCycle } from "../../lib/childVerdict.js";
  import { parseUnifiedDiffPatch } from "../../lib/diffFiles.js";
  import {
    computeConfirmedElapsedMs,
    formatElapsedClock,
  } from "../../lib/serverClock.js";
  import {
    detectSyntaxLanguage,
    syntaxTokenColorClass,
    tokenizeCodeLine,
  } from "../../lib/syntaxHighlight.js";
  import {
    getToolDetailsLoader,
    type ToolDetailsLoader,
    type ToolDetailsRequest,
  } from "../../lib/toolDetailsContext.js";
  import {
    extractToolEditDiff,
    formatToolOutputText,
    formatToolStation,
    parseDefineSubagentArgs,
    parsePlanToolSteps,
    type StationChip,
  } from "../../lib/toolPresentation.js";
  import {
    formatJsonSafe,
    formatRawArguments,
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
    toolDetailsLoader?: ToolDetailsLoader;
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
    toolDetailsLoader: propToolDetailsLoader,
  }: Props = $props();

  const contextToolDetailsLoader = getToolDetailsLoader();
  let detailsLoader = $derived(propToolDetailsLoader ?? contextToolDetailsLoader);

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

  let detailsRequest = $derived.by<ToolDetailsRequest | null>(() => {
    const sid = tool.streamId ?? streamAddress?.streamId ?? "";
    if (!sid || !tool.id) return null;
    return {
      streamId: sid,
      turnId: tool.turnId ?? "",
      toolCallId: tool.id,
    };
  });
  let detailsRequestKey = $derived(
    detailsRequest
      ? `${detailsRequest.streamId}\u0000${detailsRequest.turnId}\u0000${detailsRequest.toolCallId}`
      : "",
  );

  const OFFLINE_DETAILS_ERROR = "Детали недоступны офлайн.";

  let cacheVersion = $derived(detailsLoader?.getVersion?.() ?? 0);
  let loadedDetails = $derived<ToolCallDetails | null>(
    detailsRequest && detailsLoader
      ? (detailsLoader.getCached(detailsRequest) ?? null)
      : null,
  );
  let loadingDetails = $state(false);
  let detailsError = $state<string | null>(null);
  let fetchToken = 0;

  $effect(() => {
    void detailsRequestKey;
    void cacheVersion;
    fetchToken += 1;
    loadingDetails = false;
    detailsError = null;
  });

  $effect(() => {
    if (!isOffline && detailsError === OFFLINE_DETAILS_ERROR) {
      detailsError = null;
    }
  });

  function loadDeferredDetails(): void {
    const req = detailsRequest;
    const ldr = detailsLoader;
    if (!req || loadingDetails) return;
    if (ldr?.getCached(req)) {
      detailsError = null;
      return;
    }
    if (isOffline) {
      detailsError = OFFLINE_DETAILS_ERROR;
      return;
    }
    if (!ldr) {
      detailsError = "Не удалось загрузить детали вызова.";
      return;
    }
    const token = ++fetchToken;
    loadingDetails = true;
    detailsError = null;
    ldr
      .load(req)
      .then(() => {
        if (token !== fetchToken) return;
        loadingDetails = false;
      })
      .catch((err: unknown) => {
        if (token !== fetchToken) return;
        loadingDetails = false;
        detailsError =
          err instanceof Error && err.message
            ? err.message
            : "Не удалось загрузить детали вызова.";
      });
  }

  $effect(() => {
    void cacheVersion;
    if (
      !showMore ||
      !tool.detailsDeferred ||
      loadedDetails ||
      detailsError ||
      (tool.status === "running" && tool.output !== undefined)
    ) {
      return;
    }
    untrack(() => {
      loadDeferredDetails();
    });
  });

  let effectiveTool = $derived.by<XRayToolCall>(() => {
    if (!loadedDetails) return tool;
    const summary = loadedDetails.summary ?? tool.summary;
    const rawArguments = loadedDetails.rawArguments ?? tool.rawArguments;
    const output = loadedDetails.output ?? tool.output;
    const outputTruncated = loadedDetails.outputTruncated ?? tool.outputTruncated;
    const outputPruned = loadedDetails.outputPruned ?? tool.outputPruned;
    const error = loadedDetails.error ?? tool.error;
    const secretFile = loadedDetails.secretFile ?? tool.secretFile;
    return {
      ...tool,
      summary,
      rawArguments,
      output,
      outputTruncated,
      outputPruned,
      error,
      secretFile,
      detailsDeferred: false,
      canonical: {
        ...tool.canonical,
        ...(summary !== undefined ? { summary } : {}),
        ...(rawArguments !== undefined ? { rawArguments } : {}),
        ...(output !== undefined ? { output } : {}),
        ...(outputTruncated !== undefined ? { outputTruncated } : {}),
        ...(error !== undefined ? { error } : {}),
        ...(secretFile !== undefined ? { secretFile } : {}),
        detailsDeferred: false,
      },
    };
  });

  function toggleSection(section: ToolDisclosureSection): void {
    if (readingState && streamAddress) {
      readingState.toggleTool(streamAddress, tool.id, section);
      return;
    }
    if (section === "more") localShowMore = !localShowMore;
    else if (section === "technical") localShowTechnical = !localShowTechnical;
    else localShowInlineSubagent = !localShowInlineSubagent;
  }

  let station = $derived(formatToolStation(effectiveTool, childStream?.title));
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
  let formattedOutput = $derived(formatToolOutputText(effectiveTool.output));
  let planSteps = $derived(
    effectiveTool.category === "plan" ? parsePlanToolSteps(effectiveTool.rawArguments) : null,
  );
  let defineSubagentSpec = $derived(
    effectiveTool.name.toLowerCase() === "define_subagent"
      ? parseDefineSubagentArgs(effectiveTool.rawArguments)
      : null,
  );
  let editDiff = $derived(extractToolEditDiff(effectiveTool));
  let diffExpandedFull = $state(false);
  const COMPACT_DIFF_LINE_LIMIT = 24;
  let parsedEditDiffLines = $derived(
    editDiff ? parseUnifiedDiffPatch(editDiff.patch).filter((l) => l.kind !== "meta") : [],
  );
  let editDiffSyntaxLang = $derived(
    editDiff ? detectSyntaxLanguage(editDiff.filePath) : "plain",
  );
  let visibleEditDiffLines = $derived(
    diffExpandedFull
      ? parsedEditDiffLines
      : parsedEditDiffLines.slice(0, COMPACT_DIFF_LINE_LIMIT),
  );
  let hiddenEditDiffCount = $derived(
    Math.max(0, parsedEditDiffLines.length - visibleEditDiffLines.length),
  );
  let showRawFormattedOutput = $derived(Boolean(formattedOutput && !editDiff));
  let hasDetails = $derived(
    Boolean(
      tool.detailsDeferred ||
        showRawFormattedOutput ||
        effectiveTool.outputPruned ||
        editDiff ||
        planSteps ||
        defineSubagentSpec ||
        effectiveTool.error ||
        effectiveTool.rawArguments ||
        station.scriptLines.length > 0 ||
        (effectiveTool.childOutcomes && effectiveTool.childOutcomes.length > 0),
    ),
  );

  function chipClasses(tone: StationChip["tone"]): string {
    switch (tone) {
      case "bad":
        return "text-status-danger-text border-status-danger-border bg-status-danger/[0.06]";
      case "warn":
        return "text-status-warning-text border-status-warning-border bg-status-warning/[0.06]";
      case "pass":
        return "bg-text-secondary text-primary-fg border-transparent font-medium";
      case "fail":
        return "bg-status-danger text-primary-fg border-transparent font-medium";
      case "ok":
        return "text-text-muted border-border-subtle bg-bg-hover";
      default:
        return "text-text-muted border-border-subtle bg-bg-hover";
    }
  }
</script>

<div
  class="zavod-station min-w-0 [overflow-wrap:anywhere]"
  data-tool-call-id={tool.id}
  data-error={tool.status === "failed" ? "true" : undefined}
>
  <div class="zavod-st-head flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded-md px-1.5 py-1 text-[0.8125rem]">
    <!-- Calm 7px lamp dot matching design system -->
    <span class="flex w-3 shrink-0 items-center justify-center" aria-hidden="true">
      {#if isLiveRunning}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-status-running animate-pulse"></span>
      {:else if tool.status === "running"}
        <span
          class="h-[0.4375rem] w-[0.4375rem] rounded-full border-[1.5px] border-status-warning-border bg-transparent"
          aria-label="Не завершено"
        ></span>
      {:else if tool.status === "failed"}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-status-danger"></span>
      {:else}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-text-faint"></span>
      {/if}
    </span>

    <!-- Plain muted mono uppercase verb (no noisy pill box) -->
    <span class="w-[3.125rem] shrink-0 font-mono text-[0.6875rem] tracking-[0.06em] uppercase text-text-muted">
      {station.verb}
    </span>

    <!-- Clean parsed subject (dim directory + bright filename, or parsed shell command) -->
    <Tooltip
      text={station.fullTooltip}
      disabled={!station.fullTooltip}
      placement="top"
      class="min-w-0 flex-[1_1_6rem]"
    >
      <span class="flex min-w-0 flex-1 items-baseline truncate font-mono text-xs leading-[1.45]">
        {#each station.subjectParts as part, idx (idx)}
          <span
            class={part.tone === "dim"
              ? "shrink truncate text-text-muted"
              : "min-w-0 truncate text-text-primary"}
          >
            {part.text}
          </span>
        {/each}
      </span>
    </Tooltip>

    <!-- Quiet right-side context chips & underlined more toggle -->
    <div class="ml-auto flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1.5">
      {#if elapsedLabel}
        <span
          data-testid="tool-elapsed-clock"
          class="font-mono text-[0.6875rem] tabular-nums text-text-muted"
        >
          {elapsedLabel}
        </span>
      {/if}

      {#each station.chips as chip (chip.text)}
        {#if chip.title}
          <Tooltip text={chip.title} placement="top" class="min-w-0 max-w-full">
            <span
              class="inline-flex max-w-[11.25rem] truncate rounded-sm border px-[0.4375rem] py-[1px] font-mono text-[0.6875rem] leading-[0.984375rem] {chipClasses(chip.tone)}"
            >
              {chip.text}
            </span>
          </Tooltip>
        {:else}
          <span
            class="inline-flex max-w-[11.25rem] truncate rounded-sm border px-[0.4375rem] py-[1px] font-mono text-[0.6875rem] leading-[0.984375rem] {chipClasses(chip.tone)}"
          >
            {chip.text}
          </span>
        {/if}
      {/each}

      {#if tool.secretFile}
        <Tooltip text="Закрытый файл задачи: {tool.secretFile.name}" placement="top" class="min-w-0 max-w-full">
          <span
            data-testid="tool-secret-file-chip"
            data-secret-id={tool.secretFile.id}
            class="inline-flex max-w-[10rem] items-center gap-1 truncate rounded-sm px-[0.375rem] py-[1px] font-mono text-[0.6875rem] leading-[1.45] text-text-secondary ring-1 ring-inset ring-border-strong"
          >
            <LockKeyhole class="h-2.5 w-2.5 shrink-0" />
            <span class="truncate">{tool.secretFile.name}</span>
          </span>
        </Tooltip>
      {/if}

      {#if tool.childStreamId}
        {@const isExternalSubagent = Boolean(childStream?.targetSessionId)}
        {@const hasPendingDialog = Boolean(
          childStream?.hasPendingDialog && childStream.status === "running",
        )}
        <button
          type="button"
          data-focus-id="tool-subagent:{tool.id}"
          aria-expanded={isExternalSubagent && onInspectSubagent ? undefined : showInlineSubagent}
          onclick={() => {
            if (isExternalSubagent && onInspectSubagent) {
              onInspectSubagent(tool.childStreamId!);
              return;
            }
            toggleSection("subagent");
          }}
          class="inline-flex items-center gap-1 rounded-sm px-1.5 py-0.5 text-[0.6875rem] font-medium cursor-pointer {hasPendingDialog
            ? 'bg-status-warning-soft text-status-warning-text ring-1 ring-inset ring-status-warning/45 hover:bg-status-warning/20'
            : 'text-status-warning-text ring-1 ring-inset ring-status-warning/35 hover:bg-status-warning-soft'}"
        >
          <Network class="h-2.5 w-2.5" />
          {isExternalSubagent && onInspectSubagent
            ? childStream?.title || "subagent"
            : showInlineSubagent
              ? "hide subagent"
              : childStream?.title || "subagent"}
          {#if hasPendingDialog}
            <span aria-label="ждёт подтверждения" class="h-1.5 w-1.5 rounded-full bg-status-warning"></span>
          {/if}
        </button>

        {#if onInspectSubagent && !isExternalSubagent}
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
          class="font-mono text-[0.6875rem] text-text-muted underline decoration-text-faint underline-offset-[3px] transition-colors hover:text-text-primary hover:decoration-text-muted cursor-pointer"
        >
          {showMore ? "less" : "more"}
        </button>
      {/if}
    </div>
  </div>

  {#if showMore}
    <div class="mt-1 mb-2 ml-[4rem] space-y-2">
      {#if loadingDetails}
        <div
          data-testid="tool-details-loading"
          role="status"
          class="font-mono text-[0.6875rem] text-text-muted"
        >
          Загрузка деталей…
        </div>
      {:else if detailsError}
        <div
          data-testid="tool-details-error"
          role="alert"
          class="flex flex-wrap items-center gap-2 rounded-md border border-status-danger-border bg-status-danger-soft px-2.5 py-1.5 font-mono text-[0.6875rem] text-status-danger-text"
        >
          <span>{detailsError}</span>
          <button
            type="button"
            data-testid="tool-details-retry"
            onclick={() => loadDeferredDetails()}
            class="underline decoration-status-danger-text underline-offset-[3px] hover:text-status-danger-text cursor-pointer"
          >
            Повторить
          </button>
        </div>
      {/if}

      {#if station.scriptLines.length > 0}
        <div class="space-y-0.5 font-mono text-xs leading-[1.5]">
          {#each station.scriptLines as line, idx (idx)}
            <div class="flex min-w-0 items-baseline gap-1.5 whitespace-nowrap">
              <span class="shrink-0 text-text-faint">$</span>
              {#if line.envPrefix}
                <span class="shrink truncate text-text-muted">{line.envPrefix}</span>
              {/if}
              <span class="max-w-full truncate font-medium text-text-primary">{line.prog}</span>
              <span class="min-w-0 truncate">
                {#each line.args as arg, argIdx (argIdx)}
                  <span class={arg.dim ? "text-text-muted" : "text-text-secondary"}>{arg.text}</span>
                {/each}
              </span>
            </div>
          {/each}
          {#if station.moreScriptCount > 0}
            <div class="text-[0.6875rem] text-text-muted">
              … ещё {station.moreScriptCount}
            </div>
          {/if}
        </div>
      {/if}

      {#if effectiveTool.error}
        <div class="rounded-md border border-status-danger-border bg-status-danger-soft px-2.5 py-1.5 font-mono text-xs text-status-danger-text">
          {effectiveTool.error}
        </div>
      {/if}

      {#if station.schedulePrompt}
        <p class="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-secondary">{station.schedulePrompt}</p>
      {/if}

      {#if defineSubagentSpec}
        <div
          data-testid="tool-define-subagent"
          class="space-y-1.5 rounded-md border border-border-subtle bg-bg-code px-2.5 py-2 text-xs leading-[1.45]"
        >
          <div class="flex flex-wrap items-center gap-1.5">
            <span class="font-mono font-medium text-text-primary">
              {defineSubagentSpec.name}
            </span>
            {#each defineSubagentSpec.capabilities as cap (cap)}
              <span class="rounded-sm border border-border-default bg-bg-hover px-1.5 py-[1px] font-mono text-[0.6875rem] text-text-secondary">
                {cap}
              </span>
            {/each}
          </div>
          {#if defineSubagentSpec.description}
            <p class="text-text-secondary">{defineSubagentSpec.description}</p>
          {/if}
          {#if defineSubagentSpec.systemPrompt}
            <pre class="max-h-72 overflow-auto whitespace-pre-wrap break-words rounded-sm bg-bg-panel px-2 py-1.5 font-mono text-[0.6875rem] leading-[1.5] text-text-muted">{defineSubagentSpec.systemPrompt}</pre>
          {/if}
        </div>
      {/if}

      {#if planSteps && planSteps.length > 0}
        <ul
          data-testid="tool-plan-steps"
          class="space-y-1 rounded-md border border-border-subtle bg-bg-code px-2.5 py-2 text-xs leading-[1.45]"
        >
          {#each planSteps as step, idx (idx)}
            <li class="flex items-start gap-2">
              <span class="mt-[0.1875rem] flex h-3.5 w-3.5 shrink-0 items-center justify-center" aria-hidden="true">
                {#if step.status === "done"}
                  <Check class="h-3 w-3 text-status-running-text" />
                {:else if step.status === "in_progress"}
                  <span class="h-2 w-2 rounded-full bg-status-running"></span>
                {:else if step.status === "blocked"}
                  <AlertTriangle class="h-3 w-3 text-status-danger-text" />
                {:else if step.status === "skipped"}
                  <Minus class="h-3 w-3 text-text-muted" />
                {:else}
                  <Circle class="h-2.5 w-2.5 text-text-faint" />
                {/if}
              </span>
              <span
                class={step.status === "in_progress"
                  ? "font-medium text-text-primary"
                  : step.status === "done"
                    ? "text-text-muted"
                    : step.status === "blocked"
                      ? "font-medium text-status-danger-text"
                      : step.status === "skipped"
                        ? "line-through text-text-muted"
                        : "text-text-secondary"}
              >
                {step.title}
              </span>
            </li>
          {/each}
        </ul>
      {/if}

      {#if editDiff && parsedEditDiffLines.length > 0}
        <div
          data-testid="tool-edit-diff"
          class="overflow-hidden rounded-md border border-border-subtle bg-bg-field"
        >
          {#if editDiff.additions > 0 || editDiff.deletions > 0 || effectiveTool.outputTruncated}
            <div class="flex items-center justify-between gap-2 border-b border-border-subtle bg-bg-panel px-2.5 py-1 font-mono text-[0.6875rem]">
              <span class="truncate text-text-muted">{editDiff.filePath}</span>
              <span class="flex shrink-0 items-center gap-1.5 tabular-nums">
                {#if effectiveTool.outputTruncated}
                  <Badge tone="warning">truncated</Badge>
                {/if}
                {#if editDiff.additions > 0}
                  <span class="text-status-running-text">+{editDiff.additions}</span>
                {/if}
                {#if editDiff.deletions > 0}
                  <span class="text-status-danger-text">−{editDiff.deletions}</span>
                {/if}
              </span>
            </div>
          {/if}
          <div class="max-h-72 overflow-auto py-1 font-mono text-xs leading-[1.45]">
            {#each visibleEditDiffLines as line, idx (idx)}
              {#if line.kind === "hunk"}
                <div class="bg-bg-surface px-2.5 py-0.5 text-[0.6875rem] text-text-muted">
                  {line.text}
                </div>
              {:else if line.kind === "no_newline"}
                <div class="px-2.5 py-0.5 text-[0.6875rem] italic text-text-faint">
                  {line.text}
                </div>
              {:else}
                {@const rowClass =
                  line.kind === "add"
                    ? "bg-diff-add-bg text-diff-add-text"
                    : line.kind === "del"
                      ? "bg-diff-del-bg text-diff-del-text"
                      : "text-text-secondary"}
                {@const tokens = tokenizeCodeLine(line.content, editDiffSyntaxLang)}
                <div class="flex items-start px-2 {rowClass}">
                  <span class="w-4 shrink-0 select-none {line.kind === 'add' ? 'text-diff-add-text' : line.kind === 'del' ? 'text-diff-del-text' : 'text-text-faint'}">{line.kind === "add" ? "+" : line.kind === "del" ? "-" : " "}</span>
                  <span class="min-w-0 flex-1 whitespace-pre-wrap break-words">{#each tokens as tok, tIdx (tIdx)}{#if tok.kind === "plain"}{tok.text}{:else}<span class={syntaxTokenColorClass(tok.kind)}>{tok.text}</span>{/if}{/each}</span>
                </div>
              {/if}
            {/each}
          </div>
          {#if hiddenEditDiffCount > 0}
            <button
              type="button"
              onclick={() => (diffExpandedFull = true)}
              class="w-full border-t border-border-subtle bg-bg-panel px-2.5 py-1 text-left font-mono text-[0.6875rem] text-text-muted hover:text-text-primary cursor-pointer"
            >
              Показать ещё {hiddenEditDiffCount} строк…
            </button>
          {/if}
        </div>
      {/if}

      {#if showRawFormattedOutput && formattedOutput}
        <div class="rounded-md border border-border-subtle bg-bg-code px-2.5 py-2">
          {#if effectiveTool.outputTruncated}
            <div class="mb-1 flex items-center justify-end">
              <Badge tone="warning">truncated</Badge>
            </div>
          {/if}
          <pre
            class="max-h-72 overflow-auto whitespace-pre-wrap break-words font-mono text-xs leading-[1.55] {effectiveTool.status === 'failed'
              ? 'text-status-danger-text'
              : 'text-text-secondary'}"
          >{formattedOutput}</pre>
        </div>
      {:else if effectiveTool.outputPruned && !editDiff}
        <div
          data-testid="tool-output-pruned"
          class="rounded-md border border-border-subtle bg-bg-code px-2.5 py-2 font-mono text-xs text-text-muted"
        >
          Содержимое очищено политикой хранения архива.
        </div>
      {/if}

      <!-- Technical details nested disclosure -->
      <div class="pt-0.5">
        <button
          type="button"
          data-focus-id="tool-tech:{tool.id}"
          aria-expanded={showTechnical}
          onclick={() => toggleSection("technical")}
          class="inline-flex items-center gap-1 font-mono text-[0.6875rem] text-text-muted underline decoration-text-faint underline-offset-[3px] hover:text-text-primary cursor-pointer"
        >
          {#if showTechnical}
            <ChevronDown class="h-3 w-3" />
          {:else}
            <ChevronRight class="h-3 w-3" />
          {/if}
          <Code2 class="h-3 w-3" />
          <span>Технические детали</span>
        </button>

        {#if showTechnical}
          <div class="mt-2 space-y-2">
            {#if effectiveTool.rawArguments}
              <div>
                <div class="mb-1 text-[0.625rem] uppercase tracking-wider text-text-muted">
                  rawArguments
                </div>
                <pre class="max-h-56 overflow-auto rounded-md border border-border-subtle bg-bg-code p-2 font-mono text-[0.6875rem] leading-[1.45] text-text-secondary">{formatRawArguments(effectiveTool.rawArguments)}</pre>
              </div>
            {/if}

            <div>
              <div class="mb-1 text-[0.625rem] uppercase tracking-wider text-text-muted">
                Canonical ToolCallEventPayload
              </div>
              <pre class="max-h-56 overflow-auto rounded-md border border-border-subtle bg-bg-code p-2 font-mono text-[0.6875rem] leading-[1.45] text-text-secondary">{formatJsonSafe(effectiveTool.canonical)}</pre>
            </div>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  {#if showInlineSubagent && tool.childStreamId && renderSubagent}
    <div class="mt-2 ml-[4rem] rounded-lg border border-status-warning-border bg-bg-field p-2.5">
      <div class="mb-2 flex items-center justify-between border-b border-border-subtle pb-1.5 text-[0.6875rem]">
        <div class="flex items-center gap-1.5 text-status-warning-text">
          <Network class="h-3 w-3" />
          <span class="font-medium">{childStream?.title || tool.childStreamId}</span>
        </div>
        {#if childStream}
          <Badge tone="neutral" mono>{childStream.status}</Badge>
        {/if}
      </div>
      {#if isChildCycle}
        <p data-testid="subagent-cycle-guard" class="text-[0.6875rem] text-status-warning-text">
          Ссылка ведёт на родительский поток ({tool.childStreamId}); рекурсивный показ остановлен.
        </p>
      {:else}
        {@render renderSubagent(tool.childStreamId)}
      {/if}
    </div>
  {/if}
</div>

<style>
  .zavod-station {
    scroll-margin-top: var(--feed-inset, 0px);
  }

  .zavod-st-head:hover {
    background: var(--zavod-bg-hover);
  }
</style>
