<script lang="ts">
  import {
    AlertTriangle,
    Check,
    Circle,
    CircleDot,
    FolderPlus,
    Minus,
    RefreshCw,
    X,
  } from "lucide-svelte";
  import { onDestroy, tick, untrack } from "svelte";
  import type { WorkspaceView } from "../../gen/client.js";
  import {
    ACTIVE_SERIES_HOLD_MS,
    ActiveSeriesLabelTracker,
    type ActiveSeriesToolRef,
  } from "../../lib/activeToolSeries.js";
  import {
    collectChildOutcomes,
    resolveChildRunSummary,
    type ChildRunSummary,
  } from "../../lib/childVerdict.js";
  import { computeConfirmedElapsedMs } from "../../lib/serverClock.js";
  import { projectStreamPlan, type XRayPlanEntry } from "../../lib/xray.js";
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
    onJumpToPlanEntry?: (entryId: string, stepTitle: string) => void;
  }

  let {
    session,
    inspector,
    writeDisabledReason,
    active = true,
    onInspectSubagent,
    onOpenChanges,
    onJumpToPlanEntry,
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

  function isBlockedPlanStatus(status: string): boolean {
    return status === "blocked";
  }

  let nowMs = $state(Date.now());
  const agentActionTrackers: Record<string, ActiveSeriesLabelTracker> =
    Object.create(null);
  const agentActionTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  let displayedAgentActionLabels = $state<Record<string, string>>({});

  function extractLatestRunningToolRef(
    run: ChildRunSummary,
  ): ActiveSeriesToolRef | null {
    if (!run.isConfirmedActive || !run.activeActionLabel) return null;
    const lastTurn = run.turns[run.turns.length - 1];
    if (lastTurn) {
      for (let i = lastTurn.actions.length - 1; i >= 0; i -= 1) {
        const act = lastTurn.actions[i]!;
        if (act.kind === "tool_call" && act.status === "running") {
          return {
            id: act.id,
            label: run.activeActionLabel,
            ...(act.startedAt ? { startedAt: act.startedAt } : {}),
          };
        }
      }
    }
    return { id: run.activeActionLabel, label: run.activeActionLabel };
  }

  function clearAgentActionTimer(streamId: string): void {
    const existing = agentActionTimers[streamId];
    if (existing !== undefined) {
      clearTimeout(existing);
      delete agentActionTimers[streamId];
    }
  }

  function clearAllAgentActionTrackers(): void {
    for (const id of Object.keys(agentActionTimers)) {
      clearTimeout(agentActionTimers[id]);
      delete agentActionTimers[id];
    }
    for (const id of Object.keys(agentActionTrackers)) {
      agentActionTrackers[id]?.reset();
      delete agentActionTrackers[id];
    }
  }

  onDestroy(() => {
    clearAllAgentActionTrackers();
  });

  // Throttle running subagent active action captions to swap at most once every 5s.
  $effect(() => {
    const runs = runningAgentSummaries;
    const stale = isStale;
    if (stale || runs.length === 0) {
      untrack(() => {
        clearAllAgentActionTrackers();
        displayedAgentActionLabels = {};
      });
      return;
    }

    untrack(() => {
      const now = Date.now();
      const activeIds: Record<string, true> = Object.create(null);
      const nextLabels: Record<string, string> = {};

      for (const run of runs) {
        const id = run.stream.id;
        activeIds[id] = true;
        const latest = extractLatestRunningToolRef(run);
        if (!latest) {
          clearAgentActionTimer(id);
          agentActionTrackers[id]?.reset();
          delete agentActionTrackers[id];
          continue;
        }
        let tracker = agentActionTrackers[id];
        if (!tracker) {
          tracker = new ActiveSeriesLabelTracker(ACTIVE_SERIES_HOLD_MS);
          agentActionTrackers[id] = tracker;
        }
        const res = tracker.sync(latest, now);
        if (res.tool) {
          nextLabels[id] = res.tool.label;
        }
        clearAgentActionTimer(id);
        if (res.pendingNext && res.nextSwitchAtMs !== null) {
          const delay = Math.max(0, res.nextSwitchAtMs - now);
          agentActionTimers[id] = setTimeout(() => {
            delete agentActionTimers[id];
            if (isStale) return;
            const currentRun = runningAgentSummaries.find((r) => r.stream.id === id);
            const currentTracker = agentActionTrackers[id];
            if (!currentRun || !currentTracker) return;
            const currentRef = extractLatestRunningToolRef(currentRun);
            const switched = currentTracker.sync(currentRef, Date.now());
            const updated = { ...displayedAgentActionLabels };
            if (switched.tool) {
              updated[id] = switched.tool.label;
            } else {
              delete updated[id];
            }
            displayedAgentActionLabels = updated;
          }, delay);
        }
      }

      for (const existingId of Object.keys(agentActionTrackers)) {
        if (!activeIds[existingId]) {
          clearAgentActionTimer(existingId);
          agentActionTrackers[existingId]?.reset();
          delete agentActionTrackers[existingId];
        }
      }

      displayedAgentActionLabels = nextLabels;
    });
  });

  $effect(() => {
    if (!active || isStale || runningAgentSummaries.length === 0) return;
    nowMs = Date.now();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(timer);
  });

  function formatRunningAgentDuration(startedAt?: string): string | null {
    const elapsedMs = computeConfirmedElapsedMs(
      startedAt,
      nowMs,
      session.serverTimeOffsetMs,
    );
    if (elapsedMs === null || elapsedMs < 60_000) return null;
    const totalSeconds = Math.floor(elapsedMs / 1000);
    const hours = Math.floor(totalSeconds / 3600);
    const minutes = Math.floor((totalSeconds % 3600) / 60);
    const seconds = totalSeconds % 60;
    if (hours > 0) return `${hours}h ${minutes}m`;
    return `${minutes}m ${seconds}s`;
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

  function handlePlanEntryClick(entry: XRayPlanEntry): void {
    if (onJumpToPlanEntry) {
      const entryId =
        entry.toolCallId ??
        entry.stepId ??
        rootPlan?.toolCallId ??
        String(entry.index);
      onJumpToPlanEntry(entryId, entry.text);
      return;
    }
    jumpToToolCall(entry.toolCallId);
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
  let hasWorkspaceSection = $derived(
    Boolean(
      (workspace && workspace.projects.length > 0) ||
        session.projects.length > 0 ||
        showAttachForm ||
        Boolean(error) ||
        session.sandboxRestartRequired ||
        session.restarting,
    ),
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
      if (isCurrent()) {
        workspace = result;
        if (result) {
          const branches: Record<string, string> = Object.create(null);
          for (const item of result.projects) {
            if (item.branch) branches[item.project.name] = item.branch;
          }
          inspector.setWorkspaceProjectBranches(nodeId, sessionId, branches);
        }
      }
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

<div class="zavod-rail flex h-full flex-col overflow-hidden">
  <div
    bind:this={scrollEl}
    data-testid="workspace-scroll-list"
    onscroll={handleScroll}
    class="zavod-rl-upper flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden"
  >
    <!-- 1. Plan card (rendered only when structured plan entries exist) -->
    {#if rootPlan && rootPlan.entries.length > 0}
      <section
        data-testid="work-plan-section"
        data-previous-turn={rootPlan.isFromPreviousTurn ? "true" : "false"}
        class="zavod-rl-sec"
      >
        <div class="zavod-rl-sec-head">
          <div class="flex items-center gap-2">
            <span class="zavod-rl-sec-title">Plan</span>
            <span
              data-testid="work-plan-counter"
              class="zavod-sub-k tabular-nums"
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
        <div class="zavod-rl-segs" role="list" aria-label="Прогресс плана">
          {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
            <button
              type="button"
              data-work-plan-tick={entry.index}
              data-plan-tick-status={entry.status}
              aria-label="Шаг {entry.index + 1}: {entry.text}"
              onclick={() => focusPlanStep(entry.index)}
              class="zavod-rl-seg {entry.status === 'in_progress'
                ? 'bg-[#4fd69c]'
                : isBlockedPlanStatus(entry.status)
                  ? 'bg-[#e69a90]'
                  : entry.status === 'completed'
                    ? 'bg-[#bdbeb8]'
                    : entry.status === 'cancelled'
                      ? 'zavod-work-plan-cancelled'
                      : 'bg-[rgba(240,236,224,0.13)]'}"
            ></button>
          {/each}
        </div>

        {#if rootPlan.explanation}
          <p class="zavod-sub-k mb-2">{rootPlan.explanation}</p>
        {/if}

        <ul class="space-y-1.5">
          {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
            {@const clickable = Boolean(onJumpToPlanEntry || entry.toolCallId)}
            <li
              data-work-plan-step={entry.index}
              data-plan-entry-status={entry.status}
              class="flex items-start gap-2 rounded-[4px] px-0.5 py-0.5 {clickable
                ? 'hover:bg-[#ffffff09]'
                : ''}"
            >
              <span class="mt-[3px] shrink-0">
                {#if entry.status === "completed"}
                  <Check class="h-3.5 w-3.5 text-[#aaa9a2]" />
                {:else if entry.status === "in_progress"}
                  <CircleDot class="h-3.5 w-3.5 text-[#4fd69c]" />
                {:else if isBlockedPlanStatus(entry.status)}
                  <AlertTriangle class="h-3.5 w-3.5 text-[#e69a90]" />
                {:else if entry.status === "cancelled"}
                  <Minus class="h-3.5 w-3.5 text-[#73716a]" />
                {:else}
                  <Circle class="h-3.5 w-3.5 text-[#73716a]" />
                {/if}
              </span>
              {#if clickable}
                <button
                  type="button"
                  data-testid="work-plan-step-btn"
                  onclick={() => handlePlanEntryClick(entry)}
                  class="zavod-plain-k min-w-0 flex-1 text-[13px] leading-[1.4] [overflow-wrap:anywhere] {entry.status === 'cancelled'
                    ? 'line-through text-[#aaa9a2]'
                    : entry.status === 'in_progress'
                      ? 'font-[550] text-[#ecebe6]'
                      : entry.status === 'completed'
                        ? 'text-[#aaa9a2]'
                        : 'text-[#bdbeb8]'}"
                >
                  {entry.text}
                </button>
              {:else}
                <span
                  class="min-w-0 flex-1 text-[13px] leading-[1.4] [overflow-wrap:anywhere] {entry.status === 'cancelled'
                    ? 'line-through text-[#aaa9a2]'
                    : entry.status === 'in_progress'
                      ? 'font-[550] text-[#ecebe6]'
                      : entry.status === 'completed'
                        ? 'text-[#aaa9a2]'
                        : 'text-[#bdbeb8]'}"
                >
                  {entry.text}
                </span>
              {/if}
            </li>
          {/each}
        </ul>
      </section>
    {/if}

    <!-- 2. Workspace card (omitted when no projects are attached and attach form is closed) -->
    {#if hasWorkspaceSection}
      <section
        data-testid="work-workspace-card"
        class="zavod-rl-sec"
      >
      <div class="zavod-rl-sec-head">
        <span class="zavod-rl-sec-title">Workspace</span>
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
            class="inline-flex h-7 w-7 items-center justify-center rounded-[5px] border border-[rgba(240,236,224,0.13)] text-[#aaa9a2] transition-colors hover:border-[rgba(240,236,224,0.22)] hover:bg-[#ffffff09] hover:text-[#ecebe6] cursor-pointer {showAttachForm
              ? 'border-[rgba(240,236,224,0.22)] bg-[#ffffff0d] text-[#ecebe6]'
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
          class="mb-2.5 flex items-center gap-1.5"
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
            class="min-w-0 flex-1 rounded-[6px] border border-[rgba(240,236,224,0.13)] bg-[#101010] px-2.5 py-1.5 font-mono text-[12px] text-[#ecebe6] placeholder:text-[#5a5852] focus:border-[#4fd69c] focus:outline-none disabled:opacity-50"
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
        <div class="mb-2.5 rounded-[8px] border border-status-warning/30 bg-status-warning-soft px-2.5 py-2 text-[12px] text-status-warning">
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
        <div class="mb-2.5 rounded-[8px] border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-[12px] text-status-danger">
          {error}
        </div>
      {/if}

      {#if workspace && workspace.projects.length > 0}
        <div>
          {#each workspace.projects as item (item.project.bindingId ?? item.project.name)}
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
            <div class="zavod-project-k group/proj">
              <div class="flex items-center justify-between gap-1.5">
                {#if git && !expandedBranch}
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={item.project.name}
                    onclick={() => openProjectChanges(item.project.name)}
                    class="zavod-path-k zavod-plain-k flex min-w-0 flex-1 items-center gap-1.5 px-1"
                  >
                    <span class="min-w-0 flex-1 truncate">
                      <strong class="font-[550] text-[#ecebe6]">{item.project.name}</strong>
                      {#if item.branch}
                        <span class="zavod-sub-k ml-1">{item.branch}</span>
                      {/if}
                    </span>
                  </button>
                {:else}
                  <Tooltip text={item.project.canonicalPath} placement="bottom" class="min-w-0 flex-1">
                    <div class="zavod-path-k flex min-w-0 items-center gap-1.5 px-1">
                      <span class="min-w-0 flex-1 truncate">
                        <strong class="font-[550] text-[#ecebe6]">{item.project.name}</strong>
                        {#if git && item.branch && !expandedBranch}
                          <span class="zavod-sub-k ml-1">{item.branch}</span>
                        {/if}
                      </span>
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
                    class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] text-[#aaa9a2] opacity-0 transition-opacity hover:bg-[#ffffff09] hover:text-[#ecebe6] focus-visible:opacity-100 group-hover/proj:opacity-100 [@media(pointer:coarse)]:opacity-70 disabled:opacity-30 cursor-pointer"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>

              {#if expandedBranch}
                <div class="zavod-branch-k">
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={item.project.name}
                    onclick={() => openProjectChanges(item.project.name)}
                    class="zavod-plain-k zavod-branch-btn w-full"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span class="flex min-w-0 items-center gap-2">
                        <span
                          class="h-1.5 w-1.5 shrink-0 rounded-full {item.dirty || changedFiles > 0
                            ? 'bg-[#4fd69c]'
                            : 'bg-[#aaa9a2]'}"
                        ></span>
                        <span class="truncate text-[13px] text-[#ecebe6]">
                          {item.branch ?? "HEAD"}
                        </span>
                      </span>
                      {#if taskRef}
                        <span class="shrink-0 rounded-[4px] bg-[rgba(240,236,224,0.07)] px-1.5 py-0.5 font-mono text-[11px] text-[#aaa9a2]">
                          {taskRef}
                        </span>
                      {/if}
                    </div>

                    {#if changedFiles > 0 || showLineStats || item.dirty || item.headSha}
                      <div class="zavod-metrics-k pl-3.5">
                        {#if changedFiles > 0}
                          <span>{formatRussianFileCount(changedFiles)}</span>
                        {:else if item.dirty}
                          <span>есть изменения</span>
                        {/if}
                        {#if showLineStats && stats}
                          {#if stats.additions > 0}
                            <span class="zavod-plus-k">+{stats.additions}</span>
                          {/if}
                          {#if stats.deletions > 0}
                            <span class="zavod-minus-k">−{stats.deletions}</span>
                          {/if}
                          <span class="inline-flex h-[3px] w-7 overflow-hidden rounded-full bg-[rgba(240,236,224,0.1)]">
                            {#if addPct > 0}
                              <span style="width: {addPct}%;" class="h-full bg-[#4fd69c]"></span>
                            {/if}
                            {#if addPct < 100}
                              <span style="width: {100 - addPct}%;" class="h-full bg-[#e69a90]"></span>
                            {/if}
                          </span>
                        {/if}
                        {#if item.headSha}
                          <span class="font-mono text-[11.5px] text-[#aaa9a2]">
                            {item.headSha.slice(0, 7)}
                          </span>
                        {/if}
                      </div>
                    {/if}
                  </button>
                </div>
              {/if}

              {#if item.error}
                <div class="mt-1 text-[11px] text-[#e69a90]">{item.error}</div>
              {/if}
            </div>
          {/each}
        </div>
      {:else if session.projects.length > 0}
        <div>
          {#each session.projects as proj (proj.bindingId ?? proj.name)}
            {@const git = isGitProject(proj.kind)}
            <div class="zavod-project-k group/proj">
              <div class="flex items-center justify-between gap-1.5">
                {#if git}
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={proj.name}
                    onclick={() => openProjectChanges(proj.name)}
                    class="zavod-path-k zavod-plain-k flex min-w-0 flex-1 items-center gap-1.5 px-1"
                  >
                    <strong class="truncate font-[550] text-[#ecebe6]">{proj.name}</strong>
                    {#if proj.agentKitTaskRef}
                      <span class="shrink-0 rounded-[4px] bg-[rgba(240,236,224,0.07)] px-1.5 py-0.5 font-mono text-[11px] text-[#aaa9a2]">
                        {proj.agentKitTaskRef}
                      </span>
                    {/if}
                  </button>
                {:else}
                  <Tooltip text={proj.canonicalPath} placement="bottom" class="min-w-0 flex-1">
                    <span class="zavod-path-k flex items-center truncate px-1 font-[550] text-[#ecebe6]">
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
                    class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] text-[#aaa9a2] opacity-0 transition-opacity hover:bg-[#ffffff09] hover:text-[#ecebe6] focus-visible:opacity-100 group-hover/proj:opacity-100 [@media(pointer:coarse)]:opacity-70 disabled:opacity-30 cursor-pointer"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </section>
    {/if}

    <!-- 3. Running agents card (ONLY confirmed-active subagents; omitted when empty or stale) -->
    {#if runningAgentSummaries.length > 0}
      <section
        data-testid="work-running-agents"
        class="zavod-rl-sec"
      >
        <div class="zavod-rl-sec-head">
          <div class="flex items-center gap-2">
            <span class="zavod-rl-sec-title">Running agents</span>
            <span class="zavod-sub-k tabular-nums">
              {runningAgentSummaries.length}
            </span>
          </div>
        </div>

        <div>
          {#each runningAgentSummaries as item (item.stream.id)}
            {@const duration = formatRunningAgentDuration(item.stream.startedAt)}
            {@const taskSnippet = item.turns[0]?.userMessages[0]?.text?.trim()}
            <button
              type="button"
              data-testid="work-running-agent-row"
              data-stream-id={item.stream.id}
              onclick={() => onInspectSubagent?.(item.stream.id)}
              class="zavod-who-k zavod-plain-k"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="flex min-w-0 items-center gap-1.5">
                  <strong class="truncate font-medium text-[#ecebe6]">
                    {item.stream.title || item.shortId}
                  </strong>
                  <span class="shrink-0 rounded-[4px] bg-[#222320] px-1.5 py-[1px] font-mono text-[11px] text-[#b4b2aa]">
                    {item.shortId}
                  </span>
                </span>
                {#if duration}
                  <span class="shrink-0 text-[12px] tabular-nums text-[#8e8e88]">
                    {duration}
                  </span>
                {/if}
              </div>
              {#if item.parentLabel && item.parentLabel !== "основной поток"}
                <div class="zavod-sub-k mt-0.5 truncate">
                  родитель: {item.parentLabel}
                </div>
              {/if}
              {#if taskSnippet}
                <p class="mt-0.5 line-clamp-2 text-[12px] leading-[17px] text-[#9c9b95]">
                  {taskSnippet}
                </p>
              {/if}
              {#if displayedAgentActionLabels[item.stream.id]}
                <div
                  data-testid="work-running-agent-action"
                  class="mt-0.5 truncate font-mono text-[12px] leading-[18px] text-[#4fd69c]"
                >
                  {displayedAgentActionLabels[item.stream.id]}
                </div>
              {/if}
            </button>
          {/each}
        </div>
      </section>
    {/if}

    {#if !hasWorkspaceSection}
      <div class="pt-1">
        <Tooltip
          text="Привязать проект"
          detail={mutationDisabledReason}
          placement="top"
        >
          <button
            type="button"
            data-testid="workspace-attach-toggle"
            aria-label="Attach project"
            aria-expanded="false"
            onclick={() => void toggleAttachForm()}
            class="inline-flex items-center gap-1.5 rounded-[7px] px-2 py-1 text-[12px] text-[#8e8e88] transition-colors hover:bg-[rgba(240,236,224,0.05)] hover:text-[#ecebe6] cursor-pointer"
          >
            <FolderPlus class="h-3.5 w-3.5" />
            <span>Привязать проект</span>
          </button>
        </Tooltip>
      </div>
    {/if}
  </div>
</div>

<style>
  .zavod-rl-upper {
    padding: 0 15px 20px;
    overflow-anchor: none;
  }

  .zavod-rl-sec {
    background: #1c1c1a;
    border: 0;
    border-radius: 11px;
    padding: 12px 9px;
    margin: 0 0 10px;
  }

  .zavod-rl-sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-height: 24px;
    margin: 0 0 9px;
  }

  .zavod-rl-sec-title {
    font-family: var(--font-sans);
    font-size: 13px;
    line-height: 19.5px;
    font-weight: 600;
    color: #d8d7d1;
  }

  .zavod-sub-k {
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
    overflow-wrap: anywhere;
  }

  .zavod-plain-k {
    border: 0;
    background: transparent;
    cursor: pointer;
    text-align: left;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-plain-k:hover {
    color: #ffffff;
    background: #ffffff09;
  }

  .zavod-rail button:focus-visible {
    outline: 2px solid #4fd69c;
    outline-offset: -2px;
  }

  .zavod-rl-segs {
    position: relative;
    display: flex;
    align-items: center;
    gap: 3px;
    margin: 0 0 10px;
  }

  .zavod-rl-seg {
    position: relative;
    height: 3px;
    flex: 1;
    border: 0;
    padding: 0;
    border-radius: 999px;
    cursor: pointer;
  }

  .zavod-rl-seg::after {
    content: "";
    position: absolute;
    inset: -7px 0;
  }

  .zavod-work-plan-cancelled {
    background: repeating-linear-gradient(
      115deg,
      #aaa99f 0 2px,
      transparent 2px 4px
    );
  }

  .zavod-project-k + .zavod-project-k {
    border-top: 1px solid rgba(240, 236, 224, 0.13);
    margin-top: 7px;
    padding-top: 7px;
  }

  .zavod-path-k {
    min-height: 27px;
    font-size: 13px;
    border-radius: 4px;
  }

  .zavod-branch-k {
    margin-top: 4px;
    margin-left: 7px;
    border-left: 1px solid rgba(240, 236, 224, 0.13);
    padding-left: 8px;
  }

  .zavod-branch-btn {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-height: 30px;
    padding: 3px 4px;
    border-radius: 4px;
  }

  .zavod-metrics-k {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    font-size: 12px;
    line-height: 18px;
    color: #aaa9a2;
    font-variant-numeric: tabular-nums;
  }

  .zavod-plus-k {
    color: #4fd69c;
    font-variant-numeric: tabular-nums;
  }

  .zavod-minus-k {
    color: #e69a90;
    font-variant-numeric: tabular-nums;
  }

  .zavod-who-k {
    display: block;
    width: 100%;
    padding: 6px 4px;
    font-size: 13px;
    border-radius: 4px;
  }

  .zavod-who-k + .zavod-who-k {
    border-top: 1px solid rgba(240, 236, 224, 0.13);
    border-top-left-radius: 0;
    border-top-right-radius: 0;
  }

  @media (pointer: coarse) {
    .zavod-rail button:not(.zavod-rl-seg) {
      min-height: 44px;
    }
  }
</style>
