<script lang="ts">
  import ArrowLeft from "lucide-svelte/icons/arrow-left";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import ChevronsDownUp from "lucide-svelte/icons/chevrons-down-up";
  import ChevronsUpDown from "lucide-svelte/icons/chevrons-up-down";
  import CornerUpRight from "lucide-svelte/icons/corner-up-right";
  import File from "lucide-svelte/icons/file";
  import FileCode from "lucide-svelte/icons/file-code";
  import FileText from "lucide-svelte/icons/file-text";
  import Folder from "lucide-svelte/icons/folder";
  import History from "lucide-svelte/icons/history";
  import List from "lucide-svelte/icons/list";
  import ListTree from "lucide-svelte/icons/list-tree";
  import Minus from "lucide-svelte/icons/minus";
  import PanelLeft from "lucide-svelte/icons/panel-left";
  import PanelLeftClose from "lucide-svelte/icons/panel-left-close";
  import Plus from "lucide-svelte/icons/plus";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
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
  let treeToggleBtnEl = $state<HTMLButtonElement | null>(null);
  let listScrollEl = $state<HTMLDivElement | null>(null);
  let filterSelectEl = $state<HTMLSelectElement | null>(null);
  let refreshButtonEl = $state<HTMLButtonElement | null>(null);
  let selectedFileKey = $state<string | null>(null);
  let collapsedDirs = $state<Record<string, boolean>>({});
  let explicitListInOverlay = $state(false);
  let containerWidth = $state(0);
  let desktopTreeOpen = $state(true);
  let narrowTreeOpen = $state(false);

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
  let treeVisible = $derived(
    files.length > 0 && (isNarrow ? narrowTreeOpen : desktopTreeOpen),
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
    if (projectFilter) return projectFilter;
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
          ? "Reload from start"
          : reason === "refresh_failed"
            ? "Retry"
            : "Refresh now",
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
      actionLabel: diffView.cursorShifted ? "Reload from start" : "Retry",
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
    '[role="dialog"], [role="alertdialog"], dialog[open], [data-testid="command-palette"]';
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
          ? `File ${prevPath} is no longer in the changes list.`
          : "Previously focused file is no longer in the changes list.",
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
    desktopTreeOpen = !desktopTreeOpen;
  }

  function closeNarrowTree(restoreFocus = false): void {
    if (!narrowTreeOpen) return;
    narrowTreeOpen = false;
    if (restoreFocus) {
      void tick().then(() => {
        restoreFocusWithoutTooltip(treeToggleBtnEl);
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
            `File ${file.path} was deleted in this diff; its previous version is not available via current file read.`,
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
        `Project "${file.projectName}" is no longer attached — target file ${file.path} is unavailable.`,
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
  {@const iconClass = `h-3.5 w-3.5 shrink-0 ${meta.colorClass} ${deleted ? "opacity-75" : ""} ${extraClass}`}
  {#if meta.kind === "code"}
    <FileCode class={iconClass} />
  {:else if meta.kind === "text"}
    <FileText class={iconClass} />
  {:else}
    <File class={iconClass} />
  {/if}
{/snippet}

{#snippet statusGlyph(status: DiffFile["status"])}
  {#if status === "added" || status === "untracked"}
    <span
      aria-label={status}
      class="inline-flex h-[1.0625rem] w-[1.0625rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[#4fd69c] text-[#0c0d0c]"
    >
      <Plus class="h-2.5 w-2.5" strokeWidth={2.75} />
    </span>
  {:else if status === "deleted"}
    <span
      aria-label="deleted"
      class="inline-flex h-[1.0625rem] w-[1.0625rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[#ff766e] text-[#0c0d0c]"
    >
      <Minus class="h-2.5 w-2.5" strokeWidth={2.75} />
    </span>
  {:else if status === "renamed"}
    <span
      aria-label="renamed"
      class="inline-flex h-[1.0625rem] w-[1.0625rem] shrink-0 items-center justify-center rounded-[0.25rem] bg-[#ffc658] text-[#0c0d0c]"
    >
      <CornerUpRight class="h-2.5 w-2.5" strokeWidth={2.5} />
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
    <div class="zavod-diff-card-head flex items-center gap-2">
      <button
        type="button"
        onclick={() => toggleExpanded(file)}
        class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.25rem] text-[#aaa9a2] transition-colors hover:bg-[#30302d] hover:text-[#ecece7] cursor-pointer"
        aria-label="Toggle diff patch"
        aria-expanded={open}
      >
        {#if open}
          <ChevronDown class="h-3.5 w-3.5" />
        {:else}
          <ChevronRight class="h-3.5 w-3.5" />
        {/if}
      </button>

      <button
        type="button"
        onclick={() => toggleExpanded(file)}
        class="min-w-0 flex-1 truncate text-left font-mono text-[0.78125rem] cursor-pointer {file.status ===
        'deleted'
          ? 'line-through text-[#ff766e]'
          : 'text-[#ecebe6]'}"
      >{#if parts.dir}<span class={file.status === "deleted" ? "text-[#ff766e]/75" : "text-[#8e8e88]"}>{parts.dir}</span>{/if}<strong class="font-semibold {file.status === 'deleted' ? 'text-[#ff766e]' : 'text-[#ecebe6]'}">{parts.name}</strong></button>

      <div class="zavod-delta flex shrink-0 items-center gap-1.5">
        {#if file.staged}
          <Badge tone="accent">staged</Badge>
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
            class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.3125rem] text-[#8e8e88] transition-colors hover:bg-[#30302d] hover:text-[#ecece7] cursor-pointer"
          >
            <History class="h-3.5 w-3.5" />
          </button>
        </Tooltip>
      {/if}

      <Tooltip
        text={file.oldPath && file.oldPath !== file.path
          ? `Open file ${file.path} (renamed from ${file.oldPath})`
          : file.status === "deleted"
            ? shortLeftRef
              ? `Открыть удалённый файл (${shortLeftRef})`
              : `Deleted file ${file.path}`
            : `Open file ${file.path}`}
        placement="left"
      >
        <button
          type="button"
          data-file-viewer-key={key}
          onclick={(event) => openFile(file, event.currentTarget)}
          aria-label="Open file {file.path}"
          class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.3125rem] text-[#aaa9a2] transition-colors hover:bg-[#30302d] hover:text-[#ecece7] cursor-pointer"
        >
          <FileText class="h-3.5 w-3.5" />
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
  class="zavod-wide-changes flex h-full min-h-0 flex-col bg-[#10100f] text-[#ecece7]"
>
  <!-- Top 50px review header -->
  <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-2 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4">
    <div class="flex min-w-0 items-center gap-2">
      {#if files.length > 0}
        <button
          bind:this={treeToggleBtnEl}
          type="button"
          data-testid="changes-tree-toggle-btn"
          aria-label={treeVisible ? "Скрыть панель файлов" : "Показать панель файлов"}
          aria-expanded={treeVisible}
          aria-controls={treeRegionId}
          onclick={toggleTree}
          class="zavod-review-btn inline-flex h-7 w-7 shrink-0 items-center justify-center p-0"
        >
          {#if treeVisible}
            <PanelLeftClose class="h-3.5 w-3.5" />
          {:else}
            <PanelLeft class="h-3.5 w-3.5" />
          {/if}
        </button>
      {/if}
      {#if onClose}
        <button
          type="button"
          data-testid="changes-back-btn"
          onclick={onClose}
          aria-label="Back to Work"
          class="inline-flex min-w-0 items-center gap-2 rounded-[0.375rem] py-1 pr-2 text-[0.9375rem] font-[550] text-[#ecece7] transition-colors hover:text-white cursor-pointer"
        >
          <ArrowLeft class="h-4 w-4 shrink-0 text-[#aaa9a2]" />
          <span class="truncate">{headerTitle}</span>
          {#if headerBranch}
            <span class="shrink-0 font-normal text-[#8e8e88]">/</span>
            <span class="truncate font-normal text-[#b4b2aa]">{headerBranch}</span>
          {/if}
        </button>
      {:else}
        <span class="inline-flex min-w-0 items-center gap-2 text-[0.9375rem] font-[550] text-[#ecece7]">
          <span class="truncate">{headerTitle}</span>
          {#if headerBranch}
            <span class="shrink-0 font-normal text-[#8e8e88]">/</span>
            <span class="truncate font-normal text-[#b4b2aa]">{headerBranch}</span>
          {/if}
        </span>
      {/if}
    </div>

    <div class="flex shrink-0 items-center gap-1.5">
      <select
        bind:this={filterSelectEl}
        data-testid="changes-project-filter"
        data-changes-focus-fallback="true"
        aria-label="Filter diff by project"
        value={projectFilter}
        onchange={handleProjectFilterChange}
        class="max-w-[11.25rem] truncate rounded-[0.375rem] border-0 bg-transparent px-2 py-[0.3125rem] text-[0.75rem] text-[#aaa9a2] transition-colors hover:bg-[#20201e] hover:text-[#ecece7] focus:outline-none cursor-pointer"
      >
        <option value="" class="bg-[#171716] text-[#ecece7]">Все проекты</option>
        {#each session.projects as proj (proj.bindingId ?? `${proj.name}:${proj.canonicalPath}`)}
          <option value={proj.name} class="bg-[#171716] text-[#ecece7]">{proj.name}</option>
        {/each}
        {#each linkedWorktrees as wt (wt.path)}
          <option value={wt.name} class="bg-[#171716] text-[#ecece7]">
            {wt.branch ? `${wt.parentName} · ${wt.branch}` : wt.name}
          </option>
        {/each}
      </select>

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
        aria-label={backgroundSyncStatus ? backgroundSyncStatus.label : "Refresh changes"}
        title={backgroundSyncStatus ? backgroundSyncStatus.label : "Обновить изменения"}
        class="zavod-review-btn inline-flex h-7 w-7 items-center justify-center p-0 {diffView.loadingCurrentRevision
          ? 'opacity-45 cursor-not-allowed'
          : ''}"
      >
        <RefreshCw class="h-3.5 w-3.5 {diffView.loading || backgroundSyncStatus ? 'animate-spin' : ''}" />
      </button>

      {#if onClose}
        <button
          type="button"
          data-testid="changes-close-btn"
          onclick={onClose}
          aria-label="Close changes"
          class="zavod-review-btn inline-flex h-7 w-7 items-center justify-center p-0"
        >
          <X class="h-4 w-4" />
        </button>
      {/if}
    </div>
  </div>

  <!-- Diff scope bar (Working tree / Branch commits / Full branch / Single commit) -->
  {#if hasGitProject}
    <div
      data-testid="changes-scope-bar"
      class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4 py-1.5 text-[0.75rem]"
    >
      <div
        role="group"
        aria-label="Режим диффа"
        data-testid="changes-mode-switcher"
        class="inline-flex flex-wrap items-center rounded-[0.4375rem] border border-white/[0.08] bg-[#161615] p-0.5"
      >
        <button
          type="button"
          data-testid="changes-mode-working"
          aria-pressed={diffMode === "working"}
          onclick={() => selectDiffMode("working")}
          class="rounded-[0.3125rem] px-2.5 py-1 text-[0.71875rem] transition-colors cursor-pointer {diffMode ===
          'working'
            ? 'bg-[#262624] font-medium text-[#ecebe6]'
            : 'text-[#8e8e88] hover:text-[#d6d5cf]'}"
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
            ? 'bg-[#262624] font-medium text-[#ecebe6]'
            : 'text-[#8e8e88] hover:text-[#d6d5cf]'}"
        >
          <span>Коммиты</span>
          {#if branchAheadCount > 0}
            <span
              data-testid="changes-ahead-count"
              class="rounded-full bg-white/[0.08] px-1.5 py-0.2 text-[0.65625rem] tabular-nums text-[#cfcec8]"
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
            ? 'bg-[#262624] font-medium text-[#ecebe6]'
            : 'text-[#8e8e88] hover:text-[#d6d5cf]'}"
        >
          Вся ветка
        </button>
      </div>

      <div class="flex min-w-0 items-center gap-2 max-sm:w-full">
        {#if (branchCommits.length > 0 || selectedCommitMissing) && (diffMode === "commits" || diffMode === "commit")}
          <select
            data-testid="changes-commit-select"
            aria-label="Выбрать коммит ветки"
            value={diffMode === "commit" ? selectedCommit : ""}
            onchange={handleCommitSelectChange}
            class="max-w-[18rem] max-sm:w-full max-sm:max-w-none truncate rounded-[0.375rem] border border-white/[0.09] bg-[#171716] px-2 py-1 font-mono text-[0.71875rem] text-[#dcdbd4] focus:border-[#4fd69c] focus:outline-none cursor-pointer"
          >
            <option value="" class="bg-[#171716] text-[#ecece7]">
              Все коммиты ({branchBaseRef ? `${branchBaseRef}..HEAD` : "ветка"})
            </option>
            {#if selectedCommitMissing}
              <option value={selectedCommit} class="bg-[#171716] text-[#ecece7]">
                {formatShortRef(selectedCommit)} · выбранный коммит
              </option>
            {/if}
            {#each branchCommits as commit (commit.sha)}
              <option value={commit.sha} class="bg-[#171716] text-[#ecece7]">
                {commit.shortSha} · {commit.subject}
              </option>
            {/each}
          </select>
        {:else if branchBaseRef && diffMode !== "working"}
          <span
            data-testid="changes-range-label"
            class="truncate font-mono text-[0.6875rem] text-[#8e8e88]"
          >
            {diffMode === "branch"
              ? `${branchBaseRef}..working`
              : `${branchBaseRef}..HEAD`}
          </span>
        {/if}
      </div>
    </div>
  {/if}

  <!-- Compact stats & expand/collapse bar -->
  {#if files.length > 0}
    <div class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4 py-2 text-[0.75rem]">
      <div
        data-testid="changes-summary-bar"
        class="zavod-delta flex flex-wrap items-center gap-2 text-[#aaa9a2]"
      >
        <span class="tabular-nums text-[#ecece7]">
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
          <Badge tone="accent">{summaryCounts.stagedEntries} staged</Badge>
        {/if}
        {#if summaryCounts.unstagedEntries > 0 && summaryCounts.stagedEntries > 0}
          <Badge tone="warning">{summaryCounts.unstagedEntries} unstaged</Badge>
        {/if}
        {#if summaryCounts.untrackedEntries > 0}
          <Badge tone="neutral">{summaryCounts.untrackedEntries} untracked</Badge>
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

      <div class="flex items-center">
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
            class="inline-flex h-7 w-7 items-center justify-center rounded-[0.375rem] text-[#9c9b95] transition-colors hover:bg-[#1c1d1b] hover:text-[#ecebe6] cursor-pointer"
          >
            {#if hasExpandedVisible}
              <ChevronsDownUp class="h-3.5 w-3.5" />
            {:else}
              <ChevronsUpDown class="h-3.5 w-3.5" />
            {/if}
          </button>
        </Tooltip>
      </div>
    </div>
  {/if}

  <!-- Status & focus-loss notices -->
  {#if diffView.notice || statusBanner}
    <div
      data-testid="changes-status-region"
      class="shrink-0 max-h-[min(10rem,40%)] overflow-y-auto overscroll-contain border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4 py-2 space-y-2"
    >
      {#if diffView.notice}
        <div
          role="status"
          data-testid="changes-focus-loss-notice"
          class="flex flex-wrap items-center justify-between gap-2 rounded-[0.5rem] border border-[rgba(255,255,255,0.095)] bg-[#1c1c1a] px-3 py-2 text-xs text-[#ecece7]"
        >
          <span class="min-w-0 flex-1 [overflow-wrap:anywhere]">{diffView.notice}</span>
          <Button
            variant="ghost"
            size="xs"
            onclick={() => inspector.changes.setNotice(null)}
          >
            Dismiss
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
        aria-label="Changed files navigation"
        class="zavod-changes-tree flex min-h-0 flex-col {isNarrow
          ? 'is-overlay'
          : 'bg-[#10100f]'}"
      >
        <div class="mb-2 flex items-center gap-1.5">
          <input
            type="text"
            data-testid="changes-path-filter"
            aria-label="Filter changed paths"
            value={pathFilter}
            oninput={handlePathFilterInput}
            placeholder="Имя или путь"
            class="min-w-0 flex-1 rounded-[0.375rem] border border-[rgba(255,255,255,0.095)] bg-[#171716] px-2.5 py-1 text-[0.75rem] text-[#ecece7] placeholder:text-[#73716a] focus:border-[#4fd69c] focus:outline-none"
          />
          <div
            role="group"
            aria-label="Режим списка файлов"
            class="inline-flex shrink-0 items-center rounded-[0.375rem] border border-[rgba(240,236,224,0.08)] bg-[#141413] p-[1px]"
          >
            <button
              type="button"
              data-testid="changes-view-mode-btn"
              onclick={() => setNavMode("tree")}
              aria-pressed={navViewMode === "tree"}
              aria-label="Дерево файлов"
              class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] transition-colors cursor-pointer {navViewMode ===
              'tree'
                ? 'bg-[#1c1d1b] text-[#ecebe6]'
                : 'bg-transparent text-[#8e8e88] hover:text-[#ecebe6]'}"
            >
              <ListTree class="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              data-testid="changes-view-mode-list-btn"
              onclick={() => setNavMode("list")}
              aria-pressed={navViewMode === "list"}
              aria-label="Плоский список"
              class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] transition-colors cursor-pointer {navViewMode ===
              'list'
                ? 'bg-[#1c1d1b] text-[#ecebe6]'
                : 'bg-transparent text-[#8e8e88] hover:text-[#ecebe6]'}"
            >
              <List class="h-3.5 w-3.5" />
            </button>
          </div>
        </div>

        <div class="min-h-0 flex-1 overflow-y-auto space-y-0.5 text-[0.8125rem] zavod-changes-scroll">
          {#if visibleFiles.length === 0}
            <div class="px-2 py-4 text-center text-[0.75rem] text-[#aaa9a2]">
              Нет совпадений
            </div>
          {:else if navViewMode === "tree"}
            {#each navTreeRows as row (row.kind === "dir" ? `d:${row.key}` : `f:${row.key}`)}
              {#if row.kind === "dir"}
                {@const isCollapsed = Boolean(collapsedDirs[row.key])}
                <button
                  type="button"
                  onclick={() => toggleDir(row.key)}
                  style="padding-left: {row.depth * 12 + 8}px;"
                  class="zavod-tree-folder flex w-full items-center gap-1.5 py-1.5 pr-2 text-left"
                >
                  {#if isCollapsed}
                    <ChevronRight class="h-3 w-3 shrink-0 text-[#bbb]" />
                  {:else}
                    <ChevronDown class="h-3 w-3 shrink-0 text-[#bbb]" />
                  {/if}
                  <Folder class="h-3.5 w-3.5 shrink-0 text-[#aaa9a2]" />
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
                  class="zavod-tree-file flex w-full items-center gap-1.5 pr-2.5 text-left"
                >
                  {@render fileGlyph(file.path, file.status === "deleted")}
                  <span
                    class="min-w-0 flex-1 truncate {file.status === 'deleted'
                      ? 'line-through text-[#ff766e]'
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
                      ? 'line-through text-[#ff766e]'
                      : ''}"
                  >
                    {parts.name}
                  </div>
                  {#if parts.dir}
                    <div class="truncate text-[0.6875rem] text-[#8e8e88]">{parts.dir}</div>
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

    <!-- Right continuous diff cards pane -->
    <div
      bind:this={listScrollEl}
      data-testid="changes-scroll-list"
      onscroll={handleListScroll}
      class="zavod-changes-reader min-h-0 flex-1 overflow-y-auto overflow-x-hidden space-y-3 bg-[#10100f] zavod-changes-scroll"
    >
      {#if currentDiff && files.length === 0 && !diffView.loading && !diffView.error && !diffView.stale}
        {#if currentDiff.truncated || currentDiff.nextCursor}
          <div
            data-testid="changes-empty-incomplete"
            class="rounded-[0.6875rem] border border-status-warning/35 bg-status-warning-soft px-4 py-6 text-center text-xs text-status-warning"
          >
            Diff response was truncated before listing files. Refresh to inspect changes.
          </div>
        {:else if filteredProjects.length > 0 && !hasGitProject}
          <div
            data-testid="changes-git-unavailable"
            class="rounded-[0.6875rem] bg-[#1c1c1a] px-4 py-8 text-center text-xs text-[#aaa9a2]"
          >
            Git diff unavailable — attached directory is not a Git repository.
          </div>
        {:else}
          <div
            data-testid="changes-empty-clean"
            class="rounded-[0.6875rem] bg-[#1c1c1a] px-4 py-8 text-center text-xs text-[#aaa9a2] space-y-3"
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
                class="inline-flex items-center gap-1.5 rounded-[0.375rem] border border-white/[0.1] bg-[#242422] px-3 py-1.5 text-[0.75rem] text-[#ecebe6] transition-colors hover:bg-[#30302d] cursor-pointer"
              >
                Показать коммиты ветки ({branchAheadCount})
              </button>
            {/if}
          </div>
        {/if}
      {:else if files.length > 0 && visibleFiles.length === 0}
        <div class="rounded-[0.6875rem] bg-[#1c1c1a] px-4 py-6 text-center text-xs text-[#aaa9a2]">
          No changed paths match "{pathFilter.trim()}".
        </div>
      {:else}
        {#each visibleFiles as file (fileKeyFor(file))}
          {@render diffCard(file)}
        {/each}

        {#if currentDiff?.nextCursor || currentDiff?.truncated || diffView.hasTruncatedPatches || diffView.pages > 1}
          <div class="pt-1 text-center space-y-1.5">
            {#if currentDiff?.nextCursor}
              <Button
                variant="secondary"
                size="xs"
                data-testid="changes-load-more-btn"
                onclick={loadMoreDiff}
                disabled={diffView.loading || diffView.loadingMore || diffView.stale || diffView.cursorShifted}
              >
                {diffView.loadingMore ? "Loading more..." : "Load more changes"}
              </Button>
            {/if}
            {#if currentDiff?.truncated}
              <span
                data-testid="changes-truncated-notice"
                class="block text-[0.6875rem] text-status-warning"
              >
                Diff output truncated to size limit on one or more pages.
              </span>
            {:else if diffView.hasTruncatedPatches}
              <span
                data-testid="changes-truncated-patches-notice"
                class="block text-[0.6875rem] text-[#aaa9a2]"
              >
                One or more file patches were truncated to size limit.
              </span>
            {/if}
            {#if (currentDiff?.nextCursor || diffView.pages > 1) && !diffView.cursorShifted}
              <p
                data-testid="changes-pagination-note"
                class="text-[0.6875rem] text-[#aaa9a2]"
              >
                Files can be missed if the list changes between pages. Use Refresh changes above to reload from the start.
              </p>
            {/if}
          </div>
        {/if}
      {/if}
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
    outline: 2px solid #4fd69c;
    outline-offset: -2px;
  }

  .zavod-review-btn {
    border: 0;
    border-radius: 0.375rem;
    padding: 0.3125rem 0.625rem;
    background: #20201e;
    color: #ecece7;
    cursor: pointer;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-review-btn:hover {
    background: #30302d;
  }

  .zavod-delta {
    white-space: nowrap;
    font-family: var(--font-sans);
    font-size: 0.75rem;
    line-height: 1.25rem;
    font-variant-numeric: tabular-nums;
  }

  .zavod-delta-add {
    color: #4fd69c;
  }

  .zavod-delta-del {
    color: #ff766e;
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
    grid-template-columns: minmax(275px, 36%) minmax(0, 1fr);
  }

  .zavod-changes-backdrop {
    position: absolute;
    inset: 0;
    background: rgba(0, 0, 0, 0.35);
    z-index: 2;
  }

  .zavod-changes-tree {
    height: 100%;
    width: 100%;
    flex-shrink: 0;
    padding: 0.625rem;
    border-right: 1px solid rgba(255, 255, 255, 0.095);
    box-sizing: border-box;
    overflow-anchor: none;
  }

  .zavod-changes-tree.is-overlay {
    position: absolute;
    inset: 0 auto 0 0;
    width: min(21.875rem, 100%);
    height: 100%;
    max-height: none;
    background: #151514;
    box-shadow: 6px 0 24px rgba(0, 0, 0, 0.45);
    z-index: 3;
    border-right: 1px solid rgba(255, 255, 255, 0.095);
    border-bottom: 0;
  }

  .zavod-changes-reader {
    padding: 0.875rem 1rem 2.25rem;
    min-width: 0;
    box-sizing: border-box;
    overscroll-behavior: contain;
    overflow-anchor: none;
  }

  @container (min-width: 700px) {
    .zavod-changes-reader {
      padding: 1.125rem;
    }
  }

  .zavod-tree-folder {
    border: 0;
    border-radius: 0.25rem;
    background: transparent;
    color: #aaa9a2;
    font-size: 0.75rem;
    cursor: pointer;
    overflow-wrap: anywhere;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-tree-folder:hover {
    background: #20201e;
    color: #ecece7;
  }

  .zavod-tree-file {
    border: 0;
    border-radius: 0.25rem;
    background: transparent;
    padding-block: 0.4375rem;
    color: #ecece7;
    cursor: pointer;
    overflow-wrap: anywhere;
    transition: background-color 120ms ease;
  }

  .zavod-tree-file:hover {
    background: #20201e;
  }

  .zavod-tree-file[aria-current="true"] {
    background: #20201e;
    color: #ecebe6;
  }

  .zavod-diff-card {
    overflow: hidden;
    border-radius: 0.5rem;
    border: 1px solid rgba(255, 255, 255, 0.08);
    background: #10100f;
    transition: border-color 120ms ease;
  }

  .zavod-diff-card.is-selected {
    border-color: rgba(240, 236, 224, 0.16);
  }

  .zavod-diff-card-head {
    background: #171716;
    padding: 0.5rem 0.625rem;
  }

  .zavod-diff-card > :global(div:nth-child(2)) {
    border-top: 1px solid rgba(255, 255, 255, 0.08);
    background: #10100f;
  }

  .zavod-changes-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
