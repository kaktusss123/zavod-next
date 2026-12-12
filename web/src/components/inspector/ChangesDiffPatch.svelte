<script lang="ts">
  import {
    defaultRangeExtractor,
    elementScroll,
    observeElementOffset,
    observeElementRect,
    Virtualizer,
    type Range,
    type Rect,
    type VirtualItem,
  } from "@tanstack/virtual-core";
  import ChevronsDown from "lucide-svelte/icons/chevrons-down";
  import ChevronsUp from "lucide-svelte/icons/chevrons-up";
  import ChevronsUpDown from "lucide-svelte/icons/chevrons-up-down";
  import { tick, untrack } from "svelte";
  import {
    computeHunkInlineDiffs,
    diffSideLabel,
    extractMeaningfulGitMeta,
    isRoutineGitPlumbingLine,
    parseDiffHunkSections,
    parseUnifiedDiffPatch,
    type DiffFile,
    type FileLineTarget,
    type InlineDiffRange,
    type UnifiedDiffLine,
  } from "../../lib/diffFiles.js";
  import {
    detectSyntaxLanguage,
    splitTokensWithMatches,
    syntaxTokenColorClass,
    tokenizeCodeLine,
    type HighlightedSegment,
    type SyntaxToken,
  } from "../../lib/syntaxHighlight.js";
  import type { ChangesDiffStore } from "../../stores/changesDiff.svelte.js";
  import Badge from "../ui/Badge.svelte";

  const CONTEXT_EXPAND_STEP = 20;
  const VIRTUALIZE_THRESHOLD = 250;
  const ESTIMATED_LINE_HEIGHT_PX = 22;
  const ESTIMATED_DIVIDER_HEIGHT_PX = 28;
  const FALLBACK_VIEWPORT_WIDTH_PX = 800;
  const FALLBACK_VIEWPORT_HEIGHT_PX = 600;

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

  interface DividerGapControls {
    readonly gapId: number;
    readonly barKind: "top" | "middle" | "tail";
    readonly startLine: number;
    readonly endLine: number | null;
    readonly remaining: number | null;
    readonly totalSize: number | null;
  }

  type PatchRow =
    | {
        readonly kind: "expanded";
        readonly key: string;
        readonly row: ExpandedContextRow;
      }
    | {
        readonly kind: "hunk_divider";
        readonly key: string;
        readonly hunkHeader: string | null;
        readonly gap: DividerGapControls | null;
      }
    | {
        readonly kind: "diff_line";
        readonly key: string;
        readonly hunkIndex: number;
        readonly lineIdxInHunk: number;
        readonly line: UnifiedDiffLine;
        readonly inlineRanges: readonly InlineDiffRange[];
      }
    | {
        readonly kind: "meta";
        readonly key: string;
        readonly text: string;
        readonly italic: boolean;
      };

  interface Props {
    file: DiffFile;
    fileKey: string;
    nodeId: string | null;
    sessionId: string | null;
    changes: ChangesDiffStore;
    active: boolean;
    scrollContainerEl?: HTMLElement | null;
    wrapLines?: boolean;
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
    scrollContainerEl = null,
    wrapLines = false,
    disableStagedExpand = false,
    onLoadFileLines,
    onOpenLine,
  }: Props = $props();

  let preEl = $state<HTMLElement | null>(null);
  let patchBodyEl = $state<HTMLDivElement | null>(null);
  let restoring = false;
  let loadedLines = $state<readonly string[] | null>(null);
  let loadedTruncated = $state(false);
  let loadingContext = $state(false);
  let contextError = $state<string | null>(null);
  let gapExpanded = $state<Record<number, GapExpansion>>({});
  let loadSeq = 0;

  let virtualizer = $state.raw<Virtualizer<HTMLElement, HTMLElement> | null>(null);
  let virtualItems = $state.raw<VirtualItem[]>([]);
  let virtualTotalSize = $state(0);
  let scrollMargin = $state(0);
  let focusedRowIndex = $state<number | null>(null);

  const parsedLines = $derived(
    file.patch ? parseUnifiedDiffPatch(file.patch) : [],
  );
  const sections = $derived(parseDiffHunkSections(parsedLines));
  const allMetaLines = $derived(parsedLines.filter((line) => line.kind === "meta"));
  const gitMetaBadges = $derived(extractMeaningfulGitMeta(allMetaLines));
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
        (file.oldPath && file.oldPath !== file.path) ||
        gitMetaBadges.length > 0,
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
    triggerEl: HTMLElement | null = null,
  ): Promise<void> {
    const restoreFocusAfterExpand = () => {
      if (!triggerEl) return;
      void tick().then(() => {
        if (triggerEl.isConnected) {
          if (document.activeElement !== triggerEl) {
            triggerEl.focus({ preventScroll: true });
          }
          return;
        }
        const sameGapBtn = patchBodyEl?.querySelector<HTMLElement>(
          `[data-gap-id="${gapId}"] button:not(:disabled)`,
        );
        if (sameGapBtn) {
          sameGapBtn.focus({ preventScroll: true });
          return;
        }
        const fallbackBtn =
          patchBodyEl?.querySelector<HTMLElement>(
            'button[data-new-line], button[data-old-line], [data-testid="diff-expand-bar"] button:not(:disabled)',
          ) ??
          preEl
            ?.closest<HTMLElement>("[data-diff-card-key]")
            ?.querySelector<HTMLElement>('button[data-testid="changes-card-toggle-btn"]');
        fallbackBtn?.focus({ preventScroll: true });
      });
    };

    const loaded = await ensureLinesLoaded();
    if (!loaded) return;
    const cur = gapExpanded[gapId] ?? { top: 0, bottom: 0 };

    if (direction === "up" && loaded.truncated && endLine !== null && endLine > loaded.lines.length) {
      contextError =
        "Файл обрезан по лимиту размера — скрытый контекст ниже загруженной части недоступен.";
      return;
    }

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
        restoreFocusAfterExpand();
        return;
      }
      gapExpanded = {
        ...gapExpanded,
        [gapId]: { top: totalGapSize, bottom: 0 },
      };
      restoreFocusAfterExpand();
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
      restoreFocusAfterExpand();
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
    restoreFocusAfterExpand();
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

  const patchRows = $derived.by<readonly PatchRow[]>(() => {
    const rows: PatchRow[] = [];
    for (const hunk of sections.hunks) {
      const gap = gapInfoForIndex(hunk.hunkIndex);
      const mergedWithPrev =
        hunk.hunkIndex > 0 &&
        gap.totalSize !== null &&
        gap.totalSize > 0 &&
        gap.remaining === 0 &&
        gap.topRows.length + gap.bottomRows.length === gap.totalSize;

      for (const row of gap.topRows) {
        rows.push({
          kind: "expanded",
          key: `gt:${hunk.hunkIndex}:${row.oldLine}:${row.newLine}`,
          row,
        });
      }

      const gapControls: DividerGapControls | null = gap.showControls
        ? {
            gapId: hunk.hunkIndex,
            barKind: hunk.hunkIndex === 0 ? "top" : "middle",
            startLine: gap.startLine,
            endLine: gap.endLine,
            remaining: gap.remaining,
            totalSize: gap.totalSize,
          }
        : null;
      const hunkLabel = formatHunkHeader(hunk.headerLine.text);

      if (gap.bottomRows.length === 0) {
        if (gapControls || !mergedWithPrev) {
          rows.push({
            kind: "hunk_divider",
            key: gapControls ? `hg:${hunk.hunkIndex}` : `hh:${hunk.hunkIndex}`,
            hunkHeader: mergedWithPrev ? null : hunkLabel,
            gap: gapControls,
          });
        }
      } else {
        if (gapControls) {
          rows.push({
            kind: "hunk_divider",
            key: `hg:${hunk.hunkIndex}`,
            hunkHeader: null,
            gap: gapControls,
          });
        }
        for (const row of gap.bottomRows) {
          rows.push({
            kind: "expanded",
            key: `gb:${hunk.hunkIndex}:${row.oldLine}:${row.newLine}`,
            row,
          });
        }
        if (!mergedWithPrev) {
          rows.push({
            kind: "hunk_divider",
            key: `hh:${hunk.hunkIndex}`,
            hunkHeader: hunkLabel,
            gap: null,
          });
        }
      }

      const inlineDiffs = computeHunkInlineDiffs(hunk.lines);
      for (let idx = 0; idx < hunk.lines.length; idx++) {
        const line = hunk.lines[idx]!;
        if (line.kind === "meta") {
          if (isRoutineGitPlumbingLine(line.text)) {
            continue;
          }
          rows.push({
            kind: "meta",
            key: `m:${line.index}`,
            text: line.text,
            italic: false,
          });
        } else if (line.kind === "no_newline") {
          rows.push({
            kind: "meta",
            key: `nn:${line.index}`,
            text: line.text.includes("No newline")
              ? "Нет перевода строки в конце файла"
              : line.text,
            italic: true,
          });
        } else {
          rows.push({
            kind: "diff_line",
            key: `l:${line.index}`,
            hunkIndex: hunk.hunkIndex,
            lineIdxInHunk: idx,
            line,
            inlineRanges: inlineDiffs.get(line.index) ?? [],
          });
        }
      }
    }

    if (sections.hunks.length > 0) {
      const tailGap = gapInfoForIndex(sections.hunks.length);
      for (const row of tailGap.topRows) {
        rows.push({
          kind: "expanded",
          key: `tail:${row.oldLine}:${row.newLine}`,
          row,
        });
      }
      if (tailGap.showControls) {
        rows.push({
          kind: "hunk_divider",
          key: `ht:${sections.hunks.length}`,
          hunkHeader: null,
          gap: {
            gapId: sections.hunks.length,
            barKind: "tail",
            startLine: tailGap.startLine,
            endLine: tailGap.endLine,
            remaining: tailGap.remaining,
            totalSize: tailGap.totalSize,
          },
        });
      }
    }

    return rows;
  });

  const isVirtualized = $derived(
    patchRows.length > VIRTUALIZE_THRESHOLD && Boolean(scrollContainerEl),
  );

  const MAX_VIRTUAL_MIN_WIDTH_CH = 400;

  function visualLineCols(text: string): number {
    let cols = 0;
    for (let i = 0; i < text.length && cols < MAX_VIRTUAL_MIN_WIDTH_CH; i++) {
      cols += text.charCodeAt(i) === 9 ? 4 : 1;
    }
    return Math.min(cols, MAX_VIRTUAL_MIN_WIDTH_CH);
  }

  const virtualMinWidthStyle = $derived.by(() => {
    if (!isVirtualized || wrapLines) return undefined;
    let maxCols = 0;
    for (const row of patchRows) {
      if (row.kind === "diff_line") {
        const cols = visualLineCols(row.line.content);
        if (cols > maxCols) maxCols = cols;
      } else if (row.kind === "expanded") {
        const cols = visualLineCols(row.row.content);
        if (cols > maxCols) maxCols = cols;
      }
      if (maxCols >= MAX_VIRTUAL_MIN_WIDTH_CH) break;
    }
    if (maxCols === 0) return undefined;
    return `min-width: max(100%, calc(${maxCols}ch + 7.5rem));`;
  });

  function estimateRowSize(index: number): number {
    const item = patchRows[index];
    if (!item) return ESTIMATED_LINE_HEIGHT_PX;
    return item.kind === "hunk_divider"
      ? ESTIMATED_DIVIDER_HEIGHT_PX
      : ESTIMATED_LINE_HEIGHT_PX;
  }

  function computeScrollMargin(
    container: HTMLElement | null,
    body: HTMLElement | null,
  ): number {
    if (!container || !body) return 0;
    const containerRect = container.getBoundingClientRect();
    const bodyRect = body.getBoundingClientRect();
    if (containerRect.height === 0 && bodyRect.top === 0 && containerRect.top === 0) {
      return 0;
    }
    return Math.max(0, Math.round(bodyRect.top - containerRect.top + container.scrollTop));
  }

  function syncVirtualSnapshot(inst: Virtualizer<HTMLElement, HTMLElement>): void {
    virtualItems = inst.getVirtualItems();
    virtualTotalSize = inst.getTotalSize();
  }

  function observePatchScrollRect(
    instance: Virtualizer<HTMLElement, HTMLElement>,
    cb: (rect: Rect) => void,
  ): void | (() => void) {
    return observeElementRect(instance, (rect) => {
      cb({
        width: rect.width > 0 ? rect.width : FALLBACK_VIEWPORT_WIDTH_PX,
        height: rect.height > 0 ? rect.height : FALLBACK_VIEWPORT_HEIGHT_PX,
      });
    });
  }

  function measureRowElement(
    element: HTMLElement,
    entry: ResizeObserverEntry | undefined,
  ): number {
    if (entry?.borderBoxSize?.[0]) {
      const size = Math.round(entry.borderBoxSize[0].blockSize);
      if (size > 0) return size;
    }
    const rectHeight = Math.round(element.getBoundingClientRect().height);
    if (rectHeight > 0) return rectHeight;
    return element.offsetHeight || ESTIMATED_LINE_HEIGHT_PX;
  }

  function extractRangeWithFocus(range: Range): number[] {
    const indexes = defaultRangeExtractor(range);
    const pinned = focusedRowIndex;
    if (
      pinned !== null &&
      pinned >= 0 &&
      pinned < range.count &&
      !indexes.includes(pinned)
    ) {
      indexes.push(pinned);
      indexes.sort((a, b) => a - b);
    }
    return indexes;
  }

  function handlePatchFocusIn(event: FocusEvent): void {
    const target = event.target;
    if (!(target instanceof Element)) return;
    const rowEl = target.closest<HTMLElement>("[data-index]");
    if (!rowEl || !patchBodyEl?.contains(rowEl)) {
      focusedRowIndex = null;
      return;
    }
    const parsed = Number.parseInt(rowEl.dataset.index ?? "", 10);
    focusedRowIndex = Number.isInteger(parsed) && parsed >= 0 ? parsed : null;
  }

  function handlePatchFocusOut(event: FocusEvent): void {
    const related = event.relatedTarget;
    if (related instanceof Node && patchBodyEl?.contains(related)) {
      return;
    }
    focusedRowIndex = null;
  }

  $effect(() => {
    const shouldVirt = isVirtualized;
    const container = scrollContainerEl;
    const body = patchBodyEl;
    if (!shouldVirt || !container || !body) {
      virtualizer = null;
      virtualItems = [];
      virtualTotalSize = 0;
      scrollMargin = 0;
      return;
    }

    return untrack(() => {
      let currentMargin = computeScrollMargin(container, body);
      scrollMargin = currentMargin;

      const instance = new Virtualizer<HTMLElement, HTMLElement>({
        count: patchRows.length,
        getScrollElement: () => container,
        initialOffset: container.scrollTop,
        estimateSize: (index) => estimateRowSize(index),
        getItemKey: (index) => patchRows[index]?.key ?? index,
        rangeExtractor: extractRangeWithFocus,
        overscan: 16,
        scrollMargin: currentMargin,
        scrollToFn: elementScroll,
        observeElementRect: observePatchScrollRect,
        observeElementOffset,
        measureElement: measureRowElement,
        onChange: (inst) => {
          syncVirtualSnapshot(inst);
        },
      });

      const refreshMargin = (): void => {
        const nextMargin = computeScrollMargin(container, body);
        if (nextMargin !== currentMargin) {
          currentMargin = nextMargin;
          scrollMargin = nextMargin;
          instance.setOptions({
            ...instance.options,
            scrollMargin: nextMargin,
          });
          instance._willUpdate();
          syncVirtualSnapshot(instance);
        }
      };

      virtualizer = instance;
      const cleanup = instance._didMount();
      instance._willUpdate();
      syncVirtualSnapshot(instance);

      container.addEventListener("scroll", refreshMargin, { passive: true });
      let ro: ResizeObserver | null = null;
      if (typeof ResizeObserver !== "undefined") {
        ro = new ResizeObserver(() => {
          refreshMargin();
        });
        ro.observe(container);
        if (container.firstElementChild) {
          ro.observe(container.firstElementChild);
        }
      }

      return () => {
        container.removeEventListener("scroll", refreshMargin);
        ro?.disconnect();
        cleanup();
        if (virtualizer === instance) {
          virtualizer = null;
        }
      };
    });
  });

  let lastMeasuredWrapLines: boolean | null = null;

  $effect(() => {
    const rows = patchRows;
    const wrapped = wrapLines;
    const pinnedFocus = focusedRowIndex;
    void pinnedFocus;
    const inst = virtualizer;
    if (!inst) {
      lastMeasuredWrapLines = null;
      return;
    }

    untrack(() => {
      const wrapChanged =
        lastMeasuredWrapLines !== null && lastMeasuredWrapLines !== wrapped;
      lastMeasuredWrapLines = wrapped;

      const nextMargin = computeScrollMargin(scrollContainerEl, patchBodyEl);
      scrollMargin = nextMargin;
      inst.setOptions({
        ...inst.options,
        count: rows.length,
        scrollMargin: nextMargin,
        rangeExtractor: extractRangeWithFocus,
        estimateSize: (index) => {
          const item = rows[index];
          if (!item) return ESTIMATED_LINE_HEIGHT_PX;
          return item.kind === "hunk_divider"
            ? ESTIMATED_DIVIDER_HEIGHT_PX
            : ESTIMATED_LINE_HEIGHT_PX;
        },
        getItemKey: (index) => rows[index]?.key ?? index,
      });
      if (wrapChanged) {
        inst.measure();
      }
      inst._willUpdate();
      if (wrapChanged && patchBodyEl) {
        const mountedRows = patchBodyEl.querySelectorAll<HTMLElement>("[data-index]");
        for (const rowEl of mountedRows) {
          inst.measureElement(rowEl);
        }
      }
      syncVirtualSnapshot(inst);
    });
  });

  const virtualPaddingTop = $derived(
    virtualItems.length > 0 ? Math.max(0, virtualItems[0]!.start - scrollMargin) : 0,
  );
  const virtualPaddingBottom = $derived(
    virtualItems.length > 0
      ? Math.max(
          0,
          virtualTotalSize - (virtualItems[virtualItems.length - 1]!.end - scrollMargin),
        )
      : virtualTotalSize,
  );

  interface MeasureVirtualRowParams {
    readonly index: number;
    readonly instance: Virtualizer<HTMLElement, HTMLElement> | null;
  }

  function measureVirtualRow(node: HTMLElement, params: MeasureVirtualRowParams) {
    let current = params;
    const sync = () => {
      node.dataset.index = String(current.index);
      current.instance?.measureElement(node);
    };
    sync();

    return {
      update(next: MeasureVirtualRowParams) {
        const changed =
          next.index !== current.index ||
          next.instance !== current.instance;
        current = next;
        if (changed) {
          sync();
        }
      },
      destroy() {
        current.instance?.measureElement(null);
      },
    };
  }

  function renderCodeSegments(
    content: string,
    inlineRanges: readonly InlineDiffRange[],
  ): readonly HighlightedSegment[] {
    const tokens: readonly SyntaxToken[] = tokenizeCodeLine(content, syntaxLang);
    if (inlineRanges.length === 0) {
      return tokens.map((tok) => ({
        text: tok.text,
        kind: tok.kind,
        matchIdx: null,
      }));
    }
    return splitTokensWithMatches(
      tokens,
      inlineRanges.map((range, idx) => ({
        start: range.start,
        end: range.end,
        matchIdx: idx,
      })),
    );
  }

  // Restore saved patch scroll offsets once per mount/activation/target without overwriting on teardown.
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
    class="flex items-start border-l-2 border-l-transparent bg-[var(--zavod-diff-expanded-bg)] leading-[1.375rem] text-[var(--chalk-2)]"
  >
    <div class="mr-2 flex shrink-0 select-none border-r border-[var(--zavod-diff-gutter-border)] pl-1.5 pr-1">
      {#if canOpenOld}
        <button
          type="button"
          data-old-line={row.oldLine ?? ""}
          aria-label="Открыть {file.oldPath || file.path} на строке {row.oldLine}"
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
          class="scroll-mt-12 w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums text-[var(--chalk-3)] hover:text-[var(--lamp-run)] hover:underline cursor-pointer"
        >
          {row.oldLine}
        </button>
      {:else}
        <span
          class="w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums text-[var(--chalk-3)]"
          data-old-line={row.oldLine ?? ""}
        >
          {row.oldLine ?? ""}
        </span>
      {/if}
      {#if canOpenNew}
        <button
          type="button"
          data-new-line={row.newLine ?? ""}
          aria-label="Открыть {file.path} на строке {row.newLine}"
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
          class="scroll-mt-12 w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums text-[var(--chalk-3)] hover:text-[var(--lamp-run)] hover:underline cursor-pointer"
        >
          {row.newLine}
        </button>
      {:else}
        <span
          class="w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums text-[var(--chalk-3)]"
          data-new-line={row.newLine ?? ""}
        >
          {row.newLine ?? ""}
        </span>
      {/if}
    </div>
    <span class="min-w-0 flex-1 pr-3 {wrapLines ? 'whitespace-pre-wrap break-words' : 'whitespace-pre'}"><span class="inline-block w-4 select-none"> </span>{#each tokens as tok, tIdx (tIdx)}{#if tok.kind === "plain"}{tok.text}{:else}<span class={syntaxTokenColorClass(tok.kind)}>{tok.text}</span>{/if}{/each}</span>
  </div>
{/snippet}

{#snippet hunkDividerRow(hunkHeader: string | null, gap: DividerGapControls | null)}
  <div
    data-testid={gap ? "diff-expand-bar" : "diff-hunk-divider"}
    data-gap-id={gap ? gap.gapId : undefined}
    class="border-y border-[var(--seam)] bg-[var(--zavod-diff-hunk-bg)] font-sans text-[0.71875rem] leading-[1.125rem] text-[var(--zavod-diff-hunk-text)]"
  >
    <div
      data-testid="diff-hunk-divider-inner"
      class={wrapLines
        ? "flex w-full flex-wrap items-center justify-between gap-x-3 gap-y-1 px-2.5 py-1"
        : "sticky left-0 inline-flex max-w-full flex-wrap items-center gap-x-3 gap-y-1 px-2.5 py-1"}
    >
      {#if gap}
        <div class="flex flex-wrap items-center gap-1.5">
          {#if gap.remaining !== null && gap.remaining <= CONTEXT_EXPAND_STEP}
            <button
              type="button"
              data-testid="diff-expand-all-gap-btn"
              disabled={loadingContext}
              onclick={(event) =>
                void expandGap(
                  gap.gapId,
                  "all",
                  gap.startLine,
                  gap.endLine,
                  gap.totalSize,
                  event.currentTarget,
                )}
              class="scroll-mt-12 inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[var(--chalk-2)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] disabled:opacity-50 cursor-pointer"
            >
              <ChevronsUpDown class="h-3.5 w-3.5" strokeWidth={1.8} />
              Показать {formatRussianLineCount(gap.remaining)}
            </button>
          {:else if gap.barKind === "top"}
            <button
              type="button"
              data-testid="diff-expand-up-btn"
              disabled={loadingContext}
              onclick={(event) =>
                void expandGap(
                  gap.gapId,
                  "up",
                  gap.startLine,
                  gap.endLine,
                  gap.totalSize,
                  event.currentTarget,
                )}
              class="scroll-mt-12 inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[var(--chalk-2)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] disabled:opacity-50 cursor-pointer"
            >
              <ChevronsUp class="h-3.5 w-3.5" strokeWidth={1.8} />
              +{CONTEXT_EXPAND_STEP} строк выше
            </button>
            {#if gap.remaining !== null}
              <span class="text-[var(--chalk-3)]">скрыто {formatRussianLineCount(gap.remaining)}</span>
            {/if}
          {:else if gap.barKind === "tail"}
            <button
              type="button"
              data-testid="diff-expand-down-btn"
              disabled={loadingContext}
              onclick={(event) =>
                void expandGap(
                  gap.gapId,
                  "down",
                  gap.startLine,
                  gap.endLine,
                  gap.totalSize,
                  event.currentTarget,
                )}
              class="scroll-mt-12 inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[var(--chalk-2)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] disabled:opacity-50 cursor-pointer"
            >
              <ChevronsDown class="h-3.5 w-3.5" strokeWidth={1.8} />
              +{CONTEXT_EXPAND_STEP} строк ниже
            </button>
            {#if gap.remaining !== null}
              <span class="text-[var(--chalk-3)]">осталось {formatRussianLineCount(gap.remaining)}</span>
            {/if}
          {:else}
            <button
              type="button"
              data-testid="diff-expand-down-btn"
              disabled={loadingContext}
              onclick={(event) =>
                void expandGap(
                  gap.gapId,
                  "down",
                  gap.startLine,
                  gap.endLine,
                  gap.totalSize,
                  event.currentTarget,
                )}
              class="scroll-mt-12 inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[var(--chalk-2)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] disabled:opacity-50 cursor-pointer"
            >
              <ChevronsDown class="h-3.5 w-3.5" strokeWidth={1.8} />
              +{CONTEXT_EXPAND_STEP} ниже
            </button>
            <button
              type="button"
              data-testid="diff-expand-up-btn"
              disabled={loadingContext}
              onclick={(event) =>
                void expandGap(
                  gap.gapId,
                  "up",
                  gap.startLine,
                  gap.endLine,
                  gap.totalSize,
                  event.currentTarget,
                )}
              class="scroll-mt-12 inline-flex items-center gap-1 rounded-[0.25rem] px-1.5 py-0.5 text-[var(--chalk-2)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] disabled:opacity-50 cursor-pointer"
            >
              <ChevronsUp class="h-3.5 w-3.5" strokeWidth={1.8} />
              +{CONTEXT_EXPAND_STEP} выше
            </button>
            {#if gap.remaining !== null}
              <span class="text-[var(--chalk-3)]">скрыто {formatRussianLineCount(gap.remaining)}</span>
            {/if}
          {/if}
        </div>
      {/if}

      {#if hunkHeader}
        <span class="min-w-0 truncate font-mono text-[0.71875rem] text-[var(--chalk-3)]">
          {hunkHeader}
        </span>
      {/if}
    </div>
  </div>
{/snippet}

{#snippet diffLineRow(hunkIndex: number, lineIdxInHunk: number, line: UnifiedDiffLine, inlineRanges: readonly InlineDiffRange[])}
  {@const hunkLines = sections.hunks[hunkIndex]?.lines ?? []}
  {@const canOpenNewLine = Boolean(onOpenLine && line.newLine !== null && !isDeleted)}
  {@const canOpenDeletedLine = Boolean(
    onOpenLine && isDeleted && line.oldLine !== null && effectiveLeftRef,
  )}
  {@const rowClass =
    line.kind === "add"
      ? "border-l-[var(--lamp-run)] bg-[var(--zavod-diff-add-bg)] text-[var(--chalk)]"
      : line.kind === "del"
        ? "border-l-[var(--lamp-fault)] bg-[var(--zavod-diff-del-bg)] text-[var(--chalk)]"
        : "border-l-transparent text-[var(--chalk-2)]"}
  {@const oldNumClass =
    line.kind === "del"
      ? "text-[var(--zavod-diff-del-text)] opacity-80"
      : "text-[var(--chalk-3)] opacity-70"}
  {@const newNumClass =
    line.kind === "add"
      ? "text-[var(--zavod-diff-add-text)] opacity-80"
      : "text-[var(--chalk-3)] opacity-70"}
  {@const inlineBgClass =
    line.kind === "add"
      ? "bg-[var(--zavod-diff-add-inline)]"
      : "bg-[var(--zavod-diff-del-inline)]"}
  {@const segments = renderCodeSegments(line.content, inlineRanges)}
  <div
    data-testid="diff-code-line"
    data-line-kind={line.kind}
    class="flex items-start border-l-2 leading-[1.375rem] {rowClass}"
  >
    <div class="mr-2 flex shrink-0 select-none border-r border-[var(--zavod-diff-gutter-border)] pl-1.5 pr-1">
      {#if canOpenDeletedLine}
        <button
          type="button"
          data-old-line={line.oldLine ?? ""}
          aria-label="Открыть {file.oldPath || file.path} на строке {line.oldLine}"
          onclick={(event) => {
            const built = buildLineTarget(hunkLines, lineIdxInHunk, line);
            if (built) {
              onOpenLine?.(file, built.target, event.currentTarget, {
                useOldVersion: built.useOldVersion,
              });
            }
          }}
          class="scroll-mt-12 w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums hover:text-[var(--lamp-run)] hover:underline cursor-pointer {oldNumClass}"
        >
          {line.oldLine}
        </button>
      {:else}
        <span
          class="w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums {oldNumClass}"
          data-old-line={line.oldLine ?? ""}
        >
          {line.oldLine ?? ""}
        </span>
      {/if}
      {#if canOpenNewLine}
        <button
          type="button"
          data-new-line={line.newLine ?? ""}
          aria-label="Открыть {file.path} на строке {line.newLine}"
          onclick={(event) => {
            const built = buildLineTarget(hunkLines, lineIdxInHunk, line);
            if (built) {
              onOpenLine?.(file, built.target, event.currentTarget, {
                useOldVersion: built.useOldVersion,
              });
            }
          }}
          class="scroll-mt-12 w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums hover:text-[var(--lamp-run)] hover:underline cursor-pointer {newNumClass}"
        >
          {line.newLine}
        </button>
      {:else}
        <span
          class="w-9 shrink-0 pr-2 text-right text-[0.75rem] leading-[1.375rem] tabular-nums {newNumClass}"
          data-new-line={line.newLine ?? ""}
        >
          {line.newLine ?? ""}
        </span>
      {/if}
    </div>
    <span class="min-w-0 flex-1 pr-3 {wrapLines ? 'whitespace-pre-wrap break-words' : 'whitespace-pre'}">{#if line.kind === "add"}<span class="inline-block w-4 select-none text-[var(--zavod-diff-add-text)]">+</span>{:else if line.kind === "del"}<span class="inline-block w-4 select-none text-[var(--zavod-diff-del-text)]">-</span>{:else}<span class="inline-block w-4 select-none"> </span>{/if}{#each segments as seg, sIdx (sIdx)}{#if seg.matchIdx !== null}<span data-inline-diff="true" class="rounded-[2px] {inlineBgClass} {syntaxTokenColorClass(seg.kind)}">{seg.text}</span>{:else if seg.kind === "plain"}{seg.text}{:else}<span class={syntaxTokenColorClass(seg.kind)}>{seg.text}</span>{/if}{/each}</span>
  </div>
{/snippet}

{#snippet renderPatchRow(item: PatchRow)}
  {#if item.kind === "expanded"}
    {@render expandedRow(item.row)}
  {:else if item.kind === "hunk_divider"}
    {@render hunkDividerRow(item.hunkHeader, item.gap)}
  {:else if item.kind === "diff_line"}
    {@render diffLineRow(item.hunkIndex, item.lineIdxInHunk, item.line, item.inlineRanges)}
  {:else}
    <div
      class="px-3.5 py-0.5 text-[0.6875rem] leading-[1.375rem] text-[var(--chalk-3)] {item.italic
        ? 'italic'
        : ''}"
    >
      {item.text}
    </div>
  {/if}
{/snippet}

<div class="border-t border-[var(--seam)] bg-[var(--well)]">
  {#if showMetaBar}
    <div
      data-testid="changes-patch-meta-bar"
      class="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--seam)] bg-[var(--bench)] px-3 py-1.5 text-[0.6875rem] text-[var(--chalk-3)]"
    >
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        {#if file.staged}
          <Badge tone="accent" title={sideLabel}>Индекс ({sideLabel})</Badge>
        {/if}
        {#if file.oldPath && file.oldPath !== file.path}
          <span class="truncate font-mono text-[var(--chalk-3)]" data-testid="changes-old-path">
            {file.oldPath} → {file.path}
          </span>
        {/if}
        {#each gitMetaBadges as badge (badge.label)}
          <Badge tone={badge.tone} mono>{badge.label}</Badge>
        {/each}
      </div>
      {#if file.truncated}
        <Badge tone="warning">патч обрезан</Badge>
      {/if}
    </div>
  {/if}

  {#if contextError}
    <div class="border-b border-[var(--seam)] bg-[var(--zavod-status-danger-soft)] px-3.5 py-1.5 text-[0.71875rem] text-[var(--zavod-status-danger)]">
      {contextError}
    </div>
  {/if}

  {#if file.binary}
    <div class="px-4 py-3 text-[0.75rem] text-[var(--chalk-3)]">Бинарный файл изменён.</div>
  {:else if file.patch && patchRows.length > 0}
    <div
      bind:this={preEl}
      data-horizontal-scroll
      data-testid="changes-patch-pre"
      data-wrap-lines={wrapLines ? "true" : "false"}
      onscroll={handleScroll}
      class="zavod-diff-code zavod-diff-scroll overflow-x-auto overflow-y-visible bg-[var(--floor)] pb-1.5 font-mono text-[0.8125rem] leading-[1.375rem]"
    >
      <div
        bind:this={patchBodyEl}
        data-virtualized={isVirtualized ? "true" : "false"}
        data-row-count={patchRows.length}
        onfocusin={handlePatchFocusIn}
        onfocusout={handlePatchFocusOut}
        style={virtualMinWidthStyle}
        class={wrapLines ? "w-full" : "min-w-full w-max"}
      >
        {#if isVirtualized}
          {#if virtualPaddingTop > 0}
            <div aria-hidden="true" style="height: {virtualPaddingTop}px;"></div>
          {/if}
          {#each virtualItems as vItem, vIdx (vItem.key)}
            {@const prevItem = vIdx > 0 ? virtualItems[vIdx - 1] : null}
            {@const gapBeforePx = prevItem ? Math.max(0, vItem.start - prevItem.end) : 0}
            {@const item = patchRows[vItem.index]}
            {#if gapBeforePx > 0}
              <div aria-hidden="true" data-virtual-gap="true" style="height: {gapBeforePx}px;"></div>
            {/if}
            {#if item}
              <div
                data-index={vItem.index}
                use:measureVirtualRow={{
                  index: vItem.index,
                  instance: virtualizer,
                }}
              >
                {@render renderPatchRow(item)}
              </div>
            {/if}
          {/each}
          {#if virtualPaddingBottom > 0}
            <div aria-hidden="true" style="height: {virtualPaddingBottom}px;"></div>
          {/if}
        {:else}
          {#each patchRows as item (item.key)}
            {@render renderPatchRow(item)}
          {/each}
        {/if}
      </div>
    </div>
  {:else if file.patch && (gitMetaBadges.length > 0 || (file.oldPath && file.oldPath !== file.path))}
    <div class="px-4 py-2.5 text-[0.75rem] text-[var(--chalk-3)]">Содержимое файла не изменилось.</div>
  {:else}
    <div class="px-4 py-3 text-[0.75rem] text-[var(--chalk-3)]">Тело патча недоступно.</div>
  {/if}
</div>

<style>
  .zavod-diff-code {
    tab-size: 4;
  }

  .zavod-diff-scroll {
    scrollbar-width: thin;
    scrollbar-color: var(--seam-strong) transparent;
  }
</style>
