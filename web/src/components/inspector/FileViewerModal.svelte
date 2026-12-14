<script lang="ts">
  import { Dialog } from "bits-ui";
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import ArrowLeft from "lucide-svelte/icons/arrow-left";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronUp from "lucide-svelte/icons/chevron-up";
  import FolderOpen from "lucide-svelte/icons/folder-open";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
  import Search from "lucide-svelte/icons/search";
  import X from "lucide-svelte/icons/x";
  import { tick, untrack } from "svelte";
  import type { FileContent } from "../../gen/client.js";
  import { formatShortRef, type LineResolution } from "../../lib/diffFiles.js";
  import { isFocusableElement, restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    detectSyntaxLanguage,
    splitTokensWithMatches,
    syntaxTokenColorClass,
    tokenizeCodeLine,
    type HighlightedSegment,
  } from "../../lib/syntaxHighlight.js";
  import type { FileLinkCandidate } from "../../lib/markdown.js";
  import type { FileRootIdentity } from "../../stores/inspector.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    open: boolean;
    loading: boolean;
    error: string | null;
    file: FileContent | null;
    requestedPath: string;
    requestedRef?: string | null;
    root?: FileRootIdentity | null;
    stale?: boolean;
    lineResolution?: LineResolution | null;
    ambiguousCandidates?: readonly FileLinkCandidate[] | null;
    inFileQuery?: string;
    inFileMatchIndex?: number;
    scrollTop?: number;
    isPhone?: boolean;
    canGoBack?: boolean;
    canReturnToMessage?: boolean;
    canReturnToSearch?: boolean;
    onClose: () => void;
    onAfterClose?: () => void;
    onRefresh?: () => void;
    onOpenChanges?: () => void;
    onSelectAmbiguousCandidate?: (candidate: FileLinkCandidate) => void;
    onInFileSearchChange?: (query: string, matchIndex: number) => void;
    onOpenGlobalSearch?: (initialQuery: string) => void;
    onGoBack?: () => void;
    onReturnToMessage?: () => void;
    onReturnToSearch?: () => void;
    onScrollTopChange?: (scrollTop: number) => void;
  }

  let {
    open,
    loading,
    error,
    file,
    requestedPath,
    requestedRef = null,
    root = null,
    stale = false,
    lineResolution = null,
    ambiguousCandidates = null,
    inFileQuery = "",
    inFileMatchIndex = 0,
    scrollTop = 0,
    isPhone = false,
    canGoBack = false,
    canReturnToMessage = false,
    canReturnToSearch = false,
    onClose,
    onAfterClose,
    onRefresh,
    onOpenChanges,
    onSelectAmbiguousCandidate,
    onInFileSearchChange,
    onOpenGlobalSearch,
    onGoBack,
    onReturnToMessage,
    onReturnToSearch,
    onScrollTopChange,
  }: Props = $props();

  interface InFileMatch {
    readonly lineIdx: number;
    readonly start: number;
    readonly end: number;
  }

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);
  let desktopWidth = $state(900);
  let resizingOverlay = $state(false);
  let resizeStartX = 0;
  let resizeStartWidth = 900;

  function startOverlayResize(event: PointerEvent): void {
    if (isPhone || event.button !== 0) return;
    event.preventDefault();
    resizingOverlay = true;
    resizeStartX = event.clientX;
    resizeStartWidth = desktopWidth;
    (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
  }

  function moveOverlayResize(event: PointerEvent): void {
    if (!resizingOverlay) return;
    const maxW = Math.max(420, window.innerWidth - 248);
    const delta = resizeStartX - event.clientX;
    desktopWidth = Math.min(maxW, Math.max(420, Math.round(resizeStartWidth + delta)));
  }

  function endOverlayResize(event: PointerEvent): void {
    if (!resizingOverlay) return;
    resizingOverlay = false;
    (event.currentTarget as HTMLElement).releasePointerCapture?.(event.pointerId);
  }
  let scrollEl = $state<HTMLDivElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let searchOpen = $state(false);
  let localQuery = $state("");
  let localMatchIndex = $state(0);
  let preSearchFocusEl: HTMLElement | null = null;
  let appliedScrollFile: FileContent | null = null;
  let appliedTargetScroll: {
    file: FileContent;
    lineNum: number;
    container: HTMLDivElement;
  } | null = null;
  let appliedMatchScroll: {
    file: FileContent;
    query: string;
    idx: number;
    stepSeq: number;
    container: HTMLDivElement;
  } | null = null;
  let matchStepSeq = $state(0);

  let lines = $derived(file?.content ? file.content.split("\n") : []);

  let rawPath = $derived(file?.path ?? requestedPath);
  let activeRef = $derived(file?.ref ?? requestedRef ?? null);
  let activeShortRef = $derived(formatShortRef(activeRef));

  function computeDisplayPath(
    fullPath: string,
    fileRoot: FileRootIdentity | null,
  ): { full: string; relative: string; dir: string; name: string } {
    let relative = fullPath;
    if (fileRoot?.canonicalPath) {
      const prefix = `${fileRoot.canonicalPath.replace(/\/+$/, "")}/`;
      if (relative.startsWith(prefix)) {
        relative = relative.slice(prefix.length);
      }
    }
    if (relative === fullPath && fileRoot?.projectName) {
      const marker = `/${fileRoot.projectName}/`;
      const idx = relative.lastIndexOf(marker);
      if (idx >= 0) {
        relative = relative.slice(idx + marker.length);
      }
    }
    const slashIdx = relative.lastIndexOf("/");
    if (slashIdx < 0) {
      return { full: fullPath, relative, dir: "", name: relative };
    }
    return {
      full: fullPath,
      relative,
      dir: relative.slice(0, slashIdx + 1),
      name: relative.slice(slashIdx + 1),
    };
  }

  let displayPath = $derived(computeDisplayPath(rawPath, root));

  let resolvedTargetLine = $derived.by<number | null>(() => {
    if (!lineResolution) return null;
    if (lineResolution.status === "exact") return lineResolution.line;
    if (lineResolution.status === "shifted") return lineResolution.resolvedLine;
    return null;
  });

  let lineWarning = $derived<string | null>(lineResolution?.warning ?? null);

  $effect(() => {
    if (!open) {
      searchOpen = false;
      localQuery = "";
      localMatchIndex = 0;
      preSearchFocusEl = null;
      return;
    }
    if (inFileQuery !== localQuery) {
      localQuery = inFileQuery;
      if (inFileQuery.length > 0) {
        searchOpen = true;
      }
    }
    if (inFileMatchIndex !== localMatchIndex) {
      localMatchIndex = inFileMatchIndex;
    }
  });

  const inFileMatches = $derived.by<readonly InFileMatch[]>(() => {
    const needle = localQuery.toLowerCase();
    if (!needle || !file || file.binary || lines.length === 0) return [];
    const results: InFileMatch[] = [];
    for (let lineIdx = 0; lineIdx < lines.length; lineIdx++) {
      const hay = lines[lineIdx]!.toLowerCase();
      let pos = 0;
      while (pos <= hay.length - needle.length) {
        const found = hay.indexOf(needle, pos);
        if (found < 0) break;
        results.push({ lineIdx, start: found, end: found + needle.length });
        pos = found + Math.max(1, needle.length);
      }
    }
    return results;
  });

  const activeMatchIdx = $derived(
    inFileMatches.length === 0
      ? -1
      : ((localMatchIndex % inFileMatches.length) + inFileMatches.length) %
          inFileMatches.length,
  );

  const matchesByLine = $derived.by<
    Record<number, Array<{ idx: number; start: number; end: number }>>
  >(() => {
    const map: Record<number, Array<{ idx: number; start: number; end: number }>> =
      Object.create(null);
    for (let idx = 0; idx < inFileMatches.length; idx++) {
      const m = inFileMatches[idx]!;
      if (!map[m.lineIdx]) map[m.lineIdx] = [];
      map[m.lineIdx]!.push({ idx, start: m.start, end: m.end });
    }
    return map;
  });

  const syntaxLang = $derived(
    detectSyntaxLanguage(file?.path || requestedPath),
  );

  function splitLineSegments(line: string, lineIdx: number): readonly HighlightedSegment[] {
    const tokens = tokenizeCodeLine(line, syntaxLang);
    const lineMatches = matchesByLine[lineIdx];
    if (!lineMatches || lineMatches.length === 0) {
      return tokens.map((tok) => ({
        text: tok.text,
        kind: tok.kind,
        matchIdx: null,
      }));
    }
    return splitTokensWithMatches(
      tokens,
      lineMatches.map((m) => ({ start: m.start, end: m.end, matchIdx: m.idx })),
    );
  }

  function updateSearch(nextQuery: string, nextIdx = 0): void {
    localQuery = nextQuery;
    localMatchIndex = nextIdx;
    onInFileSearchChange?.(nextQuery, nextIdx);
  }

  function stepMatch(delta: number): void {
    if (inFileMatches.length === 0) return;
    const nextIdx =
      ((activeMatchIdx + delta) % inFileMatches.length + inFileMatches.length) %
      inFileMatches.length;
    localMatchIndex = nextIdx;
    matchStepSeq += 1;
    onInFileSearchChange?.(localQuery, nextIdx);
  }

  export async function openInFileSearch(): Promise<void> {
    if (!open || !file || file.binary) return;
    if (!searchOpen) {
      const active = document.activeElement;
      preSearchFocusEl =
        active instanceof HTMLElement && dialogEl?.contains(active) ? active : null;
    }
    searchOpen = true;
    await tick();
    searchInputEl?.focus();
    searchInputEl?.select();
  }

  function closeInFileSearch(): void {
    const returnTarget = preSearchFocusEl;
    preSearchFocusEl = null;
    searchOpen = false;
    updateSearch("", 0);
    void tick().then(() => {
      const target =
        isFocusableElement(returnTarget) && dialogEl?.contains(returnTarget)
          ? returnTarget
          : (closeButtonEl ?? dialogEl);
      restoreFocusWithoutTooltip(target);
    });
  }

  // Restore saved scrollTop once file content renders when no explicit line or
  // active in-file search match takes precedence.
  $effect(() => {
    const currentFile = file;
    const container = scrollEl;
    if (!open || !currentFile || loading || !container) {
      if (!open || !currentFile) {
        appliedScrollFile = null;
      }
      return;
    }
    if (appliedScrollFile === currentFile) return;
    appliedScrollFile = currentFile;
    if (resolvedTargetLine !== null || activeMatchIdx >= 0) return;
    const targetTop = untrack(() => scrollTop);
    if (targetTop <= 0) return;
    void tick().then(() => {
      if (
        open &&
        scrollEl === container &&
        file === currentFile &&
        container.isConnected
      ) {
        container.scrollTop = targetTop;
      }
    });
  });

  // Scroll once to resolved target line when file or target line changes.
  $effect(() => {
    const currentFile = file;
    const lineNum = resolvedTargetLine;
    const container = scrollEl;
    if (!open || !currentFile || loading || !container || lineNum === null) {
      if (!open || !currentFile || lineNum === null) {
        appliedTargetScroll = null;
      }
      return;
    }
    if (
      appliedTargetScroll &&
      appliedTargetScroll.file === currentFile &&
      appliedTargetScroll.lineNum === lineNum &&
      appliedTargetScroll.container === container
    ) {
      return;
    }
    appliedTargetScroll = { file: currentFile, lineNum, container };
    void tick().then(() => {
      if (
        !open ||
        scrollEl !== container ||
        file !== currentFile ||
        resolvedTargetLine !== lineNum ||
        !container.isConnected
      ) {
        return;
      }
      const row = container.querySelector<HTMLElement>(`tr[data-line-number="${lineNum}"]`);
      row?.scrollIntoView?.({ block: "center" });
    });
  });

  // Scroll once to active in-file match when query, index, or explicit step changes.
  $effect(() => {
    const currentFile = file;
    const query = localQuery;
    const idx = activeMatchIdx;
    const stepSeq = matchStepSeq;
    const container = scrollEl;
    if (!open || !currentFile || loading || !container || idx < 0) {
      if (!open || !currentFile || idx < 0) {
        appliedMatchScroll = null;
      }
      return;
    }
    const target = inFileMatches[idx];
    if (!target) {
      appliedMatchScroll = null;
      return;
    }
    if (
      appliedMatchScroll &&
      appliedMatchScroll.file === currentFile &&
      appliedMatchScroll.query === query &&
      appliedMatchScroll.idx === idx &&
      appliedMatchScroll.stepSeq === stepSeq &&
      appliedMatchScroll.container === container
    ) {
      return;
    }
    appliedMatchScroll = { file: currentFile, query, idx, stepSeq, container };
    void tick().then(() => {
      if (
        !open ||
        scrollEl !== container ||
        file !== currentFile ||
        localQuery !== query ||
        activeMatchIdx !== idx ||
        !container.isConnected
      ) {
        return;
      }
      const row = container.querySelector<HTMLElement>(
        `tr[data-line-number="${target.lineIdx + 1}"]`,
      );
      row?.scrollIntoView?.({ block: "center" });
    });
  });

  function handleDialogKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (
      (event.metaKey || event.ctrlKey) &&
      !event.altKey &&
      (event.key.toLowerCase() === "f" || event.code === "KeyF")
    ) {
      if (event.repeat) return;
      event.preventDefault();
      event.stopPropagation();
      void openInFileSearch();
    }
  }

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (searchOpen && searchInputEl) {
      searchInputEl.focus();
      return;
    }
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }
</script>

