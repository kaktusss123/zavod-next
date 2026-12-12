<script lang="ts">
  import ArrowLeft from "lucide-svelte/icons/arrow-left";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronLeft from "lucide-svelte/icons/chevron-left";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import ChevronsDownUp from "lucide-svelte/icons/chevrons-down-up";
  import ChevronsUpDown from "lucide-svelte/icons/chevrons-up-down";
  import File from "lucide-svelte/icons/file";
  import FileCode from "lucide-svelte/icons/file-code";
  import FileText from "lucide-svelte/icons/file-text";
  import Folder from "lucide-svelte/icons/folder";
  import History from "lucide-svelte/icons/history";
  import List from "lucide-svelte/icons/list";
  import ListTree from "lucide-svelte/icons/list-tree";
  import LoaderCircle from "lucide-svelte/icons/loader-circle";
  import PanelLeft from "lucide-svelte/icons/panel-left";
  import PanelLeftClose from "lucide-svelte/icons/panel-left-close";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
  import WrapText from "lucide-svelte/icons/wrap-text";
  import X from "lucide-svelte/icons/x";
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import {
    formatShortRef,
    matchesDiffPathFilter,
    projectRootKey,
    summarizeDiffFiles,
    type DiffCommit,
    type DiffMode,
    type FileLineTarget,
  } from "../../lib/diffFiles.js";
  import {
    isDisabledControl,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    buildProjectRootIdentity,
    diffFileKey,
    type ChangesScope,
    type FileRootIdentity,
    type InspectorStore,
  } from "../../stores/inspector.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ChangesDiffPatch from "./ChangesDiffPatch.svelte";

  type DiffFile = Schemas["DiffFile"];

  export interface OpenDiffFileRequest {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly fileKey: string;
    readonly requestedPath: string;
    readonly ref?: string;
    readonly filePath: string;
    readonly root: FileRootIdentity;
    readonly targetLine: FileLineTarget | null;
    readonly triggerEl: HTMLElement | null;
  }

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    active?: boolean;
    overlayMode?: boolean;
    suppressEscape?: boolean;
    onOpenFile?: (request: OpenDiffFileRequest) => void;
    onClose?: () => void;
  }

  let {
    session,
    inspector,
    active = true,
    overlayMode = false,
    suppressEscape = false,
    onOpenFile,
    onClose,
  }: Props = $props();

  const uid = $props.id();
  const treeRegionId = `${uid}-changes-tree`;

  let rootEl = $state<HTMLDivElement | null>(null);
  let treeReopenBtnEl = $state<HTMLButtonElement | null>(null);
  let treeCollapseBtnEl = $state<HTMLButtonElement | null>(null);
  let pathFilterInputEl = $state<HTMLInputElement | null>(null);
  let listScrollEl = $state<HTMLDivElement | null>(null);
  let filterSelectEl = $state<HTMLSelectElement | null>(null);
  let refreshButtonEl = $state<HTMLButtonElement | null>(null);
  let selectedFileKey = $state<string | null>(null);
  let collapsedDirs = $state<Record<string, boolean>>({});
  let explicitListInOverlay = $state(false);
  let containerWidth = $state(0);
  let desktopTreeOpen = $state(true);
  let narrowTreeOpen = $state(false);
  let wrapLines = $state(false);

  let isNarrow = $derived(containerWidth > 0 && containerWidth < 700);

  let changesState = $derived(
    inspector.changes.getSessionState(session.activeNodeId, session.activeSessionId),
  );
  let projectFilter = $derived(
    inspector.changes.getEffectiveProjectFilter(
      session.activeNodeId,
      session.activeSessionId,
    ),
  );
  let pathFilter = $derived(
    inspector.changes.getPathFilter(session.activeNodeId, session.activeSessionId),
  );
  let storeViewMode = $derived(
    inspector.changes.getViewMode(session.activeNodeId, session.activeSessionId),
  );
  let diffMode = $derived<DiffMode>(
    inspector.changes.getDiffMode(session.activeNodeId, session.activeSessionId),
  );
  let selectedCommit = $derived(
    inspector.changes.getSelectedCommit(session.activeNodeId, session.activeSessionId),
  );
  let userChoseDiffMode = $derived(
    inspector.changes.hasUserChosenDiffMode(
      session.activeNodeId,
      session.activeSessionId,
    ),
  );
  let autoSwitchedKey = $state<string | null>(null);
  const autoSwitchedRevision = $derived(
    inspector.changes.getAutoSwitchedRevision(
      session.activeNodeId,
      session.activeSessionId,
    ),
  );
  let navViewMode = $derived<"tree" | "list">(
    storeViewMode === "tree"
      ? "tree"
      : overlayMode && !explicitListInOverlay
        ? "tree"
        : "list",
  );
  let expandedPaths = $derived(changesState.expandedPaths);

  let activeNodeEpoch = $derived(
    session.activeNodeId && session.activeSessionId
      ? (session.getCursor(session.activeNodeId, session.activeSessionId)?.nodeEpoch ?? null)
      : null,
  );

  let linkedWorktrees = $derived(
    inspector.getLinkedWorktrees(session.activeNodeId, session.activeSessionId),
  );

  let filteredProjects = $derived(
    session.projects.filter(
      (project) =>
        !projectFilter ||
        project.name === projectFilter ||
        linkedWorktrees.some(
          (wt) => wt.name === projectFilter && wt.parentName === project.name,
        ),
    ),
  );
  let hasGitProject = $derived(
    filteredProjects.some((project) => project.kind === "repo" || project.kind === "worktree"),
  );

  // Cursor offsets depend on the exact attached project bindings included in the diff.
  let diffProjects = $derived(
    JSON.stringify(
      filteredProjects.map(({ bindingId, name, canonicalPath, kind, addedAt }) => [
        bindingId ?? "",
        name,
        canonicalPath,
        kind,
        addedAt,
      ]),
    ),
  );
  let diffScopeKey = $derived(
    diffMode === "working"
      ? JSON.stringify([
          session.activeNodeId ?? "",
          session.activeSessionId ?? "",
          projectFilter,
          diffProjects,
        ])
      : JSON.stringify([
          session.activeNodeId ?? "",
          session.activeSessionId ?? "",
          projectFilter,
          diffProjects,
          diffMode,
          diffMode === "commit" ? selectedCommit : "",
        ]),
  );
  let diffScope = $derived<ChangesScope | null>(
    session.activeNodeId && session.activeSessionId
      ? {
          nodeId: session.activeNodeId,
          sessionId: session.activeSessionId,
          openGeneration: session.openGeneration,
          nodeEpoch: activeNodeEpoch,
          scopeKey: diffScopeKey,
          project: projectFilter,
          mode: diffMode,
          ...(diffMode === "commit" && selectedCommit
            ? { commit: selectedCommit }
            : {}),
          revision: session.workspaceRevision,
        }
      : null,
  );
  let diffView = $derived(inspector.changes.getView(diffScope));
  let currentDiff = $derived(diffView.data);
  let files = $derived(currentDiff?.files ?? []);
  let branchMetaScopeId = $derived(
    JSON.stringify([
      session.activeNodeId ?? "",
      session.activeSessionId ?? "",
      projectFilter,
      session.openGeneration,
    ]),
  );
  let lastBranchMeta = $state<{
    readonly scopeId: string;
    readonly baseRef: string;
    readonly aheadCount: number;
    readonly commits: readonly DiffCommit[];
  } | null>(null);
  $effect(() => {
    const scopeId = branchMetaScopeId;
    const diff = currentDiff;
    untrack(() => {
      if (lastBranchMeta && lastBranchMeta.scopeId !== scopeId) {
        lastBranchMeta = null;
      }
      if (!diff) return;
      const commits = diff.commits ?? [];
      const aheadCount = diff.aheadCount ?? commits.length;
      const baseRef = diff.baseRef ?? "";
      lastBranchMeta = { scopeId, baseRef, aheadCount, commits };
    });
  });
  let retainedBranchMeta = $derived(
    lastBranchMeta && lastBranchMeta.scopeId === branchMetaScopeId
      ? lastBranchMeta
      : null,
  );
  let branchCommits = $derived(
    currentDiff ? (currentDiff.commits ?? []) : (retainedBranchMeta?.commits ?? []),
  );
  let branchAheadCount = $derived(
    currentDiff
      ? (currentDiff.aheadCount ?? currentDiff.commits?.length ?? 0)
      : (retainedBranchMeta?.aheadCount ?? 0),
  );
  let branchBaseRef = $derived(
    currentDiff ? (currentDiff.baseRef ?? "") : (retainedBranchMeta?.baseRef ?? ""),
  );
  let selectedCommitMissing = $derived(
    diffMode === "commit" &&
      Boolean(selectedCommit) &&
      !branchCommits.some((c) => c.sha === selectedCommit),
  );
  let selectedCommitIndex = $derived(
    diffMode === "commit" && selectedCommit
      ? branchCommits.findIndex((c) => c.sha === selectedCommit)
      : -1,
  );
  let canStepPrevCommit = $derived(
    branchCommits.length > 0 &&
      (diffMode === "commits" ||
        (selectedCommitIndex >= 0 && selectedCommitIndex < branchCommits.length - 1)),
  );
  let canStepNextCommit = $derived(
    diffMode === "commit" && selectedCommitIndex > 0,
  );
  let showProjectFilter = $derived(
    session.projects.length + linkedWorktrees.length > 1 || Boolean(projectFilter),
  );
  let loadingLabel = $derived.by(() => {
    if (diffMode === "commit" && selectedCommit) {
      return `Загрузка коммита ${formatShortRef(selectedCommit)}…`;
    }
    if (diffMode === "commits") {
      return "Загрузка коммитов ветки…";
    }
    if (diffMode === "branch") {
      return "Загрузка изменений ветки…";
    }
    return "Загрузка изменений…";
  });
  let treeVisible = $derived(
    isNarrow
      ? files.length > 0 && narrowTreeOpen
      : desktopTreeOpen && (files.length > 0 || diffView.loading),
  );
  let visibleFiles = $derived(
    pathFilter.trim()
      ? files.filter((file) => matchesDiffPathFilter(file, pathFilter))
      : files,
  );
  let summaryCounts = $derived(summarizeDiffFiles(visibleFiles));
  let effectiveSelectedFileKey = $derived.by(() => {
    if (visibleFiles.length === 0) return null;
    if (
      selectedFileKey &&
      visibleFiles.some((file) => fileKeyFor(file) === selectedFileKey)
    ) {
      return selectedFileKey;
    }
    return fileKeyFor(visibleFiles[0]!);
  });
  let hasExpandedVisible = $derived(
    visibleFiles.some((file) => Boolean(expandedPaths[fileKeyFor(file)])),
  );

  let aggregateLineStats = $derived.by(() => {
    const sideMaskByPath: Record<string, number> = Object.create(null);
    let additions = 0;
    let deletions = 0;
    let hasCombinedSides = false;
    for (const file of visibleFiles) {
      const pKey = `${file.projectName}\u0000${file.path}`;
      const nextMask = (sideMaskByPath[pKey] ?? 0) | (file.staged ? 1 : 2);
      sideMaskByPath[pKey] = nextMask;
      if (nextMask === 3) {
        hasCombinedSides = true;
      }
      additions += file.additions;
      deletions += file.deletions;
    }
    return {
      additions,
      deletions,
      canShowLineTotals: !hasCombinedSides && (additions > 0 || deletions > 0),
    };
  });

  let workspaceState = $derived(
    inspector.getWorkspaceState(session.activeNodeId, session.activeSessionId),
  );
  let headerProjectName = $derived.by(() => {
    if (showProjectFilter) return null;
    if (filteredProjects.length === 1) return filteredProjects[0]!.name;
    return null;
  });
  let headerBranch = $derived(
    headerProjectName
      ? (workspaceState.projectBranches?.[headerProjectName] ?? null)
      : null,
  );
  let headerTitle = $derived(headerProjectName ?? "Изменения");

  function formatRussianFileCount(count: number): string {
    const mod100 = Math.abs(count) % 100;
    const mod10 = mod100 % 10;
    if (mod100 >= 11 && mod100 <= 19) return `${count} файлов`;
    if (mod10 === 1) return `${count} файл`;
    if (mod10 >= 2 && mod10 <= 4) return `${count} файла`;
    return `${count} файлов`;
  }

  function splitPathParts(path: string): { dir: string; name: string } {
    const idx = path.lastIndexOf("/");
    if (idx < 0) return { dir: "", name: path };
    return { dir: path.slice(0, idx + 1), name: path.slice(idx + 1) };
  }

  function fileTypeIcon(filePath: string): {
    readonly kind: "code" | "text" | "file";
    readonly colorClass: string;
  } {
    const dot = filePath.lastIndexOf(".");
    const ext = dot >= 0 ? filePath.slice(dot).toLowerCase() : "";
    switch (ext) {
      case ".ts":
      case ".tsx":
      case ".mts":
      case ".cts":
        return { kind: "code", colorClass: "text-[#5ea6d8]" };
      case ".js":
      case ".jsx":
      case ".mjs":
      case ".cjs":
        return { kind: "code", colorClass: "text-[#e5c07b]" };
      case ".vue":
        return { kind: "code", colorClass: "text-[#4fd69c]" };
      case ".svelte":
        return { kind: "code", colorClass: "text-[#f08c55]" };
      case ".go":
      case ".py":
      case ".rs":
      case ".sh":
        return { kind: "code", colorClass: "text-[#73b7ff]" };
      case ".css":
      case ".html":
      case ".json":
      case ".yaml":
      case ".yml":
        return { kind: "code", colorClass: "text-[#b4b2aa]" };
      case ".md":
      case ".txt":
      case ".log":
        return { kind: "text", colorClass: "text-[#9c9b95]" };
      default:
        return { kind: "file", colorClass: "text-[#9c9b95]" };
    }
  }

  interface NavTreeRow {
    readonly kind: "dir" | "file";
    readonly key: string;
    readonly label: string;
    readonly depth: number;
    readonly file?: DiffFile;
  }

  interface MutableDirNode {
    name: string;
    fullPath: string;
    dirs: Map<string, MutableDirNode>;
    files: DiffFile[];
  }

  let navTreeRows = $derived.by<readonly NavTreeRow[]>(() => {
    if (navViewMode !== "tree" || visibleFiles.length === 0) return [];
    const multiProject =
      new Set(visibleFiles.map((file) => file.projectName)).size > 1;
    const root: MutableDirNode = {
      name: "",
      fullPath: "",
      dirs: new Map(),
      files: [],
    };

    for (const file of visibleFiles) {
      const rawSegments = multiProject
        ? [file.projectName, ...file.path.split("/")]
        : file.path.split("/");
      let cursor = root;
      for (let i = 0; i < rawSegments.length - 1; i++) {
        const seg = rawSegments[i]!;
        let child = cursor.dirs.get(seg);
        if (!child) {
          child = {
            name: seg,
            fullPath: cursor.fullPath ? `${cursor.fullPath}/${seg}` : seg,
            dirs: new Map(),
            files: [],
          };
          cursor.dirs.set(seg, child);
        }
        cursor = child;
      }
      cursor.files.push(file);
    }

    const rows: NavTreeRow[] = [];
    const walk = (node: MutableDirNode, depth: number) => {
      for (const dir of node.dirs.values()) {
        // Compress single-child folder chains (e.g. components/composer) like changes.png.
        let label = dir.name;
        let current = dir;
        while (current.files.length === 0 && current.dirs.size === 1) {
          const onlyChild = current.dirs.values().next().value!;
          label = `${label}/${onlyChild.name}`;
          current = onlyChild;
        }
        const dirKey = current.fullPath;
        rows.push({ kind: "dir", key: dirKey, label, depth });
        if (!collapsedDirs[dirKey]) {
          walk(current, depth + 1);
        }
      }
      for (const file of node.files) {
        const { name } = splitPathParts(file.path);
        rows.push({
          kind: "file",
          key: fileKeyFor(file),
          label: name,
          depth,
          file,
        });
      }
    };
    walk(root, 0);
    return rows;
  });

  function fileKeyFor(file: DiffFile): string {
    const project = session.projects.find((p) => p.name === file.projectName);
    return diffFileKey(file, projectRootKey(project));
  }

  // Background refresh (pending_refresh / refreshing without error or cursor shift)
  // stays inline in the fixed header so the file tree and diff cards never jump under the cursor.
  let backgroundSyncStatus = $derived.by(() => {
    if (!diffView.stale || diffView.error || diffView.cursorShifted) return null;
    const reason = diffView.staleReason;
    if (reason !== "pending_refresh" && reason !== "refreshing") return null;
    return {
      staleReason: reason,
      label: "Обновляется…",
    };
  });

  let statusBanner = $derived.by(() => {
    if (diffView.stale) {
      if (backgroundSyncStatus) return null;
      const reason = diffView.staleReason;
      return {
        testId: "changes-stale-banner",
        role: "status" as const,
        tone: diffView.error ? ("danger" as const) : ("warning" as const),
        staleReason: reason ?? undefined,
        cursorShifted: diffView.cursorShifted ? "true" : undefined,
        headline:
          reason === "refresh_failed"
            ? "Показан прошлый diff — не удалось обновить."
            : "Показан прошлый diff — требуется обновление.",
        detail: diffView.error,
        actionLabel: diffView.cursorShifted
          ? "Загрузить сначала"
          : reason === "refresh_failed"
            ? "Повторить"
            : "Обновить",
      };
    }
    if (!diffView.error) return null;
    return {
      testId: "changes-error-banner",
      role: "alert" as const,
      tone: diffView.cursorShifted ? ("warning" as const) : ("danger" as const),
      staleReason: undefined,
      cursorShifted: diffView.cursorShifted ? "true" : undefined,
      headline: diffView.error,
      detail: null,
      actionLabel: diffView.cursorShifted ? "Загрузить сначала" : "Повторить",
    };
  });

  let lastScopeKey: string | null = null;
  let lastOpenGeneration = -1;
  let wasActive = false;
  let lastRevision = -1;
  let lastAutoExpandedScopeKey: string | null = null;
  let restoredScrollTarget: string | null = null;
  let restoringScroll = false;
  let focusedFileKey: string | null = null;
  let focusedFilePath: string | null = null;

  $effect(() => {
    const el = rootEl;
    if (!el) return;
    const measure = (width?: number): void => {
      const next =
        typeof width === "number" && Number.isFinite(width) && width > 0
          ? width
          : el.clientWidth || Math.round(el.getBoundingClientRect().width);
      if (next > 0) {
        containerWidth = next;
      }
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver((entries) => {
      const entry = entries[0];
      measure(entry?.contentRect?.width);
    });
    ro.observe(el);
    return () => ro.disconnect();
  });

  const EXTERNAL_MODAL_SELECTOR =
    '[role="dialog"], [role="alertdialog"], dialog[open]:not([aria-modal="false"]), [data-testid="command-palette"]';
  const LOWER_DRAWER_SELECTOR =
    '[data-testid="details-sheet"], [data-testid="right-drawer"], [data-testid="left-drawer"]';

  function isIgnoredExternalDialog(dialog: Element, root: HTMLElement | null): boolean {
    if (root && (dialog.contains(root) || root.contains(dialog))) {
      return true;
    }
    if (dialog.matches(LOWER_DRAWER_SELECTOR)) {
      return true;
    }
    if (
      dialog instanceof HTMLElement &&
      (dialog.hidden ||
        dialog.inert ||
        dialog.hasAttribute("inert") ||
        dialog.getAttribute("aria-hidden") === "true")
    ) {
      return true;
    }
    return false;
  }

  function hasHigherExternalModal(
    root: HTMLElement | null,
    target: EventTarget | null,
  ): boolean {
    if (suppressEscape) return true;
    const targetEl = target instanceof Element ? target : document.activeElement;
    if (targetEl && (!root || !root.contains(targetEl))) {
      const targetDialog = targetEl.closest(EXTERNAL_MODAL_SELECTOR);
      if (targetDialog && !isIgnoredExternalDialog(targetDialog, root)) {
        return true;
      }
    }
    const openDialogs = document.querySelectorAll(EXTERNAL_MODAL_SELECTOR);
    for (const dialog of openDialogs) {
      if (isIgnoredExternalDialog(dialog, root)) {
        continue;
      }
      return true;
    }
    return false;
  }

  $effect(() => {
    if (!isNarrow || files.length === 0) {
      narrowTreeOpen = false;
    }
  });

  // Intercept Escape in capture phase while narrow overlay tree is visible so only the tree closes,
  // while never hijacking Escape from higher modals/dialogs outside this panel.
  $effect(() => {
    if (
      !active ||
      !isNarrow ||
      !narrowTreeOpen ||
      !treeVisible ||
      typeof window === "undefined"
    ) {
      return;
    }
    const onEscape = (event: KeyboardEvent): void => {
      if (event.isComposing || event.keyCode === 229) return;
      if (event.key !== "Escape") return;
      if (!active || !isNarrow || !narrowTreeOpen || files.length === 0) return;
      if (hasHigherExternalModal(rootEl, event.target)) return;
      event.preventDefault();
      event.stopPropagation();
      closeNarrowTree(true);
    };
    window.addEventListener("keydown", onEscape, true);
    return () => {
      window.removeEventListener("keydown", onEscape, true);
    };
  });

  $effect(() => {
    inspector.changes.reconcileProjectFilter(
      session.activeNodeId,
      session.activeSessionId,
    );
  });

  // When opening Changes on a clean working tree whose branch has commits ahead of base,
  // switch once to "commits" unless the user already picked a mode explicitly.
  // If workspaceRevision later advances while still auto-switched, return to "working"
  // so fresh uncommitted edits become visible immediately.
  $effect(() => {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    const revision = session.workspaceRevision;
    if (!active || !nodeId || !sessionId || userChoseDiffMode) {
      return;
    }
    if (
      diffMode === "commits" &&
      autoSwitchedRevision !== null &&
      revision !== autoSwitchedRevision
    ) {
      untrack(() => {
        inspector.changes.setAutoSwitchedRevision(nodeId, sessionId, null);
        inspector.changes.setDiffMode(nodeId, sessionId, "working", {
          userInitiated: false,
        });
      });
      return;
    }
    if (
      diffMode !== "working" ||
      !currentDiff ||
      diffView.loading ||
      diffView.error ||
      files.length > 0 ||
      branchAheadCount <= 0
    ) {
      return;
    }
    const key = `${nodeId}\u0000${sessionId}\u0000${projectFilter}\u0000${session.openGeneration}`;
    if (autoSwitchedKey === key) return;
    autoSwitchedKey = key;
    untrack(() => {
      inspector.changes.setAutoSwitchedRevision(nodeId, sessionId, revision);
      inspector.changes.setDiffMode(nodeId, sessionId, "commits", {
        userInitiated: false,
      });
    });
  });

  $effect(() => {
    const scope = diffScope;
    const scopeKey = diffScopeKey;
    const openGeneration = scope?.openGeneration ?? -1;
    const isActive = active;
    const revision = session.workspaceRevision;

    if (!isActive) {
      wasActive = false;
      restoredScrollTarget = null;
      untrack(() => inspector.changes.cancelPendingRefresh());
      return;
    }

    const scopeChanged = scopeKey !== lastScopeKey;
    const generationChanged = openGeneration !== lastOpenGeneration;
    const becameActive = !wasActive;
    const revisionChanged = revision !== lastRevision;

    lastScopeKey = scopeKey;
    lastOpenGeneration = openGeneration;
    wasActive = true;
    lastRevision = revision;

    if (scopeChanged || generationChanged) {
      focusedFileKey = null;
      focusedFilePath = null;
      selectedFileKey = null;
    }

    if (!scope) return;

    untrack(() => {
      if (scopeChanged || generationChanged || becameActive) {
        inspector.changes.activate(scope);
      } else if (revisionChanged) {
        inspector.changes.onRevisionChange(scope);
      }
    });
  });

  // In overlay mode, auto-expand small non-binary/non-truncated patches once per scope
  // so continuous diffs are immediately readable (large/binary patches remain collapsed).
  $effect(() => {
    if (!overlayMode || !active) return;
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    const scopeKey = diffScopeKey;
    if (!nodeId || !sessionId || files.length === 0) return;
    if (lastAutoExpandedScopeKey === scopeKey) return;
    lastAutoExpandedScopeKey = scopeKey;

    if (files.length > 20) return;
    const existingExpanded = untrack(() => Object.keys(expandedPaths).length);
    if (existingExpanded > 0) return;

    const smallKeys = files
      .filter(
        (file) =>
          !file.binary &&
          !file.truncated &&
          (!file.patch || file.patch.split("\n").length <= 80),
      )
      .map((file) => fileKeyFor(file));

    if (smallKeys.length > 0) {
      untrack(() => {
        inspector.changes.expandAllPaths(nodeId, sessionId, smallKeys);
      });
    }
  });

  // Restore saved scroll position once per mount/activation/generation/scope when content is ready.
  $effect(() => {
    const el = listScrollEl;
    const scopeKey = diffScopeKey;
    const scrollTarget = `${session.openGeneration}:${scopeKey}`;
    const isActive = active;
    const hasContent = files.length > 0 || !diffView.loading;
    if (!el || !isActive || !hasContent || restoredScrollTarget === scrollTarget) return;

    restoredScrollTarget = scrollTarget;
    const saved = untrack(() =>
      inspector.changes.getScrollTop(
        session.activeNodeId,
        session.activeSessionId,
        scopeKey,
      ),
    );
    restoringScroll = true;
    el.scrollTop = saved;
    void tick().then(() => {
      if (listScrollEl === el && active && restoredScrollTarget === scrollTarget) {
        el.scrollTop = saved;
      }
      restoringScroll = false;
    });
  });

  // Recover focus to the panel parent control with an explicit notice if the focused file disappears.
  $effect(() => {
    const currentFiles = visibleFiles;
    const prevKey = focusedFileKey;
    const prevPath = focusedFilePath;
    const capturedScopeKey = diffScopeKey;
    const capturedGeneration = session.openGeneration;
    if (!prevKey || !active) return;
    if (currentFiles.some((file) => fileKeyFor(file) === prevKey)) return;

    focusedFileKey = null;
    focusedFilePath = null;

    void tick().then(() => {
      if (
        !active ||
        inspector.viewer.open ||
        diffScopeKey !== capturedScopeKey ||
        session.openGeneration !== capturedGeneration ||
        isUsableFocusTarget(document.activeElement)
      ) {
        return;
      }
      inspector.changes.setNotice(
        prevPath
          ? `Файл ${prevPath} больше не в списке изменений.`
          : "Ранее выбранный файл больше не в списке изменений.",
      );
      const fallback =
        filterSelectEl ??
        (refreshButtonEl && !isDisabledControl(refreshButtonEl)
          ? refreshButtonEl
          : null);
      restoreFocusWithoutTooltip(fallback);
    });
  });

  function refreshDiff(): void {
    const scope = diffScope;
    if (!scope || diffView.loadingCurrentRevision) return;
    inspector.changes.setNotice(null);
    void inspector.changes.refresh(scope);
  }

  function loadMoreDiff(): void {
    const scope = diffScope;
    if (!scope) return;
    void inspector.changes.loadMore(scope);
  }

  function toggleExpanded(file: DiffFile): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.toggleExpandedPath(nodeId, sessionId, fileKeyFor(file));
  }

  function expandAllVisible(): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    const keys = visibleFiles
      .filter((f) => !f.binary && !f.truncated)
      .map((f) => fileKeyFor(f));
    inspector.changes.expandAllPaths(nodeId, sessionId, keys);
  }

  function collapseAll(): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.collapseAllPaths(nodeId, sessionId);
  }

  function handleProjectFilterChange(event: Event): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    restoredScrollTarget = null;
    if (diffMode === "commit") {
      inspector.changes.setDiffMode(nodeId, sessionId, "commits", {
        userInitiated: true,
      });
    }
    inspector.changes.setProjectFilter(
      nodeId,
      sessionId,
      (event.currentTarget as HTMLSelectElement).value,
    );
  }

  function selectDiffMode(mode: DiffMode): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    restoredScrollTarget = null;
    inspector.changes.setNotice(null);
    inspector.changes.setDiffMode(nodeId, sessionId, mode, {
      userInitiated: true,
    });
  }

  function handleCommitSelectChange(event: Event): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    const sha = (event.currentTarget as HTMLSelectElement).value.trim();
    restoredScrollTarget = null;
    inspector.changes.setNotice(null);
    if (!sha) {
      inspector.changes.setDiffMode(nodeId, sessionId, "commits", {
        userInitiated: true,
      });
      return;
    }
    inspector.changes.setDiffMode(nodeId, sessionId, "commit", {
      commit: sha,
      userInitiated: true,
    });
  }

  function stepCommit(direction: "prev" | "next"): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId || branchCommits.length === 0) return;
    let targetIdx = -1;
    if (direction === "prev") {
      targetIdx = diffMode === "commits" ? 0 : selectedCommitIndex + 1;
    } else if (diffMode === "commit" && selectedCommitIndex > 0) {
      targetIdx = selectedCommitIndex - 1;
    }
    const target = branchCommits[targetIdx];
    if (!target) return;
    restoredScrollTarget = null;
    inspector.changes.setNotice(null);
    inspector.changes.setDiffMode(nodeId, sessionId, "commit", {
      commit: target.sha,
      userInitiated: true,
    });
  }

  function handlePathFilterInput(event: Event): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.setPathFilter(
      nodeId,
      sessionId,
      (event.currentTarget as HTMLInputElement).value,
    );
  }

  function clearPathFilter(): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.setPathFilter(nodeId, sessionId, "");
    void tick().then(() => {
      if (pathFilterInputEl && pathFilterInputEl.isConnected) {
        pathFilterInputEl.focus();
        return;
      }
      if (treeReopenBtnEl && treeReopenBtnEl.isConnected) {
        treeReopenBtnEl.focus();
        return;
      }
      const firstCardBtn = listScrollEl?.querySelector<HTMLButtonElement>(
        'button[data-testid="changes-card-toggle-btn"]',
      );
      if (firstCardBtn && firstCardBtn.isConnected) {
        firstCardBtn.focus();
        return;
      }
      if (refreshButtonEl && refreshButtonEl.isConnected && !isDisabledControl(refreshButtonEl)) {
        refreshButtonEl.focus();
      }
    });
  }

  function setNavMode(mode: "tree" | "list"): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    explicitListInOverlay = mode === "list";
    if (!nodeId || !sessionId) return;
    inspector.changes.setViewMode(nodeId, sessionId, mode);
  }

  function toggleDir(dirKey: string): void {
    collapsedDirs = { ...collapsedDirs, [dirKey]: !collapsedDirs[dirKey] };
  }

  function toggleTree(): void {
    if (isNarrow) {
      if (narrowTreeOpen) {
        closeNarrowTree(true);
      } else {
        narrowTreeOpen = true;
      }
      return;
    }
    if (desktopTreeOpen) {
      desktopTreeOpen = false;
      void tick().then(() => {
        restoreFocusWithoutTooltip(treeReopenBtnEl);
      });
    } else {
      desktopTreeOpen = true;
      void tick().then(() => {
        restoreFocusWithoutTooltip(treeCollapseBtnEl);
      });
    }
  }

  function closeNarrowTree(restoreFocus = false): void {
    if (!narrowTreeOpen) return;
    narrowTreeOpen = false;
    if (restoreFocus) {
      void tick().then(() => {
        restoreFocusWithoutTooltip(treeReopenBtnEl);
      });
    }
  }

  function selectNavFile(file: DiffFile): void {
    const key = fileKeyFor(file);
    selectedFileKey = key;
    if (isNarrow && narrowTreeOpen) {
      closeNarrowTree(false);
    }
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (nodeId && sessionId && !expandedPaths[key]) {
      inspector.changes.toggleExpandedPath(nodeId, sessionId, key);
    }
    void tick().then(() => {
      const card = listScrollEl?.querySelector<HTMLElement>(
        `[data-diff-card-key="${CSS.escape(key)}"]`,
      );
      card?.scrollIntoView?.({ block: "nearest", behavior: "smooth" });
    });
  }

  function handleListScroll(): void {
    if (
      !listScrollEl ||
      restoringScroll ||
      !session.activeNodeId ||
      !session.activeSessionId
    ) {
      return;
    }
    inspector.changes.setScrollTop(
      session.activeNodeId,
      session.activeSessionId,
      diffScopeKey,
      listScrollEl.scrollTop,
    );
  }

  function handleFileRowFocus(file: DiffFile): void {
    focusedFileKey = fileKeyFor(file);
    focusedFilePath = file.path;
  }

  function resolveProjectTargetForFile(file: DiffFile): {
    readonly project: (typeof session.projects)[number];
    readonly baseDir: string;
  } | null {
    const directProject = session.projects.find((p) => p.name === file.projectName);
    const linkedWt = directProject
      ? null
      : linkedWorktrees.find((wt) => wt.name === file.projectName) ?? null;
    const parentProject = linkedWt
      ? session.projects.find(
          (p) =>
            p.kind === "repo" &&
            p.name === linkedWt.parentName &&
            (!linkedWt.parentBindingId || !p.bindingId || p.bindingId === linkedWt.parentBindingId) &&
            p.canonicalPath === linkedWt.parentCanonicalPath,
        )
      : null;
    const project = directProject ?? parentProject;
    if (!project) return null;
    return {
      project,
      baseDir: linkedWt ? linkedWt.path : project.canonicalPath,
    };
  }

  async function loadContextLines(
    file: DiffFile,
    options: { readonly useOldVersion: boolean; readonly ref?: string },
  ): Promise<{ readonly lines: readonly string[]; readonly truncated: boolean } | null> {
    const resolved = resolveProjectTargetForFile(file);
    if (!resolved) return null;
    const relPath = options.useOldVersion ? file.oldPath || file.path : file.path;
    const reqPath = `${resolved.baseDir.replace(/\/+$/, "")}/${relPath}`;
    const fc = await session.readSessionFile(reqPath, options.ref);
    if (!fc || fc.binary || fc.content === undefined) return null;
    if (fc.content === "") {
      return { lines: [], truncated: Boolean(fc.truncated) };
    }
    const lines = fc.content.split("\n");
    if (fc.content.endsWith("\n") && lines.length > 0 && lines[lines.length - 1] === "") {
      lines.pop();
    }
    return { lines, truncated: Boolean(fc.truncated) };
  }

  function openFile(
    file: DiffFile,
    triggerEl: HTMLElement | null,
    targetLine: FileLineTarget | null = null,
    options?: { readonly useOldVersion?: boolean },
  ): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.setNotice(null);

    const effectiveLeftRef = file.leftRef ?? "";
    const effectiveRightRef = file.rightRef ?? "";
    const wantOldVersion = Boolean(options?.useOldVersion || file.status === "deleted");

    let targetRelPath = file.path;
    let targetRef: string | undefined;
    if (wantOldVersion) {
      if (!effectiveLeftRef) {
        if (file.status === "deleted") {
          inspector.changes.setNotice(
            `Файл ${file.path} удалён в этом диффе — его предыдущая версия недоступна.`,
          );
        }
        return;
      }
      targetRelPath = file.oldPath || file.path;
      targetRef = effectiveLeftRef;
    } else if (effectiveRightRef) {
      targetRef = effectiveRightRef;
    }

    const resolved = resolveProjectTargetForFile(file);
    if (!resolved) {
      inspector.changes.setNotice(
        `Проект «${file.projectName}» больше не подключён — файл ${file.path} недоступен.`,
      );
      return;
    }

    const reqPath = `${resolved.baseDir.replace(/\/+$/, "")}/${targetRelPath}`;
    const root = buildProjectRootIdentity(nodeId, activeNodeEpoch, sessionId, resolved.project);
    const key = fileKeyFor(file);
    const effectiveTargetLine =
      targetLine ??
      (!targetRef && file.staged
        ? { line: 1, sourceSide: "staged_index" as const }
        : null);

    if (onOpenFile) {
      onOpenFile({
        nodeId,
        sessionId,
        fileKey: key,
        requestedPath: reqPath,
        ...(targetRef ? { ref: targetRef } : {}),
        filePath: targetRelPath,
        root,
        targetLine: effectiveTargetLine,
        triggerEl,
      });
      return;
    }

    void inspector.openFile(
      nodeId,
      sessionId,
      key,
      reqPath,
      triggerEl,
      targetRelPath,
      {
        root,
        ...(targetRef ? { ref: targetRef } : {}),
        targetLine: effectiveTargetLine,
      },
    );
  }
