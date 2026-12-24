<script lang="ts">
  import { Dialog } from "bits-ui";
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import ArrowLeft from "lucide-svelte/icons/arrow-left";
  import Check from "lucide-svelte/icons/check";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronUp from "lucide-svelte/icons/chevron-up";
  import CircleAlert from "lucide-svelte/icons/circle-alert";
  import Code from "lucide-svelte/icons/code";
  import Copy from "lucide-svelte/icons/copy";
  import Download from "lucide-svelte/icons/download";
  import ExternalLink from "lucide-svelte/icons/external-link";
  import Eye from "lucide-svelte/icons/eye";
  import FileIcon from "lucide-svelte/icons/file";
  import FolderOpen from "lucide-svelte/icons/folder-open";
  import LoaderCircle from "lucide-svelte/icons/loader-circle";
  import Maximize2 from "lucide-svelte/icons/maximize-2";
  import Minimize2 from "lucide-svelte/icons/minimize-2";
  import Minus from "lucide-svelte/icons/minus";
  import Plus from "lucide-svelte/icons/plus";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
  import Search from "lucide-svelte/icons/search";
  import X from "lucide-svelte/icons/x";
  import { tick, untrack } from "svelte";
  import type { FileContent } from "../../gen/client.js";
  import { ClipboardCopyController } from "../../lib/clipboardCopy.svelte.js";
  import { formatShortRef, type LineResolution } from "../../lib/diffFiles.js";
  import {
    buildFileContentUrl,
    classifyFilePreview,
    detectHtmlExternalAssets,
    formatViewerFileSize,
    resolveInitialViewMode,
    supportsModeToggle,
    supportsOpenInNewTab,
    type FileViewMode,
  } from "../../lib/filePreview.js";
  import { isFocusableElement, restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { FileLinkCandidate } from "../../lib/markdown.js";
  import {
    detectSyntaxLanguage,
    splitTokensWithMatches,
    syntaxTokenColorClass,
    tokenizeCodeLine,
    type HighlightedSegment,
  } from "../../lib/syntaxHighlight.js";
  import type { FileRootIdentity } from "../../stores/inspector.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import MarkdownBody from "../ui/MarkdownBody.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    open: boolean;
    loading: boolean;
    error: string | null;
    file: FileContent | null;
    nodeId?: string | null;
    sessionId?: string | null;
    requestedPath: string;
    requestedRef?: string | null;
    root?: FileRootIdentity | null;
    stale?: boolean;
    lineResolution?: LineResolution | null;
    preferCode?: boolean;
    ambiguousCandidates?: readonly FileLinkCandidate[] | null;
    ambiguousFallback?: boolean;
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
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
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
    nodeId = null,
    sessionId = null,
    requestedPath,
    requestedRef = null,
    root = null,
    stale = false,
    lineResolution = null,
    preferCode = false,
    ambiguousCandidates = null,
    ambiguousFallback = false,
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
    onOpenFileLink,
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
  let expandButtonEl = $state<HTMLButtonElement | null>(null);
  let copyPathButtonEl = $state<HTMLButtonElement | null>(null);
  let copyPathErrorEl = $state<HTMLDivElement | null>(null);
  let desktopWidth = $state(900);
  let expanded = $state(false);
  let resizingOverlay = $state(false);
  let resizeStartX = 0;
  let resizeStartWidth = 900;

  let viewMode = $state<FileViewMode>("code");
  let initializedTargetKey: string | null = null;
  let lastCodeTargetSignal: string | null = null;
  let previewReloadSeq = $state(0);
  let downloading = $state(false);
  let downloadError = $state<string | null>(null);
  let downloadRequestSeq = 0;
  let downloadAbortController: AbortController | null = null;
  let lastDownloadScopeKey: string | null = null;
  let externalNoticeDismissed = $state(false);
  let imageError = $state(false);

  const PATH_COPY_KEY = "file-path";
  const pathClipboard = new ClipboardCopyController();
  let pathCopyError = $state(false);
  let lastPathCopyScopeKey: string | null = null;

  let imageZoom = $state(1);
  let imagePanX = $state(0);
  let imagePanY = $state(0);
  let imageDragging = $state(false);
  let imageDragStartX = 0;
  let imageDragStartY = 0;
  let imageDragOriginX = 0;
  let imageDragOriginY = 0;

  function resetImageTransform(): void {
    imageZoom = 1;
    imagePanX = 0;
    imagePanY = 0;
    imageDragging = false;
  }

  function applyImageZoom(next: number): void {
    imageZoom = Math.min(8, Math.max(0.25, Math.round(next * 100) / 100));
    if (imageZoom <= 1) {
      imagePanX = 0;
      imagePanY = 0;
    }
  }

  function handleImageWheel(event: WheelEvent): void {
    event.preventDefault();
    const factor = event.deltaY < 0 ? 1.2 : 1 / 1.2;
    applyImageZoom(imageZoom * factor);
  }

  function handleImagePointerDown(event: PointerEvent): void {
    if (event.button !== 0) return;
    imageDragging = true;
    imageDragStartX = event.clientX;
    imageDragStartY = event.clientY;
    imageDragOriginX = imagePanX;
    imageDragOriginY = imagePanY;
    (event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId);
  }

  function handleImagePointerMove(event: PointerEvent): void {
    if (!imageDragging) return;
    imagePanX = imageDragOriginX + (event.clientX - imageDragStartX);
    imagePanY = imageDragOriginY + (event.clientY - imageDragStartY);
  }

  function handleImagePointerUp(event: PointerEvent): void {
    if (!imageDragging) return;
    imageDragging = false;
    (event.currentTarget as HTMLElement).releasePointerCapture?.(event.pointerId);
  }

  function startOverlayResize(event: PointerEvent): void {
    if (isPhone || expanded || event.button !== 0) return;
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
  let copyablePath = $derived(displayPath.full);
  let canCopyPath = $derived(
    (!ambiguousCandidates || ambiguousCandidates.length === 0) &&
      copyablePath.trim().length > 0,
  );
  let pathCopyStatus = $derived(pathClipboard.getStatus(PATH_COPY_KEY));
  let pathCopyScopeKey = $derived<string | null>(
    open && canCopyPath
      ? `${nodeId ?? ""}\0${sessionId ?? ""}\0${copyablePath}`
      : null,
  );
  let copyPathAriaLabel = $derived(
    pathCopyStatus === "copied"
      ? "Путь скопирован"
      : pathCopyStatus === "error"
        ? "Не удалось скопировать путь"
        : "Скопировать путь",
  );
  let copyPathTooltipText = $derived(copyPathAriaLabel);
  let copyPathTooltipDetail = $derived(
    pathCopyStatus === "error"
      ? "Выделите путь ниже вручную или повторите."
      : copyablePath,
  );
  let pathCopyButtonClass = $derived(
    pathCopyStatus === "copied"
      ? "bg-status-online-soft text-status-online-text shadow-[inset_0_0_0_1px_var(--zavod-status-online-border)]"
      : pathCopyStatus === "error"
        ? "bg-status-danger-soft text-status-danger-text shadow-[inset_0_0_0_1px_var(--zavod-status-danger-border)]"
        : isPhone
          ? "text-text-secondary hover:bg-bg-hover hover:text-text-primary"
          : "text-text-muted hover:bg-bg-hover hover:text-text-primary",
  );

  let resolvedTargetLine = $derived.by<number | null>(() => {
    if (!lineResolution) return null;
    if (lineResolution.status === "exact") return lineResolution.line;
    if (lineResolution.status === "shifted") return lineResolution.resolvedLine;
    return null;
  });

  let lineWarning = $derived<string | null>(lineResolution?.warning ?? null);

  let previewKind = $derived(classifyFilePreview(rawPath, file));
  let canToggleMode = $derived(
    !ambiguousCandidates && Boolean(file) && supportsModeToggle(previewKind),
  );
  let effectiveMode = $derived<FileViewMode>(
    canToggleMode
      ? viewMode
      : previewKind === "image" || previewKind === "binary"
        ? "preview"
        : "code",
  );
  let inCodeView = $derived(effectiveMode === "code");
  let showsTruncatedNotice = $derived(
    Boolean(file?.truncated) && (inCodeView || previewKind === "markdown"),
  );
  let canSearchInFile = $derived(Boolean(file && !file.binary && inCodeView));

  let contentTargetPath = $derived(requestedPath || file?.path || "");
  let previewUrl = $derived(
    nodeId && sessionId && contentTargetPath
      ? buildFileContentUrl({
          nodeId,
          sessionId,
          path: contentTargetPath,
          ref: activeRef,
          mode: "preview",
          reloadSeq: previewReloadSeq,
        })
      : null,
  );
  let downloadUrl = $derived(
    nodeId && sessionId && contentTargetPath
      ? buildFileContentUrl({
          nodeId,
          sessionId,
          path: contentTargetPath,
          ref: activeRef,
          mode: "download",
        })
      : null,
  );

  let canOpenInNewTab = $derived(
    !ambiguousCandidates &&
      Boolean(file) &&
      Boolean(previewUrl) &&
      supportsOpenInNewTab(previewKind),
  );
  let downloadScopeKey = $derived<string | null>(
    open
      ? `${nodeId ?? ""}\0${sessionId ?? ""}\0${requestedPath}\0${activeRef ?? ""}`
      : null,
  );
  let canDownload = $derived(
    !ambiguousCandidates &&
      file !== null &&
      (Boolean(downloadUrl) || !file.binary),
  );
  let showExternalAssetsNotice = $derived(
    Boolean(
      file &&
        previewKind === "html" &&
        effectiveMode === "preview" &&
        file.sizeBytes > 0 &&
        !externalNoticeDismissed &&
        detectHtmlExternalAssets(file.content),
    ),
  );
  let isDesktopExpanded = $derived(!isPhone && expanded);

  function cancelInFlightDownload(): void {
    downloadRequestSeq += 1;
    if (downloadAbortController) {
      downloadAbortController.abort();
      downloadAbortController = null;
    }
    downloading = false;
  }

  function formatLineResolutionSignal(res: LineResolution | null): string {
    if (!res) return "";
    if (res.status === "exact") return `exact:${res.line}`;
    if (res.status === "shifted") return `shifted:${res.requestedLine}:${res.resolvedLine}`;
    return `missing:${res.requestedLine}`;
  }

  $effect(() => {
    return () => {
      cancelInFlightDownload();
      pathClipboard.destroy();
    };
  });

  $effect(() => {
    if (!open) {
      cancelInFlightDownload();
      searchOpen = false;
      localQuery = "";
      localMatchIndex = 0;
      preSearchFocusEl = null;
      expanded = false;
      downloadError = null;
      externalNoticeDismissed = false;
      imageError = false;
      initializedTargetKey = null;
      lastCodeTargetSignal = null;
      resetImageTransform();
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

  $effect(() => {
    const scopeKey = downloadScopeKey;
    if (lastDownloadScopeKey !== scopeKey) {
      lastDownloadScopeKey = scopeKey;
      cancelInFlightDownload();
      downloadError = null;
    }
  });

  $effect(() => {
    const scopeKey = pathCopyScopeKey;
    if (lastPathCopyScopeKey !== scopeKey) {
      lastPathCopyScopeKey = scopeKey;
      pathClipboard.reset();
      pathCopyError = false;
    }
  });

  $effect(() => {
    if (!open || !file) return;
    const key = `${nodeId ?? ""}\0${sessionId ?? ""}\0${requestedPath}\0${activeRef ?? ""}\0${file.binary ? "1" : "0"}\0${preferCode ? "1" : "0"}`;
    const codeSignal = `${formatLineResolutionSignal(lineResolution)}\0${inFileQuery}`;
    if (initializedTargetKey !== key) {
      initializedTargetKey = key;
      lastCodeTargetSignal = codeSignal;
      const nextMode = resolveInitialViewMode(previewKind, {
        hasTargetLine: lineResolution !== null,
        hasInFileQuery: localQuery.length > 0 || inFileQuery.length > 0,
        hasRef: Boolean(activeRef),
        preferCode,
      });
      viewMode = nextMode;
      if (nextMode === "preview") {
        searchOpen = false;
      }
      downloadError = null;
      externalNoticeDismissed = false;
      imageError = false;
      resetImageTransform();
      return;
    }
    if (lastCodeTargetSignal !== codeSignal) {
      lastCodeTargetSignal = codeSignal;
      if (
        (lineResolution !== null || inFileQuery.length > 0) &&
        supportsModeToggle(previewKind)
      ) {
        viewMode = "code";
      }
    }
  });

  function setViewMode(next: FileViewMode): void {
    if (!canToggleMode || viewMode === next) return;
    viewMode = next;
    if (next === "preview" && searchOpen) {
      searchOpen = false;
    }
  }

  function handleModeTabKeydown(event: KeyboardEvent): void {
    if (!canToggleMode) return;
    if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
      event.preventDefault();
      const next: FileViewMode = viewMode === "preview" ? "code" : "preview";
      setViewMode(next);
      void tick().then(() => {
        const selector =
          next === "preview"
            ? '[data-testid="file-viewer-mode-preview"]'
            : '[data-testid="file-viewer-mode-code"]';
        dialogEl?.querySelector<HTMLButtonElement>(selector)?.focus();
      });
    }
  }

  function triggerBlobDownload(content: string, filename: string): void {
    if (typeof URL.createObjectURL !== "function") return;
    const blob = new Blob([content], { type: "application/octet-stream" });
    const objectUrl = URL.createObjectURL(blob);
    try {
      const a = document.createElement("a");
      a.href = objectUrl;
      a.download = filename || "download";
      a.style.display = "none";
      document.body.appendChild(a);
      a.click();
      a.remove();
    } finally {
      window.setTimeout(() => URL.revokeObjectURL(objectUrl), 1000);
    }
  }

  function triggerDirectDownload(url: string, filename: string): void {
    const a = document.createElement("a");
    a.href = url;
    a.download = filename || "download";
    a.style.display = "none";
    document.body.appendChild(a);
    a.click();
    a.remove();
  }

  function describeDownloadFailure(status: number): string {
    if (status === 401) return "Сессия авторизации истекла. Обновите страницу и повторите.";
    if (status === 403) return "Доступ к скачиванию файла запрещён политикой безопасности узла.";
    if (status === 404) return "Файл не найден на узле — возможно, он был удалён или перемещён.";
    if (status === 502 || status === 503 || status === 504) {
      return "Узел не отвечает. Проверьте подключение и повторите скачивание.";
    }
    if (status === 501) {
      return "Удалённый узел не поддерживает потоковое скачивание. Обновите узел Завода.";
    }
    return `Не удалось скачать файл (HTTP ${status}).`;
  }

  async function handleDownload(): Promise<void> {
    if (downloading || !file) return;
    downloadError = null;
    const targetFile = file;
    const targetUrl = downloadUrl;
    const targetScopeKey = downloadScopeKey;
    const filename = displayPath.name || "download";

    if (!targetUrl) {
      if (!targetFile.binary) {
        triggerBlobDownload(targetFile.content ?? "", filename);
      }
      return;
    }

    const seq = ++downloadRequestSeq;
    const controller = new AbortController();
    downloadAbortController = controller;
    downloading = true;
    try {
      const res = await fetch(targetUrl, {
        method: "HEAD",
        credentials: "same-origin",
        signal: controller.signal,
      });
      if (
        seq !== downloadRequestSeq ||
        controller.signal.aborted ||
        !open ||
        downloadScopeKey !== targetScopeKey
      ) {
        return;
      }
      if (res.ok) {
        triggerDirectDownload(targetUrl, filename);
        return;
      }
      if (res.status === 501 && !targetFile.binary && !targetFile.truncated) {
        triggerBlobDownload(targetFile.content ?? "", filename);
        return;
      }
      downloadError = describeDownloadFailure(res.status);
    } catch {
      if (
        seq !== downloadRequestSeq ||
        controller.signal.aborted ||
        !open ||
        downloadScopeKey !== targetScopeKey
      ) {
        return;
      }
      downloadError = "Не удалось связаться с узлом для скачивания файла.";
    } finally {
      if (seq === downloadRequestSeq) {
        downloadAbortController = null;
        downloading = false;
      }
    }
  }

  function handleRefresh(): void {
    previewReloadSeq += 1;
    imageError = false;
    downloadError = null;
    onRefresh?.();
  }

  function toggleExpanded(): void {
    if (isPhone) return;
    expanded = !expanded;
  }

  function restoreFocusAfterCopyErrorBanner(): void {
    void tick().then(() => {
      if (!open || !dialogEl?.isConnected) return;
      restoreFocusWithoutTooltip(copyPathButtonEl ?? closeButtonEl ?? dialogEl);
    });
  }

  async function handleCopyPath(): Promise<void> {
    if (!canCopyPath) return;
    const targetPath = copyablePath;
    const wasInErrorBanner = Boolean(
      copyPathErrorEl &&
        document.activeElement instanceof Node &&
        copyPathErrorEl.contains(document.activeElement),
    );
    const ok = await pathClipboard.copy(targetPath, PATH_COPY_KEY, {
      fallbackContainer: dialogEl,
    });
    if (ok) {
      const hadError = pathCopyError;
      pathCopyError = false;
      if (hadError && wasInErrorBanner) {
        restoreFocusAfterCopyErrorBanner();
      }
    } else if (
      open &&
      copyablePath === targetPath &&
      pathClipboard.getStatus(PATH_COPY_KEY) === "error"
    ) {
      pathCopyError = true;
    }
  }

  function dismissPathCopyError(): void {
    const wasInErrorBanner = Boolean(
      copyPathErrorEl &&
        document.activeElement instanceof Node &&
        copyPathErrorEl.contains(document.activeElement),
    );
    pathCopyError = false;
    pathClipboard.reset(PATH_COPY_KEY);
    if (wasInErrorBanner) {
      restoreFocusAfterCopyErrorBanner();
    }
  }

  const inFileMatches = $derived.by<readonly InFileMatch[]>(() => {
    const needle = localQuery.toLowerCase();
    if (!needle || !file || file.binary || !inCodeView || lines.length === 0) return [];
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
    if (!inCodeView && canToggleMode) {
      viewMode = "code";
    } else if (!inCodeView) {
      return;
    }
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

  // Restore saved scrollTop once file content renders in code view when no explicit
  // line or active in-file search match takes precedence.
  $effect(() => {
    const currentFile = file;
    const container = scrollEl;
    if (!open || !currentFile || loading || !container || !inCodeView) {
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
    if (!open || !currentFile || loading || !container || !inCodeView || lineNum === null) {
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
    if (!open || !currentFile || loading || !container || !inCodeView || idx < 0) {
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
      if (!canSearchInFile) return;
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
      class="fixed inset-0 bg-bg-scrim"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      aria-describedby={undefined}
      data-testid="file-viewer-modal"
      data-expanded={isDesktopExpanded ? "true" : "false"}
      onkeydown={handleDialogKeydown}
      onEscapeKeydown={(event) => {
        if (searchOpen) {
          event.preventDefault();
          closeInFileSearch();
          return;
        }
        if (isDesktopExpanded) {
          event.preventDefault();
          expanded = false;
          void tick().then(() =>
            restoreFocusWithoutTooltip(expandButtonEl ?? closeButtonEl ?? dialogEl),
          );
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
      style="z-index: var(--zavod-z-modal); {isPhone || isDesktopExpanded ? '' : `--zavod-overlay-w: ${desktopWidth}px;`}"
      class="zavod-file-viewer fixed inset-y-0 left-0 right-0 flex flex-col overflow-hidden bg-bg-field text-text-primary {isDesktopExpanded
        ? ''
        : 'shadow-[-18px_0_45px_rgba(0,0,0,0.4)] min-[961px]:left-auto min-[961px]:w-[min(var(--zavod-overlay-w,900px),calc(100vw-248px))] min-[961px]:border-l min-[961px]:border-border-default'}"
    >
      {#if !isPhone && !isDesktopExpanded}
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="Изменить ширину панели"
          data-testid="file-viewer-resize-handle"
          onpointerdown={startOverlayResize}
          onpointermove={moveOverlayResize}
          onpointerup={endOverlayResize}
          onpointercancel={endOverlayResize}
          class="absolute inset-y-0 left-0 z-[var(--zavod-z-sticky)] hidden w-[0.4375rem] -translate-x-1/2 cursor-col-resize min-[961px]:block hover:bg-status-running/30 {resizingOverlay ? 'bg-status-running/45' : ''}"
        ></div>
      {/if}

      <!-- Top bar: desktop 50px icon-first strip and stacked phone layout -->
      {#if isPhone}
        <div class="shrink-0 border-b border-border-default bg-bg-field px-3 py-2 space-y-1.5">
          <div class="flex items-center justify-between gap-2">
            <div class="flex min-w-0 items-center gap-1">
              {#if canReturnToMessage && onReturnToMessage}
                <button
                  type="button"
                  data-testid="file-viewer-return-message-btn"
                  onclick={onReturnToMessage}
                  class="inline-flex min-h-[44px] items-center gap-1.5 rounded-md px-1.5 text-[0.8125rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  <ArrowLeft class="h-3.5 w-3.5 shrink-0" />
                  К сообщению
                </button>
              {:else if canGoBack && onGoBack}
                <button
                  type="button"
                  data-testid="file-viewer-back-btn"
                  onclick={onGoBack}
                  class="inline-flex min-h-[44px] items-center gap-1.5 rounded-md px-1.5 text-[0.8125rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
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
                  class="inline-flex min-h-[44px] items-center rounded-md px-2 text-xs text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  К поиску
                </button>
              {/if}
            </div>

            <Dialog.Close
              bind:ref={closeButtonEl}
              class="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
              aria-label="Close file viewer"
            >
              <X class="h-4 w-4" />
            </Dialog.Close>
          </div>

          <div class="flex items-center justify-between gap-2 px-1.5">
            <Dialog.Title class="min-w-0 flex-1 font-mono text-[0.8125rem] [overflow-wrap:anywhere]">{#if displayPath.dir}<span class="text-text-muted">{displayPath.dir}</span>{/if}<strong class="font-semibold text-text-primary">{displayPath.name}</strong></Dialog.Title>
            {#if canCopyPath}
              <button
                bind:this={copyPathButtonEl}
                type="button"
                data-testid="file-viewer-copy-path-btn"
                data-copy-state={pathCopyStatus}
                aria-label={copyPathAriaLabel}
                onclick={() => void handleCopyPath()}
                class="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md transition-colors active:scale-[0.97] motion-reduce:active:scale-100 cursor-pointer {pathCopyButtonClass}"
              >
                {#if pathCopyStatus === "copied"}
                  <Check class="h-4 w-4" />
                {:else if pathCopyStatus === "error"}
                  <CircleAlert class="h-4 w-4" />
                {:else}
                  <Copy class="h-4 w-4" />
                {/if}
              </button>
            {/if}
            {#if onOpenChanges}
              <button
                type="button"
                onclick={onOpenChanges}
                class="shrink-0 rounded-md px-2 py-1 text-xs text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
              >
                Изменения
              </button>
            {/if}
          </div>

          <div class="flex items-center justify-between gap-2 px-0.5">
            <div class="flex items-center gap-1">
              {#if canToggleMode}
                <div
                  role="tablist"
                  aria-label="Режим отображения"
                  class="inline-flex items-center rounded-md border border-border-subtle bg-bg-code p-0.5"
                >
                  <button
                    type="button"
                    role="tab"
                    data-testid="file-viewer-mode-preview"
                    aria-label="Предпросмотр"
                    aria-selected={effectiveMode === "preview"}
                    onclick={() => setViewMode("preview")}
                    onkeydown={handleModeTabKeydown}
                    class="inline-flex h-10 w-10 items-center justify-center rounded-md transition-colors cursor-pointer {effectiveMode === 'preview'
                      ? 'bg-bg-elevated text-text-primary'
                      : 'text-text-muted hover:text-text-primary'}"
                  >
                    <Eye class="h-4 w-4" />
                  </button>
                  <button
                    type="button"
                    role="tab"
                    data-testid="file-viewer-mode-code"
                    aria-label="Исходный код"
                    aria-selected={effectiveMode === "code"}
                    onclick={() => setViewMode("code")}
                    onkeydown={handleModeTabKeydown}
                    class="inline-flex h-10 w-10 items-center justify-center rounded-md transition-colors cursor-pointer {effectiveMode === 'code'
                      ? 'bg-bg-elevated text-text-primary'
                      : 'text-text-muted hover:text-text-primary'}"
                  >
                    <Code class="h-4 w-4" />
                  </button>
                </div>
              {/if}

              {#if canSearchInFile}
                <button
                  type="button"
                  data-testid="file-viewer-search-btn"
                  aria-label="Поиск в файле"
                  aria-expanded={searchOpen}
                  onclick={() => (searchOpen ? closeInFileSearch() : void openInFileSearch())}
                  class="inline-flex h-11 w-11 items-center justify-center rounded-md transition-colors cursor-pointer {searchOpen
                    ? 'bg-status-running-soft text-status-running-text'
                    : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
                >
                  <Search class="h-4 w-4" />
                </button>
              {/if}

              {#if canDownload}
                <button
                  type="button"
                  data-testid="file-viewer-download-btn"
                  aria-label="Скачать файл"
                  disabled={downloading}
                  onclick={() => void handleDownload()}
                  class="inline-flex h-11 w-11 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary disabled:opacity-45 cursor-pointer"
                >
                  {#if downloading}
                    <LoaderCircle class="h-4 w-4 animate-spin" />
                  {:else}
                    <Download class="h-4 w-4" />
                  {/if}
                </button>
              {/if}

              {#if canOpenInNewTab && previewUrl}
                <a
                  href={previewUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  data-testid="file-viewer-new-tab-link"
                  aria-label="Открыть в новой вкладке"
                  class="inline-flex h-11 w-11 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary"
                >
                  <ExternalLink class="h-4 w-4" />
                </a>
              {/if}

              {#if onRefresh && !ambiguousCandidates}
                <button
                  type="button"
                  data-testid="file-viewer-refresh-btn"
                  aria-label="Обновить файл"
                  disabled={loading}
                  onclick={handleRefresh}
                  class="inline-flex h-11 w-11 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary disabled:opacity-45 cursor-pointer"
                >
                  <RefreshCw class="h-4 w-4 {loading ? 'animate-spin' : ''}" />
                </button>
              {/if}
            </div>

            <div class="flex flex-wrap items-center gap-1">
              {#if activeShortRef}
                <Tooltip text={activeRef ?? ""} placement="bottom">
                  <span data-testid="file-viewer-ref-badge">
                    <Badge tone="accent">@ {activeShortRef}</Badge>
                  </span>
                </Tooltip>
              {/if}
              {#if root}
                <span data-testid="file-viewer-root-badge" class="font-mono text-[0.6875rem] text-text-secondary">
                  {root.rootKind === "project"
                    ? (root.projectName ?? "project")
                    : root.rootKind === "host"
                      ? "host"
                      : "session"}
                </span>
              {/if}
              {#if showsTruncatedNotice}
                <Badge tone="warning">truncated</Badge>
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
        <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-3 border-b border-border-default bg-bg-field px-4">
          <div class="flex min-w-0 flex-1 items-center gap-2.5">
            {#if canReturnToMessage && onReturnToMessage}
              <button
                type="button"
                data-testid="file-viewer-return-message-btn"
                onclick={onReturnToMessage}
                class="inline-flex shrink-0 items-center gap-1.5 rounded-md px-1.5 py-1 text-[0.8125rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer [@media(pointer:coarse)]:min-h-[44px]"
              >
                <ArrowLeft class="h-3.5 w-3.5 shrink-0" />
                К сообщению
              </button>
            {:else if canGoBack && onGoBack}
              <button
                type="button"
                data-testid="file-viewer-back-btn"
                onclick={onGoBack}
                class="inline-flex shrink-0 items-center gap-1.5 rounded-md px-1.5 py-1 text-[0.8125rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer [@media(pointer:coarse)]:min-h-[44px]"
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
                class="inline-flex shrink-0 items-center rounded-md px-1.5 py-1 text-[0.8125rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer [@media(pointer:coarse)]:min-h-[44px]"
              >
                К поиску
              </button>
            {/if}

            <div class="flex min-w-0 items-center gap-1">
              <Tooltip
                text={displayPath.full}
                disabled={displayPath.full === displayPath.relative}
                placement="bottom"
                class="min-w-0"
              >
                <Dialog.Title class="min-w-0 truncate font-mono text-[0.8125rem]">{#if displayPath.dir}<span class="text-text-muted">{displayPath.dir}</span>{/if}<strong class="font-semibold text-text-primary">{displayPath.name}</strong></Dialog.Title>
              </Tooltip>

              {#if canCopyPath}
                <Tooltip
                  text={copyPathTooltipText}
                  detail={copyPathTooltipDetail}
                  placement="bottom"
                  class="shrink-0"
                >
                  <button
                    bind:this={copyPathButtonEl}
                    type="button"
                    data-testid="file-viewer-copy-path-btn"
                    data-copy-state={pathCopyStatus}
                    aria-label={copyPathAriaLabel}
                    onclick={() => void handleCopyPath()}
                    class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md transition-colors active:scale-[0.97] motion-reduce:active:scale-100 cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 {pathCopyButtonClass}"
                  >
                    {#if pathCopyStatus === "copied"}
                      <Check class="h-3.5 w-3.5" />
                    {:else if pathCopyStatus === "error"}
                      <CircleAlert class="h-3.5 w-3.5" />
                    {:else}
                      <Copy class="h-3.5 w-3.5" />
                    {/if}
                  </button>
                </Tooltip>
              {/if}
            </div>

            {#if onOpenChanges}
              <button
                type="button"
                onclick={onOpenChanges}
                class="shrink-0 rounded-md px-2 py-1 text-[0.8125rem] text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
              >
                Изменения
              </button>
            {/if}

            <div class="flex shrink-0 items-center gap-1.5">
              {#if activeShortRef}
                <Tooltip text={activeRef ?? ""} placement="bottom">
                  <span data-testid="file-viewer-ref-badge">
                    <Badge tone="accent">@ {activeShortRef}</Badge>
                  </span>
                </Tooltip>
              {/if}
              {#if root}
                <span data-testid="file-viewer-root-badge" class="hidden sm:inline font-mono text-[0.6875rem] text-text-muted">
                  {root.rootKind === "project"
                    ? (root.projectName ?? "project")
                    : root.rootKind === "host"
                      ? "host"
                      : "session"}
                </span>
              {/if}
              {#if showsTruncatedNotice}
                <Badge tone="warning">truncated</Badge>
              {/if}
              {#if stale}
                <span data-testid="file-viewer-stale-badge">
                  <Badge tone="warning">stale</Badge>
                </span>
              {/if}
            </div>
          </div>

          <div class="flex shrink-0 items-center gap-1">
            {#if canToggleMode}
              <div
                role="tablist"
                aria-label="Режим отображения"
                class="mr-1 inline-flex items-center rounded-md border border-border-subtle bg-bg-code p-0.5"
              >
                <Tooltip text="Предпросмотр" placement="bottom">
                  <button
                    type="button"
                    role="tab"
                    data-testid="file-viewer-mode-preview"
                    aria-label="Предпросмотр"
                    aria-selected={effectiveMode === "preview"}
                    onclick={() => setViewMode("preview")}
                    onkeydown={handleModeTabKeydown}
                    class="inline-flex h-6 w-7 items-center justify-center rounded-md transition-colors cursor-pointer [@media(pointer:coarse)]:h-10 [@media(pointer:coarse)]:w-10 {effectiveMode === 'preview'
                      ? 'bg-bg-elevated text-text-primary shadow-[inset_0_0_0_1px_rgba(240,236,224,0.1)]'
                      : 'text-text-muted hover:text-text-primary'}"
                  >
                    <Eye class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
                <Tooltip text="Исходный код" placement="bottom">
                  <button
                    type="button"
                    role="tab"
                    data-testid="file-viewer-mode-code"
                    aria-label="Исходный код"
                    aria-selected={effectiveMode === "code"}
                    onclick={() => setViewMode("code")}
                    onkeydown={handleModeTabKeydown}
                    class="inline-flex h-6 w-7 items-center justify-center rounded-md transition-colors cursor-pointer [@media(pointer:coarse)]:h-10 [@media(pointer:coarse)]:w-10 {effectiveMode === 'code'
                      ? 'bg-bg-elevated text-text-primary shadow-[inset_0_0_0_1px_rgba(240,236,224,0.1)]'
                      : 'text-text-muted hover:text-text-primary'}"
                  >
                    <Code class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>
            {/if}

            {#if canSearchInFile}
              <Tooltip text="Поиск в файле" placement="bottom">
                <button
                  type="button"
                  data-testid="file-viewer-search-btn"
                  aria-label="Поиск в файле"
                  aria-expanded={searchOpen}
                  onclick={() => (searchOpen ? closeInFileSearch() : void openInFileSearch())}
                  class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md transition-colors cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 {searchOpen
                    ? 'border border-border-default bg-bg-elevated text-text-primary'
                    : 'text-text-muted hover:bg-bg-hover hover:text-text-primary'}"
                >
                  <Search class="h-3.5 w-3.5" />
                </button>
              </Tooltip>
            {/if}

            {#if canDownload}
              <Tooltip text="Скачать файл" placement="bottom">
                <button
                  type="button"
                  data-testid="file-viewer-download-btn"
                  aria-label="Скачать файл"
                  disabled={downloading}
                  onclick={() => void handleDownload()}
                  class="inline-flex h-7 w-7 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-45 cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11"
                >
                  {#if downloading}
                    <LoaderCircle class="h-3.5 w-3.5 animate-spin" />
                  {:else}
                    <Download class="h-3.5 w-3.5" />
                  {/if}
                </button>
              </Tooltip>
            {/if}

            {#if canOpenInNewTab && previewUrl}
              <Tooltip text="Открыть в новой вкладке" placement="bottom">
                <a
                  href={previewUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  data-testid="file-viewer-new-tab-link"
                  aria-label="Открыть в новой вкладке"
                  class="inline-flex h-7 w-7 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11"
                >
                  <ExternalLink class="h-3.5 w-3.5" />
                </a>
              </Tooltip>
            {/if}

            {#if !ambiguousCandidates}
              <Tooltip text={isDesktopExpanded ? "Свернуть в панель" : "На весь экран"} placement="bottom">
                <button
                  bind:this={expandButtonEl}
                  type="button"
                  data-testid="file-viewer-expand-btn"
                  aria-label={isDesktopExpanded ? "Свернуть в панель" : "На весь экран"}
                  aria-pressed={isDesktopExpanded}
                  onclick={toggleExpanded}
                  class="inline-flex h-7 w-7 items-center justify-center rounded-md transition-colors cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 {isDesktopExpanded
                    ? 'bg-bg-elevated text-text-primary'
                    : 'text-text-muted hover:bg-bg-hover hover:text-text-primary'}"
                >
                  {#if isDesktopExpanded}
                    <Minimize2 class="h-3.5 w-3.5" />
                  {:else}
                    <Maximize2 class="h-3.5 w-3.5" />
                  {/if}
                </button>
              </Tooltip>
            {/if}

            <span class="mx-0.5 h-4 w-px bg-bg-active" aria-hidden="true"></span>

            {#if onRefresh && !ambiguousCandidates}
              <Tooltip text="Обновить файл" placement="bottom">
                <button
                  type="button"
                  data-testid="file-viewer-refresh-btn"
                  aria-label="Обновить файл"
                  disabled={loading}
                  onclick={handleRefresh}
                  class="inline-flex h-7 w-7 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-45 cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11"
                >
                  <RefreshCw class="h-3.5 w-3.5 {loading ? 'animate-spin' : ''}" />
                </button>
              </Tooltip>
            {/if}

            <Tooltip text="Закрыть" placement="bottom">
              <Dialog.Close
                bind:ref={closeButtonEl}
                class="inline-flex h-7 w-7 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11"
                aria-label="Close file viewer"
              >
                <X class="h-4 w-4" />
              </Dialog.Close>
            </Tooltip>
          </div>
        </div>
      {/if}

      <!-- In-file search bar (Code mode only) -->
      {#if searchOpen && canSearchInFile}
        <div
          data-testid="file-viewer-search-bar"
          class="flex flex-wrap items-center gap-2 border-b border-border-default bg-bg-field px-4 py-2 text-xs"
        >
          <div class="relative flex min-w-[10rem] flex-1 items-center gap-2">
            <Search class="h-3.5 w-3.5 shrink-0 text-text-muted" />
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
                class="w-full rounded-md border border-status-running-border bg-bg-code pl-2.5 pr-8 text-text-primary placeholder:text-text-faint focus:border-status-running-border focus:outline-none {isPhone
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
                  class="absolute right-1.5 inline-flex h-5 w-5 items-center justify-center rounded-sm text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  <X class="h-3.5 w-3.5" />
                </button>
              {/if}
            </div>
          </div>

          <span
            data-testid="file-viewer-search-count"
            class="text-xs text-text-muted tabular-nums"
          >
            {inFileMatches.length > 0 ? `${activeMatchIdx + 1} / ${inFileMatches.length}` : "0"}
          </span>

          <div class="flex items-center gap-0.5">
            <button
              type="button"
              aria-label="Предыдущее совпадение"
              disabled={inFileMatches.length === 0}
              onclick={() => stepMatch(-1)}
              class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-35 cursor-pointer {isPhone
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
              class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-35 cursor-pointer {isPhone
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
            class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        </div>
      {/if}

      {#if lineWarning && inCodeView}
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
              onclick={handleRefresh}
            >
              Обновить
            </Button>
          {/if}
        </div>
      {/if}

      <span class="sr-only" role="status" aria-live="polite">
        {#if pathCopyStatus === "copied"}
          Путь скопирован
        {/if}
      </span>

      {#if pathCopyError && canCopyPath}
        <div
          bind:this={copyPathErrorEl}
          role="alert"
          data-testid="file-viewer-copy-path-error"
          class="flex flex-wrap items-center justify-between gap-2 border-b border-status-danger/30 bg-status-danger-soft px-4 py-2 text-xs text-status-danger"
        >
          <div class="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
            <span>Не удалось скопировать путь в буфер обмена.</span>
            <code
              data-testid="file-viewer-copy-path-fallback"
              class="min-w-0 select-all rounded bg-bg-code/70 px-1.5 py-0.5 font-mono text-[0.75rem] text-text-primary [overflow-wrap:anywhere]"
            >{copyablePath}</code>
          </div>
          <div class="flex shrink-0 items-center gap-1">
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] px-2.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
              onclick={() => void handleCopyPath()}
            >
              Повторить
            </Button>
            <button
              type="button"
              aria-label="Скрыть ошибку копирования пути"
              onclick={dismissPathCopyError}
              class="inline-flex items-center justify-center rounded text-status-danger hover:bg-bg-hover cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-6 w-6 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            >
              <X class="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      {/if}

      {#if downloadError}
        <div
          role="alert"
          data-testid="file-viewer-download-error"
          class="flex items-center justify-between gap-2 border-b border-status-danger/30 bg-status-danger-soft px-4 py-2 text-xs text-status-danger"
        >
          <span>{downloadError}</span>
          <div class="flex shrink-0 items-center gap-1">
            <Button variant="ghost" size="xs" onclick={() => void handleDownload()}>
              Повторить
            </Button>
            <button
              type="button"
              aria-label="Скрыть ошибку"
              onclick={() => (downloadError = null)}
              class="inline-flex h-6 w-6 items-center justify-center rounded text-status-danger hover:bg-bg-hover cursor-pointer"
            >
              <X class="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      {/if}

      {#if showExternalAssetsNotice}
        <div
          role="status"
          data-testid="file-viewer-external-assets-notice"
          class="flex items-center justify-between gap-2 border-b border-status-warning/25 bg-status-warning-soft px-4 py-1.5 text-xs text-status-warning"
        >
          <span>Предпросмотр изолирован: внешние и относительные стили, скрипты и изображения не загружаются.</span>
          <div class="flex shrink-0 items-center gap-1">
            {#if canDownload}
              <Button variant="ghost" size="xs" onclick={() => void handleDownload()}>
                Скачать
              </Button>
            {/if}
            <button
              type="button"
              aria-label="Скрыть предупреждение"
              onclick={() => (externalNoticeDismissed = true)}
              class="inline-flex h-6 w-6 items-center justify-center rounded text-status-warning hover:bg-bg-hover cursor-pointer"
            >
              <X class="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      {/if}

      {#if showsTruncatedNotice && !loading && !error && file}
        <div
          role="status"
          data-testid="file-viewer-truncated-banner"
          class="flex items-center justify-between gap-2 border-b border-status-warning/25 bg-status-warning-soft px-4 py-1.5 text-xs text-status-warning"
        >
          <span>Показана часть файла ({formatViewerFileSize(file.sizeBytes)}). Скачайте файл, чтобы получить его целиком.</span>
          {#if canDownload}
            <Button variant="ghost" size="xs" onclick={() => void handleDownload()}>
              Скачать
            </Button>
          {/if}
        </div>
      {/if}

      <!-- Content body -->
      {#if ambiguousCandidates && ambiguousCandidates.length > 0}
        <div class="flex-1 overflow-auto bg-bg-field py-3 zavod-file-scroll">
          <div
            data-testid="file-viewer-ambiguous-picker"
            class="space-y-3 px-4 py-2 font-sans text-xs text-text-primary"
          >
            <p class="text-text-secondary">
              {#if ambiguousFallback}
                Относительный путь <code class="font-mono text-text-primary">{requestedPath}</code> соответствует нескольким разрешённым корням. Выберите нужный корень для чтения:
              {:else}
                Файл <code class="font-mono text-text-primary">{requestedPath}</code> найден в нескольких корнях. Выберите нужный:
              {/if}
            </p>
            <div class="space-y-2">
              {#each ambiguousCandidates as candidate (candidate.fullPath)}
                <button
                  type="button"
                  data-testid="file-viewer-candidate-btn"
                  onclick={() => onSelectAmbiguousCandidate?.(candidate)}
                  class="flex w-full items-center gap-2.5 rounded-xl bg-bg-elevated px-3.5 py-2.5 text-left transition-colors hover:bg-bg-elevated-hover cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : '[@media(pointer:coarse)]:min-h-[44px]'}"
                >
                  <FolderOpen class="h-4 w-4 shrink-0 text-status-running-text" />
                  <div class="min-w-0 flex-1">
                    <div class="flex items-center gap-1.5">
                      <span class="font-[550] text-text-primary">
                        {candidate.rootKind === "project"
                          ? candidate.projectName
                          : candidate.rootKind === "host"
                            ? "Файловая система"
                            : "Каталог сессии"}
                      </span>
                      <Badge tone="neutral" mono>{candidate.rootKind}</Badge>
                    </div>
                    <div class="truncate font-mono text-[0.6875rem] text-text-secondary">
                      {candidate.fullPath}{candidate.line ? `:${candidate.line}` : ""}
                    </div>
                  </div>
                </button>
              {/each}
            </div>
          </div>
        </div>
      {:else if loading}
        <div class="flex flex-1 items-center justify-center bg-bg-field py-10 font-sans text-[0.8125rem] text-text-secondary">
          Загружаем {displayPath.name || "файл"}…
        </div>
      {:else if error}
        <div class="flex-1 overflow-auto bg-bg-field py-4">
          <div class="mx-4 rounded-xl border border-status-danger/30 bg-status-danger-soft p-3.5 font-sans text-xs text-status-danger">
            {error}
          </div>
        </div>
      {:else if file && effectiveMode === "preview" && (previewKind === "html" || previewKind === "svg")}
        {#if file.sizeBytes === 0}
          <div
            data-testid="file-viewer-empty-state"
            class="flex flex-1 flex-col items-center justify-center gap-3 bg-bg-field px-6 text-center font-sans text-xs text-text-secondary"
          >
            <p>Файл <span class="font-mono text-text-primary">{displayPath.name}</span> пуст (0 Б).</p>
            <div class="flex items-center gap-2">
              <Button variant="ghost" size="xs" onclick={() => setViewMode("code")}>
                Открыть код
              </Button>
              {#if onRefresh}
                <Button variant="ghost" size="xs" onclick={handleRefresh}>
                  Обновить
                </Button>
              {/if}
            </div>
          </div>
        {:else if previewUrl}
          <div class="relative flex min-h-0 flex-1 flex-col bg-bg-canvas">
            {#if previewKind === "html"}
              <iframe
                data-testid="file-viewer-html-frame"
                title={displayPath.name}
                sandbox="allow-scripts allow-popups allow-popups-to-escape-sandbox"
                referrerpolicy="no-referrer"
                src={previewUrl}
                class="h-full w-full flex-1 border-0 bg-white"
              ></iframe>
            {:else}
              <iframe
                data-testid="file-viewer-svg-frame"
                title={displayPath.name}
                sandbox=""
                referrerpolicy="no-referrer"
                src={previewUrl}
                class="h-full w-full flex-1 border-0 bg-bg-panel"
              ></iframe>
            {/if}
          </div>
        {:else}
          <div class="flex flex-1 flex-col items-center justify-center gap-2 bg-bg-field px-6 text-center text-xs text-text-secondary">
            <p>Предпросмотр недоступен без контекста сессии.</p>
            <Button variant="ghost" size="xs" onclick={() => setViewMode("code")}>
              Открыть код
            </Button>
          </div>
        {/if}
      {:else if file && effectiveMode === "preview" && previewKind === "markdown"}
        {#if file.sizeBytes === 0}
          <div
            data-testid="file-viewer-empty-state"
            class="flex flex-1 flex-col items-center justify-center gap-3 bg-bg-field px-6 text-center font-sans text-xs text-text-secondary"
          >
            <p>Файл <span class="font-mono text-text-primary">{displayPath.name}</span> пуст (0 Б).</p>
            <Button variant="ghost" size="xs" onclick={() => setViewMode("code")}>
              Открыть код
            </Button>
          </div>
        {:else}
          <div
            data-testid="file-viewer-markdown-preview"
            class="flex-1 overflow-auto bg-bg-field px-6 py-6 sm:px-10 zavod-file-scroll"
          >
            <div class="mx-auto max-w-[46rem]">
              <MarkdownBody content={file.content ?? ""} {onOpenFileLink} />
            </div>
          </div>
        {/if}
      {:else if file && previewKind === "image"}
        <div
          data-testid="file-viewer-image-stage"
          class="relative flex min-h-0 flex-1 flex-col bg-bg-code"
        >
          {#if !previewUrl || imageError}
            <div class="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center text-xs text-text-secondary">
              <p>Не удалось загрузить изображение <span class="font-mono text-text-primary">{displayPath.name}</span>.</p>
              <div class="flex items-center gap-2">
                <Button variant="ghost" size="xs" onclick={handleRefresh}>Повторить</Button>
                {#if canDownload}
                  <Button variant="primary" size="xs" onclick={() => void handleDownload()}>
                    Скачать
                  </Button>
                {/if}
              </div>
            </div>
          {:else}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              onwheel={handleImageWheel}
              onpointerdown={handleImagePointerDown}
              onpointermove={handleImagePointerMove}
              onpointerup={handleImagePointerUp}
              onpointercancel={handleImagePointerUp}
              ondblclick={resetImageTransform}
              class="relative flex min-h-0 flex-1 select-none items-center justify-center overflow-hidden p-6 {imageDragging ? 'cursor-grabbing' : 'cursor-grab'}"
            >
              <img
                data-testid="file-viewer-image-preview"
                src={previewUrl}
                alt={displayPath.name}
                draggable="false"
                onerror={() => (imageError = true)}
                style="transform: translate({imagePanX}px, {imagePanY}px) scale({imageZoom}); transform-origin: center center;"
                class="max-h-full max-w-full rounded object-contain transition-transform duration-75 will-change-transform"
              />
            </div>

            <div class="flex shrink-0 items-center justify-center border-t border-border-subtle bg-bg-field px-4 py-2">
              <div
                role="group"
                aria-label="Масштаб изображения"
                class="inline-flex items-center gap-1 rounded-lg border border-border-default bg-bg-surface p-1"
              >
                <button
                  type="button"
                  data-testid="file-viewer-zoom-out"
                  aria-label="Уменьшить"
                  onclick={() => applyImageZoom(imageZoom / 1.25)}
                  class="inline-flex h-7 w-7 items-center justify-center rounded text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer [@media(pointer:coarse)]:h-10 [@media(pointer:coarse)]:w-10"
                >
                  <Minus class="h-3.5 w-3.5" />
                </button>
                <span
                  data-testid="file-viewer-zoom-value"
                  class="min-w-[3.25rem] text-center font-mono text-xs text-text-secondary tabular-nums"
                >
                  {Math.round(imageZoom * 100)}%
                </span>
                <button
                  type="button"
                  data-testid="file-viewer-zoom-in"
                  aria-label="Увеличить"
                  onclick={() => applyImageZoom(imageZoom * 1.25)}
                  class="inline-flex h-7 w-7 items-center justify-center rounded text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer [@media(pointer:coarse)]:h-10 [@media(pointer:coarse)]:w-10"
                >
                  <Plus class="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  data-testid="file-viewer-zoom-reset"
                  onclick={resetImageTransform}
                  class="rounded px-2 py-1 text-xs text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  Сбросить
                </button>
              </div>
            </div>
          {/if}
        </div>
      {:else if file?.binary}
        <div
          data-testid="file-viewer-binary-card"
          class="flex flex-1 items-center justify-center bg-bg-field px-6 py-10"
        >
          <div class="flex w-full max-w-[23rem] flex-col items-center gap-3 rounded-xl border border-border-default bg-bg-surface px-6 py-7 text-center font-sans">
            <div class="flex h-11 w-11 items-center justify-center rounded-lg border border-border-subtle bg-bg-elevated text-text-secondary">
              <FileIcon class="h-5 w-5" />
            </div>
            <div class="w-full font-mono text-sm font-semibold text-text-primary [overflow-wrap:anywhere]">
              {displayPath.name}
            </div>
            <div class="font-mono text-xs text-text-muted tabular-nums">
              {formatViewerFileSize(file.sizeBytes)}{#if root} · {root.rootKind === "project" ? (root.projectName ?? "project") : root.rootKind}{/if}
            </div>
            <p class="text-xs leading-relaxed text-text-muted">
              Двоичный файл не отображается как текст. Можно скачать его напрямую с узла.
            </p>
            {#if canDownload}
              <button
                type="button"
                data-testid="file-viewer-binary-download-btn"
                disabled={downloading}
                onclick={() => void handleDownload()}
                class="mt-1 inline-flex min-h-[38px] items-center justify-center gap-2 rounded-md bg-primary-bg px-4 text-[0.8125rem] font-semibold text-primary-fg transition-opacity hover:opacity-90 disabled:opacity-60 cursor-pointer"
              >
                {#if downloading}
                  <LoaderCircle class="h-4 w-4 animate-spin" />
                {:else}
                  <Download class="h-4 w-4" />
                {/if}
                <span>Скачать</span>
              </button>
            {/if}
          </div>
        </div>
      {:else if file}
        <!-- Code view -->
        <div
          bind:this={scrollEl}
          onscroll={() => {
            if (scrollEl && file && !loading) onScrollTopChange?.(scrollEl.scrollTop);
          }}
          class="flex-1 overflow-auto bg-bg-field py-3 font-mono text-[0.8125rem] leading-[1.3125rem] zavod-file-scroll"
        >
          <table class="w-full border-collapse">
            <tbody>
              {#each lines as line, idx (idx)}
                {@const lineNum = idx + 1}
                {@const isTarget = resolvedTargetLine === lineNum}
                <tr
                  data-line-number={lineNum}
                  data-testid={isTarget ? "file-viewer-target-line" : undefined}
                  class={isTarget ? "bg-diff-add-bg" : "hover:bg-bg-hover"}
                >
                  <td class="w-12 select-none pr-4 pl-3 text-right align-top text-xs text-text-muted opacity-75 tabular-nums">
                    {lineNum}
                  </td>
                  <td
                    class="pr-4 text-text-primary {isPhone
                      ? 'whitespace-pre-wrap break-words'
                      : 'whitespace-pre'}"
                  >{#each splitLineSegments(line, idx) as seg, sIdx (sIdx)}{#if seg.matchIdx !== null}<mark
                        data-testid={seg.matchIdx === activeMatchIdx
                          ? "file-viewer-active-match"
                          : "file-viewer-match"}
                        class="rounded-[2px] px-0.5 {seg.matchIdx === activeMatchIdx
                          ? 'bg-status-running font-medium text-primary-fg'
                          : 'bg-status-running-soft text-diff-add-text'}"
                      >{seg.text}</mark>{:else if seg.kind === "plain"}{seg.text}{:else}<span class={syntaxTokenColorClass(seg.kind)}>{seg.text}</span>{/if}{/each}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  :global(.zavod-file-viewer button:focus-visible),
  :global(.zavod-file-viewer a:focus-visible) {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .zavod-file-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
