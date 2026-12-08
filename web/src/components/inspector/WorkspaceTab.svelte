<script lang="ts">
  import {
    AlertTriangle,
    Check,
    ChevronRight,
    Circle,
    CircleDot,
    FolderPlus,
    Minus,
    RefreshCw,
    X,
  } from "lucide-svelte";
  import { tick, untrack } from "svelte";
  import type { WorkspaceView } from "../../gen/client.js";
  import {
    collectChildOutcomes,
    resolveChildRunSummary,
  } from "../../lib/childVerdict.js";
  import {
    formatCostUsd,
    projectSessionUsage,
    type ContextBand,
  } from "../../lib/usageMetrics.js";
  import { projectStreamPlan } from "../../lib/xray.js";
  import type { InspectorStore } from "../../stores/inspector.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  type WorkspaceProjectStatus = WorkspaceView["projects"][number];

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    writeDisabledReason: string | null;
    active?: boolean;
    onInspectSubagent?: (streamId: string) => void;
    onOpenChanges?: (projectName?: string) => void;
    onOpenUsage?: () => void;
  }

  let {
    session,
    inspector,
    writeDisabledReason,
    active = true,
    onInspectSubagent,
    onOpenChanges,
    onOpenUsage,
  }: Props = $props();

  let canWrite = $derived(writeDisabledReason === null);
  let isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const rootPlan = $derived(
    session.rootStream
      ? projectStreamPlan(session.events, session.rootStream.id, {
          ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
          prepared: session.rootPreparedHistory,
        })
      : null,
  );

  const runningAgentSummaries = $derived.by(() => {
    if (isStale) return [];
    const running = session.subagentStreams.filter((s) => s.status === "running");
    if (running.length === 0) return [];
    const outcomes = collectChildOutcomes(
      session.events,
      session.activeSessionId ?? undefined,
    );
    return running.map((stream) =>
      resolveChildRunSummary(stream, session.events, session.streams, {
        ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
        isStale,
        childOutcomes: outcomes,
      }),
    );
  });

  const usageSummary = $derived(
    projectSessionUsage(
      session.events,
      session.streams,
      session.rootStream?.id ?? null,
      {
        ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
        isStale,
      },
    ),
  );

  const footerCostLabel = $derived(
    usageSummary.root
      ? formatCostUsd(usageSummary.root.costUsd, {
          estimated: usageSummary.root.costEstimated,
          partial: usageSummary.root.costPartial,
        })
      : null,
  );

  interface ProjectDiffStats {
    readonly uniquePaths: number;
    readonly additions: number;
    readonly deletions: number;
    readonly hasCombinedSides: boolean;
  }

  const diffStatsByProject = $derived.by<Record<string, ProjectDiffStats>>(() => {
    const activeFiles = inspector.changes.getActiveDiffFiles(
      session.activeNodeId,
      session.activeSessionId,
    );
    if (activeFiles.length === 0) return {};

    const grouped: Record<
      string,
      {
        sideMaskByPath: Record<string, number>;
        uniquePaths: number;
        hasCombinedSides: boolean;
        additions: number;
        deletions: number;
      }
    > = Object.create(null);

    for (const file of activeFiles) {
      let bucket = grouped[file.projectName];
      if (!bucket) {
        bucket = {
          sideMaskByPath: Object.create(null),
          uniquePaths: 0,
          hasCombinedSides: false,
          additions: 0,
          deletions: 0,
        };
        grouped[file.projectName] = bucket;
      }
      const prevMask = bucket.sideMaskByPath[file.path] ?? 0;
      if (prevMask === 0) {
        bucket.uniquePaths += 1;
      }
      const nextMask = prevMask | (file.staged ? 1 : 2);
      bucket.sideMaskByPath[file.path] = nextMask;
      if (nextMask === 3) {
        bucket.hasCombinedSides = true;
      }
      bucket.additions += file.additions;
      bucket.deletions += file.deletions;
    }

    const result: Record<string, ProjectDiffStats> = Object.create(null);
    for (const [name, bucket] of Object.entries(grouped)) {
      result[name] = {
        uniquePaths: bucket.uniquePaths,
        additions: bucket.additions,
        deletions: bucket.deletions,
        hasCombinedSides: bucket.hasCombinedSides,
      };
    }
    return result;
  });

  function formatRussianFileCount(count: number): string {
    const mod100 = Math.abs(count) % 100;
    const mod10 = mod100 % 10;
    if (mod100 >= 11 && mod100 <= 19) return `${count} файлов`;
    if (mod10 === 1) return `${count} файл`;
    if (mod10 >= 2 && mod10 <= 4) return `${count} файла`;
    return `${count} файлов`;
  }

  function workContextBarColor(band: ContextBand): string {
    switch (band) {
      case "normal":
        return "bg-[#b4b2aa]";
      case "warning":
        return "bg-[#ffc658]";
      case "danger":
        return "bg-[#ff766e]";
    }
  }

  function focusPlanStep(index: number): void {
    const el = scrollEl?.querySelector<HTMLElement>(
      `[data-work-plan-step="${index}"]`,
    );
    el?.scrollIntoView?.({ block: "nearest" });
  }

  function jumpToToolCall(toolCallId?: string): void {
    if (!toolCallId || typeof document === "undefined") return;
    const el = document.querySelector<HTMLElement>(
      `[data-tool-call-id="${CSS.escape(toolCallId)}"]`,
    );
    el?.scrollIntoView?.({ block: "center" });
  }

  function projectChangedCount(item: WorkspaceProjectStatus): number {
    return item.stagedCount + item.unstagedCount + item.untrackedCount;
  }

  function isGitProject(kind: string): boolean {
    return kind === "repo" || kind === "worktree";
  }

  function hasExpandedBranchBlock(item: WorkspaceProjectStatus): boolean {
    if (!isGitProject(item.project.kind)) return false;
    const stats = diffStatsByProject[item.project.name];
    return Boolean(
      item.dirty ||
        projectChangedCount(item) > 0 ||
        (stats && stats.uniquePaths > 0) ||
        item.agentKitTaskRef ||
        item.project.agentKitTaskRef ||
        item.project.kind === "worktree",
    );
  }

  let scrollEl = $state<HTMLDivElement | null>(null);
  let attachInputEl = $state<HTMLInputElement | null>(null);
  let attachFormOpen = $state(false);
  let workspace = $state<WorkspaceView | null>(null);
  let loadError = $state<string | null>(null);
  let workspaceReady = $derived(workspace !== null);
  let ignoredScrollTop: number | null = null;
  let workspaceState = $derived(
    inspector.getWorkspaceState(session.activeNodeId, session.activeSessionId),
  );
  let attachPath = $derived(workspaceState.attachPath);
  let mutating = $derived(workspaceState.mutating);
  let error = $derived(workspaceState.mutationError ?? loadError);
  let showAttachForm = $derived(
    attachFormOpen ||
      attachPath.trim().length > 0 ||
      mutating ||
      Boolean(workspaceState.mutationError),
  );
  let mutationDisabledReason = $derived<string | undefined>(
    writeDisabledReason ?? (mutating ? "Updating projects..." : undefined),
  );
  let refreshRequest = 0;

  async function refresh(): Promise<void> {
    const request = ++refreshRequest;
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    const generation = session.openGeneration;
    const scopeKey = workspaceScopeKey;
    const revision = session.workspaceRevision;
    const isCurrent = () =>
      request === refreshRequest &&
      nodeId === session.activeNodeId &&
      sessionId === session.activeSessionId &&
      generation === session.openGeneration &&
      scopeKey === workspaceScopeKey &&
      revision === session.workspaceRevision;
    loadError = null;
    if (!nodeId || !sessionId) {
      workspace = null;
      return;
    }
    try {
      const result = await session.inspectWorkspace();
      if (isCurrent()) workspace = result;
    } catch (err) {
      if (isCurrent()) {
        loadError = err instanceof Error ? err.message : "Failed to inspect workspace";
      }
    }
  }

  let workspaceScopeKey = $derived(
    `${session.activeNodeId ?? ""}:${session.activeSessionId ?? ""}:${session.projects
      .map((p) => `${p.bindingId ?? ""}:${p.name}:${p.canonicalPath}:${p.kind}`)
      .join("|")}`,
  );

  let lastScopeKey: string | null = null;
  let wasActive = false;
  let lastRevision = -1;

  $effect(() => {
    const scopeKey = workspaceScopeKey;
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
      if (scopeChanged) {
        workspace = null;
      }
      untrack(() => {
        void refresh();
      });
      return;
    }

    if (revisionChanged) {
      const timer = setTimeout(() => {
        void refresh();
      }, 250);
      return () => clearTimeout(timer);
    }
  });

  // Restore saved scroll position after DOM updates without letting clamp/reset erase it.
  $effect(() => {
    const el = scrollEl;
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    const isActive = active;
    const ready = workspaceReady;
    if (!el || !isActive || !nodeId || !sessionId) return;
    void ready;

    const saved = untrack(() => inspector.getWorkspaceScrollTop(nodeId, sessionId));
    if (el.scrollTop !== saved) {
      el.scrollTop = saved;
      ignoredScrollTop = el.scrollTop;
    } else {
      ignoredScrollTop = null;
    }
  });

  function handleScroll(): void {
    if (
      !scrollEl ||
      !scrollEl.isConnected ||
      !active ||
      !session.activeNodeId ||
      !session.activeSessionId
    ) {
      return;
    }
    if (ignoredScrollTop !== null && scrollEl.scrollTop === ignoredScrollTop) {
      return;
    }
    ignoredScrollTop = null;
    inspector.setWorkspaceScrollTop(
      session.activeNodeId,
      session.activeSessionId,
      scrollEl.scrollTop,
    );
  }

  async function toggleAttachForm(): Promise<void> {
    if (showAttachForm) {
      attachFormOpen = false;
      return;
    }
    attachFormOpen = true;
    await tick();
    attachInputEl?.focus();
  }

  async function handleAttach(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId || !attachPath.trim() || mutating || !canWrite) return;
    const attached = await inspector.attachProject(nodeId, sessionId);
    if (
      attached &&
      session.activeNodeId === nodeId &&
      session.activeSessionId === sessionId
    ) {
      attachFormOpen = false;
      await refresh();
    }
  }

  async function handleDetach(name: string, bindingId?: string): Promise<void> {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId || mutating || !canWrite) return;
    const detached = await inspector.detachProject(nodeId, sessionId, name, bindingId);
    if (
      detached &&
      session.activeNodeId === nodeId &&
      session.activeSessionId === sessionId
    ) {
      await refresh();
    }
  }

  function handleAttachPathInput(event: Event): void {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId) return;
    inspector.setAttachPath(
      nodeId,
      sessionId,
      (event.currentTarget as HTMLInputElement).value,
    );
  }

  function openProjectChanges(projectName: string): void {
    onOpenChanges?.(projectName);
  }