</script>

{#snippet fileGlyph(filePath: string, deleted: boolean, extraClass = "")}
  {@const meta = fileTypeIcon(filePath)}
  {@const iconClass = `h-4 w-4 shrink-0 ${meta.colorClass} ${deleted ? "opacity-75" : ""} ${extraClass}`}
  {#if meta.kind === "code"}
    <FileCode class={iconClass} strokeWidth={1.7} />
  {:else if meta.kind === "text"}
    <FileText class={iconClass} strokeWidth={1.7} />
  {:else}
    <File class={iconClass} strokeWidth={1.7} />
  {/if}
{/snippet}

{#snippet statusGlyph(status: DiffFile["status"])}
  {#if status === "added"}
    <span
      role="img"
      aria-label="добавлен"
      class="inline-flex h-[1.125rem] w-[1.125rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[var(--zavod-status-online-soft)] font-mono text-[0.6875rem] font-semibold leading-none text-[var(--lamp-run)]"
    >
      A
    </span>
  {:else if status === "modified"}
    <span
      role="img"
      aria-label="изменён"
      class="inline-flex h-[1.125rem] w-[1.125rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[var(--zavod-status-warning-soft)] font-mono text-[0.6875rem] font-semibold leading-none text-[var(--lamp-wait)]"
    >
      M
    </span>
  {:else if status === "deleted"}
    <span
      role="img"
      aria-label="удалён"
      class="inline-flex h-[1.125rem] w-[1.125rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[var(--zavod-status-danger-soft)] font-mono text-[0.6875rem] font-semibold leading-none text-[var(--lamp-fault)]"
    >
      D
    </span>
  {:else if status === "renamed"}
    <span
      role="img"
      aria-label="переименован"
      class="inline-flex h-[1.125rem] w-[1.125rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[var(--zavod-accent-soft)] font-mono text-[0.6875rem] font-semibold leading-none text-[var(--lamp-outcome)]"
    >
      R
    </span>
  {:else if status === "untracked"}
    <span
      role="img"
      aria-label="не отслеживается"
      class="inline-flex h-[1.125rem] w-[1.125rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[var(--zavod-bg-elevated)] font-mono text-[0.6875rem] font-semibold leading-none text-[var(--chalk-3)]"
    >
      ?
    </span>
  {/if}
{/snippet}

{#snippet diffCard(file: DiffFile)}
  {@const key = fileKeyFor(file)}
  {@const open = Boolean(expandedPaths[key])}
  {@const selected = effectiveSelectedFileKey === key}
  {@const parts = splitPathParts(file.path)}
  {@const effectiveLeftRef = file.leftRef ?? ""}
  {@const shortLeftRef = formatShortRef(effectiveLeftRef)}
  {@const hasUnstagedSibling = Boolean(
    file.staged &&
      files.some(
        (other) =>
          !other.staged &&
          other.status !== "untracked" &&
          other.projectName === file.projectName &&
          other.path === file.path,
      ),
  )}
  {@const disableStagedExpand = Boolean(
    file.staged && (hasUnstagedSibling || currentDiff?.nextCursor),
  )}
  {@const canOpenOldVersion = Boolean(
    effectiveLeftRef && (file.status === "modified" || file.status === "renamed"),
  )}
  <div
    data-diff-card-key={key}
    class="zavod-diff-card {selected ? 'is-selected' : ''}"
    onfocusin={() => handleFileRowFocus(file)}
  >
    <div class="zavod-diff-card-head flex items-center gap-2 {open ? 'is-open' : ''}">
      <button
        type="button"
        data-testid="changes-card-toggle-btn"
        onclick={() => toggleExpanded(file)}
        class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.25rem] bg-transparent text-[var(--chalk-3)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] cursor-pointer"
        aria-label="Переключить патч {file.path}"
        aria-expanded={open}
      >
        {#if open}
          <ChevronDown class="h-[15px] w-[15px]" strokeWidth={1.8} />
        {:else}
          <ChevronRight class="h-[15px] w-[15px]" strokeWidth={1.8} />
        {/if}
      </button>

      <button
        type="button"
        onclick={() => toggleExpanded(file)}
        class="min-w-0 flex-1 truncate text-left font-mono text-[0.78125rem] cursor-pointer {file.status ===
        'deleted'
          ? 'line-through text-[var(--lamp-fault)]'
          : 'text-[var(--chalk)]'}"
      >{#if parts.dir}<span class={file.status === "deleted" ? "text-[var(--lamp-fault)]/75" : "text-[var(--chalk-3)]"}>{parts.dir}</span>{/if}<strong class="font-semibold {file.status === 'deleted' ? 'text-[var(--lamp-fault)]' : 'text-[var(--chalk)]'}">{parts.name}</strong></button>

      <div class="zavod-delta flex shrink-0 items-center gap-1.5">
        {#if file.staged}
          <Badge tone="accent">индекс</Badge>
        {/if}
        {#if file.additions > 0}
          <span class="zavod-delta-add">
            +{file.additions}
          </span>
        {/if}
        {#if file.deletions > 0}
          <span class="zavod-delta-del">
            −{file.deletions}
          </span>
        {/if}
        {@render statusGlyph(file.status)}
      </div>

      {#if canOpenOldVersion}
        <Tooltip
          text="Открыть версию до изменений ({shortLeftRef})"
          placement="left"
        >
          <button
            type="button"
            data-testid="changes-open-old-btn"
            onclick={(event) =>
              openFile(file, event.currentTarget, null, { useOldVersion: true })}
            aria-label="Открыть старую версию {file.oldPath || file.path}"
            class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.3125rem] bg-transparent text-[var(--chalk-3)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] cursor-pointer"
          >
            <History class="h-[15px] w-[15px]" strokeWidth={1.8} />
          </button>
        </Tooltip>
      {/if}

      <Tooltip
        text={file.oldPath && file.oldPath !== file.path
          ? `Открыть файл ${file.path} (переименован из ${file.oldPath})`
          : file.status === "deleted"
            ? shortLeftRef
              ? `Открыть удалённый файл (${shortLeftRef})`
              : `Удалённый файл ${file.path}`
            : `Открыть файл ${file.path}`}
        placement="left"
      >
        <button
          type="button"
          data-file-viewer-key={key}
          onclick={(event) => openFile(file, event.currentTarget)}
          aria-label="Открыть файл {file.path}"
          class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.3125rem] bg-transparent text-[var(--chalk-3)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] cursor-pointer"
        >
          <FileText class="h-[15px] w-[15px]" strokeWidth={1.8} />
        </button>
      </Tooltip>
    </div>

    {#if open}
      <ChangesDiffPatch
        {file}
        fileKey={key}
        nodeId={session.activeNodeId}
        sessionId={session.activeSessionId}
        changes={inspector.changes}
        {active}
        scrollContainerEl={listScrollEl}
        {wrapLines}
        {disableStagedExpand}
        onLoadFileLines={loadContextLines}
        onOpenLine={(targetFile, targetLine, triggerEl, opts) =>
          openFile(targetFile, triggerEl, targetLine, opts)}
      />
    {/if}
  </div>
{/snippet}

<div
  bind:this={rootEl}
  data-narrow={isNarrow ? "true" : "false"}
  class="zavod-wide-changes flex h-full min-h-0 flex-col bg-[var(--bench)] text-[var(--chalk)]"
>
  <!-- Row 1: 50px review header -->
  <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-2 border-b border-[var(--seam)] bg-[var(--bench)] px-4">
    <div class="flex min-w-0 items-center gap-2">
      {#if onClose}
        <button
          type="button"
          data-testid="changes-back-btn"
          onclick={onClose}
          aria-label="Вернуться к сессии"
          class="inline-flex min-w-0 items-center gap-2 rounded-[0.375rem] py-1 pr-2 text-[0.9375rem] font-[550] text-[var(--chalk)] transition-colors hover:text-white cursor-pointer"
        >
          <ArrowLeft class="h-4 w-4 shrink-0 text-[var(--chalk-3)]" strokeWidth={1.8} />
          <span class="truncate">{headerTitle}</span>
          {#if headerBranch}
            <span class="shrink-0 font-normal text-[var(--chalk-4)]">/</span>
            <span class="truncate font-normal text-[var(--chalk-2)]">{headerBranch}</span>
          {/if}
        </button>
      {:else}
        <span class="inline-flex min-w-0 items-center gap-2 text-[0.9375rem] font-[550] text-[var(--chalk)]">
          <span class="truncate">{headerTitle}</span>
          {#if headerBranch}
            <span class="shrink-0 font-normal text-[var(--chalk-4)]">/</span>
            <span class="truncate font-normal text-[var(--chalk-2)]">{headerBranch}</span>
          {/if}
        </span>
      {/if}
    </div>

    <div class="flex shrink-0 items-center gap-1">
      {#if showProjectFilter}
        <select
          bind:this={filterSelectEl}
          data-testid="changes-project-filter"
          data-changes-focus-fallback="true"
          aria-label="Фильтр диффа по проекту"
          value={projectFilter}
          onchange={handleProjectFilterChange}
          class="max-w-[11.25rem] truncate rounded-[0.375rem] border border-[var(--seam)] bg-[var(--well)] px-2 py-1 text-[0.75rem] text-[var(--chalk-2)] transition-colors hover:border-[var(--seam-strong)] hover:text-[var(--chalk)] focus:border-[var(--lamp-run)] focus:outline-none cursor-pointer"
        >
          <option value="" class="bg-[var(--plate)] text-[var(--chalk)]">Все проекты</option>
          {#each session.projects as proj (proj.bindingId ?? `${proj.name}:${proj.canonicalPath}`)}
            <option value={proj.name} class="bg-[var(--plate)] text-[var(--chalk)]">{proj.name}</option>
          {/each}
          {#each linkedWorktrees as wt (wt.path)}
            <option value={wt.name} class="bg-[var(--plate)] text-[var(--chalk)]">
              {wt.branch ? `${wt.parentName} · ${wt.branch}` : wt.name}
            </option>
          {/each}
        </select>
      {/if}

      {#if backgroundSyncStatus}
        <span
          role="status"
          data-testid="changes-stale-banner"
          data-stale-reason={backgroundSyncStatus.staleReason}
          class="sr-only"
        >
          {backgroundSyncStatus.label}
        </span>
      {/if}

      <button
        bind:this={refreshButtonEl}
        type="button"
        data-testid="changes-refresh-btn"
        data-changes-focus-fallback="true"
        onclick={refreshDiff}
        aria-disabled={diffView.loadingCurrentRevision ? "true" : undefined}
        aria-label={backgroundSyncStatus ? backgroundSyncStatus.label : "Обновить изменения"}
        title={backgroundSyncStatus ? backgroundSyncStatus.label : "Обновить изменения"}
        class="zavod-ghost-icon-btn inline-flex h-7 w-7 items-center justify-center {diffView.loadingCurrentRevision
          ? 'opacity-45 cursor-not-allowed'
          : ''}"
      >
        <RefreshCw
          class="h-4 w-4 {diffView.loading || backgroundSyncStatus ? 'animate-spin' : ''}"
          strokeWidth={1.8}
        />
      </button>

      {#if onClose}
        <button
          type="button"
          data-testid="changes-close-btn"
          onclick={onClose}
          aria-label="Закрыть изменения"
          class="zavod-ghost-icon-btn inline-flex h-7 w-7 items-center justify-center"
        >
          <X class="h-4 w-4" strokeWidth={1.8} />
        </button>
      {/if}
    </div>
  </div>

  <!-- Row 2: Unified sub-toolbar (tree re-open, mode switcher, commit stepper, inline stats, wrap & expand/collapse) -->
  {#if hasGitProject || files.length > 0 || (!isNarrow && !treeVisible && diffView.loading)}
    <div
      data-testid="changes-scope-bar"
      class="flex shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-1.5 border-b border-[var(--seam)] bg-[var(--bench)] px-4 py-1.5 text-[0.75rem]"
    >
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        {#if (files.length > 0 && (!treeVisible || isNarrow)) || (!isNarrow && !treeVisible && diffView.loading)}
          <button
            bind:this={treeReopenBtnEl}
            type="button"
            data-testid="changes-tree-toggle-btn"
            aria-label={treeVisible ? "Скрыть панель файлов" : "Показать панель файлов"}
            aria-expanded={treeVisible}
            aria-controls={treeRegionId}
            onclick={toggleTree}
            class="zavod-ghost-icon-btn inline-flex h-7 shrink-0 items-center gap-1.5 px-2 text-[0.75rem] font-medium text-[var(--chalk-2)]"
          >
            <PanelLeft class="h-4 w-4 shrink-0" strokeWidth={1.8} />
            <span class="tabular-nums">{files.length > 0 ? `Файлы (${files.length})` : "Файлы"}</span>
          </button>
        {/if}

        {#if hasGitProject}
          <div
            role="group"
            aria-label="Режим диффа"
            data-testid="changes-mode-switcher"
            class="inline-flex flex-wrap items-center rounded-[0.4375rem] border border-[var(--seam)] bg-[var(--well)] p-0.5"
          >
            <button
              type="button"
              data-testid="changes-mode-working"
              aria-pressed={diffMode === "working"}
              onclick={() => selectDiffMode("working")}
              class="rounded-[0.3125rem] px-2.5 py-1 text-[0.71875rem] transition-colors cursor-pointer {diffMode ===
              'working'
                ? 'bg-[var(--plate)] font-medium text-[var(--chalk)]'
                : 'text-[var(--chalk-3)] hover:text-[var(--chalk)]'}"
            >
              Рабочее дерево
            </button>
            <button
              type="button"
              data-testid="changes-mode-commits"
              aria-pressed={diffMode === "commits" || diffMode === "commit"}
              onclick={() => selectDiffMode("commits")}
              class="inline-flex items-center gap-1.5 rounded-[0.3125rem] px-2.5 py-1 text-[0.71875rem] transition-colors cursor-pointer {diffMode ===
                'commits' || diffMode === 'commit'
                ? 'bg-[var(--plate)] font-medium text-[var(--chalk)]'
                : 'text-[var(--chalk-3)] hover:text-[var(--chalk)]'}"
            >
              <span>Коммиты</span>
              {#if branchAheadCount > 0}
                <span
                  data-testid="changes-ahead-count"
                  class="rounded-full bg-[var(--zavod-bg-active)] px-1.5 py-0.2 text-[0.65625rem] tabular-nums text-[var(--chalk-2)]"
                >
                  {branchAheadCount}
                </span>
              {/if}
            </button>
            <button
              type="button"
              data-testid="changes-mode-branch"
              aria-pressed={diffMode === "branch"}
              onclick={() => selectDiffMode("branch")}
              class="rounded-[0.3125rem] px-2.5 py-1 text-[0.71875rem] transition-colors cursor-pointer {diffMode ===
              'branch'
                ? 'bg-[var(--plate)] font-medium text-[var(--chalk)]'
                : 'text-[var(--chalk-3)] hover:text-[var(--chalk)]'}"
            >
              Вся ветка
            </button>
          </div>

          {#if (branchCommits.length > 0 || selectedCommitMissing) && (diffMode === "commits" || diffMode === "commit")}
            <div class="flex min-w-0 items-center gap-1 max-sm:w-full">
              <Tooltip text="Предыдущий коммит" placement="bottom">
                <button
                  type="button"
                  data-testid="changes-commit-prev-btn"
                  aria-label="Предыдущий коммит"
                  disabled={!canStepPrevCommit}
                  onclick={() => stepCommit("prev")}
                  class="zavod-ghost-icon-btn inline-flex h-7 w-7 shrink-0 items-center justify-center disabled:opacity-35 disabled:cursor-not-allowed"
                >
                  <ChevronLeft class="h-4 w-4" strokeWidth={1.8} />
                </button>
              </Tooltip>
              <select
                data-testid="changes-commit-select"
                aria-label="Выбрать коммит ветки"
                value={diffMode === "commit" ? selectedCommit : ""}
                onchange={handleCommitSelectChange}
                class="max-w-[16rem] max-sm:flex-1 max-sm:max-w-none truncate rounded-[0.375rem] border border-[var(--seam)] bg-[var(--well)] px-2 py-1 font-mono text-[0.71875rem] text-[var(--chalk-2)] focus:border-[var(--lamp-run)] focus:outline-none cursor-pointer"
              >
                <option value="" class="bg-[var(--plate)] text-[var(--chalk)]">
                  Все коммиты ({branchBaseRef ? `${branchBaseRef}..HEAD` : "ветка"})
                </option>
                {#if selectedCommitMissing}
                  <option value={selectedCommit} class="bg-[var(--plate)] text-[var(--chalk)]">
                    {formatShortRef(selectedCommit)} · выбранный коммит
                  </option>
                {/if}
                {#each branchCommits as commit (commit.sha)}
                  <option value={commit.sha} class="bg-[var(--plate)] text-[var(--chalk)]">
                    {commit.shortSha} · {commit.subject}
                  </option>
                {/each}
              </select>
              <Tooltip text="Следующий коммит" placement="bottom">
                <button
                  type="button"
                  data-testid="changes-commit-next-btn"
                  aria-label="Следующий коммит"
                  disabled={!canStepNextCommit}
                  onclick={() => stepCommit("next")}
                  class="zavod-ghost-icon-btn inline-flex h-7 w-7 shrink-0 items-center justify-center disabled:opacity-35 disabled:cursor-not-allowed"
                >
                  <ChevronRight class="h-4 w-4" strokeWidth={1.8} />
                </button>
              </Tooltip>
            </div>
          {:else if branchBaseRef && diffMode !== "working"}
            <span
              data-testid="changes-range-label"
              class="truncate font-mono text-[0.6875rem] text-[var(--chalk-3)]"
            >
              {diffMode === "branch"
                ? `${branchBaseRef}..working`
                : `${branchBaseRef}..HEAD`}
            </span>
          {/if}
        {/if}
      </div>

      {#if files.length > 0}
        <div class="flex shrink-0 flex-wrap items-center gap-2">
          <div
            data-testid="changes-summary-bar"
            class="zavod-delta flex flex-wrap items-center gap-1.5 text-[var(--chalk-3)]"
          >
            <span class="tabular-nums text-[var(--chalk)]">
              {formatRussianFileCount(summaryCounts.uniquePaths)}
            </span>
            {#if aggregateLineStats.canShowLineTotals}
              {#if aggregateLineStats.additions > 0}
                <span class="zavod-delta-add">
                  +{aggregateLineStats.additions}
                </span>
              {/if}
              {#if aggregateLineStats.deletions > 0}
                <span class="zavod-delta-del">
                  −{aggregateLineStats.deletions}
                </span>
              {/if}
            {/if}
            {#if summaryCounts.stagedEntries > 0}
              <Badge tone="accent">{summaryCounts.stagedEntries} в индексе</Badge>
            {/if}
            {#if summaryCounts.unstagedEntries > 0 && summaryCounts.stagedEntries > 0}
              <Badge tone="warning">{summaryCounts.unstagedEntries} не в индексе</Badge>
            {/if}
            {#if summaryCounts.untrackedEntries > 0}
              <Badge tone="neutral">{summaryCounts.untrackedEntries} новых</Badge>
            {/if}
            {#if diffView.incomplete}
              <span
                data-testid="changes-incomplete-badge"
                title="Показаны не все файлы из-за пагинации или лимита размера"
              >
                <Badge tone="warning">часть файлов</Badge>
              </span>
            {/if}
          </div>

          <span aria-hidden="true" class="h-4 w-px bg-[var(--seam)]"></span>

          <div class="flex items-center gap-0.5">
            <Tooltip
              text={wrapLines ? "Отключить перенос строк" : "Перенос строк"}
              placement="left"
            >
              <button
                type="button"
                data-testid="changes-wrap-toggle-btn"
                aria-pressed={wrapLines}
                aria-label="Перенос строк"
                onclick={() => (wrapLines = !wrapLines)}
                class="zavod-ghost-icon-btn inline-flex h-7 w-7 items-center justify-center {wrapLines
                  ? 'is-active'
                  : ''}"
              >
                <WrapText class="h-4 w-4" strokeWidth={1.8} />
              </button>
            </Tooltip>

            <Tooltip
              text={hasExpandedVisible ? "Свернуть все" : "Развернуть все"}
              placement="left"
            >
              <button
                type="button"
                data-testid={hasExpandedVisible
                  ? "changes-collapse-all-btn"
                  : "changes-expand-all-btn"}
                onclick={() => (hasExpandedVisible ? collapseAll() : expandAllVisible())}
                aria-label={hasExpandedVisible ? "Свернуть все правки" : "Развернуть все правки"}
                class="zavod-ghost-icon-btn inline-flex h-7 w-7 items-center justify-center"
              >
                {#if hasExpandedVisible}
                  <ChevronsDownUp class="h-4 w-4" strokeWidth={1.8} />
                {:else}
                  <ChevronsUpDown class="h-4 w-4" strokeWidth={1.8} />
                {/if}
              </button>
            </Tooltip>
          </div>
        </div>
      {/if}
    </div>
  {/if}

  <!-- Status & focus-loss notices -->
  {#if diffView.notice || statusBanner}
    <div
      data-testid="changes-status-region"
      class="shrink-0 max-h-[min(10rem,40%)] overflow-y-auto overscroll-contain border-b border-[var(--seam)] bg-[var(--bench)] px-4 py-2 space-y-2"
    >
      {#if diffView.notice}
        <div
          role="status"
          data-testid="changes-focus-loss-notice"
          class="flex flex-wrap items-center justify-between gap-2 rounded-[0.5rem] border border-[var(--seam)] bg-[var(--plate)] px-3 py-2 text-xs text-[var(--chalk)]"
        >
          <span class="min-w-0 flex-1 [overflow-wrap:anywhere]">{diffView.notice}</span>
          <Button
            variant="ghost"
            size="xs"
            onclick={() => inspector.changes.setNotice(null)}
          >
            Скрыть
          </Button>
        </div>
      {/if}

      {#if statusBanner}
        <div
          role={statusBanner.role}
          data-testid={statusBanner.testId}
          data-stale-reason={statusBanner.staleReason}
          data-cursor-shifted={statusBanner.cursorShifted}
          class="flex flex-wrap items-center justify-between gap-2 rounded-[0.5rem] border {statusBanner.tone === 'danger'
            ? 'border-status-danger/35 bg-status-danger-soft text-status-danger'
            : 'border-status-warning/35 bg-status-warning-soft text-status-warning'} px-3 py-2 text-xs"
        >
          <div class="min-w-0 flex-1 space-y-0.5">
            <div class="[overflow-wrap:anywhere]">{statusBanner.headline}</div>
            {#if statusBanner.detail}
              <div class="text-[0.6875rem] opacity-90 [overflow-wrap:anywhere]">{statusBanner.detail}</div>
            {/if}
          </div>
          {#if statusBanner.actionLabel}
            <Button
              variant="ghost"
              size="xs"
              data-testid="changes-retry-btn"
              onclick={refreshDiff}
              disabled={diffView.loadingCurrentRevision}
            >
              {statusBanner.actionLabel}
            </Button>
          {/if}
        </div>
      {/if}
    </div>
  {/if}

  <!-- Two-pane body: inline split >=700px, overlay drawer <700px -->
  <div class="zavod-changes-pair {!isNarrow && treeVisible ? 'has-tree' : ''}">
    {#if isNarrow && narrowTreeOpen && files.length > 0}
      <div
        data-testid="changes-tree-backdrop"
        aria-hidden="true"
        onclick={() => closeNarrowTree(true)}
        class="zavod-changes-backdrop"
      ></div>
    {/if}
    {#if treeVisible}
      <!-- Left file tree / flat list pane -->
      <aside
        id={treeRegionId}
        data-testid="changes-file-tree"
        data-overlay={isNarrow ? "true" : "false"}
        aria-label="Навигация по изменённым файлам"
        class="zavod-changes-tree flex min-h-0 flex-col {isNarrow
          ? 'is-overlay'
          : 'bg-[var(--bench)]'}"
      >
        <div class="mb-2 flex items-center gap-1.5">
          <input
            bind:this={pathFilterInputEl}
            type="text"
            data-testid="changes-path-filter"
            aria-label="Фильтр изменённых путей"
            value={pathFilter}
            oninput={handlePathFilterInput}
            placeholder="Имя или путь"
            class="min-w-0 flex-1 rounded-[0.375rem] border border-[var(--seam)] bg-[var(--well)] px-2.5 py-1 text-[0.75rem] text-[var(--chalk)] placeholder:text-[var(--chalk-4)] focus:border-[var(--lamp-run)] focus:outline-none"
          />
          <div
            role="group"
            aria-label="Режим списка файлов"
            class="inline-flex shrink-0 items-center rounded-[0.375rem] border border-[var(--seam)] bg-[var(--well)] p-[1px]"
          >
            <Tooltip text="Дерево файлов" placement="bottom">
              <button
                type="button"
                data-testid="changes-view-mode-btn"
                onclick={() => setNavMode("tree")}
                aria-pressed={navViewMode === "tree"}
                aria-label="Дерево файлов"
                class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] transition-colors cursor-pointer {navViewMode ===
                'tree'
                  ? 'bg-[var(--plate)] text-[var(--chalk)]'
                  : 'bg-transparent text-[var(--chalk-3)] hover:text-[var(--chalk)]'}"
              >
                <ListTree class="h-4 w-4" strokeWidth={1.8} />
              </button>
            </Tooltip>
            <Tooltip text="Плоский список" placement="bottom">
              <button
                type="button"
                data-testid="changes-view-mode-list-btn"
                onclick={() => setNavMode("list")}
                aria-pressed={navViewMode === "list"}
                aria-label="Плоский список"
                class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] transition-colors cursor-pointer {navViewMode ===
                'list'
                  ? 'bg-[var(--plate)] text-[var(--chalk)]'
                  : 'bg-transparent text-[var(--chalk-3)] hover:text-[var(--chalk)]'}"
              >
                <List class="h-4 w-4" strokeWidth={1.8} />
              </button>
            </Tooltip>
            <Tooltip text="Скрыть панель файлов" placement="bottom">
              <button
                bind:this={treeCollapseBtnEl}
                type="button"
                data-testid={isNarrow ? "changes-tree-close-btn" : "changes-tree-toggle-btn"}
                aria-label="Скрыть панель файлов"
                aria-expanded="true"
                aria-controls={treeRegionId}
                onclick={toggleTree}
                class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] bg-transparent text-[var(--chalk-3)] transition-colors hover:bg-[var(--zavod-bg-hover)] hover:text-[var(--chalk)] cursor-pointer"
              >
                <PanelLeftClose class="h-4 w-4" strokeWidth={1.8} />
              </button>
            </Tooltip>
          </div>
        </div>

        <div class="min-h-0 flex-1 overflow-y-auto space-y-0.5 text-[0.8125rem] zavod-changes-scroll">
          {#if diffView.loading && files.length === 0}
            <div
              data-testid="changes-tree-loading"
              aria-live="polite"
              class="space-y-2 px-2 py-3"
            >
              <div class="h-5 w-4/5 animate-pulse rounded bg-[var(--plate)]"></div>
              <div class="h-5 w-11/12 animate-pulse rounded bg-[var(--plate)]"></div>
              <div class="h-5 w-3/4 animate-pulse rounded bg-[var(--plate)]"></div>
              <div class="h-5 w-5/6 animate-pulse rounded bg-[var(--plate)]"></div>
            </div>
          {:else if visibleFiles.length === 0}
            <div class="px-2 py-6 text-center text-[0.75rem] text-[var(--chalk-3)] space-y-2.5">
              <div>Нет совпадений</div>
              <Button
                variant="secondary"
                size="xs"
                data-testid="changes-tree-clear-filter-btn"
                onclick={clearPathFilter}
              >
                Сбросить фильтр
              </Button>
            </div>
          {:else if navViewMode === "tree"}
            {#each navTreeRows as row (row.kind === "dir" ? `d:${row.key}` : `f:${row.key}`)}
              {#if row.kind === "dir"}
                {@const isCollapsed = Boolean(collapsedDirs[row.key])}
                <button
                  type="button"
                  onclick={() => toggleDir(row.key)}
                  style="padding-left: {row.depth * 12 + 8}px;"
                  class="zavod-tree-folder relative flex w-full items-center gap-1.5 py-1.5 pr-2 text-left"
                >
                  {#if row.depth > 0}
                    {#each Array(row.depth) as _, gIdx (gIdx)}
                      <span
                        aria-hidden="true"
                        class="pointer-events-none absolute top-0 bottom-0 w-px bg-[var(--seam)]"
                        style="left: {gIdx * 12 + 12}px;"
                      ></span>
                    {/each}
                  {/if}
                  {#if isCollapsed}
                    <ChevronRight class="h-3.5 w-3.5 shrink-0 text-[var(--chalk-3)]" strokeWidth={1.8} />
                  {:else}
                    <ChevronDown class="h-3.5 w-3.5 shrink-0 text-[var(--chalk-3)]" strokeWidth={1.8} />
                  {/if}
                  <Folder class="h-3.5 w-3.5 shrink-0 text-[var(--chalk-3)]" strokeWidth={1.7} />
                  <span class="truncate">{row.label}</span>
                </button>
              {:else if row.file}
                {@const file = row.file}
                {@const selected = effectiveSelectedFileKey === row.key}
                <button
                  type="button"
                  aria-current={selected ? "true" : undefined}
                  onclick={() => selectNavFile(file)}
                  style="padding-left: {row.depth * 12 + 12}px;"
                  class="zavod-tree-file relative flex w-full items-center gap-1.5 pr-2 text-left"
                >
                  {#if row.depth > 0}
                    {#each Array(row.depth) as _, gIdx (gIdx)}
                      <span
                        aria-hidden="true"
                        class="pointer-events-none absolute top-0 bottom-0 w-px bg-[var(--seam)]"
                        style="left: {gIdx * 12 + 12}px;"
                      ></span>
                    {/each}
                  {/if}
                  {@render fileGlyph(file.path, file.status === "deleted")}
                  <span
                    class="min-w-0 flex-1 truncate {file.status === 'deleted'
                      ? 'line-through text-[var(--lamp-fault)]'
                      : ''}"
                  >
                    {row.label}
                  </span>
                  <span class="zavod-delta flex shrink-0 items-center gap-1">
                    {#if file.additions > 0}
                      <span class="zavod-delta-add">+{file.additions}</span>
                    {/if}
                    {#if file.deletions > 0}
                      <span class="zavod-delta-del">−{file.deletions}</span>
                    {/if}
                    {@render statusGlyph(file.status)}
                  </span>
                </button>
              {/if}
            {/each}
          {:else}
            {#each visibleFiles as file (fileKeyFor(file))}
              {@const key = fileKeyFor(file)}
              {@const selected = effectiveSelectedFileKey === key}
              {@const parts = splitPathParts(file.path)}
              <button
                type="button"
                aria-current={selected ? "true" : undefined}
                onclick={() => selectNavFile(file)}
                class="zavod-tree-file flex w-full items-start gap-1.5 px-2.5 text-left"
              >
                {@render fileGlyph(file.path, file.status === "deleted", "mt-0.5")}
                <div class="min-w-0 flex-1">
                  <div
                    class="truncate {file.status === 'deleted'
                      ? 'line-through text-[var(--lamp-fault)]'
                      : ''}"
                  >
                    {parts.name}
                  </div>
                  {#if parts.dir}
                    <div class="truncate text-[0.6875rem] text-[var(--chalk-3)]">{parts.dir}</div>
                  {/if}
                </div>
                <span class="zavod-delta flex shrink-0 items-center gap-1">
                  {#if file.additions > 0}
                    <span class="zavod-delta-add">+{file.additions}</span>
                  {/if}
                  {#if file.deletions > 0}
                    <span class="zavod-delta-del">−{file.deletions}</span>
                  {/if}
                  {@render statusGlyph(file.status)}
                </span>
              </button>
            {/each}
          {/if}
        </div>
      </aside>
    {/if}

    <!-- Right continuous diff cards pane (unified outer scroll + sticky file headers) -->
    <div
      bind:this={listScrollEl}
      data-testid="changes-scroll-list"
      inert={isNarrow && narrowTreeOpen ? true : undefined}
      onscroll={handleListScroll}
      class="zavod-changes-reader min-h-0 flex-1 overflow-y-auto overflow-x-hidden bg-[var(--bench)] zavod-changes-scroll"
    >
      <div class="zavod-changes-reader-inner space-y-3">
        {#if diffView.loading && files.length === 0}
          <div
            data-testid="changes-loading-state"
            role="status"
            class="flex items-center justify-center gap-2 rounded-[0.5rem] border border-[var(--seam)] bg-[var(--plate)] px-4 py-10 text-xs text-[var(--chalk-2)]"
          >
            <LoaderCircle class="h-4 w-4 animate-spin text-[var(--chalk-3)]" strokeWidth={1.8} />
            <span>{loadingLabel}</span>
          </div>
        {:else if currentDiff && files.length === 0 && !diffView.loading && !diffView.error && !diffView.stale}
          {#if currentDiff.truncated || currentDiff.nextCursor}
            <div
              data-testid="changes-empty-incomplete"
              class="rounded-[0.6875rem] border border-status-warning/35 bg-status-warning-soft px-4 py-6 text-center text-xs text-status-warning"
            >
              Ответ diff был обрезан до перечисления файлов. Обновите список, чтобы проверить изменения.
            </div>
          {:else if filteredProjects.length > 0 && !hasGitProject}
            <div
              data-testid="changes-git-unavailable"
              class="rounded-[0.6875rem] border border-[var(--seam)] bg-[var(--plate)] px-4 py-8 text-center text-xs text-[var(--chalk-3)]"
            >
              Git diff недоступен — подключённая папка не является Git-репозиторием.
            </div>
          {:else}
            <div
              data-testid="changes-empty-clean"
              class="rounded-[0.6875rem] border border-[var(--seam)] bg-[var(--plate)] px-4 py-8 text-center text-xs text-[var(--chalk-3)] space-y-3"
            >
              <div>
                {#if diffMode === "commits"}
                  В ветке нет коммитов{branchBaseRef ? ` относительно ${branchBaseRef}` : ""}
                {:else if diffMode === "branch"}
                  В ветке нет изменений{branchBaseRef ? ` относительно ${branchBaseRef}` : ""}
                {:else if diffMode === "commit"}
                  Выбранный коммит не содержит изменений файлов
                {:else}
                  Нет локальных изменений
                {/if}
              </div>
              {#if diffMode === "working" && branchAheadCount > 0}
                <button
                  type="button"
                  data-testid="changes-empty-switch-commits-btn"
                  onclick={() => selectDiffMode("commits")}
                  class="inline-flex items-center gap-1.5 rounded-[0.375rem] border border-[var(--seam-strong)] bg-[var(--zavod-bg-elevated)] px-3 py-1.5 text-[0.75rem] text-[var(--chalk)] transition-colors hover:bg-[var(--zavod-bg-hover)] cursor-pointer"
                >
                  Показать коммиты ветки ({branchAheadCount})
                </button>
              {/if}
            </div>
          {/if}
        {:else}
          {#if files.length > 0 && visibleFiles.length === 0}
            <div
              data-testid="changes-empty-filtered"
              class="rounded-[0.6875rem] border border-[var(--seam)] bg-[var(--plate)] px-4 py-6 text-center text-xs text-[var(--chalk-3)] space-y-3"
            >
              <div>
                {#if currentDiff?.nextCursor}
                  Среди загруженных файлов по фильтру «{pathFilter.trim()}» ничего не найдено.
                {:else}
                  По фильтру «{pathFilter.trim()}» ничего не найдено.
                {/if}
              </div>
              <Button
                variant="secondary"
                size="xs"
                data-testid="changes-clear-filter-btn"
                onclick={clearPathFilter}
              >
                Сбросить фильтр
              </Button>
            </div>
          {:else}
            {#each visibleFiles as file (fileKeyFor(file))}
              {@render diffCard(file)}
            {/each}
          {/if}

          {#if currentDiff?.nextCursor || currentDiff?.truncated || diffView.hasTruncatedPatches || diffView.pages > 1}
            <div class="pt-1 text-center space-y-1.5">
              {#if currentDiff?.nextCursor}
                <Button
                  variant="secondary"
                  size="xs"
                  data-testid="changes-load-more-btn"
                  aria-busy={diffView.loadingMore ? "true" : undefined}
                  onclick={loadMoreDiff}
                  disabled={diffView.loading || diffView.loadingMore || diffView.stale || diffView.cursorShifted}
                >
                  {#if diffView.loadingMore}
                    <LoaderCircle class="h-3.5 w-3.5 animate-spin" strokeWidth={1.8} />
                  {/if}
                  <span>Загрузить ещё изменения</span>
                </Button>
              {/if}
              {#if currentDiff?.truncated}
                <span
                  data-testid="changes-truncated-notice"
                  class="block text-[0.6875rem] text-status-warning"
                >
                  Вывод diff обрезан по лимиту размера на одной или нескольких страницах.
                </span>
              {:else if diffView.hasTruncatedPatches}
                <span
                  data-testid="changes-truncated-patches-notice"
                  class="block text-[0.6875rem] text-[var(--chalk-3)]"
                >
                  Патчи одного или нескольких файлов обрезаны по лимиту размера.
                </span>
              {/if}
              {#if (diffMode === "working" || diffMode === "branch") && (currentDiff?.nextCursor || diffView.pages > 1) && !diffView.cursorShifted}
                <p
                  data-testid="changes-pagination-note"
                  class="text-[0.6875rem] text-[var(--chalk-3)]"
                >
                  Файлы могут быть пропущены, если список изменился между страницами. Нажмите «Обновить» выше, чтобы загрузить сначала.
                </p>
              {/if}
            </div>
          {/if}
        {/if}
      </div>
    </div>
  </div>
</div>

<style>
  .zavod-wide-changes {
    container-type: inline-size;
    font-family: var(--font-sans);
    font-size: 0.8125rem;
    line-height: 1.5;
    font-variant-numeric: tabular-nums;
  }

  .zavod-wide-changes button:focus-visible,
  .zavod-wide-changes select:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .zavod-ghost-icon-btn {
    border: 0;
    border-radius: 0.375rem;
    background: transparent;
    color: var(--chalk-3);
    cursor: pointer;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-ghost-icon-btn:hover {
    background: var(--zavod-bg-hover);
    color: var(--chalk);
  }

  .zavod-ghost-icon-btn.is-active {
    background: var(--zavod-bg-active);
    color: var(--chalk);
  }

  .zavod-delta {
    white-space: nowrap;
    font-family: var(--font-sans);
    font-size: 0.75rem;
    line-height: 1.25rem;
    font-variant-numeric: tabular-nums;
  }

  .zavod-delta-add {
    color: var(--lamp-run);
  }

  .zavod-delta-del {
    color: var(--lamp-fault);
  }

  .zavod-changes-pair {
    position: relative;
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .zavod-changes-pair.has-tree {
    display: grid;
    grid-template-columns: minmax(220px, 260px) minmax(0, 1fr);
  }

  .zavod-changes-backdrop {
    position: absolute;
    inset: 0;
    background: var(--zavod-bg-scrim);
    z-index: 2;
  }

  .zavod-changes-tree {
    height: 100%;
    width: 100%;
    flex-shrink: 0;
    padding: 0.625rem;
    border-right: 1px solid var(--seam);
    box-sizing: border-box;
    overflow-anchor: none;
  }

  .zavod-changes-tree.is-overlay {
    position: absolute;
    inset: 0 auto 0 0;
    width: min(20rem, 100%);
    height: 100%;
    max-height: none;
    background: var(--plate);
    box-shadow: 6px 0 24px rgba(0, 0, 0, 0.45);
    z-index: 3;
    border-right: 1px solid var(--seam-strong);
    border-bottom: 0;
  }

  .zavod-changes-reader {
    isolation: isolate;
    padding: 0 1rem 2.25rem;
    min-width: 0;
    box-sizing: border-box;
    overscroll-behavior: contain;
    overflow-anchor: none;
  }

  .zavod-changes-reader-inner {
    padding-top: 0.875rem;
  }

  @container (min-width: 700px) {
    .zavod-changes-reader {
      padding: 0 1.125rem 2.25rem;
    }

    .zavod-changes-reader-inner {
      padding-top: 1rem;
    }
  }

  .zavod-tree-folder {
    border: 0;
    border-radius: 0.25rem;
    background: transparent;
    color: var(--chalk-3);
    font-size: 0.75rem;
    cursor: pointer;
    overflow-wrap: anywhere;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-tree-folder:hover {
    background: var(--zavod-bg-hover);
    color: var(--chalk);
  }

  .zavod-tree-file {
    border: 0;
    border-radius: 0.25rem;
    background: transparent;
    padding-block: 0.375rem;
    color: var(--chalk-2);
    cursor: pointer;
    overflow-wrap: anywhere;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-tree-file:hover {
    background: var(--zavod-bg-hover);
    color: var(--chalk);
  }

  .zavod-tree-file[aria-current="true"] {
    background: var(--zavod-bg-elevated);
    color: var(--chalk);
    box-shadow: inset 2px 0 0 var(--lamp-run);
  }

  .zavod-diff-card {
    overflow: clip;
    border-radius: 0.5rem;
    border: 1px solid var(--seam);
    background: var(--floor);
    scroll-margin-top: 0.75rem;
    transition: border-color 120ms ease;
  }

  .zavod-diff-card.is-selected {
    border-color: var(--seam-strong);
  }

  .zavod-diff-card-head {
    position: sticky;
    top: 0;
    z-index: 5;
    background: var(--plate);
    padding: 0.5rem 0.625rem;
  }

  .zavod-diff-card-head.is-open {
    border-bottom: 1px solid var(--seam);
  }

  .zavod-changes-scroll {
    scrollbar-width: thin;
    scrollbar-color: var(--seam-strong) transparent;
  }
</style>
