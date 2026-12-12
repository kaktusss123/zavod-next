<script lang="ts">
  import ChevronsDown from "lucide-svelte/icons/chevrons-down";
  import ChevronsUp from "lucide-svelte/icons/chevrons-up";
  import ChevronsUpDown from "lucide-svelte/icons/chevrons-up-down";
  import { tick, untrack } from "svelte";
  import {
    diffSideLabel,
    parseDiffHunkSections,
    parseUnifiedDiffPatch,
    type DiffFile,
    type FileLineTarget,
    type UnifiedDiffLine,
  } from "../../lib/diffFiles.js";
  import {
    detectSyntaxLanguage,
    syntaxTokenColorClass,
    tokenizeCodeLine,
  } from "../../lib/syntaxHighlight.js";
  import type { ChangesDiffStore } from "../../stores/changesDiff.svelte.js";
  import Badge from "../ui/Badge.svelte";

  const CONTEXT_EXPAND_STEP = 20;

  interface GapExpansion {
    readonly top: number;
    readonly bottom: number;
  }

  interface ExpandedContextRow {
    readonly oldLine: number | null;
    readonly newLine: number | null;
    readonly content: string;
  }

  interface LoadedContextResult {
    readonly lines: readonly string[];
    readonly truncated: boolean;
  }

  interface Props {
    file: DiffFile;
    fileKey: string;
    nodeId: string | null;
    sessionId: string | null;
    changes: ChangesDiffStore;
    active: boolean;
    disableStagedExpand?: boolean;
    onLoadFileLines?: (
      file: DiffFile,
      options: { readonly useOldVersion: boolean; readonly ref?: string },
    ) => Promise<LoadedContextResult | null>;
    onOpenLine?: (
      file: DiffFile,
      target: FileLineTarget,
      triggerEl: HTMLElement | null,
      options?: { readonly useOldVersion?: boolean },
    ) => void;
  }

  let {
    file,
    fileKey,
    nodeId,
    sessionId,
    changes,
    active,
    disableStagedExpand = false,
    onLoadFileLines,
    onOpenLine,
  }: Props = $props();

  let preEl = $state<HTMLElement | null>(null);
  let restoring = false;
  let loadedLines = $state<readonly string[] | null>(null);
  let loadedTruncated = $state(false);
  let loadingContext = $state(false);
  let contextError = $state<string | null>(null);
  let gapExpanded = $state<Record<number, GapExpansion>>({});
  let loadSeq = 0;

  const parsedLines = $derived(
    file.patch ? parseUnifiedDiffPatch(file.patch) : [],
  );
  const sections = $derived(parseDiffHunkSections(parsedLines));
  const syntaxLang = $derived(detectSyntaxLanguage(file.path));
  const sideLabel = $derived(diffSideLabel(file));
  const isDeleted = $derived(file.status === "deleted");
  const isWholeNewFile = $derived(
    file.status === "added" || file.status === "untracked",
  );
  const effectiveLeftRef = $derived(file.leftRef ?? "");
  const effectiveRightRef = $derived(file.rightRef ?? "");
  const canExpandContext = $derived(
    Boolean(
      onLoadFileLines &&
        !file.binary &&
        !file.truncated &&
        sections.hunks.length > 0 &&
        (!isDeleted || effectiveLeftRef) &&
        !(file.staged && disableStagedExpand && !effectiveRightRef),
    ),
  );

  // Reset cached context lines whenever the underlying patch or revision changes.
  $effect(() => {
    void fileKey;
    void file.patch;
    void effectiveLeftRef;
    void effectiveRightRef;
    loadSeq += 1;
    loadedLines = null;
    loadedTruncated = false;
    loadingContext = false;
    contextError = null;
    gapExpanded = {};
  });

  const HUNK_HEADER_RE = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@(?:\s*(.*))?$/;

  function formatHunkHeader(raw: string): string {
    const match = HUNK_HEADER_RE.exec(raw.trim());
    if (!match) return raw;
    const oldStart = Number.parseInt(match[1]!, 10);
    const oldCount = match[2] !== undefined ? Number.parseInt(match[2], 10) : 1;
    const newStart = Number.parseInt(match[3]!, 10);
    const newCount = match[4] !== undefined ? Number.parseInt(match[4], 10) : 1;
    const context = (match[5] ?? "").trim();
    let rangeLabel: string;
    if (newCount === 0 || newStart === 0) {
      rangeLabel =
        oldCount <= 1
          ? `Удалена строка ${oldStart}`
          : `Удалены строки ${oldStart}–${oldStart + oldCount - 1}`;
    } else {
      rangeLabel =
        newCount <= 1
          ? `Строка ${newStart}`
          : `Строки ${newStart}–${newStart + newCount - 1}`;
    }
    return context ? `${rangeLabel} · ${context}` : rangeLabel;
  }

  function formatRussianLineCount(count: number): string {
    const mod100 = Math.abs(count) % 100;
    const mod10 = mod100 % 10;
    if (mod100 >= 11 && mod100 <= 19) return `${count} строк`;
    if (mod10 === 1) return `${count} строку`;
    if (mod10 >= 2 && mod10 <= 4) return `${count} строки`;
    return `${count} строк`;
  }

  const showMetaBar = $derived(
    Boolean(
      file.staged ||
        file.truncated ||
        (file.oldPath && file.oldPath !== file.path),
    ),
  );

  function buildLineTarget(
    hunkLines: readonly UnifiedDiffLine[],
    idx: number,
    line: UnifiedDiffLine,
  ): { target: FileLineTarget; useOldVersion: boolean } | null {
    if (isDeleted) {
      if (line.oldLine === null || !effectiveLeftRef) return null;
      return {
        useOldVersion: true,
        target: {
          line: line.oldLine,
          expectedText: line.content,
          sourceSide: "git_ref",
        },
      };
    }
    if (line.newLine === null) return null;
    let contextBefore: string | undefined;
    for (let j = idx - 1; j >= 0; j--) {
      const prev = hunkLines[j]!;
      if (prev.newLine !== null) {
        contextBefore = prev.content;
        break;
      }
      if (prev.kind === "hunk" || prev.kind === "meta") break;
    }
    let contextAfter: string | undefined;
    for (let j = idx + 1; j < hunkLines.length; j++) {
      const next = hunkLines[j]!;
      if (next.newLine !== null) {
        contextAfter = next.content;
        break;
      }
      if (next.kind === "hunk" || next.kind === "meta") break;
    }
    return {
      useOldVersion: false,
      target: {
        line: line.newLine,
        expectedText: line.content,
        ...(contextBefore !== undefined ? { contextBefore } : {}),
        ...(contextAfter !== undefined ? { contextAfter } : {}),
        sourceSide: effectiveRightRef
          ? "git_ref"
          : file.staged
            ? "staged_index"
            : "working_tree",
      },
    };
  }

  async function ensureLinesLoaded(): Promise<LoadedContextResult | null> {
    if (loadedLines !== null) {
      return { lines: loadedLines, truncated: loadedTruncated };
    }
    if (!onLoadFileLines) return null;
    const seq = ++loadSeq;
    loadingContext = true;
    contextError = null;
    try {
      const result = await onLoadFileLines(file, {
        useOldVersion: isDeleted,
        ref: isDeleted ? effectiveLeftRef : effectiveRightRef || undefined,
      });
      if (seq !== loadSeq) return null;
      if (!result) {
        contextError = "Не удалось загрузить скрытый контекст файла.";
        return null;
      }
      loadedLines = result.lines;
      loadedTruncated = result.truncated;
      return result;
    } catch (err) {
      if (seq !== loadSeq) return null;
      contextError =
        err instanceof Error ? err.message : "Не удалось загрузить скрытый контекст.";
      return null;
    } finally {
      if (seq === loadSeq) {
        loadingContext = false;
      }
    }
  }

  async function expandGap(
    gapId: number,
    direction: "up" | "down" | "all",
    startLine: number,
    endLine: number | null,
    totalGapSize: number | null,
  ): Promise<void> {
    const loaded = await ensureLinesLoaded();
    if (!loaded) return;
    const cur = gapExpanded[gapId] ?? { top: 0, bottom: 0 };

    if (direction === "up" && loaded.truncated && endLine !== null && endLine > loaded.lines.length) {
      contextError =
        "Файл обрезан по лимиту размера — скрытый контекст ниже загруженной части недоступен.";
      return;
    }

    // Determine whether the lines requested for this expansion exist in the loaded prefix.
    let neededMaxLine = startLine;
    if (direction === "all" && endLine !== null) {
      neededMaxLine = endLine;
    } else if (direction === "down") {
      neededMaxLine = startLine + cur.top + CONTEXT_EXPAND_STEP - 1;
      if (endLine !== null) neededMaxLine = Math.min(endLine, neededMaxLine);
    } else if (endLine !== null) {
      neededMaxLine = endLine;
    }

    if (loaded.truncated && neededMaxLine > loaded.lines.length) {
      const availableFrom =
        direction === "down" ? startLine + cur.top : startLine;
      if (availableFrom > loaded.lines.length) {
        contextError =
          "Файл обрезан по лимиту размера — скрытый контекст ниже загруженной части недоступен.";
        return;
      }
      contextError =
        "Файл обрезан по лимиту размера — показана только доступная часть контекста.";
    }

    if (direction === "all" && totalGapSize !== null) {
      if (loaded.truncated && endLine !== null && endLine > loaded.lines.length) {
        const availableCount = Math.max(0, loaded.lines.length - startLine + 1);
        gapExpanded = {
          ...gapExpanded,
          [gapId]: { top: Math.max(cur.top, availableCount), bottom: cur.bottom },
        };
        return;
      }
      gapExpanded = {
        ...gapExpanded,
        [gapId]: { top: totalGapSize, bottom: 0 },
      };
      return;
    }
    if (direction === "down") {
      const availableInLoaded = Math.max(0, loaded.lines.length - startLine + 1);
      let maxReachable =
        totalGapSize !== null ? totalGapSize - cur.bottom : availableInLoaded;
      if (loaded.truncated) {
        maxReachable = Math.min(maxReachable, availableInLoaded);
      }
      const nextTop = Math.min(maxReachable, cur.top + CONTEXT_EXPAND_STEP);
      gapExpanded = {
        ...gapExpanded,
        [gapId]: { top: Math.max(cur.top, nextTop), bottom: cur.bottom },
      };
      return;
    }
    const nextBottom =
      totalGapSize !== null
        ? Math.min(totalGapSize - cur.top, cur.bottom + CONTEXT_EXPAND_STEP)
        : cur.bottom + CONTEXT_EXPAND_STEP;
    gapExpanded = {
      ...gapExpanded,
      [gapId]: { top: cur.top, bottom: Math.max(cur.bottom, nextBottom) },
    };
  }

  function gapInfoForIndex(gapId: number): {
    readonly startLine: number;
    readonly endLine: number | null;
    readonly deltaOldMinusNew: number;
    readonly totalSize: number | null;
    readonly topRows: readonly ExpandedContextRow[];
    readonly bottomRows: readonly ExpandedContextRow[];
    readonly remaining: number | null;
    readonly showControls: boolean;
  } {
    const hunks = sections.hunks;
    const isTop = gapId === 0;
    const isTail = gapId === hunks.length;
    let startLine = 1;
    let endLine: number | null = null;
    let deltaOldMinusNew = 0;

    if (isDeleted) {
      if (isTop) {
        startLine = 1;
        endLine = Math.max(0, hunks[0]!.oldStart - 1);
      } else if (isTail) {
        const last = hunks[hunks.length - 1]!;
        startLine = last.oldEnd + 1;
        endLine = loadedLines ? loadedLines.length : null;
      } else {
        const prev = hunks[gapId - 1]!;
        const next = hunks[gapId]!;
        startLine = prev.oldEnd + 1;
        endLine = next.oldStart - 1;
      }
    } else if (isTop) {
      const first = hunks[0]!;
      startLine = 1;
      endLine = Math.max(0, first.newStart - 1);
      deltaOldMinusNew = first.oldStart - first.newStart;
    } else if (isTail) {
      const last = hunks[hunks.length - 1]!;
      startLine = last.newEnd + 1;
      endLine = loadedLines ? loadedLines.length : null;
      deltaOldMinusNew = last.oldEnd - last.newEnd;
    } else {
      const prev = hunks[gapId - 1]!;
      const next = hunks[gapId]!;
      startLine = prev.newEnd + 1;
      endLine = next.newStart - 1;
      deltaOldMinusNew = next.oldStart - next.newStart;
    }

    const totalSize =
      endLine !== null ? Math.max(0, endLine - startLine + 1) : null;
    const exp = gapExpanded[gapId] ?? { top: 0, bottom: 0 };

    const buildRows = (from: number, to: number): ExpandedContextRow[] => {
      if (!loadedLines || to < from) return [];
      const rows: ExpandedContextRow[] = [];
      const clampedTo = Math.min(to, loadedLines.length);
      for (let ln = Math.max(1, from); ln <= clampedTo; ln++) {
        const content = loadedLines[ln - 1] ?? "";
        if (isDeleted) {
          rows.push({ oldLine: ln, newLine: null, content });
        } else {
          const oldLn = ln + deltaOldMinusNew;
          rows.push({
            oldLine: oldLn > 0 ? oldLn : null,
            newLine: ln,
            content,
          });
        }
      }
      return rows;
    };

    if (isTail) {
      const shown =
        totalSize !== null ? Math.min(exp.top, totalSize) : exp.top;
      const topRows =
        shown > 0 ? buildRows(startLine, startLine + shown - 1) : [];
      const remaining =
        totalSize !== null ? Math.max(0, totalSize - shown) : null;
      const showControls =
        canExpandContext &&
        !isWholeNewFile &&
        !isDeleted &&
        (!loadedTruncated || (loadedLines !== null && startLine + shown <= loadedLines.length)) &&
        (remaining === null || remaining > 0);
      return {
        startLine,
        endLine,
        deltaOldMinusNew,
        totalSize,
        topRows,
        bottomRows: [],
        remaining,
        showControls,
      };
    }

    const size = totalSize ?? 0;
    const clampedTop = Math.min(exp.top, size);
    const clampedBottom = Math.min(exp.bottom, Math.max(0, size - clampedTop));
    const remaining = Math.max(0, size - clampedTop - clampedBottom);

    const topRows =
      clampedTop > 0 ? buildRows(startLine, startLine + clampedTop - 1) : [];
    const bottomRows =
      clampedBottom > 0 && endLine !== null
        ? buildRows(endLine - clampedBottom + 1, endLine)
        : [];

    const showControls = canExpandContext && remaining > 0;
    return {
      startLine,
      endLine,
      deltaOldMinusNew,
      totalSize: size,
      topRows,
      bottomRows,
      remaining,
      showControls,
    };
  }

  // Restore both scroll axes once per mount/activation/target without overwriting saved offsets on teardown.
  $effect(() => {
    const el = preEl;
    const targetNodeId = nodeId;
    const targetSessionId = sessionId;
    const targetFileKey = fileKey;
    const isActive = active;
    if (!el || !isActive || !targetNodeId || !targetSessionId) return;

    let cancelled = false;
    const saved = untrack(() =>
      changes.getPatchScroll(targetNodeId, targetSessionId, targetFileKey),
    );
    const needsApply =
      saved.scrollTop > 0 ||
      saved.scrollLeft > 0 ||
      el.scrollTop !== 0 ||
      el.scrollLeft !== 0;

    if (!needsApply) {
      restoring = false;
    } else {
      restoring = true;
      el.scrollTop = saved.scrollTop;
      el.scrollLeft = saved.scrollLeft;
      void tick().then(() => {
        if (cancelled) return;
        if (preEl === el && active && el.isConnected) {
          el.scrollTop = saved.scrollTop;
          el.scrollLeft = saved.scrollLeft;
        }
        restoring = false;
      });
    }

    return () => {
      cancelled = true;
      restoring = true;
    };
  });

  function handleScroll(): void {
    if (!preEl || !preEl.isConnected || !active || restoring || !nodeId || !sessionId) {
      return;
    }
    changes.setPatchScroll(
      nodeId,
      sessionId,
      fileKey,
      preEl.scrollTop,
      preEl.scrollLeft,
    );
  }
