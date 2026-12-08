<script lang="ts">
  import {
    AlertTriangle,
    Ban,
    CheckCircle2,
    Circle,
    FolderGit2,
    FolderPlus,
    GitBranch,
    ListChecks,
    Loader2,
    Network,
    RefreshCw,
    Trash2,
  } from "lucide-svelte";
  import { untrack } from "svelte";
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

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    writeDisabledReason: string | null;
    active?: boolean;
    onInspectSubagent?: (streamId: string) => void;
    onOpenUsage?: () => void;
  }

  let {
    session,
    inspector,
    writeDisabledReason,
    active = true,
    onInspectSubagent,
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

  let scrollEl = $state<HTMLDivElement | null>(null);
  let workspace = $state<WorkspaceView | null>(null);
  let loading = $state(false);
  let loadError = $state<string | null>(null);
  let workspaceReady = $derived(workspace !== null);
  let ignoredScrollTop: number | null = null;
  let workspaceState = $derived(
    inspector.getWorkspaceState(session.activeNodeId, session.activeSessionId),
  );
  let attachPath = $derived(workspaceState.attachPath);
  let mutating = $derived(workspaceState.mutating);
  let error = $derived(workspaceState.mutationError ?? loadError);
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
      loading = false;
      return;
    }
    loading = true;
    try {
      const result = await session.inspectWorkspace();
      if (isCurrent()) workspace = result;
    } catch (err) {
      if (isCurrent()) {
        loadError = err instanceof Error ? err.message : "Failed to inspect workspace";
      }
    } finally {
      if (request === refreshRequest) loading = false;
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

</script>

<div class="flex h-full flex-col overflow-hidden">
<div
  bind:this={scrollEl}
  data-testid="workspace-scroll-list"
  onscroll={handleScroll}
  class="flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden p-3 space-y-3"
>
  <!-- 1. Plan section (rendered only when structured plan entries exist) -->
  {#if rootPlan && rootPlan.entries.length > 0}
    <section
      data-testid="work-plan-section"
      data-previous-turn={rootPlan.isFromPreviousTurn ? "true" : "false"}
      class="rounded-md border border-border-subtle bg-bg-surface p-2.5 space-y-2"
    >
      <div class="flex items-center justify-between gap-2">
        <span class="inline-flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-wider text-text-muted">
          <ListChecks class="h-3.5 w-3.5 text-accent" />
          План
        </span>
        <div class="flex items-center gap-1.5">
          {#if rootPlan.isFromPreviousTurn}
            <span data-testid="work-plan-stale-turn">
              <Badge tone="warning">прошлый ход</Badge>
            </span>
          {/if}
          <span
            data-testid="work-plan-counter"
            class="font-mono text-[11px] tabular-nums text-text-secondary"
          >
            {rootPlan.closedCount}/{rootPlan.totalCount}
          </span>
        </div>
      </div>

      <!-- Segmented plan ticks -->
      <div class="flex items-center gap-1" role="list" aria-label="Прогресс плана">
        {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
          <button
            type="button"
            data-work-plan-tick={entry.index}
            data-plan-tick-status={entry.status}
            aria-label="Шаг {entry.index + 1}: {entry.text}"
            onclick={() => focusPlanStep(entry.index)}
            class="h-2 flex-1 rounded-[2px] transition-opacity hover:opacity-100 cursor-pointer {entry.status === 'in_progress'
              ? 'bg-status-online'
              : entry.status === 'completed'
                ? 'bg-text-primary/80'
                : entry.status === 'cancelled'
                  ? 'zavod-work-plan-cancelled border border-border-strong'
                  : 'bg-border-strong/45'}"
          ></button>
        {/each}
      </div>

      {#if rootPlan.explanation}
        <p class="text-[11px] text-text-secondary">{rootPlan.explanation}</p>
      {/if}

      <ul class="space-y-1 text-xs">
        {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
          <li
            data-work-plan-step={entry.index}
            data-plan-entry-status={entry.status}
            class="flex items-start gap-1.5 rounded px-1 py-0.5 {entry.toolCallId
              ? 'hover:bg-bg-hover'
              : ''}"
          >
            <span class="mt-0.5 shrink-0">
              {#if entry.status === "completed"}
                <CheckCircle2 class="h-3.5 w-3.5 text-text-primary/80" />
              {:else if entry.status === "in_progress"}
                <Loader2 class="h-3.5 w-3.5 text-status-online {isStale ? '' : 'animate-spin'}" />
              {:else if entry.status === "cancelled"}
                <Ban class="h-3.5 w-3.5 text-text-muted" />
              {:else}
                <Circle class="h-3.5 w-3.5 text-text-faint" />
              {/if}
            </span>
            {#if entry.toolCallId}
              <button
                type="button"
                onclick={() => jumpToToolCall(entry.toolCallId)}
                class="min-w-0 flex-1 text-left text-[11px] leading-snug cursor-pointer {entry.status === 'cancelled'
                  ? 'line-through text-text-muted'
                  : entry.status === 'completed'
                    ? 'text-text-secondary'
                    : 'text-text-primary'}"
              >
                {entry.text}
              </button>
            {:else}
              <span
                class="min-w-0 flex-1 text-[11px] leading-snug {entry.status === 'cancelled'
                  ? 'line-through text-text-muted'
                  : entry.status === 'completed'
                    ? 'text-text-secondary'
                    : 'text-text-primary'}"
              >
                {entry.text}
              </span>
            {/if}
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  <div class="flex items-center justify-between">
    <span class="text-[11px] font-medium uppercase tracking-wider text-text-muted">
      Attached projects
    </span>
    <Button variant="ghost" size="xs" onclick={refresh} disabled={loading}>
      <RefreshCw class="h-3 w-3 {loading ? 'animate-spin' : ''}" />
      Refresh
    </Button>
  </div>

  {#if session.sandboxRestartRequired || session.restarting}
    <div class="rounded-md border border-status-warning/35 bg-status-warning-soft p-2.5 text-xs text-status-warning">
      <div class="flex items-start gap-2">
        <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
        <div class="space-y-1.5">
          <p class="font-medium">Sandbox restart required</p>
          <p class="text-[11px] text-status-warning/90">
            The active CLI process retains its previous OS sandbox write roots until restarted.
            ZAVOD file reads and diffs already reflect the updated project list.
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

  {#if workspace?.sessionDir}
    <div class="rounded-md border border-border-subtle bg-bg-surface px-2.5 py-2">
      <div class="text-[10px] uppercase tracking-wider text-text-muted">Session workspace</div>
      <Tooltip text={workspace.sessionDir} placement="bottom" class="max-w-full">
        <div class="mt-0.5 truncate font-mono text-[11px] text-text-secondary">
          {workspace.sessionDir}
        </div>
      </Tooltip>
    </div>
  {/if}

  {#if error}
    <div class="rounded-md border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-xs text-status-danger">
      {error}
    </div>
  {/if}

  <!-- Project cards -->
  {#if workspace && workspace.projects.length > 0}
    <div class="space-y-2">
      {#each workspace.projects as item (item.project.bindingId ?? item.project.name)}
        <div class="rounded-md border border-border-subtle bg-bg-surface p-2.5">
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0">
              <div class="flex items-center gap-1.5">
                <FolderGit2 class="h-3.5 w-3.5 shrink-0 text-accent" />
                <span class="truncate text-xs font-medium text-text-primary">
                  {item.project.name}
                </span>
                <Badge tone="neutral" mono>{item.project.kind}</Badge>
              </div>
              <Tooltip text={item.project.canonicalPath} placement="bottom" class="max-w-full">
                <div class="mt-1 truncate font-mono text-[11px] text-text-muted">
                  {item.project.canonicalPath}
                </div>
              </Tooltip>
            </div>

            <Tooltip
              text="Detach project"
              detail={mutationDisabledReason}
              placement="left"
            >
              <Button
                variant="ghost"
                size="xs"
                disabled={!canWrite || mutating}
                onclick={() => handleDetach(item.project.name, item.project.bindingId)}
                aria-label="Detach project {item.project.name}"
              >
                <Trash2 class="h-3 w-3 text-status-danger" />
              </Button>
            </Tooltip>
          </div>

          <div class="mt-2 flex flex-wrap items-center gap-1.5">
            {#if item.branch}
              <Badge tone="accent" mono>
                <GitBranch class="h-2.5 w-2.5" />
                {item.branch}
              </Badge>
            {/if}
            {#if item.headSha}
              <Badge tone="neutral" mono>{item.headSha.slice(0, 7)}</Badge>
            {/if}
            {#if item.dirty}
              <Badge tone="warning">dirty</Badge>
            {:else}
              <Badge tone="online">clean</Badge>
            {/if}
            {#if item.stagedCount > 0}
              <Badge tone="online" mono>+{item.stagedCount} staged</Badge>
            {/if}
            {#if item.unstagedCount > 0}
              <Badge tone="warning" mono>~{item.unstagedCount} unstaged</Badge>
            {/if}
            {#if item.untrackedCount > 0}
              <Badge tone="neutral" mono>?{item.untrackedCount} untracked</Badge>
            {/if}
            {#if item.agentKitTaskRef ?? item.project.agentKitTaskRef}
              <Badge tone="waiting" mono>
                task:{item.agentKitTaskRef ?? item.project.agentKitTaskRef}
              </Badge>
            {/if}
          </div>

          {#if item.error}
            <div class="mt-1.5 text-[11px] text-status-danger">{item.error}</div>
          {/if}
        </div>
      {/each}
    </div>
  {:else if session.projects.length > 0}
    <div class="space-y-2">
      {#each session.projects as proj (proj.bindingId ?? proj.name)}
        <div class="rounded-md border border-border-subtle bg-bg-surface p-2.5">
          <div class="flex items-center justify-between gap-2">
            <div class="min-w-0">
              <div class="flex items-center gap-1.5">
                <FolderGit2 class="h-3.5 w-3.5 shrink-0 text-accent" />
                <span class="truncate text-xs font-medium text-text-primary">{proj.name}</span>
                <Badge tone="neutral" mono>{proj.kind}</Badge>
              </div>
              <div class="mt-1 truncate font-mono text-[11px] text-text-muted">
                {proj.canonicalPath}
              </div>
            </div>
            <Tooltip
              text="Detach project"
              detail={mutationDisabledReason}
              placement="left"
            >
              <Button
                variant="ghost"
                size="xs"
                disabled={!canWrite || mutating}
                onclick={() => handleDetach(proj.name, proj.bindingId)}
                aria-label="Detach project {proj.name}"
              >
                <Trash2 class="h-3 w-3 text-status-danger" />
              </Button>
            </Tooltip>
          </div>
          {#if proj.agentKitTaskRef}
            <div class="mt-1.5">
              <Badge tone="waiting" mono>task:{proj.agentKitTaskRef}</Badge>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {:else}
    <div class="rounded-md border border-dashed border-border-default px-3 py-6 text-center text-xs text-text-muted">
      No projects attached to this session yet.
    </div>
  {/if}

  <!-- Attach form -->
  <form autocomplete="off" onsubmit={handleAttach} class="border-t border-border-subtle pt-3 space-y-2">
    <label class="block text-[11px] font-medium text-text-secondary" for="attach-project-path">
      Attach project path
    </label>
    <div class="flex gap-1.5">
      <input
        autocomplete="off"
        id="attach-project-path"
        type="text"
        value={attachPath}
        oninput={handleAttachPathInput}
        disabled={!canWrite || mutating}
        placeholder="/path/to/repo-or-worktree"
        class="min-w-0 flex-1 rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-50"
      />
      <Tooltip
        disabled={canWrite && !mutating && Boolean(attachPath.trim())}
        text={mutationDisabledReason ?? "Enter a project path to attach"}
        placement="top"
      >
        <Button
          type="submit"
          variant="secondary"
          size="sm"
          disabled={!canWrite || mutating || !attachPath.trim()}
        >
          <FolderPlus class="h-3.5 w-3.5" />
          Attach
        </Button>
      </Tooltip>
    </div>
  </form>

  <!-- 3. Running agents (ONLY confirmed-active subagents; omitted when empty or stale) -->
  {#if runningAgentSummaries.length > 0}
    <section
      data-testid="work-running-agents"
      class="border-t border-border-subtle pt-3 space-y-2"
    >
      <div class="flex items-center justify-between">
        <span class="inline-flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-wider text-text-muted">
          <Network class="h-3.5 w-3.5 text-status-running" />
          Активные запуски ({runningAgentSummaries.length})
        </span>
      </div>

      <div class="space-y-1.5">
        {#each runningAgentSummaries as item (item.stream.id)}
          <button
            type="button"
            data-testid="work-running-agent-row"
            data-stream-id={item.stream.id}
            onclick={() => onInspectSubagent?.(item.stream.id)}
            class="w-full rounded-md border border-border-subtle bg-bg-surface p-2 text-left transition-colors hover:border-border-default hover:bg-bg-hover cursor-pointer"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="min-w-0 truncate text-xs font-medium text-text-primary">
                {item.stream.title || item.shortId}
              </span>
              <span class="shrink-0 font-mono text-[10px] text-text-muted">
                {item.shortId}
              </span>
            </div>
            {#if item.parentLabel}
              <div class="mt-0.5 truncate text-[10px] text-text-muted">
                родитель: {item.parentLabel}
              </div>
            {/if}
            {#if item.activeActionLabel}
              <div class="mt-1 truncate font-mono text-[10px] text-status-running">
                {item.activeActionLabel}
              </div>
            {/if}
          </button>
        {/each}
      </div>
    </section>
  {/if}
</div>

<!-- Pinned Work context & usage footer (click to open Usage tab) -->
<button
  type="button"
  data-testid="work-usage-footer"
  onclick={() => onOpenUsage?.()}
  class="shrink-0 border-t border-border-subtle bg-bg-panel px-3 py-2 text-left transition-colors hover:bg-bg-hover cursor-pointer space-y-1"
>
  <div class="flex items-center justify-between gap-2 text-[11px]">
    <span class="text-text-secondary">
      Контекст
      {#if usageSummary.context}
        <span
          data-testid="work-context-percent"
          data-context-band={usageSummary.context.band}
          class="ml-1 font-mono font-medium tabular-nums text-text-primary"
        >
          {usageSummary.context.percentLabel}
        </span>
      {:else}
        <span data-testid="work-context-unknown" class="ml-1 text-text-muted">
          —
        </span>
      {/if}
    </span>
    {#if footerCostLabel}
      <span data-testid="work-footer-cost" class="font-mono tabular-nums text-text-secondary">
        {footerCostLabel}
      </span>
    {/if}
  </div>
  {#if usageSummary.context}
    <div class="h-1.5 w-full overflow-hidden rounded-full bg-border-subtle/70">
      <div
        data-testid="work-context-bar"
        data-context-band={usageSummary.context.band}
        style="width: {usageSummary.context.barPercent}%;"
        class="h-full rounded-full transition-all {workContextBarColor(usageSummary.context.band)}"
      ></div>
    </div>
  {/if}
</button>
</div>

<style>
  .zavod-work-plan-cancelled {
    background: repeating-linear-gradient(
      -45deg,
      transparent,
      transparent 2px,
      var(--color-border-strong, #666) 2px,
      var(--color-border-strong, #666) 3.5px
    );
  }
</style>
