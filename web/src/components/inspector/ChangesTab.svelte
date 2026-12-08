<script lang="ts">
  import {
    ArrowLeft,
    ChevronDown,
    ChevronRight,
    ChevronsDownUp,
    ChevronsUpDown,
    CornerUpRight,
    FileCode,
    FileText,
    Folder,
    FolderTree,
    List,
    Minus,
    Plus,
    RefreshCw,
    X,
  } from "lucide-svelte";
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import {
    matchesDiffPathFilter,
    projectRootKey,
    summarizeDiffFiles,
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
    onOpenFile?: (request: OpenDiffFileRequest) => void;
    onClose?: () => void;
  }

  let {
    session,
    inspector,
    active = true,
    overlayMode = false,
    onOpenFile,
    onClose,
  }: Props = $props();

  let listScrollEl = $state<HTMLDivElement | null>(null);
  let filterSelectEl = $state<HTMLSelectElement | null>(null);
  let refreshButtonEl = $state<HTMLButtonElement | null>(null);
  let selectedFileKey = $state<string | null>(null);
  let collapsedDirs = $state<Record<string, boolean>>({});
  let explicitListInOverlay = $state(false);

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

  let filteredProjects = $derived(
    session.projects.filter((project) => !projectFilter || project.name === projectFilter),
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
    JSON.stringify([
      session.activeNodeId ?? "",
      session.activeSessionId ?? "",
      projectFilter,
      diffProjects,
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
          revision: session.workspaceRevision,
        }
      : null,
  );
  let diffView = $derived(inspector.changes.getView(diffScope));
  let currentDiff = $derived(diffView.data);
  let files = $derived(currentDiff?.files ?? []);
  let visibleFiles = $derived(
    pathFilter.trim()
      ? files.filter((file) => matchesDiffPathFilter(file, pathFilter))
      : files,
  );
  let summaryCounts = $derived(summarizeDiffFiles(visibleFiles));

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

  let headerTitle = $derived.by(() => {
    if (projectFilter) return projectFilter;
    if (filteredProjects.length === 1) return filteredProjects[0]!.name;
    return "Изменения";
  });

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

  let statusBanner = $derived.by(() => {
    if (diffView.stale) {
      const reason = diffView.staleReason;
      return {
        testId: "changes-stale-banner",
        role: "status" as const,
        tone: diffView.error ? ("danger" as const) : ("warning" as const),
        staleReason: reason ?? undefined,
        cursorShifted: diffView.cursorShifted ? "true" : undefined,
        headline:
          reason === "refreshing"
            ? "Showing previous diff while refreshing..."
            : reason === "refresh_failed"
              ? "Showing previous diff. Refresh failed."
              : "Changes may be outdated — refreshing soon...",
        detail: diffView.error,
        actionLabel:
          reason === "refreshing"
            ? null
            : diffView.cursorShifted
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
    inspector.changes.reconcileProjectFilter(
      session.activeNodeId,
      session.activeSessionId,
    );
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
    inspector.changes.setProjectFilter(
      nodeId,
      sessionId,
      (event.currentTarget as HTMLSelectElement).value,
    );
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

  function toggleViewMode(): void {
    setNavMode(navViewMode === "list" ? "tree" : "list");
  }

  function toggleDir(dirKey: string): void {
    collapsedDirs = { ...collapsedDirs, [dirKey]: !collapsedDirs[dirKey] };
  }

  function selectNavFile(file: DiffFile): void {
    const key = fileKeyFor(file);
    selectedFileKey = key;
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

  function openFile(
    file: DiffFile,
    triggerEl: HTMLElement | null,
    targetLine: FileLineTarget | null = null,
  ): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.setNotice(null);

    if (file.status === "deleted") {
      inspector.changes.setNotice(
        `File ${file.path} was deleted in this diff; its previous version is not available via current file read.`,
      );
      return;
    }

    const project = session.projects.find((p) => p.name === file.projectName);
    if (!project) {
      inspector.changes.setNotice(
        `Project "${file.projectName}" is no longer attached — target file ${file.path} is unavailable.`,
      );
      return;
    }

    const reqPath = `${project.canonicalPath.replace(/\/+$/, "")}/${file.path}`;
    const root = buildProjectRootIdentity(nodeId, activeNodeEpoch, sessionId, project);
    const key = fileKeyFor(file);
    const effectiveTargetLine =
      targetLine ??
      (file.staged
        ? { line: 1, sourceSide: "staged_index" as const }
        : null);

    if (onOpenFile) {
      onOpenFile({
        nodeId,
        sessionId,
        fileKey: key,
        requestedPath: reqPath,
        filePath: file.path,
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
      file.path,
      {
        root,
        targetLine: effectiveTargetLine,
      },
    );
  }
</script>

{#snippet statusGlyph(status: DiffFile["status"])}
  {#if status === "added" || status === "untracked"}
    <span
      aria-label={status}
      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[4px] bg-[#173329] text-[#77d6a7]"
    >
      <Plus class="h-2.5 w-2.5" strokeWidth={2.5} />
    </span>
  {:else if status === "deleted"}
    <span
      aria-label="deleted"
      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[4px] bg-[#372120] text-[#e69a90]"
    >
      <Minus class="h-2.5 w-2.5" strokeWidth={2.5} />
    </span>
  {:else if status === "renamed"}
    <span
      aria-label="renamed"
      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[4px] bg-[rgba(227,163,59,0.16)] text-[#e3a33b]"
    >
      <CornerUpRight class="h-2.5 w-2.5" strokeWidth={2.25} />
    </span>
  {/if}
{/snippet}

{#snippet diffCard(file: DiffFile)}
  {@const key = fileKeyFor(file)}
  {@const open = Boolean(expandedPaths[key])}
  {@const selected = selectedFileKey === key}
  {@const parts = splitPathParts(file.path)}
  <div
    data-diff-card-key={key}
    class="zavod-diff-card {selected ? 'is-selected' : ''}"
    onfocusin={() => handleFileRowFocus(file)}
  >
    <div class="zavod-diff-card-head flex items-center gap-2">
      <button
        type="button"
        onclick={() => toggleExpanded(file)}
        class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] text-[#aaa9a2] transition-colors hover:bg-[#30302d] hover:text-[#ecece7] cursor-pointer"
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
        class="min-w-0 flex-1 truncate text-left font-mono text-[12.5px] cursor-pointer {file.status ===
        'deleted'
          ? 'line-through text-[#e69a90]'
          : 'text-[#ecece7]'}"
      >
        {#if parts.dir}
          <span class={file.status === "deleted" ? "text-[#e69a90]/75" : "text-[#aaa9a2]"}>
            {parts.dir}
          </span>
        {/if}
        <span class="font-[550]">{parts.name}</span>
      </button>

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

      <Tooltip
        text={file.oldPath && file.oldPath !== file.path
          ? `Open file ${file.path} (renamed from ${file.oldPath})`
          : file.status === "deleted"
            ? `Deleted file ${file.path}`
            : `Open file ${file.path}`}
        placement="left"
      >
        <button
          type="button"
          data-file-viewer-key={key}
          onclick={(event) => openFile(file, event.currentTarget)}
          aria-label="Open file {file.path}"
          class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[5px] text-[#aaa9a2] transition-colors hover:bg-[#30302d] hover:text-[#ecece7] cursor-pointer"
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
        onOpenLine={(targetFile, targetLine, triggerEl) =>
          openFile(targetFile, triggerEl, targetLine)}
      />
    {/if}
  </div>
{/snippet}

<div class="zavod-wide-changes flex h-full min-h-0 flex-col bg-[#10100f] text-[#ecece7]">
  <!-- Top 50px header matching #wideK .review -->
  <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-2 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4">
    <div class="flex min-w-0 items-center gap-2">
      {#if onClose}
        <button
          type="button"
          data-testid="changes-back-btn"
          onclick={onClose}
          aria-label="Back to Work"
          class="inline-flex min-w-0 items-center gap-2 rounded-[6px] py-1 pr-2 text-[15px] font-[550] text-[#ecece7] transition-colors hover:text-white cursor-pointer"
        >
          <ArrowLeft class="h-4 w-4 shrink-0 text-[#aaa9a2]" />
          <span class="truncate">{headerTitle}</span>
        </button>
      {:else}
        <span class="truncate text-[15px] font-[550] text-[#ecece7]">{headerTitle}</span>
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
        class="max-w-[180px] truncate rounded-[6px] border-0 bg-[#20201e] px-2.5 py-[5px] text-[12px] text-[#ecece7] transition-colors hover:bg-[#30302d] focus:outline-none cursor-pointer"
      >
        <option value="">All attached projects</option>
        {#each session.projects as proj (proj.bindingId ?? `${proj.name}:${proj.canonicalPath}`)}
          <option value={proj.name}>{proj.name}</option>
        {/each}
      </select>

      <button
        bind:this={refreshButtonEl}
        type="button"
        data-testid="changes-refresh-btn"
        data-changes-focus-fallback="true"
        onclick={refreshDiff}
        aria-disabled={diffView.loadingCurrentRevision ? "true" : undefined}
        aria-label="Refresh changes"
        class="zavod-review-btn inline-flex h-7 w-7 items-center justify-center p-0 {diffView.loadingCurrentRevision
          ? 'opacity-45 cursor-not-allowed'
          : ''}"
      >
        <RefreshCw class="h-3.5 w-3.5 {diffView.loading ? 'animate-spin' : ''}" />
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

  <!-- Compact stats & expand/collapse bar -->
  {#if files.length > 0}
    <div class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[rgba(255,255,255,0.095)] bg-[#10100f] px-4 py-2 text-[12px]">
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
          <span data-testid="changes-incomplete-badge">
            <Badge tone="warning">incomplete</Badge>
          </span>
        {/if}
      </div>

      <div class="flex items-center gap-[5px]">
        <button
          type="button"
          data-testid="changes-expand-all-btn"
          onclick={expandAllVisible}
          aria-label="Expand all diffs"
          class="zavod-review-btn inline-flex items-center gap-1 text-[12px]"
        >
          <ChevronsUpDown class="h-3 w-3" />
          Expand
        </button>
        <button
          type="button"
          data-testid="changes-collapse-all-btn"
          onclick={collapseAll}
          aria-label="Collapse all diffs"
          class="zavod-review-btn inline-flex items-center gap-1 text-[12px]"
        >
          <ChevronsDownUp class="h-3 w-3" />
          Collapse
        </button>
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
          class="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-[rgba(255,255,255,0.095)] bg-[#1c1c1a] px-3 py-2 text-xs text-[#ecece7]"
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
          class="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border {statusBanner.tone === 'danger'
            ? 'border-status-danger/35 bg-status-danger-soft text-status-danger'
            : 'border-status-warning/35 bg-status-warning-soft text-status-warning'} px-3 py-2 text-xs"
        >
          <div class="min-w-0 flex-1 space-y-0.5">
            <div class="[overflow-wrap:anywhere]">{statusBanner.headline}</div>
            {#if statusBanner.detail}
              <div class="text-[11px] opacity-90 [overflow-wrap:anywhere]">{statusBanner.detail}</div>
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

  <!-- Two-pane body (#wideBodyK .pair: minmax(275px, 36%) minmax(0, 1fr) on >=660px) -->
  <div class="zavod-changes-pair {files.length > 0 ? 'has-tree' : ''}">
    {#if files.length > 0}
      <!-- Left file tree / flat list pane -->
      <aside
        aria-label="Changed files navigation"
        class="zavod-changes-tree flex min-h-0 flex-col bg-[#10100f]"
      >
        <div class="mb-2 flex items-center gap-1.5">
          <input
            type="text"
            data-testid="changes-path-filter"
            aria-label="Filter changed paths"
            value={pathFilter}
            oninput={handlePathFilterInput}
            placeholder="Имя или путь"
            class="min-w-0 flex-1 rounded-[6px] border border-[rgba(255,255,255,0.095)] bg-[#171716] px-2.5 py-1 text-[12px] text-[#ecece7] placeholder:text-[#73716a] focus:border-[#4fd69c] focus:outline-none"
          />
          <button
            type="button"
            data-testid="changes-view-mode-btn"
            onclick={toggleViewMode}
            aria-pressed={navViewMode === "tree"}
            aria-label={navViewMode === "list" ? "Switch to tree view" : "Switch to flat list"}
            class="zavod-review-btn inline-flex h-7 w-7 shrink-0 items-center justify-center p-0"
          >
            {#if navViewMode === "list"}
              <FolderTree class="h-3.5 w-3.5" />
            {:else}
              <List class="h-3.5 w-3.5" />
            {/if}
          </button>
        </div>

        <div class="min-h-0 flex-1 overflow-y-auto space-y-0.5 text-[13px] zavod-changes-scroll">
          {#if visibleFiles.length === 0}
            <div class="px-2 py-4 text-center text-[12px] text-[#aaa9a2]">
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
                {@const selected = selectedFileKey === row.key}
                <button
                  type="button"
                  aria-current={selected ? "true" : undefined}
                  onclick={() => selectNavFile(file)}
                  style="padding-left: {row.depth * 12 + 12}px;"
                  class="zavod-tree-file flex w-full items-center gap-1.5 pr-2.5 text-left"
                >
                  <FileCode
                    class="h-3.5 w-3.5 shrink-0 {selected
                      ? 'text-[#4fd69c]'
                      : file.status === 'deleted'
                        ? 'text-[#e69a90]/75'
                        : 'text-[#aaa9a2]'}"
                  />
                  <span
                    class="min-w-0 flex-1 truncate {file.status === 'deleted'
                      ? 'line-through text-[#e69a90]'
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
              {@const selected = selectedFileKey === key}
              {@const parts = splitPathParts(file.path)}
              <button
                type="button"
                aria-current={selected ? "true" : undefined}
                onclick={() => selectNavFile(file)}
                class="zavod-tree-file flex w-full items-start gap-1.5 px-2.5 text-left"
              >
                <FileCode
                  class="mt-0.5 h-3.5 w-3.5 shrink-0 {selected
                    ? 'text-[#4fd69c]'
                    : 'text-[#aaa9a2]'}"
                />
                <div class="min-w-0 flex-1">
                  <div
                    class="truncate {file.status === 'deleted'
                      ? 'line-through text-[#e69a90]'
                      : ''}"
                  >
                    {parts.name}
                  </div>
                  {#if parts.dir}
                    <div class="truncate text-[11px] text-[#aaa9a2]">{parts.dir}</div>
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

    <!-- Right continuous diff cards pane (#wideBodyK .reader) -->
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
            class="rounded-[11px] border border-status-warning/35 bg-status-warning-soft px-4 py-6 text-center text-xs text-status-warning"
          >
            Diff response was truncated before listing files. Refresh to inspect changes.
          </div>
        {:else if filteredProjects.length > 0 && !hasGitProject}
          <div
            data-testid="changes-git-unavailable"
            class="rounded-[11px] bg-[#1c1c1a] px-4 py-8 text-center text-xs text-[#aaa9a2]"
          >
            Git diff unavailable — attached directory is not a Git repository.
          </div>
        {:else}
          <div
            data-testid="changes-empty-clean"
            class="rounded-[11px] bg-[#1c1c1a] px-4 py-8 text-center text-xs text-[#aaa9a2]"
          >
            No local git changes detected.
          </div>
        {/if}
      {:else if files.length > 0 && visibleFiles.length === 0}
        <div class="rounded-[11px] bg-[#1c1c1a] px-4 py-6 text-center text-xs text-[#aaa9a2]">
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
                class="block text-[11px] text-status-warning"
              >
                Diff output truncated to size limit on one or more pages.
              </span>
            {:else if diffView.hasTruncatedPatches}
              <span
                data-testid="changes-truncated-patches-notice"
                class="block text-[11px] text-[#aaa9a2]"
              >
                One or more file patches were truncated to size limit.
              </span>
            {/if}
            {#if (currentDiff?.nextCursor || diffView.pages > 1) && !diffView.cursorShifted}
              <p
                data-testid="changes-pagination-note"
                class="text-[11px] text-[#aaa9a2]"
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
    font-size: 13px;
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
    border-radius: 6px;
    padding: 5px 10px;
    background: #20201e;
    color: #ecece7;
    cursor: pointer;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-review-btn:hover {
    background: #30302d;
  }

  .zavod-review-btn[aria-pressed="true"] {
    background: #21382f;
    color: #82dfb3;
  }

  .zavod-delta {
    white-space: nowrap;
    font-family: var(--font-sans);
    font-size: 12px;
    line-height: 20px;
    font-variant-numeric: tabular-nums;
  }

  .zavod-delta-add {
    color: #77d6a7;
  }

  .zavod-delta-del {
    color: #e69a90;
  }

  .zavod-changes-pair {
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .zavod-changes-tree {
    max-height: 36%;
    width: 100%;
    flex-shrink: 0;
    padding: 10px;
    border-bottom: 1px solid rgba(255, 255, 255, 0.095);
    box-sizing: border-box;
    overflow-anchor: none;
  }

  .zavod-changes-reader {
    padding: 14px 16px 36px;
    min-width: 0;
    box-sizing: border-box;
    overscroll-behavior: contain;
    overflow-anchor: none;
  }

  @container (min-width: 660px) {
    .zavod-changes-pair.has-tree {
      display: grid;
      grid-template-columns: minmax(275px, 36%) minmax(0, 1fr);
    }

    .zavod-changes-tree {
      max-height: none;
      height: 100%;
      border-bottom: 0;
      border-right: 1px solid rgba(255, 255, 255, 0.095);
    }

    .zavod-changes-reader {
      padding: 18px;
    }
  }

  .zavod-tree-folder {
    border: 0;
    border-radius: 4px;
    background: transparent;
    color: #aaa9a2;
    font-size: 12px;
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
    border-radius: 4px;
    background: transparent;
    padding-block: 7px;
    color: #ecece7;
    cursor: pointer;
    overflow-wrap: anywhere;
    transition: background-color 120ms ease;
  }

  .zavod-tree-file:hover {
    background: #20201e;
  }

  .zavod-tree-file[aria-current="true"] {
    background: #282b27;
    box-shadow: inset 2px 0 #4fd69c;
  }

  .zavod-diff-card {
    overflow: hidden;
    border-radius: 8px;
    border: 1px solid rgba(255, 255, 255, 0.08);
    background: #10100f;
    transition: border-color 120ms ease;
  }

  .zavod-diff-card.is-selected {
    border-color: rgba(79, 214, 156, 0.4);
  }

  .zavod-diff-card-head {
    background: #171716;
    padding: 8px 10px;
  }

  /* Exact #wideBodyK diff patch surface, hunk headers (.part), and lines (.ins / .out) */
  .zavod-diff-card > :global(div:nth-child(2)) {
    border-top: 1px solid rgba(255, 255, 255, 0.08);
    background: #10100f;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"]) {
    padding: 0 0 8px;
    font-family: var(--font-mono);
    font-size: 13px;
    line-height: 21px;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"] > [class*="bg-[#161614]"]) {
    margin: 8px 0 0;
    border: 0;
    border-radius: 5px 5px 0 0;
    background: #1c1c1a;
    padding: 6px 10px;
    font-family: var(--font-sans);
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"] > [class*="bg-[#152c22]"]) {
    background: #173329;
    color: #a2e5bd;
    padding-block: 1px;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"] > [class*="bg-[#2e1718]"]) {
    background: #372120;
    color: #efaaa4;
    padding-block: 1px;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"] > [class*="bg-[#152c22]"] [class*="text-[#4fd69c]"]) {
    color: #a2e5bd;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"] > [class*="bg-[#2e1718]"] [class*="text-[#ff766e]"]) {
    color: #efaaa4;
  }

  .zavod-diff-card :global([data-testid="changes-patch-pre"] > div > :is([data-old-line], [data-new-line])) {
    opacity: 0.72;
    font-size: 12px;
    line-height: 21px;
  }

  .zavod-changes-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