</script>

{#snippet expandedRow(row: ExpandedContextRow)}
  {@const tokens = tokenizeCodeLine(row.content, syntaxLang)}
  {@const canOpenNew = Boolean(onOpenLine && !isDeleted && row.newLine !== null)}
  {@const canOpenOld = Boolean(
    onOpenLine && isDeleted && row.oldLine !== null && effectiveLeftRef,
  )}
  <div
    data-testid="diff-expanded-context-line"
    class="flex items-start bg-[#131312] px-2 text-[#b8b7b0]"
  >
    {#if canOpenOld}
      <button
        type="button"
        data-old-line={row.oldLine ?? ""}
        aria-label="Open {file.oldPath || file.path} at line {row.oldLine}"
        onclick={(event) => {
          if (row.oldLine !== null) {
            onOpenLine?.(
              file,
              { line: row.oldLine, expectedText: row.content, sourceSide: "git_ref" },
              event.currentTarget,
              { useOldVersion: true },
            );
          }
        }}
        class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums text-[#8e8e88] hover:text-[#4fd69c] hover:underline cursor-pointer"
      >
        {row.oldLine}
      </button>
    {:else}
      <span
        class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums text-[#7a7a74]"
        data-old-line={row.oldLine ?? ""}
      >
        {row.oldLine ?? ""}
      </span>
    {/if}
    {#if canOpenNew}
      <button
        type="button"
        data-new-line={row.newLine ?? ""}
        aria-label="Open {file.path} at line {row.newLine}"
        onclick={(event) => {
          if (row.newLine !== null) {
            onOpenLine?.(
              file,
              {
                line: row.newLine,
                expectedText: row.content,
                sourceSide: effectiveRightRef
                  ? "git_ref"
                  : file.staged
                    ? "staged_index"
                    : "working_tree",
              },
              event.currentTarget,
              { useOldVersion: false },
            );
          }
        }}
        class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums text-[#7a7a74] hover:text-[#4fd69c] hover:underline cursor-pointer"
      >
        {row.newLine}
      </button>
    {:else}
      <span
        class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums text-[#7a7a74]"
        data-new-line={row.newLine ?? ""}
      >
        {row.newLine ?? ""}
      </span>
    {/if}
    <span class="min-w-0 flex-1 whitespace-pre-wrap break-words pr-3"><span class="inline-block w-4 select-none"> </span>{#each tokens as tok, tIdx (tIdx)}{#if tok.kind === "plain"}{tok.text}{:else}<span class={syntaxTokenColorClass(tok.kind)}>{tok.text}</span>{/if}{/each}</span>
  </div>
{/snippet}

{#snippet expandBar(gapId: number, kind: "top" | "middle" | "tail", startLine: number, endLine: number | null, remaining: number | null, totalSize: number | null)}
  <div
    data-testid="diff-expand-bar"
    data-gap-id={gapId}
    class="flex flex-wrap items-center gap-2 border-y border-white/[0.04] bg-[#151514] px-3 py-1 font-sans text-[0.71875rem] text-[#8e8e88]"
  >
    {#if remaining !== null && remaining <= CONTEXT_EXPAND_STEP}
      <button
        type="button"
        data-testid="diff-expand-all-gap-btn"
        disabled={loadingContext}
        onclick={() => void expandGap(gapId, "all", startLine, endLine, totalSize)}
        class="inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[#a9a8a0] transition-colors hover:bg-[#222220] hover:text-[#ecebe6] disabled:opacity-50 cursor-pointer"
      >
        <ChevronsUpDown class="h-3 w-3" />
        Показать {formatRussianLineCount(remaining)}
      </button>
    {:else if kind === "top"}
      <button
        type="button"
        data-testid="diff-expand-up-btn"
        disabled={loadingContext}
        onclick={() => void expandGap(gapId, "up", startLine, endLine, totalSize)}
        class="inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[#a9a8a0] transition-colors hover:bg-[#222220] hover:text-[#ecebe6] disabled:opacity-50 cursor-pointer"
      >
        <ChevronsUp class="h-3 w-3" />
        +{CONTEXT_EXPAND_STEP} строк выше
      </button>
      {#if remaining !== null}
        <span class="text-[#6e6e68]">скрыто {formatRussianLineCount(remaining)}</span>
      {/if}
    {:else if kind === "tail"}
      <button
        type="button"
        data-testid="diff-expand-down-btn"
        disabled={loadingContext}
        onclick={() => void expandGap(gapId, "down", startLine, endLine, totalSize)}
        class="inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[#a9a8a0] transition-colors hover:bg-[#222220] hover:text-[#ecebe6] disabled:opacity-50 cursor-pointer"
      >
        <ChevronsDown class="h-3 w-3" />
        +{CONTEXT_EXPAND_STEP} строк ниже
      </button>
      {#if remaining !== null}
        <span class="text-[#6e6e68]">осталось {formatRussianLineCount(remaining)}</span>
      {/if}
    {:else}
      <button
        type="button"
        data-testid="diff-expand-down-btn"
        disabled={loadingContext}
        onclick={() => void expandGap(gapId, "down", startLine, endLine, totalSize)}
        class="inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[#a9a8a0] transition-colors hover:bg-[#222220] hover:text-[#ecebe6] disabled:opacity-50 cursor-pointer"
      >
        <ChevronsDown class="h-3 w-3" />
        +{CONTEXT_EXPAND_STEP} ниже
      </button>
      <button
        type="button"
        data-testid="diff-expand-up-btn"
        disabled={loadingContext}
        onclick={() => void expandGap(gapId, "up", startLine, endLine, totalSize)}
        class="inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[#a9a8a0] transition-colors hover:bg-[#222220] hover:text-[#ecebe6] disabled:opacity-50 cursor-pointer"
      >
        <ChevronsUp class="h-3 w-3" />
        +{CONTEXT_EXPAND_STEP} выше
      </button>
      {#if remaining !== null}
        <span class="text-[#6e6e68]">скрыто {formatRussianLineCount(remaining)}</span>
      {/if}
    {/if}
  </div>
{/snippet}

<div class="border-t border-white/[0.07] bg-[#0e0e0d]">
  {#if showMetaBar}
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.05] bg-[#141413] px-3.5 py-1.5 text-[0.6875rem] text-[#999992]">
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        {#if file.staged}
          <Badge tone="accent">{sideLabel}</Badge>
        {/if}
        {#if file.oldPath && file.oldPath !== file.path}
          <span class="truncate font-mono text-[#999992]" data-testid="changes-old-path">
            {file.oldPath} → {file.path}
          </span>
        {/if}
      </div>
      {#if file.truncated}
        <Badge tone="warning">patch truncated</Badge>
      {/if}
    </div>
  {/if}

  {#if contextError}
    <div class="border-b border-white/[0.05] bg-[#2a1b1b] px-3.5 py-1.5 text-[0.71875rem] text-[#f3b5b0]">
      {contextError}
    </div>
  {/if}

  {#if file.binary}
    <div class="px-4 py-3 text-[0.75rem] text-[#767670]">Binary file changed.</div>
  {:else if file.patch}
    <div
      bind:this={preEl}
      data-horizontal-scroll
      data-testid="changes-patch-pre"
      onscroll={handleScroll}
      class="max-h-[42rem] overflow-auto bg-[#10100f] pb-2 font-mono text-[0.8125rem] leading-[1.3125rem] zavod-diff-scroll"
    >
      {#each sections.leadingMeta as metaLine (metaLine.index)}
        <div class="px-3.5 py-0.5 text-[0.6875rem] text-[#666660]">
          {metaLine.text}
        </div>
      {/each}

      {#each sections.hunks as hunk (hunk.hunkIndex)}
        {@const gap = gapInfoForIndex(hunk.hunkIndex)}
        {@const mergedWithPrev =
          hunk.hunkIndex > 0 &&
          gap.totalSize !== null &&
          gap.totalSize > 0 &&
          gap.remaining === 0 &&
          gap.topRows.length + gap.bottomRows.length === gap.totalSize}
        {#each gap.topRows as row (`gt:${hunk.hunkIndex}:${row.oldLine}:${row.newLine}`)}
          {@render expandedRow(row)}
        {/each}
        {#if gap.showControls}
          {@render expandBar(
            hunk.hunkIndex,
            hunk.hunkIndex === 0 ? "top" : "middle",
            gap.startLine,
            gap.endLine,
            gap.remaining,
            gap.totalSize,
          )}
        {/if}
        {#each gap.bottomRows as row (`gb:${hunk.hunkIndex}:${row.oldLine}:${row.newLine}`)}
          {@render expandedRow(row)}
        {/each}

        {#if !mergedWithPrev}
          <div class="mt-1.5 rounded-t-[0.3125rem] bg-[#181817] px-[0.625rem] py-[0.3125rem] font-sans text-[0.75rem] leading-[1.125rem] text-[#8e8e88]">
            {formatHunkHeader(hunk.headerLine.text)}
          </div>
        {/if}

        {#each hunk.lines as line, idx (line.index)}
          {#if line.kind === "meta"}
            <div class="px-3.5 py-0.5 text-[0.6875rem] text-[#666660]">
              {line.text}
            </div>
          {:else if line.kind === "no_newline"}
            <div class="px-3.5 py-0.5 text-[0.6875rem] italic text-[#666660]">
              {line.text}
            </div>
          {:else}
            {@const canOpenNewLine = Boolean(
              onOpenLine && line.newLine !== null && !isDeleted,
            )}
            {@const canOpenDeletedLine = Boolean(
              onOpenLine && isDeleted && line.oldLine !== null && effectiveLeftRef,
            )}
            {@const rowClass =
              line.kind === "add"
                ? "bg-[#173329] text-[#e6f2eb] py-[1px]"
                : line.kind === "del"
                  ? "bg-[#372120] text-[#f3e1df] py-[1px]"
                  : "text-[#d6d5cf]"}
            {@const oldNumClass =
              line.kind === "del" ? "text-[#efaaa4] opacity-72" : "text-[#999992] opacity-72"}
            {@const newNumClass =
              line.kind === "add" ? "text-[#a2e5bd] opacity-72" : "text-[#999992] opacity-72"}
            {@const tokens = tokenizeCodeLine(line.content, syntaxLang)}
            <div class="flex items-start px-2 {rowClass}">
              {#if canOpenDeletedLine}
                <button
                  type="button"
                  data-old-line={line.oldLine ?? ""}
                  aria-label="Open {file.oldPath || file.path} at line {line.oldLine}"
                  onclick={(event) => {
                    const built = buildLineTarget(hunk.lines, idx, line);
                    if (built) {
                      onOpenLine?.(file, built.target, event.currentTarget, {
                        useOldVersion: built.useOldVersion,
                      });
                    }
                  }}
                  class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums hover:text-[#4fd69c] hover:underline cursor-pointer {oldNumClass}"
                >
                  {line.oldLine}
                </button>
              {:else}
                <span
                  class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums {oldNumClass}"
                  data-old-line={line.oldLine ?? ""}
                >
                  {line.oldLine ?? ""}
                </span>
              {/if}
              {#if canOpenNewLine}
                <button
                  type="button"
                  data-new-line={line.newLine ?? ""}
                  aria-label="Open {file.path} at line {line.newLine}"
                  onclick={(event) => {
                    const built = buildLineTarget(hunk.lines, idx, line);
                    if (built) {
                      onOpenLine?.(file, built.target, event.currentTarget, {
                        useOldVersion: built.useOldVersion,
                      });
                    }
                  }}
                  class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums hover:text-[#4fd69c] hover:underline cursor-pointer {newNumClass}"
                >
                  {line.newLine}
                </button>
              {:else}
                <span
                  class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums {newNumClass}"
                  data-new-line={line.newLine ?? ""}
                >
                  {line.newLine ?? ""}
                </span>
              {/if}
              <span class="min-w-0 flex-1 whitespace-pre-wrap break-words pr-3">{#if line.kind === "add"}<span class="inline-block w-4 select-none text-[#a2e5bd]">+</span>{:else if line.kind === "del"}<span class="inline-block w-4 select-none text-[#efaaa4]">-</span>{:else}<span class="inline-block w-4 select-none"> </span>{/if}{#each tokens as tok, tIdx (tIdx)}{#if tok.kind === "plain"}{tok.text}{:else}<span class={syntaxTokenColorClass(tok.kind)}>{tok.text}</span>{/if}{/each}</span>
            </div>
          {/if}
        {/each}
      {/each}

      {#if sections.hunks.length > 0}
        {@const tailGap = gapInfoForIndex(sections.hunks.length)}
        {#each tailGap.topRows as row (`tail:${row.oldLine}:${row.newLine}`)}
          {@render expandedRow(row)}
        {/each}
        {#if tailGap.showControls}
          {@render expandBar(
            sections.hunks.length,
            "tail",
            tailGap.startLine,
            tailGap.endLine,
            tailGap.remaining,
            tailGap.totalSize,
          )}
        {/if}
      {/if}
    </div>
  {:else}
    <div class="px-4 py-3 text-[0.75rem] text-[#767670]">No patch body available.</div>
  {/if}
</div>

<style>
  .zavod-diff-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
