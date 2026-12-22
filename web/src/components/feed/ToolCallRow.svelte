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
        return "text-[#ef6b60] border-[#ef6b60]/35 bg-[#ef6b60]/[0.06]";
      case "warn":
        return "text-[#e9a43b] border-[#e9a43b]/35 bg-[#e9a43b]/[0.06]";
      case "pass":
        return "bg-[#b4b2aa] text-[#0b0b0a] border-transparent font-medium";
      case "fail":
        return "bg-[#ef6b60] text-[#0b0b0a] border-transparent font-medium";
      case "ok":
        return "text-[#9f9f98] border-[rgba(240,236,224,0.07)] bg-[rgba(240,236,224,0.035)]";
      default:
        return "text-[#8e8e88] border-[rgba(240,236,224,0.07)] bg-[rgba(240,236,224,0.03)]";
    }
  }
</script>

<div
  class="zavod-station min-w-0 [overflow-wrap:anywhere]"
  data-tool-call-id={tool.id}
  data-error={tool.status === "failed" ? "true" : undefined}
>
  <div class="zavod-st-head flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded-[0.375rem] px-1.5 py-1 text-[0.78125rem]">
    <!-- Calm 7px lamp dot matching design system -->
    <span class="flex w-3 shrink-0 items-center justify-center" aria-hidden="true">
      {#if isLiveRunning}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#4fd69c] animate-pulse"></span>
      {:else if tool.status === "running"}
        <span
          class="h-[0.4375rem] w-[0.4375rem] rounded-full border-[1.5px] border-[#e9a43b] bg-transparent"
          aria-label="Не завершено"
        ></span>
      {:else if tool.status === "failed"}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#ef6b60]"></span>
      {:else}
        <span class="h-[0.4375rem] w-[0.4375rem] rounded-full bg-[#5a5a55]"></span>
      {/if}
    </span>

    <!-- Plain muted mono uppercase verb (no noisy pill box) -->
    <span class="w-[3.125rem] shrink-0 font-mono text-[0.6875rem] tracking-[0.06em] uppercase text-[#8b8b85]">
      {station.verb}
    </span>

    <!-- Clean parsed subject (dim directory + bright filename, or parsed shell command) -->
    <Tooltip
      text={station.fullTooltip}
      disabled={!station.fullTooltip}
      placement="top"
      class="min-w-0 flex-[1_1_6rem]"
    >
      <span class="flex min-w-0 flex-1 items-baseline truncate font-mono text-[0.75rem] leading-[1.45]">
        {#each station.subjectParts as part, idx (idx)}
          <span
            class={part.tone === "dim"
              ? "shrink truncate text-[#8b8b85]"
              : "min-w-0 truncate text-[#e5e4de]"}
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
          class="font-mono text-[0.6875rem] tabular-nums text-[#8e8e88]"
        >
          {elapsedLabel}
        </span>
      {/if}

      {#each station.chips as chip (chip.text)}
        {#if chip.title}
          <Tooltip text={chip.title} placement="top" class="min-w-0 max-w-full">
            <span
              class="inline-flex max-w-[11.25rem] truncate rounded-[0.25rem] border px-[0.4375rem] py-[1px] font-mono text-[0.65625rem] leading-[0.984375rem] {chipClasses(chip.tone)}"
            >
              {chip.text}
            </span>
          </Tooltip>
        {:else}
          <span
            class="inline-flex max-w-[11.25rem] truncate rounded-[0.25rem] border px-[0.4375rem] py-[1px] font-mono text-[0.65625rem] leading-[0.984375rem] {chipClasses(chip.tone)}"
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
            class="inline-flex max-w-[10rem] items-center gap-1 truncate rounded-[0.25rem] px-[0.375rem] py-[1px] font-mono text-[0.65625rem] leading-[1.45] text-[#a8a7a0] ring-1 ring-inset ring-[#ffffff1c]"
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
          class="inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[0.65625rem] font-medium cursor-pointer {hasPendingDialog
            ? 'bg-[#ffc658]/15 text-[#ffc658] ring-1 ring-inset ring-[#ffc658]/45 hover:bg-[#ffc658]/20'
            : 'text-[#e9a43b] ring-1 ring-inset ring-[#e9a43b]/35 hover:bg-[#e9a43b]/10'}"
        >
          <Network class="h-2.5 w-2.5" />
          {isExternalSubagent && onInspectSubagent
            ? childStream?.title || "subagent"
            : showInlineSubagent
              ? "hide subagent"
              : childStream?.title || "subagent"}
          {#if hasPendingDialog}
            <span aria-label="ждёт подтверждения" class="h-1.5 w-1.5 rounded-full bg-[#ffc658]"></span>
          {/if}
        </button>

        {#if onInspectSubagent && !isExternalSubagent}
          <Tooltip text="Inspect subagent in right panel" placement="top">
            <button
              type="button"
              data-focus-id="tool-inspect:{tool.id}"
              onclick={() => onInspectSubagent(tool.childStreamId!)}
              aria-label="Inspect subagent in right panel"
              class="rounded p-0.5 text-[#8e8e88] hover:bg-[#ffffff0d] hover:text-[#ecebe6] cursor-pointer"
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
          class="font-mono text-[0.6875rem] text-[#8e8e88] underline decoration-[#484842] underline-offset-[3px] transition-colors hover:text-[#ecebe6] hover:decoration-[#8e8e88] cursor-pointer"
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
          class="font-mono text-[0.6875rem] text-[#8e8e88]"
        >
          Загрузка деталей…
        </div>
      {:else if detailsError}
        <div
          data-testid="tool-details-error"
          role="alert"
          class="flex flex-wrap items-center gap-2 rounded-[0.375rem] border border-[#ef6b60]/30 bg-[#ef6b60]/10 px-2.5 py-1.5 font-mono text-[0.6875rem] text-[#ef6b60]"
        >
          <span>{detailsError}</span>
          <button
            type="button"
            data-testid="tool-details-retry"
            onclick={() => loadDeferredDetails()}
            class="underline decoration-[#ef6b60]/60 underline-offset-[3px] hover:text-[#f7b1aa] cursor-pointer"
          >
            Повторить
          </button>
        </div>
      {/if}

      {#if station.scriptLines.length > 0}
        <div class="space-y-0.5 font-mono text-[0.71875rem] leading-[1.5]">
          {#each station.scriptLines as line, idx (idx)}
            <div class="flex min-w-0 items-baseline gap-1.5 whitespace-nowrap">
              <span class="shrink-0 text-[#5a5a55]">$</span>
              {#if line.envPrefix}
                <span class="shrink truncate text-[#8b8b85]">{line.envPrefix}</span>
              {/if}
              <span class="max-w-full truncate font-medium text-[#e5e4de]">{line.prog}</span>
              <span class="min-w-0 truncate">
                {#each line.args as arg, argIdx (argIdx)}
                  <span class={arg.dim ? "text-[#8b8b85]" : "text-[#c4c3bc]"}>{arg.text}</span>
                {/each}
              </span>
            </div>
          {/each}
          {#if station.moreScriptCount > 0}
            <div class="text-[0.6875rem] text-[#8b8b85]">
              … ещё {station.moreScriptCount}
            </div>
          {/if}
        </div>
      {/if}

      {#if effectiveTool.error}
        <div class="rounded-[0.375rem] border border-[#ef6b60]/30 bg-[#ef6b60]/10 px-2.5 py-1.5 font-mono text-[0.71875rem] text-[#ef6b60]">
          {effectiveTool.error}
        </div>
      {/if}

      {#if station.schedulePrompt}
        <p class="whitespace-pre-wrap break-words text-[0.75rem] leading-relaxed text-text-secondary">{station.schedulePrompt}</p>
      {/if}

      {#if defineSubagentSpec}
        <div
          data-testid="tool-define-subagent"
          class="space-y-1.5 rounded-[0.375rem] border border-[#ffffff12] bg-[#0d0e0c] px-2.5 py-2 text-[0.75rem] leading-[1.45]"
        >
          <div class="flex flex-wrap items-center gap-1.5">
            <span class="font-mono font-medium text-[#ecebe6]">
              {defineSubagentSpec.name}
            </span>
            {#each defineSubagentSpec.capabilities as cap (cap)}
              <span class="rounded-[0.25rem] border border-[#ffffff18] bg-[#ffffff08] px-1.5 py-[1px] font-mono text-[0.65625rem] text-[#b4b2aa]">
                {cap}
              </span>
            {/each}
          </div>
          {#if defineSubagentSpec.description}
            <p class="text-[#bdbeb8]">{defineSubagentSpec.description}</p>
          {/if}
          {#if defineSubagentSpec.systemPrompt}
            <pre class="max-h-72 overflow-auto whitespace-pre-wrap break-words rounded-[0.25rem] bg-[#141413] px-2 py-1.5 font-mono text-[0.6875rem] leading-[1.5] text-[#9a9992]">{defineSubagentSpec.systemPrompt}</pre>
          {/if}
        </div>
      {/if}

      {#if planSteps && planSteps.length > 0}
        <ul
          data-testid="tool-plan-steps"
          class="space-y-1 rounded-[0.375rem] border border-[#ffffff12] bg-[#0d0e0c] px-2.5 py-2 text-[0.75rem] leading-[1.45]"
        >
          {#each planSteps as step, idx (idx)}
            <li class="flex items-start gap-2">
              <span class="mt-[0.1875rem] flex h-3.5 w-3.5 shrink-0 items-center justify-center" aria-hidden="true">
                {#if step.status === "done"}
                  <Check class="h-3 w-3 text-[#4fd69c]" />
                {:else if step.status === "in_progress"}
                  <span class="h-2 w-2 rounded-full bg-[#4fd69c]"></span>
                {:else if step.status === "blocked"}
                  <AlertTriangle class="h-3 w-3 text-[#ef6b60]" />
                {:else if step.status === "skipped"}
                  <Minus class="h-3 w-3 text-[#73716a]" />
                {:else}
                  <Circle class="h-2.5 w-2.5 text-[#6b6a64]" />
                {/if}
              </span>
              <span
                class={step.status === "in_progress"
                  ? "font-medium text-[#ecebe6]"
                  : step.status === "done"
                    ? "text-[#9a9992]"
                    : step.status === "blocked"
                      ? "font-medium text-[#f3b6ae]"
                      : step.status === "skipped"
                        ? "line-through text-[#73716a]"
                        : "text-[#bdbeb8]"}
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
          class="overflow-hidden rounded-[0.375rem] border border-[#ffffff12] bg-[#10100f]"
        >
          {#if editDiff.additions > 0 || editDiff.deletions > 0 || effectiveTool.outputTruncated}
            <div class="flex items-center justify-between gap-2 border-b border-[#ffffff0d] bg-[#141413] px-2.5 py-1 font-mono text-[0.65625rem]">
              <span class="truncate text-[#999992]">{editDiff.filePath}</span>
              <span class="flex shrink-0 items-center gap-1.5 tabular-nums">
                {#if effectiveTool.outputTruncated}
                  <Badge tone="warning">truncated</Badge>
                {/if}
                {#if editDiff.additions > 0}
                  <span class="text-[#72d8a6]">+{editDiff.additions}</span>
                {/if}
                {#if editDiff.deletions > 0}
                  <span class="text-[#ea8f86]">−{editDiff.deletions}</span>
                {/if}
              </span>
            </div>
          {/if}
          <div class="max-h-72 overflow-auto py-1 font-mono text-[0.71875rem] leading-[1.45]">
            {#each visibleEditDiffLines as line, idx (idx)}
              {#if line.kind === "hunk"}
                <div class="bg-[#181817] px-2.5 py-0.5 text-[0.65625rem] text-[#8e8e88]">
                  {line.text}
                </div>
              {:else if line.kind === "no_newline"}
                <div class="px-2.5 py-0.5 text-[0.65625rem] italic text-[#666660]">
                  {line.text}
                </div>
              {:else}
                {@const rowClass =
                  line.kind === "add"
                    ? "bg-[#173329] text-[#e6f2eb]"
                    : line.kind === "del"
                      ? "bg-[#372120] text-[#f3e1df]"
                      : "text-[#b8b7b0]"}
                {@const tokens = tokenizeCodeLine(line.content, editDiffSyntaxLang)}
                <div class="flex items-start px-2 {rowClass}">
                  <span class="w-4 shrink-0 select-none {line.kind === 'add' ? 'text-[#a2e5bd]' : line.kind === 'del' ? 'text-[#efaaa4]' : 'text-[#666660]'}">{line.kind === "add" ? "+" : line.kind === "del" ? "-" : " "}</span>
                  <span class="min-w-0 flex-1 whitespace-pre-wrap break-words">{#each tokens as tok, tIdx (tIdx)}{#if tok.kind === "plain"}{tok.text}{:else}<span class={syntaxTokenColorClass(tok.kind)}>{tok.text}</span>{/if}{/each}</span>
                </div>
              {/if}
            {/each}
          </div>
          {#if hiddenEditDiffCount > 0}
            <button
              type="button"
              onclick={() => (diffExpandedFull = true)}
              class="w-full border-t border-[#ffffff0d] bg-[#141413] px-2.5 py-1 text-left font-mono text-[0.65625rem] text-[#9a9992] hover:text-[#ecebe6] cursor-pointer"
            >
              Показать ещё {hiddenEditDiffCount} строк…
            </button>
          {/if}
        </div>
      {/if}

      {#if showRawFormattedOutput && formattedOutput}
        <div class="rounded-[0.375rem] border border-[#ffffff12] bg-[#0d0e0c] px-2.5 py-2">
          {#if effectiveTool.outputTruncated}
            <div class="mb-1 flex items-center justify-end">
              <Badge tone="warning">truncated</Badge>
            </div>
          {/if}
          <pre
            class="max-h-72 overflow-auto whitespace-pre-wrap break-words font-mono text-[0.71875rem] leading-[1.55] {effectiveTool.status === 'failed'
              ? 'text-[#ef6b60]'
              : 'text-[#b4b2aa]'}"
          >{formattedOutput}</pre>
        </div>
      {:else if effectiveTool.outputPruned && !editDiff}
        <div
          data-testid="tool-output-pruned"
          class="rounded-[0.375rem] border border-[#ffffff10] bg-[#0d0e0c] px-2.5 py-2 font-mono text-[0.71875rem] text-[#8b8b85]"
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
          class="inline-flex items-center gap-1 font-mono text-[0.6875rem] text-[#8b8b85] underline decoration-[#484842] underline-offset-[3px] hover:text-[#ecebe6] cursor-pointer"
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
                <div class="mb-1 text-[0.625rem] uppercase tracking-wider text-[#8b8b85]">
                  rawArguments
                </div>
                <pre class="max-h-56 overflow-auto rounded-[0.375rem] border border-[#ffffff12] bg-[#0d0e0c] p-2 font-mono text-[0.65625rem] leading-[1.45] text-[#b4b2aa]">{formatRawArguments(effectiveTool.rawArguments)}</pre>
              </div>
            {/if}

            <div>
              <div class="mb-1 text-[0.625rem] uppercase tracking-wider text-[#8b8b85]">
                Canonical ToolCallEventPayload
              </div>
              <pre class="max-h-56 overflow-auto rounded-[0.375rem] border border-[#ffffff12] bg-[#0d0e0c] p-2 font-mono text-[0.65625rem] leading-[1.45] text-[#b4b2aa]">{formatJsonSafe(effectiveTool.canonical)}</pre>
            </div>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  {#if showInlineSubagent && tool.childStreamId && renderSubagent}
    <div class="mt-2 ml-[4rem] rounded-[0.5rem] border border-[#e9a43b]/25 bg-[#121210] p-2.5">
      <div class="mb-2 flex items-center justify-between border-b border-[#ffffff12] pb-1.5 text-[0.6875rem]">
        <div class="flex items-center gap-1.5 text-[#e9a43b]">
          <Network class="h-3 w-3" />
          <span class="font-medium">{childStream?.title || tool.childStreamId}</span>
        </div>
        {#if childStream}
          <Badge tone="neutral" mono>{childStream.status}</Badge>
        {/if}
      </div>
      {#if isChildCycle}
        <p data-testid="subagent-cycle-guard" class="text-[0.6875rem] text-[#e9a43b]">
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
    background: rgba(240, 236, 224, 0.035);
  }
</style>
