<script lang="ts">
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import Check from "lucide-svelte/icons/check";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import Circle from "lucide-svelte/icons/circle";
  import CircleDot from "lucide-svelte/icons/circle-dot";
  import FolderPlus from "lucide-svelte/icons/folder-plus";
  import Minus from "lucide-svelte/icons/minus";
  import Plus from "lucide-svelte/icons/plus";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
  import Unlink2 from "lucide-svelte/icons/unlink-2";
  import X from "lucide-svelte/icons/x";
  import { getContext, onDestroy, tick, untrack } from "svelte";
  import type { Schemas, WorkspaceView } from "../../gen/client.js";
  import type { AtlassianApi } from "../../lib/api.js";
  import { safeExternalHttpUrl } from "../../lib/crq.js";
  import {
    SubagentSeriesThrottleMap,
    extractLatestRunningToolRef,
  } from "../../lib/activeToolSeries.js";
  import {
    collectChildOutcomes,
    resolveChildRunSummary,
  } from "../../lib/childVerdict.js";
  import {
    CHANGE_REQUEST_SOURCE_LABELS,
    changeRequestEditor,
    formatChangeRequestNumber,
    formatRefreshChangeRequestsLabel,
    formatRelatedChangeRequestsHeading,
    type ChangeRequestEditor,
  } from "../../lib/crq.js";
  import type {
    KnownProjectsCatalog,
    KnownProjectsEntry,
  } from "../../lib/knownProjectsCatalog.svelte.js";
  import { computeConfirmedElapsedMs } from "../../lib/serverClock.js";
  import type { DiffMode } from "../../lib/diffFiles.js";
  import { projectStreamPlan, type XRayPlanEntry } from "../../lib/xray.js";
  import type { InspectorStore } from "../../stores/inspector.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import ProjectPickerPopover from "../feed/ProjectPickerPopover.svelte";
  import SessionTaskPopover from "../feed/SessionTaskPopover.svelte";
  import AtlassianMark from "../ui/AtlassianMark.svelte";
  import ChangeRequestBadgeRow from "../ui/ChangeRequestBadgeRow.svelte";
  import CrossfadeCaption from "../ui/CrossfadeCaption.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  const EMPTY_PROJECT_CATALOG: KnownProjectsEntry = Object.freeze({
    paths: Object.freeze([]),
    recent: Object.freeze([]),
    discovered: Object.freeze([]),
    roots: Object.freeze([]),
    homeDir: null,
    supportsFsBrowse: false,
    loaded: false,
    loading: false,
    error: null,
  });

  type WorkspaceProjectStatus = WorkspaceView["projects"][number];

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    projectCatalog?: KnownProjectsCatalog;
    nodeDisplayName?: string;
    isPhone?: boolean;
    floating?: boolean;
    totalSubagentCount?: number;
    writeDisabledReason: string | null;
    active?: boolean;
    sessionChangeRequests?: readonly Schemas["ChangeRequest"][];
    atlassian?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    onInspectSubagent?: (streamId: string) => void;
    onOpenAllAgents?: (triggerEl?: HTMLElement | null) => void;
    onOpenChanges?: (projectName?: string, preferredMode?: DiffMode) => void;
    onPrefetchChanges?: (projectName?: string, preferredMode?: DiffMode) => void;
    onJumpToPlanEntry?: (entryId: string, stepTitle: string) => void;
    onOpenForgeSettings?: (nodeId: string) => void;
    onOpenJiraSettings?: (nodeId: string, triggerEl: HTMLElement | null) => void;
  }

  let {
    session,
    inspector,
    projectCatalog,
    nodeDisplayName = "",
    isPhone = false,
    floating = false,
    totalSubagentCount = 0,
    writeDisabledReason,
    active = true,
    sessionChangeRequests,
    atlassian,
    onInspectSubagent,
    onOpenAllAgents,
    onOpenChanges,
    onPrefetchChanges,
    onJumpToPlanEntry,
    onOpenForgeSettings,
    onOpenJiraSettings,
  }: Props = $props();

  let taskEditPopoverOpen = $state(false);
  let taskAttachPopoverOpen = $state(false);
  const boundTask = $derived<Schemas["SessionTask"] | null>(session.session?.task ?? null);
  const hasBoundTask = $derived(boundTask !== null);
  const boundTaskHref = $derived(safeExternalHttpUrl(boundTask?.url));
  const workspaceTaskScopeKey = $derived(
    `${session.openGeneration}:${session.activeNodeId ?? ""}:${session.activeSessionId ?? ""}`,
  );

  $effect(() => {
    void workspaceTaskScopeKey;
    taskEditPopoverOpen = false;
    taskAttachPopoverOpen = false;
  });

  $effect(() => {
    if (hasBoundTask) {
      taskAttachPopoverOpen = false;
    } else {
      taskEditPopoverOpen = false;
    }
  });

  async function saveWorkspaceSessionTask(next: Schemas["SessionTask"] | null): Promise<void> {
    const reqGen = session.openGeneration;
    const res = await session.patchSession({
      taskPatch: next ? { task: next } : {},
    });
    if (session.openGeneration !== reqGen) return;
    if (!res) {
      throw new Error("Не удалось обновить задачу сессии.");
    }
  }

  const uid = $props.id();
  const planListId = `${uid}-work-plan-list`;

  let canWrite = $derived(writeDisabledReason === null);
  const editor = getContext<ChangeRequestEditor | undefined>(changeRequestEditor);
  let isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const rootPlan = $derived(
    !active
      ? null
      : session.rootPlan !== undefined
        ? session.rootPlan
        : session.rootStream
          ? projectStreamPlan(
              session.rootRelevantEvents ?? session.events,
              session.rootStream.id,
              {
                ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
              },
            )
          : null,
  );

  const runningAgentSummaries = $derived.by(() => {
    if (!active || isStale) return [];
    const running = session.subagentStreams.filter((s) => s.status === "running");
    if (running.length === 0) return [];
    const useCached = typeof session.resolveChildSummary === "function";
    if (useCached) {
      return running.map((stream) => session.resolveChildSummary(stream, isStale));
    }
    const outcomes =
      session.childOutcomesMap ??
      collectChildOutcomes(
        session.childOutcomeEvents ?? session.events,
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

  function planEntryTextClass(status: string): string {
    if (status === "cancelled") return "line-through text-[#73716a]";
    if (isBlockedPlanStatus(status)) return "font-medium text-[#f3b6ae]";
    if (status === "in_progress") return "font-[550] text-[#ecebe6]";
    if (status === "completed") return "text-[#aaa9a2]";
    return "text-[#bdbeb8]";
  }

  let nowMs = $state(Date.now());
  let displayedAgentActionLabels = $state<Record<string, string>>({});
  const agentActionThrottle = new SubagentSeriesThrottleMap({
    onChange: (labels) => {
      displayedAgentActionLabels = labels;
    },
  });

  onDestroy(() => {
    agentActionThrottle.destroy();
  });

  // Throttle running subagent active action captions to swap at most once every 5s.
  $effect(() => {
    const enabled = active && !isStale;
    const items = enabled
      ? runningAgentSummaries.map((run) => ({
          id: run.stream.id,
          tool: extractLatestRunningToolRef(run),
        }))
      : [];
    untrack(() => {
      agentActionThrottle.sync(items, enabled);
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

  let planCollapsed = $state(false);

  function focusPlanStep(index: number): void {
    const scrollToStep = () => {
      const el = scrollEl?.querySelector<HTMLElement>(
        `[data-work-plan-step="${index}"]`,
      );
      el?.scrollIntoView?.({ block: "nearest" });
    };
    if (planCollapsed) {
      planCollapsed = false;
      void tick().then(scrollToStep);
      return;
    }
    scrollToStep();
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
  let pickerOpen = $state(false);
  let pickerOpenedFromEmpty = $state(false);
  let workspace = $state<WorkspaceView | null>(null);
  let loadError = $state<string | null>(null);
  let crqRefreshing = $state(false);
  let crqRefreshError = $state<string | null>(null);
  let workspaceReady = $derived(workspace !== null);
  type ChangeRequest = Schemas["ChangeRequest"];

  function crqKey(c: ChangeRequest): string {
    return `${c.provider}:${c.host.toLowerCase()}:${c.repoPath.toLowerCase()}:${c.number}`;
  }

  // A summary is a complete list, including after the last unlink. An older
  // workspace may supply fresher CI data, but must not resurrect removed links.
  let workspaceCRQs = $derived.by<readonly ChangeRequest[]>(() => {
    const snapshot = workspace?.changeRequests ?? [];
    if (!sessionChangeRequests) return snapshot;
    const byKey = new Map(snapshot.map((c) => [crqKey(c), c]));
    return sessionChangeRequests.map((c) => {
      const inspected = byKey.get(crqKey(c));
      return inspected && Date.parse(inspected.updatedAt) > Date.parse(c.updatedAt) ? inspected : c;
    });
  });

  let workspaceForgeIssues = $derived(workspace?.forgeIssues ?? []);
  let hasGitProjectsOrCRQs = $derived(
    Boolean(
      workspaceCRQs.length > 0 ||
        workspace?.projects.some((p) => isGitProject(p.project.kind)),
    ),
  );

  let crqBuckets = $derived.by(() => {
    const byProject: Record<string, ChangeRequest[]> = Object.create(null);
    const byWorktree: Record<string, ChangeRequest[]> = Object.create(null);
    const matchedKeys: Record<string, true> = Object.create(null);

    for (const item of workspace?.projects ?? []) {
      for (const wt of item.worktrees ?? []) {
        const wtList: ChangeRequest[] = [];
        for (const c of workspaceCRQs) {
          const k = crqKey(c);
          if (matchedKeys[k]) continue;
          const directMatch = c.projectName === wt.name && (!wt.branch || !c.branch || c.branch === wt.branch);
          const parentBranchMatch =
            c.projectName === item.project.name && Boolean(wt.branch) && c.branch === wt.branch;
          if (directMatch || parentBranchMatch) {
            wtList.push(c);
            matchedKeys[k] = true;
          }
        }
        if (wtList.length > 0) {
          byWorktree[wt.path] = wtList;
        }
      }

      const projList: ChangeRequest[] = [];
      for (const c of workspaceCRQs) {
        const k = crqKey(c);
        if (matchedKeys[k]) continue;
        if (c.projectName === item.project.name && (!item.branch || !c.branch || c.branch === item.branch)) {
          projList.push(c);
          matchedKeys[k] = true;
        }
      }
      if (projList.length > 0) {
        byProject[item.project.bindingId ?? item.project.name] = projList;
      }
    }

    const unmatched = workspaceCRQs.filter((c) => !matchedKeys[crqKey(c)]);
    return { byProject, byWorktree, unmatched };
  });

  let unmatchedWorkspaceCRQs = $derived(crqBuckets.unmatched);
  let relatedCRQHeading = $derived(
    formatRelatedChangeRequestsHeading(unmatchedWorkspaceCRQs),
  );
  let refreshCRQLabel = $derived(
    formatRefreshChangeRequestsLabel(workspaceCRQs),
  );

  async function refreshCRQs(): Promise<void> {
    if (crqRefreshing) return;
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    const generation = session.openGeneration;
    const isCurrent = () =>
      nodeId === session.activeNodeId &&
      sessionId === session.activeSessionId &&
      generation === session.openGeneration;
    crqRefreshing = true;
    crqRefreshError = null;
    try {
      const res = await session.refreshChangeRequests();
      if (!isCurrent()) return;
      if (res && workspace) {
        workspace = { ...workspace, changeRequests: res.changeRequests };
      }
      await refresh();
    } catch (err) {
      if (isCurrent()) {
        const detail = err instanceof Error ? err.message.trim() : "";
        crqRefreshError = detail
          ? `Не удалось обновить статус PR/MR и CI: ${detail}`
          : "Не удалось обновить статус PR/MR и CI";
        // Reload workspace so partial updates committed before the error stay visible.
        await refresh();
      }
    } finally {
      crqRefreshing = false;
    }
  }
  let ignoredScrollTop: number | null = null;
  let workspaceState = $derived(
    inspector.getWorkspaceState(session.activeNodeId, session.activeSessionId),
  );
  let pendingProjectPaths = $derived(
    inspector.getPendingProjectPaths(session.activeNodeId, session.activeSessionId),
  );
  let selectedProjectPaths = $derived(
    session.projects.map((p) => p.canonicalPath),
  );
  let activeCatalog = $derived(
    projectCatalog ? projectCatalog.get(session.activeNodeId) : EMPTY_PROJECT_CATALOG,
  );
  let error = $derived(workspaceState.mutationError ?? loadError ?? crqRefreshError);
  let hasWorkspaceContent = $derived(
    Boolean(
      (workspace && workspace.projects.length > 0) ||
        session.projects.length > 0 ||
        workspaceCRQs.length > 0 ||
        workspaceForgeIssues.length > 0 ||
        Boolean(error) ||
        session.sandboxRestartRequired ||
        session.restarting,
    ),
  );
  let showWorkspaceCard = $derived(
    hasWorkspaceContent || (pickerOpen && !pickerOpenedFromEmpty),
  );
  let showEmptyPicker = $derived(
    (!hasWorkspaceContent && !pickerOpen) || (pickerOpen && pickerOpenedFromEmpty),
  );

  $effect(() => {
    if (!pickerOpen && pickerOpenedFromEmpty) {
      pickerOpenedFromEmpty = false;
    }
  });

  $effect(() => {
    void session.activeNodeId;
    void session.activeSessionId;
    untrack(() => {
      pickerOpen = false;
      pickerOpenedFromEmpty = false;
      planCollapsed = false;
      crqRefreshError = null;
    });
  });
  let mutationDisabledReason = $derived<string | undefined>(
    writeDisabledReason ?? undefined,
  );
  let refreshRequest = 0;

  function attachTriggerRef(
    node: HTMLButtonElement,
    bind: (el: HTMLButtonElement | null) => void,
  ): { destroy: () => void } {
    bind(node);
    return {
      destroy() {
        bind(null);
      },
    };
  }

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
          let primaryTaskRef: string | null = null;
          const linkedWorktrees: Array<{
            readonly name: string;
            readonly parentName: string;
            readonly parentBindingId: string | null;
            readonly parentCanonicalPath: string;
            readonly path: string;
            readonly branch: string;
          }> = [];
          for (const item of result.projects) {
            if (item.branch) branches[item.project.name] = item.branch;
            if (!primaryTaskRef) {
              const ref = (item.agentKitTaskRef ?? item.project.agentKitTaskRef)?.trim();
              if (ref) primaryTaskRef = ref;
            }
            if (item.worktrees) {
              for (const wt of item.worktrees) {
                if (wt.branch) branches[wt.name] = wt.branch;
                linkedWorktrees.push({
                  name: wt.name,
                  parentName: item.project.name,
                  parentBindingId: item.project.bindingId ?? null,
                  parentCanonicalPath: item.project.canonicalPath,
                  path: wt.path,
                  branch: wt.branch ?? "",
                });
                if (!primaryTaskRef) {
                  const wtRef = wt.agentKitTaskRef?.trim();
                  if (wtRef) primaryTaskRef = wtRef;
                }
              }
            }
          }
          inspector.setWorkspaceProjectBranches(
            nodeId,
            sessionId,
            branches,
            primaryTaskRef,
            linkedWorktrees,
          );
        }
      }
    } catch (err) {
      if (isCurrent()) {
        loadError = err instanceof Error ? err.message : "Не удалось загрузить проекты";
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

  async function handleToggleProjectPath(
    path: string,
    nextSelected: boolean,
  ): Promise<boolean> {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId || !canWrite) return false;

    let ok = false;
    if (nextSelected) {
      ok = await inspector.attachProjectPath(nodeId, sessionId, path);
    } else {
      const ref = session.projects.find((p) => p.canonicalPath === path);
      if (!ref) return false;
      ok = await inspector.detachProject(
        nodeId,
        sessionId,
        ref.name,
        ref.bindingId,
        ref.canonicalPath,
      );
    }
    if (
      ok &&
      session.activeNodeId === nodeId &&
      session.activeSessionId === sessionId
    ) {
      await refresh();
    }
    return ok;
  }

  async function handleDetach(
    name: string,
    bindingId?: string,
    canonicalPath?: string,
  ): Promise<void> {
    const nodeId = session.activeNodeId;
    const sessionId = session.activeSessionId;
    if (!nodeId || !sessionId || !canWrite) return;
    const detached = await inspector.detachProject(
      nodeId,
      sessionId,
      name,
      bindingId,
      canonicalPath,
    );
    if (
      detached &&
      session.activeNodeId === nodeId &&
      session.activeSessionId === sessionId
    ) {
      await refresh();
    }
  }

  function openProjectChanges(projectName: string, preferredMode?: DiffMode): void {
    onOpenChanges?.(projectName, preferredMode);
  }

  function prefetchProjectChanges(projectName: string, preferredMode?: DiffMode): void {
    onPrefetchChanges?.(projectName, preferredMode);
  }
</script>

{#snippet linkedRequest(crq: ChangeRequest)}
  <span class="group/crq inline-flex shrink-0 items-center gap-1">
    <ChangeRequestBadgeRow {crq} compact />
    {#if editor}
      {@const label = `Отвязать ${crq.repoPath} ${formatChangeRequestNumber(crq)} от сессии`}
      <Tooltip text={label} detail={editor.disabledReason ?? CHANGE_REQUEST_SOURCE_LABELS[crq.source]} placement="left">
        <button
          type="button"
          aria-label={label}
          disabled={!!editor.disabledReason}
          onclick={(e) => editor.open({ trigger: e.currentTarget, unlink: crq })}
          class="inline-flex size-6 cursor-pointer items-center justify-center rounded text-text-muted opacity-70 transition-opacity group-hover/crq:opacity-100 hover:bg-bg-hover hover:text-text-primary focus-visible:opacity-100 active:bg-bg-active disabled:cursor-not-allowed disabled:opacity-40 pointer-coarse:size-11 pointer-coarse:opacity-100"
        >
          <Unlink2 size={13} />
        </button>
      </Tooltip>
    {/if}
  </span>
{/snippet}

{#snippet workspaceProjectPicker(fromEmpty: boolean)}
  <ProjectPickerPopover
    bind:open={
      () => pickerOpen,
      (next) => {
        if (next && !pickerOpen) pickerOpenedFromEmpty = fromEmpty;
        pickerOpen = next;
      }
    }
    mode="session"
    nodeId={session.activeNodeId}
    {nodeDisplayName}
    selectedPaths={selectedProjectPaths}
    pendingPaths={pendingProjectPaths}
    catalog={activeCatalog}
    mutationError={workspaceState.mutationError}
    disabled={!canWrite}
    disabledReason={mutationDisabledReason}
    {isPhone}
    popoverAlign="end"
    testIdPrefix="workspace-projects"
    onLoadCatalog={(nId) => void projectCatalog?.load(nId)}
    onListDirectories={projectCatalog
      ? (nId, path, includeHidden) =>
          projectCatalog.listDirectories(nId, path, includeHidden)
      : undefined}
    onCloneProject={projectCatalog
      ? (nId, req, signal) =>
          projectCatalog.cloneProject(nId, req, signal ? { signal } : undefined)
      : undefined}
    onTogglePath={(path, nextSelected) =>
      handleToggleProjectPath(path, nextSelected)}
  >
    {#snippet triggerSnippet(triggerProps, bindTrigger)}
      {#if fromEmpty}
        <button
          {...triggerProps}
          use:attachTriggerRef={bindTrigger}
          type="button"
          disabled={!canWrite}
          data-testid="workspace-attach-toggle"
          aria-label="Привязать проект"
          aria-expanded={pickerOpen}
          class="inline-flex items-center gap-1.5 rounded-[0.4375rem] px-2 py-1 text-[0.75rem] text-[#8e8e88] transition-colors hover:bg-[rgba(240,236,224,0.05)] hover:text-[#ecebe6] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {floating
            ? 'zavod-float-empty-attach'
            : ''}"
        >
          {#if floating}
            <Plus class="h-3.5 w-3.5" />
          {:else}
            <FolderPlus class="h-3.5 w-3.5" />
          {/if}
          <span>Привязать проект</span>
        </button>
      {:else}
        <button
          {...triggerProps}
          use:attachTriggerRef={bindTrigger}
          type="button"
          disabled={!canWrite}
          data-testid="workspace-attach-toggle"
          aria-label="Привязать проект"
          aria-expanded={pickerOpen}
          class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] border border-[rgba(240,236,224,0.13)] text-[#aaa9a2] transition-colors hover:border-[rgba(240,236,224,0.22)] hover:bg-[#ffffff09] hover:text-[#ecebe6] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {pickerOpen
            ? 'border-[rgba(240,236,224,0.22)] bg-[#ffffff0d] text-[#ecebe6]'
            : ''}"
        >
          <FolderPlus class="h-3.5 w-3.5" />
        </button>
      {/if}
    {/snippet}
  </ProjectPickerPopover>
{/snippet}

<div
  class="zavod-rail flex flex-col overflow-hidden {floating
    ? 'is-floating min-h-0 flex-[0_1_auto]'
    : 'h-full'}"
>
  <div
    bind:this={scrollEl}
    data-testid="workspace-scroll-list"
    onscroll={handleScroll}
    class="zavod-rl-upper flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden"
  >
    {#if boundTask}
      <section
        data-testid="work-task-card"
        class="zavod-rl-sec"
      >
        <div class="zavod-rl-sec-head">
          <span class="zavod-rl-sec-title">Задача</span>
          <div class="flex items-center gap-1">
            {#if boundTaskHref}
              <Tooltip text="Открыть задачу" placement="left">
                <a
                  href={boundTaskHref}
                  target="_blank"
                  rel="noopener noreferrer"
                  aria-label={`Открыть ${boundTask.key}`}
                  class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] border border-[rgba(240,236,224,0.13)] text-[#aaa9a2] transition-colors hover:border-[rgba(240,236,224,0.22)] hover:bg-[#ffffff09] hover:text-[#ecebe6]"
                >
                  <Icon name="external-link" size={13} />
                </a>
              </Tooltip>
            {/if}
            {#key workspaceTaskScopeKey}
              <SessionTaskPopover
                bind:open={taskEditPopoverOpen}
                task={boundTask}
                nodeId={session.activeNodeId}
                {atlassian}
                disabled={!canWrite}
                disabledReason={writeDisabledReason ?? undefined}
                align="end"
                {isPhone}
                onSaveTask={saveWorkspaceSessionTask}
                {onOpenJiraSettings}
              >
                {#snippet triggerSnippet(triggerProps, bindTrigger)}
                  <button
                    {...triggerProps}
                    use:attachTriggerRef={bindTrigger}
                    type="button"
                    disabled={!canWrite}
                    data-testid="workspace-task-edit"
                    aria-label="Изменить задачу сессии"
                    class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] border border-[rgba(240,236,224,0.13)] text-[#aaa9a2] transition-colors hover:border-[rgba(240,236,224,0.22)] hover:bg-[#ffffff09] hover:text-[#ecebe6] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer"
                  >
                    <Icon name="pencil" size={13} />
                  </button>
                {/snippet}
              </SessionTaskPopover>
            {/key}
          </div>
        </div>
        <div class="flex items-start gap-2 px-1 py-0.5">
          {#if boundTask.source === "jira"}
            <AtlassianMark product="jira" size={13} class="mt-0.5 shrink-0 text-accent" />
          {:else}
            <CircleDot class="mt-0.5 h-3.5 w-3.5 shrink-0 text-accent" />
          {/if}
          <div class="min-w-0 flex-1">
            <div class="font-mono text-[0.75rem] font-medium text-[#ecebe6]">
              {boundTask.key}
            </div>
            {#if boundTask.title}
              <p class="m-0 mt-0.5 line-clamp-2 text-[0.75rem] leading-snug text-[#a5a49c]">
                {boundTask.title}
              </p>
            {/if}
          </div>
        </div>
      </section>
    {/if}

    <!-- 1. Projects card (anchored first so it never shifts vertically when plans or agents change) -->
    {#if showWorkspaceCard}
      <section
        data-testid="work-workspace-card"
        class="zavod-rl-sec"
      >
      <div class="zavod-rl-sec-head">
        <span class="zavod-rl-sec-title">Проекты</span>
        <div class="flex items-center gap-1">
          {#if hasGitProjectsOrCRQs}
            <Tooltip text={refreshCRQLabel} placement="left">
              <button
                type="button"
                data-testid="workspace-crq-refresh-btn"
                disabled={crqRefreshing || isStale}
                aria-label={refreshCRQLabel}
                onclick={() => void refreshCRQs()}
                class="inline-flex h-7 w-7 items-center justify-center rounded-[0.3125rem] border border-[rgba(240,236,224,0.13)] text-[#aaa9a2] transition-colors hover:border-[rgba(240,236,224,0.22)] hover:bg-[#ffffff09] hover:text-[#ecebe6] disabled:opacity-45 cursor-pointer"
              >
                <RefreshCw class="h-3.5 w-3.5 {crqRefreshing ? 'animate-spin' : ''}" />
              </button>
            </Tooltip>
          {/if}
          {#if !(pickerOpen && pickerOpenedFromEmpty)}
            {@render workspaceProjectPicker(false)}
          {/if}
        </div>
      </div>

      {#if error}
        <div class="mb-2.5 rounded-[0.5rem] border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-[0.75rem] text-status-danger">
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
            {@const taskRef = item.agentKitTaskRef ?? item.project.agentKitTaskRef}
            <div class="zavod-project-k group/proj">
              <div class="flex items-center justify-between gap-1.5">
                {#if git && !expandedBranch}
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={item.project.name}
                    onclick={() => openProjectChanges(item.project.name)}
                    onpointerenter={() => prefetchProjectChanges(item.project.name)}
                    onfocus={() => prefetchProjectChanges(item.project.name)}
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
                  text="Отвязать проект"
                  detail={mutationDisabledReason}
                  placement="left"
                >
                  <button
                    type="button"
                    disabled={!canWrite || pendingProjectPaths.includes(item.project.canonicalPath)}
                    onclick={() =>
                      handleDetach(
                        item.project.name,
                        item.project.bindingId,
                        item.project.canonicalPath,
                      )}
                    aria-label="Отвязать проект {item.project.name}"
                    class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.25rem] text-[#aaa9a2] opacity-0 transition-opacity hover:bg-[#ffffff09] hover:text-[#ecebe6] focus-visible:opacity-100 group-hover/proj:opacity-100 [@media(pointer:coarse)]:opacity-70 disabled:opacity-30 cursor-pointer"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>

              {#if expandedBranch}
                {@const itemPreferredMode = item.dirty || projectChangedCount(item) > 0 ? "working" : undefined}
                <div class="zavod-branch-k">
                  <button
                    type="button"
                    data-testid="workspace-open-changes-btn"
                    data-project-name={item.project.name}
                    onclick={() => openProjectChanges(item.project.name, itemPreferredMode)}
                    onpointerenter={() => prefetchProjectChanges(item.project.name, itemPreferredMode)}
                    onfocus={() => prefetchProjectChanges(item.project.name, itemPreferredMode)}
                    class="zavod-plain-k zavod-branch-btn w-full"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span class="flex min-w-0 items-center gap-2">
                        <span
                          class="h-1.5 w-1.5 shrink-0 rounded-full {item.dirty || changedFiles > 0
                            ? 'bg-[#4fd69c]'
                            : 'bg-[#aaa9a2]'}"
                        ></span>
                        <span class="truncate text-[0.8125rem] text-[#ecebe6]">
                          {item.branch ?? "HEAD"}
                        </span>
                      </span>
                      {#if taskRef}
                        <span class="shrink-0 rounded-[0.25rem] bg-[rgba(240,236,224,0.07)] px-1.5 py-0.5 font-mono text-[0.6875rem] text-[#aaa9a2]">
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
                        {/if}
                        {#if item.headSha}
                          <span class="font-mono text-[0.71875rem] text-[#aaa9a2]">
                            {item.headSha.slice(0, 7)}
                          </span>
                        {/if}
                      </div>
                    {/if}
                  </button>
                </div>
              {/if}

              {#if (crqBuckets.byProject[item.project.bindingId ?? item.project.name]?.length ?? 0) > 0}
                <div
                  data-testid="workspace-project-crqs-{item.project.name}"
                  class="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 pl-3.5 text-[0.75rem]"
                >
                  {#each crqBuckets.byProject[item.project.bindingId ?? item.project.name] ?? [] as crq (`${crq.provider}:${crq.host}:${crq.repoPath}:${crq.number}`)}
                    {@render linkedRequest(crq)}
                  {/each}
                </div>
              {/if}

              {#if item.worktrees && item.worktrees.length > 0}
                {#each item.worktrees as wt (wt.path)}
                  {@const wtStats = diffStatsByProject[wt.name]}
                  {@const wtLocalChanged = wt.stagedCount + wt.unstagedCount + wt.untrackedCount}
                  {@const wtChangedFiles = wtStats?.uniquePaths ?? wtLocalChanged}
                  {@const wtPreferredMode: DiffMode =
                    !wt.dirty && wtLocalChanged === 0 && (wt.aheadCount ?? 0) > 0
                      ? "commits"
                      : "working"}
                  {@const wtShowLineStats = Boolean(
                    wtStats &&
                      !wtStats.hasCombinedSides &&
                      (wtStats.additions > 0 || wtStats.deletions > 0),
                  )}
                  <div class="zavod-branch-k" data-testid="workspace-linked-worktree">
                    <button
                      type="button"
                      data-testid="workspace-open-changes-btn"
                      data-project-name={wt.name}
                      onclick={() => openProjectChanges(wt.name, wtPreferredMode)}
                      onpointerenter={() => prefetchProjectChanges(wt.name, wtPreferredMode)}
                      onfocus={() => prefetchProjectChanges(wt.name, wtPreferredMode)}
                      class="zavod-plain-k zavod-branch-btn w-full"
                    >
                      <div class="flex items-center justify-between gap-2">
                        <span class="flex min-w-0 items-center gap-2">
                          <span
                            class="h-1.5 w-1.5 shrink-0 rounded-full {wt.dirty || wtChangedFiles > 0
                              ? 'bg-[#4fd69c]'
                              : 'bg-[#aaa9a2]'}"
                          ></span>
                          <span class="truncate text-[0.8125rem] text-[#ecebe6]">
                            {wt.branch ?? wt.name}
                          </span>
                        </span>
                        {#if wt.agentKitTaskRef}
                          <span class="shrink-0 rounded-[0.25rem] bg-[rgba(240,236,224,0.07)] px-1.5 py-0.5 font-mono text-[0.6875rem] text-[#aaa9a2]">
                            {wt.agentKitTaskRef}
                          </span>
                        {/if}
                      </div>

                      {#if wtChangedFiles > 0 || wtShowLineStats || wt.dirty || (wt.aheadCount && wt.aheadCount > 0) || wt.headSha}
                        <div class="zavod-metrics-k pl-3.5">
                          {#if wtChangedFiles > 0}
                            <span>{formatRussianFileCount(wtChangedFiles)}</span>
                          {:else if wt.dirty}
                            <span>есть изменения</span>
                          {/if}
                          {#if wtShowLineStats && wtStats}
                            {#if wtStats.additions > 0}
                              <span class="zavod-plus-k">+{wtStats.additions}</span>
                            {/if}
                            {#if wtStats.deletions > 0}
                              <span class="zavod-minus-k">−{wtStats.deletions}</span>
                            {/if}
                          {/if}
                          {#if wt.aheadCount && wt.aheadCount > 0}
                            <span>↑{wt.aheadCount}{wt.baseBranch ? ` над ${wt.baseBranch}` : ""}</span>
                          {/if}
                          {#if wt.headSha}
                            <span class="font-mono text-[0.71875rem] text-[#aaa9a2]">
                              {wt.headSha.slice(0, 7)}
                            </span>
                          {/if}
                        </div>
                      {/if}
                    </button>
                    {#if (crqBuckets.byWorktree[wt.path]?.length ?? 0) > 0}
                      <div
                        data-testid="workspace-worktree-crqs-{wt.name}"
                        class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 pl-3.5 text-[0.75rem]"
                      >
                        {#each crqBuckets.byWorktree[wt.path] ?? [] as crq (`${crq.provider}:${crq.host}:${crq.repoPath}:${crq.number}`)}
                          {@render linkedRequest(crq)}
                        {/each}
                      </div>
                    {/if}
                  </div>
                {/each}
              {/if}

              {#if item.error}
                <div class="mt-1 text-[0.6875rem] text-[#e69a90]">{item.error}</div>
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
                    onpointerenter={() => prefetchProjectChanges(proj.name)}
                    onfocus={() => prefetchProjectChanges(proj.name)}
                    class="zavod-path-k zavod-plain-k flex min-w-0 flex-1 items-center gap-1.5 px-1"
                  >
                    <strong class="truncate font-[550] text-[#ecebe6]">{proj.name}</strong>
                    {#if proj.agentKitTaskRef}
                      <span class="shrink-0 rounded-[0.25rem] bg-[rgba(240,236,224,0.07)] px-1.5 py-0.5 font-mono text-[0.6875rem] text-[#aaa9a2]">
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
                  text="Отвязать проект"
                  detail={mutationDisabledReason}
                  placement="left"
                >
                  <button
                    type="button"
                    disabled={!canWrite || pendingProjectPaths.includes(proj.canonicalPath)}
                    onclick={() =>
                      handleDetach(proj.name, proj.bindingId, proj.canonicalPath)}
                    aria-label="Отвязать проект {proj.name}"
                    class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[0.25rem] text-[#aaa9a2] opacity-0 transition-opacity hover:bg-[#ffffff09] hover:text-[#ecebe6] focus-visible:opacity-100 group-hover/proj:opacity-100 [@media(pointer:coarse)]:opacity-70 disabled:opacity-30 cursor-pointer"
                  >
                    <X class="h-3.5 w-3.5" />
                  </button>
                </Tooltip>
              </div>
            </div>
          {/each}
        </div>
      {/if}

      {#if unmatchedWorkspaceCRQs.length > 0}
        <div
          data-testid="workspace-unmatched-crqs"
          class="{(workspace && workspace.projects.length > 0) || session.projects.length > 0
            ? 'mt-2 border-t border-[rgba(240,236,224,0.1)] pt-2'
            : ''} space-y-1"
        >
          <div class="text-[0.6875rem] text-[#9b9e98]">{relatedCRQHeading}</div>
          {#each unmatchedWorkspaceCRQs as crq (`${crq.provider}:${crq.host}:${crq.repoPath}:${crq.number}`)}
            <div class="flex items-center justify-between gap-2 text-[0.75rem]">
              <span class="truncate text-[#b7bab5]">
                {crq.projectName || crq.repoPath}
              </span>
              {@render linkedRequest(crq)}
            </div>
          {/each}
        </div>
      {/if}

      {#if workspaceForgeIssues.length > 0}
        <div
          data-testid="workspace-forge-issues"
          class="mt-2.5 rounded-[0.5rem] border border-[rgba(255,198,88,0.22)] bg-[rgba(255,198,88,0.06)] px-2.5 py-2 text-[0.75rem] text-[#d9d5c8]"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0 flex-1 space-y-1">
              {#each workspaceForgeIssues as issue (`${issue.provider}:${issue.host}`)}
                <div class="leading-snug">
                  <span class="font-mono text-[#f1c076]">{issue.host}</span>: {issue.message}
                </div>
              {/each}
            </div>
            {#if onOpenForgeSettings && session.activeNodeId}
              <button
                type="button"
                data-testid="workspace-open-forge-settings-btn"
                onclick={() => onOpenForgeSettings?.(session.activeNodeId!)}
                class="shrink-0 rounded-[0.375rem] border border-[rgba(255,198,88,0.3)] px-2 py-1 text-[0.71875rem] font-medium text-[#f1c076] hover:bg-[rgba(255,198,88,0.12)] cursor-pointer"
              >
                Настроить
              </button>
            {/if}
          </div>
        </div>
      {/if}
    </section>
    {/if}
    {#if showEmptyPicker || !boundTask}
      <div class="mb-[0.625rem] flex flex-wrap items-center gap-1">
        {#if showEmptyPicker}
          {@render workspaceProjectPicker(true)}
        {/if}
        {#if !boundTask}
          {#key workspaceTaskScopeKey}
            <SessionTaskPopover
              bind:open={taskAttachPopoverOpen}
              task={null}
              nodeId={session.activeNodeId}
              {atlassian}
              disabled={!canWrite}
              disabledReason={writeDisabledReason ?? undefined}
              align="end"
              {isPhone}
              onSaveTask={saveWorkspaceSessionTask}
              {onOpenJiraSettings}
            >
              {#snippet triggerSnippet(triggerProps, bindTrigger)}
                <button
                  {...triggerProps}
                  use:attachTriggerRef={bindTrigger}
                  type="button"
                  disabled={!canWrite}
                  data-testid="workspace-task-attach"
                  aria-label="Прикрепить задачу"
                  class="inline-flex items-center gap-1.5 rounded-[0.4375rem] px-2 py-1 text-[0.75rem] text-[#8e8e88] transition-colors hover:bg-[rgba(240,236,224,0.05)] hover:text-[#ecebe6] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {floating
                    ? 'zavod-float-empty-attach'
                    : ''}"
                >
                  <CircleDot class="h-3.5 w-3.5" />
                  <span>Прикрепить задачу</span>
                </button>
              {/snippet}
            </SessionTaskPopover>
          {/key}
        {/if}
      </div>
    {/if}

    <!-- 2. Plan card (rendered only when structured plan entries exist; collapsible header) -->
    {#if rootPlan && rootPlan.entries.length > 0}
      <section
        data-testid="work-plan-section"
        data-previous-turn={rootPlan.isFromPreviousTurn ? "true" : "false"}
        data-collapsed={planCollapsed ? "true" : "false"}
        class="zavod-rl-sec"
      >
        <button
          type="button"
          data-testid="work-plan-collapse-btn"
          aria-expanded={!planCollapsed}
          aria-controls={planListId}
          onclick={() => (planCollapsed = !planCollapsed)}
          class="zavod-rl-sec-head zavod-plan-head-btn zavod-plain-k w-full"
        >
          <span class="flex items-center gap-2">
            <span class="zavod-rl-sec-title">План</span>
            <span
              data-testid="work-plan-counter"
              class="zavod-sub-k tabular-nums"
            >
              {rootPlan.closedCount}/{rootPlan.totalCount}
            </span>
          </span>
          <span class="inline-flex shrink-0 items-center text-[#999992]" aria-hidden="true">
            {#if planCollapsed}
              <ChevronRight class="h-3.5 w-3.5" />
            {:else}
              <ChevronDown class="h-3.5 w-3.5" />
            {/if}
          </span>
        </button>

        <!-- Segmented plan progress bar (always visible even when step list is collapsed) -->
        <div
          class="zavod-rl-segs {planCollapsed ? 'is-collapsed' : ''}"
          role="list"
          aria-label="Прогресс плана"
        >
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
                  ? 'bg-[#ef7a6e]'
                  : entry.status === 'completed'
                    ? 'bg-[#bdbeb8]'
                    : entry.status === 'cancelled'
                      ? 'zavod-work-plan-cancelled'
                      : 'bg-[rgba(240,236,224,0.13)]'}"
            ></button>
          {/each}
        </div>

        {#if !planCollapsed}
          {#if rootPlan.explanation}
            <p class="zavod-sub-k mb-2">{rootPlan.explanation}</p>
          {/if}

          <ul id={planListId} class="space-y-1.5">
            {#each rootPlan.entries as entry (entry.stepId ?? entry.index)}
              {@const clickable = Boolean(onJumpToPlanEntry || entry.toolCallId)}
              <li
                data-work-plan-step={entry.index}
                data-plan-entry-status={entry.status}
                class="flex items-start gap-2 rounded-[0.25rem] py-0.5 {clickable
                  ? 'hover:bg-[#ffffff09]'
                  : ''}"
              >
                <span class="mt-[3px] shrink-0">
                  {#if entry.status === "completed"}
                    <Check class="h-3.5 w-3.5 text-[#aaa9a2]" />
                  {:else if entry.status === "in_progress"}
                    <CircleDot class="h-3.5 w-3.5 text-[#4fd69c]" />
                  {:else if isBlockedPlanStatus(entry.status)}
                    <AlertTriangle class="h-3.5 w-3.5 text-[#ef7a6e]" />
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
                    class="zavod-plain-k min-w-0 flex-1 text-[0.8125rem] leading-[1.4] [overflow-wrap:anywhere] {planEntryTextClass(entry.status)}"
                  >
                    {entry.text}
                  </button>
                {:else}
                  <span
                    class="min-w-0 flex-1 text-[0.8125rem] leading-[1.4] [overflow-wrap:anywhere] {planEntryTextClass(entry.status)}"
                  >
                    {entry.text}
                  </span>
                {/if}
              </li>
            {/each}
          </ul>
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
            <span class="zavod-rl-sec-title">Активные агенты</span>
            <span class="zavod-sub-k tabular-nums">
              {runningAgentSummaries.length}
            </span>
          </div>
          {#if totalSubagentCount > 0 && onOpenAllAgents}
            <button
              type="button"
              data-testid="work-all-agents-btn"
              onclick={(e) => onOpenAllAgents(e.currentTarget)}
              class="zavod-plain-k inline-flex shrink-0 items-center gap-0.5 rounded-[0.3125rem] px-1.5 py-0.5 text-[0.75rem] leading-[1.125rem] tabular-nums text-[#aaa9a2] hover:text-[#ecebe6]"
            >
              <span>Все {totalSubagentCount}</span>
              <ChevronRight class="h-3 w-3" aria-hidden="true" />
            </button>
          {/if}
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
                  <span class="shrink-0 rounded-[0.25rem] bg-[#222320] px-1.5 py-[1px] font-mono text-[0.6875rem] text-[#b4b2aa]">
                    {item.shortId}
                  </span>
                </span>
                {#if duration}
                  <span class="shrink-0 text-[0.75rem] tabular-nums text-[#8e8e88]">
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
                <p class="mt-0.5 line-clamp-2 text-[0.75rem] leading-[1.0625rem] text-[#9c9b95]">
                  {taskSnippet}
                </p>
              {/if}
              {#if displayedAgentActionLabels[item.stream.id]}
                <CrossfadeCaption
                  text={displayedAgentActionLabels[item.stream.id]}
                  testId="work-running-agent-action"
                  class="mt-0.5 font-mono text-[0.75rem] leading-[1.125rem] text-[#4fd69c]"
                />
              {/if}
            </button>
          {/each}
        </div>
      </section>
    {/if}
  </div>
</div>

<style>
  .zavod-rl-upper {
    padding: 0 0.9375rem 1.25rem;
    overflow-anchor: none;
  }

  .zavod-rail.is-floating .zavod-rl-upper {
    padding: 4px 8px 12px;
  }

  .zavod-rl-sec {
    background: #1c1c1a;
    border: 0;
    border-radius: 0.6875rem;
    padding: 0.75rem 0.5625rem;
    margin: 0 0 0.625rem;
  }

  .zavod-rail.is-floating .zavod-rl-sec {
    background: #171715;
    border: 1px solid rgba(240, 236, 224, 0.08);
    border-radius: 11px;
    padding: 0.6875rem 0.75rem;
    box-shadow: 0 4px 16px rgba(0, 0, 0, 0.26);
  }

  .zavod-float-empty-attach {
    border: 1px solid transparent;
    border-radius: 9px;
    padding: 0.375rem 0.625rem;
    color: #999992;
    background: transparent;
  }

  .zavod-float-empty-attach:hover:not(:disabled) {
    background: #171715;
    border-color: rgba(240, 236, 224, 0.09);
    color: #ecebe6;
  }

  .zavod-rl-sec:last-child {
    margin-bottom: 0;
  }

  .zavod-rl-sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    min-height: 1.5rem;
    margin: 0 0 0.5625rem;
  }

  .zavod-plan-head-btn {
    border-radius: 0.375rem;
    margin: -0.1875rem -0.25rem 0.375rem;
    padding: 0.1875rem 0.25rem;
    width: calc(100% + 0.5rem);
  }

  .zavod-rl-sec-title {
    font-family: var(--font-sans);
    font-size: 0.8125rem;
    line-height: 1.21875rem;
    font-weight: 600;
    color: #d8d7d1;
  }

  .zavod-sub-k {
    font-size: 0.75rem;
    line-height: 1.125rem;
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
    margin: 0 0 0.625rem;
  }

  .zavod-rl-segs.is-collapsed {
    margin-bottom: 0;
  }

  .zavod-rl-seg {
    position: relative;
    height: 3px;
    flex: 1;
    border: 0;
    padding: 0;
    border-radius: 62.4375rem;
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
    margin-top: 0.4375rem;
    padding-top: 0.4375rem;
  }

  .zavod-path-k {
    min-height: 1.6875rem;
    font-size: 0.8125rem;
    border-radius: 0.25rem;
  }

  .zavod-branch-k {
    margin-top: 0.25rem;
    margin-left: 0.4375rem;
    border-left: 1px solid rgba(240, 236, 224, 0.13);
    padding-left: 0.5rem;
  }

  .zavod-branch-btn {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-height: 1.875rem;
    padding: 3px 0 3px 0.25rem;
    border-radius: 0.25rem;
  }

  .zavod-metrics-k {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    font-size: 0.75rem;
    line-height: 1.125rem;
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
    padding: 0.375rem 0;
    font-size: 0.8125rem;
    border-radius: 0.25rem;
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
