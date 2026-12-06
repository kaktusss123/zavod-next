<script lang="ts">
  import { ChevronDown, ChevronRight, FileText, RefreshCw } from "lucide-svelte";
  import { onDestroy, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import type { InspectorStore } from "../../stores/inspector.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  type DiffFile = Schemas["DiffFile"];

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    active?: boolean;
  }

  let { session, inspector, active = true }: Props = $props();

  let changesState = $derived(
    inspector.getChangesState(session.activeNodeId, session.activeSessionId),
  );
  let projectFilter = $derived(changesState.projectFilter);
  let expandedPaths = $derived(changesState.expandedPaths);
  // Cursor offsets depend on the attached projects included in the diff.
  let diffProjects = $derived(
    JSON.stringify(
      session.projects
        .filter((project) => !projectFilter || project.name === projectFilter)
        .map(({ name, canonicalPath, kind }) => [name, canonicalPath, kind]),
    ),
  );
  let diffScope = $derived({
    nodeId: session.activeNodeId,
    sessionId: session.activeSessionId,
    project: projectFilter,
    projects: diffProjects,
  });
  let diffScopeKey = $derived(
    JSON.stringify([
      diffScope.nodeId ?? "",
      diffScope.sessionId ?? "",
      diffScope.project,
      diffScope.projects,
    ]),
  );
  let currentDiff = $derived(
    inspector.getActiveDiff(
      session.activeNodeId,
      session.activeSessionId,
      session.openGeneration,
      diffScopeKey,
      session.workspaceRevision,
    ),
  );
  let files = $derived(currentDiff?.files ?? []);
  let loading = $state(false);
  let error = $state<string | null>(null);
  let destroyed = false;
  let diffRequest = 0;

  onDestroy(() => {
    destroyed = true;
    diffRequest += 1;
  });

  async function loadDiff(append = false): Promise<void> {
    if (destroyed) return;
    const scope = diffScope;
    const scopeKey = diffScopeKey;
    const generation = session.openGeneration;
    const revision = session.workspaceRevision;
    const previous = append ? currentDiff : null;
    if (append && (loading || !previous?.nextCursor)) return;
    const request = ++diffRequest;
    const isCurrent = () =>
      !destroyed &&
      request === diffRequest &&
      scopeKey === diffScopeKey &&
      generation === session.openGeneration &&
      revision === session.workspaceRevision &&
      scope.nodeId === session.activeNodeId &&
      scope.sessionId === session.activeSessionId;
    error = null;
    if (!scope.nodeId || !scope.sessionId) {
      loading = false;
      return;
    }
    loading = true;
    try {
      const res = await session.getLocalDiff({
        ...(scope.project ? { project: scope.project } : {}),
        ...(previous?.nextCursor ? { cursor: previous.nextCursor } : {}),
        limit: 50,
      });
      if (!res || !isCurrent()) return;
      inspector.setActiveDiff(
        scope.nodeId,
        scope.sessionId,
        generation,
        scopeKey,
        revision,
        previous ? { ...res, files: [...previous.files, ...res.files] } : res,
      );
    } catch (err) {
      if (isCurrent()) {
        error = err instanceof Error ? err.message : "Failed to load git diff";
      }
    } finally {
      if (!destroyed && request === diffRequest) loading = false;
    }
  }

  let lastScopeKey: string | null = null;
  let wasActive = false;
  let lastRevision = -1;

  $effect(() => {
    const scopeKey = diffScopeKey;
    const isActive = active;
    const revision = session.workspaceRevision;

    if (!isActive) {
      wasActive = false;
      return;
    }

    const scopeChanged = scopeKey !== lastScopeKey;
    const becameActive = !wasActive;
    const revisionChanged = revision !== lastRevision;

    lastScopeKey = scopeKey;
    wasActive = true;
    lastRevision = revision;

    if (scopeChanged || becameActive) {
      untrack(() => {
        void loadDiff(false);
      });
      return;
    }

    if (revisionChanged) {
      const timer = setTimeout(() => {
        void loadDiff(false);
      }, 250);
      return () => clearTimeout(timer);
    }
  });

  function fileKey(file: DiffFile): string {
    return `${file.projectName}:${file.path}:${file.staged ? "s" : "u"}`;
  }

  function toggleExpanded(file: DiffFile): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.toggleExpandedPath(nodeId, sessionId, fileKey(file));
  }

  function handleProjectFilterChange(event: Event): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.setProjectFilter(
      nodeId,
      sessionId,
      (event.currentTarget as HTMLSelectElement).value,
    );
  }

  function openFile(file: DiffFile, triggerEl: HTMLElement | null): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    const project = session.projects.find((p) => p.name === file.projectName);
    const reqPath = project
      ? `${project.canonicalPath.replace(/\/$/, "")}/${file.path}`
      : file.path;

    void inspector.openFile(nodeId, sessionId, fileKey(file), reqPath, triggerEl);
  }

  function statusTone(status: DiffFile["status"]): "online" | "warning" | "danger" | "accent" | "neutral" {
    switch (status) {
      case "added":
        return "online";
      case "modified":
        return "warning";
      case "deleted":
        return "danger";
      case "renamed":
        return "accent";
      case "untracked":
        return "neutral";
    }
  }

  function diffLineClass(line: string): string {
    if (line.startsWith("+") && !line.startsWith("+++")) {
      return "bg-diff-add-bg text-diff-add-text";
    }
    if (line.startsWith("-") && !line.startsWith("---")) {
      return "bg-diff-del-bg text-diff-del-text";
    }
    if (line.startsWith("@@")) {
      return "bg-diff-hunk-bg text-diff-hunk-text";
    }
    return "text-text-secondary";
  }
