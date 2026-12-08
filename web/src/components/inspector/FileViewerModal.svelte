<script lang="ts">
  import { Dialog } from "bits-ui";
  import {
    AlertTriangle,
    ArrowLeft,
    ChevronDown,
    ChevronUp,
    FileCode,
    FolderOpen,
    RefreshCw,
    Search,
    X,
  } from "lucide-svelte";
  import { tick, untrack } from "svelte";
  import type { FileContent } from "../../gen/client.js";
  import type { LineResolution } from "../../lib/diffFiles.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { FileLinkCandidate } from "../../lib/markdown.js";
  import type { FileRootIdentity } from "../../stores/inspector.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";

  interface Props {
    open: boolean;
    loading: boolean;
    error: string | null;
    file: FileContent | null;
    requestedPath: string;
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

  interface LineSegment {
    readonly text: string;
    readonly matchIdx: number | null;
  }

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);
  let scrollEl = $state<HTMLDivElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let searchOpen = $state(false);
  let localQuery = $state("");
  let localMatchIndex = $state(0);
  let appliedScrollFile: FileContent | null = null;

  let lines = $derived(file?.content ? file.content.split("\n") : []);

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

  function splitLineSegments(line: string, lineIdx: number): LineSegment[] {
    const lineMatches = matchesByLine[lineIdx];
    if (!lineMatches || lineMatches.length === 0) {
      return [{ text: line, matchIdx: null }];
    }
    const segments: LineSegment[] = [];
    let cursor = 0;
    for (const m of lineMatches) {
      if (m.start > cursor) {
        segments.push({ text: line.slice(cursor, m.start), matchIdx: null });
      }
      segments.push({ text: line.slice(m.start, m.end), matchIdx: m.idx });
      cursor = m.end;
    }
    if (cursor < line.length) {
      segments.push({ text: line.slice(cursor), matchIdx: null });
    }
    return segments;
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
    onInFileSearchChange?.(localQuery, nextIdx);
  }

  export async function openInFileSearch(): Promise<void> {
    if (!open || !file || file.binary) return;
    searchOpen = true;
    await tick();
    searchInputEl?.focus();
    searchInputEl?.select();
  }

  function closeInFileSearch(): void {
    searchOpen = false;
    updateSearch("", 0);
    void tick().then(() => restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl));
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

  // Scroll to resolved target line when file loads.
  $effect(() => {
    const lineNum = resolvedTargetLine;
    const container = scrollEl;
    if (!open || !file || !container || lineNum === null) return;
    void tick().then(() => {
      const row = container.querySelector<HTMLElement>(`tr[data-line-number="${lineNum}"]`);
      row?.scrollIntoView?.({ block: "center" });
    });
  });

  // Scroll to active in-file match when stepping.
  $effect(() => {
    const idx = activeMatchIdx;
    const container = scrollEl;
    if (!open || !container || idx < 0) return;
    const target = inFileMatches[idx];
    if (!target) return;
    void tick().then(() => {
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
      event.shiftKey &&
      !event.altKey &&
      event.key.toLowerCase() === "f"
    ) {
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
      class="fixed inset-0 bg-black/70 backdrop-blur-[1px]"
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
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 flex max-h-[min(86dvh,calc(100dvh_-_16px))] w-[min(60rem,calc(100vw_-_16px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-lg border border-border-default bg-bg-panel shadow-2xl"
    >
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-border-subtle px-4 py-2.5">
        <div class="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
          <FileCode class="h-4 w-4 shrink-0 text-accent" />
          <Dialog.Title
            class="min-w-0 font-mono text-xs font-medium text-text-primary {isPhone
              ? '[overflow-wrap:anywhere]'
              : 'truncate'}"
          >
            {file?.path ?? requestedPath}
          </Dialog.Title>
          {#if root}
            <span data-testid="file-viewer-root-badge">
              <Badge tone="neutral" mono>
                {root.rootKind === "project" ? (root.projectName ?? "project") : "session"}
              </Badge>
            </span>
          {/if}
          {#if file}
            <Badge tone="neutral" mono>{file.sizeBytes} B</Badge>
            {#if file.truncated}
              <Badge tone="warning">truncated</Badge>
            {/if}
            {#if file.binary}
              <Badge tone="neutral">binary</Badge>
            {/if}
          {/if}
          {#if stale}
            <span data-testid="file-viewer-stale-badge">
              <Badge tone="warning">stale</Badge>
            </span>
          {/if}
        </div>

        <div class="flex shrink-0 items-center gap-1">
          {#if canGoBack && onGoBack}
            <Button
              variant="ghost"
              size="xs"
              data-testid="file-viewer-back-btn"
              onclick={onGoBack}
              class={isPhone ? "min-h-[44px] min-w-[44px] px-2.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
            >
              <ArrowLeft class="h-3.5 w-3.5" />
              Назад
            </Button>
          {/if}
          {#if canReturnToMessage && onReturnToMessage}
            <Button
              variant="ghost"
              size="xs"
              data-testid="file-viewer-return-message-btn"
              onclick={onReturnToMessage}
              class={isPhone ? "min-h-[44px] px-2.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
            >
              К сообщению
            </Button>
          {/if}
          {#if canReturnToSearch && onReturnToSearch}
            <Button
              variant="ghost"
              size="xs"
              data-testid="file-viewer-return-search-btn"
              onclick={onReturnToSearch}
              class={isPhone ? "min-h-[44px] px-2.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
            >
              К поиску
            </Button>
          {/if}
          {#if file && !file.binary}
            <button
              type="button"
              data-testid="file-viewer-search-btn"
              aria-label="Поиск в файле"
              aria-expanded={searchOpen}
              onclick={() => (searchOpen ? closeInFileSearch() : void openInFileSearch())}
              class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            >
              <Search class="h-3.5 w-3.5" />
            </button>
          {/if}
          {#if onRefresh && !ambiguousCandidates}
            <button
              type="button"
              data-testid="file-viewer-refresh-btn"
              aria-label="Обновить файл"
              disabled={loading}
              onclick={onRefresh}
              class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary disabled:opacity-45 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            >
              <RefreshCw class="h-3.5 w-3.5 {loading ? 'animate-spin' : ''}" />
            </button>
          {/if}
          <Dialog.Close
            bind:ref={closeButtonEl}
            class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            aria-label="Close file viewer"
          >
            <X class="h-4 w-4" />
          </Dialog.Close>
        </div>
      </div>

      {#if searchOpen && file && !file.binary}
        <div
          data-testid="file-viewer-search-bar"
          class="flex flex-wrap items-center gap-1.5 border-b border-border-subtle bg-bg-surface/70 px-4 py-2 text-xs"
        >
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
            class="min-w-[140px] flex-1 rounded-md border border-border-default bg-bg-field px-2.5 text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
              ? 'min-h-[44px] py-2 text-sm'
              : 'py-1 text-xs [@media(pointer:coarse)]:min-h-[44px]'}"
          />
          <span
            data-testid="file-viewer-search-count"
            class="font-mono text-[11px] text-text-muted tabular-nums"
          >
            {inFileMatches.length > 0 ? `${activeMatchIdx + 1} / ${inFileMatches.length}` : "0"}
          </span>
          <button
            type="button"
            aria-label="Предыдущее совпадение"
            disabled={inFileMatches.length === 0}
            onclick={() => stepMatch(-1)}
            class="inline-flex items-center justify-center rounded text-text-secondary hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer {isPhone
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
            class="inline-flex items-center justify-center rounded text-text-secondary hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
          >
            <ChevronDown class="h-3.5 w-3.5" />
          </button>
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
            class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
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

      <div
        bind:this={scrollEl}
        onscroll={() => {
          if (scrollEl) onScrollTopChange?.(scrollEl.scrollTop);
        }}
        class="flex-1 overflow-auto bg-bg-code p-3 font-mono text-xs leading-5"
      >
        {#if ambiguousCandidates && ambiguousCandidates.length > 0}
          <div
            data-testid="file-viewer-ambiguous-picker"
            class="space-y-3 p-2 font-sans text-xs text-text-primary"
          >
            <p class="text-text-secondary">
              Относительный путь <code class="font-mono text-text-primary">{requestedPath}</code> соответствует нескольким разрешённым корням. Выберите нужный корень для чтения:
            </p>
            <div class="space-y-1.5">
              {#each ambiguousCandidates as candidate (candidate.fullPath)}
                <button
                  type="button"
                  data-testid="file-viewer-candidate-btn"
                  onclick={() => onSelectAmbiguousCandidate?.(candidate)}
                  class="flex w-full items-center gap-2 rounded-md border border-border-default bg-bg-surface px-3 py-2 text-left transition-colors hover:border-accent hover:bg-bg-hover cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : '[@media(pointer:coarse)]:min-h-[44px]'}"
                >
                  <FolderOpen class="h-4 w-4 shrink-0 text-accent" />
                  <div class="min-w-0 flex-1">
                    <div class="flex items-center gap-1.5">
                      <span class="font-medium text-text-primary">
                        {candidate.rootKind === "project"
                          ? candidate.projectName
                          : "Каталог сессии"}
                      </span>
                      <Badge tone="neutral" mono>{candidate.rootKind}</Badge>
                    </div>
                    <div class="truncate font-mono text-[11px] text-text-muted">
                      {candidate.fullPath}{candidate.line ? `:${candidate.line}` : ""}
                    </div>
                  </div>
                </button>
              {/each}
            </div>
          </div>
        {:else if loading}
          <div class="py-8 text-center text-text-muted">Loading file...</div>
        {:else if error}
          <div class="rounded border border-status-danger/30 bg-status-danger-soft p-3 text-status-danger">
            {error}
          </div>
        {:else if file?.binary}
          <div class="py-8 text-center text-text-muted">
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
                  class="{isTarget
                    ? 'bg-accent/18 ring-1 ring-inset ring-accent/40'
                    : 'hover:bg-bg-hover/40'}"
                >
                  <td class="w-12 select-none pr-3 text-right align-top text-text-faint tabular-nums">
                    {lineNum}
                  </td>
                  <td class="whitespace-pre text-text-primary">{#each splitLineSegments(line, idx) as seg, sIdx (sIdx)}{#if seg.matchIdx !== null}<mark
                        data-testid={seg.matchIdx === activeMatchIdx
                          ? "file-viewer-active-match"
                          : "file-viewer-match"}
                        class="rounded-xs px-0.5 {seg.matchIdx === activeMatchIdx
                          ? 'bg-status-warning text-[#121212]'
                          : 'bg-accent/30 text-text-primary'}"
                      >{seg.text}</mark>{:else}{seg.text}{/if}{/each}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