</script>

<div class="flex h-full flex-col overflow-hidden">
  <div
    bind:this={scrollEl}
    data-testid="workspace-scroll-list"
    onscroll={handleScroll}
    class="flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden px-3.5 pt-2.5 pb-5 space-y-3"
  >
    <!-- 1. Plan card (rendered only when structured plan entries exist) -->
    {#if rootPlan && rootPlan.entries.length > 0}
      <section
        data-testid="work-plan-section"
        data-previous-turn={rootPlan.isFromPreviousTurn ? "true" : "false"}
        class="rounded-xl border border-white/[0.07] bg-[#161614] p-3.5 space-y-3"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <span class="text-[13px] font-medium text-[#ecebe6]">Plan</span>
            <span
              data-testid="work-plan-counter"
              class="text-[13px] tabular-nums text-[#767670]"
            >
              {rootPlan.closedCount}/{rootPlan.totalCount}
            </span>
          </div>
          {#if rootPlan.isFromPreviousTurn}
            <span data-testid="work-plan-stale-turn">
              <Badge tone="warning">прошлый ход</Badge>
            </span>
          {/if}
        </div>

        <!-- Segmented plan progress bar -->
        <div class="flex items-center gap-[3px]" role="list" aria-label="Прогресс плана">
          {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
            <button
              type="button"
              data-work-plan-tick={entry.index}
              data-plan-tick-status={entry.status}
              aria-label="Шаг {entry.index + 1}: {entry.text}"
              onclick={() => focusPlanStep(entry.index)}
              class="h-[3px] flex-1 rounded-full transition-opacity hover:opacity-100 cursor-pointer {entry.status === 'in_progress'
                ? 'bg-[#4fd69c]'
                : entry.status === 'completed'
                  ? 'bg-[#b4b2aa]'
                  : entry.status === 'cancelled'
                    ? 'zavod-work-plan-cancelled'
                    : 'bg-white/[0.12]'}"
            ></button>
          {/each}
        </div>

        {#if rootPlan.explanation}
          <p class="text-[12px] leading-snug text-[#999992]">{rootPlan.explanation}</p>
        {/if}

        <ul class="space-y-2">
          {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
            <li
              data-work-plan-step={entry.index}
              data-plan-entry-status={entry.status}
              class="flex items-start gap-2 rounded-md {entry.toolCallId
                ? 'hover:bg-white/[0.04]'
                : ''}"
            >
              <span class="mt-[2px] shrink-0">
                {#if entry.status === "completed"}
                  <Check class="h-3.5 w-3.5 text-[#767670]" />
                {:else if entry.status === "in_progress"}
                  <CircleDot class="h-3.5 w-3.5 text-[#4fd69c]" />
                {:else if entry.status === "cancelled"}
                  <Minus class="h-3.5 w-3.5 text-[#555550]" />
                {:else}
                  <Circle class="h-3.5 w-3.5 text-[#555550]" />
                {/if}
              </span>
              {#if entry.toolCallId}
                <button
                  type="button"
                  onclick={() => jumpToToolCall(entry.toolCallId)}
                  class="min-w-0 flex-1 text-left text-[13px] leading-[1.35] cursor-pointer {entry.status === 'cancelled'
                    ? 'line-through text-[#666660]'
                    : entry.status === 'in_progress'
                      ? 'font-medium text-[#ecebe6]'
                      : 'text-[#999992]'}"
                >
                  {entry.text}
                </button>
              {:else}
                <span
                  class="min-w-0 flex-1 text-[13px] leading-[1.35] {entry.status === 'cancelled'
                    ? 'line-through text-[#666660]'
                    : entry.status === 'in_progress'
                      ? 'font-medium text-[#ecebe6]'
                      : 'text-[#999992]'}"
                >
                  {entry.text}
                </span>
              {/if}
            </li>
          {/each}
        </ul>
      </section>
    {/if}

    <!-- 2. Workspace card -->
    <section
      data-testid="work-workspace-card"
      class="rounded-xl border border-white/[0.07] bg-[#161614] p-3.5 space-y-3"
    >
      <div class="flex items-center justify-between gap-2">
        <span class="text-[13px] font-medium text-[#ecebe6]">Workspace</span>
        <Tooltip
          text="Attach project"
          detail={mutationDisabledReason}
          placement="left"
        >
          <button
            type="button"
            data-testid="workspace-attach-toggle"
            aria-label="Attach project"
            aria-expanded={showAttachForm}
            onclick={() => void toggleAttachForm()}
            class="inline-flex h-6 w-6 items-center justify-center rounded-md border border-white/10 text-[#999992] transition-colors hover:border-white/20 hover:bg-white/[0.05] hover:text-[#ecebe6] cursor-pointer {showAttachForm
              ? 'border-white/20 bg-white/[0.06] text-[#ecebe6]'
              : ''}"
          >
            <FolderPlus class="h-3.5 w-3.5" />
          </button>
        </Tooltip>
      </div>

      {#if showAttachForm}
        <form
          autocomplete="off"
          onsubmit={handleAttach}
          class="flex items-center gap-1.5"
        >
          <input
            bind:this={attachInputEl}
            autocomplete="off"
            id="attach-project-path"
            aria-label="Attach project path"
            type="text"
            value={attachPath}
            oninput={handleAttachPathInput}
            onkeydown={(event) => {
              if (event.key === "Escape" && !attachPath.trim() && !mutating) {
                event.stopPropagation();
                attachFormOpen = false;
              }
            }}
            disabled={!canWrite || mutating}
            placeholder="/path/to/repo-or-worktree"
            class="min-w-0 flex-1 rounded-md border border-white/[0.12] bg-[#101010] px-2.5 py-1.5 font-mono text-[12px] text-[#ecebe6] placeholder:text-[#555550] focus:border-[#4fd69c] focus:outline-none disabled:opacity-50"
          />
          <Tooltip
            disabled={canWrite && !mutating && Boolean(attachPath.trim())}
            text={mutationDisabledReason ?? "Enter a project path to attach"}
            placement="top"
          >
            <Button
              type="submit"
              variant="secondary"
              size="xs"
              disabled={!canWrite || mutating || !attachPath.trim()}
            >
              Attach
            </Button>
          </Tooltip>
        </form>
      {/if}

      {#if session.sandboxRestartRequired || session.restarting}
        <div class="rounded-lg border border-status-warning/30 bg-status-warning-soft px-2.5 py-2 text-[12px] text-status-warning">
          <div class="flex items-start gap-2">
            <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <div class="min-w-0 flex-1 space-y-1.5">
              <p class="font-medium leading-snug">Sandbox restart required</p>
              <p class="text-[11px] leading-snug text-status-warning/85">
                Active process keeps previous sandbox write roots until restarted.
              </p>
              {#if canWrite}
                <Button
                  variant="warning"
                  size="xs"
                  onclick={() => void session.restart()}
                  disabled={session.restarting}
                >
                  <RefreshCw class="h-3 w-3" />
                  {session.restarting ? "Restarting..." : "Restart session"}
                </Button>
              {/if}
            </div>
          </div>
        </div>
      {/if}

      {#if error}
        <div class="rounded-lg border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-[12px] text-status-danger">
          {error}
        </div>
      {/if}

      {#if workspace && workspace.projects.length > 0}
        <div class="divide-y divide-white/[0.06]">
          {#each workspace.projects as item, idx (item.project.bindingId ?? item.project.name)}
            {@const git = isGitProject(item.project.kind)}
            {@const expandedBranch = hasExpandedBranchBlock(item)}
            {@const stats = diffStatsByProject[item.project.name]}
            {@const changedFiles = stats?.uniquePaths ?? projectChangedCount(item)}
            {@const showLineStats = Boolean(
              stats && !stats.hasCombinedSides && (stats.additions > 0 || stats.deletions > 0),
            )}
            {@const addPct =
              showLineStats && stats
                ? Math.round((stats.additions / Math.max(1, stats.additions + stats.deletions)) * 100)
                : 0}
            {@const taskRef = item.agentKitTaskRef ?? item.project.agentKitTaskRef}
            <div class="group/proj {idx > 0 ? 'pt-2.5' : ''} {idx < workspace.projects.length - 1 ? 'pb-2.5' : ''}">
              <div class="flex items-center justify-between gap-2">
                {#if git && !expandedBranch}
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={item.project.name}
                    onclick={() => openProjectChanges(item.project.name)}
                    class="flex min-w-0 flex-1 items-baseline gap-1.5 rounded-md py-0.5 text-left transition-colors hover:text-white cursor-pointer"
                  >
                    <span class="truncate text-[13px] font-medium text-[#ecebe6]">
                      {item.project.name}
                    </span>
                    {#if item.branch}
                      <span class="truncate text-[12.5px] text-[#767670]">
                        {item.branch}
                      </span>
                    {/if}
                  </button>
                {:else}
                  <Tooltip text={item.project.canonicalPath} placement="bottom" class="min-w-0 flex-1">
                    <div class="flex min-w-0 items-baseline gap-1.5 py-0.5">
                      <span class="truncate text-[13px] font-medium text-[#ecebe6]">
                        {item.project.name}
                      </span>
                      {#if git && item.branch && !expandedBranch}
                        <span class="truncate text-[12.5px] text-[#767670]">
                          {item.branch}
                        </span>
                      {/if}
                    </div>
                  </Tooltip>
                {/if}

                <Tooltip
                  text="Detach project"
                  detail={mutationDisabledReason}
                  placement="left"
                >
                  <button
                    type="button"
                    disabled={!canWrite || mutating}
                    onclick={() => handleDetach(item.project.name, item.project.bindingId)}
                    aria-label="Detach project {item.project.name}"
                    class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-[#767670] opacity-0 transition-opacity hover:bg-white/[0.06] hover:text-[#ecebe6] focus-visible:opacity-100 group-hover/proj:opacity-100 [@media(pointer:coarse)]:opacity-70 disabled:opacity-30 cursor-pointer"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>

              {#if expandedBranch}
                <div class="mt-1 ml-1 border-l border-white/[0.08] pl-3">
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={item.project.name}
                    onclick={() => openProjectChanges(item.project.name)}
                    class="w-full rounded-md px-1.5 py-1 -mx-1.5 text-left transition-colors hover:bg-white/[0.04] cursor-pointer space-y-1"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span class="flex min-w-0 items-center gap-2">
                        <span
                          class="h-1.5 w-1.5 shrink-0 rounded-full {item.dirty || changedFiles > 0
                            ? 'bg-[#4fd69c]'
                            : 'bg-[#767670]'}"
                        ></span>
                        <span class="truncate text-[13px] text-[#ecebe6]">
                          {item.branch ?? "HEAD"}
                        </span>
                      </span>
                      {#if taskRef}
                        <span class="shrink-0 rounded bg-white/[0.06] px-1.5 py-0.5 font-mono text-[11px] text-[#999992]">
                          {taskRef}
                        </span>
                      {/if}
                    </div>

                    {#if changedFiles > 0 || showLineStats || item.dirty || item.headSha}
                      <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 pl-3.5 text-[12px] text-[#999992]">
                        {#if changedFiles > 0}
                          <span class="tabular-nums">{formatRussianFileCount(changedFiles)}</span>
                        {:else if item.dirty}
                          <span>есть изменения</span>
                        {/if}
                        {#if showLineStats && stats}
                          {#if stats.additions > 0}
                            <span class="font-mono text-[11.5px] tabular-nums text-[#4fd69c]">
                              +{stats.additions}
                            </span>
                          {/if}
                          {#if stats.deletions > 0}
                            <span class="font-mono text-[11.5px] tabular-nums text-[#ff766e]">
                              −{stats.deletions}
                            </span>
                          {/if}
                          <span class="inline-flex h-[3px] w-7 overflow-hidden rounded-full bg-white/10">
                            {#if addPct > 0}
                              <span style="width: {addPct}%;" class="h-full bg-[#4fd69c]"></span>
                            {/if}
                            {#if addPct < 100}
                              <span style="width: {100 - addPct}%;" class="h-full bg-[#ff766e]"></span>
                            {/if}
                          </span>
                        {/if}
                        {#if item.headSha}
                          <span class="font-mono text-[11.5px] text-[#767670]">
                            {item.headSha.slice(0, 7)}
                          </span>
                        {/if}
                      </div>
                    {/if}
                  </button>
                </div>
              {/if}

              {#if item.error}
                <div class="mt-1.5 text-[11px] text-status-danger">{item.error}</div>
              {/if}
            </div>
          {/each}
        </div>
      {:else if session.projects.length > 0}
        <div class="divide-y divide-white/[0.06]">
          {#each session.projects as proj, idx (proj.bindingId ?? proj.name)}
            {@const git = isGitProject(proj.kind)}
            <div class="group/proj {idx > 0 ? 'pt-2.5' : ''} {idx < session.projects.length - 1 ? 'pb-2.5' : ''}">
              <div class="flex items-center justify-between gap-2">
                {#if git}
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={proj.name}
                    onclick={() => openProjectChanges(proj.name)}
                    class="flex min-w-0 flex-1 items-baseline gap-1.5 rounded-md py-0.5 text-left transition-colors hover:text-white cursor-pointer"
                  >
                    <span class="truncate text-[13px] font-medium text-[#ecebe6]">
                      {proj.name}
                    </span>
                    {#if proj.agentKitTaskRef}
                      <span class="shrink-0 rounded bg-white/[0.06] px-1.5 py-0.5 font-mono text-[11px] text-[#999992]">
                        {proj.agentKitTaskRef}
                      </span>
                    {/if}
                  </button>
                {:else}
                  <Tooltip text={proj.canonicalPath} placement="bottom" class="min-w-0 flex-1">
                    <span class="block truncate py-0.5 text-[13px] font-medium text-[#ecebe6]">
                      {proj.name}
                    </span>
                  </Tooltip>
                {/if}
                <Tooltip
                  text="Detach project"
                  detail={mutationDisabledReason}
                  placement="left"
                >
                  <button
                    type="button"
                    disabled={!canWrite || mutating}
                    onclick={() => handleDetach(proj.name, proj.bindingId)}
                    aria-label="Detach project {proj.name}"
                    class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-[#767670] opacity-0 transition-opacity hover:bg-white/[0.06] hover:text-[#ecebe6] focus-visible:opacity-100 group-hover/proj:opacity-100 [@media(pointer:coarse)]:opacity-70 disabled:opacity-30 cursor-pointer"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>
            </div>
          {/each}
        </div>
      {:else}
        <p class="text-[12px] text-[#767670]">
          No projects attached yet.
        </p>
      {/if}
    </section>

    <!-- 3. Running agents card (ONLY confirmed-active subagents; omitted when empty or stale) -->
    {#if runningAgentSummaries.length > 0}
      <section
        data-testid="work-running-agents"
        class="rounded-xl border border-white/[0.07] bg-[#161614] p-3.5 space-y-2.5"
      >
        <div class="flex items-center gap-2">
          <span class="text-[13px] font-medium text-[#ecebe6]">Running agents</span>
          <span class="text-[13px] tabular-nums text-[#767670]">
            {runningAgentSummaries.length}
          </span>
        </div>

        <div class="space-y-1.5">
          {#each runningAgentSummaries as item (item.stream.id)}
            <button
              type="button"
              data-testid="work-running-agent-row"
              data-stream-id={item.stream.id}
              onclick={() => onInspectSubagent?.(item.stream.id)}
              class="w-full rounded-lg px-2 py-1.5 -mx-2 text-left transition-colors hover:bg-white/[0.04] cursor-pointer space-y-0.5"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="flex min-w-0 items-center gap-1.5">
                  <span class="truncate text-[13px] font-medium text-[#ecebe6]">
                    {item.stream.title || item.shortId}
                  </span>
                  <span class="shrink-0 rounded bg-white/[0.07] px-1.5 py-0.5 font-mono text-[11px] text-[#999992]">
                    {item.shortId}
                  </span>
                </span>
              </div>
              {#if item.parentLabel}
                <div class="truncate text-[11px] text-[#767670]">
                  родитель: {item.parentLabel}
                </div>
              {/if}
              {#if item.activeActionLabel}
                <div class="truncate font-mono text-[11.5px] text-[#4fd69c]">
                  {item.activeActionLabel}
                </div>
              {/if}
            </button>
          {/each}
        </div>
      </section>
    {/if}
  </div>

  <!-- Pinned Work context & usage footer (single sleek row matching history.png) -->
  <button
    type="button"
    data-testid="work-usage-footer"
    onclick={() => onOpenUsage?.()}
    class="flex shrink-0 items-center gap-2.5 border-t border-white/[0.07] bg-bg-panel px-3.5 py-2.5 text-left transition-colors hover:bg-white/[0.03] cursor-pointer"
  >
    {#if usageSummary.context}
      <span
        data-testid="work-context-percent"
        data-context-band={usageSummary.context.band}
        class="shrink-0 text-[12px] font-medium tabular-nums text-[#ecebe6]"
      >
        {usageSummary.context.percentLabel}
      </span>
      <div class="h-[3px] min-w-0 flex-1 overflow-hidden rounded-full bg-white/[0.1]">
        <div
          data-testid="work-context-bar"
          data-context-band={usageSummary.context.band}
          style="width: {usageSummary.context.barPercent}%;"
          class="h-full rounded-full transition-all {workContextBarColor(usageSummary.context.band)}"
        ></div>
      </div>
    {:else}
      <span data-testid="work-context-unknown" class="shrink-0 text-[12px] text-[#767670]">
        —
      </span>
      <div class="h-[3px] min-w-0 flex-1 overflow-hidden rounded-full bg-white/[0.08]"></div>
    {/if}

    {#if footerCostLabel}
      <span
        data-testid="work-footer-cost"
        class="shrink-0 text-[12px] font-medium tabular-nums text-[#ecebe6]"
      >
        {footerCostLabel}
      </span>
    {/if}

    <ChevronRight class="h-3.5 w-3.5 shrink-0 text-[#767670]" />
  </button>
</div>

<style>
  .zavod-work-plan-cancelled {
    background: repeating-linear-gradient(
      -45deg,
      transparent,
      transparent 2px,
      rgba(240, 236, 224, 0.35) 2px,
      rgba(240, 236, 224, 0.35) 3.5px
    );
  }
</style>