</script>

<div class="flex h-full flex-col">
  <div class="flex items-center gap-2 border-b border-border-subtle px-3 py-2">
    <select
      aria-label="Filter diff by project"
      value={projectFilter}
      onchange={handleProjectFilterChange}
      class="min-w-0 flex-1 rounded-md border border-border-default bg-bg-surface px-2 py-1 text-xs text-text-primary focus:border-accent focus:outline-none"
    >
      <option value="">All attached projects</option>
      {#each session.projects as proj (proj.name)}
        <option value={proj.name}>{proj.name}</option>
      {/each}
    </select>

    <Button
      variant="ghost"
      size="xs"
      onclick={() => loadDiff(false)}
      disabled={loading}
      aria-label="Refresh changes"
    >
      <RefreshCw class="h-3 w-3 {loading ? 'animate-spin' : ''}" />
    </Button>
  </div>

  <div class="flex-1 overflow-y-auto overflow-x-hidden p-3 space-y-2">
    {#if error}
      <div class="rounded-md border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-xs text-status-danger">
        {error}
      </div>
    {/if}

    {#if currentDiff && files.length === 0 && !loading}
      <div class="rounded-md border border-dashed border-border-default px-3 py-8 text-center text-xs text-text-muted">
        No local git changes detected.
      </div>
    {:else}
      {#each files as file (fileKey(file))}
        {@const key = fileKey(file)}
        {@const open = Boolean(expandedPaths[key])}
        <div class="overflow-hidden rounded-md border border-border-subtle bg-bg-surface">
          <div class="flex items-center gap-1.5 px-2 py-1.5">
            <button
              type="button"
              onclick={() => toggleExpanded(file)}
              class="rounded p-0.5 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
              aria-label="Toggle diff patch"
            >
              {#if open}
                <ChevronDown class="h-3.5 w-3.5" />
              {:else}
                <ChevronRight class="h-3.5 w-3.5" />
              {/if}
            </button>

            <Tooltip text="Open file {file.path}" placement="bottom" class="min-w-0 flex-1">
              <button
                type="button"
                data-file-viewer-key={key}
                onclick={(event) => openFile(file, event.currentTarget)}
                aria-label="Open file {file.path}"
                class="inline-flex min-w-0 flex-1 items-center gap-1.5 truncate rounded px-1 py-0.5 text-left font-mono text-[11px] text-text-primary hover:bg-bg-hover hover:text-accent cursor-pointer"
              >
                <FileText class="h-3 w-3 shrink-0 text-text-muted" />
                <span class="truncate">{file.path}</span>
              </button>
            </Tooltip>

            <Badge tone={statusTone(file.status)}>{file.status}</Badge>
            {#if file.staged}
              <Badge tone="accent">staged</Badge>
            {/if}
            <span class="font-mono text-[10px] text-status-online">+{file.additions}</span>
            <span class="font-mono text-[10px] text-status-danger">-{file.deletions}</span>
          </div>

          {#if open}
            <div class="border-t border-border-subtle bg-bg-code">
              <div class="flex items-center justify-between border-b border-border-subtle/70 px-2.5 py-1 text-[10px] text-text-muted">
                <span class="font-mono">{file.projectName}</span>
                {#if file.truncated}
                  <Badge tone="warning">patch truncated</Badge>
                {/if}
              </div>
              {#if file.binary}
                <div class="px-3 py-2 text-[11px] text-text-muted">Binary file changed.</div>
              {:else if file.patch}
                <pre
                  data-horizontal-scroll
                  class="max-h-80 overflow-auto p-2 font-mono text-[11px] leading-4.5"
                >{#each file.patch.split("\n") as line, idx (idx)}<span class="block px-1 {diffLineClass(line)}">{line}</span>{/each}</pre>
              {:else}
                <div class="px-3 py-2 text-[11px] text-text-muted">No patch body available.</div>
              {/if}
            </div>
          {/if}
        </div>
      {/each}

      {#if currentDiff?.nextCursor || currentDiff?.truncated}
        <div class="pt-1 text-center">
          {#if currentDiff.nextCursor}
            <Button variant="secondary" size="xs" onclick={() => loadDiff(true)} disabled={loading}>
              Load more changes
            </Button>
          {:else}
            <span class="text-[11px] text-text-muted">Diff output truncated to size limit.</span>
          {/if}
        </div>
      {/if}
    {/if}
  </div>
</div>