<Dialog.Root
  {open}
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="file-viewer-backdrop"
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="fixed inset-0 bg-black/30"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      aria-describedby={undefined}
      data-testid="file-viewer-modal"
      onkeydown={handleDialogKeydown}
      onEscapeKeydown={(event) => {
        if (searchOpen) {
          event.preventDefault();
          closeInFileSearch();
        }
      }}
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: var(--zavod-z-modal); {isPhone ? '' : `--zavod-overlay-w: ${desktopWidth}px;`}"
      class="zavod-file-viewer fixed inset-y-0 left-0 right-0 flex flex-col overflow-hidden bg-[#10100f] text-[#ecece7] shadow-[-18px_0_45px_rgba(0,0,0,0.4)] min-[961px]:left-auto min-[961px]:w-[min(var(--zavod-overlay-w,900px),calc(100vw-248px))] min-[961px]:border-l min-[961px]:border-[#393937]"
    >
      {#if !isPhone}
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="Изменить ширину панели"
          data-testid="file-viewer-resize-handle"
          onpointerdown={startOverlayResize}
          onpointermove={moveOverlayResize}
          onpointerup={endOverlayResize}
          onpointercancel={endOverlayResize}
          class="absolute inset-y-0 left-0 z-20 hidden w-[0.4375rem] -translate-x-1/2 cursor-col-resize min-[961px]:block hover:bg-[#4fd69c]/30 {resizingOverlay ? 'bg-[#4fd69c]/45' : ''}"
        ></div>
      {/if}
      <!-- Top bar: desktop 50px and stacked phone layout -->
      {#if isPhone}
        <div class="shrink-0 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-3 py-2 space-y-1.5">
          <div class="flex items-center justify-between gap-2">
            <div class="flex min-w-0 items-center gap-1">
              {#if canReturnToMessage && onReturnToMessage}
                <button
                  type="button"
                  data-testid="file-viewer-return-message-btn"
                  onclick={onReturnToMessage}
                  class="inline-flex min-h-[44px] items-center gap-1.5 rounded-[0.375rem] px-1.5 text-[0.8125rem] text-[#aaa9a2] transition-colors hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer"
                >
                  <ArrowLeft class="h-3.5 w-3.5 shrink-0" />
                  К сообщению
                </button>
              {:else if canGoBack && onGoBack}
                <button
                  type="button"
                  data-testid="file-viewer-back-btn"
                  onclick={onGoBack}
                  class="inline-flex min-h-[44px] items-center gap-1.5 rounded-[0.375rem] px-1.5 text-[0.8125rem] text-[#aaa9a2] transition-colors hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer"
                >
                  <ArrowLeft class="h-3.5 w-3.5 shrink-0" />
                  Назад
                </button>
              {/if}
              {#if canReturnToSearch && onReturnToSearch}
                <button
                  type="button"
                  data-testid="file-viewer-return-search-btn"
                  onclick={onReturnToSearch}
                  class="inline-flex min-h-[44px] items-center rounded-[0.375rem] px-2 text-[0.75rem] text-[#aaa9a2] hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer"
                >
                  К поиску
                </button>
              {/if}
            </div>

            <Dialog.Close
              bind:ref={closeButtonEl}
              class="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-[0.375rem] text-[#aaa9a2] hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer"
              aria-label="Close file viewer"
            >
              <X class="h-4 w-4" />
            </Dialog.Close>
          </div>

          <div class="flex items-center justify-between gap-2 px-1.5">
            <Dialog.Title class="min-w-0 flex-1 font-mono text-[0.8125rem] [overflow-wrap:anywhere]">{#if displayPath.dir}<span class="text-[#8e8e88]">{displayPath.dir}</span>{/if}<strong class="font-semibold text-[#ecebe6]">{displayPath.name}</strong></Dialog.Title>
            {#if onOpenChanges}
              <button
                type="button"
                onclick={onOpenChanges}
                class="shrink-0 rounded-[0.375rem] px-2 py-1 text-[0.75rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] cursor-pointer"
              >
                Изменения
              </button>
            {/if}
          </div>

          <div class="flex items-center justify-between gap-2 px-0.5">
            <div class="flex items-center gap-1">
              {#if file && !file.binary}
                <button
                  type="button"
                  data-testid="file-viewer-search-btn"
                  aria-label="Поиск в файле"
                  aria-expanded={searchOpen}
                  onclick={() => (searchOpen ? closeInFileSearch() : void openInFileSearch())}
                  class="inline-flex h-11 w-11 items-center justify-center rounded-[0.375rem] transition-colors cursor-pointer {searchOpen
                    ? 'bg-[#21382f] text-[#82dfb3]'
                    : 'text-[#aaa9a2] hover:bg-[#20201e] hover:text-[#ecebe6]'}"
                >
                  <Search class="h-4 w-4" />
                </button>
              {/if}
              {#if onRefresh && !ambiguousCandidates}
                <button
                  type="button"
                  data-testid="file-viewer-refresh-btn"
                  aria-label="Обновить файл"
                  disabled={loading}
                  onclick={onRefresh}
                  class="inline-flex h-11 w-11 items-center justify-center rounded-[0.375rem] text-[#aaa9a2] hover:bg-[#20201e] hover:text-[#ecebe6] disabled:opacity-45 cursor-pointer"
                >
                  <RefreshCw class="h-4 w-4 {loading ? 'animate-spin' : ''}" />
                </button>
              {/if}
            </div>

            <div class="flex flex-wrap items-center gap-1">
              {#if activeShortRef}
                <span data-testid="file-viewer-ref-badge" title={activeRef ?? undefined}>
                  <Badge tone="accent">@ {activeShortRef}</Badge>
                </span>
              {/if}
              {#if root}
                <span data-testid="file-viewer-root-badge" class="font-mono text-[0.6875rem] text-[#aaa9a2]">
                  {root.rootKind === "project"
                    ? (root.projectName ?? "project")
                    : root.rootKind === "host"
                      ? "host"
                      : "session"}
                </span>
              {/if}
              {#if file?.truncated}
                <Badge tone="warning">truncated</Badge>
              {/if}
              {#if file?.binary}
                <Badge tone="neutral">binary</Badge>
              {/if}
              {#if stale}
                <span data-testid="file-viewer-stale-badge">
                  <Badge tone="warning">stale</Badge>
                </span>
              {/if}
            </div>
          </div>
        </div>
      {:else}
        <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-3 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4">
          <div class="flex min-w-0 flex-1 items-center gap-3">
            {#if canReturnToMessage && onReturnToMessage}
              <button
                type="button"
                data-testid="file-viewer-return-message-btn"
                onclick={onReturnToMessage}
                class="inline-flex shrink-0 items-center gap-1.5 rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#aaa9a2] transition-colors hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer [@media(pointer:coarse)]:min-h-[44px]"
              >
                <ArrowLeft class="h-3.5 w-3.5 shrink-0" />
                К сообщению
              </button>
            {:else if canGoBack && onGoBack}
              <button
                type="button"
                data-testid="file-viewer-back-btn"
                onclick={onGoBack}
                class="inline-flex shrink-0 items-center gap-1.5 rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#aaa9a2] transition-colors hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer [@media(pointer:coarse)]:min-h-[44px]"
              >
                <ArrowLeft class="h-3.5 w-3.5 shrink-0" />
                Назад
              </button>
            {/if}

            {#if canReturnToSearch && onReturnToSearch}
              <button
                type="button"
                data-testid="file-viewer-return-search-btn"
                onclick={onReturnToSearch}
                class="inline-flex shrink-0 items-center rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#aaa9a2] transition-colors hover:bg-[#20201e] hover:text-[#ecebe6] cursor-pointer [@media(pointer:coarse)]:min-h-[44px]"
              >
                К поиску
              </button>
            {/if}

            <Tooltip
              text={displayPath.full}
              disabled={displayPath.full === displayPath.relative}
              placement="bottom"
              class="min-w-0"
            >
              <Dialog.Title class="min-w-0 truncate font-mono text-[0.8125rem]">{#if displayPath.dir}<span class="text-[#8e8e88]">{displayPath.dir}</span>{/if}<strong class="font-semibold text-[#ecebe6]">{displayPath.name}</strong></Dialog.Title>
            </Tooltip>

            {#if onOpenChanges}
              <button
                type="button"
                onclick={onOpenChanges}
                class="shrink-0 rounded-[0.375rem] px-2 py-1 text-[0.8125rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] cursor-pointer"
              >
                Изменения
              </button>
            {/if}

            {#if file && !file.binary}
              <button
                type="button"
                data-testid="file-viewer-search-btn"
                aria-label="Поиск в файле"
                aria-expanded={searchOpen}
                onclick={() => (searchOpen ? closeInFileSearch() : void openInFileSearch())}
                class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[0.375rem] transition-colors cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 {searchOpen
                  ? 'border border-[rgba(240,236,224,0.12)] bg-[#222320] text-[#ecebe6]'
                  : 'text-[#9c9b95] hover:bg-[#1c1d1b] hover:text-[#ecebe6]'}"
              >
                <Search class="h-3.5 w-3.5" />
              </button>
            {/if}

            <div class="flex shrink-0 items-center gap-1.5">
              {#if activeShortRef}
                <span data-testid="file-viewer-ref-badge" title={activeRef ?? undefined}>
                  <Badge tone="accent">@ {activeShortRef}</Badge>
                </span>
              {/if}
              {#if root}
                <span data-testid="file-viewer-root-badge" class="hidden sm:inline font-mono text-[0.6875rem] text-[#8e8e88]">
                  {root.rootKind === "project"
                    ? (root.projectName ?? "project")
                    : root.rootKind === "host"
                      ? "host"
                      : "session"}
                </span>
              {/if}
              {#if file?.truncated}
                <Badge tone="warning">truncated</Badge>
              {/if}
              {#if file?.binary}
                <Badge tone="neutral">binary</Badge>
              {/if}
              {#if stale}
                <span data-testid="file-viewer-stale-badge">
                  <Badge tone="warning">stale</Badge>
                </span>
              {/if}
            </div>
          </div>

          <div class="flex shrink-0 items-center gap-1">
            {#if onRefresh && !ambiguousCandidates}
              <button
                type="button"
                data-testid="file-viewer-refresh-btn"
                aria-label="Обновить файл"
                disabled={loading}
                onclick={onRefresh}
                class="inline-flex h-7 w-7 items-center justify-center rounded-[0.375rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] disabled:opacity-45 cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11"
              >
                <RefreshCw class="h-3.5 w-3.5 {loading ? 'animate-spin' : ''}" />
              </button>
            {/if}
            <Dialog.Close
              bind:ref={closeButtonEl}
              class="inline-flex h-7 w-7 items-center justify-center rounded-[0.375rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11"
              aria-label="Close file viewer"
            >
              <X class="h-4 w-4" />
            </Dialog.Close>
          </div>
        </div>
      {/if}

      <!-- In-file search bar -->
      {#if searchOpen && file && !file.binary}
        <div
          data-testid="file-viewer-search-bar"
          class="flex flex-wrap items-center gap-2 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4 py-2 text-xs"
        >
          <div class="relative flex min-w-[10rem] flex-1 items-center gap-2">
            <Search class="h-3.5 w-3.5 shrink-0 text-[#8e8e88]" />
            <div class="relative flex flex-1 items-center">
              <input
                bind:this={searchInputEl}
                type="text"
                data-testid="file-viewer-search-input"
                aria-label="Поиск в файле"
                value={localQuery}
                oninput={(event) => updateSearch(event.currentTarget.value, 0)}
                onkeydown={(event) => {
                  if (event.isComposing || event.keyCode === 229) return;
                  if (event.key === "Enter") {
                    event.preventDefault();
                    stepMatch(event.shiftKey ? -1 : 1);
                  } else if (event.key === "Escape") {
                    event.preventDefault();
                    event.stopPropagation();
                    closeInFileSearch();
                  }
                }}
                placeholder="Найти в файле..."
                class="w-full rounded-[0.375rem] border border-[#4fd69c] bg-[#0e0f0e] pl-2.5 pr-8 text-[#ecebe6] placeholder:text-[#5a5852] focus:border-[#4fd69c] focus:outline-none {isPhone
                  ? 'min-h-[44px] py-2 text-sm'
                  : 'py-1 text-[0.8125rem] [@media(pointer:coarse)]:min-h-[44px]'}"
              />
              {#if localQuery.length > 0}
                <button
                  type="button"
                  aria-label="Очистить поиск"
                  onclick={() => {
                    updateSearch("", 0);
                    searchInputEl?.focus();
                  }}
                  class="absolute right-1.5 inline-flex h-5 w-5 items-center justify-center rounded-[0.25rem] text-[#9c9b95] hover:bg-[#222320] hover:text-[#ecebe6] cursor-pointer"
                >
                  <X class="h-3.5 w-3.5" />
                </button>
              {/if}
            </div>
          </div>

          <span
            data-testid="file-viewer-search-count"
            class="text-[0.75rem] text-[#9c9b95] tabular-nums"
          >
            {inFileMatches.length > 0 ? `${activeMatchIdx + 1} / ${inFileMatches.length}` : "0"}
          </span>

          <div class="flex items-center gap-0.5">
            <button
              type="button"
              aria-label="Предыдущее совпадение"
              disabled={inFileMatches.length === 0}
              onclick={() => stepMatch(-1)}
              class="inline-flex items-center justify-center rounded-[0.375rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] disabled:opacity-35 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            >
              <ChevronUp class="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              aria-label="Следующее совпадение"
              disabled={inFileMatches.length === 0}
              onclick={() => stepMatch(1)}
              class="inline-flex items-center justify-center rounded-[0.375rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] disabled:opacity-35 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            >
              <ChevronDown class="h-3.5 w-3.5" />
            </button>
          </div>

          {#if onOpenGlobalSearch}
            <Button
              variant="ghost"
              size="xs"
              data-testid="file-viewer-to-global-search-btn"
              class={isPhone ? "min-h-[44px] px-2.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
              onclick={() => onOpenGlobalSearch(localQuery)}
            >
              Общий поиск
            </Button>
          {/if}

          <button
            type="button"
            aria-label="Закрыть поиск в файле"
            onclick={closeInFileSearch}
            class="inline-flex items-center justify-center rounded-[0.375rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>
      {/if}

      {#if lineWarning}
        <div
          role="status"
          data-testid="file-viewer-line-warning"
          class="flex items-start gap-2 border-b border-status-warning/30 bg-status-warning-soft px-4 py-2 text-xs text-status-warning"
        >
          <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{lineWarning}</span>
        </div>
      {/if}

      {#if stale && !error}
        <div
          role="status"
          data-testid="file-viewer-stale-banner"
          class="flex items-center justify-between gap-2 border-b border-status-warning/30 bg-status-warning-soft px-4 py-2 text-xs text-status-warning"
        >
          <span>Показана ранее загруженная копия; обновите файл для проверки актуальности и прав доступа.</span>
          {#if onRefresh}
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
              onclick={onRefresh}
            >
              Обновить
            </Button>
          {/if}
        </div>
      {/if}

      <!-- Code view -->
      <div
        bind:this={scrollEl}
        onscroll={() => {
          if (scrollEl && file && !loading) onScrollTopChange?.(scrollEl.scrollTop);
        }}
        class="flex-1 overflow-auto bg-[#10100f] py-3 font-mono text-[0.8125rem] leading-[1.3125rem] zavod-file-scroll"
      >
        {#if ambiguousCandidates && ambiguousCandidates.length > 0}
          <div
            data-testid="file-viewer-ambiguous-picker"
            class="space-y-3 px-4 py-2 font-sans text-xs text-[#ecece7]"
          >
            <p class="text-[#aaa9a2]">
              Относительный путь <code class="font-mono text-[#ecebe6]">{requestedPath}</code> соответствует нескольким разрешённым корням. Выберите нужный корень для чтения:
            </p>
            <div class="space-y-2">
              {#each ambiguousCandidates as candidate (candidate.fullPath)}
                <button
                  type="button"
                  data-testid="file-viewer-candidate-btn"
                  onclick={() => onSelectAmbiguousCandidate?.(candidate)}
                  class="flex w-full items-center gap-2.5 rounded-[0.6875rem] bg-[#1c1c1a] px-3.5 py-2.5 text-left transition-colors hover:bg-[#262623] cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : '[@media(pointer:coarse)]:min-h-[44px]'}"
                >
                  <FolderOpen class="h-4 w-4 shrink-0 text-[#4fd69c]" />
                  <div class="min-w-0 flex-1">
                    <div class="flex items-center gap-1.5">
                      <span class="font-[550] text-[#ecebe6]">
                        {candidate.rootKind === "project"
                          ? candidate.projectName
                          : candidate.rootKind === "host"
                            ? "Файловая система"
                            : "Каталог сессии"}
                      </span>
                      <Badge tone="neutral" mono>{candidate.rootKind}</Badge>
                    </div>
                    <div class="truncate font-mono text-[0.6875rem] text-[#aaa9a2]">
                      {candidate.fullPath}{candidate.line ? `:${candidate.line}` : ""}
                    </div>
                  </div>
                </button>
              {/each}
            </div>
          </div>
        {:else if loading}
          <div class="py-10 text-center font-sans text-[0.8125rem] text-[#aaa9a2]">
            Loading file...
          </div>
        {:else if error}
          <div class="mx-4 rounded-[0.6875rem] border border-status-danger/30 bg-status-danger-soft p-3.5 font-sans text-xs text-status-danger">
            {error}
          </div>
        {:else if file?.binary}
          <div class="py-10 text-center font-sans text-[0.8125rem] text-[#aaa9a2]">
            Binary file ({file.sizeBytes} bytes) cannot be previewed as text.
          </div>
        {:else if file}
          <table class="w-full border-collapse">
            <tbody>
              {#each lines as line, idx (idx)}
                {@const lineNum = idx + 1}
                {@const isTarget = resolvedTargetLine === lineNum}
                <tr
                  data-line-number={lineNum}
                  data-testid={isTarget ? "file-viewer-target-line" : undefined}
                  class={isTarget ? "bg-[#173329]" : "hover:bg-white/[0.025]"}
                >
                  <td class="w-12 select-none pr-4 pl-3 text-right align-top text-[0.75rem] text-[#73716a] opacity-75 tabular-nums">
                    {lineNum}
                  </td>
                  <td
                    class="pr-4 text-[#ecece7] {isPhone
                      ? 'whitespace-pre-wrap break-words'
                      : 'whitespace-pre'}"
                  >{#each splitLineSegments(line, idx) as seg, sIdx (sIdx)}{#if seg.matchIdx !== null}<mark
                        data-testid={seg.matchIdx === activeMatchIdx
                          ? "file-viewer-active-match"
                          : "file-viewer-match"}
                        class="rounded-[2px] px-0.5 {seg.matchIdx === activeMatchIdx
                          ? 'bg-[#4fd69c] font-medium text-[#0b0b0a]'
                          : 'bg-[#21382f] text-[#a2e5bd]'}"
                      >{seg.text}</mark>{:else if seg.kind === "plain"}{seg.text}{:else}<span class={syntaxTokenColorClass(seg.kind)}>{seg.text}</span>{/if}{/each}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  :global(.zavod-file-viewer button:focus-visible) {
    outline: 2px solid #4fd69c;
    outline-offset: -2px;
  }

  .zavod-file-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
