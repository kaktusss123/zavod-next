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
      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[4px] bg-[#4fd69c]/20 text-[#4fd69c]"
    >
      <Plus class="h-2.5 w-2.5" strokeWidth={2.5} />
    </span>
  {:else if status === "deleted"}
    <span
      aria-label="deleted"
      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[4px] bg-[#ff766e]/20 text-[#ff766e]"
    >
      <Minus class="h-2.5 w-2.5" strokeWidth={2.5} />
    </span>
  {:else if status === "renamed"}
    <span
      aria-label="renamed"
      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[4px] bg-[#ffc658]/20 text-[#ffc658]"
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
    class="overflow-hidden rounded-xl border bg-[#121211] transition-colors {selected
      ? 'border-[#4fd69c]/35'
      : 'border-white/[0.07]'}"
    onfocusin={() => handleFileRowFocus(file)}
  >
    <div class="flex items-center gap-2 bg-[#161614] px-3 py-2">
      <button
        type="button"
        onclick={() => toggleExpanded(file)}
        class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded text-[#767670] transition-colors hover:bg-white/[0.06] hover:text-[#ecebe6] cursor-pointer"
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
          ? 'line-through text-[#ff766e]/85'
          : 'text-[#ecebe6]'}"
      >
        {#if parts.dir}
          <span class={file.status === "deleted" ? "text-[#ff766e]/65" : "text-[#999992]"}>
            {parts.dir}
          </span>
        {/if}
        <span class="font-semibold">{parts.name}</span>
      </button>

      <div class="flex shrink-0 items-center gap-1.5">
        {#if file.staged}
          <Badge tone="accent">staged</Badge>
        {/if}
        {#if file.additions > 0}
          <span class="font-mono text-[11.5px] tabular-nums text-[#4fd69c]">
            +{file.additions}
          </span>
        {/if}
        {#if file.deletions > 0}
          <span class="font-mono text-[11.5px] tabular-nums text-[#ff766e]">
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
          class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-[#999992] transition-colors hover:bg-white/[0.06] hover:text-[#ecebe6] cursor-pointer"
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

<div class="@container flex h-full min-h-0 flex-col bg-[#0d0d0c] text-[#ecebe6]">
  <!-- Top 50px header matching changes.png -->
  <div class="flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-2 border-b border-white/[0.07] bg-[#111110] px-3.5">
    <div class="flex min-w-0 items-center gap-2">
      {#if onClose}
        <button
          type="button"
          data-testid="changes-back-btn"
          onclick={onClose}
          aria-label="Back to Work"
          class="inline-flex min-w-0 items-center gap-2 rounded-md py-1 pr-1.5 text-[14px] font-medium text-[#ecebe6] transition-colors hover:text-white cursor-pointer"
        >
          <ArrowLeft class="h-4 w-4 shrink-0 text-[#999992]" />
          <span class="truncate">{headerTitle}</span>
        </button>
      {:else}
        <span class="truncate text-[14px] font-medium text-[#ecebe6]">{headerTitle}</span>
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
        class="max-w-[180px] truncate rounded-md border border-white/[0.08] bg-[#161614] px-2 py-1 text-[12px] text-[#d6d5cf] focus:border-[#4fd69c] focus:outline-none cursor-pointer"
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
        class="inline-flex h-7 w-7 items-center justify-center rounded-md text-[#999992] transition-colors {diffView.loadingCurrentRevision
          ? 'opacity-45 cursor-not-allowed'
          : 'hover:bg-white/[0.06] hover:text-[#ecebe6] cursor-pointer'}"
      >
        <RefreshCw class="h-3.5 w-3.5 {diffView.loading ? 'animate-spin' : ''}" />
      </button>

      {#if onClose}
        <button
          type="button"
          data-testid="changes-close-btn"
          onclick={onClose}
          aria-label="Close changes"
          class="inline-flex h-7 w-7 items-center justify-center rounded-md text-[#999992] transition-colors hover:bg-white/[0.06] hover:text-[#ecebe6] cursor-pointer"
        >
          <X class="h-4 w-4" />
        </button>
      {/if}
    </div>
  </div>

  <!-- Compact stats & expand/collapse bar -->
  {#if files.length > 0}
    <div class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-white/[0.07] bg-[#0f0f0e] px-3.5 py-1.5 text-[12px]">
      <div
        data-testid="changes-summary-bar"
        class="flex flex-wrap items-center gap-2 text-[#999992]"
      >
        <span class="tabular-nums text-[#d6d5cf]">
          {formatRussianFileCount(summaryCounts.uniquePaths)}
        </span>
        {#if aggregateLineStats.canShowLineTotals}
          {#if aggregateLineStats.additions > 0}
            <span class="font-mono text-[12px] tabular-nums text-[#4fd69c]">
              +{aggregateLineStats.additions}
            </span>
          {/if}
          {#if aggregateLineStats.deletions > 0}
            <span class="font-mono text-[12px] tabular-nums text-[#ff766e]">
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

      <div class="flex items-center gap-1">
        <button
          type="button"
          data-testid="changes-expand-all-btn"
          onclick={expandAllVisible}
          aria-label="Expand all diffs"
          class="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] text-[#999992] transition-colors hover:bg-white/[0.06] hover:text-[#ecebe6] cursor-pointer"
        >
          <ChevronsUpDown class="h-3 w-3" />
          Expand
        </button>
        <button
          type="button"
          data-testid="changes-collapse-all-btn"
          onclick={collapseAll}
          aria-label="Collapse all diffs"
          class="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] text-[#999992] transition-colors hover:bg-white/[0.06] hover:text-[#ecebe6] cursor-pointer"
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
      class="shrink-0 max-h-[min(10rem,40%)] overflow-y-auto overscroll-contain border-b border-white/[0.07] bg-[#111110] px-3.5 py-2 space-y-2"
    >
      {#if diffView.notice}
        <div
          role="status"
          data-testid="changes-focus-loss-notice"
          class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-white/[0.1] bg-[#161614] px-3 py-2 text-xs text-[#d6d5cf]"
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
          class="flex flex-wrap items-center justify-between gap-2 rounded-lg border {statusBanner.tone === 'danger'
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

  <!-- Two-pane body on wide desktop (>=620px container), stacked on narrow -->
  <div class="flex min-h-0 flex-1 flex-col @[620px]:flex-row overflow-hidden">
    {#if files.length > 0}
      <!-- Left file tree / flat list pane -->
      <aside
        aria-label="Changed files navigation"
        class="flex max-h-[36%] w-full shrink-0 flex-col border-b border-white/[0.07] bg-[#0d0d0c] @[620px]:max-h-none @[620px]:w-[250px] @[620px]:border-r @[620px]:border-b-0"
      >
        <div class="flex items-center gap-1.5 border-b border-white/[0.05] px-2.5 py-2">
          <input
            type="text"
            data-testid="changes-path-filter"
            aria-label="Filter changed paths"
            value={pathFilter}
            oninput={handlePathFilterInput}
            placeholder="Имя или путь"
            class="min-w-0 flex-1 rounded-md border border-white/[0.1] bg-[#141413] px-2.5 py-1 text-[12px] text-[#ecebe6] placeholder:text-[#666660] focus:border-[#4fd69c] focus:outline-none"
          />
          <button
            type="button"
            data-testid="changes-view-mode-btn"
            onclick={toggleViewMode}
            aria-label={navViewMode === "list" ? "Switch to tree view" : "Switch to flat list"}
            class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-white/[0.08] bg-[#161614] text-[#d6d5cf] transition-colors hover:bg-white/[0.06] hover:text-white cursor-pointer"
          >
            {#if navViewMode === "list"}
              <FolderTree class="h-3.5 w-3.5" />
            {:else}
              <List class="h-3.5 w-3.5" />
            {/if}
          </button>
        </div>

        <div class="min-h-0 flex-1 overflow-y-auto px-1.5 py-1.5 space-y-0.5 text-[12px] zavod-changes-scroll">
          {#if visibleFiles.length === 0}
            <div class="px-2 py-4 text-center text-[11px] text-[#767670]">
              Нет совпадений
            </div>
          {:else if navViewMode === "tree"}
            {#each navTreeRows as row (row.kind === "dir" ? `d:${row.key}` : `f:${row.key}`)}
              {#if row.kind === "dir"}
                {@const isCollapsed = Boolean(collapsedDirs[row.key])}
                <button
                  type="button"
                  onclick={() => toggleDir(row.key)}
                  style="padding-left: {row.depth * 12 + 6}px;"
                  class="flex w-full items-center gap-1.5 rounded-md py-1 pr-2 text-left text-[#999992] transition-colors hover:bg-white/[0.04] hover:text-[#ecebe6] cursor-pointer"
                >
                  {#if isCollapsed}
                    <ChevronRight class="h-3 w-3 shrink-0 text-[#666660]" />
                  {:else}
                    <ChevronDown class="h-3 w-3 shrink-0 text-[#666660]" />
                  {/if}
                  <Folder class="h-3.5 w-3.5 shrink-0 text-[#767670]" />
                  <span class="truncate">{row.label}</span>
                </button>
              {:else if row.file}
                {@const file = row.file}
                {@const selected = selectedFileKey === row.key}
                <button
                  type="button"
                  onclick={() => selectNavFile(file)}
                  style="padding-left: {row.depth * 12 + 12}px;"
                  class="flex w-full items-center gap-1.5 rounded-md py-1 pr-2 text-left transition-colors cursor-pointer {selected
                    ? 'bg-[#162b22] text-[#ecebe6]'
                    : 'text-[#d6d5cf] hover:bg-white/[0.04]'}"
                >
                  <FileCode
                    class="h-3.5 w-3.5 shrink-0 {selected
                      ? 'text-[#4fd69c]'
                      : file.status === 'deleted'
                        ? 'text-[#ff766e]/70'
                        : 'text-[#767670]'}"
                  />
                  <span
                    class="min-w-0 flex-1 truncate {file.status === 'deleted'
                      ? 'line-through text-[#ff766e]/85'
                      : ''}"
                  >
                    {row.label}
                  </span>
                  <span class="flex shrink-0 items-center gap-1 font-mono text-[11px] tabular-nums">
                    {#if file.additions > 0}
                      <span class="text-[#4fd69c]">+{file.additions}</span>
                    {/if}
                    {#if file.deletions > 0}
                      <span class="text-[#ff766e]">−{file.deletions}</span>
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
                onclick={() => selectNavFile(file)}
                class="flex w-full items-start gap-1.5 rounded-md px-2 py-1.5 text-left transition-colors cursor-pointer {selected
                  ? 'bg-[#162b22] text-[#ecebe6]'
                  : 'text-[#d6d5cf] hover:bg-white/[0.04]'}"
              >
                <FileCode class="mt-0.5 h-3.5 w-3.5 shrink-0 text-[#767670]" />
                <div class="min-w-0 flex-1">
                  <div
                    class="truncate {file.status === 'deleted'
                      ? 'line-through text-[#ff766e]/85'
                      : ''}"
                  >
                    {parts.name}
                  </div>
                  {#if parts.dir}
                    <div class="truncate text-[10.5px] text-[#666660]">{parts.dir}</div>
                  {/if}
                </div>
                <span class="flex shrink-0 items-center gap-1 font-mono text-[11px] tabular-nums">
                  {#if file.additions > 0}
                    <span class="text-[#4fd69c]">+{file.additions}</span>
                  {/if}
                  {#if file.deletions > 0}
                    <span class="text-[#ff766e]">−{file.deletions}</span>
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
      class="min-h-0 flex-1 overflow-y-auto overflow-x-hidden p-3.5 space-y-3 bg-[#0d0d0c] zavod-changes-scroll"
    >
      {#if currentDiff && files.length === 0 && !diffView.loading && !diffView.error && !diffView.stale}
        {#if currentDiff.truncated || currentDiff.nextCursor}
          <div
            data-testid="changes-empty-incomplete"
            class="rounded-xl border border-status-warning/35 bg-status-warning-soft px-4 py-6 text-center text-xs text-status-warning"
          >
            Diff response was truncated before listing files. Refresh to inspect changes.
          </div>
        {:else if filteredProjects.length > 0 && !hasGitProject}
          <div
            data-testid="changes-git-unavailable"
            class="rounded-xl border border-white/[0.07] bg-[#161614] px-4 py-8 text-center text-xs text-[#999992]"
          >
            Git diff unavailable — attached directory is not a Git repository.
          </div>
        {:else}
          <div
            data-testid="changes-empty-clean"
            class="rounded-xl border border-white/[0.07] bg-[#161614] px-4 py-8 text-center text-xs text-[#999992]"
          >
            No local git changes detected.
          </div>
        {/if}
      {:else if files.length > 0 && visibleFiles.length === 0}
        <div class="rounded-xl border border-white/[0.07] bg-[#161614] px-4 py-6 text-center text-xs text-[#999992]">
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
                class="block text-[11px] text-[#767670]"
              >
                One or more file patches were truncated to size limit.
              </span>
            {/if}
            {#if (currentDiff?.nextCursor || diffView.pages > 1) && !diffView.cursorShifted}
              <p
                data-testid="changes-pagination-note"
                class="text-[11px] text-[#767670]"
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
  .zavod-changes-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
