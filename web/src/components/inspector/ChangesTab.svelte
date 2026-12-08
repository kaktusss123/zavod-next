<script lang="ts">
  import {
    ChevronDown,
    ChevronRight,
    FileText,
    FolderTree,
    List,
    RefreshCw,
  } from "lucide-svelte";
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import {
    diffStatusTone,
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
    onOpenFile?: (request: OpenDiffFileRequest) => void;
  }

  let { session, inspector, active = true, onOpenFile }: Props = $props();

  let listScrollEl = $state<HTMLDivElement | null>(null);
  let filterSelectEl = $state<HTMLSelectElement | null>(null);
  let refreshButtonEl = $state<HTMLButtonElement | null>(null);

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
  let viewMode = $derived(
    inspector.changes.getViewMode(session.activeNodeId, session.activeSessionId),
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

  interface TreeGroup {
    readonly groupKey: string;
    readonly label: string;
    readonly files: readonly DiffFile[];
  }

  let groupedTreeFiles = $derived.by<readonly TreeGroup[]>(() => {
    if (viewMode !== "tree") return [];
    const byDir: Record<string, DiffFile[]> = Object.create(null);
    const order: string[] = [];
    for (const file of visibleFiles) {
      const slashIdx = file.path.lastIndexOf("/");
      const dir = slashIdx > 0 ? file.path.slice(0, slashIdx) : ".";
      const groupKey = `${file.projectName}\u0000${dir}`;
      if (!byDir[groupKey]) {
        byDir[groupKey] = [];
        order.push(groupKey);
      }
      byDir[groupKey].push(file);
    }
    return order.map((groupKey) => {
      const [proj, dir] = groupKey.split("\u0000");
      return {
        groupKey,
        label: dir === "." ? proj! : `${proj}/${dir}`,
        files: byDir[groupKey]!,
      };
    });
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

  function toggleViewMode(): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.changes.setViewMode(
      nodeId,
      sessionId,
      viewMode === "list" ? "tree" : "list",
    );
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

{#snippet fileRow(file: DiffFile)}
  {@const key = fileKeyFor(file)}
  {@const open = Boolean(expandedPaths[key])}
  <div
    class="overflow-hidden rounded-md border border-border-subtle bg-bg-surface"
    onfocusin={() => handleFileRowFocus(file)}
  >
    <div class="flex items-center gap-1.5 px-2 py-1.5">
      <button
        type="button"
        onclick={() => toggleExpanded(file)}
        class="rounded p-0.5 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        aria-label="Toggle diff patch"
        aria-expanded={open}
      >
        {#if open}
          <ChevronDown class="h-3.5 w-3.5" />
        {:else}
          <ChevronRight class="h-3.5 w-3.5" />
        {/if}
      </button>

      <Tooltip
        text={file.oldPath && file.oldPath !== file.path
          ? `Open file ${file.path} (renamed from ${file.oldPath})`
          : file.status === "deleted"
            ? `Deleted file ${file.path}`
            : `Open file ${file.path}`}
        placement="bottom"
        class="min-w-0 flex-1"
      >
        <button
          type="button"
          data-file-viewer-key={key}
          onclick={(event) => openFile(file, event.currentTarget)}
          aria-label="Open file {file.path}"
          class="inline-flex min-w-0 flex-1 items-center gap-1.5 truncate rounded px-1 py-0.5 text-left font-mono text-[11px] text-text-primary hover:bg-bg-hover hover:text-accent cursor-pointer {file.status ===
          'deleted'
            ? 'line-through text-text-muted'
            : ''}"
        >
          <FileText class="h-3 w-3 shrink-0 text-text-muted" />
          <span class="truncate">{file.path}</span>
        </button>
      </Tooltip>

      <Badge tone={diffStatusTone(file.status)}>{file.status}</Badge>
      {#if file.staged}
        <Badge tone="accent">staged</Badge>
      {/if}
      <span class="font-mono text-[10px] text-status-online tabular-nums">+{file.additions}</span>
      <span class="font-mono text-[10px] text-status-danger tabular-nums">-{file.deletions}</span>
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

<div class="flex h-full min-h-0 flex-col">
  <div class="shrink-0 space-y-1.5 border-b border-border-subtle px-3 py-2">
    <div class="flex items-center gap-2">
      <select
        bind:this={filterSelectEl}
        data-testid="changes-project-filter"
        data-changes-focus-fallback="true"
        aria-label="Filter diff by project"
        value={projectFilter}
        onchange={handleProjectFilterChange}
        class="min-w-0 flex-1 rounded-md border border-border-default bg-bg-surface px-2 py-1 text-xs text-text-primary focus:border-accent focus:outline-none"
      >
        <option value="">All attached projects</option>
        {#each session.projects as proj (proj.bindingId ?? `${proj.name}:${proj.canonicalPath}`)}
          <option value={proj.name}>{proj.name}</option>
        {/each}
      </select>

      <button
        type="button"
        data-testid="changes-view-mode-btn"
        onclick={toggleViewMode}
        aria-label={viewMode === "list" ? "Switch to tree view" : "Switch to flat list"}
        class="inline-flex items-center justify-center rounded-md px-2 py-1 text-xs text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
      >
        {#if viewMode === "list"}
          <FolderTree class="h-3.5 w-3.5" />
        {:else}
          <List class="h-3.5 w-3.5" />
        {/if}
      </button>

      <button
        bind:this={refreshButtonEl}
        type="button"
        data-testid="changes-refresh-btn"
        data-changes-focus-fallback="true"
        onclick={refreshDiff}
        aria-disabled={diffView.loadingCurrentRevision ? "true" : undefined}
        aria-label="Refresh changes"
        class="inline-flex items-center justify-center rounded-md px-2 py-1 text-xs text-text-secondary transition-colors {diffView.loadingCurrentRevision
          ? 'opacity-45 cursor-not-allowed'
          : 'hover:bg-bg-hover hover:text-text-primary cursor-pointer'}"
      >
        <RefreshCw class="h-3 w-3 {diffView.loading ? 'animate-spin' : ''}" />
      </button>
    </div>

    {#if files.length > 0}
      <div class="flex items-center gap-1.5">
        <input
          type="text"
          data-testid="changes-path-filter"
          aria-label="Filter changed paths"
          value={pathFilter}
          oninput={handlePathFilterInput}
          placeholder="Фильтр пути..."
          class="min-w-0 flex-1 rounded-md border border-border-default bg-bg-field px-2 py-1 text-[11px] text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
        />
        <button
          type="button"
          data-testid="changes-expand-all-btn"
          onclick={expandAllVisible}
          class="rounded px-1.5 py-1 text-[10px] text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          Expand
        </button>
        <button
          type="button"
          data-testid="changes-collapse-all-btn"
          onclick={collapseAll}
          class="rounded px-1.5 py-1 text-[10px] text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          Collapse
        </button>
      </div>

      <div
        data-testid="changes-summary-bar"
        class="flex flex-wrap items-center gap-1.5 text-[10px] text-text-muted"
      >
        <span class="tabular-nums">
          {summaryCounts.uniquePaths} {summaryCounts.uniquePaths === 1 ? "file" : "files"}
        </span>
        {#if summaryCounts.stagedEntries > 0}
          <Badge tone="accent">{summaryCounts.stagedEntries} staged</Badge>
        {/if}
        {#if summaryCounts.unstagedEntries > 0}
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
    {/if}
  </div>

  {#if diffView.notice || statusBanner}
    <div
      data-testid="changes-status-region"
      class="shrink-0 max-h-[min(10rem,40%)] overflow-y-auto overscroll-contain border-b border-border-subtle px-3 py-2 space-y-2"
    >
      {#if diffView.notice}
        <div
          role="status"
          data-testid="changes-focus-loss-notice"
          class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border-default bg-bg-surface px-2.5 py-2 text-xs text-text-secondary"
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
          class="flex flex-wrap items-center justify-between gap-2 rounded-md border {statusBanner.tone === 'danger'
            ? 'border-status-danger/35 bg-status-danger-soft text-status-danger'
            : 'border-status-warning/35 bg-status-warning-soft text-status-warning'} px-2.5 py-2 text-xs"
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

  <div
    bind:this={listScrollEl}
    data-testid="changes-scroll-list"
    onscroll={handleListScroll}
    class="min-h-0 flex-1 overflow-y-auto overflow-x-hidden p-3 space-y-2"
  >
    {#if currentDiff && files.length === 0 && !diffView.loading && !diffView.error && !diffView.stale}
      {#if currentDiff.truncated || currentDiff.nextCursor}
        <div
          data-testid="changes-empty-incomplete"
          class="rounded-md border border-status-warning/35 bg-status-warning-soft px-3 py-6 text-center text-xs text-status-warning"
        >
          Diff response was truncated before listing files. Refresh to inspect changes.
        </div>
      {:else if filteredProjects.length > 0 && !hasGitProject}
        <div
          data-testid="changes-git-unavailable"
          class="rounded-md border border-dashed border-border-default px-3 py-8 text-center text-xs text-text-muted"
        >
          Git diff unavailable — attached directory is not a Git repository.
        </div>
      {:else}
        <div
          data-testid="changes-empty-clean"
          class="rounded-md border border-dashed border-border-default px-3 py-8 text-center text-xs text-text-muted"
        >
          No local git changes detected.
        </div>
      {/if}
    {:else if files.length > 0 && visibleFiles.length === 0}
      <div class="rounded-md border border-dashed border-border-default px-3 py-6 text-center text-xs text-text-muted">
        No changed paths match "{pathFilter.trim()}".
      </div>
    {:else}
      {#if viewMode === "tree"}
        {#each groupedTreeFiles as group (group.groupKey)}
          <div class="space-y-1.5">
            <div class="px-1 font-mono text-[10px] font-medium text-text-muted">
              {group.label}
            </div>
            {#each group.files as file (fileKeyFor(file))}
              {@render fileRow(file)}
            {/each}
          </div>
        {/each}
      {:else}
        {#each visibleFiles as file (fileKeyFor(file))}
          {@render fileRow(file)}
        {/each}
      {/if}

      {#if currentDiff?.nextCursor || currentDiff?.truncated || diffView.hasTruncatedPatches || diffView.pages > 1}
        <div class="pt-1 text-center space-y-1">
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
              class="block text-[11px] text-text-muted"
            >
              One or more file patches were truncated to size limit.
            </span>
          {/if}
          {#if (currentDiff?.nextCursor || diffView.pages > 1) && !diffView.cursorShifted}
            <p
              data-testid="changes-pagination-note"
              class="text-[11px] text-text-muted"
            >
              Files can be missed if the list changes between pages. Use Refresh changes above to reload from the start.
            </p>
          {/if}
        </div>
      {/if}
    {/if}
  </div>
</div>
